package integrations

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
)

// APIKeyView is the safe representation of an API key returned by GET /api/keys.
// The raw key and SHA-256 hash are never exposed after creation.
type APIKeyView struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Prefix      string     `json:"prefix"`
	Scopes      []string   `json:"scopes"`
	Purpose     *string    `json:"purpose"`
	Destination *string    `json:"destination"`
	LastUsedAt  *time.Time `json:"lastUsedAt"`
	ExpiresAt   *time.Time `json:"expiresAt"`
	RevokedAt   *time.Time `json:"revokedAt"`
	CreatedAt   time.Time  `json:"createdAt"`
}

// CreateAPIKeyInput is the validated request payload for POST /api/keys.
type CreateAPIKeyInput struct {
	Name          string   `json:"name"`
	Scopes        []string `json:"scopes"`
	ExpiresInDays *int     `json:"expiresInDays,omitempty"`
	Purpose       *string  `json:"purpose,omitempty"`
	Destination   *string  `json:"destination,omitempty"`
}

// ValidateCreateAPIKeyInput validates POST /api/keys input and enforces the
// privilege ceiling against creatorPerms.
func ValidateCreateAPIKeyInput(in CreateAPIKeyInput, creatorPerms map[string]bool) (name string, scopes []string, expiresInDays int, purpose, destination *string, err error) {
	name = strings.TrimSpace(in.Name)
	if len(name) == 0 || len(name) > 120 {
		return "", nil, 0, nil, nil, db.ErrValidation()
	}
	if len(in.Scopes) == 0 || len(in.Scopes) > 64 {
		return "", nil, 0, nil, nil, db.ErrValidation()
	}
	hasMCP := false
	scopes = make([]string, 0, len(in.Scopes))
	for _, s := range in.Scopes {
		if !permissions.IsPermission(s) {
			return "", nil, 0, nil, nil, db.ErrValidation()
		}
		if strings.HasPrefix(s, "mcp:") {
			hasMCP = true
		}
		scopes = append(scopes, s)
	}
	expiresInDays = 365
	if in.ExpiresInDays != nil {
		if *in.ExpiresInDays < 1 || *in.ExpiresInDays > 730 {
			return "", nil, 0, nil, nil, db.ErrValidation()
		}
		expiresInDays = *in.ExpiresInDays
	}
	if in.Purpose != nil {
		p := strings.TrimSpace(*in.Purpose)
		if len(p) == 0 || len(p) > 500 {
			return "", nil, 0, nil, nil, db.ErrValidation()
		}
		purpose = &p
	}
	if in.Destination != nil {
		d := strings.TrimSpace(*in.Destination)
		if len(d) == 0 || len(d) > 500 {
			return "", nil, 0, nil, nil, db.ErrValidation()
		}
		destination = &d
	}
	if hasMCP && (purpose == nil || destination == nil) {
		return "", nil, 0, nil, nil, db.ErrValidation()
	}
	// Privilege ceiling: creator may only grant scopes they hold themselves.
	for _, s := range scopes {
		if !creatorPerms[s] {
			return "", nil, 0, nil, nil, db.ErrForbidden()
		}
	}
	return name, scopes, expiresInDays, purpose, destination, nil
}

// ParseBearer extracts a bearer token from an Authorization header.
func ParseBearer(header string) string {
	trimmed := strings.TrimSpace(header)
	if len(trimmed) < 8 {
		return ""
	}
	if !strings.EqualFold(trimmed[:7], "Bearer ") {
		return ""
	}
	return strings.TrimSpace(trimmed[7:])
}

// GET /api/keys — list the tenant's API keys (never the hash or raw key).
func (h *Handler) handleListAPIKeys(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := requirePerm(ctx, string(permissions.PermTenantConfigure))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	rows, err := scope.Query(ctx,
		`SELECT id, name, prefix, scopes, purpose, destination, last_used_at, expires_at, revoked_at, created_at
		 FROM api_keys
		 WHERE organisation_id = $1
		 ORDER BY created_at DESC`,
		tc.OrganisationID,
	)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer rows.Close()

	items := make([]APIKeyView, 0)
	for rows.Next() {
		var (
			item      APIKeyView
			scopesRaw []byte
		)
		if err := rows.Scan(
			&item.ID, &item.Name, &item.Prefix, &scopesRaw,
			&item.Purpose, &item.Destination,
			&item.LastUsedAt, &item.ExpiresAt, &item.RevokedAt, &item.CreatedAt,
		); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		if len(scopesRaw) > 0 {
			_ = json.Unmarshal(scopesRaw, &item.Scopes)
		}
		if item.Scopes == nil {
			item.Scopes = []string{}
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

// POST /api/keys — create an API key; raw secret returned exactly once.
func (h *Handler) handleCreateAPIKey(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := requirePerm(ctx, string(permissions.PermTenantConfigure))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	var raw CreateAPIKeyInput
	if err := decodeJSONBody(r, &raw); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	name, scopes, expiresInDays, purpose, destination, err := ValidateCreateAPIKeyInput(raw, tc.Permissions)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	tok, err := crypto.GenerateAPIKey()
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	scopesJSON, err := json.Marshal(scopes)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	id := db.NewUUIDv7()
	expiresAt := h.now().Add(time.Duration(expiresInDays) * 24 * time.Hour)
	if _, err := tx.Exec(ctx,
		`INSERT INTO api_keys (
			id, organisation_id, name, key_hash, prefix, scopes,
			purpose, destination, created_by_user_id, expires_at
		) VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7, $8, $9, $10)`,
		id, tc.OrganisationID, name, tok.Hash, tok.Prefix, string(scopesJSON),
		purpose, destination, tc.UserID, expiresAt,
	); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "api_key.created",
		ResourceType: "api_key",
		ResourceID:   &id,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data: map[string]any{
				"prefix":      tok.Prefix,
				"purpose":     purpose,
				"destination": destination,
			},
			Allow: []string{"prefix", "purpose", "destination"},
		},
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"id":     id,
		"name":   name,
		"prefix": tok.Prefix,
		"key":    tok.Raw,
	})
}

