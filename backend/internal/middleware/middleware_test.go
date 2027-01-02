package middleware

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/jusso-dev/BlakPath/backend/internal/config"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
)

func TestSecurityHeadersAndRequestID(t *testing.T) {
	var gotReqID, gotCorrID string
	h := SecurityHeaders(RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotReqID = GetRequestID(r.Context())
		gotCorrID = GetCorrelationID(r.Context())
		w.WriteHeader(http.StatusOK)
	})))

	t.Run("mints IDs and sets all baseline headers", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
		// Malicious header with newline/space must be ignored and replaced.
		req.Header.Set(RequestIDHeader, "bad id\r\ninjected")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if !db.IsUUID(gotReqID) || !db.IsUUID(gotCorrID) {
			t.Fatalf("expected UUIDv7 IDs, got req=%q corr=%q", gotReqID, gotCorrID)
		}
		if rec.Header().Get(RequestIDHeader) != gotReqID {
			t.Errorf("X-Request-Id header mismatch")
		}
		if rec.Header().Get(CorrelationIDHeader) != gotCorrID {
			t.Errorf("X-Correlation-Id header mismatch")
		}
		wantHeaders := map[string]string{
			"X-Content-Type-Options":            "nosniff",
			"X-Frame-Options":                   "DENY",
			"Referrer-Policy":                   "strict-origin-when-cross-origin",
			"Permissions-Policy":                "camera=(), microphone=(), geolocation=(), interest-cohort=()",
			"Strict-Transport-Security":         "max-age=63072000; includeSubDomains; preload",
			"Cross-Origin-Opener-Policy":        "same-origin",
			"X-Permitted-Cross-Domain-Policies": "none",
		}
		for k, want := range wantHeaders {
			if got := rec.Header().Get(k); got != want {
				t.Errorf("header %s = %q, want %q", k, got, want)
			}
		}
	})

	t.Run("preserves valid caller trace IDs", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
		req.Header.Set(RequestIDHeader, "req-123.abc_9")
		req.Header.Set(CorrelationIDHeader, "corr-456")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if gotReqID != "req-123.abc_9" || gotCorrID != "corr-456" {
			t.Fatalf("got req=%q corr=%q", gotReqID, gotCorrID)
		}
	})
}

func TestCSPDirectivesAndNonce(t *testing.T) {
	prodCfg := &config.Config{
		NodeEnv:            "production",
		AppURL:             "https://app.blakpath.org.au",
		S3Region:           "ap-southeast-2",
		S3BucketQuarantine: "blakpath-quarantine",
		S3ForcePathStyle:   false,
	}

	var nonce string
	h := CSP(prodCfg)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nonce = GetNonce(r.Context())
		w.WriteHeader(http.StatusOK)
	}))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if nonce == "" {
		t.Fatal("expected nonce in context")
	}
	decoded, err := base64.StdEncoding.DecodeString(nonce)
	if err != nil || !db.IsUUID(string(decoded)) {
		t.Fatalf("nonce is not base64(uuidv4): %q -> %q (%v)", nonce, string(decoded), err)
	}

	csp := rec.Header().Get("Content-Security-Policy")
	parts := strings.Split(csp, "; ")
	if len(parts) != 14 {
		t.Fatalf("expected 14 CSP directives in HTTPS prod, got %d: %s", len(parts), csp)
	}
	for _, must := range []string{
		"default-src 'self'",
		"script-src 'self' 'nonce-" + nonce + "' 'strict-dynamic'",
		"style-src 'self' 'nonce-" + nonce + "'",
		"style-src-attr 'unsafe-inline'",
		"img-src 'self' blob: data:",
		"font-src 'self'",
		"connect-src 'self' https://blakpath-quarantine.s3.ap-southeast-2.amazonaws.com",
		"object-src 'none'",
		"base-uri 'none'",
		"frame-ancestors 'none'",
		"form-action 'self'",
		"upgrade-insecure-requests",
		"report-uri /api/csp-report",
		"report-to csp-endpoint",
	} {
		if !strings.Contains(csp, must) {
			t.Errorf("CSP missing %q:\n%s", must, csp)
		}
	}
	if strings.Contains(csp, "'unsafe-eval'") {
		t.Errorf("production CSP must not include unsafe-eval")
	}
	if got := rec.Header().Get("Reporting-Endpoints"); got != `csp-endpoint="/api/csp-report"` {
		t.Errorf("Reporting-Endpoints = %q", got)
	}

	// Development HTTP omits upgrade-insecure-requests and allows unsafe-eval/inline styles.
	devCfg := &config.Config{
		NodeEnv:            "development",
		AppURL:             "http://localhost:3000",
		S3Endpoint:         "http://localhost:9000",
		S3BucketQuarantine: "blakpath-quarantine",
		S3ForcePathStyle:   true,
	}
	devCSP := BuildCSP(devCfg, "testnonce")
	if strings.Contains(devCSP, "upgrade-insecure-requests") {
		t.Errorf("dev HTTP CSP should not include upgrade-insecure-requests")
	}
	if !strings.Contains(devCSP, "'unsafe-eval'") || !strings.Contains(devCSP, "style-src 'self' 'unsafe-inline'") {
		t.Errorf("dev CSP missing dev directives: %s", devCSP)
	}
	if !strings.Contains(devCSP, "connect-src 'self' http://localhost:9000") {
		t.Errorf("dev CSP missing MinIO upload origin: %s", devCSP)
	}
}

