// Package auth implements BlakPath's HTTP authentication surface under
// /api/auth/* and /api/session/step-up/*, preserving full wire and database
// compatibility with Better Auth sessions, Argon2id credentials, TOTP/backup
// codes, WebAuthn passkeys, step-up re-authentication, and Entra ID OIDC SSO.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/chacha20poly1305"

	"github.com/jusso-dev/BlakPath/backend/internal/config"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/email"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
)

const (
	sessionLifetime       = 7 * 24 * time.Hour
	twoFactorChallengeTTL = 10 * time.Minute
	passwordResetTTL      = 1 * time.Hour
	emailVerifyTTL        = 24 * time.Hour
	passkeyChallengeTTL   = 5 * time.Minute
	defaultResetBudget    = 350 * time.Millisecond

	minPasswordLen = 12
	maxPasswordLen = 256

	totpMaxFailedAttempts = 10
	totpLockoutDuration   = 15 * time.Minute
	totpBackupCodeCount   = 10
)

var (
	// Auth-specific rate limit policies matching AUTH_LIMITS in src/lib/http/request-limits.ts.
	rateLimitSignIn        = middleware.RateLimitPolicy{Scope: "auth-sign-in", WindowSec: 60, IPMax: 10, SubjectMax: 10}
	rateLimitPasswordReset = middleware.RateLimitPolicy{Scope: "auth-password-reset", WindowSec: 60, IPMax: 5, SubjectMax: 5}
	rateLimitResetSubmit   = middleware.RateLimitPolicy{Scope: "auth-reset-submit", WindowSec: 60, IPMax: 5, SubjectMax: 5}
	rateLimitVerifyTOTP    = middleware.RateLimitPolicy{Scope: "auth-verify-totp", WindowSec: 60, IPMax: 10, SubjectMax: 10}
	rateLimitVerifyBackup  = middleware.RateLimitPolicy{Scope: "auth-verify-backup", WindowSec: 60, IPMax: 10, SubjectMax: 10}
	rateLimitStepUp        = middleware.RateLimitPolicy{Scope: "auth-step-up", WindowSec: 60, IPMax: 5, SubjectMax: 5}
	rateLimitSSO           = middleware.RateLimitPolicy{Scope: "auth-sso", WindowSec: 60, IPMax: 10, SubjectMax: 10}
)

// Dependencies bundles the collaborators required by auth.Handler.
type Dependencies struct {
	Pool          *pgxpool.Pool
	Config        *config.Config
	Authenticator *middleware.Authenticator
	RateLimiter   *middleware.RateLimiter
	SignInGuard   *middleware.SignInGuard
	Mailer        *email.Sender
	Logger        *slog.Logger
	HTTPClient    *http.Client
	Now           func() time.Time
	ResetBudget   time.Duration
}

// Handler serves /api/auth/* and /api/session/step-up/*.
type Handler struct {
	Pool          *pgxpool.Pool
	Config        *config.Config
	Authenticator *middleware.Authenticator
	RateLimiter   *middleware.RateLimiter
	SignInGuard   *middleware.SignInGuard
	Mailer        *email.Sender
	Logger        *slog.Logger
	HTTPClient    *http.Client
	WebAuthn      *webauthn.WebAuthn
	Now           func() time.Time
	ResetBudget   time.Duration

	ssoMu          sync.RWMutex
	discoveryCache map[string]cachedDiscovery
	jwksCache      map[string]cachedJWKS
}

// NewHandler constructs an auth Handler, initializing WebAuthn from BetterAuthURL/AppURL.
func NewHandler(deps Dependencies) (*Handler, error) {
	if deps.Config == nil {
		return nil, errors.New("auth: config is required")
	}
	auth := deps.Authenticator
	if auth == nil && deps.Pool != nil {
		auth = middleware.NewAuthenticator(deps.Pool, deps.Config)
	}
	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}
	nowFn := deps.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	resetBudget := deps.ResetBudget
	if resetBudget == 0 {
		resetBudget = defaultResetBudget
	}
	httpClient := deps.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}

	wa, err := buildWebAuthn(deps.Config)
	if err != nil {
		return nil, fmt.Errorf("auth: init webauthn: %w", err)
	}

	return &Handler{
		Pool:           deps.Pool,
		Config:         deps.Config,
		Authenticator:  auth,
		RateLimiter:    deps.RateLimiter,
		SignInGuard:    deps.SignInGuard,
		Mailer:         deps.Mailer,
		Logger:         logger,
		HTTPClient:     httpClient,
		WebAuthn:       wa,
		Now:            nowFn,
		ResetBudget:    resetBudget,
		discoveryCache: make(map[string]cachedDiscovery),
		jwksCache:      make(map[string]cachedJWKS),
	}, nil
}

