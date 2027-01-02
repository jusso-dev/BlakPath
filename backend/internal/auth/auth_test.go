package auth

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jusso-dev/BlakPath/backend/internal/config"
	blakcrypto "github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
)

func TestSymmetricEncryptDecryptBetterAuthCompat(t *testing.T) {
	secret := strings.Repeat("s", 32)
	plain := "super-secret-totp-key-1234567890"

	enc, err := SymmetricEncrypt(secret, plain)
	if err != nil {
		t.Fatalf("SymmetricEncrypt: %v", err)
	}
	dec, err := SymmetricDecrypt(secret, enc)
	if err != nil {
		t.Fatalf("SymmetricDecrypt: %v", err)
	}
	if dec != plain {
		t.Fatalf("got %q, want %q", dec, plain)
	}

	// Better Auth versioned envelope format: $ba$<ver>$<hex>
	envDec, err := SymmetricDecrypt(secret, "$ba$1$"+enc)
	if err != nil || envDec != plain {
		t.Fatalf("envelope decrypt failed: err=%v got=%q", err, envDec)
	}

	if _, err := SymmetricDecrypt(strings.Repeat("x", 32), enc); err == nil {
		t.Fatal("expected decryption with wrong secret to fail")
	}
}

func TestStepUpContextSealAndOpen(t *testing.T) {
	secret := strings.Repeat("k", 32)
	orgID := db.NewUUIDv7()
	now := time.Now().UTC()
	payload := StepUpContextPayload{
		UserID:         db.NewUUIDv7(),
		SessionID:      db.NewUUIDv7(),
		OrganisationID: &orgID,
		Exp:            now.Add(5 * time.Minute).UnixMilli(),
	}
	sealed, err := SealStepUpContext(payload, secret)
	if err != nil {
		t.Fatalf("SealStepUpContext: %v", err)
	}
	opened, ok := OpenStepUpContext(sealed, secret, now)
	if !ok || opened == nil {
		t.Fatal("expected OpenStepUpContext to succeed")
	}
	if opened.UserID != payload.UserID || opened.SessionID != payload.SessionID || opened.OrganisationID == nil || *opened.OrganisationID != orgID {
		t.Fatalf("mismatch: %+v", opened)
	}
	if _, ok := OpenStepUpContext(sealed+"tamper", secret, now); ok {
		t.Fatal("expected tampered token to fail")
	}
	if _, ok := OpenStepUpContext(sealed, secret, now.Add(6*time.Minute)); ok {
		t.Fatal("expected expired token to fail")
	}
}

func TestSSOTransactionAndMFAAMR(t *testing.T) {
	secret := strings.Repeat("q", 32)
	now := time.Now().UTC()
	tx := SSOTransaction{
		Org:   db.NewUUIDv7(),
		Iss:   "https://login.microsoftonline.com/tenant/v2.0",
		State: "state123",
		Nonce: "nonce456",
		CV:    "verifier789",
		Exp:   now.Add(10 * time.Minute).UnixMilli(),
	}
	sealed, err := SealSSOTransaction(tx, secret)
	if err != nil {
		t.Fatalf("SealSSOTransaction: %v", err)
	}
	opened, err := OpenSSOTransaction(sealed, secret, now)
	if err != nil {
		t.Fatalf("OpenSSOTransaction: %v", err)
	}
	if opened.State != tx.State || opened.Nonce != tx.Nonce || opened.CV != tx.CV {
		t.Fatalf("transaction mismatch: %+v", opened)
	}
	if _, err := OpenSSOTransaction(sealed, secret, now.Add(11*time.Minute)); err == nil {
		t.Fatal("expected expired transaction to fail")
	}

	if IDTokenSatisfiesMFA(nil) {
		t.Fatal("nil claims must not satisfy MFA")
	}
	if IDTokenSatisfiesMFA(map[string]any{"amr": []any{"pwd"}}) {
		t.Fatal("pwd-only must not satisfy MFA")
	}
	if !IDTokenSatisfiesMFA(map[string]any{"amr": []any{"pwd", "mfa"}}) {
		t.Fatal("pwd+mfa must satisfy MFA")
	}
	if !IDTokenSatisfiesMFA(map[string]any{"amr": []any{"fido"}}) {
		t.Fatal("fido must satisfy MFA")
	}
}

// ---------------------------------------------------------------------------
// Postgres integration test helpers
// ---------------------------------------------------------------------------

type testAuthEnv struct {
	t      *testing.T
	pool   *pgxpool.Pool
	cfg    *config.Config
	router chi.Router
	h      *Handler
	guard  *middleware.SignInGuard
}