// DELETE /api/keys/{id} — revoke an API key immediately.
func (h *Handler) handleDeleteAPIKey(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := requirePerm(ctx, string(permissions.PermTenantConfigure))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	id := chi.URLParam(r, "id")
	if !db.IsUUID(id) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var revokedID string
	err = tx.QueryRow(ctx,
		`UPDATE api_keys
		 SET revoked_at = $1, updated_at = $1
		 WHERE organisation_id = $2 AND id = $3 AND revoked_at IS NULL
		 RETURNING id`,
		h.now(), tc.OrganisationID, id,
	).Scan(&revokedID)
	if errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "api_key.revoked",
		ResourceType: "api_key",
		ResourceID:   &id,
		Result:       audit.ResultSuccess,
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func errAPIKeyInvalid() *db.AppError {
	return db.NewAppError(http.StatusUnauthorized, "API_KEY_INVALID", "Unauthorized")
}

// ResolveAPIKey authenticates a `Bearer bp_...` request, enforces IP and per-key
// rate limits under policy, checks revocation/expiry/org status, and returns a
// scoped *db.TenantContext.
func (h *Handler) ResolveAPIKey(ctx context.Context, r *http.Request, policy middleware.RateLimitPolicy) (*db.TenantContext, error) {
	ip := middleware.ClientIPForLimits(r, h.cfg)
	if h.limiter != nil {
		if ok, retry := h.limiter.LimitIP(ctx, policy, ip); !ok {
			return nil, db.ErrRateLimited(retry)
		}
	}

	raw := ParseBearer(r.Header.Get("Authorization"))
	if raw == "" || !crypto.LooksLikeAPIKey(raw) {
		return nil, errAPIKeyInvalid()
	}
	if h.pool == nil {
		return nil, errAPIKeyInvalid()
	}

	keyHash := crypto.SHA256Hex(raw)
	// Resolve routing organisation_id via minimal SECURITY DEFINER helper, then
	// perform all reads and writes under db.ScopeFor(pool, orgID) (RLS-enforced).
	var resolvedOrgID *string
	if err := h.pool.QueryRow(ctx, `SELECT public.blakpath_lookup_api_key_org($1)::text`, keyHash).Scan(&resolvedOrgID); err != nil {
		return nil, err
	}
	if resolvedOrgID == nil || *resolvedOrgID == "" {
		return nil, errAPIKeyInvalid()
	}

	scope := db.ScopeFor(h.pool, *resolvedOrgID)
	var (
		keyID     string
		orgID     string
		scopesRaw []byte
		revokedAt *time.Time
		expiresAt *time.Time
		orgStatus string
	)
	err := scope.QueryRow(ctx,
		`SELECT k.id, k.organisation_id, k.scopes, k.revoked_at, k.expires_at, o.status
		 FROM api_keys k
		 INNER JOIN organisations o ON o.id = k.organisation_id
		 WHERE k.organisation_id = $1 AND k.key_hash = $2
		 LIMIT 1`,
		*resolvedOrgID, keyHash,
	).Scan(&keyID, &orgID, &scopesRaw, &revokedAt, &expiresAt, &orgStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errAPIKeyInvalid()
	}
	if err != nil {
		return nil, err
	}
	if revokedAt != nil {
		return nil, errAPIKeyInvalid()
	}
	if expiresAt != nil && expiresAt.Before(h.now()) {
		return nil, errAPIKeyInvalid()
	}
	switch orgStatus {
	case "draft", "onboarding", "active":
	default:
		return nil, db.ErrForbidden()
	}

	if h.limiter != nil {
		if ok, retry := h.limiter.LimitKey(ctx, policy, keyID); !ok {
			return nil, db.ErrRateLimited(retry)
		}
	}

	// Best-effort last_used_at update; must not fail an authenticated call.
	_, _ = scope.Exec(ctx, `UPDATE api_keys SET last_used_at = $1 WHERE organisation_id = $2 AND id = $3`, h.now(), orgID, keyID)

	var scopeList []string
	if len(scopesRaw) > 0 {
		_ = json.Unmarshal(scopesRaw, &scopeList)
	}
	perms := make(map[string]bool, len(scopeList))
	for _, s := range scopeList {
		if permissions.IsPermission(s) {
			perms[s] = true
		}
	}

	reqID := middleware.GetRequestID(ctx)
	if reqID == "" {
		reqID = db.NewUUIDv7()
	}
	corrID := middleware.GetCorrelationID(ctx)
	if corrID == "" {
		corrID = db.NewUUIDv7()
	}
	clientIP := ""
	if ip != middleware.UnknownClientIP {
		clientIP = ip
	}

	return &db.TenantContext{
		OrganisationID: orgID,
		UserID:         keyID,
		MembershipID:   keyID,
		Permissions:    perms,
		Roles:          []string{"api-key"},
		SessionID:      keyID,
		CorrelationID:  corrID,
		RequestID:      reqID,
		IPAddress:      clientIP,
		UserAgent:      r.UserAgent(),
	}, nil
}