func TestOriginVerifyClientIPAndEdge(t *testing.T) {
	secret := strings.Repeat("s", 40)
	prodCfg := &config.Config{
		NodeEnv:            "production",
		OriginVerifySecret: secret,
	}
	h := OriginVerify(prodCfg)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// Probes are exempt even without origin secret.
	for _, probe := range []string{"/api/health", "/api/ready", "/api/live", "/api/health/"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, probe, nil))
		if rec.Code != http.StatusOK {
			t.Errorf("probe %s got %d, want 200", probe, rec.Code)
		}
	}

	// Production non-probe without secret -> 403.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/applications", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("missing secret got %d, want 403", rec.Code)
	}

	// Production with valid secret -> 200 + ClientIP trusted.
	req := httptest.NewRequest(http.MethodGet, "/api/applications", nil)
	req.Header.Set(OriginVerifyHeader, secret)
	req.Header.Set(ClientIPHeader, "203.0.113.42")
	req.Header.Set("X-Forwarded-For", "198.51.100.9")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid secret got %d, want 200", rec.Code)
	}
	if ip := ClientIP(req, prodCfg); ip != "203.0.113.42" {
		t.Errorf("ClientIP = %q, want 203.0.113.42", ip)
	}
	if !ArrivedThroughEdge(req) {
		t.Error("expected ArrivedThroughEdge true")
	}

	// Without matching secret, cf-connecting-ip is NOT trusted.
	spoof := httptest.NewRequest(http.MethodGet, "/api/applications", nil)
	spoof.Header.Set(ClientIPHeader, "203.0.113.99")
	if ip := ClientIP(spoof, prodCfg); ip != "" {
		t.Errorf("spoofed ClientIP = %q, want empty", ip)
	}
	if ip := ClientIPForLimits(spoof, prodCfg); ip != UnknownClientIP {
		t.Errorf("ClientIPForLimits = %q, want %q", ip, UnknownClientIP)
	}

	// Non-prod allows requests without secret.
	devH := OriginVerify(&config.Config{NodeEnv: "development"})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	rec = httptest.NewRecorder()
	devH.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/applications", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("dev without secret got %d, want 200", rec.Code)
	}
}

