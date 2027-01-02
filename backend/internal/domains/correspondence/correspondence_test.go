package correspondence

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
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
	"github.com/jusso-dev/BlakPath/backend/internal/storage"
	"github.com/jusso-dev/BlakPath/backend/internal/tenantcrypto"
)

type memCorrStore struct {
	mu      sync.Mutex
	objects map[string][]byte
}

func newMemCorrStore() *memCorrStore {
	return &memCorrStore{objects: make(map[string][]byte)}
}

func (m *memCorrStore) EvidenceBucket() string { return "blakpath-evidence-test" }

func (m *memCorrStore) PutObjectBytes(_ context.Context, p storage.PutObjectParams) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make([]byte, len(p.Body))
	copy(cp, p.Body)
	m.objects[p.Key] = cp
	return nil
}

func (m *memCorrStore) PresignDownload(_ context.Context, p storage.PresignDownloadParams) (*storage.PresignedDownload, error) {
	return &storage.PresignedDownload{
		URL:       "https://storage.local/presigned/" + p.Key,
		ExpiresIn: 300,
	}, nil
}

func (m *memCorrStore) DeleteObject(_ context.Context, _, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.objects, key)
	return nil
}

func TestComposeSendGatesAndAttentionUnit(t *testing.T) {
	// Unknown merge fields rejected
	if bad := UnknownMergeFields("Hello {{applicant.name}} {{secret.key}}"); len(bad) != 1 || bad[0] != "secret.key" {
		t.Fatalf("unexpected UnknownMergeFields: %v", bad)
	}

	// SendBlock checks communications paused & unfinalised decision
	proposed := "proposed"
	finalised := "finalised"
	email := "person@example.com"
	if got := SendBlock(SendFacts{
		Kind: "outcome", Status: "draft", Channel: "email",
		CommunicationsPaused: true, DecisionStatus: &finalised,
		RecipientEmail: &email, HasRelatedRecord: true,
	}); got != "communications_paused" {
		t.Fatalf("expected communications_paused, got %q", got)
	}
	if got := SendBlock(SendFacts{
		Kind: "outcome", Status: "draft", Channel: "email",
		DecisionStatus: &proposed, RecipientEmail: &email, HasRelatedRecord: true,
	}); got != "decision_not_finalised" {
		t.Fatalf("expected decision_not_finalised, got %q", got)
	}

	// DeriveAttention orders critical before warning before info
	att := DeriveAttention(PipelineCounts{
		ApplicationsByStatus: map[string]int{"awaiting_evidence": 3},
		EvidenceInfected:     1,
		EvidencePendingScan:  5,
		TasksOverdue:         2,
	})
	if len(att) != 4 || att[0].Key != "evidence-infected" || att[0].Severity != "critical" {
		t.Fatalf("unexpected attention order: %+v", att)
	}
}