func buildWebAuthn(cfg *config.Config) (*webauthn.WebAuthn, error) {
	baseURL := cfg.BetterAuthURL
	if baseURL == "" {
		baseURL = cfg.AppURL
	}
	if baseURL == "" {
		baseURL = "http://localhost:3000"
	}
	u, err := url.Parse(baseURL)
	if err != nil || u.Hostname() == "" {
		return nil, errors.New("invalid BETTER_AUTH_URL for WebAuthn RP")
	}
	origins := []string{strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)}
	if cfg.AppURL != "" {
		if au, err := url.Parse(cfg.AppURL); err == nil && au.Host != "" {
			ao := strings.ToLower(au.Scheme) + "://" + strings.ToLower(au.Host)
			if ao != origins[0] {
				origins = append(origins, ao)
			}
		}
	}
	return webauthn.New(&webauthn.Config{
		RPDisplayName: "BlakPath",
		RPID:          u.Hostname(),
		RPOrigins:     origins,
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			ResidentKey:      protocol.ResidentKeyRequirementPreferred,
			UserVerification: protocol.VerificationPreferred,
		},
		AttestationPreference: protocol.PreferNoAttestation,
	})
}

// RegisterRoutes mounts all /api/auth/* and /api/session/step-up/* endpoints on r.
func (h *Handler) RegisterRoutes(r chi.Router) {
	r.Route("/api/auth", func(r chi.Router) {
		r.Post("/sign-in/email", h.handleSignInEmail)
		r.Post("/sign-up/email", h.handleSignUpEmail)
		r.Post("/sign-out", h.handleSignOut)
		r.Get("/get-session", h.handleGetSession)
		r.Post("/get-session", h.handleGetSession)

		r.Post("/request-password-reset", h.handleRequestPasswordReset)
		r.Post("/forget-password", h.handleRequestPasswordReset)
		r.Get("/reset-password/{token}", h.handleResetPasswordRedirect)
		r.Post("/reset-password", h.handleResetPassword)

		r.Post("/send-verification-email", h.handleSendVerificationEmail)
		r.Get("/verify-email", h.handleVerifyEmail)

		r.Post("/two-factor/enable", h.handleTwoFactorEnable)
		r.Post("/two-factor/disable", h.handleTwoFactorDisable)
		r.Post("/two-factor/verify-totp", h.handleTwoFactorVerifyTOTP)
		r.Post("/two-factor/verify-backup-code", h.handleTwoFactorVerifyBackupCode)

		r.Get("/passkey/generate-register-options", h.handlePasskeyGenerateRegisterOptions)
		r.Post("/passkey/generate-register-options", h.handlePasskeyGenerateRegisterOptions)
		r.Post("/passkey/verify-registration", h.handlePasskeyVerifyRegistration)
		r.Get("/passkey/generate-authenticate-options", h.handlePasskeyGenerateAuthOptions)
		r.Post("/passkey/generate-authenticate-options", h.handlePasskeyGenerateAuthOptions)
		r.Post("/passkey/verify-authentication", h.handlePasskeyVerifyAuthentication)
		r.Get("/passkey/list-user-passkeys", h.handlePasskeyList)
		r.Post("/passkey/delete-passkey", h.handlePasskeyDelete)

		r.Post("/step-up", h.handleStepUp)

		r.Post("/sso/sign-in", h.handleSSOSignIn)
		r.Get("/sso/callback", h.handleSSOCallback)
	})

	r.Post("/api/session/step-up/prepare", h.handleStepUpPrepare)
	r.Post("/api/session/step-up/complete", h.handleStepUpComplete)
}

func (h *Handler) now() time.Time {
	if h != nil && h.Now != nil {
		return h.Now().UTC()
	}
	return time.Now().UTC()
}

func (h *Handler) baseURL() string {
	if h.Config != nil && h.Config.BetterAuthURL != "" {
		return strings.TrimRight(h.Config.BetterAuthURL, "/")
	}
	if h.Config != nil && h.Config.AppURL != "" {
		return strings.TrimRight(h.Config.AppURL, "/")
	}
	return "http://localhost:3000"
}

func (h *Handler) appOrigin() string {
	if h.Config != nil {
		if o, err := h.Config.AppOrigin(); err == nil {
			return o
		}
	}
	return h.baseURL()
}

func (h *Handler) cookieName(suffix string) string {
	if h.Config != nil && h.Config.IsProduction() {
		return "__Host-blakpath." + suffix
	}
	return "blakpath." + suffix
}

