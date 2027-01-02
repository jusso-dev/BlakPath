package integrations

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jusso-dev/BlakPath/backend/internal/config"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
	"github.com/jusso-dev/BlakPath/backend/internal/tenantcrypto"
)

type recordedWebhookJob struct {
	orgID         string
	deliveryID    string
	correlationID string
}

type stubWebhookEnqueuer struct {
	mu   sync.Mutex
	jobs []recordedWebhookJob
	err  error
}

func (s *stubWebhookEnqueuer) EnqueueWebhookDelivery(_ context.Context, orgID, deliveryID, correlationID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.jobs = append(s.jobs, recordedWebhookJob{
		orgID:         orgID,
		deliveryID:    deliveryID,
		correlationID: correlationID,
	})
	return s.err
}

func (s *stubWebhookEnqueuer) snapshot() []recordedWebhookJob {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]recordedWebhookJob, len(s.jobs))
	copy(out, s.jobs)
	return out
}

type integrationsFixture struct {
	pool             *pgxpool.Pool
	cfg              *config.Config
	cryptoSvc        *tenantcrypto.Service
	enqueuer         *stubWebhookEnqueuer
	handler          *Handler
	router           chi.Router
	now              time.Time
	orgA             string
	orgB             string
	adminUserA       string
	nonAdminUserA    string
	adminUserB       string
	adminCookieA     string
	staleCookieA     string
	nonAdminCookieA  string
	adminCookieB     string
	orgAdminRoleID   string
	intakeRoleID     string
	caseRoleID       string
	cleanupUserIDs   []string
	cleanupOrgIDs    []string
	cleanupFlagIDs   []string
	cleanupDomainIDs []string
}

