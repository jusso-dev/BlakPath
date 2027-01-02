package integrations

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/jusso-dev/BlakPath/backend/internal/config"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/email"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
)

func testConfig() *config.Config {
	return &config.Config{
		NodeEnv:            "test",
		AppURL:             "http://localhost:3000",
		AppRegion:          "ap-southeast-2",
		BetterAuthSecret:   "test-better-auth-secret-at-least-32-chars",
		EmailWebhookSecret: "test-email-webhook-secret-1234567890",
		EmailSNSTopicARN:   "arn:aws:sns:ap-southeast-2:123456789012:blakpath-ses",
		AIFeaturesEnabled:  false,
		MCPRateLimitPerMin: 60,
	}
}

func newTestRouter(h *Handler) chi.Router {
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	h.RegisterRoutes(r)
	return r
}

func TestOperationalProbes(t *testing.T) {
	t.Run("GET /api/live returns 200 ok with no-store", func(t *testing.T) {
		h := NewHandler(Deps{Config: testConfig()})
		r := newTestRouter(h)

		req := httptest.NewRequest(http.MethodGet, "/api/live", nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("Cache-Control = %q, want no-store", got)
		}
		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode json: %v", err)
		}
		if body["status"] != "ok" {
			t.Fatalf("status = %q, want ok", body["status"])
		}
	})

	t.Run("GET /api/ready reports ready even when ClamAV is down", func(t *testing.T) {
		var dbCalls atomic.Int32
		h := NewHandler(Deps{
			Config: testConfig(),
			DBCheck: func(context.Context) error {
				dbCalls.Add(1)
				return nil
			},
			RedisCheck:   func(context.Context) error { return nil },
			StorageCheck: func(context.Context) error { return nil },
			ClamAVCheck:  func(context.Context) error { return errors.New("clamav down") },
		})
		r := newTestRouter(h)

		req := httptest.NewRequest(http.MethodGet, "/api/ready", nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		var body struct {
			Status string          `json:"status"`
			Checks ReadinessChecks `json:"checks"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if body.Status != "ready" {
			t.Fatalf("status = %q, want ready", body.Status)
		}
		if body.Checks.Database.Status != "up" || body.Checks.Redis.Status != "up" || body.Checks.ClamAV.Status != "down" {
			t.Fatalf("unexpected checks: %+v", body.Checks)
		}

		// Second call within 5s should hit cache and not re-probe DB.
		rec2 := httptest.NewRecorder()
		r.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/ready", nil))
		if dbCalls.Load() != 1 {
			t.Fatalf("expected cached readiness report, got %d DB probes", dbCalls.Load())
		}
	})

	t.Run("GET /api/ready returns 503 when Redis is down", func(t *testing.T) {
		h := NewHandler(Deps{
			Config:       testConfig(),
			DBCheck:      func(context.Context) error { return nil },
			RedisCheck:   func(context.Context) error { return errors.New("redis down") },
			StorageCheck: func(context.Context) error { return nil },
			ClamAVCheck:  func(context.Context) error { return nil },
		})
		r := newTestRouter(h)

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/ready", nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", rec.Code)
		}
		var body map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if body["status"] != "not_ready" {
			t.Fatalf("status = %v, want not_ready", body["status"])
		}
	})

	t.Run("GET /api/health refuses requests through Cloudflare edge without touching dependencies", func(t *testing.T) {
		var touched atomic.Bool
		h := NewHandler(Deps{
			Config: testConfig(),
			DBCheck: func(context.Context) error {
				touched.Store(true)
				return nil
			},
			RedisCheck: func(context.Context) error { return nil },
		})
		r := newTestRouter(h)

		req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
		req.Header.Set("cf-connecting-ip", "203.0.113.10")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", rec.Code)
		}
		if rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("expected Cache-Control: no-store")
		}
		if touched.Load() {
			t.Fatalf("refused /api/health must not touch dependencies")
		}
		var body map[string]string
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if body["error"] != "Forbidden" {
			t.Fatalf("body = %+v, want {error: Forbidden}", body)
		}
	})

	t.Run("GET /api/health direct returns healthy / degraded metadata", func(t *testing.T) {
		h := NewHandler(Deps{
			Config:       testConfig(),
			DBCheck:      func(context.Context) error { return nil },
			RedisCheck:   func(context.Context) error { return nil },
			StorageCheck: func(context.Context) error { return nil },
			ClamAVCheck:  func(context.Context) error { return nil },
		})
		r := newTestRouter(h)

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/health", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		var body map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if body["status"] != "healthy" || body["service"] != "blakpath" || body["region"] != "ap-southeast-2" {
			t.Fatalf("unexpected health body: %+v", body)
		}

		// Degraded when S3 is down
		h2 := NewHandler(Deps{
			Config:       testConfig(),
			DBCheck:      func(context.Context) error { return nil },
			RedisCheck:   func(context.Context) error { return nil },
			StorageCheck: func(context.Context) error { return errors.New("s3 down") },
			ClamAVCheck:  func(context.Context) error { return nil },
		})
		r2 := newTestRouter(h2)
		rec2 := httptest.NewRecorder()
		r2.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/health", nil))
		if rec2.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", rec2.Code)
		}
		var body2 map[string]any
		_ = json.Unmarshal(rec2.Body.Bytes(), &body2)
		if body2["status"] != "degraded" {
			t.Fatalf("status = %v, want degraded", body2["status"])
		}
	})
}

func TestCSPReportRoute(t *testing.T) {
	h := NewHandler(Deps{Config: testConfig()})
	r := newTestRouter(h)

	// 415 on unsupported content type
	req := httptest.NewRequest(http.MethodPost, "/api/csp-report", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "text/plain")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("status = %d, want 415", rec.Code)
	}

	// 413 on >8KB body
	oversize := strings.Repeat("a", MaxCSPReportBytes+10)
	req2 := httptest.NewRequest(http.MethodPost, "/api/csp-report", strings.NewReader(oversize))
	req2.Header.Set("Content-Type", "application/csp-report")
	rec2 := httptest.NewRecorder()
	r.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", rec2.Code)
	}

	// 204 on valid CSP reports across all 3 accepted media types
	for _, ct := range []string{
		"application/csp-report",
		"application/reports+json; charset=utf-8",
		"application/json",
	} {
		payload := `{"csp-report":{"effective-directive":"script-src","document-uri":"https://app.example/secret-token"}}`
		req3 := httptest.NewRequest(http.MethodPost, "/api/csp-report", strings.NewReader(payload))
		req3.Header.Set("Content-Type", ct)
		rec3 := httptest.NewRecorder()
		r.ServeHTTP(rec3, req3)
		if rec3.Code != http.StatusNoContent {
			t.Fatalf("ct=%s status = %d, want 204", ct, rec3.Code)
		}
	}

	// Directive extraction for Reporting API array
	dirs, err := ExtractCSPDirectives([]byte(`[{"type":"csp-violation","body":{"effectiveDirective":"img-src"}}]`))
	if err != nil || len(dirs) != 1 || dirs[0] != "img-src" {
		t.Fatalf("ExtractCSPDirectives = %v, %v", dirs, err)
	}
}

func makeSignedSNSTestEnv(t *testing.T, topicARN, msgType, message string) ([]byte, []byte, string) {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "sns.ap-southeast-2.amazonaws.com"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})

	certURL := "https://sns.ap-southeast-2.amazonaws.com/SimpleNotificationService-test123.pem"
	msgID := "msg-1"
	ts := time.Now().UTC().Format(time.RFC3339)
	sigVer := "2"
	env := email.SNSEnvelope{
		Type:             msgType,
		MessageId:        &msgID,
		TopicArn:         &topicARN,
		Message:          &message,
		Timestamp:        &ts,
		SignatureVersion: &sigVer,
		SigningCertURL:   &certURL,
	}
	canonical, ok := email.SNSStringToSign(env)
	if !ok {
		t.Fatalf("SNSStringToSign failed")
	}
	sum := sha256.Sum256([]byte(canonical))
	sigBytes, err := rsa.SignPKCS1v15(rand.Reader, priv, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	sigB64 := base64.StdEncoding.EncodeToString(sigBytes)
	env.Signature = &sigB64

	body, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("marshal env: %v", err)
	}
	return body, certPEM, certURL
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestEmailEventsSNSRoute(t *testing.T) {
	cfg := testConfig()

	t.Run("rejects secret query param and wrong secret header", func(t *testing.T) {
		h := NewHandler(Deps{Config: cfg})
		r := newTestRouter(h)

		req := httptest.NewRequest(http.MethodPost, "/api/email/events?secret=foo", strings.NewReader(`{}`))
		req.Header.Set(email.WebhookSecretHeader, cfg.EmailWebhookSecret)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("query secret status = %d, want 403", rec.Code)
		}

		req2 := httptest.NewRequest(http.MethodPost, "/api/email/events", strings.NewReader(`{}`))
		req2.Header.Set(email.WebhookSecretHeader, "wrong")
		rec2 := httptest.NewRecorder()
		r.ServeHTTP(rec2, req2)
		if rec2.Code != http.StatusForbidden {
			t.Fatalf("bad header secret status = %d, want 403", rec2.Code)
		}
	})

	t.Run("verifies signed SNS notification and suppresses permanent bounces only", func(t *testing.T) {
		sesBounce := `{"eventType":"Bounce","mail":{"messageId":"ses-1"},"bounce":{"bounceType":"Permanent","bouncedRecipients":[{"emailAddress":"a@example.test"},{"emailAddress":"b@example.test"}]}}`
		body, certPEM, certURL := makeSignedSNSTestEnv(t, cfg.EmailSNSTopicARN, "Notification", sesBounce)

		mockClient := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.URL.String() != certURL {
					return nil, errors.New("unexpected url")
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       http.NoBody,
				}, nil
			}),
		}
		_ = mockClient

		// Supply custom HTTPClient serving the PEM for certURL.
		certClient := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				rec := httptest.NewRecorder()
				rec.WriteHeader(http.StatusOK)
				_, _ = rec.Write(certPEM)
				return rec.Result(), nil
			}),
		}

		verifier := &email.SNSVerifier{
			WebhookSecret:    cfg.EmailWebhookSecret,
			ExpectedTopicARN: cfg.EmailSNSTopicARN,
			HTTPClient:       certClient,
		}
		h := NewHandler(Deps{Config: cfg, SNSVerifier: verifier})
		r := newTestRouter(h)

		req := httptest.NewRequest(http.MethodPost, "/api/email/events", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(email.WebhookSecretHeader, cfg.EmailWebhookSecret)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d body=%s, want 200", rec.Code, rec.Body.String())
		}
		var out map[string]int
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if out["suppressed"] != 2 {
			t.Fatalf("suppressed = %d, want 2", out["suppressed"])
		}

		// Transient bounce yields suppressed=0.
		transientBody, certPEM2, _ := makeSignedSNSTestEnv(t, cfg.EmailSNSTopicARN, "Notification",
			`{"notificationType":"Bounce","bounce":{"bounceType":"Transient","bouncedRecipients":[{"emailAddress":"temp@example.test"}]}}`)
		verifier2 := &email.SNSVerifier{
			WebhookSecret:    cfg.EmailWebhookSecret,
			ExpectedTopicARN: cfg.EmailSNSTopicARN,
			HTTPClient: &http.Client{
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					rec := httptest.NewRecorder()
					rec.WriteHeader(http.StatusOK)
					_, _ = rec.Write(certPEM2)
					return rec.Result(), nil
				}),
			},
		}
		h2 := NewHandler(Deps{Config: cfg, SNSVerifier: verifier2})
		r2 := newTestRouter(h2)
		req2 := httptest.NewRequest(http.MethodPost, "/api/email/events", bytes.NewReader(transientBody))
		req2.Header.Set(email.WebhookSecretHeader, cfg.EmailWebhookSecret)
		rec2 := httptest.NewRecorder()
		r2.ServeHTTP(rec2, req2)
		if rec2.Code != http.StatusOK {
			t.Fatalf("transient status = %d, want 200", rec2.Code)
		}
		var out2 map[string]int
		_ = json.Unmarshal(rec2.Body.Bytes(), &out2)
		if out2["suppressed"] != 0 {
			t.Fatalf("transient suppressed = %d, want 0", out2["suppressed"])
		}
	})
}

func TestSSRFAndSSOValidation(t *testing.T) {
	publicResolver := func(_ context.Context, _ string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("93.184.216.34")}, nil
	}
	mixedResolver := func(_ context.Context, _ string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("93.184.216.34"), net.ParseIP("169.254.169.254")}, nil
	}

	blockedURLs := []string{
		"http://hooks.example.org/cb",
		"https://user:pass@hooks.example.org/cb",
		"https://localhost/cb",
		"https://svc.cluster.local/cb",
		"https://metadata.internal/cb",
		"https://intranet/cb",
		"https://127.0.0.1/cb",
		"https://10.0.0.1/cb",
		"https://169.254.169.254/latest/meta-data",
		"https://172.16.0.5/cb",
		"https://192.168.1.1/cb",
		"https://100.64.0.1/cb",
		"https://[::1]/cb",
		"https://[fc00::1]/cb",
		"https://[::ffff:127.0.0.1]/cb",
	}
	for _, raw := range blockedURLs {
		if _, err := AssertPublicHTTPSDestination(context.Background(), raw, "", publicResolver); err == nil {
			t.Errorf("expected SSRF rejection for %q", raw)
		}
	}

	// Mixed DNS answer containing any private IP must reject the whole host.
	if _, err := AssertPublicHTTPSDestination(context.Background(), "https://rebind.example.org/cb", "", mixedResolver); err == nil {
		t.Fatalf("expected rejection when DNS returns mixed public+private IPs")
	}

	// Custom WEBHOOK_DENY_CIDRS blocks matching public IP.
	if _, err := AssertPublicHTTPSDestination(context.Background(), "https://hooks.example.org/cb", "93.184.216.0/24", publicResolver); err == nil {
		t.Fatalf("expected WEBHOOK_DENY_CIDRS rejection")
	}

	// Valid public HTTPS destination passes.
	if _, err := AssertPublicHTTPSDestination(context.Background(), "https://hooks.example.org/cb", "", publicResolver); err != nil {
		t.Fatalf("unexpected rejection for valid public HTTPS URL: %v", err)
	}

	// Single-tenant Entra enforcement
	for _, bad := range []string{
		"https://login.microsoftonline.com/common/v2.0",
		"https://login.microsoftonline.com/organizations/v2.0",
		"https://login.microsoftonline.com/consumers/v2.0",
		"https://login.microsoftonline.com/{tenantid}/v2.0",
		"http://login.microsoftonline.com/tenant-1/v2.0",
		"https://10.0.0.5/tenant/v2.0",
	} {
		if err := ValidateSSOIssuer(bad, "entra", ""); err == nil {
			t.Errorf("expected Entra issuer rejection for %q", bad)
		}
	}
	if err := ValidateSSOIssuer("https://login.microsoftonline.com/11111111-1111-1111-1111-111111111111/v2.0", "entra", ""); err != nil {
		t.Fatalf("valid single-tenant Entra issuer rejected: %v", err)
	}

	// Domain validation
	if !IsValidDomain("council.org.au") {
		t.Fatalf("expected council.org.au to be valid")
	}
	for _, badDomain := range []string{"", "localhost", "127.0.0.1", "bad domain.com", ".example.com"} {
		if IsValidDomain(badDomain) {
			t.Errorf("expected domain %q to be rejected", badDomain)
		}
	}
}

func TestAPIKeyValidationAndPrivilegeCeiling(t *testing.T) {
	creatorPerms := map[string]bool{
		string(permissions.PermTenantConfigure): true,
		string(permissions.PermReportView):      true,
		string(permissions.PermMCPRead):         true,
	}

	// Creator cannot grant a permission they do not hold.
	_, _, _, _, _, err := ValidateCreateAPIKeyInput(CreateAPIKeyInput{
		Name:   "escalated",
		Scopes: []string{string(permissions.PermApplicationReadAny)},
	}, creatorPerms)
	appErr, ok := db.AsAppError(err)
	if !ok || appErr.HTTPStatus != http.StatusForbidden {
		t.Fatalf("privilege ceiling err = %v, want 403", err)
	}

	// MCP scopes require purpose and destination.
	_, _, _, _, _, err = ValidateCreateAPIKeyInput(CreateAPIKeyInput{
		Name:   "mcp-key",
		Scopes: []string{string(permissions.PermMCPRead)},
	}, creatorPerms)
	appErr, ok = db.AsAppError(err)
	if !ok || appErr.HTTPStatus != http.StatusBadRequest {
		t.Fatalf("missing MCP purpose/destination err = %v, want 400", err)
	}

	// Valid MCP key succeeds.
	purpose := "Read pipeline counts"
	dest := "Internal reporting assistant"
	name, scopes, days, _, _, err := ValidateCreateAPIKeyInput(CreateAPIKeyInput{
		Name:        "  valid-mcp  ",
		Scopes:      []string{string(permissions.PermMCPRead)},
		Purpose:     &purpose,
		Destination: &dest,
	}, creatorPerms)
	if err != nil {
		t.Fatalf("valid API key input failed: %v", err)
	}
	if name != "valid-mcp" || len(scopes) != 1 || days != 365 {
		t.Fatalf("unexpected output: name=%q scopes=%v days=%d", name, scopes, days)
	}
}

func TestSCIMOffErrorEnvelopeAndRoleMapping(t *testing.T) {
	orgID := db.NewUUIDv7()

	t.Run("SCIM-off returns exact RFC 7644 403 envelope without enumeration", func(t *testing.T) {
		h := NewHandler(Deps{
			Config: testConfig(),
			SCIMEnabled: func(context.Context, string) (bool, error) {
				return false, nil
			},
		})
		r := newTestRouter(h)

		for _, method := range []string{http.MethodPost, http.MethodPatch, http.MethodDelete} {
			req := httptest.NewRequest(method, "/api/scim/v2/"+orgID+"/Users", strings.NewReader(`{"userName":"nobody@example.test"}`))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)

			if rec.Code != http.StatusForbidden {
				t.Fatalf("%s status = %d, want 403", method, rec.Code)
			}
			var body SCIMErrorEnvelope
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("%s decode: %v", method, err)
			}
			if len(body.Schemas) != 1 || body.Schemas[0] != SCIMErrorSchema {
				t.Fatalf("%s schemas = %v, want [%s]", method, body.Schemas, SCIMErrorSchema)
			}
			if body.Status != "403" || body.Detail != "Forbidden" {
				t.Fatalf("%s body = %+v, want status=403 detail=Forbidden", method, body)
			}
		}
	})

	t.Run("SCIM rate limit returns RFC 7644 429 envelope with Retry-After", func(t *testing.T) {
		store := middleware.NewMemoryCounterStore(time.Now)
		rl := middleware.NewRateLimiter(store, testConfig())
		// Exhaust the SCIM IP bucket (IPMax = 20)
		for i := 0; i < 20; i++ {
			rl.LimitIP(context.Background(), middleware.RequestLimits.SCIM, middleware.UnknownClientIP)
		}
		h := NewHandler(Deps{
			Config:  testConfig(),
			Limiter: rl,
		})
		r := newTestRouter(h)

		req := httptest.NewRequest(http.MethodPost, "/api/scim/v2/"+orgID+"/Users", strings.NewReader(`{"userName":"a@b.test"}`))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("status = %d, want 429", rec.Code)
		}
		if rec.Header().Get("Retry-After") == "" {
			t.Fatalf("expected Retry-After header")
		}
		var body SCIMErrorEnvelope
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if body.Status != "429" || len(body.Schemas) != 1 || body.Schemas[0] != SCIMErrorSchema {
			t.Fatalf("unexpected 429 SCIM body: %+v", body)
		}
	})

	t.Run("SCIM role mapping enforces organisation-admin opt-in and blocks platform-operator", func(t *testing.T) {
		in := SCIMUserInput{
			UserName: "staff@council.example",
			Groups: []struct {
				Display string `json:"display"`
			}{
				{Display: "Case-Officer"},
				{Display: "organisation-admin"},
				{Display: "platform-operator"},
				{Display: "committee-chair"},
				{Display: "invented-role"},
			},
		}
		withoutAdmin := MapSCIMGroupsToRoles(in, false)
		if len(withoutAdmin) != 1 || withoutAdmin[0] != "case-officer" {
			t.Fatalf("withoutAdmin = %v, want [case-officer]", withoutAdmin)
		}
		withAdmin := MapSCIMGroupsToRoles(in, true)
		if len(withAdmin) != 2 {
			t.Fatalf("withAdmin = %v, want [case-officer organisation-admin]", withAdmin)
		}

		add, remove := DiffRoleIDs([]string{"r1", "r2"}, []string{"r2", "r3"})
		if len(add) != 1 || add[0] != "r3" || len(remove) != 1 || remove[0] != "r1" {
			t.Fatalf("DiffRoleIDs add=%v remove=%v", add, remove)
		}
	})
}

func TestPublicV1AndMCPRoutes(t *testing.T) {
	t.Run("v1 validates query params before auth and rejects missing API key with 401", func(t *testing.T) {
		h := NewHandler(Deps{Config: testConfig()})
		r := newTestRouter(h)

		// Invalid limit -> 400 before auth
		recBad := httptest.NewRecorder()
		r.ServeHTTP(recBad, httptest.NewRequest(http.MethodGet, "/api/v1/applications?limit=abc", nil))
		if recBad.Code != http.StatusBadRequest {
			t.Fatalf("bad limit status = %d, want 400", recBad.Code)
		}

		// Missing bearer -> 401 API_KEY_INVALID
		recAnon := httptest.NewRecorder()
		r.ServeHTTP(recAnon, httptest.NewRequest(http.MethodGet, "/api/v1/applications", nil))
		if recAnon.Code != http.StatusUnauthorized {
			t.Fatalf("anon status = %d, want 401", recAnon.Code)
		}
		var env middleware.ErrorEnvelope
		_ = json.Unmarshal(recAnon.Body.Bytes(), &env)
		if env.Code != "API_KEY_INVALID" {
			t.Fatalf("code = %q, want API_KEY_INVALID", env.Code)
		}

		// Cursor round-trip
		now := time.Now().UTC().Truncate(time.Millisecond)
		id := db.NewUUIDv7()
		cur := encodeAppCursor(now, id)
		gotTS, gotID, err := decodeAppCursor(cur)
		if err != nil || !gotTS.Equal(now) || gotID != id {
			t.Fatalf("cursor round-trip failed: ts=%v id=%q err=%v", gotTS, gotID, err)
		}
	})

	t.Run("MCP GET always 404, POST 404 when AI_FEATURES_ENABLED=false", func(t *testing.T) {
		h := NewHandler(Deps{Config: testConfig()})
		r := newTestRouter(h)

		recGet := httptest.NewRecorder()
		r.ServeHTTP(recGet, httptest.NewRequest(http.MethodGet, "/api/mcp", nil))
		if recGet.Code != http.StatusNotFound {
			t.Fatalf("GET /api/mcp status = %d, want 404", recGet.Code)
		}

		recPost := httptest.NewRecorder()
		r.ServeHTTP(recPost, httptest.NewRequest(http.MethodPost, "/api/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`)))
		if recPost.Code != http.StatusNotFound {
			t.Fatalf("POST /api/mcp (flag off) status = %d, want 404", recPost.Code)
		}
	})

	t.Run("MCP tool catalog invariant, PII minimisation, and JSON-RPC 2.0 handlers", func(t *testing.T) {
		if err := AssertNoForbiddenTools(); err != nil {
			t.Fatalf("AssertNoForbiddenTools failed: %v", err)
		}
		for _, bad := range []string{"score_aboriginality", "rank_applicants", "predict_outcome", "approve_decision", "determine_identity", "delete_application"} {
			if !IsForbiddenMCPToolName(bad) {
				t.Errorf("expected forbidden MCP tool name: %q", bad)
			}
		}

		sample := map[string]any{
			"id":              "app-1",
			"reference":       "APP-2026-0001",
			"applicantName":   "Jane Example",
			"proposedOutcome": "confirmed",
			"finalOutcome":    "confirmed",
			"status":          "decided",
		}
		minimised := MinimiseMCPValue(sample, false).(map[string]any)
		if _, exists := minimised["applicantName"]; exists {
			t.Fatalf("applicantName leaked without mcp:read-pii")
		}
		if _, exists := minimised["finalOutcome"]; exists {
			t.Fatalf("finalOutcome leaked without mcp:read-pii")
		}
		if minimised["reference"] != "APP-2026-0001" {
			t.Fatalf("non-PII reference was stripped")
		}

		withPII := MinimiseMCPValue(sample, true).(map[string]any)
		if withPII["applicantName"] != "Jane Example" {
			t.Fatalf("applicantName missing when mcp:read-pii granted")
		}

		h := NewHandler(Deps{Config: testConfig()})
		tc := &db.TenantContext{
			OrganisationID: db.NewUUIDv7(),
			UserID:         db.NewUUIDv7(),
			Permissions:    map[string]bool{string(permissions.PermMCPRead): true},
		}

		// initialize
		initResp := h.HandleMCPMessage(context.Background(), tc, JSONRPCRequest{
			JSONRPC: "2.0",
			ID:      json.RawMessage(`1`),
			Method:  "initialize",
		})
		if initResp == nil || initResp.Error != nil {
			t.Fatalf("initialize failed: %+v", initResp)
		}
		initResult := initResp.Result.(map[string]any)
		if initResult["protocolVersion"] != MCPProtocolVersion {
			t.Fatalf("protocolVersion = %v", initResult["protocolVersion"])
		}

		// tools/list
		listResp := h.HandleMCPMessage(context.Background(), tc, JSONRPCRequest{
			JSONRPC: "2.0",
			ID:      json.RawMessage(`2`),
			Method:  "tools/list",
		})
		if listResp == nil || listResp.Error != nil {
			t.Fatalf("tools/list failed: %+v", listResp)
		}
		tools := listResp.Result.(map[string]any)["tools"].([]MCPToolDef)
		if len(tools) != 6 {
			t.Fatalf("tools count = %d, want 6", len(tools))
		}

		// tools/call missing name -> -32602
		badCall := h.HandleMCPMessage(context.Background(), tc, JSONRPCRequest{
			JSONRPC: "2.0",
			ID:      json.RawMessage(`3`),
			Method:  "tools/call",
			Params:  json.RawMessage(`{}`),
		})
		if badCall == nil || badCall.Error == nil || badCall.Error.Code != -32602 {
			t.Fatalf("expected -32602, got %+v", badCall)
		}

		// tools/call without mcp scope -> isError: true
		noScopeTC := &db.TenantContext{OrganisationID: tc.OrganisationID, UserID: tc.UserID, Permissions: map[string]bool{}}
		deniedCall := h.HandleMCPMessage(context.Background(), noScopeTC, JSONRPCRequest{
			JSONRPC: "2.0",
			ID:      json.RawMessage(`4`),
			Method:  "tools/call",
			Params:  json.RawMessage(`{"name":"list_applications"}`),
		})
		if deniedCall == nil || deniedCall.Result.(map[string]any)["isError"] != true {
			t.Fatalf("expected isError=true for unscoped tool call, got %+v", deniedCall)
		}

		// notification (no id) for unknown method returns nil
		notifResp := h.HandleMCPMessage(context.Background(), tc, JSONRPCRequest{
			JSONRPC: "2.0",
			Method:  "notifications/initialized",
		})
		if notifResp != nil {
			t.Fatalf("expected nil response for notification, got %+v", notifResp)
		}
	})
}