func (h *Handler) setAuthCookie(w http.ResponseWriter, suffix, value string, maxAge int) {
	c := &http.Cookie{
		Name:     h.cookieName(suffix),
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   h.Config != nil && h.Config.IsProduction(),
	}
	if maxAge > 0 {
		c.MaxAge = maxAge
	} else if maxAge < 0 {
		c.MaxAge = -1
		c.Expires = time.Unix(0, 0).UTC()
	}
	http.SetCookie(w, c)
}

func (h *Handler) setSessionCookies(w http.ResponseWriter, token string, rememberMe bool) {
	signed := middleware.SignSessionToken(token, h.Config.BetterAuthSecret)
	maxAge := int(sessionLifetime.Seconds())
	if !rememberMe {
		// Browser-session cookie (no MaxAge) + dont_remember marker.
		maxAge = 0
		h.setAuthCookie(w, "dont_remember", "true", 0)
	}
	h.setAuthCookie(w, "session_token", signed, maxAge)
}

func (h *Handler) expireAllSessionCookies(w http.ResponseWriter) {
	suffixes := []string{
		"session_token",
		"session_data",
		"account_data",
		"dont_remember",
		"two_factor",
		"trust_device",
	}
	prefixes := []string{"blakpath.", "__Host-blakpath.", "__Secure-blakpath."}
	for _, prefix := range prefixes {
		isSecure := prefix != "blakpath." || (h.Config != nil && h.Config.IsProduction())
		for _, suffix := range suffixes {
			http.SetCookie(w, &http.Cookie{
				Name:     prefix + suffix,
				Value:    "",
				Path:     "/",
				HttpOnly: true,
				SameSite: http.SameSiteLaxMode,
				Secure:   isSecure,
				MaxAge:   -1,
				Expires:  time.Unix(0, 0).UTC(),
			})
		}
	}
}

func (h *Handler) checkIPRateLimit(w http.ResponseWriter, r *http.Request, policy middleware.RateLimitPolicy) bool {
	if h.RateLimiter == nil {
		return true
	}
	ip := middleware.ClientIPForLimits(r, h.Config)
	if ok, retry := h.RateLimiter.LimitIP(r.Context(), policy, ip); !ok {
		middleware.WriteError(w, r, db.ErrRateLimited(retry))
		return false
	}
	return true
}

func decodeJSONBody(r *http.Request, dst any) error {
	if r == nil || r.Body == nil {
		return errors.New("empty body")
	}
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	return dec.Decode(dst)
}

func writeAuthError(w http.ResponseWriter, status int, code, message string) {
	middleware.WriteJSON(w, status, map[string]string{
		"code":    code,
		"message": message,
	})
}

type userRecord struct {
	ID                 string    `json:"id"`
	Name               string    `json:"name"`
	Email              string    `json:"email"`
	EmailVerified      bool      `json:"emailVerified"`
	Image              *string   `json:"image"`
	IsPlatformOperator bool      `json:"isPlatformOperator"`
	TwoFactorEnabled   bool      `json:"twoFactorEnabled"`
	CreatedAt          time.Time `json:"createdAt"`
	UpdatedAt          time.Time `json:"updatedAt"`
}

type sessionRecord struct {
	ID                   string     `json:"id"`
	Token                string     `json:"token"`
	UserID               string     `json:"userId"`
	ExpiresAt            time.Time  `json:"expiresAt"`
	CreatedAt            time.Time  `json:"createdAt"`
	UpdatedAt            time.Time  `json:"updatedAt"`
	IPAddress            *string    `json:"ipAddress"`
	UserAgent            *string    `json:"userAgent"`
	ActiveOrganisationID *string    `json:"activeOrganisationId"`
	LastAuthenticatedAt  *time.Time `json:"lastAuthenticatedAt"`
}

func (h *Handler) createSession(
	ctx context.Context,
	exec db.DBTX,
	userID string,
	activeOrgID *string,
	r *http.Request,
) (*sessionRecord, error) {
	now := h.now()
	id := db.NewUUIDv7()
	token, err := crypto.NanoID(32)
	if err != nil {
		return nil, err
	}
	expiresAt := now.Add(sessionLifetime)

	var ipPtr, uaPtr *string
	if r != nil {
		if ip := middleware.ClientIP(r, h.Config); ip != "" {
			ipPtr = &ip
		}
		if ua := r.UserAgent(); ua != "" {
			uaPtr = &ua
		}
	}

	_, err = exec.Exec(ctx, `
		INSERT INTO sessions (
			id, token, user_id, expires_at, ip_address, user_agent,
			active_organisation_id, last_authenticated_at, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
	`, id, token, userID, expiresAt, ipPtr, uaPtr, activeOrgID, now, now, now)
	if err != nil {
		return nil, err
	}

	lastAuth := now
	return &sessionRecord{
		ID:                   id,
		Token:                token,
		UserID:               userID,
		ExpiresAt:            expiresAt,
		CreatedAt:            now,
		UpdatedAt:            now,
		IPAddress:            ipPtr,
		UserAgent:            uaPtr,
		ActiveOrganisationID: activeOrgID,
		LastAuthenticatedAt:  &lastAuth,
	}, nil
}