func setupIntegrationsFixture(t *testing.T, aiEnabled bool) *integrationsFixture {
	t.Helper()
	pool := openIntegrationsTestPool(t)
	ctx := context.Background()

	cfg := testConfig()
	cfg.AIFeaturesEnabled = aiEnabled
	cfg.MCPRateLimitPerMin = 20

	now := time.Now().UTC().Truncate(time.Second)

	orgA := db.NewUUIDv7()
	orgB := db.NewUUIDv7()
	adminUserA := db.NewUUIDv7()
	nonAdminUserA := db.NewUUIDv7()
	adminUserB := db.NewUUIDv7()

	f := &integrationsFixture{
		pool:           pool,
		cfg:            cfg,
		now:            now,
		orgA:           orgA,
		orgB:           orgB,
		adminUserA:     adminUserA,
		nonAdminUserA:  nonAdminUserA,
		adminUserB:     adminUserB,
		cleanupOrgIDs:  []string{orgA, orgB},
		cleanupUserIDs: []string{adminUserA, nonAdminUserA, adminUserB},
	}

	t.Cleanup(func() {
		bg := context.Background()
		if len(f.cleanupFlagIDs) > 0 {
			_, _ = pool.Exec(bg, `DELETE FROM feature_flags WHERE id = ANY($1::uuid[])`, f.cleanupFlagIDs)
		}
		if len(f.cleanupDomainIDs) > 0 {
			_, _ = pool.Exec(bg, `DELETE FROM organisation_domains WHERE id = ANY($1::uuid[])`, f.cleanupDomainIDs)
		}
		if len(f.cleanupOrgIDs) > 0 {
			_, _ = pool.Exec(bg, `DELETE FROM organisations WHERE id = ANY($1::uuid[])`, f.cleanupOrgIDs)
		}
		if len(f.cleanupUserIDs) > 0 {
			_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = ANY($1::uuid[])`, f.cleanupUserIDs)
		}
	})

	for _, o := range []struct {
		id, name string
	}{
		{orgA, "Integrations Org A"},
		{orgB, "Integrations Org B"},
	} {
		if _, err := pool.Exec(ctx,
			`INSERT INTO organisations (id, legal_name, slug, status) VALUES ($1, $2, $3, 'active')`,
			o.id, o.name, "int-"+o.id[len(o.id)-10:],
		); err != nil {
			t.Fatalf("insert org %s: %v", o.name, err)
		}
		if _, err := pool.Exec(ctx,
			`INSERT INTO organisation_keys (id, organisation_id, custody_mode, kms_key_arn, key_version, status, validation_status)
			 VALUES ($1, $2, 'blakpath_managed', $3, 1, 'active', 'passed')`,
			db.NewUUIDv7(), o.id, crypto.DevTenantKeyARN,
		); err != nil {
			t.Fatalf("insert organisation_keys %s: %v", o.name, err)
		}
	}

	// Look up global system role IDs.
	lookupRole := func(slug string) string {
		t.Helper()
		var id string
		if err := pool.QueryRow(ctx,
			`SELECT id FROM roles WHERE organisation_id IS NULL AND is_system = true AND slug = $1 LIMIT 1`,
			slug,
		).Scan(&id); err != nil {
			t.Fatalf("lookup system role %q: %v", slug, err)
		}
		return id
	}
	f.orgAdminRoleID = lookupRole(string(permissions.RoleOrganisationAdmin))
	f.intakeRoleID = lookupRole("intake-officer")
	f.caseRoleID = lookupRole("case-officer")

	insertUserWithMFA := func(userID, name, email string) {
		t.Helper()
		if _, err := pool.Exec(ctx,
			`INSERT INTO users (id, name, email, email_verified, two_factor_enabled) VALUES ($1, $2, $3, true, true)`,
			userID, name, email,
		); err != nil {
			t.Fatalf("insert user %s: %v", email, err)
		}
		if _, err := pool.Exec(ctx,
			`INSERT INTO two_factors (id, user_id, secret, backup_codes, verified) VALUES ($1, $2, 'totp-sec', '[]', true)`,
			db.NewUUIDv7(), userID,
		); err != nil {
			t.Fatalf("insert two_factors for %s: %v", email, err)
		}
	}

	insertUserWithMFA(adminUserA, "Admin A", "admin-a-"+adminUserA[len(adminUserA)-8:]+"@example.test")
	insertUserWithMFA(nonAdminUserA, "Intake A", "intake-a-"+nonAdminUserA[len(nonAdminUserA)-8:]+"@example.test")
	insertUserWithMFA(adminUserB, "Admin B", "admin-b-"+adminUserB[len(adminUserB)-8:]+"@example.test")

	insertMembership := func(orgID, userID string, roleIDs ...string) {
		t.Helper()
		mid := db.NewUUIDv7()
		if _, err := pool.Exec(ctx,
			`INSERT INTO memberships (id, organisation_id, user_id, status) VALUES ($1, $2, $3, 'active')`,
			mid, orgID, userID,
		); err != nil {
			t.Fatalf("insert membership: %v", err)
		}
		for _, roleID := range roleIDs {
			if _, err := pool.Exec(ctx,
				`INSERT INTO membership_roles (id, membership_id, role_id) VALUES ($1, $2, $3)`,
				db.NewUUIDv7(), mid, roleID,
			); err != nil {
				t.Fatalf("insert membership_role: %v", err)
			}
		}
	}

	insertMembership(orgA, adminUserA, f.orgAdminRoleID, f.intakeRoleID)
	insertMembership(orgA, nonAdminUserA, f.intakeRoleID)
	insertMembership(orgB, adminUserB, f.orgAdminRoleID, f.intakeRoleID)

	createSignedSession := func(userID, activeOrgID string, lastAuthAt time.Time) string {
		t.Helper()
		tok := "sess-" + db.NewUUIDv7()
		if _, err := pool.Exec(ctx,
			`INSERT INTO sessions (id, token, user_id, expires_at, active_organisation_id, last_authenticated_at, created_at, updated_at)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $7)`,
			db.NewUUIDv7(), tok, userID, now.Add(6*time.Hour), activeOrgID, lastAuthAt, now,
		); err != nil {
			t.Fatalf("insert session: %v", err)
		}
		return middleware.SignSessionToken(tok, cfg.BetterAuthSecret)
	}

	f.adminCookieA = createSignedSession(adminUserA, orgA, now)
	f.staleCookieA = createSignedSession(adminUserA, orgA, now.Add(-10*time.Minute))
	f.nonAdminCookieA = createSignedSession(nonAdminUserA, orgA, now)
	f.adminCookieB = createSignedSession(adminUserB, orgB, now)

	// Wire tenantcrypto with a local dev key provider.
	prov, err := crypto.NewLocalKeyProvider(crypto.DevLocalKey)
	if err != nil {
		t.Fatalf("NewLocalKeyProvider: %v", err)
	}
	f.cryptoSvc = tenantcrypto.NewService(pool, cfg, prov)
	f.enqueuer = &stubWebhookEnqueuer{}

	auth := middleware.NewAuthenticator(pool, cfg)
	auth.Now = func() time.Time { return f.now }

	store := middleware.NewMemoryCounterStore(func() time.Time { return f.now })
	limiter := middleware.NewRateLimiter(store, cfg)

	publicResolver := func(_ context.Context, host string) ([]net.IP, error) {
		if strings.HasSuffix(host, ".private.test") {
			return []net.IP{net.ParseIP("10.0.0.5")}, nil
		}
		return []net.IP{net.ParseIP("93.184.216.34")}, nil
	}

	f.handler = NewHandler(Deps{
		Pool:         pool,
		Config:       cfg,
		Auth:         auth,
		Limiter:      limiter,
		Crypto:       f.cryptoSvc,
		Enqueuer:     f.enqueuer,
		Now:          func() time.Time { return f.now },
		HostResolver: publicResolver,
	})
	f.router = newTestRouter(f.handler)
	return f
}

func (f *integrationsFixture) doStaff(method, path, cookie string, body any) *httptest.ResponseRecorder {
	var bodyReader *bytes.Reader
	if body == nil {
		bodyReader = bytes.NewReader(nil)
	} else if s, ok := body.(string); ok {
		bodyReader = bytes.NewReader([]byte(s))
	} else {
		b, _ := json.Marshal(body)
		bodyReader = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, bodyReader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != "" {
		req.AddCookie(&http.Cookie{
			Name:  middleware.SessionCookieName(f.cfg),
			Value: cookie,
		})
	}
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	return rec
}

func TestWebhooksLifecycleAndTenantIsolationIntegration(t *testing.T) {
	f := setupIntegrationsFixture(t, false)
	ctx := context.Background()

	// 1. Authorization & step-up enforcement.
	if rec := f.doStaff(http.MethodGet, "/api/webhooks", f.nonAdminCookieA, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin GET /api/webhooks = %d, want 403", rec.Code)
	}
	if rec := f.doStaff(http.MethodPost, "/api/webhooks", f.nonAdminCookieA, CreateWebhookInput{
		URL:    "https://hooks.example.org/cb",
		Events: []string{"application.submitted"},
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin POST /api/webhooks = %d, want 403", rec.Code)
	}
	if rec := f.doStaff(http.MethodPost, "/api/webhooks", f.staleCookieA, CreateWebhookInput{
		URL:    "https://hooks.example.org/cb",
		Events: []string{"application.submitted"},
	}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("stale step-up POST /api/webhooks = %d, want 401", rec.Code)
	}

	// 2. Reject SSRF URLs (HTTP, loopback, RFC1918, link-local, private DNS) & invalid events.
	badInputs := []struct {
		name string
		body any
	}{
		{"http scheme", CreateWebhookInput{URL: "http://hooks.example.org/cb", Events: []string{"application.submitted"}}},
		{"loopback IPv4", CreateWebhookInput{URL: "https://127.0.0.1/cb", Events: []string{"application.submitted"}}},
		{"localhost", CreateWebhookInput{URL: "https://localhost/cb", Events: []string{"application.submitted"}}},
		{"link-local IMDS", CreateWebhookInput{URL: "https://169.254.169.254/latest/meta-data", Events: []string{"application.submitted"}}},
		{"RFC1918 10/8", CreateWebhookInput{URL: "https://10.0.0.1/cb", Events: []string{"application.submitted"}}},
		{"RFC1918 192.168/16", CreateWebhookInput{URL: "https://192.168.1.10/cb", Events: []string{"application.submitted"}}},
		{"private DNS resolution", CreateWebhookInput{URL: "https://rebind.private.test/cb", Events: []string{"application.submitted"}}},
		{"invalid event", CreateWebhookInput{URL: "https://hooks.example.org/cb", Events: []string{"application.auto_approved"}}},
		{"empty events", CreateWebhookInput{URL: "https://hooks.example.org/cb", Events: []string{}}},
		{"malformed JSON", "{not-json"},
	}
	for _, tc := range badInputs {
		rec := f.doStaff(http.MethodPost, "/api/webhooks", f.adminCookieA, tc.body)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("POST /api/webhooks (%s) = %d, want 400: %s", tc.name, rec.Code, rec.Body.String())
		}
	}

	// 3. Valid HTTPS webhook creation returns signing secret once and stores sealed ciphertext.
	createRec := f.doStaff(http.MethodPost, "/api/webhooks", f.adminCookieA, CreateWebhookInput{
		URL:    "https://hooks.example.org/blakpath",
		Events: []string{"application.submitted", "decision.finalised", "application.submitted"},
	})
	if createRec.Code != http.StatusOK {
		t.Fatalf("POST /api/webhooks = %d: %s", createRec.Code, createRec.Body.String())
	}
	var created struct {
		ID     string   `json:"id"`
		URL    string   `json:"url"`
		Events []string `json:"events"`
		Secret string   `json:"secret"`
	}
	if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode create webhook: %v", err)
	}
	if !db.IsUUID(created.ID) || len(created.Secret) < 32 || len(created.Events) != 2 {
		t.Fatalf("unexpected created webhook: %+v", created)
	}

	// Verify DB row stores sealed envelope JSON, NOT plaintext secret.
	var storedSecret string
	if err := f.pool.QueryRow(ctx, `SELECT secret FROM webhook_endpoints WHERE id = $1`, created.ID).Scan(&storedSecret); err != nil {
		t.Fatalf("select stored webhook secret: %v", err)
	}
	if storedSecret == created.Secret || !strings.HasPrefix(storedSecret, `{"v":`) {
		t.Fatalf("stored webhook secret must be sealed ciphertext, got %q", storedSecret)
	}

	// 4. GET /api/webhooks lists Org A endpoint without secret; Org B sees empty list.
	listRecA := f.doStaff(http.MethodGet, "/api/webhooks", f.adminCookieA, nil)
	if listRecA.Code != http.StatusOK {
		t.Fatalf("GET /api/webhooks = %d: %s", listRecA.Code, listRecA.Body.String())
	}
	if strings.Contains(listRecA.Body.String(), created.Secret) || strings.Contains(listRecA.Body.String(), storedSecret) {
		t.Fatalf("GET /api/webhooks leaked secret: %s", listRecA.Body.String())
	}
	var listA struct {
		Items []WebhookEndpointView `json:"items"`
	}
	_ = json.Unmarshal(listRecA.Body.Bytes(), &listA)
	if len(listA.Items) != 1 || listA.Items[0].ID != created.ID || !listA.Items[0].Active {
		t.Fatalf("unexpected Org A webhooks: %+v", listA.Items)
	}

	listRecB := f.doStaff(http.MethodGet, "/api/webhooks", f.adminCookieB, nil)
	var listB struct {
		Items []WebhookEndpointView `json:"items"`
	}
	_ = json.Unmarshal(listRecB.Body.Bytes(), &listB)
	if listRecB.Code != http.StatusOK || len(listB.Items) != 0 {
		t.Fatalf("Org B saw Org A webhooks: code=%d items=%+v", listRecB.Code, listB.Items)
	}

	// 5. Rotate signing secret & cross-tenant rotation denial.
	if rec := f.doStaff(http.MethodPost, "/api/webhooks/"+created.ID+"/rotate", f.adminCookieB, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("Org B rotate Org A webhook = %d, want 403", rec.Code)
	}
	if rec := f.doStaff(http.MethodPost, "/api/webhooks/not-a-uuid/rotate", f.adminCookieA, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("invalid UUID rotate = %d, want 403", rec.Code)
	}
	rotRec := f.doStaff(http.MethodPost, "/api/webhooks/"+created.ID+"/rotate", f.adminCookieA, nil)
	if rotRec.Code != http.StatusOK {
		t.Fatalf("POST /api/webhooks/{id}/rotate = %d: %s", rotRec.Code, rotRec.Body.String())
	}
	var rotated struct {
		ID     string `json:"id"`
		Secret string `json:"secret"`
	}
	_ = json.Unmarshal(rotRec.Body.Bytes(), &rotated)
	if rotated.ID != created.ID || len(rotated.Secret) < 32 || rotated.Secret == created.Secret {
		t.Fatalf("unexpected rotated secret response: %+v", rotated)
	}

	// 6. EmitWebhookEvent enqueues deliveries for subscribed events only.
	if err := EmitWebhookEvent(ctx, f.pool, f.enqueuer, f.orgA, "unknown.event", map[string]any{"x": 1}, "corr-ignored"); err != nil {
		t.Fatalf("EmitWebhookEvent invalid event: %v", err)
	}
	if err := EmitWebhookEvent(ctx, f.pool, f.enqueuer, f.orgA, "certificate.revoked", map[string]any{"x": 2}, "corr-unsub"); err != nil {
		t.Fatalf("EmitWebhookEvent unsubscribed event: %v", err)
	}
	if len(f.enqueuer.snapshot()) != 0 {
		t.Fatalf("expected 0 enqueued jobs for invalid/unsubscribed events, got %d", len(f.enqueuer.snapshot()))
	}
	if err := EmitWebhookEvent(ctx, f.pool, f.enqueuer, f.orgA, "application.submitted", map[string]any{"applicationId": "app-1"}, "corr-1"); err != nil {
		t.Fatalf("EmitWebhookEvent subscribed event: %v", err)
	}
	jobs := f.enqueuer.snapshot()
	if len(jobs) != 1 || jobs[0].orgID != f.orgA || jobs[0].correlationID != "corr-1" {
		t.Fatalf("unexpected enqueued jobs: %+v", jobs)
	}
	pendingDeliveryID := jobs[0].deliveryID

	// Seed 60 additional settled deliveries so we can verify bounded listing (<= 50 default, <= 100 max).
	var settledDeliveryID string
	for i := 0; i < 60; i++ {
		did := db.NewUUIDv7()
		if i == 0 {
			settledDeliveryID = did
		}
		if _, err := f.pool.Exec(ctx,
			`INSERT INTO webhook_deliveries (id, organisation_id, endpoint_id, event, payload, status, attempts, last_response_code, last_error, created_at)
			 VALUES ($1, $2, $3, 'decision.finalised', '{"ok":false}'::jsonb, 'failed', 3, 502, 'bad gateway', $4)`,
			did, f.orgA, created.ID, f.now.Add(-time.Duration(i+1)*time.Minute),
		); err != nil {
			t.Fatalf("seed delivery %d: %v", i, err)
		}
	}

	// Default listing bounded to 50.
	delivRec := f.doStaff(http.MethodGet, "/api/webhooks/"+created.ID+"/deliveries", f.adminCookieA, nil)
	if delivRec.Code != http.StatusOK {
		t.Fatalf("GET /api/webhooks/{id}/deliveries = %d: %s", delivRec.Code, delivRec.Body.String())
	}
	var delivOut struct {
		Items []WebhookDeliveryView `json:"items"`
	}
	_ = json.Unmarshal(delivRec.Body.Bytes(), &delivOut)
	if len(delivOut.Items) != DefaultWebhookDeliveriesLimit {
		t.Fatalf("default deliveries len = %d, want %d", len(delivOut.Items), DefaultWebhookDeliveriesLimit)
	}
	// Clamped max limit returns all 61 deliveries (<= 100).
	delivMaxRec := f.doStaff(http.MethodGet, "/api/webhooks/"+created.ID+"/deliveries?limit=500", f.adminCookieA, nil)
	var delivMaxOut struct {
		Items []WebhookDeliveryView `json:"items"`
	}
	_ = json.Unmarshal(delivMaxRec.Body.Bytes(), &delivMaxOut)
	if len(delivMaxOut.Items) != 61 {
		t.Fatalf("clamped deliveries len = %d, want 61", len(delivMaxOut.Items))
	}

	// Cross-tenant: Org B cannot read Org A's deliveries.
	delivCross := f.doStaff(http.MethodGet, "/api/webhooks/"+created.ID+"/deliveries", f.adminCookieB, nil)
	var delivCrossOut struct {
		Items []WebhookDeliveryView `json:"items"`
	}
	_ = json.Unmarshal(delivCross.Body.Bytes(), &delivCrossOut)
	if delivCross.Code != http.StatusOK || len(delivCrossOut.Items) != 0 {
		t.Fatalf("Org B leaked Org A deliveries: code=%d len=%d", delivCross.Code, len(delivCrossOut.Items))
	}

	// 7. Redeliver settled delivery (and reject pending or cross-tenant redeliver).
	if rec := f.doStaff(http.MethodPost, "/api/webhooks/"+created.ID+"/deliveries/"+settledDeliveryID+"/redeliver", f.adminCookieB, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("Org B redeliver Org A delivery = %d, want 403", rec.Code)
	}
	if rec := f.doStaff(http.MethodPost, "/api/webhooks/"+created.ID+"/deliveries/"+pendingDeliveryID+"/redeliver", f.adminCookieA, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("redeliver already-pending delivery = %d, want 403", rec.Code)
	}
	redelivRec := f.doStaff(http.MethodPost, "/api/webhooks/"+created.ID+"/deliveries/"+settledDeliveryID+"/redeliver", f.adminCookieA, nil)
	if redelivRec.Code != http.StatusAccepted {
		t.Fatalf("POST redeliver = %d: %s", redelivRec.Code, redelivRec.Body.String())
	}
	var redelivOut struct {
		ID       string `json:"id"`
		Status   string `json:"status"`
		Attempts int    `json:"attempts"`
	}
	_ = json.Unmarshal(redelivRec.Body.Bytes(), &redelivOut)
	if redelivOut.ID != settledDeliveryID || redelivOut.Status != "pending" || redelivOut.Attempts != 0 {
		t.Fatalf("unexpected redeliver output: %+v", redelivOut)
	}
	if got := f.enqueuer.snapshot(); len(got) != 2 || got[1].deliveryID != settledDeliveryID {
		t.Fatalf("expected redeliver to enqueue delivery %s, got %+v", settledDeliveryID, got)
	}

	// 8. Delete endpoint & cross-tenant delete denial.
	if rec := f.doStaff(http.MethodDelete, "/api/webhooks/"+created.ID, f.adminCookieB, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("Org B delete Org A webhook = %d, want 403", rec.Code)
	}
	if rec := f.doStaff(http.MethodDelete, "/api/webhooks/bad-id", f.adminCookieA, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("invalid UUID delete webhook = %d, want 403", rec.Code)
	}
	delRec := f.doStaff(http.MethodDelete, "/api/webhooks/"+created.ID, f.adminCookieA, nil)
	if delRec.Code != http.StatusOK {
		t.Fatalf("DELETE /api/webhooks/{id} = %d: %s", delRec.Code, delRec.Body.String())
	}
	// Second delete returns 403; list is now empty; redeliver on deleted endpoint returns 403.
	if rec := f.doStaff(http.MethodDelete, "/api/webhooks/"+created.ID, f.adminCookieA, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("second delete = %d, want 403", rec.Code)
	}
	if rec := f.doStaff(http.MethodPost, "/api/webhooks/"+created.ID+"/deliveries/"+settledDeliveryID+"/redeliver", f.adminCookieA, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("redeliver on deleted endpoint = %d, want 403", rec.Code)
	}
	afterDelList := f.doStaff(http.MethodGet, "/api/webhooks", f.adminCookieA, nil)
	var afterDel struct {
		Items []WebhookEndpointView `json:"items"`
	}
	_ = json.Unmarshal(afterDelList.Body.Bytes(), &afterDel)
	if len(afterDel.Items) != 0 {
		t.Fatalf("expected 0 active webhooks after delete, got %d", len(afterDel.Items))
	}
}

func TestAPIKeysLifecycleAuthAndTenantIsolationIntegration(t *testing.T) {
	f := setupIntegrationsFixture(t, false)
	ctx := context.Background()

	// 1. Non-admin denied; stale step-up rejected; privilege ceiling enforced.
	if rec := f.doStaff(http.MethodGet, "/api/keys", f.nonAdminCookieA, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin GET /api/keys = %d, want 403", rec.Code)
	}
	if rec := f.doStaff(http.MethodPost, "/api/keys", f.staleCookieA, CreateAPIKeyInput{
		Name:   "stale-key",
		Scopes: []string{string(permissions.PermApplicationReadAny)},
	}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("stale step-up POST /api/keys = %d, want 401", rec.Code)
	}
	if rec := f.doStaff(http.MethodPost, "/api/keys", f.adminCookieA, CreateAPIKeyInput{
		Name:   "escalated-key",
		Scopes: []string{string(permissions.PermDecisionFinalise)},
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("privilege ceiling POST /api/keys = %d, want 403", rec.Code)
	}

	// 2. Create API key returns plaintext secret once; DB stores SHA-256 hash only.
	expDays := 30
	createRec := f.doStaff(http.MethodPost, "/api/keys", f.adminCookieA, CreateAPIKeyInput{
		Name:          "Org A Case Reader",
		Scopes:        []string{string(permissions.PermApplicationReadAny)},
		ExpiresInDays: &expDays,
	})
	if createRec.Code != http.StatusOK {
		t.Fatalf("POST /api/keys = %d: %s", createRec.Code, createRec.Body.String())
	}
	var created struct {
		ID     string `json:"id"`
		Name   string `json:"name"`
		Prefix string `json:"prefix"`
		Key    string `json:"key"`
	}
	if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode create key: %v", err)
	}
	if !db.IsUUID(created.ID) || !crypto.LooksLikeAPIKey(created.Key) || !strings.HasPrefix(created.Key, created.Prefix) {
		t.Fatalf("unexpected created key: %+v", created)
	}

	var storedHash string
	var lastUsedBefore *time.Time
	if err := f.pool.QueryRow(ctx, `SELECT key_hash, last_used_at FROM api_keys WHERE id = $1`, created.ID).Scan(&storedHash, &lastUsedBefore); err != nil {
		t.Fatalf("select api_keys row: %v", err)
	}
	if storedHash != crypto.SHA256Hex(created.Key) || storedHash == created.Key {
		t.Fatalf("api_keys.key_hash mismatch: got %q, want sha256", storedHash)
	}
	if lastUsedBefore != nil {
		t.Fatalf("expected nil last_used_at before first use, got %v", lastUsedBefore)
	}

	// 3. List API keys never exposes plaintext key or hash; Org B cannot see Org A's key.
	listRecA := f.doStaff(http.MethodGet, "/api/keys", f.adminCookieA, nil)
	if listRecA.Code != http.StatusOK {
		t.Fatalf("GET /api/keys = %d: %s", listRecA.Code, listRecA.Body.String())
	}
	if strings.Contains(listRecA.Body.String(), created.Key) || strings.Contains(listRecA.Body.String(), storedHash) {
		t.Fatalf("GET /api/keys leaked raw key or hash: %s", listRecA.Body.String())
	}
	listRecB := f.doStaff(http.MethodGet, "/api/keys", f.adminCookieB, nil)
	var listB struct {
		Items []APIKeyView `json:"items"`
	}
	_ = json.Unmarshal(listRecB.Body.Bytes(), &listB)
	if listRecB.Code != http.StatusOK || len(listB.Items) != 0 {
		t.Fatalf("Org B saw Org A keys: code=%d items=%+v", listRecB.Code, listB.Items)
	}

	// 4. Authenticate via ResolveAPIKey and verify last_used_at updates.
	reqAuth := httptest.NewRequest(http.MethodGet, "/api/v1/applications", nil)
	reqAuth.Header.Set("Authorization", "Bearer "+created.Key)
	tc, err := f.handler.ResolveAPIKey(ctx, reqAuth, middleware.RequestLimits.API)
	if err != nil {
		t.Fatalf("ResolveAPIKey valid key failed: %v", err)
	}
	if tc.OrganisationID != f.orgA || !tc.HasPermission(string(permissions.PermApplicationReadAny)) || tc.HasPermission(string(permissions.PermMeetingPackAccess)) {
		t.Fatalf("unexpected TenantContext from ResolveAPIKey: org=%s perms=%+v", tc.OrganisationID, tc.Permissions)
	}
	var lastUsedAfter *time.Time
	if err := f.pool.QueryRow(ctx, `SELECT last_used_at FROM api_keys WHERE id = $1`, created.ID).Scan(&lastUsedAfter); err != nil {
		t.Fatalf("query last_used_at: %v", err)
	}
	if lastUsedAfter == nil {
		t.Fatal("expected last_used_at to be updated after ResolveAPIKey")
	}

	// 5. Verify scope enforcement & tenant isolation on /api/v1/applications & /api/v1/applications/{id}.
	appA1 := db.NewUUIDv7()
	appA2 := db.NewUUIDv7()
	appB1 := db.NewUUIDv7()
	bidxKeyA, err := f.cryptoSvc.BlindIndexKey(ctx, f.orgA)
	if err != nil {
		t.Fatalf("BlindIndexKey: %v", err)
	}
	sealedNameA1, err := f.cryptoSvc.SealField(ctx, f.orgA, "applications", "applicant_name", appA1, "Kylie Wiradjuri")
	if err != nil {
		t.Fatalf("SealField: %v", err)
	}
	refA1 := "APP-KEY-001"
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO applications (id, organisation_id, reference, applicant_name, status, priority, reference_bidx, applicant_name_bidx, applicant_name_token_bidx, created_at)
		VALUES
			($1, $4, $6, $7, 'submitted', 'normal', $8, $9, $10, $11),
			($2, $4, 'APP-KEY-002', 'Second Applicant', 'in_review', 'high', NULL, NULL, NULL, $12),
			($3, $5, 'APP-ORGB-001', 'Org B Private Applicant', 'submitted', 'normal', NULL, NULL, NULL, $11)
	`,
		appA1, appA2, appB1, f.orgA, f.orgB, refA1, sealedNameA1,
		crypto.BlindIndex(bidxKeyA, refA1),
		crypto.BlindIndex(bidxKeyA, "Kylie Wiradjuri"),
		[]string{crypto.BlindIndex(bidxKeyA, "kylie"), crypto.BlindIndex(bidxKeyA, "wiradjuri")},
		f.now.Add(-2*time.Hour), f.now.Add(-1*time.Hour),
	); err != nil {
		t.Fatalf("seed applications: %v", err)
	}

	callWithKey := func(path, rawKey string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("Authorization", "Bearer "+rawKey)
		rec := httptest.NewRecorder()
		f.router.ServeHTTP(rec, r)
		return rec
	}

	// List Org A applications with blind-index search `q=kylie` and status filter.
	recSearch := callWithKey("/api/v1/applications?q=kylie&status=submitted", created.Key)
	if recSearch.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/applications?q=kylie = %d: %s", recSearch.Code, recSearch.Body.String())
	}
	var appList ListApplicationsResult
	_ = json.Unmarshal(recSearch.Body.Bytes(), &appList)
	if len(appList.Items) != 1 || appList.Items[0].ID != appA1 {
		t.Fatalf("unexpected search result: %+v", appList)
	}
	// Regression test for Bug #4: real enum status `in_review` works, obsolete `under_review` yields 400 (not 500).
	if recInRev := callWithKey("/api/v1/applications?status=in_review", created.Key); recInRev.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/applications?status=in_review = %d: %s", recInRev.Code, recInRev.Body.String())
	}
	if recBadStatus := callWithKey("/api/v1/applications?status=under_review", created.Key); recBadStatus.Code != http.StatusBadRequest {
		t.Fatalf("GET /api/v1/applications?status=under_review = %d, want 400", recBadStatus.Code)
	}

	// Cursor pagination across Org A applications excludes Org B.
	recPage1 := callWithKey("/api/v1/applications?limit=1", created.Key)
	var p1 ListApplicationsResult
	_ = json.Unmarshal(recPage1.Body.Bytes(), &p1)
	if len(p1.Items) != 1 || p1.Items[0].ID != appA2 || p1.NextCursor == nil {
		t.Fatalf("unexpected page 1: %+v", p1)
	}
	recPage2 := callWithKey("/api/v1/applications?limit=1&cursor="+*p1.NextCursor, created.Key)
	var p2 ListApplicationsResult
	_ = json.Unmarshal(recPage2.Body.Bytes(), &p2)
	if len(p2.Items) != 1 || p2.Items[0].ID != appA1 || p2.NextCursor != nil {
		t.Fatalf("unexpected page 2: %+v", p2)
	}

	// GET /api/v1/applications/{id} decrypts applicantName for Org A, denies Org B (403).
	recDetail := callWithKey("/api/v1/applications/"+appA1, created.Key)
	if recDetail.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/applications/{id} = %d: %s", recDetail.Code, recDetail.Body.String())
	}
	var detail V1ApplicationDetail
	_ = json.Unmarshal(recDetail.Body.Bytes(), &detail)
	if detail.ID != appA1 || detail.ApplicantName != "Kylie Wiradjuri" {
		t.Fatalf("unexpected detail: %+v", detail)
	}
	if recCross := callWithKey("/api/v1/applications/"+appB1, created.Key); recCross.Code != http.StatusForbidden {
		t.Fatalf("cross-tenant GET /api/v1/applications/{orgB_app} = %d, want 403", recCross.Code)
	}

	// Scope enforcement: key with application:read-any cannot access /api/v1/meetings (403).
	if recScope := callWithKey("/api/v1/meetings", created.Key); recScope.Code != http.StatusForbidden {
		t.Fatalf("unscoped GET /api/v1/meetings = %d, want 403", recScope.Code)
	}

	// 6. Revoke API key: cross-tenant denied (403), Org A revoke succeeds, revoked key immediately fails auth (401).
	if rec := f.doStaff(http.MethodDelete, "/api/keys/"+created.ID, f.adminCookieB, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("Org B delete Org A key = %d, want 403", rec.Code)
	}
	if rec := f.doStaff(http.MethodDelete, "/api/keys/not-a-uuid", f.adminCookieA, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("invalid UUID delete key = %d, want 403", rec.Code)
	}
	revRec := f.doStaff(http.MethodDelete, "/api/keys/"+created.ID, f.adminCookieA, nil)
	if revRec.Code != http.StatusOK {
		t.Fatalf("DELETE /api/keys/{id} = %d: %s", revRec.Code, revRec.Body.String())
	}
	if _, err := f.handler.ResolveAPIKey(ctx, reqAuth, middleware.RequestLimits.API); err == nil {
		t.Fatal("revoked API key must immediately fail ResolveAPIKey")
	}
	if recAfterRevoke := callWithKey("/api/v1/applications", created.Key); recAfterRevoke.Code != http.StatusUnauthorized {
		t.Fatalf("revoked key GET /api/v1/applications = %d, want 401", recAfterRevoke.Code)
	}
	// Second revoke returns 403.
	if rec := f.doStaff(http.MethodDelete, "/api/keys/"+created.ID, f.adminCookieA, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("second delete revoked key = %d, want 403", rec.Code)
	}

	// 7. Expired key fails ResolveAPIKey with 401.
	expRec := f.doStaff(http.MethodPost, "/api/keys", f.adminCookieA, CreateAPIKeyInput{
		Name:   "Will Expire",
		Scopes: []string{string(permissions.PermApplicationReadAny)},
	})
	var expCreated struct {
		ID  string `json:"id"`
		Key string `json:"key"`
	}
	_ = json.Unmarshal(expRec.Body.Bytes(), &expCreated)
	if _, err := f.pool.Exec(ctx, `UPDATE api_keys SET expires_at = $1 WHERE id = $2`, f.now.Add(-time.Minute), expCreated.ID); err != nil {
		t.Fatalf("backdate expires_at: %v", err)
	}
	reqExp := httptest.NewRequest(http.MethodGet, "/api/v1/applications", nil)
	reqExp.Header.Set("Authorization", "Bearer "+expCreated.Key)
	if _, err := f.handler.ResolveAPIKey(ctx, reqExp, middleware.RequestLimits.API); err == nil {
		t.Fatal("expired API key must fail ResolveAPIKey")
	}
}

