package governance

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
	"github.com/jusso-dev/BlakPath/backend/internal/storage"
	"github.com/jusso-dev/BlakPath/backend/internal/tenantcrypto"
)

func TestGovernancePureHelpersUnit(t *testing.T) {
	// Formula-safe CSV escaping.
	csv := CSVBOM + ToCSV([]string{"Name", "Note"}, [][]any{
		{"=CMD()", "hello, \"world\""},
		{"+1+1", "Yolŋu"},
		{"-2", "@SUM(A1)"},
	})
	if !strings.HasPrefix(csv, CSVBOM) {
		t.Fatal("missing UTF-8 BOM")
	}
	if !strings.Contains(csv, "'=CMD(),\"hello, \"\"world\"\"\"\r\n") {
		t.Errorf("formula neutralisation or quoting failed: %q", csv)
	}
	if !strings.Contains(csv, "'+1+1,Yolŋu\r\n") || !strings.Contains(csv, "'-2,'@SUM(A1)\r\n") {
		t.Errorf("unexpected CSV rows: %q", csv)
	}

	// Fractional task position arithmetic.
	a, b := 1.0, 2.0
	if got := PositionBetween(&a, &b); got != 1.5 {
		t.Errorf("PositionBetween(1,2) = %v, want 1.5", got)
	}
	if got := PositionBetween(&a, nil); got != 2.0 {
		t.Errorf("PositionBetween(1,nil) = %v, want 2.0", got)
	}
	if got := PositionBetween(nil, &b); got != 1.0 {
		t.Errorf("PositionBetween(nil,2) = %v, want 1.0", got)
	}
	if got := PositionBetween(nil, nil); got != 0 {
		t.Errorf("PositionBetween(nil,nil) = %v, want 0", got)
	}

	// Disposal catalogue invariants.
	cat := BuildDisposalCatalogue()
	if cat.CatalogueVersion != DisposalCatalogueVersion || len(cat.Jurisdictions) != 10 || len(cat.Classes) != 16 {
		t.Fatalf("unexpected disposal catalogue dimensions: ver=%s jur=%d cls=%d", cat.CatalogueVersion, len(cat.Jurisdictions), len(cat.Classes))
	}
	for _, c := range cat.Classes {
		if (c.Key == "immutable_audit" || c.Key == "retention_control" || c.Key == "key_custody") && !c.DestructionForbidden {
			t.Errorf("class %s must forbid destruction", c.Key)
		}
	}

	// AddSydneyBusinessDays skips Sat/Sun: Fri 2026-01-02 -> Fri 2026-01-09.
	loc := sydneyLocation()
	fri := time.Date(2026, 1, 2, 10, 30, 0, 0, loc)
	due := AddSydneyBusinessDays(fri, 5).In(loc)
	if due.Format("2006-01-02 15:04") != "2026-01-09 10:30" {
		t.Errorf("AddSydneyBusinessDays(+5 from Fri) = %s, want 2026-01-09 10:30", due.Format("2006-01-02 15:04"))
	}

	// Feature-flag governance invariant: operator can NEVER enable aiFeatures.
	orgID := db.NewUUIDv7()
	if OperatorCanSetFlag("aiFeatures", nil, true) || OperatorCanSetFlag("aiFeatures", &orgID, true) {
		t.Fatal("operator must never be allowed to enable aiFeatures")
	}
	if !OperatorCanSetFlag("aiFeatures", &orgID, false) {
		t.Fatal("operator must be allowed to disable aiFeatures as emergency kill switch")
	}
	if !OperatorCanSetFlag("calendar-resource-hard-block", nil, true) {
		t.Fatal("operator should be able to enable calendar-resource-hard-block")
	}
}

type fakeDownloadPresigner struct{}

func (f *fakeDownloadPresigner) PresignDownload(_ context.Context, p storage.PresignDownloadParams) (*storage.PresignedDownload, error) {
	return &storage.PresignedDownload{
		URL:       "https://s3.local.test/evidence/" + p.Key,
		ExpiresIn: 300,
	}, nil
}

