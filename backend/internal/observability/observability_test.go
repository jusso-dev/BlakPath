package observability

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
)

func TestRegistryConcurrentRaceFreeRecordingAndExposition(t *testing.T) {
	reg := NewRegistry()

	const workers = 16
	const iterations = 100

	var wg sync.WaitGroup
	wg.Add(workers * 3)

	// Concurrent HTTP RED recording.
	for g := 0; g < workers; g++ {
		go func(id int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				switch i % 4 {
				case 0:
					reg.RecordHTTP(http.MethodGet, "/api/applications/{id}", http.StatusOK, 12*time.Millisecond)
				case 1:
					reg.RecordHTTP(http.MethodPost, "/api/applications", http.StatusCreated, 85*time.Millisecond)
				case 2:
					reg.RecordHTTP(http.MethodGet, "/api/applications/{id}", http.StatusNotFound, 4*time.Millisecond)
				case 3:
					reg.RecordHTTP(http.MethodPost, "/api/applications", http.StatusInternalServerError, 1200*time.Millisecond)
				}
			}
		}(g)
	}

	// Concurrent worker queue recording.
	for g := 0; g < workers; g++ {
		go func(id int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				reg.RecordWorkerProcessed("email", 40*time.Millisecond)
				if i%5 == 0 {
					reg.RecordWorkerRetried("malware-scan", 300*time.Millisecond)
				}
				if i%10 == 0 {
					reg.RecordWorkerFailed("webhook", 6000*time.Millisecond)
				}
			}
		}(g)
	}

	// Concurrent Prometheus scrapes while writes are happening.
	for g := 0; g < workers; g++ {
		go func() {
			defer wg.Done()
			var buf bytes.Buffer
			for i := 0; i < 20; i++ {
				buf.Reset()
				if err := reg.WritePrometheus(&buf); err != nil {
					t.Errorf("WritePrometheus failed: %v", err)
					return
				}
			}
		}()
	}

	wg.Wait()

	var out bytes.Buffer
	if err := reg.WritePrometheus(&out); err != nil {
		t.Fatalf("WritePrometheus failed: %v", err)
	}
	body := out.String()

	expectedLines := []string{
		`# TYPE blakpath_http_requests_total counter`,
		`blakpath_http_requests_total{method="GET",route="/api/applications/{id}",status_class="2xx"} 400`,
		`blakpath_http_requests_total{method="GET",route="/api/applications/{id}",status_class="4xx"} 400`,
		`blakpath_http_requests_total{method="POST",route="/api/applications",status_class="2xx"} 400`,
		`blakpath_http_requests_total{method="POST",route="/api/applications",status_class="5xx"} 400`,
		`# TYPE blakpath_http_errors_total counter`,
		`blakpath_http_errors_total{method="POST",route="/api/applications"} 400`,
		`# TYPE blakpath_http_request_duration_ms histogram`,
		`blakpath_http_request_duration_ms_bucket{method="GET",route="/api/applications/{id}",le="10"} 400`,
		`blakpath_http_request_duration_ms_bucket{method="GET",route="/api/applications/{id}",le="25"} 800`,
		`blakpath_http_request_duration_ms_bucket{method="GET",route="/api/applications/{id}",le="5000"} 800`,
		`blakpath_http_request_duration_ms_bucket{method="GET",route="/api/applications/{id}",le="+Inf"} 800`,
		`blakpath_http_request_duration_ms_count{method="GET",route="/api/applications/{id}"} 800`,
		`blakpath_http_request_duration_ms_bucket{method="POST",route="/api/applications",le="100"} 400`,
		`blakpath_http_request_duration_ms_bucket{method="POST",route="/api/applications",le="1000"} 400`,
		`blakpath_http_request_duration_ms_bucket{method="POST",route="/api/applications",le="2500"} 800`,
		`blakpath_http_request_duration_ms_bucket{method="POST",route="/api/applications",le="+Inf"} 800`,
		`# TYPE blakpath_worker_jobs_processed_total counter`,
		`blakpath_worker_jobs_processed_total{queue="email"} 1600`,
		`# TYPE blakpath_worker_jobs_retried_total counter`,
		`blakpath_worker_jobs_retried_total{queue="malware-scan"} 320`,
		`# TYPE blakpath_worker_jobs_failed_total counter`,
		`blakpath_worker_jobs_failed_total{queue="webhook"} 160`,
		`blakpath_worker_job_duration_ms_bucket{queue="webhook",le="5000"} 0`,
		`blakpath_worker_job_duration_ms_bucket{queue="webhook",le="+Inf"} 160`,
		`blakpath_worker_job_duration_ms_count{queue="webhook"} 160`,
	}

	for _, line := range expectedLines {
		if !strings.Contains(body, line) {
			t.Errorf("expected Prometheus output to contain %q\nfull output:\n%s", line, body)
		}
	}
}

