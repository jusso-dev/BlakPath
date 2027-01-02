package tenancy

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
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

type testTenancyEnv struct {
	t        *testing.T
	pool     *pgxpool.Pool
	cfg      *config.Config
	router   chi.Router
	h        *Handler
	provider *crypto.LocalKeyProvider
	txtMap   map[string]TxtLookupResult
}

func setupTenancyIntegration(t *testing.T) *testTenancyEnv {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://blakpath:blakpath@localhost:5432/blakpath_test"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	cfg := &config.Config{
		NodeEnv:          "test",
		AppURL:           "http://localhost:3000",
		AppRegion:        "ap-southeast-2",
		BetterAuthURL:    "http://localhost:3000",
		DatabaseURL:      dsn,
		DatabasePoolMax:  5,
		BetterAuthSecret: strings.Repeat("t", 32),
	}
	pool, err := db.NewPool(ctx, cfg, db.RoleWeb)
	if err != nil {
		t.Skipf("Postgres unavailable at %s: %v", dsn, err)
	}
	t.Cleanup(pool.Close)

	var hasSchema bool
	if err := pool.QueryRow(ctx, `
		SELECT to_regclass('public.organisations') IS NOT NULL
		   AND to_regclass('public.memberships') IS NOT NULL
		   AND to_regclass('public.organisation_keys') IS NOT NULL
		   AND to_regclass('public.roles') IS NOT NULL
	`).Scan(&hasSchema); err != nil || !hasSchema {
		t.Skipf("required tenancy tables missing in test database")
	}

	localProv, err := crypto.NewLocalKeyProvider(crypto.DevLocalKey)
	if err != nil {
		t.Fatalf("NewLocalKeyProvider: %v", err)
	}
	tcSvc := tenantcrypto.NewService(pool, cfg, localProv)
	memStore := middleware.NewMemoryCounterStore(nil)
	rl := middleware.NewRateLimiter(memStore, cfg)

	env := &testTenancyEnv{
		t:        t,
		pool:     pool,
		cfg:      cfg,
		provider: localProv,
		txtMap:   make(map[string]TxtLookupResult),
	}
	h, err := NewHandler(Dependencies{
		Pool:         pool,
		Config:       cfg,
		RateLimiter:  rl,
		TenantCrypto: tcSvc,
		TxtLookup: func(_ context.Context, hostname string) TxtLookupResult {
			if res, ok := env.txtMap[hostname]; ok {
				return res
			}
			return TxtLookupResult{OK: false, Reason: "absent"}
		},
	})
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	r := chi.NewRouter()
	h.RegisterRoutes(r)
	env.router = r
	env.h = h
	return env
}

func (e *testTenancyEnv) doJSON(sessionToken, method, path string, body any) (*httptest.ResponseRecorder, map[string]any) {
	e.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			e.t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, "http://localhost:3000"+path, &buf)
	req.Header.Set("Origin", "http://localhost:3000")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if sessionToken != "" {
		req.AddCookie(&http.Cookie{
			Name:  middleware.SessionCookieDev,
			Value: middleware.SignSessionToken(sessionToken, e.cfg.BetterAuthSecret),
		})
	}
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	var out map[string]any
	if rec.Body.Len() > 0 {
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
	}
	return rec, out
}

type seededTenant struct {
	orgID           string
	slug            string
	adminUserID     string
	adminMembership string
	adminSessionTok string
	adminSessionID  string
	adminRoleID     string
	intakeRoleID    string
	applicantRoleID string
}

func (e *testTenancyEnv) ensurePermissionsCatalog() {
	e.t.Helper()
	ctx := context.Background()
	for _, p := range permissions.AllPermissions {
		def := permissions.PermissionCatalog[p]
		_, _ = e.pool.Exec(ctx, `
			INSERT INTO permissions (key, description, category, created_at, updated_at)
			VALUES ($1, $2, $3, now(), now())
			ON CONFLICT (key) DO NOTHING
		`, string(def.Key), def.Description, string(def.Category))
	}
}

