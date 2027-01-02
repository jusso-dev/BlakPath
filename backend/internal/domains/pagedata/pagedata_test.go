package pagedata

import (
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
	"github.com/jusso-dev/BlakPath/backend/internal/domains/applications"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/certificates"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/correspondence"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/forms"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/governance"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/meetings"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
	"github.com/jusso-dev/BlakPath/backend/internal/tenantcrypto"
)

func openTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://blakpath:blakpath@localhost:5432/blakpath_test"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pool, err := db.NewPool(ctx, &config.Config{DatabaseURL: dsn, DatabasePoolMax: 5}, db.RoleWeb)
	if err != nil {
		t.Skipf("Postgres not available: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

type actorFixture struct {
	userID    string
	sessionID string
	cookieVal string
}

type testSuite struct {
	t              *testing.T
	pool           *pgxpool.Pool
	cfg            *config.Config
	cryptoSvc      *tenantcrypto.Service
	router         chi.Router
	orgID          string
	orgSlug        string
	suspendedOrgID string
	staffAll       actorFixture // full permissions + verified MFA
	staffNoMFA     actorFixture // staff without MFA
	applicant      actorFixture // applicant-only role
	otherApplicant actorFixture // different applicant
	operator       actorFixture // platform operator (no org) + verified MFA
	operatorNoMFA  actorFixture // platform operator without MFA
}

func setupTestSuite(t *testing.T) *testSuite {
	t.Helper()
	pool := openTestPool(t)
	ctx := context.Background()
	cfg := &config.Config{
		NodeEnv:          "test",
		AppURL:           "http://localhost:3000",
		BetterAuthSecret: "0123456789abcdef0123456789abcdef",
	}

	orgID := db.NewUUIDv7()
	orgSlug := "pd-org-" + orgID[len(orgID)-8:]
	suspendedOrgID := db.NewUUIDv7()
	suspendedSlug := "pd-susp-" + suspendedOrgID[len(suspendedOrgID)-8:]

	if _, err := pool.Exec(ctx, `
		INSERT INTO organisations (id, legal_name, trading_name, organisation_type, slug, status, public_applications_open)
		VALUES ($1, 'PageData Legal Corp', 'PageData Org', 'ACCO', $2, 'active', true)
	`, orgID, orgSlug); err != nil {
		t.Fatalf("insert active org: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO organisations (id, legal_name, slug, status, public_applications_open)
		VALUES ($1, 'Suspended Org', $2, 'suspended', false)
	`, suspendedOrgID, suspendedSlug); err != nil {
		t.Fatalf("insert suspended org: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO organisation_settings (id, organisation_id, staff_idle_timeout_seconds)
		VALUES ($1, $2, 2400)
	`, db.NewUUIDv7(), orgID); err != nil {
		t.Fatalf("insert organisation_settings: %v", err)
	}

	// Create test roles scoped to orgID
	allRoleID := db.NewUUIDv7()
	if _, err := pool.Exec(ctx, `
		INSERT INTO roles (id, organisation_id, slug, name, is_system)
		VALUES ($1, $2, 'pd-super-staff', 'PD Super Staff', false)
	`, allRoleID, orgID); err != nil {
		t.Fatalf("insert allRole: %v", err)
	}
	for perm := range permissions.PermissionCatalog {
		if _, err := pool.Exec(ctx, `
			INSERT INTO role_permissions (id, role_id, permission_key) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING
		`, db.NewUUIDv7(), allRoleID, string(perm)); err != nil {
			t.Fatalf("insert role_perm %s: %v", perm, err)
		}
	}

	applicantRoleID := db.NewUUIDv7()
	if _, err := pool.Exec(ctx, `
		INSERT INTO roles (id, organisation_id, slug, name, is_system)
		VALUES ($1, $2, 'applicant', 'Applicant', false)
	`, applicantRoleID, orgID); err != nil {
		t.Fatalf("insert applicantRole: %v", err)
	}
	for _, perm := range []permissions.Permission{
		permissions.PermApplicationCreate,
		permissions.PermApplicationReadOwn,
		permissions.PermEvidenceUploadOwn,
	} {
		if _, err := pool.Exec(ctx, `
			INSERT INTO role_permissions (id, role_id, permission_key) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING
		`, db.NewUUIDv7(), applicantRoleID, string(perm)); err != nil {
			t.Fatalf("insert applicant role_perm: %v", err)
		}
	}

	var cleanupUsers []string
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM organisations WHERE id = ANY($1::uuid[])`, []string{orgID, suspendedOrgID})
		for _, uid := range cleanupUsers {
			_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, uid)
		}
	})

	createActor := func(name string, targetOrg *string, roleID *string, withMFA bool, isOp bool) actorFixture {
		uid := db.NewUUIDv7()
		cleanupUsers = append(cleanupUsers, uid)
		email := strings.ToLower(strings.ReplaceAll(name, " ", "-")) + "-" + uid[len(uid)-6:] + "@example.test"
		if _, err := pool.Exec(ctx, `
			INSERT INTO users (id, name, email, email_verified, is_platform_operator, two_factor_enabled)
			VALUES ($1, $2, $3, true, $4, $5)
		`, uid, name, email, isOp, withMFA); err != nil {
			t.Fatalf("insert user %s: %v", name, err)
		}
		if withMFA {
			if _, err := pool.Exec(ctx, `
				INSERT INTO two_factors (id, user_id, secret, backup_codes, verified)
				VALUES ($1, $2, 'JBSWY3DPEHPK3PXP', '[]', true)
			`, db.NewUUIDv7(), uid); err != nil {
				t.Fatalf("insert two_factor: %v", err)
			}
		}
		if targetOrg != nil {
			mid := db.NewUUIDv7()
			if _, err := pool.Exec(ctx, `
				INSERT INTO memberships (id, organisation_id, user_id, status)
				VALUES ($1, $2, $3, 'active')
			`, mid, *targetOrg, uid); err != nil {
				t.Fatalf("insert membership: %v", err)
			}
			if roleID != nil {
				if _, err := pool.Exec(ctx, `
					INSERT INTO membership_roles (id, membership_id, role_id) VALUES ($1, $2, $3)
				`, db.NewUUIDv7(), mid, *roleID); err != nil {
					t.Fatalf("insert membership_role: %v", err)
				}
			}
		}
		sessID := db.NewUUIDv7()
		rawToken := "tok-" + sessID
		now := time.Now().UTC()
		if _, err := pool.Exec(ctx, `
			INSERT INTO sessions (id, token, user_id, expires_at, created_at, updated_at, active_organisation_id, last_authenticated_at)
			VALUES ($1, $2, $3, $4, $5, $5, $6, $5)
		`, sessID, rawToken, uid, now.Add(2*time.Hour), now, targetOrg); err != nil {
			t.Fatalf("insert session: %v", err)
		}
		return actorFixture{
			userID:    uid,
			sessionID: sessID,
			cookieVal: middleware.SignSessionToken(rawToken, cfg.BetterAuthSecret),
		}
	}

	localProv, err := crypto.NewLocalKeyProvider(crypto.DevLocalKey)
	if err != nil {
		t.Fatalf("local key provider: %v", err)
	}
	cryptoSvc := tenantcrypto.NewService(pool, cfg, localProv)
	auth := middleware.NewAuthenticator(pool, cfg)
	limiter := middleware.NewRateLimiter(middleware.NewMemoryCounterStore(nil), cfg)

	appsH := applications.NewHandler(pool, cfg, auth, cryptoSvc, nil, nil)
	meetingsH := meetings.NewHandler(pool, auth, cryptoSvc, nil)
	certsH := certificates.NewHandler(pool, cfg, auth, cryptoSvc, nil, limiter)
	corrH := correspondence.NewHandler(pool, cfg, auth, cryptoSvc, nil, limiter)
	formsSvc := forms.NewService(forms.ServiceOptions{Pool: pool, Config: cfg, Crypto: cryptoSvc})
	formsH := forms.NewHandler(formsSvc, cfg, auth, limiter)
	govH := governance.NewHandler(governance.Options{Pool: pool, Config: cfg, Auth: auth, Crypto: cryptoSvc})

	pdHandler := NewHandler(Deps{
		Pool:           pool,
		Config:         cfg,
		Auth:           auth,
		Crypto:         cryptoSvc,
		Limiter:        limiter,
		Applications:   appsH,
		Meetings:       meetingsH,
		Certificates:   certsH,
		Correspondence: corrH,
		Forms:          formsH,
		Governance:     govH,
	})

	r := chi.NewRouter()
	pdHandler.RegisterRoutes(r)

	return &testSuite{
		t:              t,
		pool:           pool,
		cfg:            cfg,
		cryptoSvc:      cryptoSvc,
		router:         r,
		orgID:          orgID,
		orgSlug:        orgSlug,
		suspendedOrgID: suspendedOrgID,
		staffAll:       createActor("Staff All", &orgID, &allRoleID, true, false),
		staffNoMFA:     createActor("Staff NoMFA", &orgID, &allRoleID, false, false),
		applicant:      createActor("Applicant One", &orgID, &applicantRoleID, false, false),
		otherApplicant: createActor("Applicant Two", &orgID, &applicantRoleID, false, false),
		operator:       createActor("Platform Op", nil, nil, true, true),
		operatorNoMFA:  createActor("Platform Op NoMFA", nil, nil, false, true),
	}
}

func (s *testSuite) get(path string, actor *actorFixture) (*httptest.ResponseRecorder, map[string]any) {
	s.t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if actor != nil {
		req.AddCookie(&http.Cookie{
			Name:  middleware.SessionCookieDev,
			Value: actor.cookieVal,
		})
	}
	rr := httptest.NewRecorder()
	s.router.ServeHTTP(rr, req)
	var body map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &body)
	return rr, body
}

func TestPageDataShellsAndAuthRoutes(t *testing.T) {
	s := setupTestSuite(t)
	ctx := context.Background()

	// 1. Unauthenticated shell requests -> 401
	for _, path := range []string{
		"/api/page-data/shell/applicant",
		"/api/page-data/shell/staff",
		"/api/page-data/shell/key-custody",
		"/api/page-data/shell/operator",
	} {
		rr, _ := s.get(path, nil)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("GET %s without session = %d, want 401", path, rr.Code)
		}
	}

	// 2. Staff without MFA -> 403 STAFF_MFA_REQUIRED on /shell/staff, 200 on /shell/key-custody
	rr, body := s.get("/api/page-data/shell/staff", &s.staffNoMFA)
	if rr.Code != http.StatusForbidden || body["code"] != "STAFF_MFA_REQUIRED" {
		t.Fatalf("staff without MFA /shell/staff = %d %v, want 403 STAFF_MFA_REQUIRED", rr.Code, body)
	}
	rr, body = s.get("/api/page-data/shell/key-custody", &s.staffNoMFA)
	if rr.Code != http.StatusOK || body["activeOrganisationId"] != s.orgID {
		t.Fatalf("staff without MFA /shell/key-custody = %d %v, want 200", rr.Code, body)
	}

	// 3. Staff with MFA -> 200 with tools + idleTimeoutMinutes (2400/60 = 40) + locked: nil
	rr, body = s.get("/api/page-data/shell/staff", &s.staffAll)
	if rr.Code != http.StatusOK {
		t.Fatalf("staff with MFA /shell/staff = %d %v", rr.Code, body)
	}
	if body["idleTimeoutMinutes"] != float64(40) {
		t.Fatalf("idleTimeoutMinutes = %v, want 40", body["idleTimeoutMinutes"])
	}
	tools, _ := body["tools"].([]any)
	if len(tools) != len(staffToolSpecs) {
		t.Fatalf("expected %d tools for full-perm staff, got %d", len(staffToolSpecs), len(tools))
	}
	if body["locked"] != nil {
		t.Fatalf("expected unlocked org, got locked=%v", body["locked"])
	}

	// 4. Applicant hitting /shell/staff -> redirect /portal; hitting /shell/applicant -> 200
	rr, body = s.get("/api/page-data/shell/staff", &s.applicant)
	if rr.Code != http.StatusOK || body["redirect"] != "/portal" {
		t.Fatalf("applicant /shell/staff = %d %v, want redirect /portal", rr.Code, body)
	}
	rr, body = s.get("/api/page-data/shell/applicant", &s.applicant)
	if rr.Code != http.StatusOK || body["activeOrganisationId"] != s.orgID || body["unavailable"] != false {
		t.Fatalf("applicant /shell/applicant = %d %v, want 200", rr.Code, body)
	}

	// 5. Operator shell: non-operator -> 403, op without MFA -> STAFF_MFA_REQUIRED, op with MFA -> 200
	rr, _ = s.get("/api/page-data/shell/operator", &s.staffAll)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("non-operator /shell/operator = %d, want 403", rr.Code)
	}
	rr, body = s.get("/api/page-data/shell/operator", &s.operatorNoMFA)
	if rr.Code != http.StatusForbidden || body["code"] != "STAFF_MFA_REQUIRED" {
		t.Fatalf("operator without MFA = %d %v, want 403 STAFF_MFA_REQUIRED", rr.Code, body)
	}
	rr, body = s.get("/api/page-data/shell/operator", &s.operator)
	if rr.Code != http.StatusOK || body["operator"] != true {
		t.Fatalf("operator with MFA = %d %v, want 200 operator=true", rr.Code, body)
	}

	// 6. Home redirects
	rr, body = s.get("/api/page-data/home", nil)
	if rr.Code != http.StatusOK || body["redirectTo"] != "/sign-in" {
		t.Fatalf("signed-out /home = %d %v", rr.Code, body)
	}
	rr, body = s.get("/api/page-data/home", &s.operator)
	if rr.Code != http.StatusOK || body["redirectTo"] != "/select-organisation" {
		t.Fatalf("operator /home = %d %v", rr.Code, body)
	}
	rr, body = s.get("/api/page-data/home", &s.applicant)
	if rr.Code != http.StatusOK || body["redirectTo"] != "/portal" {
		t.Fatalf("applicant /home = %d %v", rr.Code, body)
	}
	rr, body = s.get("/api/page-data/home", &s.staffAll)
	if rr.Code != http.StatusOK || body["redirectTo"] != "/dashboard" {
		t.Fatalf("staff /home = %d %v", rr.Code, body)
	}

	// 7. Select organisation
	rr, body = s.get("/api/page-data/select-organisation", nil)
	if rr.Code != http.StatusOK || body["signedIn"] != false {
		t.Fatalf("signed-out /select-organisation = %d %v", rr.Code, body)
	}
	rr, body = s.get("/api/page-data/select-organisation", &s.staffAll)
	if rr.Code != http.StatusOK || body["signedIn"] != true || body["activeOrganisationId"] != s.orgID {
		t.Fatalf("signed-in /select-organisation = %d %v", rr.Code, body)
	}

	// 8. Public organisations directory & apply + public verify/forms/correspondence/join
	rr, body = s.get("/api/page-data/organisations", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /organisations = %d", rr.Code)
	}
	rr, body = s.get("/api/page-data/organisations/"+s.orgSlug+"/apply", nil)
	if rr.Code != http.StatusOK || body["organisation"] == nil || body["signedIn"] != false {
		t.Fatalf("GET /organisations/%s/apply = %d %v", s.orgSlug, rr.Code, body)
	}
	rr, body = s.get("/api/page-data/organisations/does-not-exist/apply", nil)
	if rr.Code != http.StatusOK || body["organisation"] != nil {
		t.Fatalf("GET unknown org apply = %d %v, want organisation=null", rr.Code, body)
	}

	rr, body = s.get("/api/page-data/verify/NO-SUCH-CODE", nil)
	if rr.Code != http.StatusOK || body["status"] != "not_found" {
		t.Fatalf("GET /verify/NO-SUCH-CODE = %d %v", rr.Code, body)
	}
	rr, body = s.get("/api/page-data/public-forms/bad-token", nil)
	if rr.Code != http.StatusOK || body["status"] != "invalid" {
		t.Fatalf("GET /public-forms/bad-token = %d %v", rr.Code, body)
	}
	rr, body = s.get("/api/page-data/public-correspondence/bad-token", nil)
	if rr.Code != http.StatusOK || body["status"] != "invalid" {
		t.Fatalf("GET /public-correspondence/bad-token = %d %v", rr.Code, body)
	}

	// Join invitation preview
	rawInvToken := "join-tok-" + db.NewUUIDv7()
	var roleID string
	if err := s.pool.QueryRow(ctx, `SELECT id FROM roles WHERE organisation_id = $1 LIMIT 1`, s.orgID).Scan(&roleID); err != nil {
		t.Fatalf("find role: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO membership_invitations (id, organisation_id, email, role_id, token_hash, status, expires_at, last_sent_at)
		VALUES ($1, $2, 'invitee@example.test', $3, $4, 'pending', $5, now())
	`, db.NewUUIDv7(), s.orgID, roleID, crypto.SHA256Hex(rawInvToken), time.Now().UTC().Add(24*time.Hour)); err != nil {
		t.Fatalf("insert invitation: %v", err)
	}
	rr, body = s.get("/api/page-data/join/"+rawInvToken, nil)
	if rr.Code != http.StatusOK || body["preview"] == nil {
		t.Fatalf("GET /join/{token} = %d %v", rr.Code, body)
	}
	preview := body["preview"].(map[string]any)
	if preview["organisationName"] != "PageData Legal Corp" || !strings.HasSuffix(preview["emailHint"].(string), "@example.test") {
		t.Fatalf("unexpected join preview: %v", preview)
	}
}

func TestPageDataPortalNeverLeaksInternalNotes(t *testing.T) {
	s := setupTestSuite(t)
	ctx := context.Background()

	appID := db.NewUUIDv7()
	sealedName, err := s.cryptoSvc.SealField(ctx, s.orgID, "applications", "applicant_name", appID, "Kira Ngarrindjeri")
	if err != nil {
		t.Fatalf("seal applicant_name: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO applications (id, organisation_id, reference, applicant_user_id, applicant_name, status, priority)
		VALUES ($1, $2, 'APP-2026-PORTAL', $3, $4, 'in_review', 'normal')
	`, appID, s.orgID, s.applicant.userID, sealedName); err != nil {
		t.Fatalf("insert application: %v", err)
	}

	sharedNoteID := db.NewUUIDv7()
	internalNoteID := db.NewUUIDv7()
	sealedShared, _ := s.cryptoSvc.SealField(ctx, s.orgID, "application_notes", "body", sharedNoteID, "Shared message for applicant")
	sealedInternal, _ := s.cryptoSvc.SealField(ctx, s.orgID, "application_notes", "body", internalNoteID, "SECRET INTERNAL STAFF NOTE")
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO application_notes (id, organisation_id, application_id, author_user_id, body, visibility)
		VALUES ($1, $2, $3, $4, $5, 'shared'),
		       ($6, $2, $3, $4, $7, 'internal')
	`, sharedNoteID, s.orgID, appID, s.staffAll.userID, sealedShared, internalNoteID, sealedInternal); err != nil {
		t.Fatalf("insert notes: %v", err)
	}

	// Portal list for owner
	rr, body := s.get("/api/page-data/portal", &s.applicant)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /portal = %d %v", rr.Code, body)
	}
	apps, _ := body["applications"].([]any)
	if len(apps) != 1 {
		t.Fatalf("expected 1 portal application, got %d", len(apps))
	}

	// Portal detail for owner: shared note present, internal note NEVER present
	rr, body = s.get("/api/page-data/portal/"+appID, &s.applicant)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /portal/%s = %d %v", appID, rr.Code, body)
	}
	if strings.Contains(rr.Body.String(), "SECRET INTERNAL STAFF NOTE") {
		t.Fatalf("SECURITY FAILURE: internal note leaked to applicant portal: %s", rr.Body.String())
	}
	appView := body["application"].(map[string]any)
	sharedNotes := appView["sharedNotes"].([]any)
	if len(sharedNotes) != 1 {
		t.Fatalf("expected 1 shared note, got %d", len(sharedNotes))
	}
	if appView["canWithdraw"] != true {
		t.Fatalf("expected canWithdraw=true for in_review")
	}

	// Different applicant cannot view someone else's case
	rr, _ = s.get("/api/page-data/portal/"+appID, &s.otherApplicant)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("other applicant GET /portal/%s = %d, want 403", appID, rr.Code)
	}
}