func TestMetricsHandlerEdgeRefusalAndDirectAccess(t *testing.T) {
	reg := NewRegistry()
	reg.RecordHTTP(http.MethodGet, "/api/health", http.StatusOK, 5*time.Millisecond)
	handler := MetricsHandler(reg)

	edgeHeaders := []struct {
		name  string
		value string
	}{
		{"cf-connecting-ip", "203.0.113.10"},
		{"cf-ray", "8a1b2c3d4e5f6789-SYD"},
	}

	for _, tc := range edgeHeaders {
		t.Run("refuses_"+tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/metrics", nil)
			req.Header.Set(tc.name, tc.value)
			rec := httptest.NewRecorder()

			handler.ServeHTTP(rec, req)

			if rec.Code != http.StatusForbidden {
				t.Fatalf("expected 403 Forbidden, got %d", rec.Code)
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Fatalf("expected Cache-Control: no-store, got %q", got)
			}
			if strings.Contains(rec.Body.String(), "blakpath_http_requests_total") {
				t.Fatalf("refused /api/metrics must not leak metrics body: %s", rec.Body.String())
			}
		})
	}

	t.Run("allows_internal_direct_scrape", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/metrics", nil)
		rec := httptest.NewRecorder()

		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 OK, got %d", rec.Code)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("expected Cache-Control: no-store, got %q", got)
		}
		if got := rec.Header().Get("Content-Type"); got != prometheusContentType {
			t.Fatalf("expected Content-Type %q, got %q", prometheusContentType, got)
		}
		if !strings.Contains(rec.Body.String(), `blakpath_http_requests_total{method="GET",route="/api/health",status_class="2xx"} 1`) {
			t.Fatalf("unexpected metrics body:\n%s", rec.Body.String())
		}
	})
}

func TestHTTPMiddlewarePIIFreeRoutePatternAggregationAndLogging(t *testing.T) {
	reg := NewRegistry()
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))

	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(HTTPMiddleware(reg, logger))
	r.Get("/api/applications/{id}", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	r.Post("/api/applications/{id}/decision", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})

	// Send two requests with distinct UUIDs, sensitive query params, bearer tokens, and PII body.
	req1 := httptest.NewRequest(
		http.MethodGet,
		"/api/applications/01950000-0000-7000-8000-000000000001?email=alice@example.com&token=secret-token-1",
		strings.NewReader(`{"applicantName":"Alice Example","dob":"1990-01-01"}`),
	)
	req1.Header.Set("Authorization", "Bearer top-secret-bearer-1")
	req1.Header.Set(middleware.RequestIDHeader, "req-test-001")
	r.ServeHTTP(httptest.NewRecorder(), req1)

	req2 := httptest.NewRequest(
		http.MethodGet,
		"/api/applications/01950000-0000-7000-8000-000000000002?email=bob@example.com&token=secret-token-2",
		strings.NewReader(`{"applicantName":"Bob Example"}`),
	)
	req2.Header.Set("Authorization", "Bearer top-secret-bearer-2")
	req2.Header.Set(middleware.RequestIDHeader, "req-test-002")
	r.ServeHTTP(httptest.NewRecorder(), req2)

	// Trigger a 5xx error on a parameterised route.
	req3 := httptest.NewRequest(
		http.MethodPost,
		"/api/applications/01950000-0000-7000-8000-000000000003/decision?token=secret-token-3",
		nil,
	)
	req3.Header.Set(middleware.RequestIDHeader, "req-test-003")
	r.ServeHTTP(httptest.NewRecorder(), req3)

	// Trigger an unmatched 404 route containing sensitive path content.
	req4 := httptest.NewRequest(
		http.MethodGet,
		"/api/private/alice@example.com/reset-secret-999?key=abc",
		nil,
	)
	req4.Header.Set(middleware.RequestIDHeader, "req-test-004")
	r.ServeHTTP(httptest.NewRecorder(), req4)

	var promBuf bytes.Buffer
	if err := reg.WritePrometheus(&promBuf); err != nil {
		t.Fatalf("WritePrometheus: %v", err)
	}
	prom := promBuf.String()
	logs := logBuf.String()

	// Both GET requests must aggregate under one chi route pattern.
	if !strings.Contains(prom, `blakpath_http_requests_total{method="GET",route="/api/applications/{id}",status_class="2xx"} 2`) {
		t.Fatalf("expected GET /api/applications/{id} count 2, got:\n%s", prom)
	}
	if !strings.Contains(prom, `blakpath_http_errors_total{method="POST",route="/api/applications/{id}/decision"} 1`) {
		t.Fatalf("expected 5xx error count 1 for /api/applications/{id}/decision, got:\n%s", prom)
	}
	if !strings.Contains(prom, `blakpath_http_requests_total{method="GET",route="unmatched",status_class="4xx"} 1`) {
		t.Fatalf("expected unmatched 4xx route count 1, got:\n%s", prom)
	}

	// Verify zero PII or secrets appear in either Prometheus exposition or JSON logs.
	forbidden := []string{
		"01950000-0000-7000-8000-000000000001",
		"01950000-0000-7000-8000-000000000002",
		"01950000-0000-7000-8000-000000000003",
		"alice@example.com",
		"bob@example.com",
		"secret-token-1",
		"secret-token-2",
		"secret-token-3",
		"top-secret-bearer-1",
		"top-secret-bearer-2",
		"Alice Example",
		"Bob Example",
		"reset-secret-999",
		"key=abc",
	}
	for _, secret := range forbidden {
		if strings.Contains(prom, secret) {
			t.Errorf("Prometheus output leaked sensitive value %q", secret)
		}
		if strings.Contains(logs, secret) {
			t.Errorf("structured request log leaked sensitive value %q", secret)
		}
	}

	// Verify structured JSON log records have the required fields.
	lines := strings.Split(strings.TrimSpace(logs), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 structured log lines, got %d:\n%s", len(lines), logs)
	}

	var first map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatalf("invalid JSON log line: %v", err)
	}
	if first["method"] != "GET" || first["route"] != "/api/applications/{id}" || first["requestId"] != "req-test-001" {
		t.Errorf("unexpected first log fields: %+v", first)
	}
	if first["status"] != float64(200) {
		t.Errorf("expected status 200, got %v", first["status"])
	}
	if _, ok := first["durationMs"].(float64); !ok {
		t.Errorf("expected numeric durationMs, got %T (%v)", first["durationMs"], first["durationMs"])
	}
}