func TestMutationGuard(t *testing.T) {
	cfg := &config.Config{AppURL: "https://app.blakpath.org.au"}
	h := MutationGuard(cfg)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// All 8 exempt prefixes pass POST without Origin or JSON Content-Type.
	for _, path := range []string{
		"/api/auth/sign-in/email",
		"/api/mcp",
		"/api/v1/applications",
		"/api/scim/v2/Users",
		"/api/scim/v2/01900000-0000-7000-8000-000000000001/Users",
		"/api/email/events",
		"/api/public/forms/tok",
		"/api/csp-report",
		"/api/calendar/outlook/webhook",
	} {
		if !IsMutationOriginExempt(path) {
			t.Errorf("IsMutationOriginExempt(%q) = false, want true", path)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, nil))
		if rec.Code != http.StatusOK {
			t.Errorf("exempt path %s got %d, want 200", path, rec.Code)
		}
	}

	// Cookie-authenticated /api/scim/credentials routes, /api/calendar/outlook
	// management routes, and removed dead /api/admin/pilot-bootstrap route MUST
	// NOT be exempt from the guard.
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/scim/credentials"},
		{http.MethodPost, "/api/scim/credentials/01900000-0000-7000-8000-000000000001/rotate"},
		{http.MethodDelete, "/api/scim/credentials/01900000-0000-7000-8000-000000000001"},
		{http.MethodPost, "/api/admin/pilot-bootstrap"},
		{http.MethodPost, "/api/calendar/outlook/connect"},
		{http.MethodPatch, "/api/calendar/outlook"},
		{http.MethodDelete, "/api/calendar/outlook"},
		{http.MethodPost, "/api/calendar/outlook/sync"},
		{http.MethodPost, "/api/calendar/outlook/calendars"},
	} {
		if IsMutationOriginExempt(tc.path) {
			t.Errorf("IsMutationOriginExempt(%q) = true, want false", tc.path)
		}
		// Missing Origin/JSON -> 403
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s %s without Origin/JSON got %d, want 403", tc.method, tc.path, rec.Code)
		}
		// Matching Origin but non-JSON Content-Type -> 403
		reqBadCT := httptest.NewRequest(tc.method, tc.path, nil)
		reqBadCT.Header.Set("Origin", "https://app.blakpath.org.au")
		reqBadCT.Header.Set("Content-Type", "text/plain")
		recBadCT := httptest.NewRecorder()
		h.ServeHTTP(recBadCT, reqBadCT)
		if recBadCT.Code != http.StatusForbidden {
			t.Errorf("%s %s with text/plain got %d, want 403", tc.method, tc.path, recBadCT.Code)
		}
		// Matching Origin + application/json -> 200
		reqOK := httptest.NewRequest(tc.method, tc.path, nil)
		reqOK.Header.Set("Origin", "https://app.blakpath.org.au")
		reqOK.Header.Set("Content-Type", "application/json")
		recOK := httptest.NewRecorder()
		h.ServeHTTP(recOK, reqOK)
		if recOK.Code != http.StatusOK {
			t.Errorf("%s %s with valid Origin+JSON got %d, want 200", tc.method, tc.path, recOK.Code)
		}
	}

	// GET and HEAD on /api/ always allowed.
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, "/api/applications", nil))
		if rec.Code != http.StatusOK {
			t.Errorf("%s /api/applications got %d, want 200", method, rec.Code)
		}
	}

	// POST /api/applications with wrong Origin -> 403 + Cache-Control: no-store.
	req := httptest.NewRequest(http.MethodPost, "/api/applications", nil)
	req.Header.Set("Origin", "https://evil.example")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("wrong origin got %d, want 403", rec.Code)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", rec.Header().Get("Cache-Control"))
	}
	var body map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if body["error"] != "Forbidden" {
		t.Errorf("body = %v", body)
	}

	// POST /api/applications with wrong Content-Type -> 403.
	req = httptest.NewRequest(http.MethodPost, "/api/applications", nil)
	req.Header.Set("Origin", "https://app.blakpath.org.au")
	req.Header.Set("Content-Type", "text/plain")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("wrong content-type got %d, want 403", rec.Code)
	}

	// POST /api/applications with matching Origin + application/json; charset=utf-8 -> 200.
	req = httptest.NewRequest(http.MethodPost, "/api/applications", nil)
	req.Header.Set("Origin", "https://app.blakpath.org.au")
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid mutation got %d, want 200", rec.Code)
	}
}

type failingCounterStore struct{}

func (failingCounterStore) Increment(context.Context, string, int) (CounterValue, error) {
	return CounterValue{}, errors.New("redis down")
}
func (failingCounterStore) Get(context.Context, string) (*CounterValue, error) {
	return nil, errors.New("redis down")
}
func (failingCounterStore) Set(context.Context, string, int64, int) error {
	return errors.New("redis down")
}
func (failingCounterStore) Delete(context.Context, string) error {
	return errors.New("redis down")
}

func TestRateLimiterFailClosedAndSignInGuard(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	mem := NewMemoryCounterStore(func() time.Time { return now })
	cfg := &config.Config{BetterAuthSecret: strings.Repeat("k", 32)}
	rl := NewRateLimiter(mem, cfg)

	if got := CounterKey("v1", "ip", "1.2.3.4"); got != "platform:rl:v1:ip:1.2.3.4" {
		t.Fatalf("CounterKey = %q", got)
	}

	policy := RateLimitPolicy{Scope: "test", WindowSec: 60, IPMax: 2, SubjectMax: 2}
	if ok, _ := rl.LimitIP(ctx, policy, "203.0.113.1"); !ok {
		t.Fatal("1st request should pass")
	}
	if ok, _ := rl.LimitIP(ctx, policy, "203.0.113.1"); !ok {
		t.Fatal("2nd request should pass")
	}
	if ok, retry := rl.LimitIP(ctx, policy, "203.0.113.1"); ok || retry < 1 {
		t.Fatalf("3rd request should be denied, got ok=%v retry=%d", ok, retry)
	}

	// Advance clock past window -> allowed again.
	now = now.Add(61 * time.Second)
	if ok, _ := rl.LimitIP(ctx, policy, "203.0.113.1"); !ok {
		t.Fatal("request after window expiry should pass")
	}

	// Fail-closed when store errors.
	brokenRL := NewRateLimiter(failingCounterStore{}, cfg)
	if ok, retry := brokenRL.LimitIP(ctx, policy, "203.0.113.1"); ok || retry != 60 {
		t.Fatalf("broken store must fail closed, got ok=%v retry=%d", ok, retry)
	}

	// Sign-in guard delays and lockout.
	guard := NewSignInGuard(mem, cfg.BetterAuthSecret)
	var slept time.Duration
	guard.Sleep = func(_ context.Context, d time.Duration) error {
		slept = d
		return nil
	}

	email := "  Admin@Example.org "
	for i := 1; i <= 10; i++ {
		slept = 0
		err := guard.Guard(ctx, email)
		if err != nil {
			t.Fatalf("attempt %d unexpectedly locked: %v", i, err)
		}
		wantDelay := DelayForFailures(int64(i - 1))
		if slept != wantDelay {
			t.Errorf("attempt %d delay = %v, want %v", i, slept, wantDelay)
		}
		guard.NoteResult(ctx, email, true)
	}

	// 11th attempt must lock with 429.
	err := guard.Guard(ctx, "admin@example.org")
	appErr, ok := db.AsAppError(err)
	if !ok || appErr.HTTPStatus != 429 || appErr.Code != "RATE_LIMITED" {
		t.Fatalf("expected 429 lock, got %v", err)
	}

	// Successful sign-in clears failure and lock keys.
	guard.NoteResult(ctx, email, false)
	if err := guard.Guard(ctx, email); err != nil {
		t.Fatalf("expected clear after success, got %v", err)
	}

	// Fail-closed sign-in guard when store is unavailable.
	brokenGuard := NewSignInGuard(failingCounterStore{}, cfg.BetterAuthSecret)
	if dec := brokenGuard.Decide(ctx, email); !dec.Locked || dec.RetryAfter != SignInGuardLockSec {
		t.Fatalf("broken sign-in guard must fail closed, got %+v", dec)
	}
}

