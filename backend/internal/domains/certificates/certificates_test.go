package certificates

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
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

type memObjectStore struct {
	mu      sync.Mutex
	objects map[string][]byte
}

func newMemObjectStore() *memObjectStore {
	return &memObjectStore{objects: make(map[string][]byte)}
}

func (m *memObjectStore) EvidenceBucket() string { return "blakpath-evidence-test" }

func (m *memObjectStore) PutObjectBytes(_ context.Context, p storage.PutObjectParams) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make([]byte, len(p.Body))
	copy(cp, p.Body)
	m.objects[p.Key] = cp
	return nil
}

func (m *memObjectStore) GetObjectBytes(_ context.Context, p storage.GetObjectParams) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.objects[p.Key]
	if !ok {
		return nil, errors.New("not found")
	}
	return b, nil
}

func (m *memObjectStore) PresignDownload(_ context.Context, p storage.PresignDownloadParams) (*storage.PresignedDownload, error) {
	return &storage.PresignedDownload{
		URL:       "https://storage.local/presigned/" + p.Key + "?disposition=" + p.Disposition,
		ExpiresIn: 300,
	}, nil
}

func generateTestECDSAPEM(t *testing.T) string {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate ecdsa key: %v", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatalf("marshal pkcs8: %v", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

func TestTemplateHelpersUnit(t *testing.T) {
	if got := NormalizeCertificateText("‘Hello’ — “World”…"); got != `'Hello' - "World"...` {
		t.Fatalf("NormalizeCertificateText = %q", got)
	}
	if !IsCertificatePrintable("ŋā Plain Latin 123\nNext line") {
		t.Fatal("expected Noto Sans printable text to pass")
	}
	if IsCertificatePrintable("Bad emoji 🔥") {
		t.Fatal("expected emoji to fail printability")
	}
	pngHeader := []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0x00}
	if DetectLogoType(pngHeader) != "image/png" {
		t.Fatal("expected image/png")
	}
	if DetectLogoType([]byte("not an image")) != "" {
		t.Fatal("expected empty type for invalid bytes")
	}
	ref := MakeCertificateReference("01900000-0000-7000-8000-0000abcd1234", 2026)
	if ref != "CERT-2026-ABCD1234" {
		t.Fatalf("MakeCertificateReference = %q", ref)
	}
}