func TestEmitMetricLogCloudWatchEMFAndZeroPII(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))

	EmitMetricLog(logger, MetricEvent{
		Signal:    "worker_job_completed",
		Metric:    "WorkerJobDurationMs",
		Value:     142.5,
		Unit:      UnitMilliseconds,
		Component: "worker",
		Dimensions: map[string]string{
			"queue":      "malware-scan",
			"outcome":    "processed",
			"email":      "leak@example.com",
			"token":      "secret-jwt",
			"user_id":    "usr-123",
			"raw_url":    "/api/secret?foo=bar",
			"applicant":  "Sensitive Name",
			"ip_address": "198.51.100.7",
		},
	})

	raw := buf.String()
	for _, pii := range []string{"leak@example.com", "secret-jwt", "usr-123", "/api/secret", "Sensitive Name", "198.51.100.7"} {
		if strings.Contains(raw, pii) {
			t.Fatalf("EmitMetricLog leaked non-allowlisted PII %q in log: %s", pii, raw)
		}
	}

	var parsed map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &parsed); err != nil {
		t.Fatalf("EmitMetricLog did not produce valid JSON: %v\nraw: %s", err, raw)
	}

	if parsed["signal"] != "worker_job_completed" {
		t.Errorf("signal = %v, want worker_job_completed", parsed["signal"])
	}
	if parsed["metric"] != "WorkerJobDurationMs" {
		t.Errorf("metric = %v, want WorkerJobDurationMs", parsed["metric"])
	}
	if parsed["value"] != 142.5 {
		t.Errorf("value = %v, want 142.5", parsed["value"])
	}
	if parsed["unit"] != "Milliseconds" {
		t.Errorf("unit = %v, want Milliseconds", parsed["unit"])
	}
	if parsed["component"] != "worker" {
		t.Errorf("component = %v, want worker", parsed["component"])
	}
	if parsed["WorkerJobDurationMs"] != 142.5 {
		t.Errorf("EMF top-level metric value = %v, want 142.5", parsed["WorkerJobDurationMs"])
	}
	if parsed["queue"] != "malware-scan" || parsed["outcome"] != "processed" {
		t.Errorf("expected safe dimensions queue/outcome, got %+v", parsed)
	}

	awsMeta, ok := parsed["_aws"].(map[string]any)
	if !ok {
		t.Fatalf("missing _aws EMF metadata block: %+v", parsed)
	}
	if _, ok := awsMeta["Timestamp"].(float64); !ok {
		t.Errorf("missing numeric _aws.Timestamp: %+v", awsMeta)
	}
	cwMetrics, ok := awsMeta["CloudWatchMetrics"].([]any)
	if !ok || len(cwMetrics) != 1 {
		t.Fatalf("expected 1 CloudWatchMetrics entry, got %+v", awsMeta["CloudWatchMetrics"])
	}
}
