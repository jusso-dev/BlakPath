package observability_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/hibiken/asynq"

	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/observability"
	"github.com/jusso-dev/BlakPath/backend/internal/worker"
)

type capturedExport struct {
	Path        string
	ContentType string
	Headers     http.Header
	RawBody     string
	Payload     struct {
		ResourceSpans []struct {
			Resource struct {
				Attributes []struct {
					Key   string `json:"key"`
					Value struct {
						StringValue *string `json:"stringValue"`
						IntValue    *string `json:"intValue"`
						BoolValue   *bool   `json:"boolValue"`
					} `json:"value"`
				} `json:"attributes"`
			} `json:"resource"`
			ScopeSpans []struct {
				Scope struct {
					Name    string `json:"name"`
					Version string `json:"version"`
				} `json:"scope"`
				Spans []capturedSpan `json:"spans"`
			} `json:"scopeSpans"`
		} `json:"resourceSpans"`
	}
}

type capturedSpan struct {
	TraceID           string `json:"traceId"`
	SpanID            string `json:"spanId"`
	ParentSpanID      string `json:"parentSpanId"`
	Name              string `json:"name"`
	Kind              int    `json:"kind"`
	StartTimeUnixNano string `json:"startTimeUnixNano"`
	EndTimeUnixNano   string `json:"endTimeUnixNano"`
	Attributes        []struct {
		Key   string `json:"key"`
		Value struct {
			StringValue *string `json:"stringValue"`
			IntValue    *string `json:"intValue"`
			BoolValue   *bool   `json:"boolValue"`
		} `json:"value"`
	} `json:"attributes"`
	Status *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"status"`
}

func (s capturedSpan) attrMap() map[string]any {
	out := make(map[string]any, len(s.Attributes))
	for _, a := range s.Attributes {
		switch {
		case a.Value.StringValue != nil:
			out[a.Key] = *a.Value.StringValue
		case a.Value.IntValue != nil:
			out[a.Key] = *a.Value.IntValue
		case a.Value.BoolValue != nil:
			out[a.Key] = *a.Value.BoolValue
		}
	}
	return out
}

type mockOTLPCollector struct {
	server  *httptest.Server
	mu      sync.Mutex
	exports []capturedExport
}

func newMockOTLPCollector(t *testing.T) *mockOTLPCollector {
	t.Helper()
	m := &mockOTLPCollector{}
	m.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bodyBytes, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var capExp capturedExport
		capExp.Path = r.URL.Path
		capExp.ContentType = r.Header.Get("Content-Type")
		capExp.Headers = r.Header.Clone()
		capExp.RawBody = string(bodyBytes)
		if err := json.Unmarshal(bodyBytes, &capExp.Payload); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		m.mu.Lock()
		m.exports = append(m.exports, capExp)
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(m.server.Close)
	return m
}

func (m *mockOTLPCollector) allSpans() []capturedSpan {
	m.mu.Lock()
	defer m.mu.Unlock()
	var spans []capturedSpan
	for _, exp := range m.exports {
		for _, rs := range exp.Payload.ResourceSpans {
			for _, ss := range rs.ScopeSpans {
				spans = append(spans, ss.Spans...)
			}
		}
	}
	return spans
}

func (m *mockOTLPCollector) allRawBodies() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var b strings.Builder
	for _, exp := range m.exports {
		b.WriteString(exp.RawBody)
		b.WriteByte('\n')
	}
	return b.String()
}

func (m *mockOTLPCollector) snapshotExports() []capturedExport {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]capturedExport, len(m.exports))
	copy(out, m.exports)
	return out
}

func TestParseAndFormatTraceparent(t *testing.T) {
	validHeader := "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	tc, ok := observability.ParseTraceparent(validHeader)
	if !ok {
		t.Fatalf("expected valid traceparent to parse")
	}
	if tc.TraceID != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Errorf("TraceID = %q", tc.TraceID)
	}
	if tc.SpanID != "00f067aa0ba902b7" {
		t.Errorf("SpanID = %q", tc.SpanID)
	}
	if tc.Flags != 0x01 || !tc.IsSampled() {
		t.Errorf("Flags = %02x, IsSampled = %v", tc.Flags, tc.IsSampled())
	}
	if got := observability.FormatTraceparent(tc); got != validHeader {
		t.Errorf("FormatTraceparent = %q, want %q", got, validHeader)
	}

	// Whitespace around valid header is trimmed.
	if _, ok := observability.ParseTraceparent("  " + validHeader + "\n"); !ok {
		t.Errorf("expected trimmed valid traceparent to parse")
	}

	invalidCases := []struct {
		name  string
		input string
	}{
		{"empty", ""},
		{"too_few_parts", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7"},
		{"too_many_parts", validHeader + "-extra"},
		{"bad_version_ff", "ff-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"},
		{"bad_version_01", "01-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"},
		{"zero_trace_id", "00-00000000000000000000000000000000-00f067aa0ba902b7-01"},
		{"zero_span_id", "00-4bf92f3577b34da6a3ce929d0e0e4736-0000000000000000-01"},
		{"short_trace_id", "00-4bf92f35-00f067aa0ba902b7-01"},
		{"short_span_id", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa-01"},
		{"uppercase_hex", "00-4BF92F3577B34DA6A3CE929D0E0E4736-00f067aa0ba902b7-01"},
		{"non_hex", "00-4bf92f3577b34da6a3ce929d0e0e473z-00f067aa0ba902b7-01"},
		{"bad_flags", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-zz"},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, ok := observability.ParseTraceparent(tc.input); ok {
				t.Errorf("ParseTraceparent(%q) succeeded, want rejection", tc.input)
			}
		})
	}

	if got := observability.FormatTraceparent(observability.TraceContext{
		TraceID: "00000000000000000000000000000000",
		SpanID:  "00f067aa0ba902b7",
		Flags:   0x01,
	}); got != "" {
		t.Errorf("FormatTraceparent on zero trace ID = %q, want empty", got)
	}
}

func TestTracerOTLPExportParentChildAndStrictPIIScrubbing(t *testing.T) {
	collector := newMockOTLPCollector(t)

	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", collector.server.URL)
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "x-blakpath-token=secret-header-value, x-region = ap-southeast-2")
	t.Setenv("OTEL_SERVICE_NAME", "blakpath-test-service")
	t.Setenv("NODE_ENV", "production")
	t.Setenv("OTEL_TRACES_ENABLED", "true")

	tracer := observability.NewTracerFromEnv("fallback-name", nil)
	if !tracer.ExportEnabled() {
		t.Fatalf("expected ExportEnabled() == true")
	}

	// Start a root span with both allowlisted operational attributes and PII attributes.
	rootCtx, rootSpan := tracer.StartSpan(
		context.Background(),
		"GET /api/applications/{id}",
		observability.SpanKindServer,
		observability.StringAttr("http.request.method", "GET"),
		observability.StringAttr("http.route", "/api/applications/{id}?email=leak@example.com"),
		observability.IntAttr("http.response.status_code", 200),
		observability.StringAttr("blakpath.queue", "email"),
		// Non-allowlisted PII attributes that MUST NEVER be exported:
		observability.StringAttr("applicant.name", "Aunty Alice Example"),
		observability.StringAttr("applicant.email", "alice@example.com"),
		observability.StringAttr("email", "bob@example.com"),
		observability.StringAttr("dob", "1985-06-15"),
		observability.StringAttr("evidence.content", "CONFIDENTIAL-EVIDENCE-PAYLOAD"),
		observability.StringAttr("phone", "+61400000000"),
		observability.StringAttr("authorization", "Bearer super-secret-jwt"),
	)

	// Start a child span linked to rootCtx.
	_, childSpan := tracer.StartSpan(
		rootCtx,
		"worker.email:deliver",
		observability.SpanKindConsumer,
		observability.StringAttr("blakpath.queue", "email"),
		observability.StringAttr("blakpath.task", "email:deliver"),
		observability.StringAttr("blakpath.outcome", "processed"),
		observability.StringAttr("applicant.dob", "1990-01-01"),
	)
	childSpan.End(observability.StatusOK, "")
	rootSpan.End(observability.StatusOK, "")
	// Idempotent double End must not duplicate spans.
	rootSpan.End(observability.StatusOK, "")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := tracer.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("Shutdown failed: %v", err)
	}
	// Shutdown must be idempotent.
	if err := tracer.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("second Shutdown failed: %v", err)
	}

	exports := collector.snapshotExports()
	if len(exports) == 0 {
		t.Fatalf("expected at least one OTLP export request")
	}

	exp := exports[0]
	if exp.Path != "/v1/traces" {
		t.Errorf("OTLP path = %q, want /v1/traces", exp.Path)
	}
	if exp.ContentType != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", exp.ContentType)
	}
	if got := exp.Headers.Get("x-blakpath-token"); got != "secret-header-value" {
		t.Errorf("x-blakpath-token header = %q, want secret-header-value", got)
	}
	if got := exp.Headers.Get("x-region"); got != "ap-southeast-2" {
		t.Errorf("x-region header = %q, want ap-southeast-2", got)
	}

	if len(exp.Payload.ResourceSpans) != 1 {
		t.Fatalf("expected 1 resourceSpan, got %d", len(exp.Payload.ResourceSpans))
	}
	resAttrs := map[string]string{}
	for _, a := range exp.Payload.ResourceSpans[0].Resource.Attributes {
		if a.Value.StringValue != nil {
			resAttrs[a.Key] = *a.Value.StringValue
		}
	}
	if resAttrs["service.name"] != "blakpath-test-service" {
		t.Errorf("service.name = %q, want blakpath-test-service", resAttrs["service.name"])
	}
	if resAttrs["deployment.environment"] != "production" {
		t.Errorf("deployment.environment = %q, want production", resAttrs["deployment.environment"])
	}

	spans := collector.allSpans()
	if len(spans) != 2 {
		t.Fatalf("expected 2 exported spans, got %d", len(spans))
	}
	if tracer.ExportedSpans() != 2 {
		t.Errorf("ExportedSpans() = %d, want 2", tracer.ExportedSpans())
	}

	byName := map[string]capturedSpan{}
	for _, s := range spans {
		byName[s.Name] = s
	}
	root := byName["GET /api/applications/{id}"]
	child := byName["worker.email:deliver"]

	if root.TraceID == "" || root.SpanID == "" {
		t.Fatalf("root span missing trace/span IDs: %+v", root)
	}
	if root.ParentSpanID != "" {
		t.Errorf("root span should not have ParentSpanID, got %q", root.ParentSpanID)
	}
	if child.TraceID != root.TraceID {
		t.Errorf("child TraceID = %q, want %q", child.TraceID, root.TraceID)
	}
	if child.ParentSpanID != root.SpanID {
		t.Errorf("child ParentSpanID = %q, want %q", child.ParentSpanID, root.SpanID)
	}
	if root.Kind != int(observability.SpanKindServer) {
		t.Errorf("root Kind = %d, want %d", root.Kind, observability.SpanKindServer)
	}
	if child.Kind != int(observability.SpanKindConsumer) {
		t.Errorf("child Kind = %d, want %d", child.Kind, observability.SpanKindConsumer)
	}

	// Verify allowlisted attributes ARE present and query string was stripped from http.route.
	rootAttrs := root.attrMap()
	if rootAttrs["http.route"] != "/api/applications/{id}" {
		t.Errorf("http.route = %v, want /api/applications/{id}", rootAttrs["http.route"])
	}
	if rootAttrs["http.response.status_code"] != "200" {
		t.Errorf("http.response.status_code = %v, want \"200\"", rootAttrs["http.response.status_code"])
	}
	if rootAttrs["blakpath.queue"] != "email" {
		t.Errorf("blakpath.queue = %v, want email", rootAttrs["blakpath.queue"])
	}

	childAttrs := child.attrMap()
	if childAttrs["blakpath.queue"] != "email" || childAttrs["blakpath.task"] != "email:deliver" || childAttrs["blakpath.outcome"] != "processed" {
		t.Errorf("unexpected child attrs: %+v", childAttrs)
	}

	// Strictly verify NO PII keys or values ever appear in the raw JSON body.
	raw := collector.allRawBodies()
	forbidden := []string{
		"applicant.name",
		"applicant.email",
		"applicant.dob",
		"Aunty Alice Example",
		"alice@example.com",
		"bob@example.com",
		"leak@example.com",
		"1985-06-15",
		"1990-01-01",
		"evidence.content",
		"CONFIDENTIAL-EVIDENCE-PAYLOAD",
		"+61400000000",
		"super-secret-jwt",
		`"key":"dob"`,
		`"key":"phone"`,
		`"key":"email"`,
		`"key":"authorization"`,
	}
	for _, secret := range forbidden {
		if strings.Contains(raw, secret) {
			t.Errorf("exported OTLP JSON leaked forbidden PII %q:\n%s", secret, raw)
		}
	}
}

func TestTracerNoOpModeWhenEndpointEmptyOrDisabled(t *testing.T) {
	t.Run("empty_endpoint", func(t *testing.T) {
		t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
		t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")
		t.Setenv("OTEL_TRACES_ENABLED", "")

		tracer := observability.NewTracerFromEnv("blakpath-server", nil)
		if tracer.ExportEnabled() {
			t.Fatalf("expected ExportEnabled() == false when endpoint is empty")
		}

		ctx, sp := tracer.StartSpan(context.Background(), "op", observability.SpanKindInternal)
		if sp.TraceID() == "" || sp.SpanID() == "" {
			t.Fatalf("no-op tracer must still generate trace/span IDs")
		}
		if got := observability.TraceIDFromContext(ctx); got != sp.TraceID() {
			t.Errorf("TraceIDFromContext = %q, want %q", got, sp.TraceID())
		}
		sp.End(observability.StatusOK, "")
		if err := tracer.Shutdown(context.Background()); err != nil {
			t.Fatalf("Shutdown error: %v", err)
		}
	})

	t.Run("disabled_flag", func(t *testing.T) {
		collector := newMockOTLPCollector(t)
		t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", collector.server.URL)
		t.Setenv("OTEL_TRACES_ENABLED", "false")

		tracer := observability.NewTracerFromEnv("blakpath-server", nil)
		if tracer.ExportEnabled() {
			t.Fatalf("expected ExportEnabled() == false when OTEL_TRACES_ENABLED=false")
		}
		_, sp := tracer.StartSpan(context.Background(), "op", observability.SpanKindInternal)
		sp.End(observability.StatusOK, "")
		_ = tracer.Shutdown(context.Background())

		if len(collector.snapshotExports()) != 0 {
			t.Fatalf("expected zero network calls when disabled")
		}
	})

	t.Run("invalid_scheme_falls_back_to_noop", func(t *testing.T) {
		tracer := observability.NewTracer(observability.TracerConfig{
			Endpoint:    "ftp://collector.local:4318",
			ServiceName: "blakpath-server",
		}, nil)
		if tracer.ExportEnabled() {
			t.Fatalf("expected ExportEnabled() == false for invalid scheme")
		}
	})
}

func TestTracerBoundedQueueNeverBlocksAndDropsWhenFull(t *testing.T) {
	blockCh := make(chan struct{})
	slowServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-blockCh:
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(func() {
		close(blockCh)
		slowServer.Close()
	})

	tracer := observability.NewTracer(observability.TracerConfig{
		Endpoint:      slowServer.URL,
		ServiceName:   "blakpath-server",
		BatchSize:     1,
		FlushInterval: 10 * time.Millisecond,
		QueueSize:     4,
		ExportTimeout: 200 * time.Millisecond,
	}, nil)

	start := time.Now()
	for i := 0; i < 64; i++ {
		_, sp := tracer.StartSpan(context.Background(), "fast-op", observability.SpanKindInternal)
		sp.End(observability.StatusOK, "")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("ending spans blocked for %v; expected non-blocking bounded queue", elapsed)
	}
	if tracer.DroppedSpans() == 0 {
		t.Errorf("expected DroppedSpans() > 0 under backpressure")
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = tracer.Shutdown(ctx)
}

func TestHTTPMiddlewareSpanRecordingAndTraceparentPropagation(t *testing.T) {
	collector := newMockOTLPCollector(t)
	tracer := observability.NewTracer(observability.TracerConfig{
		Endpoint:      collector.server.URL,
		ServiceName:   "blakpath-server",
		BatchSize:     16,
		FlushInterval: 50 * time.Millisecond,
	}, nil)

	reg := observability.NewRegistry()
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))

	var capturedCtxTrace observability.TraceContext
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(observability.HTTPMiddlewareWithTracer(reg, logger, tracer))
	r.Get("/api/applications/{id}", func(w http.ResponseWriter, req *http.Request) {
		tc, ok := observability.TraceFromContext(req.Context())
		if !ok {
			t.Errorf("missing TraceContext inside HTTP handler")
		}
		capturedCtxTrace = tc
		w.WriteHeader(http.StatusOK)
	})
	r.Post("/api/applications/{id}/fail", func(w http.ResponseWriter, req *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})

	parentTraceID := "11111111111111111111111111111111"
	parentSpanID := "2222222222222222"
	req1 := httptest.NewRequest(
		http.MethodGet,
		"/api/applications/01950000-0000-7000-8000-000000000099?email=alice@example.com",
		nil,
	)
	req1.Header.Set(observability.TraceparentHeader, "00-"+parentTraceID+"-"+parentSpanID+"-01")
	r.ServeHTTP(httptest.NewRecorder(), req1)

	if capturedCtxTrace.TraceID != parentTraceID {
		t.Errorf("propagated TraceID = %q, want %q", capturedCtxTrace.TraceID, parentTraceID)
	}
	if capturedCtxTrace.SpanID == "" || capturedCtxTrace.SpanID == parentSpanID {
		t.Errorf("handler span should have its own child SpanID, got %q", capturedCtxTrace.SpanID)
	}

	// Concurrent requests to exercise -race safety.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodPost, "/api/applications/01950000-0000-7000-8000-000000000001/fail", nil)
			r.ServeHTTP(httptest.NewRecorder(), req)
		}(i)
	}
	wg.Wait()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := tracer.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	spans := collector.allSpans()
	if len(spans) != 9 {
		t.Fatalf("expected 9 HTTP spans, got %d", len(spans))
	}

	var foundPropagated, foundError bool
	for _, s := range spans {
		attrs := s.attrMap()
		if s.Name == "GET /api/applications/{id}" {
			foundPropagated = true
			if s.TraceID != parentTraceID || s.ParentSpanID != parentSpanID {
				t.Errorf("propagated span mismatch: trace=%q parent=%q", s.TraceID, s.ParentSpanID)
			}
			if attrs["http.route"] != "/api/applications/{id}" || attrs["http.response.status_code"] != "200" {
				t.Errorf("unexpected GET attrs: %+v", attrs)
			}
		}
		if s.Name == "POST /api/applications/{id}/fail" {
			foundError = true
			if s.Status == nil || s.Status.Code != int(observability.StatusError) {
				t.Errorf("5xx span should have StatusError, got %+v", s.Status)
			}
			if attrs["http.response.status_code"] != "500" || attrs["error.type"] != "http_5xx" {
				t.Errorf("unexpected 5xx attrs: %+v", attrs)
			}
		}
	}
	if !foundPropagated || !foundError {
		t.Fatalf("expected both propagated GET span (%v) and 5xx POST span (%v)", foundPropagated, foundError)
	}

	raw := collector.allRawBodies()
	if strings.Contains(raw, "01950000-0000-7000-8000-000000000099") || strings.Contains(raw, "alice@example.com") {
		t.Fatalf("HTTP span leaked raw path UUID or query string:\n%s", raw)
	}
}

func TestWorkerProcessorSpanRecordingRaceFree(t *testing.T) {
	collector := newMockOTLPCollector(t)
	tracer := observability.NewTracer(observability.TracerConfig{
		Endpoint:      collector.server.URL,
		ServiceName:   "blakpath-worker",
		BatchSize:     16,
		FlushInterval: 50 * time.Millisecond,
	}, nil)

	reg := observability.NewRegistry()
	proc := worker.NewProcessor(worker.Deps{
		Logger:  slog.New(slog.NewJSONHandler(io.Discard, nil)),
		Metrics: reg,
		Tracer:  tracer,
		OrgLoader: func(_ context.Context, _ string) (string, bool, error) {
			return "active", true, nil
		},
		KeyLoader: func(_ context.Context, _ string) (*string, error) {
			active := "active"
			return &active, nil
		},
	})
	mux := proc.ServeMux()

	// Run concurrent tasks through the real Asynq ServeMux (observabilityMiddleware + gateMiddleware + handler).
	// TaskMalwareScanSweep with nil pool succeeds cleanly; TaskMalwareScan with nil pool fails cleanly.
	validPayload := []byte(`{"organisationId":"01950000-0000-7000-8000-000000000001","correlationId":"corr-trace-test"}`)
	scanPayload := []byte(`{"organisationId":"01950000-0000-7000-8000-000000000001","correlationId":"corr-trace-test","evidenceId":"01950000-0000-7000-8000-000000000002"}`)

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			task := asynq.NewTask(worker.TaskMalwareScanSweep, validPayload)
			if err := mux.ProcessTask(context.Background(), task); err != nil {
				t.Errorf("unexpected error on sweep task: %v", err)
			}
		}()
		go func() {
			defer wg.Done()
			task := asynq.NewTask(worker.TaskMalwareScan, scanPayload)
			if err := mux.ProcessTask(context.Background(), task); err == nil {
				t.Errorf("expected error on malware scan task with nil pool")
			}
		}()
	}
	wg.Wait()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := tracer.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	spans := collector.allSpans()
	if len(spans) != 12 {
		t.Fatalf("expected 12 worker spans, got %d", len(spans))
	}

	var processedCount, failedCount int
	for _, s := range spans {
		if s.Kind != int(observability.SpanKindConsumer) {
			t.Errorf("worker span Kind = %d, want %d", s.Kind, observability.SpanKindConsumer)
		}
		attrs := s.attrMap()
		switch s.Name {
		case "worker." + worker.TaskMalwareScanSweep:
			processedCount++
			if attrs["blakpath.queue"] != worker.QueueMalwareScan || attrs["blakpath.outcome"] != "processed" {
				t.Errorf("unexpected sweep span attrs: %+v", attrs)
			}
			if s.Status == nil || s.Status.Code != int(observability.StatusOK) {
				t.Errorf("expected StatusOK on processed worker span, got %+v", s.Status)
			}
		case "worker." + worker.TaskMalwareScan:
			failedCount++
			if attrs["blakpath.queue"] != worker.QueueMalwareScan || attrs["blakpath.outcome"] != "failed" {
				t.Errorf("unexpected failed span attrs: %+v", attrs)
			}
			if s.Status == nil || s.Status.Code != int(observability.StatusError) {
				t.Errorf("expected StatusError on failed worker span, got %+v", s.Status)
			}
		default:
			t.Errorf("unexpected worker span name %q", s.Name)
		}
	}
	if processedCount != 6 || failedCount != 6 {
		t.Fatalf("processedCount=%d failedCount=%d, want 6 and 6", processedCount, failedCount)
	}

	raw := collector.allRawBodies()
	if strings.Contains(raw, "01950000-0000-7000-8000-000000000001") || strings.Contains(raw, "01950000-0000-7000-8000-000000000002") {
		t.Fatalf("worker span leaked payload UUIDs:\n%s", raw)
	}
}