func TestProtectedStaffRoutesRejectAnonymous(t *testing.T) {
	cfg := testConfig()
	auth := middleware.NewAuthenticator(nil, cfg)
	h := NewHandler(Deps{Config: cfg, Auth: auth})
	r := newTestRouter(h)

	id := db.NewUUIDv7()
	cases := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/keys"},
		{http.MethodPost, "/api/keys"},
		{http.MethodDelete, "/api/keys/" + id},
		{http.MethodGet, "/api/webhooks"},
		{http.MethodPost, "/api/webhooks"},
		{http.MethodDelete, "/api/webhooks/" + id},
		{http.MethodPost, "/api/webhooks/" + id + "/rotate"},
		{http.MethodGet, "/api/webhooks/" + id + "/deliveries"},
		{http.MethodPost, "/api/webhooks/" + id + "/deliveries/" + id + "/redeliver"},
		{http.MethodGet, "/api/sso/providers"},
		{http.MethodPost, "/api/sso/providers"},
		{http.MethodPatch, "/api/sso/providers/" + id},
		{http.MethodGet, "/api/scim/credentials"},
		{http.MethodPost, "/api/scim/credentials"},
		{http.MethodPost, "/api/scim/credentials/" + id + "/rotate"},
		{http.MethodDelete, "/api/scim/credentials/" + id},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{}`))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s anonymous status = %d, want 401", tc.method, tc.path, rec.Code)
		}
	}
}

type fakeStringIDRows struct {
	pgx.Rows
	ids  []string
	idx  int
	err  error
	done bool
}

func (r *fakeStringIDRows) Close()                                       { r.done = true }
func (r *fakeStringIDRows) Err() error                                   { return r.err }
func (r *fakeStringIDRows) CommandTag() pgconn.CommandTag                { return pgconn.NewCommandTag("DELETE") }
func (r *fakeStringIDRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *fakeStringIDRows) RawValues() [][]byte                          { return nil }
func (r *fakeStringIDRows) Conn() *pgx.Conn                              { return nil }
func (r *fakeStringIDRows) Values() ([]any, error)                       { return nil, nil }
func (r *fakeStringIDRows) Next() bool {
	if r.idx >= len(r.ids) {
		return false
	}
	r.idx++
	return true
}
func (r *fakeStringIDRows) Scan(dest ...any) error {
	if len(dest) != 1 {
		return errors.New("unexpected scan count")
	}
	p, ok := dest[0].(*string)
	if !ok {
		return errors.New("expected *string scan target")
	}
	*p = r.ids[r.idx-1]
	return nil
}

type fakeSCIMSessionQuerier struct {
	gotSQL  string
	gotArgs []any
	rows    pgx.Rows
	err     error
}

func (f *fakeSCIMSessionQuerier) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	f.gotSQL = sql
	f.gotArgs = append([]any(nil), args...)
	if f.err != nil {
		return nil, f.err
	}
	return f.rows, nil
}

func TestSCIMOrgScopedSessionRevocation(t *testing.T) {
	orgA := db.NewUUIDv7()
	orgB := db.NewUUIDv7()
	userID := db.NewUUIDv7()

	t.Run("policy scopes revocation to deactivated org and preserves other org sessions", func(t *testing.T) {
		if !ShouldRevokeSessionOnSCIMDeactivate(&orgA, orgA, true, false) {
			t.Fatal("session in deactivated org must be revoked")
		}
		if ShouldRevokeSessionOnSCIMDeactivate(&orgB, orgA, true, false) {
			t.Fatal("session in unrelated org must NOT be revoked")
		}
		if ShouldRevokeSessionOnSCIMDeactivate(&orgB, orgA, false, false) {
			t.Fatal("session in unrelated org must NEVER be revoked")
		}
		if ShouldRevokeSessionOnSCIMDeactivate(nil, orgA, true, false) {
			t.Fatal("org-less session must be preserved when user has another active membership")
		}
		if ShouldRevokeSessionOnSCIMDeactivate(nil, orgA, false, true) {
			t.Fatal("org-less session must be preserved for platform operators")
		}
		if !ShouldRevokeSessionOnSCIMDeactivate(nil, orgA, false, false) {
			t.Fatal("org-less session must be revoked when user has no other active memberships")
		}
	})

	t.Run("deleteOrgScopedSessions SQL filters by user_id and active_organisation_id", func(t *testing.T) {
		sessID1 := db.NewUUIDv7()
		sessID2 := db.NewUUIDv7()
		q := &fakeSCIMSessionQuerier{
			rows: &fakeStringIDRows{ids: []string{sessID1, sessID2}},
		}
		revoked, err := deleteOrgScopedSessions(context.Background(), q, userID, orgA)
		if err != nil {
			t.Fatalf("deleteOrgScopedSessions error: %v", err)
		}
		if len(revoked) != 2 || revoked[0] != sessID1 || revoked[1] != sessID2 {
			t.Fatalf("revoked = %v, want [%s %s]", revoked, sessID1, sessID2)
		}
		if len(q.gotArgs) != 2 || q.gotArgs[0] != userID || q.gotArgs[1] != orgA {
			t.Fatalf("args = %v, want [%s %s]", q.gotArgs, userID, orgA)
		}
		sqlLower := strings.ToLower(q.gotSQL)
		if !strings.Contains(sqlLower, "active_organisation_id = $2") {
			t.Fatalf("expected active_organisation_id = $2 scope in SQL:\n%s", q.gotSQL)
		}
		if !strings.Contains(sqlLower, "m.organisation_id <> $2") {
			t.Fatalf("expected other active membership guard for NULL active_organisation_id in SQL:\n%s", q.gotSQL)
		}
	})
}

func TestWebhookEventCatalogueContract(t *testing.T) {
	expected := []string{
		"application.submitted",
		"decision.finalised",
		"certificate.signed",
		"certificate.revoked",
		"form.response_submitted",
		"evidence.scan_infected",
	}

	if len(WebhookEvents) != len(expected) {
		t.Fatalf("len(WebhookEvents) = %d, want %d (%v)", len(WebhookEvents), len(expected), WebhookEvents)
	}
	seen := make(map[string]bool, len(WebhookEvents))
	for i, want := range expected {
		if WebhookEvents[i] != want {
			t.Errorf("WebhookEvents[%d] = %q, want %q", i, WebhookEvents[i], want)
		}
		if seen[want] {
			t.Errorf("duplicate event in WebhookEvents: %q", want)
		}
		seen[want] = true
		if !IsWebhookEvent(want) {
			t.Errorf("IsWebhookEvent(%q) = false, want true", want)
		}
	}

	for _, bad := range []string{"", "application.deleted", "certificate.issued", "evidence.clean", "*"} {
		if IsWebhookEvent(bad) {
			t.Errorf("IsWebhookEvent(%q) = true, want false", bad)
		}
	}

	publicResolver := func(_ context.Context, _ string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("93.184.216.34")}, nil
	}

	// All supported events including certificate.revoked are accepted and deduplicated.
	_, events, err := ValidateCreateWebhookInput(context.Background(), CreateWebhookInput{
		URL:    "https://hooks.example.org/events",
		Events: append(append([]string{}, expected...), "certificate.revoked"),
	}, "", publicResolver)
	if err != nil {
		t.Fatalf("ValidateCreateWebhookInput failed for supported events: %v", err)
	}
	if len(events) != len(expected) {
		t.Fatalf("deduplicated events len = %d, want %d (%v)", len(events), len(expected), events)
	}

	// Unknown event is rejected with 400 validation error.
	if _, _, err := ValidateCreateWebhookInput(context.Background(), CreateWebhookInput{
		URL:    "https://hooks.example.org/events",
		Events: []string{"certificate.revoked", "unknown.event"},
	}, "", publicResolver); err == nil {
		t.Fatal("expected error for unknown webhook event")
	}

	// Verify UI webhooks-panel.tsx EVENT_OPTIONS stays in exact parity with Go WebhookEvents.
	panelPath := filepath.Join("..", "..", "..", "..", "frontend", "src", "components", "staff-tools", "webhooks-panel.tsx")
	src, err := os.ReadFile(panelPath)
	if err != nil {
		t.Fatalf("read webhooks-panel.tsx for contract check: %v", err)
	}
	re := regexp.MustCompile(`\{\s*value:\s*'([^']+)',\s*label:`)
	matches := re.FindAllStringSubmatch(string(src), -1)
	var uiEvents []string
	for _, m := range matches {
		uiEvents = append(uiEvents, m[1])
	}
	if len(uiEvents) != len(WebhookEvents) {
		t.Fatalf("UI EVENT_OPTIONS = %v, Go WebhookEvents = %v", uiEvents, WebhookEvents)
	}
	for i, ev := range WebhookEvents {
		if uiEvents[i] != ev {
			t.Errorf("UI EVENT_OPTIONS[%d] = %q, want Go WebhookEvents[%d] = %q", i, uiEvents[i], i, ev)
		}
	}
}