func TestWriteErrorEnvelopes(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/test", nil)
	req = req.WithContext(WithRequestIDs(req.Context(), "req-42", "corr-42"))

	t.Run("429 includes Retry-After and canonical body", func(t *testing.T) {
		rec := httptest.NewRecorder()
		WriteError(rec, req, db.ErrRateLimited(17))
		if rec.Code != 429 {
			t.Fatalf("status = %d, want 429", rec.Code)
		}
		if rec.Header().Get("Retry-After") != "17" || rec.Header().Get("X-Retry-After") != "17" {
			t.Fatalf("missing Retry-After headers")
		}
		var env ErrorEnvelope
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatal(err)
		}
		if env.Code != "RATE_LIMITED" || env.RequestID != "req-42" || env.Error != "Too many requests" {
			t.Fatalf("unexpected envelope: %+v", env)
		}
	})

	t.Run("unknown error never leaks internal message", func(t *testing.T) {
		rec := httptest.NewRecorder()
		WriteError(rec, req, errors.New("pq: secret applicant Alice Smith violated constraint"))
		if rec.Code != 500 {
			t.Fatalf("status = %d, want 500", rec.Code)
		}
		if strings.Contains(rec.Body.String(), "Alice Smith") {
			t.Fatal("leaked internal error message")
		}
		var env ErrorEnvelope
		_ = json.Unmarshal(rec.Body.Bytes(), &env)
		if env.Code != "INTERNAL_ERROR" || env.Error != "Internal error" || env.RequestID != "req-42" {
			t.Fatalf("unexpected 500 envelope: %+v", env)
		}
	})
}

func TestRedisRateLimiterIntegration(t *testing.T) {
	redisURL := os.Getenv("REDIS_URL")
	if redisURL == "" {
		redisURL = "redis://localhost:6379"
	}
	opts, err := redis.ParseURL(redisURL)
	if err != nil {
		t.Skipf("invalid REDIS_URL %q: %v", redisURL, err)
	}
	client := redis.NewClient(opts)
	defer client.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := client.Ping(ctx).Err(); err != nil {
		t.Skipf("Redis not available at %s: %v", redisURL, err)
	}

	store := NewRedisCounterStore(client)
	scope := "test-" + db.NewUUIDv7()
	policy := RateLimitPolicy{Scope: scope, WindowSec: 30, IPMax: 2, SubjectMax: 2}
	rl := NewRateLimiter(store, &config.Config{})
	defer func() {
		_ = store.Delete(context.Background(), CounterKey(scope, "ip", "198.51.100.7"))
	}()

	if ok, _ := rl.LimitIP(ctx, policy, "198.51.100.7"); !ok {
		t.Fatal("1st redis hit should pass")
	}
	if ok, _ := rl.LimitIP(ctx, policy, "198.51.100.7"); !ok {
		t.Fatal("2nd redis hit should pass")
	}
	if ok, retry := rl.LimitIP(ctx, policy, "198.51.100.7"); ok || retry < 1 || retry > 30 {
		t.Fatalf("3rd redis hit should deny with 1..30 retryAfter, got ok=%v retry=%d", ok, retry)
	}
}