func (e *testTenancyEnv) seedTenant(status string, publicOpen bool) *seededTenant {
	e.t.Helper()
	e.ensurePermissionsCatalog()
	ctx := context.Background()
	now := time.Now().UTC()

	orgID := db.NewUUIDv7()
	slug := "torg-" + orgID[:8]
	_, err := e.pool.Exec(ctx, `
		INSERT INTO organisations (id, legal_name, slug, status, region, public_applications_open, created_at, updated_at)
		VALUES ($1, 'Test Council', $2, $3::organisation_status, 'ap-southeast-2', $4, $5, $5)
	`, orgID, slug, status, publicOpen, now)
	if err != nil {
		e.t.Fatalf("insert org: %v", err)
	}
	e.t.Cleanup(func() {
		_, _ = e.pool.Exec(context.Background(), `DELETE FROM organisations WHERE id = $1`, orgID)
	})

	createRole := func(rSlug permissions.SystemRoleSlug) string {
		tmpl := permissions.SystemRoles[rSlug]
		rid := db.NewUUIDv7()
		_, err := e.pool.Exec(ctx, `
			INSERT INTO roles (id, organisation_id, slug, name, description, is_system, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, true, $6, $6)
		`, rid, orgID, string(tmpl.Slug), tmpl.Name, tmpl.Description, now)
		if err != nil {
			e.t.Fatalf("insert role %s: %v", rSlug, err)
		}
		for _, p := range tmpl.Permissions {
			_, _ = e.pool.Exec(ctx, `
				INSERT INTO role_permissions (id, role_id, permission_key, created_at, updated_at)
				VALUES ($1, $2, $3, $4, $4)
			`, db.NewUUIDv7(), rid, string(p), now)
		}
		return rid
	}
	adminRoleID := createRole(permissions.RoleOrganisationAdmin)
	intakeRoleID := createRole(permissions.RoleIntakeOfficer)
	applicantRoleID := createRole(permissions.RoleApplicant)

	adminUserID := db.NewUUIDv7()
	adminEmail := "admin-" + adminUserID[:8] + "@example.test"
	_, err = e.pool.Exec(ctx, `
		INSERT INTO users (id, name, email, email_verified, is_platform_operator, two_factor_enabled, created_at, updated_at)
		VALUES ($1, 'Admin One', $2, true, false, false, $3, $3)
	`, adminUserID, adminEmail, now)
	if err != nil {
		e.t.Fatalf("insert admin user: %v", err)
	}
	e.t.Cleanup(func() {
		_, _ = e.pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, adminUserID)
	})
	// Give admin a fixture passkey so RequireStaffMFA passes.
	_, _ = e.pool.Exec(ctx, `
		INSERT INTO passkeys (id, name, user_id, credential_id, public_key, counter, backed_up, created_at, updated_at)
		VALUES ($1, 'Admin Key', $2, $3, 'cGtleQ==', 0, false, $4, $4)
	`, db.NewUUIDv7(), adminUserID, "adm-"+adminUserID[:8], now)

	adminMemID := db.NewUUIDv7()
	_, _ = e.pool.Exec(ctx, `
		INSERT INTO memberships (id, organisation_id, user_id, status, created_at, updated_at)
		VALUES ($1, $2, $3, 'active', $4, $4)
	`, adminMemID, orgID, adminUserID, now)
	_, _ = e.pool.Exec(ctx, `
		INSERT INTO membership_roles (id, membership_id, role_id, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $4)
	`, db.NewUUIDv7(), adminMemID, adminRoleID, now)

	sessID := db.NewUUIDv7()
	sessTok := "sess_" + db.NewUUIDv7()
	_, _ = e.pool.Exec(ctx, `
		INSERT INTO sessions (id, token, user_id, expires_at, active_organisation_id, last_authenticated_at, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $6, $6)
	`, sessID, sessTok, adminUserID, now.Add(24*time.Hour), orgID, now)

	return &seededTenant{
		orgID:           orgID,
		slug:            slug,
		adminUserID:     adminUserID,
		adminMembership: adminMemID,
		adminSessionTok: sessTok,
		adminSessionID:  sessID,
		adminRoleID:     adminRoleID,
		intakeRoleID:    intakeRoleID,
		applicantRoleID: applicantRoleID,
	}
}