func openGovernanceTestPool(t *testing.T) *pgxpool.Pool {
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

type testActor struct {
	userID    string
	cookieVal string
	sessionID string
}

type testEnv struct {
	t       *testing.T
	pool    *pgxpool.Pool
	cfg     *config.Config
	crypto  *tenantcrypto.Service
	handler *Handler
	router  chi.Router
	orgID   string
	adminA  testActor
	adminB  testActor
	staffC  testActor // limited to client:read-assigned
	op      testActor // platform operator (no org membership)
}

func setupGovernanceEnv(t *testing.T) *testEnv {
	t.Helper()
	pool := openGovernanceTestPool(t)
	ctx := context.Background()
	cfg := &config.Config{
		NodeEnv:          "test",
		AppURL:           "http://localhost:3000",
		BetterAuthSecret: "0123456789abcdef0123456789abcdef",
	}

	orgID := db.NewUUIDv7()
	slug := "gov-test-" + orgID[len(orgID)-8:]
	if _, err := pool.Exec(ctx, `INSERT INTO organisations (id, legal_name, slug, status) VALUES ($1, 'Gov Test Org', $2, 'active')`, orgID, slug); err != nil {
		t.Fatalf("insert org: %v", err)
	}

	var cleanupUsers []string
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM organisations WHERE id = $1`, orgID)
		for _, uid := range cleanupUsers {
			_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, uid)
		}
	})

	createUser := func(name string, isOp bool) string {
		uid := db.NewUUIDv7()
		email := "gov-" + uid[len(uid)-8:] + "@example.test"
		if _, err := pool.Exec(ctx, `
			INSERT INTO users (id, name, email, email_verified, is_platform_operator)
			VALUES ($1, $2, $3, true, $4)
		`, uid, name, email, isOp); err != nil {
			t.Fatalf("insert user %s: %v", name, err)
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO passkeys (id, user_id, credential_id, public_key, counter)
			VALUES ($1, $2, $3, 'pk', 0)
		`, db.NewUUIDv7(), uid, "cred-"+uid); err != nil {
			t.Fatalf("insert passkey: %v", err)
		}
		cleanupUsers = append(cleanupUsers, uid)
		return uid
	}

	createRole := func(rslug string, perms []permissions.Permission) string {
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

	createMemberAndSession := func(uid, rid string, withOrg bool) testActor {
		if withOrg && rid != "" {
			mid := db.NewUUIDv7()
			if _, err := pool.Exec(ctx, `INSERT INTO memberships (id, organisation_id, user_id, status) VALUES ($1, $2, $3, 'active')`, mid, orgID, uid); err != nil {
				t.Fatalf("insert membership: %v", err)
			}
			if _, err := pool.Exec(ctx, `INSERT INTO membership_roles (id, membership_id, role_id) VALUES ($1, $2, $3)`, db.NewUUIDv7(), mid, rid); err != nil {
				t.Fatalf("insert membership_role: %v", err)
			}
		}
		sid := db.NewUUIDv7()
		tok := "gov-sess-" + sid
		var activeOrg *string
		if withOrg {
			activeOrg = &orgID
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO sessions (id, token, user_id, expires_at, active_organisation_id, last_authenticated_at)
			VALUES ($1, $2, $3, now() + interval '1 hour', $4, now())
		`, sid, tok, uid, activeOrg); err != nil {
			t.Fatalf("insert session: %v", err)
		}
		return testActor{
			userID:    uid,
			sessionID: sid,
			cookieVal: middleware.SignSessionToken(tok, cfg.BetterAuthSecret),
		}
	}

	fullRole := createRole("gov-full", []permissions.Permission{
		permissions.PermAuditView,
		permissions.PermTeamCreate,
		permissions.PermTeamManage,
		permissions.PermGroupCreate,
		permissions.PermGroupManage,
		permissions.PermClientCreate,
		permissions.PermClientReadAny,
		permissions.PermClientAssignTeam,
		permissions.PermApplicationCreate,
		permissions.PermApplicationReadAny,
		permissions.PermApplicationUpdateIntake,
		permissions.PermApplicationAssign,
		permissions.PermReportView,
		permissions.PermReportExport,
		permissions.PermCorrespondenceSend,
		permissions.PermRetentionManage,
		permissions.PermBreakGlassApprove,
	})
	limitedRole := createRole("gov-limited", []permissions.Permission{
		permissions.PermClientReadAssigned,
		permissions.PermApplicationReadAssigned,
	})

	adminA := createMemberAndSession(createUser("Admin A", false), fullRole, true)
	adminB := createMemberAndSession(createUser("Admin B", false), fullRole, true)
	staffC := createMemberAndSession(createUser("Staff C", false), limitedRole, true)
	op := createMemberAndSession(createUser("Platform Op", true), "", false)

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
		Store:  &fakeDownloadPresigner{},
	})
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	handler.RegisterRoutes(r)

	return &testEnv{
		t:       t,
		pool:    pool,
		cfg:     cfg,
		crypto:  tcSvc,
		handler: handler,
		router:  r,
		orgID:   orgID,
		adminA:  adminA,
		adminB:  adminB,
		staffC:  staffC,
		op:      op,
	}
}

func (e *testEnv) do(actor *testActor, method, target string, body any, headers ...[2]string) *httptest.ResponseRecorder {
	e.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, target, &buf)
	req.Header.Set("Content-Type", "application/json")
	for _, h := range headers {
		req.Header.Set(h[0], h[1])
	}
	if actor != nil {
		req.AddCookie(&http.Cookie{Name: middleware.SessionCookieDev, Value: actor.cookieVal})
	}
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	return rec
}

func TestAuditTeamsTasksConsentsIntegration(t *testing.T) {
	env := setupGovernanceEnv(t)
	ctx := context.Background()

	// --- 1. Audit log, CSV export & monthly review ---
	rec := env.do(&env.adminA, "POST", "/api/audit/reviews", map[string]any{
		"period":        "2026-03",
		"outcome":       "no_findings",
		"findingsCount": 0,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/audit/reviews = %d: %s", rec.Code, rec.Body.String())
	}
	// Unknown field (free text notes) rejected.
	if bad := env.do(&env.adminA, "POST", "/api/audit/reviews", map[string]any{
		"period":        "2026-03",
		"outcome":       "no_findings",
		"findingsCount": 0,
		"notes":         "no free text allowed",
	}); bad.Code != http.StatusBadRequest {
		t.Fatalf("unknown key on audit review = %d, want 400", bad.Code)
	}

	eventsRec := env.do(&env.adminA, "GET", "/api/audit/events?action=audit.monthly_review_recorded", nil)
	if eventsRec.Code != http.StatusOK {
		t.Fatalf("GET /api/audit/events = %d: %s", eventsRec.Code, eventsRec.Body.String())
	}
	var auditPage AuditLogPage
	_ = json.Unmarshal(eventsRec.Body.Bytes(), &auditPage)
	if auditPage.Total < 1 || len(auditPage.Items) < 1 {
		t.Fatalf("expected recorded monthly review in audit events: %+v", auditPage)
	}

	csvRec := env.do(&env.adminA, "GET", "/api/audit/events/export", nil)
	if csvRec.Code != http.StatusOK || !strings.Contains(csvRec.Header().Get("Content-Type"), "text/csv") ||
		csvRec.Header().Get("Cache-Control") != "no-store" ||
		csvRec.Header().Get("X-Audit-Export-Truncated") != "false" {
		t.Fatalf("unexpected CSV export response: code=%d headers=%+v", csvRec.Code, csvRec.Header())
	}

	// --- 2. Teams, Groups & Clients ---
	teamRec := env.do(&env.adminA, "POST", "/api/teams", map[string]any{
		"slug": "intake-team",
		"name": "Intake Team",
	})
	if teamRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/teams = %d: %s", teamRec.Code, teamRec.Body.String())
	}
	var teamResp struct {
		Team TeamRow `json:"team"`
	}
	_ = json.Unmarshal(teamRec.Body.Bytes(), &teamResp)
	teamID := teamResp.Team.ID

	// Add member twice (ON CONFLICT DO NOTHING idempotency).
	for i := 0; i < 2; i++ {
		mRec := env.do(&env.adminA, "POST", "/api/teams/"+teamID+"/members", map[string]any{
			"userId": env.staffC.userID,
			"role":   "member",
		})
		if mRec.Code != http.StatusCreated {
			t.Fatalf("POST team member #%d = %d: %s", i+1, mRec.Code, mRec.Body.String())
		}
	}
	// Group + member + remove
	grpRec := env.do(&env.adminA, "POST", "/api/groups", map[string]any{
		"slug":   "intake-sub",
		"name":   "Intake Sub",
		"teamId": teamID,
	})
	if grpRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/groups = %d: %s", grpRec.Code, grpRec.Body.String())
	}
	var grpResp struct {
		Group GroupRow `json:"group"`
	}
	_ = json.Unmarshal(grpRec.Body.Bytes(), &grpResp)
	if r := env.do(&env.adminA, "POST", "/api/groups/"+grpResp.Group.ID+"/members", map[string]any{"userId": env.staffC.userID}); r.Code != http.StatusCreated {
		t.Fatalf("POST group member = %d: %s", r.Code, r.Body.String())
	}
	if r := env.do(&env.adminA, "DELETE", "/api/groups/"+grpResp.Group.ID+"/members/"+env.staffC.userID, nil); r.Code != http.StatusOK {
		t.Fatalf("DELETE group member = %d: %s", r.Code, r.Body.String())
	}

	// Client creation seals contact fields; staffC sees only assigned clients.
	c1Rec := env.do(&env.adminA, "POST", "/api/clients", map[string]any{
		"displayName":  "Aunty Pat",
		"contactEmail": "pat@example.test",
		"contactPhone": "0400111222",
		"notes":        "Prefers phone calls",
	})
	if c1Rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/clients = %d: %s", c1Rec.Code, c1Rec.Body.String())
	}
	var c1Resp struct {
		Client ClientRow `json:"client"`
	}
	_ = json.Unmarshal(c1Rec.Body.Bytes(), &c1Resp)
	if c1Resp.Client.ContactEmail == nil || *c1Resp.Client.ContactEmail != "pat@example.test" {
		t.Fatalf("expected decrypted contactEmail, got %+v", c1Resp.Client)
	}
	var rawEmail string
	_ = env.pool.QueryRow(ctx, `SELECT contact_email FROM clients WHERE id = $1`, c1Resp.Client.ID).Scan(&rawEmail)
	if strings.Contains(rawEmail, "pat@example.test") {
		t.Fatal("client contact_email was not encrypted in DB")
	}

	// Before assignment, staffC (client:read-assigned) sees 0 clients.
	listBefore := env.do(&env.staffC, "GET", "/api/clients", nil)
	var pageBefore ClientPage
	_ = json.Unmarshal(listBefore.Body.Bytes(), &pageBefore)
	if pageBefore.Total != 0 {
		t.Fatalf("staffC saw %d unassigned clients, want 0", pageBefore.Total)
	}
	// Assign client to teamID -> staffC now sees 1 client.
	if aRec := env.do(&env.adminA, "PATCH", "/api/clients/"+c1Resp.Client.ID, map[string]any{"assignedTeamId": teamID}); aRec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/clients = %d: %s", aRec.Code, aRec.Body.String())
	}
	listAfter := env.do(&env.staffC, "GET", "/api/clients", nil)
	var pageAfter ClientPage
	_ = json.Unmarshal(listAfter.Body.Bytes(), &pageAfter)
	if pageAfter.Total != 1 {
		t.Fatalf("staffC saw %d assigned clients, want 1", pageAfter.Total)
	}

	// --- 3. Board Tasks ---
	t1Rec := env.do(&env.adminA, "POST", "/api/tasks", map[string]any{"title": "Prepare pack"})
	if t1Rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/tasks = %d: %s", t1Rec.Code, t1Rec.Body.String())
	}
	var t1Resp struct {
		Task TaskRow `json:"task"`
	}
	_ = json.Unmarshal(t1Rec.Body.Bytes(), &t1Resp)
	if r := env.do(&env.adminA, "PATCH", "/api/tasks/"+t1Resp.Task.ID, map[string]any{"assigneeUserId": env.adminB.userID}); r.Code != http.StatusOK {
		t.Fatalf("PATCH assign task = %d: %s", r.Code, r.Body.String())
	}
	if r := env.do(&env.adminA, "POST", "/api/tasks/"+t1Resp.Task.ID+"/move", map[string]any{"status": "in_progress"}); r.Code != http.StatusOK {
		t.Fatalf("POST move task = %d: %s", r.Code, r.Body.String())
	}
	if r := env.do(&env.adminA, "DELETE", "/api/tasks/"+t1Resp.Task.ID, nil); r.Code != http.StatusOK {
		t.Fatalf("DELETE task = %d: %s", r.Code, r.Body.String())
	}

	// --- 4. Consents & Representative Authorisations ---
	// Without live consent -> 403 Forbidden (matches sso-consent.spec.ts).
	deniedRep := env.do(&env.adminA, "POST", "/api/representatives", map[string]any{
		"subjectUserId":        env.staffC.userID,
		"representativeUserId": env.adminB.userID,
		"purpose":              "Act on my behalf",
		"consentRecordId":      db.NewUUIDv7(),
	})
	if deniedRep.Code != http.StatusForbidden {
		t.Fatalf("POST /api/representatives without live consent = %d, want 403: %s", deniedRep.Code, deniedRep.Body.String())
	}

	// Record live consent for representative-access.
	conRec := env.do(&env.adminA, "POST", "/api/consents", map[string]any{
		"subjectUserId": env.staffC.userID,
		"purpose":       "representative-access",
		"method":        "verbal_witnessed",
		"witnessName":   "Elder Witness",
	})
	if conRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/consents = %d: %s", conRec.Code, conRec.Body.String())
	}
	var conResp struct {
		Consent ConsentRow `json:"consent"`
	}
	_ = json.Unmarshal(conRec.Body.Bytes(), &conResp)
	if conResp.Consent.WitnessName == nil || *conResp.Consent.WitnessName != "Elder Witness" {
		t.Fatalf("expected decrypted witnessName, got %+v", conResp.Consent)
	}

	// Request + activate representative access.
	repRec := env.do(&env.adminA, "POST", "/api/representatives", map[string]any{
		"subjectUserId":        env.staffC.userID,
		"representativeUserId": env.adminB.userID,
		"purpose":              "Assist with application",
		"consentRecordId":      conResp.Consent.ID,
	})
	if repRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/representatives with live consent = %d: %s", repRec.Code, repRec.Body.String())
	}
	var repResp struct {
		Authorisation RepresentativeRow `json:"authorisation"`
	}
	_ = json.Unmarshal(repRec.Body.Bytes(), &repResp)

	actRec := env.do(&env.adminA, "PATCH", "/api/representatives/"+repResp.Authorisation.ID, map[string]any{"operation": "activate"})
	if actRec.Code != http.StatusOK {
		t.Fatalf("PATCH activate representative = %d: %s", actRec.Code, actRec.Body.String())
	}

	// Withdrawing consent cascades revocation to active representative authorisation!
	if wRec := env.do(&env.adminA, "DELETE", "/api/consents/"+conResp.Consent.ID, nil); wRec.Code != http.StatusOK {
		t.Fatalf("DELETE /api/consents = %d: %s", wRec.Code, wRec.Body.String())
	}
	var repStatus string
	_ = env.pool.QueryRow(ctx, `SELECT status FROM representative_authorisations WHERE id = $1`, repResp.Authorisation.ID).Scan(&repStatus)
	if repStatus != "revoked" {
		t.Fatalf("expected cascaded representative revocation, got status=%q", repStatus)
	}
}

func TestReportsRetentionRightsBreakGlassAdminIntegration(t *testing.T) {
	env := setupGovernanceEnv(t)
	ctx := context.Background()

	// Seed one application for holds, rights requests, and break-glass access tests.
	appID := db.NewUUIDv7()
	sealedName, err := env.crypto.SealField(ctx, env.orgID, "applications", "applicant_name", appID, "Sam Community")
	if err != nil {
		t.Fatalf("seal applicant name: %v", err)
	}
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO applications (id, organisation_id, reference, applicant_name, status, priority, intake)
		VALUES ($1, $2, 'APP-2026-ABCDEF', $3, 'submitted', 'normal', '{"secret":"intake"}'::jsonb)
	`, appID, env.orgID, sealedName); err != nil {
		t.Fatalf("insert application: %v", err)
	}

	// --- 5. Reports ---
	expRec := env.do(&env.adminA, "POST", "/api/reports/exports", map[string]any{
		"type":   "applications",
		"status": "submitted",
	})
	if expRec.Code != http.StatusOK {
		t.Fatalf("POST /api/reports/exports = %d: %s", expRec.Code, expRec.Body.String())
	}
	var expResp struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(expRec.Body.Bytes(), &expResp)
	// Mark ready with tenant-scoped key to test download presign.
	objKey := env.orgID + "/exports/" + expResp.ID + ".csv"
	_, _ = env.pool.Exec(ctx, `UPDATE export_requests SET status = 'ready', object_key = $1 WHERE id = $2`, objKey, expResp.ID)
	dlRec := env.do(&env.adminA, "GET", "/api/reports/exports/"+expResp.ID+"/download", nil, [2]string{"Accept", "application/json"})
	if dlRec.Code != http.StatusOK || dlRec.Header().Get("Cache-Control") != "no-store" || !strings.Contains(dlRec.Body.String(), objKey) {
		t.Fatalf("GET export download = %d headers=%+v body=%s", dlRec.Code, dlRec.Header(), dlRec.Body.String())
	}

	// --- 6. Retention ---
	if r := env.do(&env.adminA, "GET", "/api/retention/disposal-classes", nil); r.Code != http.StatusOK {
		t.Fatalf("GET disposal-classes = %d", r.Code)
	}
	// Sign disposal authority for application_matter under nsw.
	daRec := env.do(&env.adminA, "POST", "/api/retention/disposal-authorities", map[string]any{
		"jurisdiction":         "nsw",
		"disposalClass":        "application_matter",
		"authorityReference":   "GA39-2026",
		"permanent":            false,
		"minimumRetentionDays": 365,
	})
	if daRec.Code != http.StatusOK {
		t.Fatalf("POST disposal-authorities = %d: %s", daRec.Code, daRec.Body.String())
	}
	// Draft purge policy (adminA).
	polRec := env.do(&env.adminA, "POST", "/api/retention/policies", map[string]any{
		"resourceType":       "application",
		"retentionDays":      365,
		"action":             "purge",
		"jurisdiction":       "nsw",
		"authorityReference": "GA39-2026",
	})
	if polRec.Code != http.StatusOK {
		t.Fatalf("POST retention policy = %d: %s", polRec.Code, polRec.Body.String())
	}
	var polResp struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(polRec.Body.Bytes(), &polResp)
	// Same actor cannot activate (two-person SoD).
	if selfAct := env.do(&env.adminA, "POST", "/api/retention/policies/"+polResp.ID+"/activate", nil); selfAct.Code != http.StatusForbidden {
		t.Fatalf("same-actor policy activate = %d, want 403", selfAct.Code)
	}
	// Different actor (adminB) activates it!
	if act := env.do(&env.adminB, "POST", "/api/retention/policies/"+polResp.ID+"/activate", nil); act.Code != http.StatusOK {
		t.Fatalf("second-actor policy activate = %d: %s", act.Code, act.Body.String())
	}
	// Preview & destruction register CSV.
	if prev := env.do(&env.adminA, "GET", "/api/retention/preview", nil); prev.Code != http.StatusOK {
		t.Fatalf("GET retention preview = %d: %s", prev.Code, prev.Body.String())
	}
	if regCSV := env.do(&env.adminA, "GET", "/api/retention/destruction-register?format=csv", nil); regCSV.Code != http.StatusOK || !strings.Contains(regCSV.Header().Get("Content-Type"), "text/csv") {
		t.Fatalf("GET destruction-register CSV = %d", regCSV.Code)
	}
	// Legal hold: missing target -> 404, real application -> 200 + release.
	if miss := env.do(&env.adminA, "POST", "/api/retention/holds", map[string]any{
		"resourceType": "application",
		"resourceId":   db.NewUUIDv7(),
		"reason":       "Hold check",
	}); miss.Code != http.StatusNotFound {
		t.Fatalf("missing hold target = %d, want 404", miss.Code)
	}
	holdRec := env.do(&env.adminA, "POST", "/api/retention/holds", map[string]any{
		"resourceType": "application",
		"resourceId":   appID,
		"reason":       "Pending review",
	})
	if holdRec.Code != http.StatusOK {
		t.Fatalf("POST legal hold = %d: %s", holdRec.Code, holdRec.Body.String())
	}
	var holdResp struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(holdRec.Body.Bytes(), &holdResp)
	if rel := env.do(&env.adminA, "DELETE", "/api/retention/holds/"+holdResp.ID, nil); rel.Code != http.StatusOK {
		t.Fatalf("DELETE legal hold = %d: %s", rel.Code, rel.Body.String())
	}

	// --- 7. Rights Requests ---
	today := env.handler.todayCalendarDate()
	rrRec := env.do(&env.adminA, "POST", "/api/rights-requests", map[string]any{
		"requestType":      "access",
		"receivedOn":       today,
		"applicationId":    appID,
		"requesterContact": "sam@example.test",
		"notes":            "APP 12 access request",
	})
	if rrRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/rights-requests = %d: %s", rrRec.Code, rrRec.Body.String())
	}
	var rrResp struct {
		RightsRequest RightsRequestDetail `json:"rightsRequest"`
	}
	_ = json.Unmarshal(rrRec.Body.Bytes(), &rrResp)
	rrID := rrResp.RightsRequest.ID
	ver1 := rrResp.RightsRequest.Version

	// Extend due date.
	laterDue := addCalendarDays(rrResp.RightsRequest.DueOn, 10)
	extRec := env.do(&env.adminA, "POST", "/api/rights-requests/"+rrID+"/extend", map[string]any{
		"version": ver1,
		"dueOn":   laterDue,
		"reason":  "large_search",
		"note":    "Multiple archives",
	})
	if extRec.Code != http.StatusOK {
		t.Fatalf("POST extend = %d: %s", extRec.Code, extRec.Body.String())
	}
	var extResp struct {
		RightsRequest RightsRequestDetail `json:"rightsRequest"`
	}
	_ = json.Unmarshal(extRec.Body.Bytes(), &extResp)
	if extResp.RightsRequest.DueOn != laterDue {
		t.Fatalf("dueOn = %s, want %s", extResp.RightsRequest.DueOn, laterDue)
	}
	// Stale version fails with 409.
	if stale := env.do(&env.adminA, "POST", "/api/rights-requests/"+rrID+"/transition", map[string]any{
		"version": ver1,
		"to":      "in_progress",
	}); stale.Code != http.StatusConflict {
		t.Fatalf("stale transition = %d, want 409", stale.Code)
	}
	// Valid transition received -> in_progress -> completed.
	tr1 := env.do(&env.adminA, "POST", "/api/rights-requests/"+rrID+"/transition", map[string]any{
		"version": extResp.RightsRequest.Version,
		"to":      "in_progress",
	})
	if tr1.Code != http.StatusOK {
		t.Fatalf("transition in_progress = %d: %s", tr1.Code, tr1.Body.String())
	}
	var tr1Resp struct {
		RightsRequest RightsRequestDetail `json:"rightsRequest"`
	}
	_ = json.Unmarshal(tr1.Body.Bytes(), &tr1Resp)
	tr2 := env.do(&env.adminA, "POST", "/api/rights-requests/"+rrID+"/transition", map[string]any{
		"version": tr1Resp.RightsRequest.Version,
		"to":      "completed",
		"note":    "Bundle provided",
	})
	if tr2.Code != http.StatusOK {
		t.Fatalf("transition completed = %d: %s", tr2.Code, tr2.Body.String())
	}

	// --- 8. Break-Glass ---
	bgRec := env.do(&env.op, "POST", "/api/break-glass", map[string]any{
		"organisationId":   env.orgID,
		"supportCaseRef":   "SUP-1042",
		"purpose":          "Investigate upload issue",
		"scope":            "Applications register metadata",
		"expiresInMinutes": 60,
	})
	if bgRec.Code != http.StatusOK {
		t.Fatalf("POST /api/break-glass = %d: %s", bgRec.Code, bgRec.Body.String())
	}
	var bgResp struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(bgRec.Body.Bytes(), &bgResp)
	bgID := bgResp.ID

	if mine := env.do(&env.op, "GET", "/api/break-glass/mine", nil); mine.Code != http.StatusOK || !strings.Contains(mine.Body.String(), bgID) {
		t.Fatalf("GET /api/break-glass/mine = %d: %s", mine.Code, mine.Body.String())
	}
	// Approve by tenant approver (different actor).
	if app := env.do(&env.adminA, "POST", "/api/break-glass/"+bgID+"/approve", nil); app.Code != http.StatusOK {
		t.Fatalf("POST break-glass approve = %d: %s", app.Code, app.Body.String())
	}
	// Activate by requesting operator.
	if act := env.do(&env.op, "POST", "/api/break-glass/"+bgID+"/activate", nil); act.Code != http.StatusOK {
		t.Fatalf("POST break-glass activate = %d: %s", act.Code, act.Body.String())
	}
	// Access projected applications (omits intake JSON) and detail and audit.
	appsRec := env.do(&env.op, "GET", "/api/break-glass/"+bgID+"/access/applications", nil)
	if appsRec.Code != http.StatusOK || !strings.Contains(appsRec.Body.String(), "Sam Community") || strings.Contains(appsRec.Body.String(), `"intake"`) {
		t.Fatalf("break-glass applications = %d: %s", appsRec.Code, appsRec.Body.String())
	}
	detRec := env.do(&env.op, "GET", "/api/break-glass/"+bgID+"/access/applications/"+appID, nil)
	if detRec.Code != http.StatusOK || strings.Contains(detRec.Body.String(), `"intake"`) {
		t.Fatalf("break-glass app detail = %d: %s", detRec.Code, detRec.Body.String())
	}
	audRec := env.do(&env.op, "GET", "/api/break-glass/"+bgID+"/access/audit", nil)
	if audRec.Code != http.StatusOK || !strings.Contains(audRec.Body.String(), `"breakGlass":true`) {
		t.Fatalf("break-glass audit = %d: %s", audRec.Code, audRec.Body.String())
	}
	// Revoke & review.
	if rev := env.do(&env.adminA, "POST", "/api/break-glass/"+bgID+"/revoke", nil); rev.Code != http.StatusOK {
		t.Fatalf("break-glass revoke = %d: %s", rev.Code, rev.Body.String())
	}
	if review := env.do(&env.adminA, "POST", "/api/break-glass/"+bgID+"/review", map[string]any{"notes": "Verified scoped read matched support ticket"}); review.Code != http.StatusOK {
		t.Fatalf("break-glass review = %d: %s", review.Code, review.Body.String())
	}

	// --- 9. Platform Operator Admin ---
	// Email suppression clear.
	suppEmail := "bounced-" + env.orgID[len(env.orgID)-6:] + "@example.test"
	suppID := db.NewUUIDv7()
	_, _ = env.pool.Exec(ctx, `INSERT INTO email_suppressions (id, address_hash, kind) VALUES ($1, $2, 'bounce')`, suppID, crypto.SHA256Hex(suppEmail))
	t.Cleanup(func() {
		_, _ = env.pool.Exec(context.Background(), `DELETE FROM email_suppressions WHERE id = $1`, suppID)
	})
	clearRec := env.do(&env.op, "POST", "/api/admin/email-suppressions", map[string]any{
		"address": strings.ToUpper(suppEmail),
		"reason":  "Mailbox fixed",
	})
	if clearRec.Code != http.StatusOK || !strings.Contains(clearRec.Body.String(), `"cleared":true`) {
		t.Fatalf("POST email-suppressions = %d: %s", clearRec.Code, clearRec.Body.String())
	}

	// Feature flags: operator CANNOT enable aiFeatures (403 AI_GOVERNANCE_REQUIRED).
	aiDenied := env.do(&env.op, "PUT", "/api/admin/feature-flags", map[string]any{
		"key":            "aiFeatures",
		"organisationId": env.orgID,
		"enabled":        true,
	})
	if aiDenied.Code != http.StatusForbidden || !strings.Contains(aiDenied.Body.String(), "AI_GOVERNANCE_REQUIRED") {
		t.Fatalf("PUT aiFeatures=true = %d: %s", aiDenied.Code, aiDenied.Body.String())
	}
	// Operator CAN toggle calendar-resource-hard-block & clear override.
	ffSet := env.do(&env.op, "PUT", "/api/admin/feature-flags", map[string]any{
		"key":            "calendar-resource-hard-block",
		"organisationId": env.orgID,
		"enabled":        true,
	})
	if ffSet.Code != http.StatusOK {
		t.Fatalf("PUT feature-flag = %d: %s", ffSet.Code, ffSet.Body.String())
	}
	ffDel := env.do(&env.op, "DELETE", "/api/admin/feature-flags", map[string]any{
		"key":            "calendar-resource-hard-block",
		"organisationId": env.orgID,
	})
	if ffDel.Code != http.StatusOK {
		t.Fatalf("DELETE feature-flag = %d: %s", ffDel.Code, ffDel.Body.String())
	}

	// Organisation status: suspend succeeds, reactivating without validated key fails 409 KEY_NOT_VALIDATED.
	suspRec := env.do(&env.op, "POST", "/api/admin/organisations/"+env.orgID+"/status", map[string]any{
		"status": "suspended",
		"reason": "Compliance review",
	})
	if suspRec.Code != http.StatusOK {
		t.Fatalf("POST org status suspended = %d: %s", suspRec.Code, suspRec.Body.String())
	}
	reactRec := env.do(&env.op, "POST", "/api/admin/organisations/"+env.orgID+"/status", map[string]any{
		"status": "active",
	})
	if reactRec.Code != http.StatusConflict || !strings.Contains(reactRec.Body.String(), "KEY_NOT_VALIDATED") {
		t.Fatalf("POST org status active without key = %d: %s", reactRec.Code, reactRec.Body.String())
	}
}
