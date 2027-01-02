package forms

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

func TestFormFieldsAndValidationUnit(t *testing.T) {
	id1 := db.NewUUIDv7()
	id2 := db.NewUUIDv7()
	id3 := db.NewUUIDv7()
	maxLen := 100
	minVal := 1.0
	maxVal := 10.0

	fields := []FormField{
		{ID: id1, Key: "full_name", Label: "Full name", Type: "text", Required: true, MaxLength: &maxLen},
		{ID: id2, Key: "age_years", Label: "Age", Type: "integer", Required: false, Min: &minVal, Max: &maxVal},
		{ID: id3, Key: "contact_pref", Label: "Contact", Type: "select", Required: true, Options: []string{"email", "phone"}},
	}
	validated, err := ValidateFormFields(fields)
	if err != nil {
		t.Fatalf("ValidateFormFields: %v", err)
	}
	if len(validated) != 3 {
		t.Fatalf("got %d fields, want 3", len(validated))
	}

	// Duplicate keys rejected.
	if _, err := ValidateFormFields([]FormField{
		{ID: db.NewUUIDv7(), Key: "dup_key", Label: "A", Type: "text"},
		{ID: db.NewUUIDv7(), Key: "dup_key", Label: "B", Type: "text"},
	}); err == nil {
		t.Fatal("expected duplicate field keys to fail")
	}

	// Missing required field fails ValidateResponse.
	if _, ok := ValidateResponse(validated, map[string]any{"full_name": "Alex"}); ok {
		t.Fatal("expected missing required select field to fail")
	}

	// Valid answers strip unknown keys.
	res, ok := ValidateResponse(validated, map[string]any{
		"full_name":    "  Alex  ",
		"contact_pref": "email",
		"smuggled":     "drop-me",
	})
	if !ok {
		t.Fatal("expected valid response to pass")
	}
	if res["full_name"] != "Alex" {
		t.Errorf("full_name = %v, want trimmed Alex", res["full_name"])
	}
	if _, exists := res["smuggled"]; exists {
		t.Error("unknown key should be stripped")
	}

	// Draft allows omitting required fields and ignores blanks.
	draft, ok := ValidateDraft(validated, map[string]any{
		"full_name":    "Alex",
		"contact_pref": "",
		"unknown":      "ignored",
	})
	if !ok || draft["full_name"] != "Alex" || len(draft) != 1 {
		t.Fatalf("unexpected draft result: ok=%v draft=%+v", ok, draft)
	}

	// Revision hash stability.
	r1 := FormRevision("Intake", nil, validated)
	r2 := FormRevision("Intake", nil, validated)
	if len(r1) != 64 || r1 != r2 {
		t.Fatalf("FormRevision non-deterministic: %q vs %q", r1, r2)
	}
	title := "Collection Notice"
	ver := "v1"
	h1 := HashConsentWording(&title, &ver, "We collect your info.")
	if len(h1) != 64 {
		t.Fatalf("HashConsentWording length = %d, want 64", len(h1))
	}
}

type fakeObjectStore struct {
	headSizes map[string]int64
}

func (f *fakeObjectStore) QuarantineBucket() string { return "blakpath-quarantine" }

func (f *fakeObjectStore) PresignUpload(_ context.Context, p storage.PresignUploadParams) (*storage.PresignedUpload, error) {
	return &storage.PresignedUpload{
		URL:       "https://s3.local.test/quarantine/" + p.Key,
		Headers:   map[string]string{"Content-Type": p.ContentType},
		Bucket:    "blakpath-quarantine",
		Key:       p.Key,
		ExpiresIn: 300,
	}, nil
}

func (f *fakeObjectStore) HeadObject(_ context.Context, p storage.HeadObjectParams) (*storage.HeadObjectResult, error) {
	sz, ok := f.headSizes[p.Key]
	if !ok {
		return nil, nil
	}
	return &storage.HeadObjectResult{ContentLength: sz, ContentType: "application/pdf"}, nil
}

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

