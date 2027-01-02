package middleware

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jusso-dev/BlakPath/backend/internal/config"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
)

func TestBetterAuthSessionCookieVerification(t *testing.T) {
	secret := strings.Repeat("x", 32)
	token := "tok_01900000-0000-7000-8000-000000000001"

	// Exact Better Auth format: encodeURIComponent(token + "." + base64(HMAC_SHA256(secret, token)))
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(token))
	rawSig := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	if len(rawSig) != 44 || !strings.HasSuffix(rawSig, "=") {
		t.Fatalf("unexpected signature shape: %q", rawSig)
	}

	// Both percent-encoded (as Better Call sends) and raw cookie values must verify.
	encoded := SignSessionToken(token, secret)
	if got, ok := VerifySessionCookie(encoded, secret); !ok || got != token {
		t.Fatalf("VerifySessionCookie(encoded) = (%q, %v), want (%q, true)", got, ok, token)
	}
	raw := token + "." + rawSig
	if got, ok := VerifySessionCookie(raw, secret); !ok || got != token {
		t.Fatalf("VerifySessionCookie(raw) = (%q, %v), want (%q, true)", got, ok, token)
	}
	// Verify literal '+' preserved even when encoded with %2B / %2F / %3D.
	jsEncoded := strings.NewReplacer("+", "%2B", "/", "%2F", "=", "%3D").Replace(raw)
	if got, ok := VerifySessionCookie(jsEncoded, secret); !ok || got != token {
		t.Fatalf("VerifySessionCookie(jsEncoded) = (%q, %v)", got, ok)
	}

	// Wrong secret or tampered token fails.
	if _, ok := VerifySessionCookie(encoded, strings.Repeat("y", 32)); ok {
		t.Fatal("wrong secret verified")
	}
	if _, ok := VerifySessionCookie(url.QueryEscape("other."+rawSig), secret); ok {
		t.Fatal("tampered token verified")
	}
	if _, ok := VerifySessionCookie("no-dot-value", secret); ok {
		t.Fatal("malformed cookie verified")
	}

	if SessionCookieName(&config.Config{NodeEnv: "development"}) != SessionCookieDev {
		t.Fatal("wrong dev cookie name")
	}
	if SessionCookieName(&config.Config{NodeEnv: "production"}) != SessionCookieProd {
		t.Fatal("wrong prod cookie name")
	}
}

func TestStaffSessionStepUpAndMFAPolicies(t *testing.T) {
	base := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)

	// Idle clamping: <30m -> 30m, >60m -> 60m, nil -> 45m.
	low, high := 100, 99999
	if got := ResolveStaffIdleTimeoutSeconds(nil); got != StaffIdleTimeoutDefaultSeconds {
		t.Errorf("nil idle = %d", got)
	}
	if got := ResolveStaffIdleTimeoutSeconds(&low); got != StaffIdleTimeoutMinSeconds {
		t.Errorf("low idle = %d", got)
	}
	if got := ResolveStaffIdleTimeoutSeconds(&high); got != StaffIdleTimeoutMaxSeconds {
		t.Errorf("high idle = %d", got)
	}

	// Exactly at 45m idle is still valid; 45m+1s is expired.
	dec := EvaluateStaffSession(base, base, base.Add(45*time.Minute), 45*60)
	if dec.Expired || !dec.Touch {
		t.Errorf("at exact idle boundary: %+v", dec)
	}
	dec = EvaluateStaffSession(base, base, base.Add(45*time.Minute+time.Second), 45*60)
	if !dec.Expired || dec.Reason != "idle" {
		t.Errorf("past idle boundary: %+v", dec)
	}

	// Past 12h absolute cap expires even with recent activity.
	dec = EvaluateStaffSession(base, base.Add(12*time.Hour), base.Add(12*time.Hour+time.Second), 45*60)
	if !dec.Expired || dec.Reason != "absolute" {
		t.Errorf("past 12h absolute cap: %+v", dec)
	}

	// Activity < 60s old does not touch.
	dec = EvaluateStaffSession(base, base, base.Add(30*time.Second), 45*60)
	if dec.Expired || dec.Touch {
		t.Errorf("recent activity should not touch: %+v", dec)
	}

	// Step-up freshness: exactly at window is fresh, 1s past is stale.
	if IsAuthenticationStale(base, StepUpWindows.Privileged, base.Add(5*time.Minute)) {
		t.Error("exact step-up window should be fresh")
	}
	if !IsAuthenticationStale(base, StepUpWindows.Privileged, base.Add(5*time.Minute+time.Second)) {
		t.Error("past step-up window should be stale")
	}
	if StepUpWindows.Privileged != 300 || StepUpWindows.SensitiveAction != 600 || StepUpWindows.Destructive != 900 {
		t.Fatalf("unexpected StepUpWindows: %+v", StepUpWindows)
	}

	// Staff MFA applicability.
	if StaffMFAApplies([]string{"applicant"}) {
		t.Error("applicant-only should not require staff MFA")
	}
	if StaffMFAApplies([]string{"applicant-representative"}) {
		t.Error("applicant-representative-only should not require staff MFA")
	}
	if !StaffMFAApplies(nil) || !StaffMFAApplies([]string{"case-officer"}) || !StaffMFAApplies([]string{"applicant", "committee-member"}) {
		t.Error("staff/empty roles must require staff MFA")
	}
}

