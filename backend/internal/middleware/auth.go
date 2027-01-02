package middleware

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jusso-dev/BlakPath/backend/internal/config"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
)

// Session cookie names matching src/lib/auth/index.ts.
const (
	SessionCookieDev  = "blakpath.session_token"
	SessionCookieProd = "__Host-blakpath.session_token"
)

// Staff session lifetime constants matching src/lib/auth/staff-session-policy.ts.
const (
	StaffSessionAbsoluteSeconds    = 12 * 60 * 60
	StaffIdleTimeoutMinSeconds     = 30 * 60
	StaffIdleTimeoutMaxSeconds     = 60 * 60
	StaffIdleTimeoutDefaultSeconds = 45 * 60
	StaffActivityTouchSeconds      = 60
)

// StepUpWindows defines recent-authentication age limits in seconds matching
// STEP_UP_WINDOWS in src/lib/auth/step-up-policy.ts.
var StepUpWindows = struct {
	Privileged      int
	SensitiveAction int
	Destructive     int
}{
	Privileged:      5 * 60,
	SensitiveAction: 10 * 60,
	Destructive:     15 * 60,
}

var applicantRoleSlugs = map[string]struct{}{
	"applicant":                {},
	"applicant-representative": {},
}

var operationalOrgStatuses = map[string]struct{}{
	"draft":      {},
	"onboarding": {},
	"active":     {},
}

// AuthUser represents the authenticated human account loaded from `users`.
type AuthUser struct {
	ID                 string
	Name               string
	Email              string
	EmailVerified      bool
	Image              *string
	IsPlatformOperator bool
	TwoFactorEnabled   bool
}

// AuthSession represents a verified session row joined with its user.
type AuthSession struct {
	ID                   string
	Token                string
	UserID               string
	ExpiresAt            time.Time
	CreatedAt            time.Time
	UpdatedAt            time.Time
	IPAddress            *string
	UserAgent            *string
	ActiveOrganisationID *string
	LastAuthenticatedAt  *time.Time
	User                 AuthUser
}

type authSessionKey struct{}

// WithAuthSession attaches session to ctx.
func WithAuthSession(ctx context.Context, session *AuthSession) context.Context {
	return context.WithValue(ctx, authSessionKey{}, session)
}

// GetAuthSession extracts the verified AuthSession from ctx, if present.
func GetAuthSession(ctx context.Context) (*AuthSession, bool) {
	if ctx == nil {
		return nil, false
	}
	sess, ok := ctx.Value(authSessionKey{}).(*AuthSession)
	if !ok || sess == nil {
		return nil, false
	}
	return sess, true
}

// SessionCookieName returns the active session cookie name for cfg.
func SessionCookieName(cfg *config.Config) string {
	if cfg != nil && cfg.IsProduction() {
		return SessionCookieProd
	}
	return SessionCookieDev
}

// SignSessionToken signs a raw session token in Better Auth's exact format:
// encodeURIComponent(token + "." + base64(HMAC-SHA256(secret, token))).
func SignSessionToken(token, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(token))
	sig := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	return url.QueryEscape(token + "." + sig)
}

// VerifySessionCookie verifies a Better Auth signed session cookie value using
// constant-time HMAC-SHA256 verification and returns the raw session token.
func VerifySessionCookie(rawValue, secret string) (string, bool) {
	if rawValue == "" || secret == "" {
		return "", false
	}
	val := strings.TrimSpace(rawValue)
	if len(val) >= 2 && val[0] == '"' && val[len(val)-1] == '"' {
		val = val[1 : len(val)-1]
	}
	// Better Call encodes signed cookie values with JS encodeURIComponent,
	// which percent-encodes '+', '/', '='. PathUnescape decodes %XX without
	// mangling literal '+' characters.
	if decoded, err := url.PathUnescape(val); err == nil {
		val = decoded
	}

	dot := strings.LastIndexByte(val, '.')
	if dot < 1 {
		return "", false
	}
	token := val[:dot]
	sigB64 := val[dot+1:]
	// Standard base64 of a 32-byte SHA-256 HMAC is always 44 chars ending with '='.
	if len(sigB64) != 44 || !strings.HasSuffix(sigB64, "=") {
		return "", false
	}
	gotSig, err := base64.StdEncoding.DecodeString(sigB64)
	if err != nil || len(gotSig) != sha256.Size {
		return "", false
	}

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(token))
	expectedSig := mac.Sum(nil)
	if !hmac.Equal(gotSig, expectedSig) {
		return "", false
	}
	return token, true
}