func TestSCIMCredentialsAndProvisioningIntegration(t *testing.T) {
	f := setupIntegrationsFixture(t, false)
	ctx := context.Background()

	// 1. SCIM credential CRUD (non-admin denied, create, list, rotate, delete, cross-tenant denied).
	if rec := f.doStaff(http.MethodGet, "/api/scim/credentials", f.nonAdminCookieA, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin GET /api/scim/credentials = %d, want 403", rec.Code)
	}
	if rec := f.doStaff(http.MethodPost, "/api/scim/credentials", f.adminCookieA, CreateSCIMCredentialInput{
		Name: "",
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty name POST /api/scim/credentials = %d, want 400", rec.Code)
	}

	credRecA := f.doStaff(http.MethodPost, "/api/scim/credentials", f.adminCookieA, CreateSCIMCredentialInput{
		Name:                   "Okta Org A",
		AllowOrganisationAdmin: false,
	})
	if credRecA.Code != http.StatusOK {
		t.Fatalf("POST /api/scim/credentials = %d: %s", credRecA.Code, credRecA.Body.String())
	}
	var credA struct {
		ID                     string `json:"id"`
		Name                   string `json:"name"`
		Prefix                 string `json:"prefix"`
		AllowOrganisationAdmin bool   `json:"allowOrganisationAdmin"`
		Token                  string `json:"token"`
	}
	_ = json.Unmarshal(credRecA.Body.Bytes(), &credA)
	if !db.IsUUID(credA.ID) || !crypto.LooksLikeSCIMToken(credA.Token) {
		t.Fatalf("unexpected SCIM credential: %+v", credA)
	}

	// List hides token/hash; Org B sees none.
	listCredA := f.doStaff(http.MethodGet, "/api/scim/credentials", f.adminCookieA, nil)
	if listCredA.Code != http.StatusOK || strings.Contains(listCredA.Body.String(), credA.Token) {
		t.Fatalf("GET /api/scim/credentials failed or leaked token: %d %s", listCredA.Code, listCredA.Body.String())
	}
	listCredB := f.doStaff(http.MethodGet, "/api/scim/credentials", f.adminCookieB, nil)
	var listCredBOut struct {
		Items []SCIMCredentialView `json:"items"`
	}
	_ = json.Unmarshal(listCredB.Body.Bytes(), &listCredBOut)
	if len(listCredBOut.Items) != 0 {
		t.Fatalf("Org B saw Org A SCIM credentials: %+v", listCredBOut.Items)
	}

	// Rotate SCIM credential: cross-tenant denied, Org A rotate succeeds and revokes old token.
	if rec := f.doStaff(http.MethodPost, "/api/scim/credentials/"+credA.ID+"/rotate", f.adminCookieB, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("Org B rotate Org A SCIM credential = %d, want 403", rec.Code)
	}
	rotCredRec := f.doStaff(http.MethodPost, "/api/scim/credentials/"+credA.ID+"/rotate", f.adminCookieA, nil)
	if rotCredRec.Code != http.StatusOK {
		t.Fatalf("rotate SCIM credential = %d: %s", rotCredRec.Code, rotCredRec.Body.String())
	}
	var rotatedCredA struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	_ = json.Unmarshal(rotCredRec.Body.Bytes(), &rotatedCredA)
	if rotatedCredA.ID == credA.ID || rotatedCredA.Token == credA.Token {
		t.Fatalf("rotate did not produce a fresh SCIM credential: %+v", rotatedCredA)
	}

	// Create Org B SCIM credential to test cross-org bearer rejection.
	credRecB := f.doStaff(http.MethodPost, "/api/scim/credentials", f.adminCookieB, CreateSCIMCredentialInput{
		Name: "Entra Org B",
	})
	var credB struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	_ = json.Unmarshal(credRecB.Body.Bytes(), &credB)

	doSCIM := func(method, path, bearer string, body any) *httptest.ResponseRecorder {
		var rdr *bytes.Reader
		if body == nil {
			rdr = bytes.NewReader(nil)
		} else {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		}
		req := httptest.NewRequest(method, path, rdr)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		rec := httptest.NewRecorder()
		f.router.ServeHTTP(rec, req)
		return rec
	}

	scimPathA := "/api/scim/v2/" + f.orgA + "/Users"

	// 2. Invalid bearer, revoked old token, wrong org token, non-UUID orgId -> RFC 7644 403.
	for _, tc := range []struct {
		name   string
		path   string
		bearer string
	}{
		{"missing bearer", scimPathA, ""},
		{"garbage bearer", scimPathA, "not-a-scim-token"},
		{"revoked pre-rotation token", scimPathA, credA.Token},
		{"Org B token against Org A path", scimPathA, credB.Token},
		{"non-UUID orgId", "/api/scim/v2/not-a-uuid/Users", rotatedCredA.Token},
	} {
		rec := doSCIM(http.MethodPost, tc.path, tc.bearer, map[string]any{"userName": "probe@example.test"})
		if rec.Code != http.StatusForbidden {
			t.Errorf("SCIM %s = %d, want 403: %s", tc.name, rec.Code, rec.Body.String())
		}
		var env SCIMErrorEnvelope
		_ = json.Unmarshal(rec.Body.Bytes(), &env)
		if len(env.Schemas) != 1 || env.Schemas[0] != SCIMErrorSchema {
			t.Errorf("SCIM %s missing RFC 7644 schema: %+v", tc.name, env)
		}
	}

	// 3. Feature flag scim=false denies provisioning without user enumeration.
	flagID := db.NewUUIDv7()
	f.cleanupFlagIDs = append(f.cleanupFlagIDs, flagID)
	if _, err := f.pool.Exec(ctx,
		`INSERT INTO feature_flags (id, organisation_id, key, enabled) VALUES ($1, $2, 'scim', false)`,
		flagID, f.orgA,
	); err != nil {
		t.Fatalf("insert scim=false feature flag: %v", err)
	}
	recFlagOff1 := doSCIM(http.MethodPost, scimPathA, rotatedCredA.Token, map[string]any{"userName": "nonexistent@example.test"})
	recFlagOff2 := doSCIM(http.MethodDelete, scimPathA+"?userName=nonexistent@example.test", rotatedCredA.Token, nil)
	if recFlagOff1.Code != http.StatusForbidden || recFlagOff2.Code != http.StatusForbidden {
		t.Fatalf("SCIM disabled via feature_flags must return 403, got POST=%d DELETE=%d", recFlagOff1.Code, recFlagOff2.Code)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE feature_flags SET enabled = true WHERE id = $1`, flagID); err != nil {
		t.Fatalf("enable scim feature flag: %v", err)
	}

	// 4. POST /api/scim/v2/{orgId}/Users provisions user, assigns system role (Bug #1 regression!),
	// ignores organisation-admin (not allowed on this credential), and withdraws pending invitations.
	provisionEmail := "scim-member-" + db.NewUUIDv7()[len(db.NewUUIDv7())-8:] + "@example.test"
	invID := db.NewUUIDv7()
	if _, err := f.pool.Exec(ctx,
		`INSERT INTO membership_invitations (id, organisation_id, email, role_id, token_hash, status, expires_at)
		 VALUES ($1, $2, $3, $4, $5, 'pending', $6)`,
		invID, f.orgA, provisionEmail, f.intakeRoleID, crypto.SHA256Hex("inv-"+invID), f.now.Add(24*time.Hour),
	); err != nil {
		t.Fatalf("seed pending invitation: %v", err)
	}

	postRec := doSCIM(http.MethodPost, scimPathA, rotatedCredA.Token, map[string]any{
		"userName": strings.ToUpper(provisionEmail[:1]) + provisionEmail[1:],
		"active":   true,
		"name": map[string]string{
			"givenName":  "Aunty",
			"familyName": "Provisioned",
		},
		"groups": []map[string]string{
			{"display": "Case-Officer"},
			{"display": "organisation-admin"}, // must be ignored since allowOrganisationAdmin=false
			{"display": "platform-operator"},  // must ALWAYS be ignored
		},
	})
	if postRec.Code != http.StatusCreated {
		t.Fatalf("POST SCIM Users = %d: %s", postRec.Code, postRec.Body.String())
	}
	var postOut struct {
		Schemas  []string `json:"schemas"`
		ID       string   `json:"id"`
		UserName string   `json:"userName"`
		Active   bool     `json:"active"`
	}
	_ = json.Unmarshal(postRec.Body.Bytes(), &postOut)
	if !db.IsUUID(postOut.ID) || postOut.UserName != provisionEmail || !postOut.Active {
		t.Fatalf("unexpected POST SCIM response: %+v", postOut)
	}

	var provUserID string
	if err := f.pool.QueryRow(ctx, `SELECT id FROM users WHERE email = $1`, provisionEmail).Scan(&provUserID); err != nil {
		t.Fatalf("lookup provisioned user: %v", err)
	}
	f.cleanupUserIDs = append(f.cleanupUserIDs, provUserID)

	// Verify system role case-officer was ACTUALLY assigned (regression test for replaceSCIMRoles system role bug).
	roleRows, err := f.pool.Query(ctx, `
		SELECT r.slug FROM membership_roles mr
		INNER JOIN roles r ON r.id = mr.role_id
		WHERE mr.membership_id = $1
	`, postOut.ID)
	if err != nil {
		t.Fatalf("query assigned roles: %v", err)
	}
	var assignedSlugs []string
	for roleRows.Next() {
		var s string
		_ = roleRows.Scan(&s)
		assignedSlugs = append(assignedSlugs, s)
	}
	roleRows.Close()
	if len(assignedSlugs) != 1 || assignedSlugs[0] != "case-officer" {
		t.Fatalf("assigned SCIM roles = %v, want [case-officer]", assignedSlugs)
	}

	// Verify pending invitation was withdrawn.
	var invStatus string
	if err := f.pool.QueryRow(ctx, `SELECT status FROM membership_invitations WHERE id = $1`, invID).Scan(&invStatus); err != nil {
		t.Fatalf("query invitation status: %v", err)
	}
	if invStatus != "revoked" {
		t.Fatalf("pending invitation status = %q, want revoked", invStatus)
	}

	// 5. Give provisioned user an active membership in Org B + 3 sessions (Org A, Org B, org-less).
	// PATCH active=false in Org A must revoke ONLY Org A session while keeping Org B and org-less sessions intact!
	if _, err := f.pool.Exec(ctx,
		`INSERT INTO memberships (id, organisation_id, user_id, status) VALUES ($1, $2, $3, 'active')`,
		db.NewUUIDv7(), f.orgB, provUserID,
	); err != nil {
		t.Fatalf("insert Org B membership for SCIM user: %v", err)
	}
	sessOrgA := db.NewUUIDv7()
	sessOrgB := db.NewUUIDv7()
	sessOrgLess := db.NewUUIDv7()
	for _, s := range []struct {
		id    string
		orgID *string
	}{
		{sessOrgA, &f.orgA},
		{sessOrgB, &f.orgB},
		{sessOrgLess, nil},
	} {
		if _, err := f.pool.Exec(ctx,
			`INSERT INTO sessions (id, token, user_id, expires_at, active_organisation_id) VALUES ($1, $2, $3, $4, $5)`,
			s.id, "tok-"+s.id, provUserID, f.now.Add(4*time.Hour), s.orgID,
		); err != nil {
			t.Fatalf("insert test session %s: %v", s.id, err)
		}
	}

	patchDeact := doSCIM(http.MethodPatch, scimPathA, rotatedCredA.Token, map[string]any{
		"userName": provisionEmail,
		"Operations": []map[string]any{
			{"op": "replace", "path": "active", "value": false},
		},
	})
	if patchDeact.Code != http.StatusOK {
		t.Fatalf("PATCH deactivate SCIM user = %d: %s", patchDeact.Code, patchDeact.Body.String())
	}

	sessionExists := func(sid string) bool {
		var exists bool
		_ = f.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM sessions WHERE id = $1)`, sid).Scan(&exists)
		return exists
	}
	if sessionExists(sessOrgA) {
		t.Fatal("Org A session MUST be revoked on SCIM deactivate")
	}
	if !sessionExists(sessOrgB) {
		t.Fatal("Org B session MUST remain intact when Org A deactivates user via SCIM")
	}
	if !sessionExists(sessOrgLess) {
		t.Fatal("Org-less session MUST remain intact when user still has active membership in Org B")
	}

	var statusAfterPatch string
	_ = f.pool.QueryRow(ctx, `SELECT status FROM memberships WHERE id = $1`, postOut.ID).Scan(&statusAfterPatch)
	if statusAfterPatch != "suspended" {
		t.Fatalf("membership status after PATCH active=false = %q, want suspended", statusAfterPatch)
	}

	// Reinstate suspended member via PATCH active=true.
	patchReinstate := doSCIM(http.MethodPatch, scimPathA, rotatedCredA.Token, map[string]any{
		"userName": provisionEmail,
		"active":   true,
	})
	if patchReinstate.Code != http.StatusOK {
		t.Fatalf("PATCH reinstate = %d: %s", patchReinstate.Code, patchReinstate.Body.String())
	}

	// 6. Last-active-administrator guard: sole org-admin cannot be suspended or deleted via SCIM.
	var adminAEmail string
	_ = f.pool.QueryRow(ctx, `SELECT email FROM users WHERE id = $1`, f.adminUserA).Scan(&adminAEmail)
	if rec := doSCIM(http.MethodPatch, scimPathA, rotatedCredA.Token, map[string]any{
		"userName": adminAEmail,
		"active":   false,
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("SCIM deactivate sole org admin = %d, want 403", rec.Code)
	}
	if rec := doSCIM(http.MethodDelete, scimPathA+"?userName="+adminAEmail, rotatedCredA.Token, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("SCIM delete sole org admin = %d, want 403", rec.Code)
	}

	// 7. DELETE /api/scim/v2/{orgId}/Users?userName=... deprovisions & revokes Org A sessions while keeping Org B session intact.
	sessOrgA2 := db.NewUUIDv7()
	if _, err := f.pool.Exec(ctx,
		`INSERT INTO sessions (id, token, user_id, expires_at, active_organisation_id) VALUES ($1, $2, $3, $4, $5)`,
		sessOrgA2, "tok-"+sessOrgA2, provUserID, f.now.Add(4*time.Hour), f.orgA,
	); err != nil {
		t.Fatalf("insert sessOrgA2: %v", err)
	}

	delRec := doSCIM(http.MethodDelete, scimPathA+"?userName="+provisionEmail, rotatedCredA.Token, nil)
	if delRec.Code != http.StatusNoContent {
		t.Fatalf("DELETE SCIM user = %d: %s", delRec.Code, delRec.Body.String())
	}
	if sessionExists(sessOrgA2) {
		t.Fatal("Org A session MUST be revoked on SCIM DELETE")
	}
	if !sessionExists(sessOrgB) {
		t.Fatal("Org B session MUST remain intact on Org A SCIM DELETE")
	}

	var statusAfterDel string
	_ = f.pool.QueryRow(ctx, `SELECT status FROM memberships WHERE id = $1`, postOut.ID).Scan(&statusAfterDel)
	if statusAfterDel != "revoked" {
		t.Fatalf("membership status after DELETE = %q, want revoked", statusAfterDel)
	}

	// Revoked membership cannot be reinstated via PATCH or POST (returns 403).
	if rec := doSCIM(http.MethodPatch, scimPathA, rotatedCredA.Token, map[string]any{
		"userName": provisionEmail,
		"active":   true,
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("PATCH reinstate revoked member = %d, want 403", rec.Code)
	}
	if rec := doSCIM(http.MethodPost, scimPathA, rotatedCredA.Token, map[string]any{
		"userName": provisionEmail,
		"active":   true,
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("POST reinstate revoked member = %d, want 403", rec.Code)
	}

	// 8. Delete SCIM credential: cross-tenant denied, Org A delete succeeds and token immediately fails.
	if rec := f.doStaff(http.MethodDelete, "/api/scim/credentials/"+rotatedCredA.ID, f.adminCookieB, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("Org B delete Org A SCIM credential = %d, want 403", rec.Code)
	}
	if rec := f.doStaff(http.MethodDelete, "/api/scim/credentials/"+rotatedCredA.ID, f.adminCookieA, nil); rec.Code != http.StatusOK {
		t.Fatalf("Org A delete SCIM credential = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doSCIM(http.MethodPost, scimPathA, rotatedCredA.Token, map[string]any{"userName": "after-revoke@example.test"}); rec.Code != http.StatusForbidden {
		t.Fatalf("revoked SCIM credential = %d, want 403", rec.Code)
	}
}

func TestSCIMOrgScopedSessionRevocationUnderRLSNobyPass(t *testing.T) {
	pool := openIntegrationsTestPool(t)
	ctx := context.Background()

	// Verify blakpath_list_user_memberships exists (migration 0064).
	var hasFn bool
	if err := pool.QueryRow(ctx, `SELECT to_regprocedure('public.blakpath_list_user_memberships(uuid)') IS NOT NULL`).Scan(&hasFn); err != nil || !hasFn {
		t.Skip("blakpath_list_user_memberships not available")
	}

	orgA := db.NewUUIDv7()
	orgB := db.NewUUIDv7()
	userID := db.NewUUIDv7()
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM organisations WHERE id = ANY($1::uuid[])`, []string{orgA, orgB})
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = $1`, userID)
	})

	for _, o := range []struct{ id, slug string }{
		{orgA, "rls-scim-a-" + orgA[len(orgA)-8:]},
		{orgB, "rls-scim-b-" + orgB[len(orgB)-8:]},
	} {
		if _, err := pool.Exec(ctx, `INSERT INTO organisations (id, legal_name, slug, status) VALUES ($1, $2, $2, 'active')`, o.id, o.slug); err != nil {
			t.Fatalf("insert org: %v", err)
		}
	}
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, name, email, email_verified) VALUES ($1, 'Multi Org', $2, true)`, userID, "multi-"+userID[len(userID)-8:]+"@example.test"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO memberships (id, organisation_id, user_id, status) VALUES ($1, $3, $5, 'suspended'), ($2, $4, $5, 'active')`,
		db.NewUUIDv7(), db.NewUUIDv7(), orgA, orgB, userID,
	); err != nil {
		t.Fatalf("insert memberships: %v", err)
	}

	sessOrgA := db.NewUUIDv7()
	sessOrgB := db.NewUUIDv7()
	sessOrgLess := db.NewUUIDv7()
	if _, err := pool.Exec(ctx, `
		INSERT INTO sessions (id, token, user_id, expires_at, active_organisation_id) VALUES
			($1, 'rls-tok-a-' || $1::text, $4, now() + interval '1 hour', $5),
			($2, 'rls-tok-b-' || $2::text, $4, now() + interval '1 hour', $6),
			($3, 'rls-tok-n-' || $3::text, $4, now() + interval '1 hour', NULL)
	`, sessOrgA, sessOrgB, sessOrgLess, userID, orgA, orgB); err != nil {
		t.Fatalf("insert sessions: %v", err)
	}

	// Execute deleteOrgScopedSessions under a NOBYPASSRLS role inside Org A's RLS scope.
	const roleName = "blakpath_scim_rls_test_role"
	tx, err := db.ScopeFor(pool, orgA).Begin(ctx)
	if err != nil {
		t.Fatalf("begin orgA scope: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Create temporary NOBYPASSRLS role if needed (rolled back with tx if created inside tx, or use DO block).
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
		DO $$
		BEGIN
			IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '%s') THEN
				CREATE ROLE %s NOLOGIN NOBYPASSRLS;
			END IF;
		END$$;
		GRANT USAGE ON SCHEMA public TO %s;
		GRANT SELECT, DELETE ON public.sessions TO %s;
		GRANT SELECT ON public.users, public.memberships TO %s;
		GRANT EXECUTE ON FUNCTION public.blakpath_current_org_id() TO %s;
		GRANT EXECUTE ON FUNCTION public.blakpath_list_user_memberships(uuid) TO %s;
	`, roleName, roleName, roleName, roleName, roleName, roleName, roleName)); err != nil {
		t.Fatalf("setup NOBYPASSRLS role: %v", err)
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`SET LOCAL ROLE %s`, roleName)); err != nil {
		t.Fatalf("SET LOCAL ROLE: %v", err)
	}

	revoked, err := deleteOrgScopedSessions(ctx, tx, userID, orgA)
	if err != nil {
		t.Fatalf("deleteOrgScopedSessions under NOBYPASSRLS: %v", err)
	}
	if len(revoked) != 1 || revoked[0] != sessOrgA {
		t.Fatalf("under NOBYPASSRLS, revoked = %v, want ONLY [%s] (Org B and org-less sessions must survive!)", revoked, sessOrgA)
	}
}

func TestMCPGovernanceOptInAndReadOnlyToolsIntegration(t *testing.T) {
	f := setupIntegrationsFixture(t, true)
	ctx := context.Background()

	// Seed Org A and Org B data: applications, family links, decisions, meetings (with confidential fields!), evidence.
	appA := db.NewUUIDv7()
	appB := db.NewUUIDv7()
	sealedAppNameA, err := f.cryptoSvc.SealField(ctx, f.orgA, "applications", "applicant_name", appA, "MCP Secret Applicant A")
	if err != nil {
		t.Fatalf("seal appA name: %v", err)
	}
	bidxKeyA, err := f.cryptoSvc.BlindIndexKey(ctx, f.orgA)
	if err != nil {
		t.Fatalf("BlindIndexKey: %v", err)
	}
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO applications (id, organisation_id, reference, applicant_name, status, priority, reference_bidx, applicant_name_bidx)
		VALUES
			($1, $3, 'MCP-A-001', $5, 'submitted', 'normal', $6, $7),
			($2, $4, 'MCP-B-001', 'MCP Secret Applicant B', 'submitted', 'normal', NULL, NULL)
	`, appA, appB, f.orgA, f.orgB, sealedAppNameA, crypto.BlindIndex(bidxKeyA, "MCP-A-001"), crypto.BlindIndex(bidxKeyA, "MCP Secret Applicant A")); err != nil {
		t.Fatalf("seed MCP applications: %v", err)
	}

	flA := db.NewUUIDv7()
	flB := db.NewUUIDv7()
	sealedRelNameA, _ := f.cryptoSvc.SealField(ctx, f.orgA, "family_links", "relative_name", flA, "Elder Relative A")
	sealedCommA, _ := f.cryptoSvc.SealField(ctx, f.orgA, "family_links", "community", flA, "Wiradjuri Country")
	sealedNotesA, _ := f.cryptoSvc.SealField(ctx, f.orgA, "family_links", "notes", flA, "Confidential family note A")
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO family_links (id, organisation_id, application_id, relationship, relative_name, community, notes, relative_deceased, status)
		VALUES
			($1, $3, $5, 'grandmother', $7, $8, $9, true, 'approved'),
			($2, $4, $6, 'grandfather', 'Org B Relative Secret', 'Org B Community', 'Org B Note', false, 'approved')
	`, flA, flB, f.orgA, f.orgB, appA, appB, sealedRelNameA, sealedCommA, sealedNotesA); err != nil {
		t.Fatalf("seed MCP family_links: %v", err)
	}

	decA := db.NewUUIDv7()
	decB := db.NewUUIDv7()
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO decisions (id, organisation_id, application_id, proposed_outcome, rationale, status, final_outcome)
		VALUES
			($1, $3, $5, 'confirmed', 'TOP-SECRET-RATIONALE-A', 'finalised', 'confirmed'),
			($2, $4, $6, 'confirmed', 'TOP-SECRET-RATIONALE-B', 'proposed', NULL)
	`, decA, decB, f.orgA, f.orgB, appA, appB); err != nil {
		t.Fatalf("seed MCP decisions: %v", err)
	}

	meetA := db.NewUUIDv7()
	meetB := db.NewUUIDv7()
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO meetings (id, organisation_id, title, scheduled_start, status, notes, minutes, quorum_note)
		VALUES
			($1, $3, 'Org A Governance Meeting', $5, 'scheduled', 'CONFIDENTIAL-NOTES-ORGA', 'CONFIDENTIAL-MINUTES-ORGA', 'CONFIDENTIAL-QUORUM-ORGA'),
			($2, $4, 'Org B Governance Meeting', $5, 'scheduled', 'CONFIDENTIAL-NOTES-ORGB', 'CONFIDENTIAL-MINUTES-ORGB', 'CONFIDENTIAL-QUORUM-ORGB')
	`, meetA, meetB, f.orgA, f.orgB, f.now.Add(24*time.Hour)); err != nil {
		t.Fatalf("seed MCP meetings: %v", err)
	}

	if _, err := f.pool.Exec(ctx, `
		INSERT INTO evidence (id, organisation_id, application_id, file_name, declared_content_type, size_bytes, status)
		VALUES
			($1, $3, $5, 'a.pdf', 'application/pdf', 123, 'quarantined'),
			($2, $4, $6, 'b.pdf', 'application/pdf', 456, 'infected')
	`, db.NewUUIDv7(), db.NewUUIDv7(), f.orgA, f.orgB, appA, appB); err != nil {
		t.Fatalf("seed MCP evidence: %v", err)
	}

	// Create API keys for Org A: (1) mcp:read without PII, (2) mcp:read-pii with full read scopes, (3) non-MCP key.
	createKey := func(orgID, name string, scopes []permissions.Permission) string {
		t.Helper()
		tok, err := crypto.GenerateAPIKey()
		if err != nil {
			t.Fatalf("GenerateAPIKey: %v", err)
		}
		ss := make([]string, len(scopes))
		for i, p := range scopes {
			ss[i] = string(p)
		}
		sj, _ := json.Marshal(ss)
		if _, err := f.pool.Exec(ctx,
			`INSERT INTO api_keys (id, organisation_id, name, key_hash, prefix, scopes, expires_at)
			 VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7)`,
			db.NewUUIDv7(), orgID, name, tok.Hash, tok.Prefix, string(sj), f.now.Add(24*time.Hour),
		); err != nil {
			t.Fatalf("insert key %s: %v", name, err)
		}
		return tok.Raw
	}

	mcpReadKey := createKey(f.orgA, "mcp-read-only", []permissions.Permission{
		permissions.PermMCPRead,
		permissions.PermApplicationReadAny,
		permissions.PermFamilyLinkRequest,
		permissions.PermMeetingPackAccess,
		permissions.PermReportView,
	})
	mcpPIIKey := createKey(f.orgA, "mcp-read-pii", []permissions.Permission{
		permissions.PermMCPReadPII,
		permissions.PermApplicationReadAny,
		permissions.PermFamilyLinkApprove,
		permissions.PermMeetingPackAccess,
		permissions.PermReportView,
	})
	mcpNoFamilyKey := createKey(f.orgA, "mcp-no-family", []permissions.Permission{
		permissions.PermMCPRead,
		permissions.PermApplicationReadAny,
	})
	nonMCPKey := createKey(f.orgA, "non-mcp", []permissions.Permission{
		permissions.PermApplicationReadAny,
	})

	callMCP := func(rawKey string, payload any) *httptest.ResponseRecorder {
		var body []byte
		if s, ok := payload.(string); ok {
			body = []byte(s)
		} else {
			body, _ = json.Marshal(payload)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/mcp", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if rawKey != "" {
			req.Header.Set("Authorization", "Bearer "+rawKey)
		}
		rec := httptest.NewRecorder()
		f.router.ServeHTTP(rec, req)
		return rec
	}

	// 1. Refuses with 403 when ai_governance_approvals / aiFeatures opt-in is absent.
	if rec := callMCP(mcpReadKey, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}); rec.Code != http.StatusForbidden {
		t.Fatalf("POST /api/mcp without opt-in = %d, want 403: %s", rec.Code, rec.Body.String())
	}

	// Feature flag enabled WITHOUT ai_governance_approvals still refuses (403).
	aiFlagID := db.NewUUIDv7()
	f.cleanupFlagIDs = append(f.cleanupFlagIDs, aiFlagID)
	if _, err := f.pool.Exec(ctx,
		`INSERT INTO feature_flags (id, organisation_id, key, enabled) VALUES ($1, $2, 'aiFeatures', true)`,
		aiFlagID, f.orgA,
	); err != nil {
		t.Fatalf("insert aiFeatures flag: %v", err)
	}
	if rec := callMCP(mcpReadKey, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}); rec.Code != http.StatusForbidden {
		t.Fatalf("POST /api/mcp without ai_governance_approvals = %d, want 403", rec.Code)
	}

	// Add ai_governance_approvals row -> now opted in!
	govID := db.NewUUIDv7()
	if _, err := f.pool.Exec(ctx,
		`INSERT INTO ai_governance_approvals (id, organisation_id, reference, statement, approved_by_user_id, step_up_verified)
		 VALUES ($1, $2, 'BOARD-2026-01', 'Board approved read-only MCP access', $3, true)`,
		govID, f.orgA, f.adminUserA,
	); err != nil {
		t.Fatalf("insert ai_governance_approvals: %v", err)
	}

	// Key without mcp:read/mcp:read-pii scope is still refused (403).
	if rec := callMCP(nonMCPKey, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}); rec.Code != http.StatusForbidden {
		t.Fatalf("POST /api/mcp non-MCP key = %d, want 403", rec.Code)
	}

	// 2. JSON-RPC basics: parse error, ping, initialize, notification, unknown method.
	parseErrRec := callMCP(mcpReadKey, "{invalid")
	if parseErrRec.Code != http.StatusOK || !strings.Contains(parseErrRec.Body.String(), "-32700") {
		t.Fatalf("invalid JSON = %d %s, want 200 with -32700", parseErrRec.Code, parseErrRec.Body.String())
	}
	if rec := callMCP(mcpReadKey, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"}); rec.Code != http.StatusOK {
		t.Fatalf("ping = %d, want 200", rec.Code)
	}
	if rec := callMCP(mcpReadKey, map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"}); rec.Code != http.StatusAccepted {
		t.Fatalf("notification = %d, want 202", rec.Code)
	}
	unknownRec := callMCP(mcpReadKey, map[string]any{"jsonrpc": "2.0", "id": 9, "method": "tools/mutate"})
	if unknownRec.Code != http.StatusOK || !strings.Contains(unknownRec.Body.String(), "-32601") {
		t.Fatalf("unknown method = %d %s, want -32601", unknownRec.Code, unknownRec.Body.String())
	}

	// 3. tools/list returns ONLY read-only, non-determinative tools.
	listRec := callMCP(mcpReadKey, map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"})
	if listRec.Code != http.StatusOK {
		t.Fatalf("tools/list = %d: %s", listRec.Code, listRec.Body.String())
	}
	var listResp struct {
		Result struct {
			Tools []MCPToolDef `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode tools/list: %v", err)
	}
	if len(listResp.Result.Tools) != 6 {
		t.Fatalf("tools/list len = %d, want 6", len(listResp.Result.Tools))
	}
	for _, tool := range listResp.Result.Tools {
		if IsForbiddenMCPToolName(tool.Name) {
			t.Fatalf("FORBIDDEN mutating/determination MCP tool returned: %q", tool.Name)
		}
	}

	callTool := func(key, toolName string, args map[string]any) (text string, isError bool) {
		t.Helper()
		rec := callMCP(key, map[string]any{
			"jsonrpc": "2.0",
			"id":      10,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      toolName,
				"arguments": args,
			},
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("tools/call %s status = %d: %s", toolName, rec.Code, rec.Body.String())
		}
		var env struct {
			Result struct {
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
				IsError bool `json:"isError"`
			} `json:"result"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("decode tools/call %s: %v", toolName, err)
		}
		if len(env.Result.Content) > 0 {
			text = env.Result.Content[0].Text
		}
		return text, env.Result.IsError
	}

	// 4. list_applications & get_application (Org A only, PII withheld without mcp:read-pii, decrypted with mcp:read-pii).
	appsText, appsErr := callTool(mcpReadKey, "list_applications", map[string]any{"status": "submitted"})
	if appsErr || !strings.Contains(appsText, appA) || strings.Contains(appsText, appB) || strings.Contains(appsText, "MCP-B-001") {
		t.Fatalf("list_applications unexpected/leaked: err=%v text=%s", appsErr, appsText)
	}
	appNoPIIText, appNoPIIErr := callTool(mcpReadKey, "get_application", map[string]any{"id": appA})
	if appNoPIIErr || strings.Contains(appNoPIIText, "MCP Secret Applicant A") || strings.Contains(appNoPIIText, "applicantName") {
		t.Fatalf("get_application without mcp:read-pii leaked PII: err=%v text=%s", appNoPIIErr, appNoPIIText)
	}
	appPIIText, appPIIErr := callTool(mcpPIIKey, "get_application", map[string]any{"id": appA})
	if appPIIErr || !strings.Contains(appPIIText, "MCP Secret Applicant A") {
		t.Fatalf("get_application with mcp:read-pii failed: err=%v text=%s", appPIIErr, appPIIText)
	}
	if _, crossErr := callTool(mcpPIIKey, "get_application", map[string]any{"id": appB}); !crossErr {
		t.Fatal("get_application for Org B application must fail with isError=true")
	}

	// 5. list_decisions (Org A only, rationale NEVER exposed, outcomes withheld without mcp:read-pii).
	decNoPIIText, decNoPIIErr := callTool(mcpReadKey, "list_decisions", map[string]any{"applicationId": appA})
	if decNoPIIErr || !strings.Contains(decNoPIIText, decA) || strings.Contains(decNoPIIText, decB) || strings.Contains(decNoPIIText, "TOP-SECRET-RATIONALE") || strings.Contains(decNoPIIText, "finalOutcome") {
		t.Fatalf("list_decisions (no PII) unexpected/leaked: err=%v text=%s", decNoPIIErr, decNoPIIText)
	}
	decPIIText, decPIIErr := callTool(mcpPIIKey, "list_decisions", map[string]any{"applicationId": appA})
	if decPIIErr || !strings.Contains(decPIIText, "confirmed") || strings.Contains(decPIIText, "TOP-SECRET-RATIONALE") {
		t.Fatalf("list_decisions (with PII) unexpected/leaked rationale: err=%v text=%s", decPIIErr, decPIIText)
	}
	if _, crossDecErr := callTool(mcpPIIKey, "list_decisions", map[string]any{"applicationId": appB}); !crossDecErr {
		t.Fatal("list_decisions for Org B application must fail with isError=true")
	}

	// 6. list_meetings (Org A only, confidential minutes/notes/quorumNote NEVER exposed even with mcp:read-pii!).
	for _, tc := range []struct {
		name string
		key  string
	}{
		{"mcp:read", mcpReadKey},
		{"mcp:read-pii", mcpPIIKey},
	} {
		meetText, meetErr := callTool(tc.key, "list_meetings", map[string]any{})
		if meetErr || !strings.Contains(meetText, meetA) || strings.Contains(meetText, meetB) {
			t.Fatalf("list_meetings (%s) unexpected/leaked Org B: err=%v text=%s", tc.name, meetErr, meetText)
		}
		for _, secret := range []string{"CONFIDENTIAL-MINUTES", "CONFIDENTIAL-NOTES", "CONFIDENTIAL-QUORUM", `"minutes"`, `"notes"`, `"quorumNote"`, `"quorum_note"`} {
			if strings.Contains(meetText, secret) {
				t.Fatalf("list_meetings (%s) leaked confidential field %q: %s", tc.name, secret, meetText)
			}
		}
	}

	// 7. list_family_links (requires family-link permission, Org A only, PII stripped without mcp:read-pii).
	if _, noFamErr := callTool(mcpNoFamilyKey, "list_family_links", map[string]any{"applicationId": appA}); !noFamErr {
		t.Fatal("list_family_links without family-link permission must return isError=true")
	}
	flNoPIIText, flNoPIIErr := callTool(mcpReadKey, "list_family_links", map[string]any{"applicationId": appA})
	if flNoPIIErr || !strings.Contains(flNoPIIText, flA) || strings.Contains(flNoPIIText, flB) ||
		strings.Contains(flNoPIIText, "Elder Relative A") || strings.Contains(flNoPIIText, "Confidential family note A") {
		t.Fatalf("list_family_links (no PII) unexpected/leaked: err=%v text=%s", flNoPIIErr, flNoPIIText)
	}
	flPIIText, flPIIErr := callTool(mcpPIIKey, "list_family_links", map[string]any{"applicationId": appA})
	if flPIIErr || !strings.Contains(flPIIText, "Elder Relative A") || !strings.Contains(flPIIText, "Wiradjuri Country") || strings.Contains(flPIIText, "Org B Relative Secret") {
		t.Fatalf("list_family_links (with PII) unexpected: err=%v text=%s", flPIIErr, flPIIText)
	}
	if _, crossFLErr := callTool(mcpPIIKey, "list_family_links", map[string]any{"applicationId": appB}); !crossFLErr {
		t.Fatal("list_family_links for Org B app must fail with isError=true")
	}

	// 8. organisation_stats returns ONLY Org A counts (0 Org B data).
	statsText, statsErr := callTool(mcpReadKey, "organisation_stats", map[string]any{})
	if statsErr {
		t.Fatalf("organisation_stats failed: %s", statsText)
	}
	var statsObj struct {
		Counts struct {
			ApplicationsByStatus map[string]int `json:"applicationsByStatus"`
			EvidencePendingScan  int            `json:"evidencePendingScan"`
			EvidenceInfected     int            `json:"evidenceInfected"`
			DecisionsPending     int            `json:"decisionsPending"`
			MeetingsUpcoming     int            `json:"meetingsUpcoming"`
		} `json:"counts"`
	}
	if err := json.Unmarshal([]byte(statsText), &statsObj); err != nil {
		t.Fatalf("decode organisation_stats: %v", err)
	}
	// Org A has: 1 submitted app, 1 quarantined evidence, 0 infected (Org B's infected must NOT leak!),
	// 0 proposed decisions (Org B's proposed must NOT leak!), 1 upcoming meeting (Org B's meeting must NOT leak!).
	if statsObj.Counts.ApplicationsByStatus["submitted"] != 1 ||
		statsObj.Counts.EvidencePendingScan != 1 ||
		statsObj.Counts.EvidenceInfected != 0 ||
		statsObj.Counts.DecisionsPending != 0 ||
		statsObj.Counts.MeetingsUpcoming != 1 {
		t.Fatalf("organisation_stats leaked Org B counts or miscounted: %+v", statsObj.Counts)
	}

	// 9. Revoking AI opt-in (setting aiFeatures=false) immediately refuses MCP with 403!
	if _, err := f.pool.Exec(ctx, `UPDATE feature_flags SET enabled = false WHERE id = $1`, aiFlagID); err != nil {
		t.Fatalf("revoke aiFeatures flag: %v", err)
	}
	if rec := callMCP(mcpReadKey, map[string]any{"jsonrpc": "2.0", "id": 99, "method": "tools/list"}); rec.Code != http.StatusForbidden {
		t.Fatalf("POST /api/mcp after opt-in revoked = %d, want 403", rec.Code)
	}
}

func TestSSOProvidersAndOperationalProbesIntegration(t *testing.T) {
	f := setupIntegrationsFixture(t, false)
	ctx := context.Background()

	// 1. Non-admin denied on GET, POST, PATCH /api/sso/providers.
	if rec := f.doStaff(http.MethodGet, "/api/sso/providers", f.nonAdminCookieA, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin GET /api/sso/providers = %d, want 403", rec.Code)
	}
	if rec := f.doStaff(http.MethodPost, "/api/sso/providers", f.nonAdminCookieA, CreateSSOProviderInput{
		ProviderKey: "okta",
		Issuer:      "https://council.okta.com/oauth2/default",
		ClientID:    "cid-1",
		Domain:      "council.org.au",
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin POST /api/sso/providers = %d, want 403", rec.Code)
	}

	// 2. Invalid issuer URLs, Entra multi-tenant issuers, private DNS, and bad domains rejected with 400.
	badSSO := []CreateSSOProviderInput{
		{ProviderKey: "okta", Issuer: "http://council.okta.com", ClientID: "cid", Domain: "council.org.au"},
		{ProviderKey: "okta", Issuer: "https://127.0.0.1/oauth2", ClientID: "cid", Domain: "council.org.au"},
		{ProviderKey: "okta", Issuer: "https://10.0.0.1/oauth2", ClientID: "cid", Domain: "council.org.au"},
		{ProviderKey: "okta", Issuer: "https://idp.private.test/oauth2", ClientID: "cid", Domain: "council.org.au"},
		{ProviderKey: "entra", Issuer: "https://login.microsoftonline.com/common/v2.0", ClientID: "cid", Domain: "council.org.au"},
		{ProviderKey: "entra", Issuer: "https://login.microsoftonline.com/organizations/v2.0", ClientID: "cid", Domain: "council.org.au"},
		{ProviderKey: "okta", Issuer: "https://council.okta.com/oauth2/default", ClientID: "cid", Domain: "localhost"},
		{ProviderKey: "okta", Issuer: "https://council.okta.com/oauth2/default", ClientID: "", Domain: "council.org.au"},
	}
	for _, in := range badSSO {
		rec := f.doStaff(http.MethodPost, "/api/sso/providers", f.adminCookieA, in)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("POST /api/sso/providers (%s %s %s) = %d, want 400", in.ProviderKey, in.Issuer, in.Domain, rec.Code)
		}
	}

	// 3. Valid POST /api/sso/providers creates disabled binding (201 Created).
	domain := "sso-" + f.orgA[len(f.orgA)-8:] + ".example.org"
	createRec := f.doStaff(http.MethodPost, "/api/sso/providers", f.adminCookieA, CreateSSOProviderInput{
		ProviderKey: "entra",
		Issuer:      "https://login.microsoftonline.com/11111111-1111-1111-1111-111111111111/v2.0",
		ClientID:    "entra-client-123",
		Domain:      domain,
	})
	if createRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/sso/providers = %d: %s", createRec.Code, createRec.Body.String())
	}
	var created struct {
		Provider SSOProviderView `json:"provider"`
	}
	_ = json.Unmarshal(createRec.Body.Bytes(), &created)
	if !db.IsUUID(created.Provider.ID) || created.Provider.Enabled || created.Provider.Domain != domain {
		t.Fatalf("unexpected created SSO provider: %+v", created.Provider)
	}

	// Duplicate (org, provider_key) returns 409 Conflict (Bug #3 regression!).
	dupRec := f.doStaff(http.MethodPost, "/api/sso/providers", f.adminCookieA, CreateSSOProviderInput{
		ProviderKey: "entra",
		Issuer:      "https://login.microsoftonline.com/22222222-2222-2222-2222-222222222222/v2.0",
		ClientID:    "entra-client-456",
		Domain:      domain,
	})
	if dupRec.Code != http.StatusConflict {
		t.Fatalf("duplicate POST /api/sso/providers = %d, want 409: %s", dupRec.Code, dupRec.Body.String())
	}

	// 4. GET /api/sso/providers lists Org A's provider; Org B sees empty list.
	listA := f.doStaff(http.MethodGet, "/api/sso/providers", f.adminCookieA, nil)
	var listAOut struct {
		Providers []SSOProviderView `json:"providers"`
	}
	_ = json.Unmarshal(listA.Body.Bytes(), &listAOut)
	if listA.Code != http.StatusOK || len(listAOut.Providers) != 1 || listAOut.Providers[0].ID != created.Provider.ID {
		t.Fatalf("GET /api/sso/providers Org A = %d %+v", listA.Code, listAOut)
	}
	listB := f.doStaff(http.MethodGet, "/api/sso/providers", f.adminCookieB, nil)
	var listBOut struct {
		Providers []SSOProviderView `json:"providers"`
	}
	_ = json.Unmarshal(listB.Body.Bytes(), &listBOut)
	if listB.Code != http.StatusOK || len(listBOut.Providers) != 0 {
		t.Fatalf("GET /api/sso/providers Org B leaked rows: %+v", listBOut)
	}

	// 5. PATCH /api/sso/providers/{id}: non-admin denied, missing enabled -> 400, unverified domain -> 403, verified domain -> 200.
	if rec := f.doStaff(http.MethodPatch, "/api/sso/providers/"+created.Provider.ID, f.nonAdminCookieA, map[string]any{"enabled": true}); rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin PATCH /api/sso/providers = %d, want 403", rec.Code)
	}
	if rec := f.doStaff(http.MethodPatch, "/api/sso/providers/"+created.Provider.ID, f.adminCookieA, map[string]any{}); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing enabled PATCH /api/sso/providers = %d, want 400", rec.Code)
	}
	if rec := f.doStaff(http.MethodPatch, "/api/sso/providers/"+created.Provider.ID, f.adminCookieA, map[string]any{"enabled": true}); rec.Code != http.StatusForbidden {
		t.Fatalf("enable SSO without verified domain = %d, want 403", rec.Code)
	}

	// Insert verified domain in organisation_domains -> enable succeeds, disable succeeds, cross-tenant denied.
	domID := db.NewUUIDv7()
	f.cleanupDomainIDs = append(f.cleanupDomainIDs, domID)
	if _, err := f.pool.Exec(ctx,
		`INSERT INTO organisation_domains (id, organisation_id, domain, verified) VALUES ($1, $2, $3, true)`,
		domID, f.orgA, domain,
	); err != nil {
		t.Fatalf("insert verified organisation_domain: %v", err)
	}

	if rec := f.doStaff(http.MethodPatch, "/api/sso/providers/"+created.Provider.ID, f.adminCookieB, map[string]any{"enabled": true}); rec.Code != http.StatusForbidden {
		t.Fatalf("Org B PATCH Org A SSO provider = %d, want 403", rec.Code)
	}
	enRec := f.doStaff(http.MethodPatch, "/api/sso/providers/"+created.Provider.ID, f.adminCookieA, map[string]any{"enabled": true})
	if enRec.Code != http.StatusOK || !strings.Contains(enRec.Body.String(), `"enabled":true`) {
		t.Fatalf("PATCH enable SSO provider = %d: %s", enRec.Code, enRec.Body.String())
	}
	disRec := f.doStaff(http.MethodPatch, "/api/sso/providers/"+created.Provider.ID, f.adminCookieA, map[string]any{"enabled": false})
	if disRec.Code != http.StatusOK || !strings.Contains(disRec.Body.String(), `"enabled":false`) {
		t.Fatalf("PATCH disable SSO provider = %d: %s", disRec.Code, disRec.Body.String())
	}

	// 6. Operational probes: live Postgres check, /api/live (200), /api/ready (200), /api/health (200 internal, 403 with CF-Ray).
	probeHandler := NewHandler(Deps{
		Pool:         f.pool,
		Config:       f.cfg,
		RedisCheck:   func(context.Context) error { return nil },
		StorageCheck: func(context.Context) error { return nil },
		ClamAVCheck:  func(context.Context) error { return nil },
	})
	probeRouter := newTestRouter(probeHandler)

	recLive := httptest.NewRecorder()
	probeRouter.ServeHTTP(recLive, httptest.NewRequest(http.MethodGet, "/api/live", nil))
	if recLive.Code != http.StatusOK {
		t.Fatalf("GET /api/live = %d, want 200", recLive.Code)
	}

	// /api/ready exercises live Postgres checkDatabase (SELECT 1).
	recReady := httptest.NewRecorder()
	probeRouter.ServeHTTP(recReady, httptest.NewRequest(http.MethodGet, "/api/ready", nil))
	if recReady.Code != http.StatusOK {
		t.Fatalf("GET /api/ready (live Postgres) = %d: %s", recReady.Code, recReady.Body.String())
	}
	probeHandler.ResetReadinessCache()

	// /api/health returns 200 internally and 403 when CF-Ray header is present.
	recHealthInt := httptest.NewRecorder()
	probeRouter.ServeHTTP(recHealthInt, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	if recHealthInt.Code != http.StatusOK {
		t.Fatalf("GET /api/health internal = %d, want 200", recHealthInt.Code)
	}
	reqHealthCF := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	reqHealthCF.Header.Set("CF-Ray", "8a1b2c3d4e5f6789-SYD")
	recHealthCF := httptest.NewRecorder()
	probeRouter.ServeHTTP(recHealthCF, reqHealthCF)
	if recHealthCF.Code != http.StatusForbidden {
		t.Fatalf("GET /api/health with CF-Ray = %d, want 403", recHealthCF.Code)
	}

	// SafeDialContext refuses private/loopback/invalid targets before dialing.
	dial := SafeDialContext("", func(_ context.Context, _ string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("127.0.0.1")}, nil
	})
	if _, err := dial(ctx, "tcp", "not-host-port"); !errors.Is(err, ErrDestinationRejected) {
		t.Fatalf("SafeDialContext bad addr = %v, want ErrDestinationRejected", err)
	}
	if _, err := dial(ctx, "tcp", "rebind.example.org:443"); !errors.Is(err, ErrDestinationRejected) {
		t.Fatalf("SafeDialContext loopback DNS = %v, want ErrDestinationRejected", err)
	}
}