func TestAuthenticatorPostgresIntegration(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://blakpath:blakpath@localhost:5432/blakpath_test"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	cfg := &config.Config{
		NodeEnv:          "test",
		DatabaseURL:      dsn,
		DatabasePoolMax:  5,
		BetterAuthSecret: strings.Repeat("z", 32),
	}
	pool, err := db.NewPool(ctx, cfg, db.RoleWeb)
	if err != nil {
		t.Skipf("Postgres not available at %s: %v", dsn, err)
	}
	defer pool.Close()

	var hasSchema bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('public.sessions') IS NOT NULL AND to_regclass('public.memberships') IS NOT NULL`).Scan(&hasSchema); err != nil || !hasSchema {
		t.Skipf("auth/membership tables not present in test database")
	}

	// Insert isolated test fixtures and clean them up afterward.
	userID := db.NewUUIDv7()
	orgID := db.NewUUIDv7()
	roleID := db.NewUUIDv7()
	membershipID := db.NewUUIDv7()
	sessionID := db.NewUUIDv7()
	sessionToken := "tok_" + db.NewUUIDv7()
	permKey := "test:auth_mw_" + db.NewUUIDv7()[:8]
	slug := "test-org-" + db.NewUUIDv7()[:8]
	email := "auth-test-" + db.NewUUIDv7()[:8] + "@example.test"

	now := time.Now().UTC().Truncate(time.Second)
	oldAuth := now.Add(-20 * time.Minute)

	_, err = pool.Exec(ctx,
		`INSERT INTO users (id, name, email, email_verified, is_platform_operator, two_factor_enabled)
		 VALUES ($1, 'Auth Test User', $2, true, true, false)`,
		userID, email,
	)
	if err != nil {
		t.Fatalf("insert user: %v", err)
	}
	defer func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM memberships WHERE id = $1`, membershipID)
		_, _ = pool.Exec(bg, `DELETE FROM roles WHERE id = $1`, roleID)
		_, _ = pool.Exec(bg, `DELETE FROM permissions WHERE key = $1`, permKey)
		_, _ = pool.Exec(bg, `DELETE FROM sessions WHERE id = $1`, sessionID)
		_, _ = pool.Exec(bg, `DELETE FROM organisations WHERE id = $1`, orgID)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = $1`, userID)
	}()

	_, err = pool.Exec(ctx,
		`INSERT INTO organisations (id, legal_name, slug, status)
		 VALUES ($1, 'Test Org', $2, 'active')`,
		orgID, slug,
	)
	if err != nil {
		t.Fatalf("insert organisation: %v", err)
	}
	_, err = pool.Exec(ctx,
		`INSERT INTO permissions (key, description, category) VALUES ($1, 'Test perm', 'test')`,
		permKey,
	)
	if err != nil {
		t.Fatalf("insert permission: %v", err)
	}
	_, err = pool.Exec(ctx,
		`INSERT INTO roles (id, organisation_id, slug, name, is_system)
		 VALUES ($1, $2, 'org-admin', 'Org Admin', false)`,
		roleID, orgID,
	)
	if err != nil {
		t.Fatalf("insert role: %v", err)
	}
	_, err = pool.Exec(ctx,
		`INSERT INTO role_permissions (id, role_id, permission_key) VALUES ($1, $2, $3)`,
		db.NewUUIDv7(), roleID, permKey,
	)
	if err != nil {
		t.Fatalf("insert role_permission: %v", err)
	}
	_, err = pool.Exec(ctx,
		`INSERT INTO memberships (id, organisation_id, user_id, status) VALUES ($1, $2, $3, 'active')`,
		membershipID, orgID, userID,
	)
	if err != nil {
		t.Fatalf("insert membership: %v", err)
	}
	_, err = pool.Exec(ctx,
		`INSERT INTO membership_roles (id, membership_id, role_id) VALUES ($1, $2, $3)`,
		db.NewUUIDv7(), membershipID, roleID,
	)
	if err != nil {
		t.Fatalf("insert membership_role: %v", err)
	}
	_, err = pool.Exec(ctx,
		`INSERT INTO sessions (id, token, user_id, expires_at, active_organisation_id, last_authenticated_at, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $7)`,
		sessionID, sessionToken, userID, now.Add(2*time.Hour), orgID, oldAuth, now,
	)
	if err != nil {
		t.Fatalf("insert session: %v", err)
	}

	auth := NewAuthenticator(pool, cfg)
	signed := SignSessionToken(sessionToken, cfg.BetterAuthSecret)
	newReq := func() *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/api/applications", nil)
		r.AddCookie(&http.Cookie{Name: SessionCookieDev, Value: signed})
		return r
	}

	// 1. RequireTenant loads active membership, roles, and permissions.
	var gotTC *db.TenantContext
	rec := httptest.NewRecorder()
	auth.RequireTenant(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tc, _ := db.GetTenantContext(r.Context())
		gotTC = tc
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rec, newReq())
	if rec.Code != http.StatusOK || gotTC == nil {
		t.Fatalf("RequireTenant failed: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if gotTC.OrganisationID != orgID || gotTC.MembershipID != membershipID || !gotTC.HasPermission(permKey) {
		t.Fatalf("unexpected TenantContext: %+v", gotTC)
	}

	// 2. RequireStaffMFA blocks because user has no passkey or verified TOTP yet.
	rec = httptest.NewRecorder()
	auth.RequireTenant(auth.RequireStaffMFA(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))).ServeHTTP(rec, newReq())
	if rec.Code != http.StatusForbidden {
		t.Fatalf("RequireStaffMFA without MFA got %d, want 403", rec.Code)
	}
	var mfaEnv ErrorEnvelope
	_ = json.Unmarshal(rec.Body.Bytes(), &mfaEnv)
	if mfaEnv.Code != "STAFF_MFA_REQUIRED" {
		t.Fatalf("expected STAFF_MFA_REQUIRED, got %+v", mfaEnv)
	}

	// 3. RequireRecentAuth blocks stale session (20m > 5m privileged window) with 401 STEP_UP_REQUIRED.
	rec = httptest.NewRecorder()
	auth.RequireRecentAuth(StepUpWindows.Privileged)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rec, newReq())
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("RequireRecentAuth stale got %d, want 401", rec.Code)
	}
	var stepEnv ErrorEnvelope
	_ = json.Unmarshal(rec.Body.Bytes(), &stepEnv)
	if stepEnv.Code != "STEP_UP_REQUIRED" {
		t.Fatalf("expected STEP_UP_REQUIRED, got %+v", stepEnv)
	}

	// 4. Add verified TOTP and fresh last_authenticated_at -> RequirePlatformOperator succeeds!
	_, err = pool.Exec(ctx,
		`INSERT INTO two_factors (id, user_id, secret, backup_codes, verified)
		 VALUES ($1, $2, 'enc-secret', 'enc-codes', true)`,
		db.NewUUIDv7(), userID,
	)
	if err != nil {
		t.Fatalf("insert two_factor: %v", err)
	}
	_, err = pool.Exec(ctx,
		`UPDATE sessions SET last_authenticated_at = $1 WHERE id = $2`,
		now, sessionID,
	)
	if err != nil {
		t.Fatalf("refresh last_authenticated_at: %v", err)
	}

	rec = httptest.NewRecorder()
	auth.RequirePlatformOperator(StepUpWindows.Privileged)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rec, newReq())
	if rec.Code != http.StatusOK {
		t.Fatalf("RequirePlatformOperator with fresh auth + MFA got %d: %s", rec.Code, rec.Body.String())
	}

	// 5. Missing cookie -> 401 UNAUTHORIZED.
	rec = httptest.NewRecorder()
	auth.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/applications", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing cookie got %d, want 401", rec.Code)
	}
}