func openTestCertDB(t *testing.T) (*pgxpool.Pool, *config.Config) {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://blakpath:blakpath@localhost:5432/blakpath_test"
	}
	cfg := &config.Config{
		NodeEnv:               "test",
		AppURL:                "http://localhost:3000",
		DatabaseURL:           dsn,
		DatabasePoolMax:       5,
		BetterAuthSecret:      "0123456789abcdef0123456789abcdef",
		CoASigningLocalKeyPEM: generateTestECDSAPEM(t),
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

func doCertReq(t *testing.T, r http.Handler, tc *db.TenantContext, method, path string, body any) *httptest.ResponseRecorder {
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

func TestCertificateLifecycleCOIAndOfflineVerifyIntegration(t *testing.T) {
	pool, cfg := openTestCertDB(t)
	ctx := context.Background()

	orgID := db.NewUUIDv7()
	userID := db.NewUUIDv7()
	conflictedUserID := db.NewUUIDv7()
	appID := db.NewUUIDv7()
	decID := db.NewUUIDv7()

	if _, err := pool.Exec(ctx,
		`INSERT INTO organisations (id, legal_name, trading_name, abn, slug, status)
		 VALUES ($1, $2, $3, $4, $5, 'active')`,
		orgID, "Wiradjuri LALC Ltd", "Wiradjuri LALC", "12345678901", "test-cert-"+orgID,
	); err != nil {
		t.Fatalf("insert org: %v", err)
	}
	for _, u := range []struct{ id, name, email string }{
		{userID, "Signatory Sam", "sam-" + userID + "@test.local"},
		{conflictedUserID, "Conflicted Chris", "chris-" + conflictedUserID + "@test.local"},
	} {
		if _, err := pool.Exec(ctx,
			`INSERT INTO users (id, name, email, email_verified) VALUES ($1, $2, $3, true)`,
			u.id, u.name, u.email,
		); err != nil {
			t.Fatalf("insert user: %v", err)
		}
	}

	provider, err := crypto.NewLocalKeyProvider(crypto.DevLocalKey)
	if err != nil {
		t.Fatalf("local key provider: %v", err)
	}
	cryptoSvc := tenantcrypto.NewService(pool, cfg, provider)

	sealedName, err := cryptoSvc.SealField(ctx, orgID, "applications", "applicant_name", appID, "Jarrah Yunupingu")
	if err != nil {
		t.Fatalf("seal applicant_name: %v", err)
	}
	sealedIntake, err := cryptoSvc.SealJSON(ctx, orgID, "applications", "intake", appID, map[string]any{
		"dateOfBirth": "1992-05-14",
	})
	if err != nil {
		t.Fatalf("seal intake: %v", err)
	}

	if _, err := pool.Exec(ctx,
		`INSERT INTO applications (id, organisation_id, reference, applicant_name, intake, status)
		 VALUES ($1, $2, $3, $4, $5::jsonb, 'decided')`,
		appID, orgID, "APP-2026-"+appID[len(appID)-6:], sealedName, sealedIntake,
	); err != nil {
		t.Fatalf("insert application: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO decisions (id, organisation_id, application_id, proposed_outcome, status, final_outcome, finalised_at)
		 VALUES ($1, $2, $3, 'confirmed', 'finalised', 'confirmed', now())`,
		decID, orgID, appID,
	); err != nil {
		t.Fatalf("insert decision: %v", err)
	}
	// Declare an active COI for conflictedUserID
	if _, err := pool.Exec(ctx,
		`INSERT INTO conflict_declarations (id, organisation_id, application_id, declared_by_user_id, status)
		 VALUES ($1, $2, $3, $4, 'declared')`,
		db.NewUUIDv7(), orgID, appID, conflictedUserID,
	); err != nil {
		t.Fatalf("insert conflict: %v", err)
	}

	store := newMemObjectStore()
	limiter := middleware.NewRateLimiter(middleware.NewMemoryCounterStore(nil), cfg)
	h := NewHandler(pool, cfg, nil, cryptoSvc, store, limiter)
	r := chi.NewRouter()
	h.RegisterRoutes(r)

	allPerms := map[string]bool{
		string(permissions.PermTenantConfigure):     true,
		string(permissions.PermCertificateGenerate): true,
		string(permissions.PermCertificateSign):     true,
		string(permissions.PermCertificateRevoke):   true,
		string(permissions.PermApplicationReadAny):  true,
	}
	tc := &db.TenantContext{
		OrganisationID: orgID,
		UserID:         userID,
		Permissions:    allPerms,
		Roles:          []string{"org-admin"},
		CorrelationID:  db.NewUUIDv7(),
		RequestID:      db.NewUUIDv7(),
	}
	tcConflicted := &db.TenantContext{
		OrganisationID: orgID,
		UserID:         conflictedUserID,
		Permissions:    allPerms,
		Roles:          []string{"committee-chair"},
		CorrelationID:  db.NewUUIDv7(),
		RequestID:      db.NewUUIDv7(),
	}

	// 1. Generating before template exists returns 409 CERTIFICATE_TEMPLATE_REQUIRED
	rec := doCertReq(t, r, tc, http.MethodPost, "/api/certificates", map[string]any{"decisionId": decID})
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 before template publish, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. Publish template (and verify idempotent second publish returns unchanged: true)
	tmplBody := map[string]any{
		"wording":       "This organisation has recorded a confirmation decision made by its authorised people for the named person.",
		"signatoryName": "Elder Jane",
		"signatoryRole": "Chairperson",
	}
	rec = doCertReq(t, r, tc, http.MethodPost, "/api/settings/certificate-template", tmplBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST template = %d: %s", rec.Code, rec.Body.String())
	}
	var pub1 PublishTemplateResult
	_ = json.Unmarshal(rec.Body.Bytes(), &pub1)
	if pub1.Unchanged || pub1.Template.Version != 1 {
		t.Fatalf("unexpected first publish: %+v", pub1)
	}

	rec = doCertReq(t, r, tc, http.MethodPost, "/api/settings/certificate-template", tmplBody)
	var pub2 PublishTemplateResult
	_ = json.Unmarshal(rec.Body.Bytes(), &pub2)
	if !pub2.Unchanged || pub2.Template.Version != 1 {
		t.Fatalf("expected unchanged second publish: %+v", pub2)
	}

	// Invalid logo bytes rejected with 400 CERTIFICATE_TEMPLATE_INPUT
	rec = doCertReq(t, r, tc, http.MethodPost, "/api/settings/certificate-template", map[string]any{
		"wording":       "This organisation has recorded a confirmation decision made by its authorised people for the named person.",
		"signatoryName": "Elder Jane",
		"signatoryRole": "Chairperson",
		"logoBase64":    base64.StdEncoding.EncodeToString([]byte("not-a-png")),
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on bad logo, got %d: %s", rec.Code, rec.Body.String())
	}

	// 3. Conflicted user CANNOT generate certificate (403)
	rec = doCertReq(t, r, tcConflicted, http.MethodPost, "/api/certificates", map[string]any{"decisionId": decID})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for conflicted actor generating certificate, got %d", rec.Code)
	}

	// 4. Generate certificate succeeds, renders PDF into store, returns { id, reference }
	rec = doCertReq(t, r, tc, http.MethodPost, "/api/certificates", map[string]any{"decisionId": decID})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/certificates = %d: %s", rec.Code, rec.Body.String())
	}
	var genResp struct {
		ID        string `json:"id"`
		Reference string `json:"reference"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &genResp)
	if !strings.HasPrefix(genResp.Reference, "CERT-") {
		t.Fatalf("unexpected reference: %q", genResp.Reference)
	}
	pdfObj := store.objects[orgID+"/certificates/"+genResp.ID+".pdf"]
	if len(pdfObj) < 100 || !bytes.HasPrefix(pdfObj, []byte("%PDF-")) {
		t.Fatalf("expected rendered PDF in storage, got %d bytes", len(pdfObj))
	}

	// 5. Preview returns 307 + Cache-Control: no-store while draft
	rec = doCertReq(t, r, tc, http.MethodGet, "/api/certificates/"+genResp.ID+"/preview", nil)
	if rec.Code != http.StatusTemporaryRedirect || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected 307 + no-store on preview, got %d %q", rec.Code, rec.Header().Get("Cache-Control"))
	}

	// 6. Conflicted actor CANNOT sign certificate (403)
	rec = doCertReq(t, r, tcConflicted, http.MethodPost, "/api/certificates/"+genResp.ID+"/sign", nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for conflicted actor signing certificate, got %d", rec.Code)
	}

	// 7. Sign certificate succeeds
	rec = doCertReq(t, r, tc, http.MethodPost, "/api/certificates/"+genResp.ID+"/sign", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST sign = %d: %s", rec.Code, rec.Body.String())
	}

	// 8. Download returns 307 + Cache-Control: no-store
	rec = doCertReq(t, r, tc, http.MethodGet, "/api/certificates/"+genResp.ID+"/download", nil)
	if rec.Code != http.StatusTemporaryRedirect || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected 307 + no-store on download, got %d", rec.Code)
	}

	// 9. List certificates strips holderBindingSalt / holderNameHash / holderDobHash
	rec = doCertReq(t, r, tc, http.MethodGet, "/api/certificates?applicationId="+appID, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET certificates = %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "holderBindingSalt") || strings.Contains(rec.Body.String(), "holderNameHash") {
		t.Fatalf("list certificates leaked holder hash fields: %s", rec.Body.String())
	}
	var listResp struct {
		Items []CertificateItem `json:"items"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &listResp)
	if len(listResp.Items) != 1 || listResp.Items[0].Signature == nil {
		t.Fatalf("expected 1 signed certificate, got %+v", listResp.Items)
	}
	code := listResp.Items[0].VerificationCode

	// 10. Offline VerifyCertificate (exported for pagedata)
	lookup, err := h.VerifyCertificate(ctx, code, "203.0.113.10", "test-agent")
	if err != nil {
		t.Fatalf("VerifyCertificate: %v", err)
	}
	if lookup.Status != "ok" || lookup.Verification == nil || !lookup.Verification.Valid ||
		!lookup.Verification.SignatureValid || !lookup.Verification.PayloadIntact || !lookup.Verification.HolderBound {
		t.Fatalf("unexpected verification lookup: %+v", lookup)
	}

	// 11. Public POST /api/public/verify/{code} holder binding check (match vs no_match)
	rec = doCertReq(t, r, nil, http.MethodPost, "/api/public/verify/"+code, map[string]any{
		"name":        "jarrah   yunupingu",
		"dateOfBirth": "14/05/1992",
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"match"`) {
		t.Fatalf("expected match on public verify, got %d: %s", rec.Code, rec.Body.String())
	}
	rec = doCertReq(t, r, nil, http.MethodPost, "/api/public/verify/"+code, map[string]any{
		"name": "Wrong Name",
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"no_match"`) {
		t.Fatalf("expected no_match on wrong name, got %d: %s", rec.Code, rec.Body.String())
	}

	// 12. Re-issue revokes old (superseded) and opens a new draft
	rec = doCertReq(t, r, tc, http.MethodPost, "/api/certificates/"+genResp.ID+"/reissue", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST reissue = %d: %s", rec.Code, rec.Body.String())
	}
	lookupAfter, err := h.VerifyCertificate(ctx, code, "203.0.113.10", "test-agent")
	if err != nil {
		t.Fatalf("VerifyCertificate after reissue: %v", err)
	}
	if lookupAfter.Verification.Valid || lookupAfter.Verification.Status != "superseded" {
		t.Fatalf("expected superseded & invalid after reissue, got %+v", lookupAfter.Verification)
	}
}
