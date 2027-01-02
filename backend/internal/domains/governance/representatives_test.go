package governance

import (
	"bytes"
	"context"
	"encoding/json"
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

type repClock struct {
	mu  sync.RWMutex
	now time.Time
}

func newRepClock(t time.Time) *repClock {
	return &repClock{now: t.UTC()}
}

func (c *repClock) Now() time.Time {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.now
}

func (c *repClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t.UTC()
}

func (c *repClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func TestRepresentativeHandlersValidationAndScopingUnit(t *testing.T) {
	fixedNow := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)
	clock := newRepClock(fixedNow)

	orgID := db.NewUUIDv7()
	staffID := db.NewUUIDv7()
	applicantID := db.NewUUIDv7()
	otherUserID := db.NewUUIDv7()
	repUserID := db.NewUUIDv7()
	consentID := db.NewUUIDv7()

	h := NewHandler(Options{Now: clock.Now}) // nil pool/auth — exercises pure handler validation & scoping
	router := chi.NewRouter()
	h.RegisterRoutes(router)

	staffTC := &db.TenantContext{
		OrganisationID: orgID,
		UserID:         staffID,
		Roles:          []string{"intake-officer"},
		Permissions: map[string]bool{
			string(permissions.PermApplicationCreate):       true,
			string(permissions.PermApplicationUpdateIntake): true,
			string(permissions.PermApplicationAssign):       true,
		},
	}
	applicantTC := &db.TenantContext{
		OrganisationID: orgID,
		UserID:         applicantID,
		Roles:          []string{"applicant"},
		Permissions: map[string]bool{
			string(permissions.PermApplicationCreate): true,
		},
	}
	noPermTC := &db.TenantContext{
		OrganisationID: orgID,
		UserID:         staffID,
		Roles:          []string{"observer"},
		Permissions:    map[string]bool{},
	}

	reqWithTC := func(tc *db.TenantContext, method, target string, payload any) *httptest.ResponseRecorder {
		t.Helper()
		var buf bytes.Buffer
		if payload != nil {
			_ = json.NewEncoder(&buf).Encode(payload)
		}
		req := httptest.NewRequest(method, target, &buf)
		req.Header.Set("Content-Type", "application/json")
		if tc != nil {
			req = req.WithContext(db.WithTenantContext(req.Context(), tc))
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	// Missing permission -> 403 across list, create, and patch.
	if rec := reqWithTC(noPermTC, "GET", "/api/representatives", nil); rec.Code != http.StatusForbidden {
		t.Errorf("GET /api/representatives without perm = %d, want 403", rec.Code)
	}
	if rec := reqWithTC(noPermTC, "POST", "/api/representatives", map[string]any{
		"subjectUserId":        applicantID,
		"representativeUserId": repUserID,
		"purpose":              "Assist with application",
		"consentRecordId":      consentID,
	}); rec.Code != http.StatusForbidden {
		t.Errorf("POST /api/representatives without perm = %d, want 403", rec.Code)
	}
	if rec := reqWithTC(noPermTC, "PATCH", "/api/representatives/"+db.NewUUIDv7(), map[string]any{
		"operation": "revoke",
	}); rec.Code != http.StatusForbidden {
		t.Errorf("PATCH /api/representatives without perm = %d, want 403", rec.Code)
	}

	// Applicant-only role cannot list all org representative authorisations.
	if rec := reqWithTC(applicantTC, "GET", "/api/representatives", nil); rec.Code != http.StatusForbidden {
		t.Errorf("applicant GET /api/representatives = %d, want 403", rec.Code)
	}

	// POST /api/representatives validation errors -> 400.
	badRequests := []struct {
		name string
		body map[string]any
	}{
		{"invalid subjectUserId", map[string]any{
			"subjectUserId":        "bad-uuid",
			"representativeUserId": repUserID,
			"purpose":              "Assist",
			"consentRecordId":      consentID,
		}},
		{"invalid representativeUserId", map[string]any{
			"subjectUserId":        applicantID,
			"representativeUserId": "bad-uuid",
			"purpose":              "Assist",
			"consentRecordId":      consentID,
		}},
		{"invalid consentRecordId", map[string]any{
			"subjectUserId":        applicantID,
			"representativeUserId": repUserID,
			"purpose":              "Assist",
			"consentRecordId":      "bad-uuid",
		}},
		{"blank purpose", map[string]any{
			"subjectUserId":        applicantID,
			"representativeUserId": repUserID,
			"purpose":              "   ",
			"consentRecordId":      consentID,
		}},
		{"purpose exceeds 500 runes", map[string]any{
			"subjectUserId":        applicantID,
			"representativeUserId": repUserID,
			"purpose":              strings.Repeat("ŋ", 501),
			"consentRecordId":      consentID,
		}},
		{"malformed expiresAt", map[string]any{
			"subjectUserId":        applicantID,
			"representativeUserId": repUserID,
			"purpose":              "Assist",
			"consentRecordId":      consentID,
			"expiresAt":            "not-a-timestamp",
		}},
		{"past expiresAt", map[string]any{
			"subjectUserId":        applicantID,
			"representativeUserId": repUserID,
			"purpose":              "Assist",
			"consentRecordId":      consentID,
			"expiresAt":            fixedNow.Add(-time.Second).Format(time.RFC3339),
		}},
		{"expiresAt equal to now", map[string]any{
			"subjectUserId":        applicantID,
			"representativeUserId": repUserID,
			"purpose":              "Assist",
			"consentRecordId":      consentID,
			"expiresAt":            fixedNow.Format(time.RFC3339),
		}},
	}
	for _, tc := range badRequests {
		rec := reqWithTC(staffTC, "POST", "/api/representatives", tc.body)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("POST /api/representatives (%s) = %d, want 400: %s", tc.name, rec.Code, rec.Body.String())
		}
	}

	// Self-representation refused with 403.
	if rec := reqWithTC(staffTC, "POST", "/api/representatives", map[string]any{
		"subjectUserId":        applicantID,
		"representativeUserId": applicantID,
		"purpose":              "Self representation",
		"consentRecordId":      consentID,
	}); rec.Code != http.StatusForbidden {
		t.Errorf("POST /api/representatives self-representation = %d, want 403", rec.Code)
	}

	// Applicant-only role requesting representative for another subject -> 403.
	if rec := reqWithTC(applicantTC, "POST", "/api/representatives", map[string]any{
		"subjectUserId":        otherUserID,
		"representativeUserId": repUserID,
		"purpose":              "Foreign subject request",
		"consentRecordId":      consentID,
	}); rec.Code != http.StatusForbidden {
		t.Errorf("applicant POST /api/representatives foreign subject = %d, want 403", rec.Code)
	}

	// PATCH /api/representatives/{id} validation.
	if rec := reqWithTC(staffTC, "PATCH", "/api/representatives/"+db.NewUUIDv7(), map[string]any{
		"operation": "suspend",
	}); rec.Code != http.StatusBadRequest {
		t.Errorf("PATCH /api/representatives unknown operation = %d, want 400", rec.Code)
	}
	if rec := reqWithTC(staffTC, "PATCH", "/api/representatives/not-a-uuid", map[string]any{
		"operation": "activate",
	}); rec.Code != http.StatusForbidden {
		t.Errorf("PATCH /api/representatives non-UUID id = %d, want 403", rec.Code)
	}
}

type repTestEnv struct {
	t      *testing.T
	pool   *pgxpool.Pool
	clock  *repClock
	router chi.Router

	orgA        string
	staffA      testActor
	applicantA1 testActor
	applicantA2 testActor
	repUserA    testActor

	orgB       string
	staffB     testActor
	applicantB testActor
	repUserB   testActor
}

func setupRepresentativeEnv(t *testing.T) *repTestEnv {
	t.Helper()
	pool := openGovernanceTestPool(t)
	ctx := context.Background()
	cfg := &config.Config{
		NodeEnv:          "test",
		AppURL:           "http://localhost:3000",
		BetterAuthSecret: "0123456789abcdef0123456789abcdef",
	}

	clock := newRepClock(time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC))

	var cleanupOrgs []string
	var cleanupUsers []string
	t.Cleanup(func() {
		for _, oid := range cleanupOrgs {
			_, _ = pool.Exec(context.Background(), `DELETE FROM organisations WHERE id = $1`, oid)
		}
		for _, uid := range cleanupUsers {
			_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, uid)
		}
	})

	createOrg := func(name string) string {
		oid := db.NewUUIDv7()
		slug := "rep-test-" + oid[len(oid)-8:]
		if _, err := pool.Exec(ctx, `INSERT INTO organisations (id, legal_name, slug, status) VALUES ($1, $2, $3, 'active')`, oid, name, slug); err != nil {
			t.Fatalf("insert org %s: %v", name, err)
		}
		cleanupOrgs = append(cleanupOrgs, oid)
		return oid
	}

	createUser := func(name string, withPasskey bool) string {
		uid := db.NewUUIDv7()
		email := "rep-" + uid[len(uid)-8:] + "@example.test"
		if _, err := pool.Exec(ctx, `
			INSERT INTO users (id, name, email, email_verified, is_platform_operator)
			VALUES ($1, $2, $3, true, false)
		`, uid, name, email); err != nil {
			t.Fatalf("insert user %s: %v", name, err)
		}
		if withPasskey {
			if _, err := pool.Exec(ctx, `
				INSERT INTO passkeys (id, user_id, credential_id, public_key, counter)
				VALUES ($1, $2, $3, 'pk', 0)
			`, db.NewUUIDv7(), uid, "cred-"+uid); err != nil {
				t.Fatalf("insert passkey for %s: %v", name, err)
			}
		}
		cleanupUsers = append(cleanupUsers, uid)
		return uid
	}

	createRole := func(orgID, rslug string, perms []permissions.Permission) string {
		rid := db.NewUUIDv7()
		if _, err := pool.Exec(ctx, `INSERT INTO roles (id, organisation_id, slug, name, is_system) VALUES ($1, $2, $3, $3, false)`, rid, orgID, rslug); err != nil {
			t.Fatalf("insert role %s: %v", rslug, err)
		}
		for _, p := range perms {
			if _, err := pool.Exec(ctx, `INSERT INTO permissions (key, category, description) VALUES ($1, 'administration', 'test') ON CONFLICT DO NOTHING`, string(p)); err != nil {
				t.Fatalf("ensure perm %s: %v", p, err)
			}
			if _, err := pool.Exec(ctx, `INSERT INTO role_permissions (id, role_id, permission_key) VALUES ($1, $2, $3)`, db.NewUUIDv7(), rid, string(p)); err != nil {
				t.Fatalf("insert role_perm %s: %v", p, err)
			}
		}
		return rid
	}

	createMemberAndSession := func(orgID, uid, rid string) testActor {
		mid := db.NewUUIDv7()
		if _, err := pool.Exec(ctx, `INSERT INTO memberships (id, organisation_id, user_id, status) VALUES ($1, $2, $3, 'active')`, mid, orgID, uid); err != nil {
			t.Fatalf("insert membership: %v", err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO membership_roles (id, membership_id, role_id) VALUES ($1, $2, $3)`, db.NewUUIDv7(), mid, rid); err != nil {
			t.Fatalf("insert membership_role: %v", err)
		}
		sid := db.NewUUIDv7()
		tok := "rep-sess-" + sid
		if _, err := pool.Exec(ctx, `
			INSERT INTO sessions (id, token, user_id, expires_at, active_organisation_id, last_authenticated_at)
			VALUES ($1, $2, $3, now() + interval '1 hour', $4, now())
		`, sid, tok, uid, orgID); err != nil {
			t.Fatalf("insert session: %v", err)
		}
		return testActor{
			userID:    uid,
			sessionID: sid,
			cookieVal: middleware.SignSessionToken(tok, cfg.BetterAuthSecret),
		}
	}

	staffPerms := []permissions.Permission{
		permissions.PermApplicationCreate,
		permissions.PermApplicationUpdateIntake,
		permissions.PermApplicationAssign,
		permissions.PermApplicationReadAny,
		permissions.PermAuditView,
	}
	applicantPerms := []permissions.Permission{
		permissions.PermApplicationCreate,
	}

	orgA := createOrg("Rep Test Org A")
	staffRoleA := createRole(orgA, "intake-officer", staffPerms)
	applicantRoleA := createRole(orgA, "applicant", applicantPerms)
	repRoleA := createRole(orgA, "applicant-representative", applicantPerms)

	staffA := createMemberAndSession(orgA, createUser("Staff A", true), staffRoleA)
	applicantA1 := createMemberAndSession(orgA, createUser("Applicant A1", false), applicantRoleA)
	applicantA2 := createMemberAndSession(orgA, createUser("Applicant A2", false), applicantRoleA)
	repUserA := createMemberAndSession(orgA, createUser("Representative A", false), repRoleA)

	orgB := createOrg("Rep Test Org B")
	staffRoleB := createRole(orgB, "intake-officer", staffPerms)
	applicantRoleB := createRole(orgB, "applicant", applicantPerms)
	repRoleB := createRole(orgB, "applicant-representative", applicantPerms)

	staffB := createMemberAndSession(orgB, createUser("Staff B", true), staffRoleB)
	applicantB := createMemberAndSession(orgB, createUser("Applicant B", false), applicantRoleB)
	repUserB := createMemberAndSession(orgB, createUser("Representative B", false), repRoleB)

	localProv, err := crypto.NewLocalKeyProvider(crypto.DevLocalKey)
	if err != nil {
		t.Fatalf("NewLocalKeyProvider: %v", err)
	}
	tcSvc := tenantcrypto.NewService(pool, cfg, localProv)
	auth := middleware.NewAuthenticator(pool, cfg)
	handler := NewHandler(Options{
		Pool:   pool,
		Config: cfg,
		Auth:   auth,
		Crypto: tcSvc,
		Now:    clock.Now,
	})
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	handler.RegisterRoutes(r)

	return &repTestEnv{
		t:           t,
		pool:        pool,
		clock:       clock,
		router:      r,
		orgA:        orgA,
		staffA:      staffA,
		applicantA1: applicantA1,
		applicantA2: applicantA2,
		repUserA:    repUserA,
		orgB:        orgB,
		staffB:      staffB,
		applicantB:  applicantB,
		repUserB:    repUserB,
	}
}

func (e *repTestEnv) do(actor *testActor, method, target string, body any) *httptest.ResponseRecorder {
	e.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, target, &buf)
	req.Header.Set("Content-Type", "application/json")
	if actor != nil {
		req.AddCookie(&http.Cookie{Name: middleware.SessionCookieDev, Value: actor.cookieVal})
	}
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	return rec
}

func (e *repTestEnv) recordConsent(actor *testActor, subjectUserID, purpose string, expiresAt *time.Time) ConsentRow {
	e.t.Helper()
	payload := map[string]any{
		"subjectUserId":        subjectUserID,
		"purpose":              purpose,
		"method":               "guardian_representative",
		"guardianName":         "Aunty Guardian",
		"guardianRelationship": "legal_guardian",
	}
	if expiresAt != nil {
		payload["expiresAt"] = expiresAt.UTC().Format(time.RFC3339)
	}
	rec := e.do(actor, "POST", "/api/consents", payload)
	if rec.Code != http.StatusCreated {
		e.t.Fatalf("POST /api/consents = %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Consent ConsentRow `json:"consent"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		e.t.Fatalf("decode consent response: %v", err)
	}
	return resp.Consent
}

func (e *repTestEnv) requestRep(actor *testActor, subjectUserID, repUserID, consentID, purpose string, expiresAt *time.Time) *httptest.ResponseRecorder {
	e.t.Helper()
	payload := map[string]any{
		"subjectUserId":        subjectUserID,
		"representativeUserId": repUserID,
		"purpose":              purpose,
		"consentRecordId":      consentID,
	}
	if expiresAt != nil {
		payload["expiresAt"] = expiresAt.UTC().Format(time.RFC3339)
	}
	return e.do(actor, "POST", "/api/representatives", payload)
}

func (e *repTestEnv) decodeRep(rec *httptest.ResponseRecorder) RepresentativeRow {
	e.t.Helper()
	var resp struct {
		Authorisation RepresentativeRow `json:"authorisation"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		e.t.Fatalf("decode representative response (%s): %v", rec.Body.String(), err)
	}
	return resp.Authorisation
}

func (e *repTestEnv) repStatusInDB(id string) (status string, revokedAt *time.Time) {
	e.t.Helper()
	if err := e.pool.QueryRow(context.Background(), `
		SELECT status, revoked_at FROM representative_authorisations WHERE id = $1
	`, id).Scan(&status, &revokedAt); err != nil {
		e.t.Fatalf("query representative_authorisations %s: %v", id, err)
	}
	return status, revokedAt
}

func (e *repTestEnv) hasAuditEvent(orgID, action, result, reason string, resourceID *string) bool {
	e.t.Helper()
	var count int
	var err error
	if resourceID != nil {
		err = e.pool.QueryRow(context.Background(), `
			SELECT count(*) FROM audit_events
			WHERE organisation_id = $1 AND action = $2 AND result = $3 AND reason = $4 AND resource_id = $5
		`, orgID, action, result, reason, *resourceID).Scan(&count)
	} else {
		err = e.pool.QueryRow(context.Background(), `
			SELECT count(*) FROM audit_events
			WHERE organisation_id = $1 AND action = $2 AND result = $3 AND reason = $4
		`, orgID, action, result, reason).Scan(&count)
	}
	if err != nil {
		e.t.Fatalf("query audit_events: %v", err)
	}
	return count > 0
}

func TestRepresentativeAuthorisationIntegration(t *testing.T) {
	env := setupRepresentativeEnv(t)
	baseTime := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)

	t.Run("LiveConsentRequired", func(t *testing.T) {
		env.clock.Set(baseTime)

		// 1. Non-existent consent -> 403 + audited denial.
		rec := env.requestRep(&env.staffA, env.applicantA1.userID, env.repUserA.userID, db.NewUUIDv7(), "Act for applicant", nil)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("missing consent = %d, want 403: %s", rec.Code, rec.Body.String())
		}
		if !env.hasAuditEvent(env.orgA, "representative.requested", "denied", "representative.no_live_consent", nil) {
			t.Fatal("expected representative.no_live_consent audit event")
		}

		// 2. Consent with wrong purpose (evidence-handling instead of representative-access) -> 403.
		wrongPurpose := env.recordConsent(&env.staffA, env.applicantA1.userID, "evidence-handling", nil)
		if r := env.requestRep(&env.staffA, env.applicantA1.userID, env.repUserA.userID, wrongPurpose.ID, "Wrong purpose", nil); r.Code != http.StatusForbidden {
			t.Fatalf("wrong purpose consent = %d, want 403: %s", r.Code, r.Body.String())
		}

		// 3. Consent belonging to a different subject in the same tenant -> 403.
		otherSubjConsent := env.recordConsent(&env.staffA, env.applicantA2.userID, "representative-access", nil)
		if r := env.requestRep(&env.staffA, env.applicantA1.userID, env.repUserA.userID, otherSubjConsent.ID, "Mismatched subject", nil); r.Code != http.StatusForbidden {
			t.Fatalf("different subject consent = %d, want 403: %s", r.Code, r.Body.String())
		}

		// 4. Withdrawn consent -> 403.
		withdrawnConsent := env.recordConsent(&env.staffA, env.applicantA1.userID, "representative-access", nil)
		if w := env.do(&env.staffA, "DELETE", "/api/consents/"+withdrawnConsent.ID, nil); w.Code != http.StatusOK {
			t.Fatalf("withdraw consent = %d: %s", w.Code, w.Body.String())
		}
		if r := env.requestRep(&env.staffA, env.applicantA1.userID, env.repUserA.userID, withdrawnConsent.ID, "Withdrawn consent", nil); r.Code != http.StatusForbidden {
			t.Fatalf("withdrawn consent = %d, want 403: %s", r.Code, r.Body.String())
		}

		// 5. Expired consent (expiresAt <= now) -> 403.
		pastExpiry := baseTime.Add(-time.Hour)
		expiredConsent := env.recordConsent(&env.staffA, env.applicantA1.userID, "representative-access", &pastExpiry)
		if r := env.requestRep(&env.staffA, env.applicantA1.userID, env.repUserA.userID, expiredConsent.ID, "Expired consent", nil); r.Code != http.StatusForbidden {
			t.Fatalf("expired consent = %d, want 403: %s", r.Code, r.Body.String())
		}

		// 6. Cross-tenant consent (Org B consent ID used in Org A) -> 403.
		orgBConsent := env.recordConsent(&env.staffB, env.applicantB.userID, "representative-access", nil)
		if r := env.requestRep(&env.staffA, env.applicantA1.userID, env.repUserA.userID, orgBConsent.ID, "Cross-tenant consent", nil); r.Code != http.StatusForbidden {
			t.Fatalf("cross-tenant consent = %d, want 403: %s", r.Code, r.Body.String())
		}

		// 7. Unknown representative account (user only in Org B) -> 403 + audited denial.
		shortConsentExpiry := baseTime.Add(2 * time.Hour)
		liveConsent := env.recordConsent(&env.staffA, env.applicantA1.userID, "representative-access", &shortConsentExpiry)
		if r := env.requestRep(&env.staffA, env.applicantA1.userID, env.repUserB.userID, liveConsent.ID, "Foreign rep user", nil); r.Code != http.StatusForbidden {
			t.Fatalf("unknown representative user = %d, want 403: %s", r.Code, r.Body.String())
		}
		if !env.hasAuditEvent(env.orgA, "representative.requested", "denied", "representative.unknown_account", nil) {
			t.Fatal("expected representative.unknown_account audit event")
		}

		// 8. Valid live consent in same tenant -> 201 pending.
		okRec := env.requestRep(&env.staffA, env.applicantA1.userID, env.repUserA.userID, liveConsent.ID, "Guardian representation", nil)
		if okRec.Code != http.StatusCreated {
			t.Fatalf("valid live consent request = %d, want 201: %s", okRec.Code, okRec.Body.String())
		}
		pendingRep := env.decodeRep(okRec)
		if pendingRep.Status != "pending" || pendingRep.ConsentRecordID == nil || *pendingRep.ConsentRecordID != liveConsent.ID {
			t.Fatalf("unexpected pending authorisation: %+v", pendingRep)
		}

		// 9. If linked consent expires before activation, PATCH activate must be refused with 403.
		env.clock.Set(shortConsentExpiry.Add(time.Minute))
		lapsedAct := env.do(&env.staffA, "PATCH", "/api/representatives/"+pendingRep.ID, map[string]any{"operation": "activate"})
		if lapsedAct.Code != http.StatusForbidden {
			t.Fatalf("activate after linked consent expired = %d, want 403: %s", lapsedAct.Code, lapsedAct.Body.String())
		}
		if !env.hasAuditEvent(env.orgA, "representative.activated", "denied", "representative.consent_lapsed", &pendingRep.ID) {
			t.Fatal("expected representative.consent_lapsed audit event")
		}
		if st, _ := env.repStatusInDB(pendingRep.ID); st != "pending" {
			t.Fatalf("status after refused activation = %q, want pending", st)
		}
	})

	t.Run("ExpiryValidationAndLifecycle", func(t *testing.T) {
		env.clock.Set(baseTime)
		liveConsent := env.recordConsent(&env.staffA, env.applicantA1.userID, "representative-access", nil)

		// 1. Past expiresAt refused (400).
		past := baseTime.Add(-10 * time.Minute)
		if r := env.requestRep(&env.staffA, env.applicantA1.userID, env.repUserA.userID, liveConsent.ID, "Past expiry", &past); r.Code != http.StatusBadRequest {
			t.Fatalf("past expiresAt = %d, want 400: %s", r.Code, r.Body.String())
		}

		// 2. Exact current timestamp refused (400).
		exactNow := baseTime
		if r := env.requestRep(&env.staffA, env.applicantA1.userID, env.repUserA.userID, liveConsent.ID, "Zero window", &exactNow); r.Code != http.StatusBadRequest {
			t.Fatalf("exact-now expiresAt = %d, want 400: %s", r.Code, r.Body.String())
		}

		// 3. Active unexpired window accepted and activated.
		windowEnd := baseTime.Add(48 * time.Hour)
		created := env.requestRep(&env.staffA, env.applicantA1.userID, env.repUserA.userID, liveConsent.ID, "Unexpired window", &windowEnd)
		if created.Code != http.StatusCreated {
			t.Fatalf("future expiresAt create = %d, want 201: %s", created.Code, created.Body.String())
		}
		activeRep := env.decodeRep(created)
		if activeRep.ExpiresAt == nil || !activeRep.ExpiresAt.Equal(windowEnd) {
			t.Fatalf("created expiresAt = %v, want %v", activeRep.ExpiresAt, windowEnd)
		}

		actRec := env.do(&env.staffA, "PATCH", "/api/representatives/"+activeRep.ID, map[string]any{"operation": "activate"})
		if actRec.Code != http.StatusOK {
			t.Fatalf("activate within window = %d, want 200: %s", actRec.Code, actRec.Body.String())
		}
		activated := env.decodeRep(actRec)
		if activated.Status != "active" || activated.GrantedAt == nil {
			t.Fatalf("expected active authorisation with grantedAt, got %+v", activated)
		}

		// 4. Create a second pending authorisation with a shorter window and let it expire before activation.
		shortEnd := baseTime.Add(2 * time.Hour)
		pendingCreated := env.requestRep(&env.staffA, env.applicantA1.userID, env.repUserA.userID, liveConsent.ID, "Will expire while pending", &shortEnd)
		if pendingCreated.Code != http.StatusCreated {
			t.Fatalf("short window create = %d, want 201: %s", pendingCreated.Code, pendingCreated.Body.String())
		}
		shortRep := env.decodeRep(pendingCreated)

		env.clock.Set(shortEnd.Add(time.Second))
		expiredAct := env.do(&env.staffA, "PATCH", "/api/representatives/"+shortRep.ID, map[string]any{"operation": "activate"})
		if expiredAct.Code != http.StatusForbidden {
			t.Fatalf("activate expired pending authorisation = %d, want 403: %s", expiredAct.Code, expiredAct.Body.String())
		}
		if !env.hasAuditEvent(env.orgA, "representative.activated", "denied", "representative.expired", &shortRep.ID) {
			t.Fatal("expected representative.expired audit event")
		}
		if st, _ := env.repStatusInDB(shortRep.ID); st == "active" {
			t.Fatal("expired pending authorisation must never become active")
		}

		// 5. Advance clock past the active authorisation's expiresAt: it must no longer qualify as an active authority.
		env.clock.Set(windowEnd.Add(time.Minute))
		var activeCount int
		if err := env.pool.QueryRow(context.Background(), `
			SELECT count(*)
			FROM representative_authorisations
			WHERE organisation_id = $1
			  AND id = $2
			  AND status = 'active'
			  AND revoked_at IS NULL
			  AND (expires_at IS NULL OR expires_at > $3)
		`, env.orgA, activeRep.ID, env.clock.Now()).Scan(&activeCount); err != nil {
			t.Fatalf("check active authorisation window: %v", err)
		}
		if activeCount != 0 {
			t.Fatalf("expired authorisation still counted as active (%d)", activeCount)
		}

		// 6. An authorisation marked 'expired' cannot be activated either (403).
		if _, err := env.pool.Exec(context.Background(), `
			UPDATE representative_authorisations SET status = 'expired' WHERE id = $1
		`, shortRep.ID); err != nil {
			t.Fatalf("mark expired: %v", err)
		}
		if reAct := env.do(&env.staffA, "PATCH", "/api/representatives/"+shortRep.ID, map[string]any{"operation": "activate"}); reAct.Code != http.StatusForbidden {
			t.Fatalf("activate status=expired row = %d, want 403", reAct.Code)
		}
	})

	t.Run("ConsentWithdrawalRevokesAuthorisations", func(t *testing.T) {
		env.clock.Set(baseTime)

		consentA1 := env.recordConsent(&env.staffA, env.applicantA1.userID, "representative-access", nil)
		consentA2 := env.recordConsent(&env.staffA, env.applicantA2.userID, "representative-access", nil)

		// One active and one pending authorisation backed by consentA1.
		rec1 := env.requestRep(&env.staffA, env.applicantA1.userID, env.repUserA.userID, consentA1.ID, "Active guardian authority", nil)
		if rec1.Code != http.StatusCreated {
			t.Fatalf("create rep1 = %d: %s", rec1.Code, rec1.Body.String())
		}
		rep1 := env.decodeRep(rec1)
		if act := env.do(&env.staffA, "PATCH", "/api/representatives/"+rep1.ID, map[string]any{"operation": "activate"}); act.Code != http.StatusOK {
			t.Fatalf("activate rep1 = %d: %s", act.Code, act.Body.String())
		}

		rec2 := env.requestRep(&env.staffA, env.applicantA1.userID, env.repUserA.userID, consentA1.ID, "Pending second authority", nil)
		if rec2.Code != http.StatusCreated {
			t.Fatalf("create rep2 = %d: %s", rec2.Code, rec2.Body.String())
		}
		rep2 := env.decodeRep(rec2)

		// Unrelated active authorisation backed by consentA2 (control).
		recControl := env.requestRep(&env.staffA, env.applicantA2.userID, env.repUserA.userID, consentA2.ID, "Unrelated applicant authority", nil)
		if recControl.Code != http.StatusCreated {
			t.Fatalf("create control rep = %d: %s", recControl.Code, recControl.Body.String())
		}
		repControl := env.decodeRep(recControl)
		if act := env.do(&env.staffA, "PATCH", "/api/representatives/"+repControl.ID, map[string]any{"operation": "activate"}); act.Code != http.StatusOK {
			t.Fatalf("activate control rep = %d: %s", act.Code, act.Body.String())
		}

		// Withdraw consentA1.
		wRec := env.do(&env.staffA, "DELETE", "/api/consents/"+consentA1.ID, nil)
		if wRec.Code != http.StatusOK {
			t.Fatalf("DELETE /api/consents/%s = %d: %s", consentA1.ID, wRec.Code, wRec.Body.String())
		}

		// Both linked authorisations (active and pending) must be automatically revoked.
		for _, id := range []string{rep1.ID, rep2.ID} {
			st, revAt := env.repStatusInDB(id)
			if st != "revoked" || revAt == nil {
				t.Fatalf("authorisation %s after consent withdrawal: status=%q revokedAt=%v, want revoked + non-nil", id, st, revAt)
			}
			if !env.hasAuditEvent(env.orgA, "representative.revoked", "success", "consent.withdrawn", &id) {
				t.Fatalf("expected representative.revoked audit event with reason=consent.withdrawn for %s", id)
			}
		}

		// Verify consent.withdrawn audit metadata reports revokedRepresentativeCount == 2.
		var afterMeta []byte
		if err := env.pool.QueryRow(context.Background(), `
			SELECT after_meta FROM audit_events
			WHERE organisation_id = $1 AND action = 'consent.withdrawn' AND resource_id = $2
			ORDER BY timestamp DESC LIMIT 1
		`, env.orgA, consentA1.ID).Scan(&afterMeta); err != nil {
			t.Fatalf("query consent.withdrawn audit: %v", err)
		}
		var meta map[string]any
		if err := json.Unmarshal(afterMeta, &meta); err != nil {
			t.Fatalf("unmarshal consent.withdrawn after_meta: %v", err)
		}
		if cnt, _ := meta["revokedRepresentativeCount"].(float64); int(cnt) != 2 {
			t.Fatalf("revokedRepresentativeCount = %v, want 2", meta["revokedRepresentativeCount"])
		}

		// Unrelated applicantA2 authorisation must remain active.
		if st, revAt := env.repStatusInDB(repControl.ID); st != "active" || revAt != nil {
			t.Fatalf("unrelated authorisation mutated: status=%q revokedAt=%v", st, revAt)
		}
	})

	t.Run("ApplicantSelfScoping", func(t *testing.T) {
		env.clock.Set(baseTime)

		// 1. Applicant A1 can grant own consent, request own representative, activate, and revoke.
		ownConsentRec := env.do(&env.applicantA1, "POST", "/api/consents", map[string]any{
			"subjectUserId": env.applicantA1.userID,
			"purpose":       "representative-access",
		})
		if ownConsentRec.Code != http.StatusCreated {
			t.Fatalf("applicant own consent = %d: %s", ownConsentRec.Code, ownConsentRec.Body.String())
		}
		var ownConsentResp struct {
			Consent ConsentRow `json:"consent"`
		}
		_ = json.Unmarshal(ownConsentRec.Body.Bytes(), &ownConsentResp)
		if ownConsentResp.Consent.Method != "online_portal" {
			t.Fatalf("applicant consent default method = %q, want online_portal", ownConsentResp.Consent.Method)
		}

		selfReq := env.requestRep(&env.applicantA1, env.applicantA1.userID, env.repUserA.userID, ownConsentResp.Consent.ID, "My family representative", nil)
		if selfReq.Code != http.StatusCreated {
			t.Fatalf("applicant own representative request = %d, want 201: %s", selfReq.Code, selfReq.Body.String())
		}
		selfRep := env.decodeRep(selfReq)

		if act := env.do(&env.applicantA1, "PATCH", "/api/representatives/"+selfRep.ID, map[string]any{"operation": "activate"}); act.Code != http.StatusOK {
			t.Fatalf("applicant activate own rep = %d, want 200: %s", act.Code, act.Body.String())
		}
		if rev := env.do(&env.applicantA1, "PATCH", "/api/representatives/"+selfRep.ID, map[string]any{"operation": "revoke"}); rev.Code != http.StatusOK {
			t.Fatalf("applicant revoke own rep = %d, want 200: %s", rev.Code, rev.Body.String())
		}
		if st, _ := env.repStatusInDB(selfRep.ID); st != "revoked" {
			t.Fatalf("self-revoked rep status = %q, want revoked", st)
		}

		// 2. Seed applicant A2's consent and pending + active authorisations via staffA.
		consentA2 := env.recordConsent(&env.staffA, env.applicantA2.userID, "representative-access", nil)
		pendingA2 := env.decodeRep(env.requestRep(&env.staffA, env.applicantA2.userID, env.repUserA.userID, consentA2.ID, "A2 pending", nil))
		activeA2 := env.decodeRep(env.requestRep(&env.staffA, env.applicantA2.userID, env.repUserA.userID, consentA2.ID, "A2 active", nil))
		if act := env.do(&env.staffA, "PATCH", "/api/representatives/"+activeA2.ID, map[string]any{"operation": "activate"}); act.Code != http.StatusOK {
			t.Fatalf("activate A2 rep = %d: %s", act.Code, act.Body.String())
		}

		// 3. Applicant A1 CANNOT request, activate, or revoke for applicant A2.
		if r := env.requestRep(&env.applicantA1, env.applicantA2.userID, env.repUserA.userID, consentA2.ID, "Cross-subject attempt", nil); r.Code != http.StatusForbidden {
			t.Fatalf("applicant A1 request for A2 = %d, want 403", r.Code)
		}
		if !env.hasAuditEvent(env.orgA, "representative.requested", "denied", "representative.subject_not_self", nil) {
			t.Fatal("expected representative.requested denied audit for applicant self-scoping")
		}

		if r := env.do(&env.applicantA1, "PATCH", "/api/representatives/"+pendingA2.ID, map[string]any{"operation": "activate"}); r.Code != http.StatusForbidden {
			t.Fatalf("applicant A1 activate A2 pending rep = %d, want 403", r.Code)
		}
		if !env.hasAuditEvent(env.orgA, "representative.activated", "denied", "representative.subject_not_self", &pendingA2.ID) {
			t.Fatal("expected representative.activated denied audit for applicant self-scoping")
		}
		if st, _ := env.repStatusInDB(pendingA2.ID); st != "pending" {
			t.Fatalf("A2 pending rep mutated to %q", st)
		}

		if r := env.do(&env.applicantA1, "PATCH", "/api/representatives/"+activeA2.ID, map[string]any{"operation": "revoke"}); r.Code != http.StatusForbidden {
			t.Fatalf("applicant A1 revoke A2 active rep = %d, want 403", r.Code)
		}
		if !env.hasAuditEvent(env.orgA, "representative.revoked", "denied", "representative.subject_not_self", &activeA2.ID) {
			t.Fatal("expected representative.revoked denied audit for applicant self-scoping")
		}
		if st, _ := env.repStatusInDB(activeA2.ID); st != "active" {
			t.Fatalf("A2 active rep mutated to %q", st)
		}

		// 4. Applicant A1 cannot list org representatives.
		if r := env.do(&env.applicantA1, "GET", "/api/representatives", nil); r.Code != http.StatusForbidden {
			t.Fatalf("applicant A1 GET /api/representatives = %d, want 403", r.Code)
		}
	})

	t.Run("CrossTenantRefused", func(t *testing.T) {
		env.clock.Set(baseTime)

		// Seed Org A consent + pending + active representative authorisations.
		consentA := env.recordConsent(&env.staffA, env.applicantA1.userID, "representative-access", nil)
		pendingA := env.decodeRep(env.requestRep(&env.staffA, env.applicantA1.userID, env.repUserA.userID, consentA.ID, "Org A pending", nil))
		activeA := env.decodeRep(env.requestRep(&env.staffA, env.applicantA1.userID, env.repUserA.userID, consentA.ID, "Org A active", nil))
		if act := env.do(&env.staffA, "PATCH", "/api/representatives/"+activeA.ID, map[string]any{"operation": "activate"}); act.Code != http.StatusOK {
			t.Fatalf("activate Org A rep = %d: %s", act.Code, act.Body.String())
		}

		// 1. Staff B cannot grant a representative using Org A's consent.
		if r := env.requestRep(&env.staffB, env.applicantA1.userID, env.repUserB.userID, consentA.ID, "Cross-tenant grant", nil); r.Code != http.StatusForbidden {
			t.Fatalf("staffB cross-tenant POST /api/representatives = %d, want 403: %s", r.Code, r.Body.String())
		}

		// 2. Staff B cannot activate Org A's pending authorisation.
		if r := env.do(&env.staffB, "PATCH", "/api/representatives/"+pendingA.ID, map[string]any{"operation": "activate"}); r.Code != http.StatusForbidden {
			t.Fatalf("staffB cross-tenant activate = %d, want 403: %s", r.Code, r.Body.String())
		}
		if st, _ := env.repStatusInDB(pendingA.ID); st != "pending" {
			t.Fatalf("Org A pending rep mutated by Org B to %q", st)
		}

		// 3. Staff B cannot revoke Org A's active authorisation.
		if r := env.do(&env.staffB, "PATCH", "/api/representatives/"+activeA.ID, map[string]any{"operation": "revoke"}); r.Code != http.StatusForbidden {
			t.Fatalf("staffB cross-tenant revoke = %d, want 403: %s", r.Code, r.Body.String())
		}
		if st, _ := env.repStatusInDB(activeA.ID); st != "active" {
			t.Fatalf("Org A active rep mutated by Org B to %q", st)
		}

		// 4. Staff B cannot withdraw Org A's consent to indirectly revoke Org A's authorisation.
		if r := env.do(&env.staffB, "DELETE", "/api/consents/"+consentA.ID, nil); r.Code != http.StatusForbidden {
			t.Fatalf("staffB cross-tenant consent withdrawal = %d, want 403: %s", r.Code, r.Body.String())
		}
		if st, _ := env.repStatusInDB(activeA.ID); st != "active" {
			t.Fatalf("Org A active rep indirectly affected by Org B to %q", st)
		}

		// 5. Staff B's GET /api/representatives never exposes Org A's authorisations.
		listB := env.do(&env.staffB, "GET", "/api/representatives", nil)
		if listB.Code != http.StatusOK {
			t.Fatalf("staffB GET /api/representatives = %d: %s", listB.Code, listB.Body.String())
		}
		var listResp struct {
			Authorisations []RepresentativeRow `json:"authorisations"`
		}
		if err := json.Unmarshal(listB.Body.Bytes(), &listResp); err != nil {
			t.Fatalf("decode Org B list: %v", err)
		}
		for _, row := range listResp.Authorisations {
			if row.OrganisationID == env.orgA || row.ID == pendingA.ID || row.ID == activeA.ID {
				t.Fatalf("Org B list leaked Org A authorisation: %+v", row)
			}
		}
	})
}