// StaffSessionDecision is the pure result of evaluating staff session bounds.
type StaffSessionDecision struct {
	Expired   bool
	Reason    string // "", "absolute", or "idle"
	Touch     bool
	ExpiresAt time.Time
}

// ResolveStaffIdleTimeoutSeconds clamps a tenant idle timeout into [30m, 60m],
// defaulting to 45m when nil.
func ResolveStaffIdleTimeoutSeconds(value *int) int {
	if value == nil {
		return StaffIdleTimeoutDefaultSeconds
	}
	v := *value
	if v < StaffIdleTimeoutMinSeconds {
		return StaffIdleTimeoutMinSeconds
	}
	if v > StaffIdleTimeoutMaxSeconds {
		return StaffIdleTimeoutMaxSeconds
	}
	return v
}

// EvaluateStaffSession enforces the 12-hour absolute cap and tenant idle
// timeout (30-60 minutes, default 45). Exactly at the boundary is still valid;
// older than either bound is expired.
func EvaluateStaffSession(createdAt, lastActivityAt, now time.Time, idleTimeoutSeconds int) StaffSessionDecision {
	if createdAt.IsZero() || lastActivityAt.IsZero() || now.IsZero() {
		return StaffSessionDecision{Expired: true, Reason: "absolute"}
	}
	idle := ResolveStaffIdleTimeoutSeconds(&idleTimeoutSeconds)
	absLimit := time.Duration(StaffSessionAbsoluteSeconds) * time.Second
	idleLimit := time.Duration(idle) * time.Second

	if now.Sub(createdAt) > absLimit {
		return StaffSessionDecision{Expired: true, Reason: "absolute"}
	}
	if now.Sub(lastActivityAt) > idleLimit {
		return StaffSessionDecision{Expired: true, Reason: "idle"}
	}

	absEnd := createdAt.Add(absLimit)
	idleEnd := now.Add(idleLimit)
	expiresAt := absEnd
	if idleEnd.Before(expiresAt) {
		expiresAt = idleEnd
	}
	touch := now.Sub(lastActivityAt) >= time.Duration(StaffActivityTouchSeconds)*time.Second
	return StaffSessionDecision{
		Expired:   false,
		Touch:     touch,
		ExpiresAt: expiresAt,
	}
}

// IsAuthenticationStale reports whether authenticatedAt is zero or older than
// maxAgeSeconds relative to now. Exactly at maxAgeSeconds is still fresh.
func IsAuthenticationStale(authenticatedAt time.Time, maxAgeSeconds int, now time.Time) bool {
	if authenticatedAt.IsZero() || now.IsZero() || maxAgeSeconds < 0 {
		return true
	}
	return now.Sub(authenticatedAt) > time.Duration(maxAgeSeconds)*time.Second
}

// StaffMFAApplies returns true when roleSlugs requires a verified second factor.
// Applicant-only memberships (applicant, applicant-representative) are exempt.
func StaffMFAApplies(roleSlugs []string) bool {
	if len(roleSlugs) == 0 {
		return true
	}
	for _, slug := range roleSlugs {
		if _, isApplicant := applicantRoleSlugs[slug]; !isApplicant {
			return true
		}
	}
	return false
}

// Authenticator verifies Better Auth cookies against Postgres, enforces staff
// session lifetimes, resolves DB-verified TenantContext, and provides MFA,
// step-up, and platform-operator middleware guards.
type Authenticator struct {
	Pool   *pgxpool.Pool
	Config *config.Config
	Now    func() time.Time
}