type fakeWebhookDeliveryRows struct {
	pgx.Rows
	items []WebhookDeliveryView
	idx   int
	err   error
}

func (r *fakeWebhookDeliveryRows) Close()     {}
func (r *fakeWebhookDeliveryRows) Err() error { return r.err }
func (r *fakeWebhookDeliveryRows) CommandTag() pgconn.CommandTag {
	return pgconn.NewCommandTag("SELECT")
}
func (r *fakeWebhookDeliveryRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *fakeWebhookDeliveryRows) RawValues() [][]byte                          { return nil }
func (r *fakeWebhookDeliveryRows) Conn() *pgx.Conn                              { return nil }
func (r *fakeWebhookDeliveryRows) Values() ([]any, error)                       { return nil, nil }
func (r *fakeWebhookDeliveryRows) Next() bool {
	if r.idx >= len(r.items) {
		return false
	}
	r.idx++
	return true
}
func (r *fakeWebhookDeliveryRows) Scan(dest ...any) error {
	if len(dest) != 12 {
		return errors.New("unexpected scan count")
	}
	item := r.items[r.idx-1]
	*(dest[0].(*string)) = item.ID
	*(dest[1].(*string)) = item.OrganisationID
	*(dest[2].(*string)) = item.EndpointID
	*(dest[3].(*string)) = item.Event
	*(dest[4].(*json.RawMessage)) = item.Payload
	*(dest[5].(*string)) = item.Status
	*(dest[6].(*int)) = item.Attempts
	*(dest[7].(**int)) = item.LastResponseCode
	*(dest[8].(**string)) = item.LastError
	*(dest[9].(**time.Time)) = item.DeliveredAt
	*(dest[10].(*time.Time)) = item.CreatedAt
	*(dest[11].(*time.Time)) = item.UpdatedAt
	return nil
}