func setupAuthIntegration(t *testing.T) *testAuthEnv {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://blakpath:blakpath@localhost:5432/blakpath_test"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	cfg := &config.Config{
		NodeEnv:              "test",
		AppURL:               "http://localhost:3000",
		BetterAuthURL:        "http://localhost:3000",
		DatabaseURL:          dsn,
		DatabasePoolMax:      5,
		BetterAuthSecret:     strings.Repeat("a", 32),
		SSOEntraClientID:     "test-entra-client-id",
		SSOEntraClientSecret: "test-entra-client-secret",
		SSOStateSecret:       strings.Repeat("b", 32),
	}
	pool, err := db.NewPool(ctx, cfg, db.RoleWeb)
	if err != nil {
		t.Skipf("Postgres unavailable at %s: %v", dsn, err)
	}
	t.Cleanup(pool.Close)

	var hasSchema bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('public.sessions') IS NOT NULL AND to_regclass('public.two_factors') IS NOT NULL AND to_regclass('public.organisation_sso_providers') IS NOT NULL`).Scan(&hasSchema); err != nil || !hasSchema {
		t.Skipf("required auth tables missing in test database")
	}

	memStore := middleware.NewMemoryCounterStore(nil)
	guard := middleware.NewSignInGuard(memStore, cfg.BetterAuthSecret)
	guard.Sleep = func(_ context.Context, _ time.Duration) error { return nil }

	h, err := NewHandler(Dependencies{
		Pool:        pool,
		Config:      cfg,
		SignInGuard: guard,
	})
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	r := chi.NewRouter()
	h.RegisterRoutes(r)

	return &testAuthEnv{t: t, pool: pool, cfg: cfg, router: r, h: h, guard: guard}
}

type cookieJar struct {
	cookies map[string]*http.Cookie
}

func newCookieJar() *cookieJar {
	return &cookieJar{cookies: make(map[string]*http.Cookie)}
}

func (j *cookieJar) apply(resp *http.Response) {
	for _, c := range resp.Cookies() {
		if c.MaxAge < 0 || c.Value == "" {
			delete(j.cookies, c.Name)
		} else {
			j.cookies[c.Name] = c
		}
	}
}

func (j *cookieJar) attach(req *http.Request) {
	for _, c := range j.cookies {
		req.AddCookie(c)
	}
}

func (e *testAuthEnv) doJSON(jar *cookieJar, method, path string, body any) (*httptest.ResponseRecorder, map[string]any) {
	e.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			e.t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, "http://localhost:3000"+path, &buf)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if jar != nil {
		jar.attach(req)
	}
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	if jar != nil {
		jar.apply(rec.Result())
	}
	var out map[string]any
	if rec.Body.Len() > 0 {
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
	}
	return rec, out
}

func (e *testAuthEnv) seedUser(email, password string, verified bool) string {
	e.t.Helper()
	ctx := context.Background()
	uid := db.NewUUIDv7()
	hash, err := blakcrypto.HashPassword(password)
	if err != nil {
		e.t.Fatalf("HashPassword: %v", err)
	}
	now := time.Now().UTC()
	if _, err := e.pool.Exec(ctx, `
		INSERT INTO users (id, name, email, email_verified, is_platform_operator, two_factor_enabled, created_at, updated_at)
		VALUES ($1, 'Test User', $2, $3, false, false, $4, $4)
	`, uid, email, verified, now); err != nil {
		e.t.Fatalf("insert user: %v", err)
	}
	if _, err := e.pool.Exec(ctx, `
		INSERT INTO accounts (id, user_id, provider_id, account_id, password, created_at, updated_at)
		VALUES ($1, $2, 'credential', $2, $3, $4, $4)
	`, db.NewUUIDv7(), uid, hash, now); err != nil {
		e.t.Fatalf("insert account: %v", err)
	}
	e.t.Cleanup(func() {
		_, _ = e.pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, uid)
	})
	return uid
}

func TestAuthEmailSignInSignUpSignOutAndReset(t *testing.T) {
	env := setupAuthIntegration(t)

	// 1. Sign-up is always disabled.
	rec, body := env.doJSON(nil, http.MethodPost, "/api/auth/sign-up/email", map[string]any{
		"email": "nobody@example.test", "password": "long-enough-password-123", "name": "Nobody",
	})
	if rec.Code != http.StatusBadRequest || body["code"] != "SIGN_UP_DISABLED" {
		t.Fatalf("sign-up expected 400 SIGN_UP_DISABLED, got %d %v", rec.Code, body)
	}

	// 2. Unverified email refused.
	unverifiedEmail := "unverified-" + db.NewUUIDv7()[:8] + "@example.test"
	env.seedUser(unverifiedEmail, "super-secure-password-1", false)
	rec, body = env.doJSON(nil, http.MethodPost, "/api/auth/sign-in/email", map[string]any{
		"email": unverifiedEmail, "password": "super-secure-password-1",
	})
	if rec.Code != http.StatusForbidden || body["code"] != "EMAIL_NOT_VERIFIED" {
		t.Fatalf("unverified expected 403 EMAIL_NOT_VERIFIED, got %d %v", rec.Code, body)
	}

	// 3. Verify email endpoint marks verified without auto-sign-in.
	rec, _ = env.doJSON(nil, http.MethodPost, "/api/auth/send-verification-email", map[string]any{
		"email": unverifiedEmail,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("send-verification-email expected 200, got %d", rec.Code)
	}
	var verifyIdent string
	if err := env.pool.QueryRow(context.Background(), `
		SELECT identifier FROM verifications WHERE identifier LIKE 'email-verification:%' ORDER BY created_at DESC LIMIT 1
	`).Scan(&verifyIdent); err != nil {
		t.Fatalf("query verification token: %v", err)
	}
	verifyTok := strings.TrimPrefix(verifyIdent, "email-verification:")
	verifyJar := newCookieJar()
	rec, _ = env.doJSON(verifyJar, http.MethodGet, "/api/auth/verify-email?token="+verifyTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("verify-email expected 200, got %d", rec.Code)
	}
	if _, hasSess := verifyJar.cookies["blakpath.session_token"]; hasSess {
		t.Fatal("verify-email must NOT auto-sign-in")
	}

	// 4. Verified user sign-in, get-session, sign-out.
	email := "signin-" + db.NewUUIDv7()[:8] + "@example.test"
	password := "correct-horse-battery-staple"
	uid := env.seedUser(email, password, true)

	// Invalid credentials -> 401 INVALID_EMAIL_OR_PASSWORD
	rec, body = env.doJSON(nil, http.MethodPost, "/api/auth/sign-in/email", map[string]any{
		"email": email, "password": "wrong-password-1234",
	})
	if rec.Code != http.StatusUnauthorized || body["code"] != "INVALID_EMAIL_OR_PASSWORD" {
		t.Fatalf("bad password expected 401 INVALID_EMAIL_OR_PASSWORD, got %d %v", rec.Code, body)
	}

	jar := newCookieJar()
	rec, body = env.doJSON(jar, http.MethodPost, "/api/auth/sign-in/email", map[string]any{
		"email": email, "password": password, "rememberMe": false,
	})
	if rec.Code != http.StatusOK || body["token"] == nil {
		t.Fatalf("sign-in expected 200 with token, got %d %v", rec.Code, body)
	}
	if _, ok := jar.cookies["blakpath.dont_remember"]; !ok {
		t.Fatal("expected blakpath.dont_remember cookie when rememberMe=false")
	}

	rec, body = env.doJSON(jar, http.MethodGet, "/api/auth/get-session", nil)
	if rec.Code != http.StatusOK || body["session"] == nil || body["user"] == nil {
		t.Fatalf("get-session expected session+user, got %d %v", rec.Code, body)
	}

	// 5. Password reset constant-time floor (>=350ms), redirect, and session revocation.
	start := time.Now()
	rec, body = env.doJSON(nil, http.MethodPost, "/api/auth/request-password-reset", map[string]any{
		"email": email, "redirectTo": "/reset-password",
	})
	elapsed := time.Since(start)
	if rec.Code != http.StatusOK || body["status"] != true {
		t.Fatalf("request-password-reset expected 200 status=true, got %d %v", rec.Code, body)
	}
	if elapsed < 340*time.Millisecond {
		t.Fatalf("expected >=350ms constant-time floor, finished in %v", elapsed)
	}

	var resetIdent string
	if err := env.pool.QueryRow(context.Background(), `
		SELECT identifier FROM verifications WHERE value = $1 AND identifier LIKE 'reset-password:%' LIMIT 1
	`, uid).Scan(&resetIdent); err != nil {
		t.Fatalf("query reset verification: %v", err)
	}
	resetTok := strings.TrimPrefix(resetIdent, "reset-password:")

	// GET redirect valid + invalid
	rec, _ = env.doJSON(nil, http.MethodGet, "/api/auth/reset-password/"+resetTok+"?callbackURL=/reset-password", nil)
	if rec.Code != http.StatusFound || !strings.Contains(rec.Header().Get("Location"), "token="+resetTok) {
		t.Fatalf("expected 302 with token, got %d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
	rec, _ = env.doJSON(nil, http.MethodGet, "/api/auth/reset-password/badtoken?callbackURL=/reset-password", nil)
	if rec.Code != http.StatusFound || !strings.Contains(rec.Header().Get("Location"), "error=INVALID_TOKEN") {
		t.Fatalf("expected 302 with error=INVALID_TOKEN, got %d loc=%q", rec.Code, rec.Header().Get("Location"))
	}

	// Short password rejected
	rec, _ = env.doJSON(nil, http.MethodPost, "/api/auth/reset-password", map[string]any{
		"token": resetTok, "newPassword": "short",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("short password expected 400, got %d", rec.Code)
	}

	// Valid password reset revokes all sessions
	newPassword := "brand-new-secure-password-2026"
	rec, body = env.doJSON(nil, http.MethodPost, "/api/auth/reset-password", map[string]any{
		"token": resetTok, "newPassword": newPassword,
	})
	if rec.Code != http.StatusOK || body["status"] != true {
		t.Fatalf("reset-password expected 200 status=true, got %d %v", rec.Code, body)
	}

	// Previous session must be revoked!
	rec, _ = env.doJSON(jar, http.MethodGet, "/api/auth/get-session", nil)
	if strings.TrimSpace(rec.Body.String()) != "null" {
		t.Fatalf("expected old session to be revoked after password reset, got %s", rec.Body.String())
	}

	// Sign in with new password, then sign out.
	jar2 := newCookieJar()
	rec, _ = env.doJSON(jar2, http.MethodPost, "/api/auth/sign-in/email", map[string]any{
		"email": email, "password": newPassword,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("sign-in with new password expected 200, got %d", rec.Code)
	}
	rec, body = env.doJSON(jar2, http.MethodPost, "/api/auth/sign-out", map[string]any{})
	if rec.Code != http.StatusOK || body["success"] != true {
		t.Fatalf("sign-out expected 200 success=true, got %d %v", rec.Code, body)
	}
	rec, _ = env.doJSON(jar2, http.MethodGet, "/api/auth/get-session", nil)
	if strings.TrimSpace(rec.Body.String()) != "null" {
		t.Fatalf("expected null session after sign-out, got %s", rec.Body.String())
	}
}

func TestAuthTwoFactorTOTPLockoutAndBackupCodes(t *testing.T) {
	env := setupAuthIntegration(t)
	email := "totp-" + db.NewUUIDv7()[:8] + "@example.test"
	password := "correct-horse-battery-staple"
	uid := env.seedUser(email, password, true)

	jar := newCookieJar()
	rec, _ := env.doJSON(jar, http.MethodPost, "/api/auth/sign-in/email", map[string]any{
		"email": email, "password": password,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("sign-in failed: %d", rec.Code)
	}

	// Wrong password on enable -> 401
	rec, _ = env.doJSON(jar, http.MethodPost, "/api/auth/two-factor/enable", map[string]any{
		"password": "wrong-password",
	})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("enable with wrong password expected 401, got %d", rec.Code)
	}

	// Valid enable -> returns totpURI & backupCodes, user.two_factor_enabled still false
	rec, body := env.doJSON(jar, http.MethodPost, "/api/auth/two-factor/enable", map[string]any{
		"password": password, "method": "totp",
	})
	if rec.Code != http.StatusOK || body["method"] != "totp" {
		t.Fatalf("enable expected 200 method=totp, got %d %v", rec.Code, body)
	}
	totpURI, _ := body["totpURI"].(string)
	rawBackupAny, _ := body["backupCodes"].([]any)
	if totpURI == "" || len(rawBackupAny) != 10 {
		t.Fatalf("expected totpURI and 10 backup codes, got uri=%q count=%d", totpURI, len(rawBackupAny))
	}
	firstBackup := rawBackupAny[0].(string)

	// Extract raw secret from otpauth URI (unpadded base32 -> UTF-8 bytes)
	u, err := url.Parse(totpURI)
	if err != nil {
		t.Fatalf("parse totpURI: %v", err)
	}
	b32Sec := u.Query().Get("secret")
	// Decode base32 matching Better Auth's raw UTF-8 secret
	rawSecret := decodeBase32NoPad(t, b32Sec)

	// Confirm enrolment via verify-totp
	rec, _ = env.doJSON(jar, http.MethodPost, "/api/auth/two-factor/verify-totp", map[string]any{
		"code": blakcrypto.GenerateTOTP(rawSecret, time.Now().UTC()),
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("confirm verify-totp expected 200, got %d %s", rec.Code, rec.Body.String())
	}

	var enabled bool
	if err := env.pool.QueryRow(context.Background(), `SELECT two_factor_enabled FROM users WHERE id = $1`, uid).Scan(&enabled); err != nil || !enabled {
		t.Fatalf("expected users.two_factor_enabled = true, got %v err=%v", enabled, err)
	}

	// Sign out, then sign in -> must return twoFactorRedirect without creating a session!
	env.doJSON(jar, http.MethodPost, "/api/auth/sign-out", map[string]any{})
	rec, body = env.doJSON(jar, http.MethodPost, "/api/auth/sign-in/email", map[string]any{
		"email": email, "password": password,
	})
	if rec.Code != http.StatusOK || body["twoFactorRedirect"] != true || body["token"] != nil {
		t.Fatalf("expected twoFactorRedirect without token, got %d %v", rec.Code, body)
	}
	var sessCount int
	_ = env.pool.QueryRow(context.Background(), `SELECT COUNT(*) FROM sessions WHERE user_id = $1`, uid).Scan(&sessCount)
	if sessCount != 0 {
		t.Fatalf("expected 0 sessions during 2FA challenge, got %d", sessCount)
	}

	// Complete challenge with TOTP
	rec, body = env.doJSON(jar, http.MethodPost, "/api/auth/two-factor/verify-totp", map[string]any{
		"code": blakcrypto.GenerateTOTP(rawSecret, time.Now().UTC()),
	})
	if rec.Code != http.StatusOK || body["token"] == nil {
		t.Fatalf("challenge verify-totp expected 200 with token, got %d %v", rec.Code, body)
	}

	// Sign out and verify backup code (single-use)
	env.doJSON(jar, http.MethodPost, "/api/auth/sign-out", map[string]any{})
	env.doJSON(jar, http.MethodPost, "/api/auth/sign-in/email", map[string]any{"email": email, "password": password})
	rec, body = env.doJSON(jar, http.MethodPost, "/api/auth/two-factor/verify-backup-code", map[string]any{"code": firstBackup})
	if rec.Code != http.StatusOK || body["token"] == nil {
		t.Fatalf("verify-backup-code expected 200 with token, got %d %v", rec.Code, body)
	}

	// Replay same backup code must fail with 401
	env.doJSON(jar, http.MethodPost, "/api/auth/sign-out", map[string]any{})
	env.doJSON(jar, http.MethodPost, "/api/auth/sign-in/email", map[string]any{"email": email, "password": password})
	rec, _ = env.doJSON(jar, http.MethodPost, "/api/auth/two-factor/verify-backup-code", map[string]any{"code": firstBackup})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("replayed backup code expected 401, got %d", rec.Code)
	}

	// Trigger lockout after 10 total failed attempts (1 already happened above -> 9 more)
	for i := 0; i < 9; i++ {
		rec, _ = env.doJSON(jar, http.MethodPost, "/api/auth/two-factor/verify-totp", map[string]any{"code": "000000"})
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("wrong totp #%d expected 401, got %d", i+2, rec.Code)
		}
	}
	// Now even a VALID TOTP code must be rejected with 429 ACCOUNT_TEMPORARILY_LOCKED
	rec, body = env.doJSON(jar, http.MethodPost, "/api/auth/two-factor/verify-totp", map[string]any{
		"code": blakcrypto.GenerateTOTP(rawSecret, time.Now().UTC()),
	})
	if rec.Code != http.StatusTooManyRequests || body["code"] != "ACCOUNT_TEMPORARILY_LOCKED" {
		t.Fatalf("locked account expected 429 ACCOUNT_TEMPORARILY_LOCKED, got %d %v", rec.Code, body)
	}
}

func TestAuthStepUpAndPasskeyListAndPrepareComplete(t *testing.T) {
	env := setupAuthIntegration(t)
	ctx := context.Background()
	email := "stepup-" + db.NewUUIDv7()[:8] + "@example.test"
	password := "step-up-password-2026"
	uid := env.seedUser(email, password, true)

	// Seed an active org for active_organisation_id preservation test
	orgID := db.NewUUIDv7()
	slug := "stepup-org-" + db.NewUUIDv7()[:8]
	_, err := env.pool.Exec(ctx, `
		INSERT INTO organisations (id, legal_name, slug, status, region, created_at, updated_at)
		VALUES ($1, 'StepUp Org', $2, 'active', 'ap-southeast-2', now(), now())
	`, orgID, slug)
	if err != nil {
		t.Fatalf("insert org: %v", err)
	}
	t.Cleanup(func() {
		_, _ = env.pool.Exec(context.Background(), `DELETE FROM organisations WHERE id = $1`, orgID)
	})

	// Sign in and attach active_organisation_id
	jar := newCookieJar()
	rec, _ := env.doJSON(jar, http.MethodPost, "/api/auth/sign-in/email", map[string]any{"email": email, "password": password})
	if rec.Code != http.StatusOK {
		t.Fatalf("sign-in failed: %d", rec.Code)
	}
	var oldSessID string
	_ = env.pool.QueryRow(ctx, `SELECT id FROM sessions WHERE user_id = $1 LIMIT 1`, uid).Scan(&oldSessID)
	_, _ = env.pool.Exec(ctx, `UPDATE sessions SET active_organisation_id = $1 WHERE id = $2`, orgID, oldSessID)

	// Insert a passkey for user WITHOUT verified TOTP -> password-only step-up MUST return 401 PASSKEY_REQUIRED!
	pkID := db.NewUUIDv7()
	_, err = env.pool.Exec(ctx, `
		INSERT INTO passkeys (id, name, user_id, credential_id, public_key, counter, backed_up, created_at, updated_at)
		VALUES ($1, 'Work Laptop', $2, $3, 'cHVibGljLWtleQ==', 0, false, now(), now())
	`, pkID, uid, "cred-"+pkID[:8])
	if err != nil {
		t.Fatalf("insert passkey: %v", err)
	}

	// Verify list-user-passkeys returns JSON array including name, id, credentialID, createdAt
	rec, _ = env.doJSON(jar, http.MethodGet, "/api/auth/passkey/list-user-passkeys", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list-user-passkeys expected 200, got %d", rec.Code)
	}
	var pkList []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &pkList); err != nil || len(pkList) != 1 || pkList[0]["name"] != "Work Laptop" || pkList[0]["credentialID"] == nil {
		t.Fatalf("unexpected passkey list: %s", rec.Body.String())
	}

	// Generate passkey options endpoints return valid WebAuthn JSON
	rec, body := env.doJSON(jar, http.MethodGet, "/api/auth/passkey/generate-register-options", nil)
	if rec.Code != http.StatusOK || body["challenge"] == nil {
		t.Fatalf("generate-register-options expected 200 with challenge, got %d %v", rec.Code, body)
	}
	rec, body = env.doJSON(nil, http.MethodGet, "/api/auth/passkey/generate-authenticate-options", nil)
	if rec.Code != http.StatusOK || body["challenge"] == nil {
		t.Fatalf("generate-authenticate-options expected 200 with challenge, got %d %v", rec.Code, body)
	}

	// Password-only step-up while passkey-enrolled without TOTP -> 401 PASSKEY_REQUIRED
	rec, body = env.doJSON(jar, http.MethodPost, "/api/auth/step-up", map[string]any{"password": password})
	if rec.Code != http.StatusUnauthorized || body["code"] != "PASSKEY_REQUIRED" {
		t.Fatalf("expected 401 PASSKEY_REQUIRED, got %d %v", rec.Code, body)
	}

	// Delete passkey, then password-only step-up succeeds & rotates session preserving active_organisation_id
	rec, _ = env.doJSON(jar, http.MethodPost, "/api/auth/passkey/delete-passkey", map[string]any{"id": pkID})
	if rec.Code != http.StatusOK {
		t.Fatalf("delete-passkey expected 200, got %d", rec.Code)
	}
	rec, body = env.doJSON(jar, http.MethodPost, "/api/auth/step-up", map[string]any{"password": password})
	if rec.Code != http.StatusOK || body["ok"] != true {
		t.Fatalf("step-up expected 200 ok=true, got %d %v", rec.Code, body)
	}

	// Old session deleted, new session preserves active_organisation_id
	if exists, _ := env.h.sessionExists(ctx, oldSessID); exists {
		t.Fatal("expected old session to be deleted after step-up")
	}
	var newSessID string
	var preservedOrg *string
	if err := env.pool.QueryRow(ctx, `SELECT id, active_organisation_id FROM sessions WHERE user_id = $1 LIMIT 1`, uid).Scan(&newSessID, &preservedOrg); err != nil {
		t.Fatalf("query new session: %v", err)
	}
	if preservedOrg == nil || *preservedOrg != orgID {
		t.Fatalf("expected active_organisation_id=%s to be preserved, got %v", orgID, preservedOrg)
	}

	// Prepare + complete passkey step-up flow
	rec, _ = env.doJSON(jar, http.MethodPost, "/api/session/step-up/prepare", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("step-up prepare expected 200, got %d", rec.Code)
	}
	// Completing with the SAME session must fail with 401 REAUTH_FAILED
	sameJar := newCookieJar()
	for k, v := range jar.cookies {
		sameJar.cookies[k] = v
	}
	rec, body = env.doJSON(sameJar, http.MethodPost, "/api/session/step-up/complete", nil)
	if rec.Code != http.StatusUnauthorized || body["code"] != "REAUTH_FAILED" {
		t.Fatalf("complete with same session expected 401 REAUTH_FAILED, got %d %v", rec.Code, body)
	}

	// Simulate fresh passkey session (active_organisation_id = NULL) completing prepared context
	freshSess, err := env.h.createSession(ctx, env.pool, uid, nil, nil)
	if err != nil {
		t.Fatalf("createSession: %v", err)
	}
	jar.cookies["blakpath.session_token"] = &http.Cookie{
		Name:  "blakpath.session_token",
		Value: middleware.SignSessionToken(freshSess.Token, env.cfg.BetterAuthSecret),
	}
	rec, body = env.doJSON(jar, http.MethodPost, "/api/session/step-up/complete", nil)
	if rec.Code != http.StatusOK || body["ok"] != true {
		t.Fatalf("step-up complete expected 200 ok=true, got %d %v", rec.Code, body)
	}
	// Verify active_organisation_id copied & old session deleted
	var copiedOrg *string
	_ = env.pool.QueryRow(ctx, `SELECT active_organisation_id FROM sessions WHERE id = $1`, freshSess.ID).Scan(&copiedOrg)
	if copiedOrg == nil || *copiedOrg != orgID {
		t.Fatalf("expected copied active_organisation_id=%s, got %v", orgID, copiedOrg)
	}
	if exists, _ := env.h.sessionExists(ctx, newSessID); exists {
		t.Fatal("expected prepared session to be deleted upon complete")
	}
}

func TestAuthSSOEntraFullOIDCFlow(t *testing.T) {
	env := setupAuthIntegration(t)
	ctx := context.Background()

	// Spin up loopback mock Entra OIDC IdP
	privKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	kid := "mock-sso-key"
	var (
		mu         sync.Mutex
		grants     = make(map[string]struct{ challenge, nonce, redirectURI, email string })
		forgeNonce bool
		omitMFA    bool
	)
	signIDToken := func(claims map[string]any) string {
		hBytes, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": kid, "typ": "JWT"})
		pBytes, _ := json.Marshal(claims)
		signingInput := base64.RawURLEncoding.EncodeToString(hBytes) + "." + base64.RawURLEncoding.EncodeToString(pBytes)
		digest := sha256.Sum256([]byte(signingInput))
		sig, err := rsa.SignPKCS1v15(rand.Reader, privKey, crypto.SHA256, digest[:])
		if err != nil {
			t.Fatalf("SignPKCS1v15: %v", err)
		}
		return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
	}

	var idpURL string
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		issuer := idpURL + "/e2e-tenant/v2.0"
		switch r.URL.Path {
		case "/e2e-tenant/v2.0/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]string{
				"issuer":                 issuer,
				"authorization_endpoint": idpURL + "/authorize",
				"token_endpoint":         idpURL + "/token",
				"jwks_uri":               idpURL + "/keys",
			})
		case "/keys":
			eBuf := big.NewInt(int64(privKey.PublicKey.E)).Bytes()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"keys": []map[string]string{{
					"kty": "RSA",
					"kid": kid,
					"n":   base64.RawURLEncoding.EncodeToString(privKey.PublicKey.N.Bytes()),
					"e":   base64.RawURLEncoding.EncodeToString(eBuf),
				}},
			})
		case "/authorize":
			q := r.URL.Query()
			if q.Get("code_challenge_method") != "S256" || q.Get("nonce") == "" || q.Get("state") == "" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			code := db.NewUUIDv7()
			mu.Lock()
			grants[code] = struct{ challenge, nonce, redirectURI, email string }{
				challenge:   q.Get("code_challenge"),
				nonce:       q.Get("nonce"),
				redirectURI: q.Get("redirect_uri"),
				email:       q.Get("login_hint"),
			}
			mu.Unlock()
			back, _ := url.Parse(q.Get("redirect_uri"))
			bq := back.Query()
			bq.Set("code", code)
			bq.Set("state", q.Get("state"))
			back.RawQuery = bq.Encode()
			http.Redirect(w, r, back.String(), http.StatusFound)
		case "/token":
			_ = r.ParseForm()
			code := r.FormValue("code")
			mu.Lock()
			g, ok := grants[code]
			delete(grants, code)
			fn := forgeNonce
			om := omitMFA
			mu.Unlock()
			cvSum := sha256.Sum256([]byte(r.FormValue("code_verifier")))
			challenge := base64.RawURLEncoding.EncodeToString(cvSum[:])
			if !ok || r.FormValue("client_id") != env.cfg.SSOEntraClientID ||
				r.FormValue("client_secret") != env.cfg.SSOEntraClientSecret ||
				r.FormValue("redirect_uri") != g.redirectURI ||
				challenge != g.challenge {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			nowSec := time.Now().Unix()
			nonce := g.nonce
			if fn {
				nonce = "forged-nonce"
			}
			amr := []string{"pwd", "mfa"}
			if om {
				amr = []string{"pwd"}
			}
			_ = json.NewEncoder(w).Encode(map[string]string{
				"id_token": signIDToken(map[string]any{
					"iss":                issuer,
					"aud":                env.cfg.SSOEntraClientID,
					"sub":                "entra-sub-" + g.email,
					"preferred_username": g.email,
					"amr":                amr,
					"name":               "SSO Staff",
					"nonce":              nonce,
					"iat":                nowSec,
					"exp":                nowSec + 600,
				}),
				"access_token": "never-persisted-token",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer idp.Close()
	idpURL = idp.URL

	// Seed org, verified domain, SSO binding (initially disabled), user, active membership.
	orgID := db.NewUUIDv7()
	domain := "sso-" + db.NewUUIDv7()[:8] + ".blakpath.test"
	ssoEmail := "staff@" + domain
	userID := env.seedUser(ssoEmail, "ignored-password-1234", true)
	bindingID := db.NewUUIDv7()
	_, err = env.pool.Exec(ctx, `
		INSERT INTO organisations (id, legal_name, slug, status, region, created_at, updated_at)
		VALUES ($1, 'SSO Org', $2, 'active', 'ap-southeast-2', now(), now())
	`, orgID, "sso-org-"+orgID[:8])
	if err != nil {
		t.Fatalf("insert org: %v", err)
	}
	t.Cleanup(func() {
		_, _ = env.pool.Exec(context.Background(), `DELETE FROM organisations WHERE id = $1`, orgID)
	})
	_, _ = env.pool.Exec(ctx, `
		INSERT INTO organisation_domains (id, organisation_id, domain, verified, created_at, updated_at)
		VALUES ($1, $2, $3, true, now(), now())
	`, db.NewUUIDv7(), orgID, domain)
	_, _ = env.pool.Exec(ctx, `
		INSERT INTO organisation_sso_providers (id, organisation_id, provider_key, issuer, client_id, domain, enabled, created_at, updated_at)
		VALUES ($1, $2, 'entra', $3, $4, $5, false, now(), now())
	`, bindingID, orgID, idpURL+"/e2e-tenant/v2.0", env.cfg.SSOEntraClientID, domain)
	_, _ = env.pool.Exec(ctx, `
		INSERT INTO memberships (id, organisation_id, user_id, status, created_at, updated_at)
		VALUES ($1, $2, $3, 'active', now(), now())
	`, db.NewUUIDv7(), orgID, userID)

	countAudit := func(result, reason string) int {
		var n int
		_ = env.pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM audit_events
			WHERE organisation_id = $1 AND action = 'auth.sign_in' AND result = $2 AND reason = $3
		`, orgID, result, reason).Scan(&n)
		return n
	}

	// 1. Disabled binding -> 403 SSO_UNAVAILABLE + audited sso.binding_disabled:entra
	rec, body := env.doJSON(nil, http.MethodPost, "/api/auth/sso/sign-in", map[string]string{"email": ssoEmail})
	if rec.Code != http.StatusForbidden || body["code"] != "SSO_UNAVAILABLE" {
		t.Fatalf("disabled binding expected 403 SSO_UNAVAILABLE, got %d %v", rec.Code, body)
	}
	if countAudit("denied", "sso.binding_disabled:entra") != 1 {
		t.Fatal("expected sso.binding_disabled:entra audit")
	}

	// Enable binding
	_, _ = env.pool.Exec(ctx, `UPDATE organisation_sso_providers SET enabled = true WHERE id = $1`, bindingID)

	runFlow := func() (*httptest.ResponseRecorder, *cookieJar) {
		jar := newCookieJar()
		rec, body := env.doJSON(jar, http.MethodPost, "/api/auth/sso/sign-in", map[string]string{"email": ssoEmail})
		if rec.Code != http.StatusOK || body["url"] == nil {
			t.Fatalf("sso sign-in expected 200 url, got %d %v", rec.Code, body)
		}
		// Follow IdP /authorize without following redirect back
		client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		idpResp, err := client.Get(body["url"].(string))
		if err != nil {
			t.Fatalf("hit mock IdP authorize: %v", err)
		}
		_ = idpResp.Body.Close()
		cbURL, _ := url.Parse(idpResp.Header.Get("Location"))
		rec, _ = env.doJSON(jar, http.MethodGet, cbURL.Path+"?"+cbURL.RawQuery, nil)
		return rec, jar
	}

	// 2. Full valid SSO sign-in -> 302 /dashboard, active_organisation_id set, NULL IdP tokens, flow cookie cleared
	cbRec, jar := runFlow()
	if cbRec.Code != http.StatusFound || cbRec.Header().Get("Location") != "http://localhost:3000/dashboard" {
		t.Fatalf("expected 302 /dashboard, got %d loc=%q", cbRec.Code, cbRec.Header().Get("Location"))
	}
	if _, stillHasFlow := jar.cookies["blakpath.sso_flow"]; stillHasFlow {
		t.Fatal("expected sso_flow cookie to be cleared")
	}
	if countAudit("success", "sso.sign_in:entra") != 1 {
		t.Fatal("expected sso.sign_in:entra audit")
	}
	var linkedCount int
	_ = env.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM accounts
		WHERE user_id = $1 AND provider_id = $2
		  AND access_token IS NULL AND id_token IS NULL AND refresh_token IS NULL
	`, userID, "sso:"+bindingID).Scan(&linkedCount)
	if linkedCount != 1 {
		t.Fatalf("expected 1 linked SSO account with NULL tokens, got %d", linkedCount)
	}
	var activeOrg *string
	_ = env.pool.QueryRow(ctx, `
		SELECT active_organisation_id FROM sessions WHERE user_id = $1 ORDER BY created_at DESC LIMIT 1
	`, userID).Scan(&activeOrg)
	if activeOrg == nil || *activeOrg != orgID {
		t.Fatalf("expected session active_organisation_id=%s, got %v", orgID, activeOrg)
	}

	// 3. Forged nonce -> 302 /sign-in?error=sso + audited sso.verification_failed:entra
	mu.Lock()
	forgeNonce = true
	mu.Unlock()
	cbRec, _ = runFlow()
	mu.Lock()
	forgeNonce = false
	mu.Unlock()
	if cbRec.Code != http.StatusFound || cbRec.Header().Get("Location") != "http://localhost:3000/sign-in?error=sso" {
		t.Fatalf("forged nonce expected 302 /sign-in?error=sso, got %d loc=%q", cbRec.Code, cbRec.Header().Get("Location"))
	}
	if countAudit("denied", "sso.verification_failed:entra") != 1 {
		t.Fatal("expected sso.verification_failed:entra audit")
	}

	// 4. Missing MFA in amr -> 302 /sign-in?error=sso + audited sso.mfa_required:entra
	mu.Lock()
	omitMFA = true
	mu.Unlock()
	cbRec, _ = runFlow()
	mu.Lock()
	omitMFA = false
	mu.Unlock()
	if cbRec.Code != http.StatusFound || cbRec.Header().Get("Location") != "http://localhost:3000/sign-in?error=sso" {
		t.Fatalf("missing MFA expected 302 /sign-in?error=sso, got %d loc=%q", cbRec.Code, cbRec.Header().Get("Location"))
	}
	if countAudit("denied", "sso.mfa_required:entra") != 1 {
		t.Fatal("expected sso.mfa_required:entra audit")
	}

	// 5. Callback without flow cookie -> 302 /sign-in?error=sso
	cbRec, _ = env.doJSON(nil, http.MethodGet, "/api/auth/sso/callback?code=stolen&state=stolen", nil)
	if cbRec.Code != http.StatusFound || cbRec.Header().Get("Location") != "http://localhost:3000/sign-in?error=sso" {
		t.Fatalf("missing cookie expected 302 /sign-in?error=sso, got %d loc=%q", cbRec.Code, cbRec.Header().Get("Location"))
	}
}

func decodeBase32NoPad(t *testing.T, s string) string {
	t.Helper()
	const alpha = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"
	clean := strings.ToUpper(strings.TrimRight(s, "="))
	var out []byte
	var buf, bits uint32
	for i := 0; i < len(clean); i++ {
		idx := strings.IndexByte(alpha, clean[i])
		if idx < 0 {
			t.Fatalf("bad base32 char %c", clean[i])
		}
		buf = (buf << 5) | uint32(idx)
		bits += 5
		if bits >= 8 {
			bits -= 8
			out = append(out, byte((buf>>bits)&0xff))
		}
	}
	return string(out)
}