// NewAuthenticator creates an Authenticator backed by pool and cfg.
func NewAuthenticator(pool *pgxpool.Pool, cfg *config.Config) *Authenticator {
	return &Authenticator{
		Pool:   pool,
		Config: cfg,
		Now:    time.Now,
	}
}

func (a *Authenticator) now() time.Time {
	if a != nil && a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

// LoadSession parses and verifies the session cookie, loads the session and
// user from Postgres, and enforces staff session lifetime when an active
// organisation is selected. Returns (nil, nil) when unauthenticated or expired.
func (a *Authenticator) LoadSession(ctx context.Context, r *http.Request) (*AuthSession, error) {
	if a == nil || a.Pool == nil || a.Config == nil || r == nil {
		return nil, nil
	}
	cookie, err := r.Cookie(SessionCookieName(a.Config))
	if err != nil || cookie == nil || cookie.Value == "" {
		return nil, nil
	}
	token, ok := VerifySessionCookie(cookie.Value, a.Config.BetterAuthSecret)
	if !ok {
		return nil, nil
	}

	now := a.now().UTC()
	var sess AuthSession
	err = a.Pool.QueryRow(ctx,
		`SELECT
			s.id, s.token, s.user_id, s.expires_at, s.created_at, s.updated_at,
			s.ip_address, s.user_agent, s.active_organisation_id, s.last_authenticated_at,
			u.id, u.name, u.email, u.email_verified, u.image, u.is_platform_operator, u.two_factor_enabled
		 FROM sessions s
		 INNER JOIN users u ON u.id = s.user_id
		 WHERE s.token = $1 AND s.expires_at > $2
		 LIMIT 1`,
		token, now,
	).Scan(
		&sess.ID, &sess.Token, &sess.UserID, &sess.ExpiresAt, &sess.CreatedAt, &sess.UpdatedAt,
		&sess.IPAddress, &sess.UserAgent, &sess.ActiveOrganisationID, &sess.LastAuthenticatedAt,
		&sess.User.ID, &sess.User.Name, &sess.User.Email, &sess.User.EmailVerified,
		&sess.User.Image, &sess.User.IsPlatformOperator, &sess.User.TwoFactorEnabled,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	// Enforce 12h absolute cap and tenant idle timeout when acting inside an org.
	if sess.ActiveOrganisationID != nil && *sess.ActiveOrganisationID != "" {
		idleSec := a.readStaffIdleTimeoutSeconds(ctx, *sess.ActiveOrganisationID)
		lastActivity := sess.UpdatedAt
		if lastActivity.IsZero() {
			lastActivity = sess.CreatedAt
		}
		decision := EvaluateStaffSession(sess.CreatedAt, lastActivity, now, idleSec)
		if decision.Expired {
			_, _ = a.Pool.Exec(ctx, `DELETE FROM sessions WHERE id = $1`, sess.ID)
			return nil, nil
		}
		if decision.Touch {
			_, _ = a.Pool.Exec(ctx,
				`UPDATE sessions SET expires_at = $1, updated_at = $2 WHERE id = $3`,
				decision.ExpiresAt, now, sess.ID,
			)
			sess.ExpiresAt = decision.ExpiresAt
			sess.UpdatedAt = now
		}
	}

	return &sess, nil
}

func (a *Authenticator) readStaffIdleTimeoutSeconds(ctx context.Context, orgID string) int {
	var sec int
	err := db.ScopeFor(a.Pool, orgID).QueryRow(ctx,
		`SELECT staff_idle_timeout_seconds FROM organisation_settings WHERE organisation_id = $1 LIMIT 1`,
		orgID,
	).Scan(&sec)
	if err != nil {
		return StaffIdleTimeoutDefaultSeconds
	}
	return ResolveStaffIdleTimeoutSeconds(&sec)
}

// ResolveTenantContext verifies the user's active membership of the session's
// advisory activeOrganisationId, ensures the organisation is operational, and
// loads roles and permissions from Postgres.
func (a *Authenticator) ResolveTenantContext(ctx context.Context, r *http.Request, sess *AuthSession) (*db.TenantContext, error) {
	if sess == nil {
		return nil, db.ErrUnauthorized()
	}
	if sess.ActiveOrganisationID == nil || *sess.ActiveOrganisationID == "" {
		return nil, db.ErrNoActiveOrganisation()
	}
	orgID := *sess.ActiveOrganisationID
	scope := db.ScopeFor(a.Pool, orgID)

	var (
		membershipID string
		orgStatus    string
	)
	err := scope.QueryRow(ctx,
		`SELECT m.id, o.status
		 FROM memberships m
		 INNER JOIN organisations o ON o.id = m.organisation_id
		 WHERE m.user_id = $1 AND m.organisation_id = $2 AND m.status = 'active'
		 LIMIT 1`,
		sess.UserID, orgID,
	).Scan(&membershipID, &orgStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrForbidden()
	}
	if err != nil {
		return nil, err
	}
	if _, ok := operationalOrgStatuses[orgStatus]; !ok {
		return nil, db.ErrForbidden()
	}

	roleRows, err := scope.Query(ctx,
		`SELECT r.id, r.slug
		 FROM membership_roles mr
		 INNER JOIN roles r ON r.id = mr.role_id
		 WHERE mr.membership_id = $1`,
		membershipID,
	)
	if err != nil {
		return nil, err
	}
	var (
		roleIDs   []string
		roleSlugs []string
	)
	for roleRows.Next() {
		var rid, slug string
		if err := roleRows.Scan(&rid, &slug); err != nil {
			roleRows.Close()
			return nil, err
		}
		roleIDs = append(roleIDs, rid)
		roleSlugs = append(roleSlugs, slug)
	}
	roleRows.Close()
	if err := roleRows.Err(); err != nil {
		return nil, err
	}

	perms := make(map[string]bool)
	if len(roleIDs) > 0 {
		permRows, err := a.Pool.Query(ctx,
			`SELECT DISTINCT permission_key FROM role_permissions WHERE role_id = ANY($1::uuid[])`,
			roleIDs,
		)
		if err != nil {
			return nil, err
		}
		for permRows.Next() {
			var key string
			if err := permRows.Scan(&key); err != nil {
				permRows.Close()
				return nil, err
			}
			perms[key] = true
		}
		permRows.Close()
		if err := permRows.Err(); err != nil {
			return nil, err
		}
	}

	reqID := GetRequestID(ctx)
	if reqID == "" {
		reqID = db.NewUUIDv7()
	}
	corrID := GetCorrelationID(ctx)
	if corrID == "" {
		corrID = db.NewUUIDv7()
	}
	var ipAddr, ua string
	if r != nil {
		ipAddr = ClientIP(r, a.Config)
		ua = r.UserAgent()
	}

	return &db.TenantContext{
		OrganisationID: orgID,
		UserID:         sess.UserID,
		MembershipID:   membershipID,
		Permissions:    perms,
		Roles:          roleSlugs,
		SessionID:      sess.ID,
		CorrelationID:  corrID,
		RequestID:      reqID,
		IPAddress:      ipAddr,
		UserAgent:      ua,
	}, nil
}

// HasVerifiedMFA reports whether userID holds at least one registered passkey
// or a verified TOTP factor.
func (a *Authenticator) HasVerifiedMFA(ctx context.Context, userID string) (bool, error) {
	var hasMFA bool
	err := a.Pool.QueryRow(ctx,
		`SELECT (
			EXISTS (SELECT 1 FROM passkeys WHERE user_id = $1)
			OR
			EXISTS (SELECT 1 FROM two_factors WHERE user_id = $1 AND verified = true)
		)`,
		userID,
	).Scan(&hasMFA)
	return hasMFA, err
}

// IsPlatformOperator re-checks users.is_platform_operator directly against
// Postgres (never trusts cached session claims).
func (a *Authenticator) IsPlatformOperator(ctx context.Context, userID string) (bool, error) {
	var isOp bool
	err := a.Pool.QueryRow(ctx,
		`SELECT is_platform_operator FROM users WHERE id = $1 LIMIT 1`,
		userID,
	).Scan(&isOp)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return isOp, err
}

func (a *Authenticator) ensureSession(ctx context.Context, r *http.Request) (*AuthSession, context.Context, error) {
	if sess, ok := GetAuthSession(ctx); ok {
		return sess, ctx, nil
	}
	sess, err := a.LoadSession(ctx, r)
	if err != nil {
		return nil, ctx, err
	}
	if sess == nil {
		return nil, ctx, db.ErrUnauthorized()
	}
	return sess, WithAuthSession(ctx, sess), nil
}

// RequireAuth verifies the session cookie and attaches *AuthSession to context.
func (a *Authenticator) RequireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, ctx, err := a.ensureSession(r.Context(), r)
		if err != nil {
			WriteError(w, r, err)
			return
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// RequireTenant authenticates the caller, DB-verifies their active membership
// and organisation status, loads roles/permissions, and attaches TenantContext.
func (a *Authenticator) RequireTenant(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sess, ctx, err := a.ensureSession(r.Context(), r)
		if err != nil {
			WriteError(w, r, err)
			return
		}
		tc, err := a.ResolveTenantContext(ctx, r, sess)
		if err != nil {
			WriteError(w, r, err)
			return
		}
		ctx = db.WithTenantContext(ctx, tc)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// RequireStaffMFA enforces the second-factor requirement for staff accounts
// and platform operators. Applicant-only memberships (non-operator) are exempt.
func (a *Authenticator) RequireStaffMFA(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sess, ctx, err := a.ensureSession(r.Context(), r)
		if err != nil {
			WriteError(w, r, err)
			return
		}
		requiresMFA := true
		if tc, ok := db.GetTenantContext(ctx); ok {
			if !StaffMFAApplies(tc.Roles) {
				isOp, err := a.IsPlatformOperator(ctx, sess.UserID)
				if err != nil {
					WriteError(w, r, err)
					return
				}
				requiresMFA = isOp
			}
		}
		if requiresMFA {
			hasMFA, err := a.HasVerifiedMFA(ctx, sess.UserID)
			if err != nil {
				WriteError(w, r, err)
				return
			}
			if !hasMFA {
				WriteError(w, r, db.ErrStaffMFARequired())
				return
			}
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// RequireRecentAuth enforces step-up freshness against lastAuthenticatedAt
// (falling back to createdAt), returning 401 STEP_UP_REQUIRED when stale.
func (a *Authenticator) RequireRecentAuth(windowSec int) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sess, ctx, err := a.ensureSession(r.Context(), r)
			if err != nil {
				WriteError(w, r, err)
				return
			}
			authAt := sess.CreatedAt
			if sess.LastAuthenticatedAt != nil && !sess.LastAuthenticatedAt.IsZero() {
				authAt = *sess.LastAuthenticatedAt
			}
			if IsAuthenticationStale(authAt, windowSec, a.now().UTC()) {
				WriteError(w, r, db.ErrStepUpRequired())
				return
			}
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// RequirePlatformOperator enforces authentication, optional step-up freshness
// (when windowSec > 0), live DB verification of users.is_platform_operator,
// and verified staff MFA.
func (a *Authenticator) RequirePlatformOperator(windowSec int) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sess, ctx, err := a.ensureSession(r.Context(), r)
			if err != nil {
				WriteError(w, r, err)
				return
			}
			if windowSec > 0 {
				authAt := sess.CreatedAt
				if sess.LastAuthenticatedAt != nil && !sess.LastAuthenticatedAt.IsZero() {
					authAt = *sess.LastAuthenticatedAt
				}
				if IsAuthenticationStale(authAt, windowSec, a.now().UTC()) {
					WriteError(w, r, db.ErrStepUpRequired())
					return
				}
			}
			isOp, err := a.IsPlatformOperator(ctx, sess.UserID)
			if err != nil {
				WriteError(w, r, err)
				return
			}
			if !isOp {
				WriteError(w, r, db.ErrForbidden())
				return
			}
			hasMFA, err := a.HasVerifiedMFA(ctx, sess.UserID)
			if err != nil {
				WriteError(w, r, err)
				return
			}
			if !hasMFA {
				WriteError(w, r, db.ErrStaffMFARequired())
				return
			}
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}