func TestPageDataStaffCoreAndAdminEndpoints(t *testing.T) {
	s := setupTestSuite(t)
	ctx := context.Background()

	// Seed an application, meeting, form, webhook, and org key for full aggregate tests.
	appID := db.NewUUIDv7()
	sealedName, err := s.cryptoSvc.SealField(ctx, s.orgID, "applications", "applicant_name", appID, "Jarrah Wiradjuri")
	if err != nil {
		t.Fatalf("seal applicant_name: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO applications (id, organisation_id, reference, applicant_user_id, applicant_name, status, priority)
		VALUES ($1, $2, 'APP-2026-STAFF1', $3, $4, 'ready_for_committee', 'normal')
	`, appID, s.orgID, s.applicant.userID, sealedName); err != nil {
		t.Fatalf("insert application: %v", err)
	}

	meetingID := db.NewUUIDv7()
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO meetings (id, organisation_id, title, scheduled_start, status, created_by_user_id)
		VALUES ($1, $2, 'Monthly Committee', $3, 'scheduled', $4)
	`, meetingID, s.orgID, time.Now().UTC().Add(48*time.Hour), s.staffAll.userID); err != nil {
		t.Fatalf("insert meeting: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO meeting_agenda_items (id, organisation_id, meeting_id, application_id, position)
		VALUES ($1, $2, $3, $4, 1)
	`, db.NewUUIDv7(), s.orgID, meetingID, appID); err != nil {
		t.Fatalf("insert agenda item: %v", err)
	}

	formID := db.NewUUIDv7()
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO forms (id, organisation_id, title, status, fields, created_by_user_id)
		VALUES ($1, $2, 'Community Intake Form', 'draft', '[]'::jsonb, $3)
	`, formID, s.orgID, s.staffAll.userID); err != nil {
		t.Fatalf("insert form: %v", err)
	}

	// Core Staff endpoints (9)
	corePaths := []string{
		"/api/page-data/dashboard",
		"/api/page-data/applications",
		"/api/page-data/applications/" + appID,
		"/api/page-data/board",
		"/api/page-data/clients",
		"/api/page-data/meetings",
		"/api/page-data/meetings/" + meetingID,
		"/api/page-data/forms",
		"/api/page-data/forms/" + formID,
	}
	for _, p := range corePaths {
		rr, body := s.get(p, &s.staffAll)
		if rr.Code != http.StatusOK {
			t.Fatalf("GET %s = %d body=%s", p, rr.Code, rr.Body.String())
		}
		if body == nil {
			t.Fatalf("GET %s returned non-object JSON", p)
		}
	}

	// Verify application detail aggregate keys
	_, detailBody := s.get("/api/page-data/applications/"+appID, &s.staffAll)
	for _, key := range []string{"reference", "workspace", "familyLinks", "governance", "decisions", "certificates", "correspondence", "formResponses"} {
		if _, ok := detailBody[key]; !ok {
			t.Fatalf("application detail missing key %q", key)
		}
	}

	// Verify operator endpoints (2)
	for _, p := range []string{
		"/api/page-data/operator/break-glass",
		"/api/page-data/operator/feature-flags",
	} {
		rr, _ := s.get(p, &s.operator)
		if rr.Code != http.StatusOK {
			t.Fatalf("GET %s = %d body=%s", p, rr.Code, rr.Body.String())
		}
	}

	// Admin, Audit, Compliance & Settings endpoints (18)
	adminPaths := []string{
		"/api/page-data/audit",
		"/api/page-data/audit/review",
		"/api/page-data/consents",
		"/api/page-data/imports",
		"/api/page-data/reports",
		"/api/page-data/representatives",
		"/api/page-data/rights-requests",
		"/api/page-data/settings/api-keys",
		"/api/page-data/settings/break-glass",
		"/api/page-data/settings/certificate",
		"/api/page-data/settings/correspondence",
		"/api/page-data/settings/encryption-keys",
		"/api/page-data/settings/organisation",
		"/api/page-data/settings/people",
		"/api/page-data/settings/retention",
		"/api/page-data/settings/sso",
		"/api/page-data/settings/teams",
		"/api/page-data/settings/webhooks",
	}
	for _, p := range adminPaths {
		rr, body := s.get(p, &s.staffAll)
		if rr.Code != http.StatusOK {
			t.Fatalf("GET %s = %d body=%s", p, rr.Code, rr.Body.String())
		}
		if body == nil {
			t.Fatalf("GET %s returned non-object JSON", p)
		}
	}

	// Bad audit filter -> { invalid: true }
	rr, body := s.get("/api/page-data/audit?case=not-a-uuid", &s.staffAll)
	if rr.Code != http.StatusOK || body["invalid"] != true {
		t.Fatalf("GET /audit?case=not-a-uuid = %d %v, want invalid=true", rr.Code, body)
	}

	// Encryption keys: no_key initially, then ok when key exists (even when disabled!), then step_up_required when stale.
	rr, body = s.get("/api/page-data/settings/encryption-keys", &s.staffAll)
	if rr.Code != http.StatusOK || body["state"] != "no_key" {
		t.Fatalf("encryption-keys without row = %d %v, want state=no_key", rr.Code, body)
	}

	keyID := db.NewUUIDv7()
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO organisation_keys (id, organisation_id, custody_mode, kms_key_arn, key_version, status)
		VALUES ($1, $2, 'client_owned', 'arn:aws:kms:ap-southeast-2:123456789012:key/11111111-2222-3333-4444-555555555555', 1, 'disabled')
	`, keyID, s.orgID); err != nil {
		t.Fatalf("insert organisation_keys: %v", err)
	}

	// Staff shell now shows locked="disabled"
	rr, body = s.get("/api/page-data/shell/staff", &s.staffAll)
	if rr.Code != http.StatusOK || body["locked"] != "disabled" || body["keyLockedStatus"] != "disabled" {
		t.Fatalf("locked staff shell = %d %v, want locked=disabled", rr.Code, body)
	}
	// Encryption keys page remains accessible while locked!
	rr, body = s.get("/api/page-data/settings/encryption-keys", &s.staffAll)
	if rr.Code != http.StatusOK || body["state"] != "ok" || body["overview"] == nil {
		t.Fatalf("encryption-keys while disabled = %d %v, want state=ok", rr.Code, body)
	}
	// Stale last_authenticated_at (> 10m) -> state="step_up_required"
	if _, err := s.pool.Exec(ctx, `
		UPDATE sessions SET last_authenticated_at = $1 WHERE id = $2
	`, time.Now().UTC().Add(-20*time.Minute), s.staffAll.sessionID); err != nil {
		t.Fatalf("age session: %v", err)
	}
	rr, body = s.get("/api/page-data/settings/encryption-keys", &s.staffAll)
	if rr.Code != http.StatusOK || body["state"] != "step_up_required" {
		t.Fatalf("stale encryption-keys = %d %v, want state=step_up_required", rr.Code, body)
	}
}

func TestApplicationDetailSingleAuditEventAndFullShape(t *testing.T) {
	s := setupTestSuite(t)
	ctx := context.Background()

	appID := db.NewUUIDv7()
	sealedName, err := s.cryptoSvc.SealField(ctx, s.orgID, "applications", "applicant_name", appID, "Tarni Kaurna")
	if err != nil {
		t.Fatalf("seal applicant_name: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO applications (id, organisation_id, reference, applicant_user_id, applicant_name, status, priority)
		VALUES ($1, $2, 'APP-2026-AUDIT1', $3, $4, 'ready_for_committee', 'normal')
	`, appID, s.orgID, s.applicant.userID, sealedName); err != nil {
		t.Fatalf("insert application: %v", err)
	}

	// Seed evidence (with received_on date) and evidence requests.
	evID := db.NewUUIDv7()
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO evidence (
			id, organisation_id, application_id, file_name, declared_content_type,
			size_bytes, status, receipt_channel, received_on, contains_deceased_person
		) VALUES ($1, $2, $3, 'family-tree.pdf', 'application/pdf', 1024, 'clean', 'email', '2026-04-10', true)
	`, evID, s.orgID, appID); err != nil {
		t.Fatalf("insert evidence: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO evidence_requests (id, organisation_id, application_id, description, status)
		VALUES ($1, $2, $3, 'Confirm elder endorsement letter', 'open')
	`, db.NewUUIDv7(), s.orgID, appID); err != nil {
		t.Fatalf("insert evidence_request: %v", err)
	}

	// Seed 2 reviews with 2 comments each (previously caused 1 + 2 = 3 extra GetApplication calls!).
	for i := 0; i < 2; i++ {
		revID := db.NewUUIDv7()
		if _, err := s.pool.Exec(ctx, `
			INSERT INTO reviews (id, organisation_id, application_id, reviewer_user_id, status, content)
			VALUES ($1, $2, $3, $4, 'draft', $5)
		`, revID, s.orgID, appID, s.staffAll.userID, "Review observation"); err != nil {
			t.Fatalf("insert review %d: %v", i, err)
		}
		for j := 0; j < 2; j++ {
			if _, err := s.pool.Exec(ctx, `
				INSERT INTO review_comments (id, organisation_id, review_id, author_user_id, body)
				VALUES ($1, $2, $3, $4, 'Comment body')
			`, db.NewUUIDv7(), s.orgID, revID, s.staffAll.userID); err != nil {
				t.Fatalf("insert review_comment: %v", err)
			}
		}
	}

	// Seed 2 decisions with sealed rationale, votes, and an active conflict for staffNoMFA (previously 1 + 2 extra GetApplication calls!).
	decIDs := []string{db.NewUUIDv7(), db.NewUUIDv7()}
	for i, decID := range decIDs {
		sealedRat, err := s.cryptoSvc.SealField(ctx, s.orgID, "decisions", "rationale", decID, "Committee rationale text")
		if err != nil {
			t.Fatalf("seal decision rationale: %v", err)
		}
		if _, err := s.pool.Exec(ctx, `
			INSERT INTO decisions (id, organisation_id, application_id, proposed_by_user_id, proposed_outcome, rationale, status)
			VALUES ($1, $2, $3, $4, 'confirmed', $5, 'proposed')
		`, decID, s.orgID, appID, s.staffAll.userID, sealedRat); err != nil {
			t.Fatalf("insert decision %d: %v", i, err)
		}
		if _, err := s.pool.Exec(ctx, `
			INSERT INTO decision_votes (id, organisation_id, decision_id, voter_user_id, choice)
			VALUES ($1, $2, $3, $4, 'for'),
			       ($5, $2, $3, $6, 'against')
		`, db.NewUUIDv7(), s.orgID, decID, s.staffAll.userID, db.NewUUIDv7(), s.staffNoMFA.userID); err != nil {
			t.Fatalf("insert decision_votes: %v", err)
		}
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO conflict_declarations (id, organisation_id, application_id, declared_by_user_id, reason, status)
		VALUES ($1, $2, $3, $4, 'Family member', 'declared')
	`, db.NewUUIDv7(), s.orgID, appID, s.staffNoMFA.userID); err != nil {
		t.Fatalf("insert conflict_declaration: %v", err)
	}

	// Seed sealed family link (previously another extra GetApplication call!).
	linkID := db.NewUUIDv7()
	sealedRelName, _ := s.cryptoSvc.SealField(ctx, s.orgID, "family_links", "relative_name", linkID, "Aunty Evelyn")
	sealedComm, _ := s.cryptoSvc.SealField(ctx, s.orgID, "family_links", "community", linkID, "Adelaide Plains")
	sealedNote, _ := s.cryptoSvc.SealField(ctx, s.orgID, "family_links", "notes", linkID, "Confirmed by elder")
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO family_links (
			id, organisation_id, application_id, requested_by_user_id,
			relationship, relative_name, community, notes, relative_deceased, status
		) VALUES ($1, $2, $3, $4, 'aunty', $5, $6, $7, false, 'requested')
	`, linkID, s.orgID, appID, s.staffAll.userID, sealedRelName, sealedComm, sealedNote); err != nil {
		t.Fatalf("insert family_link: %v", err)
	}

	// Seed a meeting with this application on the agenda so we can verify meeting detail too.
	meetingID := db.NewUUIDv7()
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO meetings (id, organisation_id, title, scheduled_start, status, created_by_user_id)
		VALUES ($1, $2, 'Dedup Committee Sitting', $3, 'scheduled', $4)
	`, meetingID, s.orgID, time.Now().UTC().Add(24*time.Hour), s.staffAll.userID); err != nil {
		t.Fatalf("insert meeting: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO meeting_agenda_items (id, organisation_id, meeting_id, application_id, position)
		VALUES ($1, $2, $3, $4, 1)
	`, db.NewUUIDv7(), s.orgID, meetingID, appID); err != nil {
		t.Fatalf("insert agenda item: %v", err)
	}

	// 1. Load /api/page-data/applications/{id} ONCE and assert EXACTLY ONE application.viewed audit row!
	rr, body := s.get("/api/page-data/applications/"+appID, &s.staffAll)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/page-data/applications/%s = %d body=%s", appID, rr.Code, rr.Body.String())
	}

	var viewedCount int
	if err := s.pool.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM audit_events
		WHERE organisation_id = $1
		  AND resource_id = $2
		  AND action = 'application.viewed'
		  AND result = 'success'
	`, s.orgID, appID).Scan(&viewedCount); err != nil {
		t.Fatalf("count application.viewed audit rows: %v", err)
	}
	if viewedCount != 1 {
		t.Fatalf("application.viewed audit rows after 1 case-detail request = %d, want 1", viewedCount)
	}

	// Verify decrypted response shape and mechanical tally (staffNoMFA vote excluded as conflicted).
	ws := body["workspace"].(map[string]any)
	if ws["applicantName"] != "Tarni Kaurna" {
		t.Fatalf("workspace.applicantName = %v, want Tarni Kaurna", ws["applicantName"])
	}
	evList := ws["evidence"].([]any)
	if len(evList) != 1 || evList[0].(map[string]any)["receivedOn"] != "2026-04-10" {
		t.Fatalf("unexpected workspace.evidence: %v", evList)
	}
	gov := body["governance"].(map[string]any)
	if gov["actorConflicted"] != false {
		t.Fatalf("expected actorConflicted=false for staffAll, got %v", gov["actorConflicted"])
	}
	revs := gov["reviews"].([]any)
	if len(revs) != 2 || len(revs[0].(map[string]any)["comments"].([]any)) != 2 {
		t.Fatalf("expected 2 reviews with 2 comments each, got %v", revs)
	}
	decs := gov["decisions"].([]any)
	if len(decs) != 2 {
		t.Fatalf("expected 2 decisions, got %d", len(decs))
	}
	d0 := decs[0].(map[string]any)
	if d0["rationale"] != "Committee rationale text" || d0["currentUserVote"] != "for" {
		t.Fatalf("unexpected decision projection: %v", d0)
	}
	tally := d0["tally"].(map[string]any)
	if tally["for"] != float64(1) || tally["against"] != float64(0) || tally["notCounted"] != float64(1) {
		t.Fatalf("unexpected tally (conflicted voter should be notCounted): %v", tally)
	}
	fl := body["familyLinks"].(map[string]any)
	flItems := fl["links"].([]any)
	if len(flItems) != 1 || flItems[0].(map[string]any)["relativeName"] != "Aunty Evelyn" || flItems[0].(map[string]any)["community"] != "Adelaide Plains" {
		t.Fatalf("unexpected decrypted familyLinks: %v", flItems)
	}

	// 2. Load /api/page-data/meetings/{meetingID} ONCE — should add at most 1 application.viewed for the agenda case (not 1 + 2 decisions = 3!).
	rrM, bodyM := s.get("/api/page-data/meetings/"+meetingID, &s.staffAll)
	if rrM.Code != http.StatusOK {
		t.Fatalf("GET /api/page-data/meetings/%s = %d body=%s", meetingID, rrM.Code, rrM.Body.String())
	}
	agenda := bodyM["agenda"].([]any)
	if len(agenda) != 1 || len(agenda[0].(map[string]any)["decisions"].([]any)) != 2 {
		t.Fatalf("unexpected meeting detail agenda decisions: %v", agenda)
	}

	var viewedAfterMeeting int
	if err := s.pool.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM audit_events
		WHERE organisation_id = $1
		  AND resource_id = $2
		  AND action = 'application.viewed'
		  AND result = 'success'
	`, s.orgID, appID).Scan(&viewedAfterMeeting); err != nil {
		t.Fatalf("count application.viewed after meeting: %v", err)
	}
	if viewedAfterMeeting != 2 {
		t.Fatalf("application.viewed audit rows after case-detail + meeting-detail = %d, want 2", viewedAfterMeeting)
	}
}