func openTestCorrDB(t *testing.T) (*pgxpool.Pool, *config.Config) {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://blakpath:blakpath@localhost:5432/blakpath_test"
	}
	cfg := &config.Config{
		NodeEnv:          "test",
		AppURL:           "http://localhost:3000",
		DatabaseURL:      dsn,
		DatabasePoolMax:  5,
		BetterAuthSecret: "0123456789abcdef0123456789abcdef",
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	pool, err := db.NewPool(ctx, cfg, db.RoleWeb)
	if err != nil {
		t.Skipf("Postgres unavailable: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool, cfg
}

func doCorrReq(t *testing.T, r http.Handler, tc *db.TenantContext, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	if tc != nil {
		req = req.WithContext(db.WithTenantContext(req.Context(), tc))
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestCorrespondenceNotificationsAndDashboardIntegration(t *testing.T) {
	pool, cfg := openTestCorrDB(t)
	ctx := context.Background()

	orgID := db.NewUUIDv7()
	userID := db.NewUUIDv7()
	memID := db.NewUUIDv7()
	appID := db.NewUUIDv7()
	decID := db.NewUUIDv7()
	certID := db.NewUUIDv7()

	if _, err := pool.Exec(ctx,
		`INSERT INTO organisations (id, legal_name, slug, status) VALUES ($1, $2, $3, 'active')`,
		orgID, "Gumbaynggirr LALC", "test-corr-"+orgID,
	); err != nil {
		t.Fatalf("insert org: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, name, email, email_verified) VALUES ($1, $2, $3, true)`,
		userID, "Officer Jo", "jo-"+userID+"@test.local",
	); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO memberships (id, organisation_id, user_id, status, email_notifications)
		 VALUES ($1, $2, $3, 'active', true)`,
		memID, orgID, userID,
	); err != nil {
		t.Fatalf("insert membership: %v", err)
	}

	provider, _ := crypto.NewLocalKeyProvider(crypto.DevLocalKey)
	cryptoSvc := tenantcrypto.NewService(pool, cfg, provider)
	sealedApplicant, err := cryptoSvc.SealField(ctx, orgID, "applications", "applicant_name", appID, "Bindi Freeman")
	if err != nil {
		t.Fatalf("seal applicant: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO applications (id, organisation_id, reference, applicant_name, status)
		 VALUES ($1, $2, $3, $4, 'decided')`,
		appID, orgID, "APP-2026-"+appID[len(appID)-6:], sealedApplicant,
	); err != nil {
		t.Fatalf("insert app: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO decisions (id, organisation_id, application_id, proposed_outcome, status, final_outcome, finalised_at)
		 VALUES ($1, $2, $3, 'confirmed', 'finalised', 'confirmed', now())`,
		decID, orgID, appID,
	); err != nil {
		t.Fatalf("insert decision: %v", err)
	}
	certKey := orgID + "/certificates/" + certID + ".pdf"
	if _, err := pool.Exec(ctx,
		`INSERT INTO certificates (id, organisation_id, application_id, decision_id, reference, status, pdf_object_key, verification_code)
		 VALUES ($1, $2, $3, $4, $5, 'signed', $6, $7)`,
		certID, orgID, appID, decID, "CERT-2026-"+certID[len(certID)-8:], certKey, "code"+certID[len(certID)-28:],
	); err != nil {
		t.Fatalf("insert cert: %v", err)
	}

	store := newMemCorrStore()
	limiter := middleware.NewRateLimiter(middleware.NewMemoryCounterStore(nil), cfg)
	h := NewHandler(pool, cfg, nil, cryptoSvc, store, limiter)
	r := chi.NewRouter()
	h.RegisterRoutes(r)

	tc := &db.TenantContext{
		OrganisationID: orgID,
		UserID:         userID,
		MembershipID:   memID,
		Permissions: map[string]bool{
			string(permissions.PermCorrespondenceManageTemplates): true,
			string(permissions.PermCorrespondenceSend):            true,
			string(permissions.PermDecisionFinalise):              true,
			string(permissions.PermCertificateGenerate):           true,
			string(permissions.PermCertificateSign):               true,
			string(permissions.PermApplicationReadAny):            true,
			string(permissions.PermReportView):                    true,
		},
		Roles:         []string{"org-admin"},
		CorrelationID: db.NewUUIDv7(),
		RequestID:     db.NewUUIDv7(),
	}

	// 1. Seed starter templates idempotently (5 first time, 0 second time)
	rec := doCorrReq(t, r, tc, http.MethodPost, "/api/correspondence/templates/seed", nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST seed = %d: %s", rec.Code, rec.Body.String())
	}
	var seed1 struct {
		Templates []Template `json:"templates"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &seed1)
	if len(seed1.Templates) != 5 {
		t.Fatalf("expected 5 starter templates, got %d", len(seed1.Templates))
	}
	rec = doCorrReq(t, r, tc, http.MethodPost, "/api/correspondence/templates/seed", nil)
	var seed2 struct {
		Templates []Template `json:"templates"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &seed2)
	if len(seed2.Templates) != 0 {
		t.Fatalf("expected 0 templates on idempotent re-seed, got %d", len(seed2.Templates))
	}

	// 2. Patch template with revision OCC
	tmpl := seed1.Templates[0]
	rev := TemplateRevision(tmpl.Name, tmpl.SubjectTemplate, tmpl.BodyTemplate, tmpl.Active)
	rec = doCorrReq(t, r, tc, http.MethodPatch, "/api/correspondence/templates/"+tmpl.ID, map[string]any{
		"active":       false,
		"seenRevision": rev,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH template = %d: %s", rec.Code, rec.Body.String())
	}

	// 3. Draft printed certificate letter -> pause comms blocks Send -> resume allows Send -> 302 letter download
	rec = doCorrReq(t, r, tc, http.MethodPost, "/api/applications/"+appID+"/correspondence", map[string]any{
		"kind":          "certificate",
		"channel":       "letter",
		"certificateId": certID,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST draft letter = %d: %s", rec.Code, rec.Body.String())
	}
	var draftRes DraftCorrespondenceResult
	_ = json.Unmarshal(rec.Body.Bytes(), &draftRes)

	// Pause communications on the application -> Send MUST return 409 CORRESPONDENCE_COMMUNICATIONS_PAUSED
	_, _ = pool.Exec(ctx, `UPDATE applications SET communications_paused_at = now() WHERE id = $1`, appID)
	rec = doCorrReq(t, r, tc, http.MethodPost, "/api/applications/"+appID+"/correspondence/"+draftRes.Item.ID+"/send", nil)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "CORRESPONDENCE_COMMUNICATIONS_PAUSED") {
		t.Fatalf("expected 409 COMMUNICATIONS_PAUSED, got %d: %s", rec.Code, rec.Body.String())
	}

	// Resume communications -> Send succeeds and renders letter PDF
	_, _ = pool.Exec(ctx, `UPDATE applications SET communications_paused_at = NULL WHERE id = $1`, appID)
	rec = doCorrReq(t, r, tc, http.MethodPost, "/api/applications/"+appID+"/correspondence/"+draftRes.Item.ID+"/send", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST send = %d: %s", rec.Code, rec.Body.String())
	}
	var sendRes struct {
		Correspondence CorrespondenceItem `json:"correspondence"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &sendRes)
	if sendRes.Correspondence.Status != "sent" || sendRes.Correspondence.PDFObjectKey == nil {
		t.Fatalf("expected sent letter with pdfObjectKey, got %+v", sendRes.Correspondence)
	}

	// GET /api/correspondence/{id}/letter returns 302 + Cache-Control: no-store
	rec = doCorrReq(t, r, tc, http.MethodGet, "/api/correspondence/"+draftRes.Item.ID+"/letter", nil)
	if rec.Code != http.StatusFound || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected 302 + no-store on letter download, got %d %q", rec.Code, rec.Header().Get("Cache-Control"))
	}

	// 4. Public correspondence link + certificate download (302) + invalid token (404)
	rawToken, _ := crypto.NanoID(36)
	_, err = pool.Exec(ctx, `UPDATE correspondence_items SET portal_token_hash = $1 WHERE id = $2`,
		crypto.SHA256Hex(rawToken), draftRes.Item.ID)
	if err != nil {
		t.Fatalf("update token hash: %v", err)
	}
	pubView, err := h.GetPublicCorrespondence(ctx, rawToken)
	if err != nil || pubView == nil || !pubView.CertificateAvailable || pubView.OrganisationName != "Gumbaynggirr LALC" {
		t.Fatalf("unexpected GetPublicCorrespondence: view=%+v err=%v", pubView, err)
	}

	rec = doCorrReq(t, r, nil, http.MethodGet, "/api/public/correspondence/"+rawToken+"/certificate", nil)
	if rec.Code != http.StatusFound || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected 302 + no-store on public cert download, got %d", rec.Code)
	}
	rec = doCorrReq(t, r, nil, http.MethodGet, "/api/public/correspondence/invalid-token-0000000000000000000000/certificate", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on invalid token, got %d", rec.Code)
	}

	// 5. Notifications inbox + mark read + email preference
	notifID := db.NewUUIDv7()
	if _, err := pool.Exec(ctx,
		`INSERT INTO notifications (id, organisation_id, user_id, type, title, resource_type, resource_id)
		 VALUES ($1, $2, $3, 'application.submitted', 'New application', 'application', $4)`,
		notifID, orgID, userID, appID,
	); err != nil {
		t.Fatalf("insert notification: %v", err)
	}
	rec = doCorrReq(t, r, tc, http.MethodGet, "/api/notifications", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"unreadCount":1`) {
		t.Fatalf("GET /api/notifications = %d: %s", rec.Code, rec.Body.String())
	}
	rec = doCorrReq(t, r, tc, http.MethodPatch, "/api/notifications", map[string]any{"id": notifID})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"marked":1`) {
		t.Fatalf("PATCH /api/notifications = %d: %s", rec.Code, rec.Body.String())
	}
	rec = doCorrReq(t, r, tc, http.MethodPatch, "/api/notifications/email", map[string]any{"emailNotifications": false})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"emailNotifications":false`) {
		t.Fatalf("PATCH /api/notifications/email = %d: %s", rec.Code, rec.Body.String())
	}

	// 6. Dashboard layout + stats
	rec = doCorrReq(t, r, tc, http.MethodPut, "/api/dashboard/layout", map[string]any{
		"order": []string{"pipeline", "attention", "activity"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/dashboard/layout = %d: %s", rec.Code, rec.Body.String())
	}
	rec = doCorrReq(t, r, tc, http.MethodGet, "/api/dashboard/layout", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"pipeline"`) {
		t.Fatalf("GET /api/dashboard/layout = %d: %s", rec.Code, rec.Body.String())
	}
	rec = doCorrReq(t, r, tc, http.MethodGet, "/api/dashboard/stats", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/dashboard/stats = %d: %s", rec.Code, rec.Body.String())
	}
	var stats DashboardStats
	if err := json.Unmarshal(rec.Body.Bytes(), &stats); err != nil {
		t.Fatalf("unmarshal dashboard stats: %v", err)
	}
	if stats.Counts.ApplicationsByStatus["decided"] != 1 || len(stats.ApplicationActivity) != 8 {
		t.Fatalf("unexpected dashboard stats: %+v", stats)
	}
}