func (h *Handler) loadUserByID(ctx context.Context, userID string) (*userRecord, error) {
	var u userRecord
	err := h.Pool.QueryRow(ctx, `
		SELECT id, name, email, email_verified, image, is_platform_operator,
		       two_factor_enabled, created_at, updated_at
		FROM users
		WHERE id = $1
		LIMIT 1
	`, userID).Scan(
		&u.ID, &u.Name, &u.Email, &u.EmailVerified, &u.Image,
		&u.IsPlatformOperator, &u.TwoFactorEnabled, &u.CreatedAt, &u.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &u, nil
}

func (h *Handler) loadCredentialPassword(ctx context.Context, userID string) (string, bool, error) {
	var hash *string
	err := h.Pool.QueryRow(ctx, `
		SELECT password
		FROM accounts
		WHERE user_id = $1 AND provider_id = 'credential'
		LIMIT 1
	`, userID).Scan(&hash)
	if err != nil {
		return "", false, err
	}
	if hash == nil || *hash == "" {
		return "", false, nil
	}
	return *hash, true, nil
}

// SymmetricEncrypt encrypts data using Better Auth's exact XChaCha20-Poly1305
// format: SHA-256(secret) key, 24-byte random nonce prepended to ciphertext+tag,
// hex-encoded.
func SymmetricEncrypt(secret, plaintext string) (string, error) {
	key := sha256.Sum256([]byte(secret))
	aead, err := chacha20poly1305.NewX(key[:])
	if err != nil {
		return "", err
	}
	nonce := make([]byte, chacha20poly1305.NonceSizeX)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := aead.Seal(nonce, nonce, []byte(plaintext), nil)
	return hex.EncodeToString(sealed), nil
}

// SymmetricDecrypt decrypts Better Auth's XChaCha20-Poly1305 ciphertext
// (supporting both bare hex and $ba$<ver>$<hex> envelopes).
func SymmetricDecrypt(secret, ciphertext string) (string, error) {
	hexPayload := ciphertext
	if strings.HasPrefix(ciphertext, "$ba$") {
		rest := ciphertext[4:]
		idx := strings.IndexByte(rest, '$')
		if idx < 0 {
			return "", errors.New("malformed better-auth envelope")
		}
		hexPayload = rest[idx+1:]
	}
	raw, err := hex.DecodeString(hexPayload)
	if err != nil {
		return "", err
	}
	if len(raw) < chacha20poly1305.NonceSizeX+chacha20poly1305.Overhead {
		return "", errors.New("ciphertext too short")
	}
	key := sha256.Sum256([]byte(secret))
	aead, err := chacha20poly1305.NewX(key[:])
	if err != nil {
		return "", err
	}
	nonce := raw[:chacha20poly1305.NonceSizeX]
	ct := raw[chacha20poly1305.NonceSizeX:]
	pt, err := aead.Open(nil, nonce, ct, nil)
	if err != nil {
		return "", err
	}
	return string(pt), nil
}

func (h *Handler) requestIPPtr(r *http.Request) *string {
	if r == nil {
		return nil
	}
	if ip := middleware.ClientIP(r, h.Config); ip != "" {
		return &ip
	}
	return nil
}

func (h *Handler) requestUAPtr(r *http.Request) *string {
	if r == nil {
		return nil
	}
	if ua := r.UserAgent(); ua != "" {
		return &ua
	}
	return nil
}

func optPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// sanitizeCallbackURL ensures redirects stay relative or on the configured app origin.
func (h *Handler) sanitizeCallbackURL(raw, fallbackPath string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallbackPath
	}
	if strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "//") {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fallbackPath
	}
	gotOrigin := strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
	if gotOrigin != strings.ToLower(h.appOrigin()) {
		return fallbackPath
	}
	return raw
}

func appendQueryParam(rawURL, key, value string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	q := u.Query()
	q.Set(key, value)
	u.RawQuery = q.Encode()
	return u.String()
}
