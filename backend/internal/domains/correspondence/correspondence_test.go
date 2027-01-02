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

func TestSorryBusinessPauseBlocksEmailAndLetterWithAuditAndResumeRestores(t *testing.T) {
	pool, cfg := openTestCorrDB(t)
	ctx := context.Background()

	orgA := db.NewUUIDv7()
	orgB := db.NewUUIDv7()
	userA := db.NewUUIDv7()
	userB := db.NewUUIDv7()
	memA := db.NewUUIDv7()
	memB := db.NewUUIDv7()
	appA := db.NewUUIDv7()

	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = pool.Exec(cleanCtx, `DELETE FROM organisations WHERE id = ANY($1::uuid[])`, []string{orgA, orgB})
		_, _ = pool.Exec(cleanCtx, `DELETE FROM users WHERE id = ANY($1::uuid[])`, []string{userA, userB})
	})

	for _, o := range [][2]string{{orgA, "Wiradjuri LALC"}, {orgB, "Other Tenant LALC"}} {
		if _, err := pool.Exec(ctx,
			`INSERT INTO organisations (id, legal_name, slug, status) VALUES ($1, $2, $3, 'active')`,
			o[0], o[1], "test-sorry-"+o[0],
		); err != nil {
			t.Fatalf("insert org %s: %v", o[1], err)
		}
	}
	for _, u := range [][2]string{{userA, "Officer A"}, {userB, "Officer B"}} {
		if _, err := pool.Exec(ctx,
			`INSERT INTO users (id, name, email, email_verified) VALUES ($1, $2, $3, true)`,
			u[0], u[1], "sorry-"+u[0]+"@test.local",
		); err != nil {
			t.Fatalf("insert user %s: %v", u[1], err)
		}
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO memberships (id, organisation_id, user_id, status, email_notifications)
		 VALUES ($1, $2, $3, 'active', true), ($4, $5, $6, 'active', true)`,
		memA, orgA, userA, memB, orgB, userB,
	); err != nil {
		t.Fatalf("insert memberships: %v", err)
	}

	provider, _ := crypto.NewLocalKeyProvider(crypto.DevLocalKey)
	cryptoSvc := tenantcrypto.NewService(pool, cfg, provider)
	sealedApplicant, err := cryptoSvc.SealField(ctx, orgA, "applications", "applicant_name", appA, "Talia Mundine")
	if err != nil {
		t.Fatalf("seal applicant: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO applications (id, organisation_id, reference, applicant_name, status, intake)
		 VALUES ($1, $2, $3, $4, 'in_review', '{"email":"talia@example.test"}'::jsonb)`,
		appA, orgA, "APP-2026-SRY"+appA[len(appA)-4:], sealedApplicant,
	); err != nil {
		t.Fatalf("insert app: %v", err)
	}

	var enqueued []string
	var enqMu sync.Mutex
	store := newMemCorrStore()
	limiter := middleware.NewRateLimiter(middleware.NewMemoryCounterStore(nil), cfg)
	h := NewHandler(pool, cfg, nil, cryptoSvc, store, limiter)
	h.EnqueueLetter = func(_ context.Context, _ string, _ string, msgID string) error {
		enqMu.Lock()
		defer enqMu.Unlock()
		enqueued = append(enqueued, msgID)
		return nil
	}
	r := chi.NewRouter()
	h.RegisterRoutes(r)

	makeTC := func(orgID, userID, memID string) *db.TenantContext {
		return &db.TenantContext{
			OrganisationID: orgID,
			UserID:         userID,
			MembershipID:   memID,
			Permissions: map[string]bool{
				string(permissions.PermCorrespondenceManageTemplates): true,
				string(permissions.PermCorrespondenceSend):            true,
				string(permissions.PermApplicationReadAny):            true,
			},
			Roles:         []string{"org-admin"},
			CorrelationID: db.NewUUIDv7(),
			RequestID:     db.NewUUIDv7(),
		}
	}
	tcA := makeTC(orgA, userA, memA)
	tcB := makeTC(orgB, userB, memB)

	// Draft both an outbound email and a printed letter.
	draftEmailRec := doCorrReq(t, r, tcA, http.MethodPost, "/api/applications/"+appA+"/correspondence", map[string]any{
		"kind":           "general",
		"channel":        "email",
		"recipientEmail": "talia@example.test",
	})
	if draftEmailRec.Code != http.StatusCreated {
		t.Fatalf("draft email = %d: %s", draftEmailRec.Code, draftEmailRec.Body.String())
	}
	var emailDraft DraftCorrespondenceResult
	_ = json.Unmarshal(draftEmailRec.Body.Bytes(), &emailDraft)

	draftLetterRec := doCorrReq(t, r, tcA, http.MethodPost, "/api/applications/"+appA+"/correspondence", map[string]any{
		"kind":    "general",
		"channel": "letter",
	})
	if draftLetterRec.Code != http.StatusCreated {
		t.Fatalf("draft letter = %d: %s", draftLetterRec.Code, draftLetterRec.Body.String())
	}
	var letterDraft DraftCorrespondenceResult
	_ = json.Unmarshal(draftLetterRec.Body.Bytes(), &letterDraft)

	// Enable Sorry Business communications pause on application.
	if _, err := pool.Exec(ctx,
		`UPDATE applications
		 SET communications_paused_at = now(), communications_pause_reason = 'sorry_business'
		 WHERE id = $1`,
		appA,
	); err != nil {
		t.Fatalf("pause app: %v", err)
	}

	// 1. Outbound EMAIL is blocked with 409 CORRESPONDENCE_COMMUNICATIONS_PAUSED and respectful message.
	blockedEmail := doCorrReq(t, r, tcA, http.MethodPost, "/api/applications/"+appA+"/correspondence/"+emailDraft.Item.ID+"/send", nil)
	if blockedEmail.Code != http.StatusConflict ||
		!strings.Contains(blockedEmail.Body.String(), "CORRESPONDENCE_COMMUNICATIONS_PAUSED") ||
		!strings.Contains(blockedEmail.Body.String(), "Sorry Business") {
		t.Fatalf("expected 409 Sorry Business refusal on email, got %d: %s", blockedEmail.Code, blockedEmail.Body.String())
	}

	// Verify NO message row created and NO email enqueued while paused.
	var msgCount int
	_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM correspondence_messages WHERE organisation_id = $1`, orgA).Scan(&msgCount)
	if msgCount != 0 || len(enqueued) != 0 {
		t.Fatalf("expected 0 messages/enqueues while paused, got msgCount=%d enqueued=%d", msgCount, len(enqueued))
	}

	// 2. Outbound LETTER is also blocked with 409 CORRESPONDENCE_COMMUNICATIONS_PAUSED, no PDF uploaded.
	blockedLetter := doCorrReq(t, r, tcA, http.MethodPost, "/api/applications/"+appA+"/correspondence/"+letterDraft.Item.ID+"/send", nil)
	if blockedLetter.Code != http.StatusConflict ||
		!strings.Contains(blockedLetter.Body.String(), "CORRESPONDENCE_COMMUNICATIONS_PAUSED") {
		t.Fatalf("expected 409 Sorry Business refusal on letter, got %d: %s", blockedLetter.Code, blockedLetter.Body.String())
	}
	if len(store.objects) != 0 {
		t.Fatalf("expected 0 letter PDFs uploaded while paused, got %d", len(store.objects))
	}

	// 3. Verify immutable audit events were written for BOTH blocked sends!
	var blockedAuditCount int
	if err := pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM audit_events
		WHERE organisation_id = $1
		  AND action = 'correspondence.send_blocked'
		  AND resource_type = 'correspondence'
		  AND result = 'denied'
		  AND reason = 'correspondence.communications_paused'
	`, orgA).Scan(&blockedAuditCount); err != nil {
		t.Fatalf("query blocked audit events: %v", err)
	}
	if blockedAuditCount != 2 {
		t.Fatalf("expected 2 denied correspondence.send_blocked audit rows, got %d", blockedAuditCount)
	}

	// 4. Cross-tenant actor (orgB) MUST be refused (403) on list/draft/send for orgA's application.
	if rec := doCorrReq(t, r, tcB, http.MethodGet, "/api/applications/"+appA+"/correspondence", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-tenant list = %d, want 403", rec.Code)
	}
	if rec := doCorrReq(t, r, tcB, http.MethodPost, "/api/applications/"+appA+"/correspondence/"+emailDraft.Item.ID+"/send", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-tenant send = %d, want 403", rec.Code)
	}

	// 5. Resume communications -> both email and letter now send cleanly!
	if _, err := pool.Exec(ctx,
		`UPDATE applications
		 SET communications_paused_at = NULL, communications_pause_reason = NULL
		 WHERE id = $1`,
		appA,
	); err != nil {
		t.Fatalf("resume app: %v", err)
	}

	sentEmail := doCorrReq(t, r, tcA, http.MethodPost, "/api/applications/"+appA+"/correspondence/"+emailDraft.Item.ID+"/send", nil)
	if sentEmail.Code != http.StatusOK {
		t.Fatalf("send email after resume = %d: %s", sentEmail.Code, sentEmail.Body.String())
	}
	var sentEmailResp struct {
		Correspondence CorrespondenceItem `json:"correspondence"`
	}
	_ = json.Unmarshal(sentEmail.Body.Bytes(), &sentEmailResp)
	if sentEmailResp.Correspondence.Status != "sent" || sentEmailResp.Correspondence.MessageID == nil {
		t.Fatalf("expected sent email with messageId, got %+v", sentEmailResp.Correspondence)
	}
	if len(enqueued) != 1 || enqueued[0] != *sentEmailResp.Correspondence.MessageID {
		t.Fatalf("expected enqueued messageId %s, got %v", *sentEmailResp.Correspondence.MessageID, enqueued)
	}

	sentLetter := doCorrReq(t, r, tcA, http.MethodPost, "/api/applications/"+appA+"/correspondence/"+letterDraft.Item.ID+"/send", nil)
	if sentLetter.Code != http.StatusOK {
		t.Fatalf("send letter after resume = %d: %s", sentLetter.Code, sentLetter.Body.String())
	}
	if len(store.objects) != 1 {
		t.Fatalf("expected 1 uploaded letter PDF after resume, got %d", len(store.objects))
	}
}