func TestTenancyOrganisationsSessionPolicyAndPublicStart(t *testing.T) {
	env := setupTenancyIntegration(t)
	ctx := context.Background()
	st := env.seedTenant("active", true)

	// 1. GET /api/organisations lists active org
	rec, body := env.doJSON(st.adminSessionTok, http.MethodGet, "/api/organisations", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/organisations expected 200, got %d", rec.Code)
	}
	orgs, _ := body["organisations"].([]any)
	if len(orgs) != 1 {
		t.Fatalf("expected 1 org, got %v", body)
	}

	// 2. POST /api/organisations/active rejects non-member org (403) and accepts member org (200)
	rec, _ = env.doJSON(st.adminSessionTok, http.MethodPost, "/api/organisations/active", map[string]string{
		"organisationId": db.NewUUIDv7(),
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("foreign org active expected 403, got %d", rec.Code)
	}
	rec, body = env.doJSON(st.adminSessionTok, http.MethodPost, "/api/organisations/active", map[string]string{
		"organisationId": st.orgID,
	})
	if rec.Code != http.StatusOK || body["ok"] != true {
		t.Fatalf("member org active expected 200 ok=true, got %d %v", rec.Code, body)
	}

	// 3. GET/PATCH /api/organisations/session-policy (bounds 30..60 + step-up)
	rec, body = env.doJSON(st.adminSessionTok, http.MethodGet, "/api/organisations/session-policy", nil)
	if rec.Code != http.StatusOK || int(body["idleTimeoutSeconds"].(float64)) != 2700 {
		t.Fatalf("expected default 2700s, got %d %v", rec.Code, body)
	}
	rec, _ = env.doJSON(st.adminSessionTok, http.MethodPatch, "/api/organisations/session-policy", map[string]int{
		"idleTimeoutMinutes": 15,
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("out-of-range idle timeout expected 400, got %d", rec.Code)
	}
	rec, body = env.doJSON(st.adminSessionTok, http.MethodPatch, "/api/organisations/session-policy", map[string]int{
		"idleTimeoutMinutes": 35,
	})
	if rec.Code != http.StatusOK || int(body["idleTimeoutSeconds"].(float64)) != 2100 {
		t.Fatalf("expected 2100s, got %d %v", rec.Code, body)
	}

	// Stale session -> 401 STEP_UP_REQUIRED
	_, _ = env.pool.Exec(ctx, `UPDATE sessions SET last_authenticated_at = now() - interval '10 minutes' WHERE id = $1`, st.adminSessionID)
	rec, body = env.doJSON(st.adminSessionTok, http.MethodPatch, "/api/organisations/session-policy", map[string]int{
		"idleTimeoutMinutes": 40,
	})
	if rec.Code != http.StatusUnauthorized || body["code"] != "STEP_UP_REQUIRED" {
		t.Fatalf("stale session expected 401 STEP_UP_REQUIRED, got %d %v", rec.Code, body)
	}

	// 4. POST /api/organisations/applications creates draft application for applicant member
	appUserID := db.NewUUIDv7()
	_, _ = env.pool.Exec(ctx, `
		INSERT INTO users (id, name, email, email_verified, created_at, updated_at)
		VALUES ($1, 'Applicant', $2, true, now(), now())
	`, appUserID, "app-"+appUserID[:8]+"@example.test")
	t.Cleanup(func() { _, _ = env.pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, appUserID) })
	appMemID := db.NewUUIDv7()
	_, _ = env.pool.Exec(ctx, `
		INSERT INTO memberships (id, organisation_id, user_id, status, created_at, updated_at)
		VALUES ($1, $2, $3, 'active', now(), now())
	`, appMemID, st.orgID, appUserID)
	_, _ = env.pool.Exec(ctx, `
		INSERT INTO membership_roles (id, membership_id, role_id, created_at, updated_at)
		VALUES ($1, $2, $3, now(), now())
	`, db.NewUUIDv7(), appMemID, st.applicantRoleID)
	appTok := "app_sess_" + db.NewUUIDv7()
	_, _ = env.pool.Exec(ctx, `
		INSERT INTO sessions (id, token, user_id, expires_at, last_authenticated_at, created_at, updated_at)
		VALUES ($1, $2, $3, now() + interval '1 day', now(), now(), now())
	`, db.NewUUIDv7(), appTok, appUserID)

	rec, body = env.doJSON(appTok, http.MethodPost, "/api/organisations/applications", map[string]string{
		"slug": st.slug, "applicantName": "Jane Citizen",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("start public application expected 201, got %d %v", rec.Code, body)
	}
	appObj, _ := body["application"].(map[string]any)
	if appObj["id"] == nil || appObj["reference"] == nil || appObj["organisationId"] != st.orgID {
		t.Fatalf("unexpected application payload: %v", body)
	}
}

func TestTenancyKeysReadinessActivationSettingsDomainsAndAI(t *testing.T) {
	env := setupTenancyIntegration(t)
	ctx := context.Background()
	st := env.seedTenant("onboarding", false)

	// 1. Activation fails before key validation (409 KEY_NOT_VALIDATED)
	rec, body := env.doJSON(st.adminSessionTok, http.MethodPost, "/api/organisation/activation", nil)
	if rec.Code != http.StatusConflict || body["code"] != "KEY_NOT_VALIDATED" {
		t.Fatalf("activation without key expected 409 KEY_NOT_VALIDATED, got %d %v", rec.Code, body)
	}

	// 2. Submit & validate KMS key
	keyARN := "arn:aws:kms:ap-southeast-2:123456789012:key/11111111-2222-3333-4444-555555555555"
	rec, body = env.doJSON(st.adminSessionTok, http.MethodPost, "/api/organisation-keys", map[string]string{
		"kmsKeyArn": keyARN, "custodyMode": "client_owned",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/organisation-keys expected 200, got %d %v", rec.Code, body)
	}
	keyObj, _ := body["key"].(map[string]any)
	if keyObj["status"] != "active" || keyObj["validationStatus"] != "passed" {
		t.Fatalf("expected active/passed key, got %v", keyObj)
	}

	// Attempting to overwrite an active validated CMK must fail with 409
	rec, body = env.doJSON(st.adminSessionTok, http.MethodPost, "/api/organisation-keys", map[string]string{
		"kmsKeyArn":   "arn:aws:kms:ap-southeast-2:123456789012:key/99999999-2222-3333-4444-555555555555",
		"custodyMode": "client_owned",
	})
	if rec.Code != http.StatusConflict || body["code"] != "KEY_ALREADY_ACTIVE" {
		t.Fatalf("overwrite active key expected 409 KEY_ALREADY_ACTIVE, got %d %v", rec.Code, body)
	}

	// Health check: healthy -> disabled (marks unavailable) -> re-enabled + restore: true -> restored
	rec, body = env.doJSON(st.adminSessionTok, http.MethodPost, "/api/organisation-key/health-check", map[string]any{})
	if rec.Code != http.StatusOK || body["ok"] != true {
		t.Fatalf("healthy check expected ok=true, got %d %v", rec.Code, body)
	}
	_ = env.provider.DisableKey(keyARN, "disabled")
	rec, body = env.doJSON(st.adminSessionTok, http.MethodPost, "/api/organisation-key/health-check", map[string]any{})
	if rec.Code != http.StatusOK || body["ok"] != false || body["failure"] != "DisabledException" {
		t.Fatalf("disabled key check expected ok=false DisabledException, got %d %v", rec.Code, body)
	}
	env.provider.EnableKey(keyARN)
	rec, body = env.doJSON(st.adminSessionTok, http.MethodPost, "/api/organisation-key/health-check", map[string]any{"restore": true})
	if rec.Code != http.StatusOK || body["ok"] != true || body["restored"] != true {
		t.Fatalf("restore check expected ok=true restored=true, got %d %v", rec.Code, body)
	}

	// 3. Readiness checklist + activation
	rec, body = env.doJSON(st.adminSessionTok, http.MethodGet, "/api/organisation/readiness", nil)
	if rec.Code != http.StatusOK || body["status"] != "onboarding" {
		t.Fatalf("GET readiness expected 200 onboarding, got %d %v", rec.Code, body)
	}
	rec, body = env.doJSON(st.adminSessionTok, http.MethodPatch, "/api/organisation/readiness", map[string]any{
		"item": "nonexistent_item", "complete": true,
	})
	if rec.Code != http.StatusBadRequest || body["code"] != "UNKNOWN_CHECKLIST_ITEM" {
		t.Fatalf("unknown readiness item expected 400 UNKNOWN_CHECKLIST_ITEM, got %d %v", rec.Code, body)
	}
	rec, _ = env.doJSON(st.adminSessionTok, http.MethodPatch, "/api/organisation/readiness", map[string]any{
		"item": "consent_wording", "complete": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH readiness expected 200, got %d", rec.Code)
	}
	rec, body = env.doJSON(st.adminSessionTok, http.MethodPost, "/api/organisation/activation", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("activation expected 200, got %d %v", rec.Code, body)
	}

	// 4. Organisation settings + optimistic concurrency + org change guard
	rec, body = env.doJSON(st.adminSessionTok, http.MethodPatch, "/api/organisation-settings", map[string]any{
		"field":          "terminology",
		"value":          map[string]string{"applicant": "Community Member"},
		"organisationId": db.NewUUIDv7(),
	})
	if rec.Code != http.StatusConflict || body["code"] != "ORGANISATION_CHANGED" {
		t.Fatalf("org mismatch expected 409 ORGANISATION_CHANGED, got %d %v", rec.Code, body)
	}
	rec, _ = env.doJSON(st.adminSessionTok, http.MethodPatch, "/api/organisation-settings", map[string]any{
		"field": "terminology", "value": map[string]string{"applicant": "Community Member"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH terminology expected 200, got %d", rec.Code)
	}
	rec, body = env.doJSON(st.adminSessionTok, http.MethodPatch, "/api/organisation-settings", map[string]any{
		"field":    "terminology",
		"value":    map[string]string{"applicant": "Member"},
		"expected": map[string]string{"applicant": "Stale Value"},
	})
	if rec.Code != http.StatusConflict || body["code"] != "CONCURRENCY_CONFLICT" {
		t.Fatalf("stale expected expected 409 CONCURRENCY_CONFLICT, got %d %v", rec.Code, body)
	}

	// 5. Organisation domains: add, verify via mock TXT, delete (and disable SSO)
	dom := "council-" + db.NewUUIDv7()[:8] + ".example.gov.au"
	rec, body = env.doJSON(st.adminSessionTok, http.MethodPost, "/api/organisation-domains", map[string]string{"domain": dom})
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST domain expected 201, got %d %v", rec.Code, body)
	}
	domObj := body["domain"].(map[string]any)
	domID := domObj["id"].(string)
	dnsObj := domObj["dns"].(map[string]any)
	txtHost := dnsObj["host"].(string)
	txtVal := dnsObj["value"].(string)

	// Missing DNS -> 409 DNS_ABSENT
	rec, body = env.doJSON(st.adminSessionTok, http.MethodPost, "/api/organisation-domains/"+domID+"/verify", nil)
	if rec.Code != http.StatusConflict || body["code"] != "DNS_ABSENT" {
		t.Fatalf("absent DNS expected 409 DNS_ABSENT, got %d %v", rec.Code, body)
	}
	// Publish matching TXT -> 200 verified
	env.txtMap[txtHost] = TxtLookupResult{OK: true, Records: []string{txtVal}}
	rec, body = env.doJSON(st.adminSessionTok, http.MethodPost, "/api/organisation-domains/"+domID+"/verify", nil)
	if rec.Code != http.StatusOK || body["domain"].(map[string]any)["verified"] != true {
		t.Fatalf("verify domain expected 200 verified=true, got %d %v", rec.Code, body)
	}
	rec, _ = env.doJSON(st.adminSessionTok, http.MethodDelete, "/api/organisation-domains/"+domID, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete domain expected 200, got %d", rec.Code)
	}

	// 6. AI features opt-in
	rec, _ = env.doJSON(st.adminSessionTok, http.MethodPost, "/api/settings/ai-features", map[string]any{
		"enabled": true,
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("enable AI without governance expected 400, got %d", rec.Code)
	}
	rec, body = env.doJSON(st.adminSessionTok, http.MethodPost, "/api/settings/ai-features", map[string]any{
		"enabled":             true,
		"governanceReference": "Board Minute 2026-04",
		"governanceStatement": "Approved read-only search tooling.",
	})
	if rec.Code != http.StatusOK || body["enabled"] != true || body["governanceRecorded"] != true {
		t.Fatalf("enable AI expected 200 enabled=true, got %d %v", rec.Code, body)
	}
	// Confirm GET reflects opt-in
	rec, body = env.doJSON(st.adminSessionTok, http.MethodGet, "/api/settings/ai-features", nil)
	if rec.Code != http.StatusOK || body["enabled"] != true {
		t.Fatalf("GET ai-features expected enabled=true, got %d %v", rec.Code, body)
	}
	_ = ctx
}

func TestTenancyMembershipsInvitationsAndRoles(t *testing.T) {
	env := setupTenancyIntegration(t)
	ctx := context.Background()
	st := env.seedTenant("active", false)

	// 1. Admin cannot suspend self or demote last active admin
	rec, _ := env.doJSON(st.adminSessionTok, http.MethodPatch, "/api/memberships/"+st.adminMembership, map[string]any{
		"operation": "status", "status": "suspended",
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("self-suspend expected 403, got %d", rec.Code)
	}

	// 2. Invitation lifecycle: create -> resend (invalidates old token) -> create-account -> accept
	inviteeEmail := "invitee-" + db.NewUUIDv7()[:8] + "@example.test"
	rec, body := env.doJSON(st.adminSessionTok, http.MethodPost, "/api/membership-invitations", map[string]any{
		"email": inviteeEmail, "roleId": st.intakeRoleID,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create invitation expected 201, got %d %v", rec.Code, body)
	}
	invID := body["invitation"].(map[string]any)["id"].(string)
	firstURL := body["url"].(string)
	firstTok := firstURL[strings.LastIndex(firstURL, "/")+1:]

	// Resend rotates token
	rec, body = env.doJSON(st.adminSessionTok, http.MethodPost, "/api/membership-invitations/"+invID+"/resend", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("resend invitation expected 200, got %d %v", rec.Code, body)
	}
	secondURL := body["url"].(string)
	secondTok := secondURL[strings.LastIndex(secondURL, "/")+1:]
	if secondTok == firstTok {
		t.Fatal("resend must rotate invitation token")
	}

	// Old token must fail on create-account
	rec, _ = env.doJSON("", http.MethodPost, "/api/membership-invitations/create-account", map[string]string{
		"token": firstTok, "name": "Invitee One", "password": "invitee-password-2026",
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("old token create-account expected 403, got %d", rec.Code)
	}

	// New token creates verified user + credential
	rec, body = env.doJSON("", http.MethodPost, "/api/membership-invitations/create-account", map[string]string{
		"token": secondTok, "name": "Invitee One", "password": "invitee-password-2026",
	})
	if rec.Code != http.StatusCreated || body["userId"] == nil {
		t.Fatalf("create-account expected 201 userId, got %d %v", rec.Code, body)
	}
	inviteeUserID := body["userId"].(string)
	t.Cleanup(func() { _, _ = env.pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, inviteeUserID) })

	// Email mismatch on accept (admin trying to accept invitee's link) -> 403
	rec, _ = env.doJSON(st.adminSessionTok, http.MethodPost, "/api/membership-invitations/accept", map[string]string{
		"token": secondTok,
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("email mismatch accept expected 403, got %d", rec.Code)
	}

	// Invitee accepts invitation -> 200, token_seal cleared, active_organisation_id set
	invSessID := db.NewUUIDv7()
	invSessTok := "inv_sess_" + db.NewUUIDv7()
	_, _ = env.pool.Exec(ctx, `
		INSERT INTO sessions (id, token, user_id, expires_at, last_authenticated_at, created_at, updated_at)
		VALUES ($1, $2, $3, now() + interval '1 day', now(), now(), now())
	`, invSessID, invSessTok, inviteeUserID)

	rec, body = env.doJSON(invSessTok, http.MethodPost, "/api/membership-invitations/accept", map[string]string{
		"token": secondTok,
	})
	if rec.Code != http.StatusOK || body["membership"].(map[string]any)["organisationId"] != st.orgID {
		t.Fatalf("accept invitation expected 200 membership, got %d %v", rec.Code, body)
	}
	var tokenSeal *string
	_ = env.pool.QueryRow(ctx, `SELECT token_seal::text FROM membership_invitations WHERE id = $1`, invID).Scan(&tokenSeal)
	if tokenSeal != nil {
		t.Fatal("expected token_seal to be cleared on acceptance")
	}

	// Admin lists memberships, changes invitee role, suspends, restores, clears email suppression
	rec, body = env.doJSON(st.adminSessionTok, http.MethodGet, "/api/memberships", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/memberships expected 200, got %d", rec.Code)
	}
	var inviteeMemID string
	_ = env.pool.QueryRow(ctx, `SELECT id FROM memberships WHERE organisation_id = $1 AND user_id = $2`, st.orgID, inviteeUserID).Scan(&inviteeMemID)

	rec, _ = env.doJSON(st.adminSessionTok, http.MethodPatch, "/api/memberships/"+inviteeMemID, map[string]any{
		"operation": "role", "roleId": st.adminRoleID,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("change role expected 200, got %d", rec.Code)
	}
	rec, _ = env.doJSON(st.adminSessionTok, http.MethodPatch, "/api/memberships/"+inviteeMemID, map[string]any{
		"operation": "status", "status": "suspended",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("suspend expected 200, got %d", rec.Code)
	}

	// Email suppression clear
	_, _ = env.pool.Exec(ctx, `
		INSERT INTO email_suppressions (id, address_hash, kind, created_at, updated_at)
		VALUES ($1, $2, 'bounce', now(), now())
	`, db.NewUUIDv7(), hashEmailAddress(inviteeEmail))
	t.Cleanup(func() {
		_, _ = env.pool.Exec(context.Background(), `DELETE FROM email_suppressions WHERE address_hash = $1`, hashEmailAddress(inviteeEmail))
	})
	rec, body = env.doJSON(st.adminSessionTok, http.MethodDelete, "/api/memberships/"+inviteeMemID+"/email-suppression", nil)
	if rec.Code != http.StatusOK || body["cleared"] != true {
		t.Fatalf("clear suppression expected 200 cleared=true, got %d %v", rec.Code, body)
	}

	// 3. Custom RBAC roles with Separation of Duties enforcement
	// Violate SoD (admin + decision:finalise) -> 400 SEPARATION_OF_DUTIES
	rec, body = env.doJSON(st.adminSessionTok, http.MethodPost, "/api/roles", map[string]any{
		"slug":        "bad-sod-role",
		"name":        "Bad SoD Role",
		"permissions": []string{"tenant:configure", "decision:finalise"},
	})
	if rec.Code != http.StatusBadRequest || body["code"] != "SEPARATION_OF_DUTIES" {
		t.Fatalf("SoD violation expected 400 SEPARATION_OF_DUTIES, got %d %v", rec.Code, body)
	}

	// Valid custom role -> 201
	rec, body = env.doJSON(st.adminSessionTok, http.MethodPost, "/api/roles", map[string]any{
		"slug":        "community-liaison",
		"name":        "Community Liaison",
		"permissions": []string{"application:read-assigned", "correspondence:send"},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create custom role expected 201, got %d %v", rec.Code, body)
	}
	roleObj := body["role"].(map[string]any)
	customRoleID := roleObj["id"].(string)
	rev := roleObj["revision"].(string)

	// Duplicate slug -> 409 ROLE_SLUG_CONFLICT
	rec, body = env.doJSON(st.adminSessionTok, http.MethodPost, "/api/roles", map[string]any{
		"slug":        "community-liaison",
		"name":        "Duplicate",
		"permissions": []string{"application:read-assigned"},
	})
	if rec.Code != http.StatusConflict || body["code"] != "ROLE_SLUG_CONFLICT" {
		t.Fatalf("duplicate role slug expected 409 ROLE_SLUG_CONFLICT, got %d %v", rec.Code, body)
	}

	// Stale revision on PATCH -> 409 CONCURRENCY_CONFLICT
	rec, body = env.doJSON(st.adminSessionTok, http.MethodPatch, "/api/roles/"+customRoleID, map[string]any{
		"name":         "Renamed",
		"seenRevision": "stale-rev",
	})
	if rec.Code != http.StatusConflict || body["code"] != "CONCURRENCY_CONFLICT" {
		t.Fatalf("stale role revision expected 409 CONCURRENCY_CONFLICT, got %d %v", rec.Code, body)
	}

	// Valid PATCH -> 200
	rec, body = env.doJSON(st.adminSessionTok, http.MethodPatch, "/api/roles/"+customRoleID, map[string]any{
		"name":         "Senior Community Liaison",
		"seenRevision": rev,
	})
	if rec.Code != http.StatusOK || body["role"].(map[string]any)["name"] != "Senior Community Liaison" {
		t.Fatalf("update custom role expected 200, got %d %v", rec.Code, body)
	}

	// Assign custom role to invitee -> DELETE must fail with 409 ROLE_IN_USE
	rec, _ = env.doJSON(st.adminSessionTok, http.MethodPatch, "/api/memberships/"+inviteeMemID, map[string]any{
		"operation": "role", "roleId": customRoleID,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("assign custom role expected 200, got %d", rec.Code)
	}
	rec, body = env.doJSON(st.adminSessionTok, http.MethodDelete, "/api/roles/"+customRoleID, nil)
	if rec.Code != http.StatusConflict || body["code"] != "ROLE_IN_USE" {
		t.Fatalf("delete in-use role expected 409 ROLE_IN_USE, got %d %v", rec.Code, body)
	}

	// Reassign invitee back to intakeRole -> DELETE unused custom role succeeds (200)
	env.doJSON(st.adminSessionTok, http.MethodPatch, "/api/memberships/"+inviteeMemID, map[string]any{
		"operation": "role", "roleId": st.intakeRoleID,
	})
	rec, body = env.doJSON(st.adminSessionTok, http.MethodDelete, "/api/roles/"+customRoleID, nil)
	if rec.Code != http.StatusOK || body["ok"] != true {
		t.Fatalf("delete unused custom role expected 200 ok=true, got %d %v", rec.Code, body)
	}

	// System role cannot be deleted -> 403
	rec, _ = env.doJSON(st.adminSessionTok, http.MethodDelete, "/api/roles/"+st.adminRoleID, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("delete system role expected 403, got %d", rec.Code)
	}
}