func TestFormsLifecycleIntegration(t *testing.T) {
	pool := openTestPool(t)
	ctx := context.Background()

	cfg := &config.Config{
		NodeEnv:          "test",
		AppURL:           "http://localhost:3000",
		BetterAuthSecret: "0123456789abcdef0123456789abcdef",
	}

	// Seed isolated org, user, passkey (staff MFA), role with form+application perms, membership, session.
	orgID := db.NewUUIDv7()
	userID := db.NewUUIDv7()
	roleID := db.NewUUIDv7()
	membershipID := db.NewUUIDv7()
	sessionID := db.NewUUIDv7()
	rawSessionToken := "forms-sess-" + db.NewUUIDv7()
	slug := "forms-test-" + orgID[len(orgID)-8:]
	email := "forms-staff-" + userID[len(userID)-8:] + "@example.test"

	if _, err := pool.Exec(ctx, `INSERT INTO organisations (id, legal_name, slug, status) VALUES ($1, 'Forms Test Org', $2, 'active')`, orgID, slug); err != nil {
		t.Fatalf("insert org: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM organisations WHERE id = $1`, orgID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, name, email, email_verified) VALUES ($1, 'Forms Staff', $2, true)`, userID, email); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO passkeys (id, user_id, credential_id, public_key, counter) VALUES ($1, $2, $3, 'pk', 0)`, db.NewUUIDv7(), userID, "cred-"+userID); err != nil {
		t.Fatalf("insert passkey: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO roles (id, organisation_id, slug, name, is_system) VALUES ($1, $2, 'intake-officer', 'Intake Officer', false)`, roleID, orgID); err != nil {
		t.Fatalf("insert role: %v", err)
	}
	for _, perm := range []permissions.Permission{
		permissions.PermApplicationReadAny,
		permissions.PermApplicationUpdateIntake,
		permissions.PermApplicationCreate,
	} {
		if _, err := pool.Exec(ctx, `INSERT INTO permissions (key, category, description) VALUES ($1, 'application', 'test') ON CONFLICT DO NOTHING`, string(perm)); err != nil {
			t.Fatalf("ensure perm: %v", err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO role_permissions (id, role_id, permission_key) VALUES ($1, $2, $3)`, db.NewUUIDv7(), roleID, string(perm)); err != nil {
			t.Fatalf("insert role_perm: %v", err)
		}
	}
	if _, err := pool.Exec(ctx, `INSERT INTO memberships (id, organisation_id, user_id, status) VALUES ($1, $2, $3, 'active')`, membershipID, orgID, userID); err != nil {
		t.Fatalf("insert membership: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO membership_roles (id, membership_id, role_id) VALUES ($1, $2, $3)`, db.NewUUIDv7(), membershipID, roleID); err != nil {
		t.Fatalf("insert membership_role: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO sessions (id, token, user_id, expires_at, active_organisation_id, last_authenticated_at)
		VALUES ($1, $2, $3, now() + interval '1 hour', $4, now())
	`, sessionID, rawSessionToken, userID, orgID); err != nil {
		t.Fatalf("insert session: %v", err)
	}

	localProv, err := crypto.NewLocalKeyProvider(crypto.DevLocalKey)
	if err != nil {
		t.Fatalf("NewLocalKeyProvider: %v", err)
	}
	tcSvc := tenantcrypto.NewService(pool, cfg, localProv)
	fakeStore := &fakeObjectStore{headSizes: make(map[string]int64)}
	auth := middleware.NewAuthenticator(pool, cfg)
	limiter := middleware.NewRateLimiter(middleware.NewMemoryCounterStore(nil), cfg)

	var scanQueued bool
	svc := NewService(ServiceOptions{
		Pool:   pool,
		Config: cfg,
		Crypto: tcSvc,
		Store:  fakeStore,
		EnqueueEvidenceScan: func(_ context.Context, _, _, _ string) error {
			scanQueued = true
			return nil
		},
	})
	handler := NewHandler(svc, cfg, auth, limiter)
	router := chi.NewRouter()
	router.Use(middleware.RequestID)
	handler.RegisterRoutes(router)

	cookieVal := middleware.SignSessionToken(rawSessionToken, cfg.BetterAuthSecret)
	doReq := func(method, target string, body any, authenticated bool) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, target, &buf)
		req.Header.Set("Content-Type", "application/json")
		if authenticated {
			req.AddCookie(&http.Cookie{Name: middleware.SessionCookieDev, Value: cookieVal})
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	// 1. Create form
	rec := doReq("POST", "/api/forms", map[string]any{"title": "Community Intake"}, true)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/forms = %d: %s", rec.Code, rec.Body.String())
	}
	var createResp struct {
		Form FormRow `json:"form"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &createResp); err != nil {
		t.Fatalf("decode createForm: %v", err)
	}
	formID := createResp.Form.ID
	initialRev := FormRevision(createResp.Form.Title, createResp.Form.Description, createResp.Form.Fields)

	// 2. Patch form with fields + seenRevision
	textFieldID := db.NewUUIDv7()
	fileFieldID := db.NewUUIDv7()
	rec = doReq("PATCH", "/api/forms/"+formID, map[string]any{
		"seenRevision": initialRev,
		"fields": []map[string]any{
			{"id": textFieldID, "key": "community_name", "label": "Community", "type": "text", "required": true},
			{"id": fileFieldID, "key": "support_doc", "label": "Supporting doc", "type": "file", "required": false},
		},
	}, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/forms = %d: %s", rec.Code, rec.Body.String())
	}
	var patchResp struct {
		Form     FormRow `json:"form"`
		Revision string  `json:"revision"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &patchResp)
	if patchResp.Revision == "" || patchResp.Revision == initialRev {
		t.Fatalf("expected updated revision, got %q", patchResp.Revision)
	}

	// Stale seenRevision returns 409 CONCURRENCY_CONFLICT.
	staleRec := doReq("PATCH", "/api/forms/"+formID, map[string]any{
		"seenRevision": initialRev,
		"title":        "Stale Edit",
	}, true)
	if staleRec.Code != http.StatusConflict {
		t.Fatalf("stale PATCH = %d, want 409: %s", staleRec.Code, staleRec.Body.String())
	}

	// 3. Publish form
	rec = doReq("POST", "/api/forms/"+formID+"/status", map[string]any{"status": "published"}, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST status = %d: %s", rec.Code, rec.Body.String())
	}

	// 4. Create invitation #1 and revoke it (verifies token_seal cleared)
	rec = doReq("POST", "/api/forms/"+formID+"/invitations", map[string]any{
		"recipientName":  "Revoked Person",
		"recipientEmail": "revoked@example.test",
	}, true)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST invitations #1 = %d: %s", rec.Code, rec.Body.String())
	}
	var inv1Resp struct {
		Invitation FormInvitation `json:"invitation"`
		Path       string         `json:"path"`
		URL        string         `json:"url"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &inv1Resp)
	if !strings.HasPrefix(inv1Resp.Path, "/form/") || len(strings.TrimPrefix(inv1Resp.Path, "/form/")) != 36 {
		t.Fatalf("unexpected invitation path: %q", inv1Resp.Path)
	}
	if inv1Resp.URL != "http://localhost:3000"+inv1Resp.Path {
		t.Fatalf("unexpected url: %q", inv1Resp.URL)
	}
	// Verify token_seal is sealed in DB before revoke.
	var sealBefore *string
	if err := pool.QueryRow(ctx, `SELECT token_seal::text FROM form_invitations WHERE id = $1`, inv1Resp.Invitation.ID).Scan(&sealBefore); err != nil {
		t.Fatalf("query token_seal: %v", err)
	}
	if sealBefore == nil || !strings.Contains(*sealBefore, `"ciphertext"`) {
		t.Fatalf("expected encrypted token_seal in DB, got %v", sealBefore)
	}
	revRec := doReq("DELETE", "/api/forms/invitations/"+inv1Resp.Invitation.ID, nil, true)
	if revRec.Code != http.StatusOK {
		t.Fatalf("DELETE invitation = %d: %s", revRec.Code, revRec.Body.String())
	}
	var sealAfter *string
	_ = pool.QueryRow(ctx, `SELECT token_seal::text FROM form_invitations WHERE id = $1`, inv1Resp.Invitation.ID).Scan(&sealAfter)
	if sealAfter != nil {
		t.Fatalf("expected token_seal cleared on revoke, got %v", *sealAfter)
	}

	// 5. Create invitation #2 for public flow
	rec = doReq("POST", "/api/forms/"+formID+"/invitations", map[string]any{
		"recipientName":  "Jordan Applicant",
		"recipientEmail": "jordan@example.test",
	}, true)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST invitations #2 = %d: %s", rec.Code, rec.Body.String())
	}
	var inv2Resp struct {
		Invitation FormInvitation `json:"invitation"`
		Path       string         `json:"path"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &inv2Resp)
	token := strings.TrimPrefix(inv2Resp.Path, "/form/")

	// 6. GetPublicForm marks opened
	pubForm, err := handler.GetPublicForm(ctx, token)
	if err != nil {
		t.Fatalf("GetPublicForm: %v", err)
	}
	if pubForm.FormID != formID || len(pubForm.Fields) != 2 {
		t.Fatalf("unexpected public form: %+v", pubForm)
	}

	// 7. Save draft & verify resume via GetPublicForm
	draftRec := doReq("POST", "/api/public/forms/"+token+"/draft", map[string]any{
		"answers": map[string]any{"community_name": "Wiradjuri"},
	}, false)
	if draftRec.Code != http.StatusOK {
		t.Fatalf("POST draft = %d: %s", draftRec.Code, draftRec.Body.String())
	}
	pubFormResumed, err := handler.GetPublicForm(ctx, token)
	if err != nil || pubFormResumed.Draft == nil || pubFormResumed.Draft.Answers["community_name"] != "Wiradjuri" {
		t.Fatalf("expected resumed draft, got err=%v draft=%+v", err, pubFormResumed.Draft)
	}

	// 8. Public file upload presign + complete
	fileRec := doReq("POST", "/api/public/forms/"+token+"/files", map[string]any{
		"fileName":    "letter.pdf",
		"contentType": "application/pdf",
		"sizeBytes":   1024,
		"fieldKey":    "support_doc",
	}, false)
	if fileRec.Code != http.StatusCreated {
		t.Fatalf("POST public file = %d: %s", fileRec.Code, fileRec.Body.String())
	}
	var fileResp PublicFileUploadResult
	_ = json.Unmarshal(fileRec.Body.Bytes(), &fileResp)
	if fileResp.EvidenceID == "" || fileResp.Upload.URL == "" {
		t.Fatalf("unexpected file upload response: %+v", fileResp)
	}
	// Simulate upload landing in quarantine bucket.
	var qKey string
	_ = pool.QueryRow(ctx, `SELECT quarantine_key FROM evidence WHERE id = $1`, fileResp.EvidenceID).Scan(&qKey)
	fakeStore.headSizes[qKey] = 1024

	compRec := doReq("POST", "/api/public/forms/"+token+"/files/"+fileResp.EvidenceID+"/complete", map[string]any{}, false)
	if compRec.Code != http.StatusOK || !scanQueued {
		t.Fatalf("complete public file = %d scanQueued=%v body=%s", compRec.Code, scanQueued, compRec.Body.String())
	}

	// 9. Public submit: missing required field -> 400
	badSubmit := doReq("POST", "/api/public/forms/"+token, map[string]any{
		"answers": map[string]any{},
	}, false)
	if badSubmit.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing required field, got %d: %s", badSubmit.Code, badSubmit.Body.String())
	}

	// Valid public submit -> 200 { ok: true }
	goodSubmit := doReq("POST", "/api/public/forms/"+token, map[string]any{
		"answers": map[string]any{
			"community_name": "Wiradjuri",
			"support_doc":    fileResp.EvidenceID,
		},
	}, false)
	if goodSubmit.Code != http.StatusOK {
		t.Fatalf("POST public submit = %d: %s", goodSubmit.Code, goodSubmit.Body.String())
	}

	// Verify DB encryption & token_seal/draft clearing.
	var (
		invStatus    string
		invSeal      *string
		invDraft     *string
		rawAnswersDB string
		rawEmailDB   string
		responseID   string
	)
	_ = pool.QueryRow(ctx, `SELECT status, token_seal::text, draft_answers::text FROM form_invitations WHERE id = $1`, inv2Resp.Invitation.ID).Scan(&invStatus, &invSeal, &invDraft)
	if invStatus != "completed" || invSeal != nil || invDraft != nil {
		t.Fatalf("invitation not cleanly completed: status=%s seal=%v draft=%v", invStatus, invSeal, invDraft)
	}
	if err := pool.QueryRow(ctx, `SELECT id, answers::text, respondent_email FROM form_responses WHERE invitation_id = $1`, inv2Resp.Invitation.ID).Scan(&responseID, &rawAnswersDB, &rawEmailDB); err != nil {
		t.Fatalf("query response: %v", err)
	}
	if strings.Contains(rawAnswersDB, "Wiradjuri") || strings.Contains(rawEmailDB, "jordan@example.test") {
		t.Fatalf("form response PII was stored in plaintext!")
	}

	// Single-use token: second submit returns 404.
	replay := doReq("POST", "/api/public/forms/"+token, map[string]any{
		"answers": map[string]any{"community_name": "Wiradjuri"},
	}, false)
	if replay.Code != http.StatusNotFound {
		t.Fatalf("replay submit = %d, want 404", replay.Code)
	}

	// 10. Staff GET /api/forms/{id} decrypts response
	getRec := doReq("GET", "/api/forms/"+formID, nil, true)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET /api/forms/{id} = %d: %s", getRec.Code, getRec.Body.String())
	}
	var detailResp struct {
		Responses []FormResponseRow `json:"responses"`
	}
	_ = json.Unmarshal(getRec.Body.Bytes(), &detailResp)
	if len(detailResp.Responses) != 1 || detailResp.Responses[0].Answers["community_name"] != "Wiradjuri" ||
		detailResp.Responses[0].RespondentEmail == nil || *detailResp.Responses[0].RespondentEmail != "jordan@example.test" {
		t.Fatalf("decrypted response mismatch: %+v", detailResp.Responses)
	}

	// 11. Create draft case from response
	caseRec := doReq("POST", "/api/forms/"+formID+"/responses/"+responseID+"/case", nil, true)
	if caseRec.Code != http.StatusCreated {
		t.Fatalf("POST response case = %d: %s", caseRec.Code, caseRec.Body.String())
	}
	var caseResp struct {
		ApplicationID string `json:"applicationId"`
		Reference     string `json:"reference"`
	}
	_ = json.Unmarshal(caseRec.Body.Bytes(), &caseResp)
	if !db.IsUUID(caseResp.ApplicationID) || !appRefPattern.MatchString(caseResp.Reference) {
		t.Fatalf("unexpected created case: %+v", caseResp)
	}

	// Evidence from the form invitation was attached to the new case.
	var evAppID *string
	_ = pool.QueryRow(ctx, `SELECT application_id FROM evidence WHERE id = $1`, fileResp.EvidenceID).Scan(&evAppID)
	if evAppID == nil || *evAppID != caseResp.ApplicationID {
		t.Fatalf("expected evidence attached to case %s, got %v", caseResp.ApplicationID, evAppID)
	}

	// Duplicate link returns 409 FORM_RESPONSE_ALREADY_LINKED.
	dupCaseRec := doReq("POST", "/api/forms/"+formID+"/responses/"+responseID+"/case", nil, true)
	if dupCaseRec.Code != http.StatusConflict {
		t.Fatalf("duplicate link = %d, want 409", dupCaseRec.Code)
	}
}
