package outlook

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
)

// GeneratePKCE mints a cryptographically random RFC 7636 PKCE verifier and its
// S256 code challenge.
func GeneratePKCE() (verifier, challenge string, err error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", "", fmt.Errorf("generate pkce verifier: %w", err)
	}
	verifier = base64.RawURLEncoding.EncodeToString(buf)
	sum := sha256.Sum256([]byte(verifier))
	challenge = base64.RawURLEncoding.EncodeToString(sum[:])
	return verifier, challenge, nil
}

// GenerateOpaqueNonce generates a cryptographically random base64url nonce and
// its lowercase SHA-256 hex digest.
func GenerateOpaqueNonce() (raw, hash string, err error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", "", fmt.Errorf("generate nonce: %w", err)
	}
	raw = base64.RawURLEncoding.EncodeToString(buf)
	return raw, crypto.SHA256Hex(raw), nil
}

// SanitizeReturnPath restricts OAuth callback redirects to safe internal paths.
func SanitizeReturnPath(raw string) string {
	p := strings.TrimSpace(raw)
	if p == "" || !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") {
		return DefaultReturnPath
	}
	if strings.ContainsAny(p, "\r\n\\") {
		return DefaultReturnPath
	}
	return p
}

// StartOAuth persists a single-use encrypted PKCE state row and returns the
// Microsoft Entra / Outlook authorize URL.
func (s *Service) StartOAuth(ctx context.Context, returnPath string) (string, error) {
	configured, reason := s.cfg.Status()
	if !configured {
		return "", db.NewAppError(503, "OUTLOOK_NOT_CONFIGURED", reason)
	}
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return "", err
	}
	scope, err := db.ScopeFromContext(ctx, s.pool)
	if err != nil {
		return "", err
	}
	if err := scope.AssertWritable(); err != nil {
		return "", err
	}

	verifier, challenge, err := GeneratePKCE()
	if err != nil {
		return "", err
	}
	rawState, stateHash, err := GenerateOpaqueNonce()
	if err != nil {
		return "", err
	}
	safeReturn := SanitizeReturnPath(returnPath)
	stateID := db.NewUUIDv7()

	sealedVerifier, err := s.sealField(ctx, scope.OrgID, "outlook_calendar_oauth_states", "code_verifier_enc", stateID, verifier)
	if err != nil {
		return "", err
	}

	authorizeURL, err := s.graph.BuildAuthorizeURL(
		s.cfg.TenantID,
		s.cfg.ClientID,
		s.cfg.RedirectURI,
		rawState,
		challenge,
	)
	if err != nil {
		return "", err
	}

	now := s.now()
	expiresAt := now.Add(OAuthStateTTL)

	tx, err := scope.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Clean up expired OAuth states for this user.
	_, _ = tx.Exec(ctx,
		`DELETE FROM outlook_calendar_oauth_states
		 WHERE organisation_id = $1 AND user_id = $2 AND expires_at < $3`,
		scope.OrgID, tc.UserID, now,
	)

	if _, err := tx.Exec(ctx,
		`INSERT INTO outlook_calendar_oauth_states (
			id, organisation_id, user_id, state_hash, code_verifier_enc, return_path, expires_at, created_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		stateID, scope.OrgID, tc.UserID, stateHash, sealedVerifier, safeReturn, expiresAt, now,
	); err != nil {
		return "", err
	}

	auditReason := "outlook.oauth_started"
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "calendar.outlook_oauth_started",
		ResourceType: "outlook_calendar",
		ResourceID:   &stateID,
		Result:       audit.ResultSuccess,
		Reason:       &auditReason,
	}); err != nil {
		return "", err
	}

	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return authorizeURL, nil
}

// CompleteOAuth verifies the single-use PKCE state, exchanges the authorization
// code with Microsoft, seals OAuth tokens per tenant, creates/updates the user's
// Outlook connection, optionally creates a Graph webhook subscription, and
// triggers an initial sync.
func (s *Service) CompleteOAuth(ctx context.Context, code, rawState string) (returnPath string, connID string, errCode string, err error) {
	configured, _ := s.cfg.Status()
	if !configured {
		return DefaultReturnPath, "", "not_configured", db.NewAppError(503, "OUTLOOK_NOT_CONFIGURED", "Outlook sync is not configured.")
	}
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return DefaultReturnPath, "", "unauthorized", err
	}
	scope, err := db.ScopeFromContext(ctx, s.pool)
	if err != nil {
		return DefaultReturnPath, "", "forbidden", err
	}
	if err := scope.AssertWritable(); err != nil {
		return DefaultReturnPath, "", "read_only", err
	}

	code = strings.TrimSpace(code)
	rawState = strings.TrimSpace(rawState)
	if code == "" || rawState == "" {
		return DefaultReturnPath, "", "invalid_callback", db.ErrValidation("Missing OAuth code or state")
	}

	stateHash := crypto.SHA256Hex(rawState)
	now := s.now()

	// Consume single-use OAuth state row atomically.
	var (
		stateID         string
		codeVerifierEnc string
		expiresAt       time.Time
	)
	err = scope.QueryRow(ctx,
		`DELETE FROM outlook_calendar_oauth_states
		 WHERE organisation_id = $1 AND user_id = $2 AND state_hash = $3
		 RETURNING id, code_verifier_enc, return_path, expires_at`,
		scope.OrgID, tc.UserID, stateHash,
	).Scan(&stateID, &codeVerifierEnc, &returnPath, &expiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return DefaultReturnPath, "", "state_invalid", db.ErrValidation("OAuth state invalid or expired")
	}
	if err != nil {
		return DefaultReturnPath, "", "state_lookup_failed", err
	}
	returnPath = SanitizeReturnPath(returnPath)
	if now.After(expiresAt) {
		return returnPath, "", "state_expired", db.ErrValidation("OAuth state expired")
	}

	codeVerifier, err := s.openField(ctx, scope.OrgID, "outlook_calendar_oauth_states", "code_verifier_enc", stateID, codeVerifierEnc)
	if err != nil {
		return returnPath, "", "crypto_error", err
	}

	tok, err := s.graph.ExchangeCode(
		ctx,
		s.cfg.TenantID,
		s.cfg.ClientID,
		s.cfg.ClientSecret,
		s.cfg.RedirectURI,
		code,
		codeVerifier,
	)
	if err != nil {
		return returnPath, "", "token_exchange_failed", err
	}
	if tok.RefreshToken == "" {
		return returnPath, "", "missing_refresh_token", errors.New("microsoft OAuth did not return a refresh_token")
	}

	me, err := s.graph.GetMe(ctx, tok.AccessToken)
	if err != nil {
		return returnPath, "", "profile_fetch_failed", err
	}
	cals, err := s.graph.ListCalendars(ctx, tok.AccessToken)
	if err != nil {
		return returnPath, "", "calendar_list_failed", err
	}
	chosenCal, ok := pickDefaultCalendar(cals)
	if !ok {
		return returnPath, "", "no_editable_calendar", errors.New("no editable Outlook calendar found")
	}

	// Reuse existing connection ID for (orgID, userID) if reconnecting so AAD stays stable.
	var existingID string
	err = scope.QueryRow(ctx,
		`SELECT id FROM outlook_calendar_connections
		 WHERE organisation_id = $1 AND user_id = $2
		 LIMIT 1`,
		scope.OrgID, tc.UserID,
	).Scan(&existingID)
	if err == nil && existingID != "" {
		connID = existingID
	} else {
		connID = db.NewUUIDv7()
	}

	accessEnc, err := s.sealField(ctx, scope.OrgID, "outlook_calendar_connections", "access_token_enc", connID, tok.AccessToken)
	if err != nil {
		return returnPath, "", "crypto_error", err
	}
	refreshEnc, err := s.sealField(ctx, scope.OrgID, "outlook_calendar_connections", "refresh_token_enc", connID, tok.RefreshToken)
	if err != nil {
		return returnPath, "", "crypto_error", err
	}

	expiresIn := tok.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = 3600
	}
	tokenExpiresAt := now.Add(time.Duration(expiresIn) * time.Second)
	scopes := strings.TrimSpace(tok.Scope)
	if scopes == "" {
		scopes = OutlookScopes
	}
	var msTenant *string
	if s.cfg.TenantID != "" {
		t := s.cfg.TenantID
		msTenant = &t
	}
	var msEmail *string
	if em := me.EffectiveEmail(); em != "" {
		msEmail = &em
	}
	var msDisplay *string
	if dn := strings.TrimSpace(me.DisplayName); dn != "" {
		msDisplay = &dn
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return returnPath, "", "db_error", err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx,
		`INSERT INTO outlook_calendar_connections (
			id, organisation_id, user_id,
			microsoft_user_id, microsoft_tenant_id, microsoft_email, microsoft_display_name,
			access_token_enc, refresh_token_enc, token_expires_at, scopes,
			outlook_calendar_id, outlook_calendar_name,
			sync_direction, sync_events, sync_meetings, include_org_wide_events, import_private_as_busy,
			status, delta_link_enc, delta_window_start, delta_window_end,
			last_error, last_error_at, sync_lock_until, created_at, updated_at
		) VALUES (
			$1, $2, $3,
			$4, $5, $6, $7,
			$8, $9, $10, $11,
			$12, $13,
			'two_way', true, true, true, true,
			'active', NULL, NULL, NULL,
			NULL, NULL, NULL, $14, $14
		)
		ON CONFLICT (organisation_id, user_id) DO UPDATE SET
			microsoft_user_id = EXCLUDED.microsoft_user_id,
			microsoft_tenant_id = EXCLUDED.microsoft_tenant_id,
			microsoft_email = EXCLUDED.microsoft_email,
			microsoft_display_name = EXCLUDED.microsoft_display_name,
			access_token_enc = EXCLUDED.access_token_enc,
			refresh_token_enc = EXCLUDED.refresh_token_enc,
			token_expires_at = EXCLUDED.token_expires_at,
			scopes = EXCLUDED.scopes,
			outlook_calendar_id = EXCLUDED.outlook_calendar_id,
			outlook_calendar_name = EXCLUDED.outlook_calendar_name,
			status = 'active',
			delta_link_enc = NULL,
			delta_window_start = NULL,
			delta_window_end = NULL,
			last_error = NULL,
			last_error_at = NULL,
			sync_lock_until = NULL,
			updated_at = EXCLUDED.updated_at`,
		connID, scope.OrgID, tc.UserID,
		me.ID, msTenant, msEmail, msDisplay,
		accessEnc, refreshEnc, tokenExpiresAt, scopes,
		chosenCal.ID, chosenCal.Name, now,
	); err != nil {
		return returnPath, "", "db_error", err
	}

	auditReason := "outlook.connected"
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "calendar.outlook_connected",
		ResourceType: "outlook_calendar",
		ResourceID:   &connID,
		Result:       audit.ResultSuccess,
		Reason:       &auditReason,
		After: &audit.MetaInput{
			Data:  map[string]any{"syncDirection": SyncDirectionTwoWay},
			Allow: []string{"syncDirection"},
		},
	}); err != nil {
		return returnPath, "", "audit_error", err
	}

	if err := tx.Commit(ctx); err != nil {
		return returnPath, "", "db_error", err
	}

	// Best-effort Graph webhook subscription registration.
	if s.cfg.WebhookEnabled() {
		_ = s.ensureWebhookSubscription(ctx, scope.OrgID, connID, tok.AccessToken, chosenCal.ID)
	}

	// Best-effort enqueue initial sync.
	if s.enqueueConnSync != nil {
		_ = s.enqueueConnSync(ctx, scope.OrgID, connID, "full", tc.CorrelationID)
	}

	return returnPath, connID, "", nil
}

// EnsureFreshToken returns a valid Microsoft Graph access token for connID,
// serializing token refresh across concurrent callers via SELECT ... FOR UPDATE
// inside a DB transaction (with a 5-minute expiry buffer). On `invalid_grant`
// or HTTP 401, the connection is transitioned to `reauth_required`.
func (s *Service) EnsureFreshToken(ctx context.Context, orgID, connID string) (string, error) {
	scope := db.ScopeFor(s.pool, orgID)
	tx, err := scope.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var (
		accessEnc  string
		refreshEnc string
		expiresAt  time.Time
		status     string
	)
	err = tx.QueryRow(ctx,
		`SELECT access_token_enc, refresh_token_enc, token_expires_at, status
		 FROM outlook_calendar_connections
		 WHERE organisation_id = $1 AND id = $2
		 FOR UPDATE`,
		orgID, connID,
	).Scan(&accessEnc, &refreshEnc, &expiresAt, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", db.ErrNotFound("Outlook connection not found")
	}
	if err != nil {
		return "", err
	}
	if status == StatusReauthRequired {
		return "", ErrReauthRequired
	}

	now := s.now()
	if expiresAt.After(now.Add(TokenRefreshBuffer)) {
		accessToken, err := s.openField(ctx, orgID, "outlook_calendar_connections", "access_token_enc", connID, accessEnc)
		if err != nil {
			return "", err
		}
		if err := tx.Commit(ctx); err != nil {
			return "", err
		}
		return accessToken, nil
	}

	refreshToken, err := s.openField(ctx, orgID, "outlook_calendar_connections", "refresh_token_enc", connID, refreshEnc)
	if err != nil {
		return "", err
	}

	tok, err := s.graph.RefreshToken(ctx, s.cfg.TenantID, s.cfg.ClientID, s.cfg.ClientSecret, refreshToken)
	if err != nil {
		var gErr *GraphError
		if errors.As(err, &gErr) && gErr.IsAuthError() {
			msg := "Microsoft authorization expired; reconnect Outlook Calendar."
			_, _ = tx.Exec(ctx,
				`UPDATE outlook_calendar_connections
				 SET status = $1, last_error = $2, last_error_at = $3, updated_at = $3
				 WHERE organisation_id = $4 AND id = $5`,
				StatusReauthRequired, msg, now, orgID, connID,
			)
			_ = tx.Commit(ctx)
			return "", ErrReauthRequired
		}
		return "", err
	}

	newAccessEnc, err := s.sealField(ctx, orgID, "outlook_calendar_connections", "access_token_enc", connID, tok.AccessToken)
	if err != nil {
		return "", err
	}
	newRefreshEnc := refreshEnc
	if strings.TrimSpace(tok.RefreshToken) != "" {
		newRefreshEnc, err = s.sealField(ctx, orgID, "outlook_calendar_connections", "refresh_token_enc", connID, tok.RefreshToken)
		if err != nil {
			return "", err
		}
	}
	expiresIn := tok.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = 3600
	}
	nextExpiry := now.Add(time.Duration(expiresIn) * time.Second)

	if _, err := tx.Exec(ctx,
		`UPDATE outlook_calendar_connections
		 SET access_token_enc = $1, refresh_token_enc = $2, token_expires_at = $3, updated_at = $4
		 WHERE organisation_id = $5 AND id = $6`,
		newAccessEnc, newRefreshEnc, nextExpiry, now, orgID, connID,
	); err != nil {
		return "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return tok.AccessToken, nil
}

func pickDefaultCalendar(cals []GraphCalendar) (GraphCalendar, bool) {
	for _, c := range cals {
		if c.IsDefaultCalendar && c.CanEdit {
			return c, true
		}
	}
	for _, c := range cals {
		if c.IsDefaultCalendar {
			return c, true
		}
	}
	for _, c := range cals {
		if c.CanEdit {
			return c, true
		}
	}
	if len(cals) > 0 {
		return cals[0], true
	}
	return GraphCalendar{}, false
}