type fakeWebhookQuerier struct {
	gotSQL  string
	gotArgs []any
	rows    pgx.Rows
	err     error
}

func (f *fakeWebhookQuerier) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	f.gotSQL = sql
	f.gotArgs = append([]any(nil), args...)
	if f.err != nil {
		return nil, f.err
	}
	return f.rows, nil
}

func TestListWebhookDeliveriesPaginationLimit(t *testing.T) {
	// 1. Query parameter parsing & clamping
	cases := []struct {
		raw  string
		want int
	}{
		{"", DefaultWebhookDeliveriesLimit},
		{"abc", DefaultWebhookDeliveriesLimit},
		{"0", DefaultWebhookDeliveriesLimit},
		{"-10", DefaultWebhookDeliveriesLimit},
		{"1", 1},
		{"25", 25},
		{"50", 50},
		{"100", MaxWebhookDeliveriesLimit},
		{"9999", MaxWebhookDeliveriesLimit},
	}
	for _, tc := range cases {
		if got := parseWebhookDeliveriesLimit(tc.raw); got != tc.want {
			t.Errorf("parseWebhookDeliveriesLimit(%q) = %d, want %d", tc.raw, got, tc.want)
		}
	}

	// 2. Bounded SQL query verification
	orgID := db.NewUUIDv7()
	endpointID := db.NewUUIDv7()
	now := time.Now().UTC()
	code := 200
	sample := WebhookDeliveryView{
		ID:               db.NewUUIDv7(),
		OrganisationID:   orgID,
		EndpointID:       endpointID,
		Event:            "application.submitted",
		Payload:          json.RawMessage(`{"applicationId":"a1"}`),
		Status:           "delivered",
		Attempts:         1,
		LastResponseCode: &code,
		DeliveredAt:      &now,
		CreatedAt:        now,
		UpdatedAt:        now,
	}

	q := &fakeWebhookQuerier{
		rows: &fakeWebhookDeliveryRows{items: []WebhookDeliveryView{sample}},
	}
	got, err := listWebhookDeliveries(context.Background(), q, orgID, endpointID, 0)
	if err != nil {
		t.Fatalf("listWebhookDeliveries error: %v", err)
	}
	if len(got) != 1 || got[0].ID != sample.ID {
		t.Fatalf("got = %+v, want 1 delivery %s", got, sample.ID)
	}
	sqlLower := strings.ToLower(q.gotSQL)
	if !strings.Contains(sqlLower, "order by created_at desc") {
		t.Fatalf("expected ORDER BY created_at DESC in SQL:\n%s", q.gotSQL)
	}
	if !strings.Contains(sqlLower, "limit $3") {
		t.Fatalf("expected bounded LIMIT $3 in SQL:\n%s", q.gotSQL)
	}
	if len(q.gotArgs) != 3 || q.gotArgs[0] != orgID || q.gotArgs[1] != endpointID || q.gotArgs[2] != DefaultWebhookDeliveriesLimit {
		t.Fatalf("args = %v, want [%s %s %d]", q.gotArgs, orgID, endpointID, DefaultWebhookDeliveriesLimit)
	}

	// Oversized limit is clamped to MaxWebhookDeliveriesLimit.
	q2 := &fakeWebhookQuerier{rows: &fakeWebhookDeliveryRows{}}
	if _, err := listWebhookDeliveries(context.Background(), q2, orgID, endpointID, 5000); err != nil {
		t.Fatalf("listWebhookDeliveries clamp error: %v", err)
	}
	if len(q2.gotArgs) != 3 || q2.gotArgs[2] != MaxWebhookDeliveriesLimit {
		t.Fatalf("clamped limit arg = %v, want %d", q2.gotArgs, MaxWebhookDeliveriesLimit)
	}
}
