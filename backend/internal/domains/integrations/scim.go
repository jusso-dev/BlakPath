package integrations

import (
	"context"
	"errors"
	"net/http"
	"net/mail"
	"regexp"
	"strconv"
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

const (
	// SCIMErrorSchema is the RFC 7644 SCIM 2.0 error response schema URI.
	SCIMErrorSchema = "urn:ietf:params:scim:api:messages:2.0:Error"
	// SCIMUserSchema is the RFC 7643 SCIM 2.0 core User schema URI.
	SCIMUserSchema = "urn:ietf:params:scim:schemas:core:2.0:User"
	// SCIMFeatureFlagKey is the optional feature_flags key for SCIM provisioning.
	SCIMFeatureFlagKey = "scim"
)

var (
	baseSCIMRoles = []string{
		"intake-officer",
		"case-officer",
		"genealogy-officer",
		"committee-member",
		"records-officer",
	}
	scimGroupCleanRe = regexp.MustCompile(`[^a-z-]`)
)

// SCIMErrorEnvelope is the RFC 7644 error response returned by /api/scim/v2/* routes.
type SCIMErrorEnvelope struct {
	Schemas   []string `json:"schemas"`
	Status    string   `json:"status"`
	Detail    string   `json:"detail"`
	RequestID string   `json:"requestId,omitempty"`
}

// WriteSCIMError maps err to an RFC 7644 SCIM 2.0 error response.
func WriteSCIMError(w http.ResponseWriter, r *http.Request, err error) {
	reqID := ""
	if r != nil {
		reqID = middleware.GetRequestID(r.Context())
	}
	if reqID == "" {
		reqID = db.NewUUIDv7()
	}
	status := http.StatusInternalServerError
	detail := "Internal error"
	if appErr, ok := db.AsAppError(err); ok {
		if appErr.HTTPStatus != 0 {
			status = appErr.HTTPStatus
		}
		if appErr.Message != "" {
			detail = appErr.Message
		}
		if status == http.StatusTooManyRequests {
			sec := appErr.RetryAfter
			if sec < 1 {
				sec = 1
			}
			s := strconv.Itoa(sec)
			w.Header().Set("Retry-After", s)
			w.Header().Set("X-Retry-After", s)
		}
	}
	middleware.WriteJSON(w, status, SCIMErrorEnvelope{
		Schemas:   []string{SCIMErrorSchema},
		Status:    strconv.Itoa(status),
		Detail:    detail,
		RequestID: reqID,
	})
}

// SCIMCredentialView is the safe representation of a SCIM bearer credential.
type SCIMCredentialView struct {
	ID                     string     `json:"id"`
	Name                   string     `json:"name"`
	Prefix                 string     `json:"prefix"`
	AllowOrganisationAdmin bool       `json:"allowOrganisationAdmin"`
	LastUsedAt             *time.Time `json:"lastUsedAt"`
	ExpiresAt              *time.Time `json:"expiresAt"`
	RevokedAt              *time.Time `json:"revokedAt"`
	CreatedAt              time.Time  `json:"createdAt"`
}

// CreateSCIMCredentialInput is the payload for POST /api/scim/credentials.
type CreateSCIMCredentialInput struct {
	Name                   string `json:"name"`
	AllowOrganisationAdmin bool   `json:"allowOrganisationAdmin"`
	ExpiresInDays          *int   `json:"expiresInDays,omitempty"`
}

// SCIMPrincipal represents an authenticated org-scoped SCIM bearer credential.
type SCIMPrincipal struct {
	OrganisationID         string
	CredentialID           string
	AllowOrganisationAdmin bool
}

// SCIMUserInput is the core + groups SCIM 2.0 User payload accepted from an IdP.
type SCIMUserInput struct {
	UserName string `json:"userName"`
	Active   *bool  `json:"active,omitempty"`
	Name     *struct {
		GivenName  string `json:"givenName,omitempty"`
		FamilyName string `json:"familyName,omitempty"`
		Formatted  string `json:"formatted,omitempty"`
	} `json:"name,omitempty"`
	Groups []struct {
		Display string `json:"display"`
	} `json:"groups,omitempty"`
	Entitlements []struct {
		Value string `json:"value"`
	} `json:"entitlements,omitempty"`
}

// SCIMPatchInput is the RFC 7644 PATCH payload for toggling user active status.
type SCIMPatchInput struct {
	Operations []struct {
		Op    string `json:"op"`
		Path  string `json:"path,omitempty"`
		Value any    `json:"value,omitempty"`
	} `json:"Operations,omitempty"`
	Active   *bool  `json:"active,omitempty"`
	UserName string `json:"userName,omitempty"`
}

// SCIMControllableRoles returns the role slugs a SCIM credential may manage.
func SCIMControllableRoles(allowOrgAdmin bool) []string {
	out := make([]string, 0, len(baseSCIMRoles)+1)
	out = append(out, baseSCIMRoles...)
	if allowOrgAdmin {
		out = append(out, string(permissions.RoleOrganisationAdmin))
	}
	return out
}

// MapSCIMGroupsToRoles maps IdP groups/entitlements to controllable system role slugs.
func MapSCIMGroupsToRoles(in SCIMUserInput, allowOrgAdmin bool) []string {
	allowed := make(map[string]struct{}, len(baseSCIMRoles)+1)
	for _, slug := range SCIMControllableRoles(allowOrgAdmin) {
		allowed[slug] = struct{}{}
	}
	seen := make(map[string]struct{})
	out := make([]string, 0)
	consider := func(raw string) {
		norm := scimGroupCleanRe.ReplaceAllString(strings.ToLower(strings.TrimSpace(raw)), "")
		if !permissions.IsSystemRoleSlug(norm) {
			return
		}
		if _, ok := allowed[norm]; !ok {
			return
		}
		if _, dup := seen[norm]; dup {
			return
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
	}
	for _, g := range in.Groups {
		consider(g.Display)
	}
	for _, e := range in.Entitlements {
		consider(e.Value)
	}
	return out
}

// DiffRoleIDs returns the role IDs to add and remove so current matches desired.
func DiffRoleIDs(current, desired []string) (add, remove []string) {
	curSet := make(map[string]struct{}, len(current))
	for _, id := range current {
		curSet[id] = struct{}{}
	}
	desSet := make(map[string]struct{}, len(desired))
	for _, id := range desired {
		desSet[id] = struct{}{}
		if _, ok := curSet[id]; !ok {
			add = append(add, id)
		}
	}
	for _, id := range current {
		if _, ok := desSet[id]; !ok {
			remove = append(remove, id)
		}
	}
	return add, remove
}

func scimDisplayName(in SCIMUserInput) string {
	if in.Name != nil {
		if f := strings.TrimSpace(in.Name.Formatted); f != "" {
			return f
		}
		var parts []string
		if g := strings.TrimSpace(in.Name.GivenName); g != "" {
			parts = append(parts, g)
		}
		if f := strings.TrimSpace(in.Name.FamilyName); f != "" {
			parts = append(parts, f)
		}
		if len(parts) > 0 {
			return strings.Join(parts, " ")
		}
	}
	return strings.TrimSpace(in.UserName)
}

func validateSCIMUser(in SCIMUserInput) (email string, err error) {
	raw := strings.TrimSpace(in.UserName)
	if len(raw) == 0 || len(raw) > 320 {
		return "", db.ErrValidation()
	}
	parsed, err := mail.ParseAddress(raw)
	if err != nil || parsed.Address != raw {
		return "", db.ErrValidation()
	}
	if in.Name != nil {
		if len(in.Name.GivenName) > 200 || len(in.Name.FamilyName) > 200 || len(in.Name.Formatted) > 400 {
			return "", db.ErrValidation()
		}
	}
	for _, g := range in.Groups {
		if len(g.Display) > 200 {
			return "", db.ErrValidation()
		}
	}
	for _, e := range in.Entitlements {
		if len(e.Value) > 200 {
			return "", db.ErrValidation()
		}
	}
	return strings.ToLower(raw), nil
}

// ---------------------------------------------------------------------------
// SCIM Credential management routes (session-authenticated, tenant:configure)
// ---------------------------------------------------------------------------

// GET /api/scim/credentials — list tenant SCIM credentials (never returns secret/hash).
func (h *Handler) handleListSCIMCredentials(w http.ResponseWriter, r *http.Request) {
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
		`SELECT id, name, prefix, allow_organisation_admin, last_used_at, expires_at, revoked_at, created_at
		 FROM scim_credentials
		 WHERE organisation_id = $1
		 ORDER BY created_at DESC`,
		tc.OrganisationID,
	)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer rows.Close()

	items := make([]SCIMCredentialView, 0)
	for rows.Next() {
		var item SCIMCredentialView
		if err := rows.Scan(
			&item.ID, &item.Name, &item.Prefix, &item.AllowOrganisationAdmin,
			&item.LastUsedAt, &item.ExpiresAt, &item.RevokedAt, &item.CreatedAt,
		); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

// POST /api/scim/credentials — create an org-scoped scim_... bearer token (5m step-up).
func (h *Handler) handleCreateSCIMCredential(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := requirePerm(ctx, string(permissions.PermTenantConfigure))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	var in CreateSCIMCredentialInput
	if err := decodeJSONBody(r, &in); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	name := strings.TrimSpace(in.Name)
	if len(name) == 0 || len(name) > 120 {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	expiresInDays := 365
	if in.ExpiresInDays != nil {
		if *in.ExpiresInDays < 1 || *in.ExpiresInDays > 730 {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		expiresInDays = *in.ExpiresInDays
	}

	tok, err := crypto.GenerateSCIMToken()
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
		`INSERT INTO scim_credentials (
			id, organisation_id, name, token_hash, prefix,
			allow_organisation_admin, created_by_user_id, expires_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		id, tc.OrganisationID, name, tok.Hash, tok.Prefix,
		in.AllowOrganisationAdmin, tc.UserID, expiresAt,
	); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "scim.credential_created",
		ResourceType: "scim_credential",
		ResourceID:   &id,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data: map[string]any{
				"prefix":                 tok.Prefix,
				"allowOrganisationAdmin": in.AllowOrganisationAdmin,
			},
			Allow: []string{"prefix", "allowOrganisationAdmin"},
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
		"id":                     id,
		"name":                   name,
		"prefix":                 tok.Prefix,
		"allowOrganisationAdmin": in.AllowOrganisationAdmin,
		"token":                  tok.Raw,
	})
}

// POST /api/scim/credentials/{id}/rotate — atomically revoke and replace a SCIM credential (5m step-up).
func (h *Handler) handleRotateSCIMCredential(w http.ResponseWriter, r *http.Request) {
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

	tok, err := crypto.GenerateSCIMToken()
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

	now := h.now()
	var (
		prevName          string
		prevAllowOrgAdmin bool
	)
	err = tx.QueryRow(ctx,
		`UPDATE scim_credentials
		 SET revoked_at = $1, updated_at = $1
		 WHERE organisation_id = $2 AND id = $3 AND revoked_at IS NULL
		 RETURNING name, allow_organisation_admin`,
		now, tc.OrganisationID, id,
	).Scan(&prevName, &prevAllowOrgAdmin)
	if errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	newID := db.NewUUIDv7()
	expiresAt := now.Add(365 * 24 * time.Hour)
	if _, err := tx.Exec(ctx,
		`INSERT INTO scim_credentials (
			id, organisation_id, name, token_hash, prefix,
			allow_organisation_admin, created_by_user_id, expires_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		newID, tc.OrganisationID, prevName, tok.Hash, tok.Prefix,
		prevAllowOrgAdmin, tc.UserID, expiresAt,
	); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "scim.credential_rotated",
		ResourceType: "scim_credential",
		ResourceID:   &newID,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data: map[string]any{
				"previousId":             id,
				"prefix":                 tok.Prefix,
				"allowOrganisationAdmin": prevAllowOrgAdmin,
			},
			Allow: []string{"previousId", "prefix", "allowOrganisationAdmin"},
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
		"id":                     newID,
		"name":                   prevName,
		"prefix":                 tok.Prefix,
		"allowOrganisationAdmin": prevAllowOrgAdmin,
		"token":                  tok.Raw,
	})
}

// DELETE /api/scim/credentials/{id} — revoke a SCIM credential immediately (5m step-up).
func (h *Handler) handleDeleteSCIMCredential(w http.ResponseWriter, r *http.Request) {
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

	var prefix string
	err = tx.QueryRow(ctx,
		`UPDATE scim_credentials
		 SET revoked_at = $1, updated_at = $1
		 WHERE organisation_id = $2 AND id = $3 AND revoked_at IS NULL
		 RETURNING prefix`,
		h.now(), tc.OrganisationID, id,
	).Scan(&prefix)
	if errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "scim.credential_revoked",
		ResourceType: "scim_credential",
		ResourceID:   &id,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data:  map[string]any{"prefix": prefix},
			Allow: []string{"prefix"},
		},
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

// ---------------------------------------------------------------------------
// SCIM v2 Provisioning routes: /api/scim/v2/{orgId}/Users
// ---------------------------------------------------------------------------

func (h *Handler) limitSCIMRequest(ctx context.Context, r *http.Request) error {
	if h.limiter == nil {
		return nil
	}
	ip := middleware.ClientIPForLimits(r, h.cfg)
	if ok, retry := h.limiter.LimitIP(ctx, middleware.RequestLimits.SCIM, ip); !ok {
		return db.ErrRateLimited(retry)
	}
	if bearer := ParseBearer(r.Header.Get("Authorization")); bearer != "" {
		if ok, retry := h.limiter.LimitSubject(ctx, middleware.RequestLimits.SCIM, bearer); !ok {
			return db.ErrRateLimited(retry)
		}
	}
	return nil
}

// isSCIMAllowed checks optional feature_flags (`key = 'scim'`). An explicit
// `enabled = false` at platform or org level closes SCIM with 403 Forbidden.
func (h *Handler) isSCIMAllowed(ctx context.Context, orgID string) (bool, error) {
	if h.scimEnabled != nil {
		return h.scimEnabled(ctx, orgID)
	}
	if h.pool == nil {
		return false, nil
	}
	rows, err := db.ScopeFor(h.pool, orgID).Query(ctx,
		`SELECT organisation_id, enabled
		 FROM feature_flags
		 WHERE key = $1 AND (organisation_id IS NULL OR organisation_id = $2)`,
		SCIMFeatureFlagKey, orgID,
	)
	if err != nil {
		return false, err
	}
	defer rows.Close()

	var (
		hasPlatform, platformEnabled bool
		hasOrg, orgEnabled           bool
	)
	for rows.Next() {
		var (
			rowOrgID *string
			enabled  bool
		)
		if err := rows.Scan(&rowOrgID, &enabled); err != nil {
			return false, err
		}
		if rowOrgID == nil {
			hasPlatform = true
			platformEnabled = enabled
		} else if *rowOrgID == orgID {
			hasOrg = true
			orgEnabled = enabled
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	if hasPlatform && !platformEnabled {
		return false, nil
	}
	if hasOrg && !orgEnabled {
		return false, nil
	}
	return true, nil
}

func (h *Handler) authenticateSCIM(ctx context.Context, r *http.Request, pathOrgID string) (*SCIMPrincipal, error) {
	if err := h.limitSCIMRequest(ctx, r); err != nil {
		return nil, err
	}
	if !db.IsUUID(pathOrgID) {
		return nil, db.ErrForbidden()
	}
	allowed, err := h.isSCIMAllowed(ctx, pathOrgID)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, db.ErrForbidden()
	}

	raw := ParseBearer(r.Header.Get("Authorization"))
	if raw == "" || !crypto.LooksLikeSCIMToken(raw) {
		return nil, db.ErrForbidden()
	}
	if h.pool == nil {
		return nil, db.ErrForbidden()
	}

	var (
		credID        string
		credOrgID     string
		allowOrgAdmin bool
		revokedAt     *time.Time
		expiresAt     *time.Time
		orgStatus     string
	)
	// pathOrgID is already validated from the route `/api/scim/v2/{orgId}/Users`
	// and credentials are only accepted when credOrgID == pathOrgID, so scoping
	// the lookup to pathOrgID enforces tenant RLS before credential verification.
	scope := db.ScopeFor(h.pool, pathOrgID)
	err = scope.QueryRow(ctx,
		`SELECT c.id, c.organisation_id, c.allow_organisation_admin, c.revoked_at, c.expires_at, o.status
		 FROM scim_credentials c
		 INNER JOIN organisations o ON o.id = c.organisation_id
		 WHERE c.organisation_id = $1 AND c.token_hash = $2
		 LIMIT 1`,
		pathOrgID, crypto.SHA256Hex(raw),
	).Scan(&credID, &credOrgID, &allowOrgAdmin, &revokedAt, &expiresAt, &orgStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrForbidden()
	}
	if err != nil {
		return nil, err
	}
	if revokedAt != nil {
		return nil, db.ErrForbidden()
	}
	if expiresAt != nil && !expiresAt.After(h.now()) {
		return nil, db.ErrForbidden()
	}
	if credOrgID != pathOrgID || orgStatus != "active" {
		return nil, db.ErrForbidden()
	}

	// Best-effort last_used_at update.
	_, _ = scope.Exec(ctx, `UPDATE scim_credentials SET last_used_at = $1 WHERE organisation_id = $2 AND id = $3`, h.now(), credOrgID, credID)

	return &SCIMPrincipal{
		OrganisationID:         credOrgID,
		CredentialID:           credID,
		AllowOrganisationAdmin: allowOrgAdmin,
	}, nil
}

func lockMembershipAccess(ctx context.Context, tx pgx.Tx, orgID string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "membership-access:"+orgID)
	return err
}

func isOnlyActiveAdministrator(ctx context.Context, tx pgx.Tx, orgID, membershipID string) (bool, error) {
	rows, err := tx.Query(ctx,
		`SELECT DISTINCT m.id
		 FROM memberships m
		 INNER JOIN membership_roles mr ON mr.membership_id = m.id
		 INNER JOIN roles r ON r.id = mr.role_id
		 WHERE m.organisation_id = $1 AND m.status = 'active' AND r.slug = $2`,
		orgID, string(permissions.RoleOrganisationAdmin),
	)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var mid string
		if err := rows.Scan(&mid); err != nil {
			return false, err
		}
		ids = append(ids, mid)
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	return len(ids) == 1 && ids[0] == membershipID, nil
}

type scimSessionQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// ShouldRevokeSessionOnSCIMDeactivate reports whether a session should be revoked
// when SCIM suspends or revokes a user's membership in deactivatedOrgID.
// Sessions active in another organisation are never terminated. Org-less sessions
// (active_organisation_id IS NULL) are only terminated when the user has no other
// active memberships and is not a platform operator.
func ShouldRevokeSessionOnSCIMDeactivate(sessionOrgID *string, deactivatedOrgID string, hasOtherActiveMemberships, isPlatformOperator bool) bool {
	if sessionOrgID != nil && *sessionOrgID != "" {
		return *sessionOrgID == deactivatedOrgID
	}
	return !hasOtherActiveMemberships && !isPlatformOperator
}

// deleteOrgScopedSessions revokes sessions for userID scoped to orgID so
// suspending/revoking in one tenant never drops the user's sessions in unrelated
// organisations. Org-less sessions (active_organisation_id IS NULL) are only
// revoked if the user has no other active memberships and is not a platform operator.
func deleteOrgScopedSessions(ctx context.Context, q scimSessionQuerier, userID, orgID string) ([]string, error) {
	rows, err := q.Query(ctx,
		`DELETE FROM sessions
		 WHERE user_id = $1
		   AND (
		     active_organisation_id = $2
		     OR (
		       active_organisation_id IS NULL
		       AND NOT EXISTS (
		         SELECT 1 FROM public.blakpath_list_user_memberships($1) m
		         WHERE m.organisation_id <> $2 AND m.membership_status = 'active'
		       )
		       AND NOT EXISTS (
		         SELECT 1 FROM users u
		         WHERE u.id = $1 AND u.is_platform_operator = true
		       )
		     )
		   )
		 RETURNING id`,
		userID, orgID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var sid string
		if err := rows.Scan(&sid); err != nil {
			return nil, err
		}
		ids = append(ids, sid)
	}
	return ids, rows.Err()
}

func withdrawPendingInvitationsForSCIM(ctx context.Context, tx pgx.Tx, orgID, userID string, now time.Time) error {
	var email string
	err := tx.QueryRow(ctx, `SELECT email FROM users WHERE id = $1 LIMIT 1`, userID).Scan(&email)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	rows, err := tx.Query(ctx,
		`UPDATE membership_invitations
		 SET status = 'revoked', revoked_at = $1, updated_at = $1
		 WHERE organisation_id = $2 AND LOWER(email) = $3 AND status = 'pending'
		 RETURNING id`,
		now, orgID, strings.ToLower(email),
	)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	role := "scim"
	reason := "membership.access_changed"
	for _, invID := range ids {
		invIDCopy := invID
		if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
			Action:         "membership.invitation_revoked",
			ResourceType:   "membership",
			ResourceID:     &invIDCopy,
			Result:         audit.ResultSuccess,
			Reason:         &reason,
			OrganisationID: &orgID,
			ActingRole:     &role,
		}); err != nil {
			return err
		}
	}
	return nil
}

func auditSCIMSessionRevokes(ctx context.Context, tx pgx.Tx, orgID string, sessionIDs []string) error {
	role := "scim"
	reason := "scim"
	for _, sid := range sessionIDs {
		sidCopy := sid
		if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
			Action:         "session.revoked",
			ResourceType:   "session",
			ResourceID:     &sidCopy,
			Result:         audit.ResultSuccess,
			Reason:         &reason,
			OrganisationID: &orgID,
			ActingRole:     &role,
		}); err != nil {
			return err
		}
	}
	return nil
}

func replaceSCIMRoles(ctx context.Context, tx pgx.Tx, orgID, membershipID, membershipStatus string, desiredSlugs []string, allowOrgAdmin bool) (added, removed []string, err error) {
	controllable := SCIMControllableRoles(allowOrgAdmin)
	rows, err := tx.Query(ctx,
		`SELECT id, slug, organisation_id
		 FROM roles
		 WHERE organisation_id = $1 OR (organisation_id IS NULL AND is_system = true)`,
		orgID,
	)
	if err != nil {
		return nil, nil, err
	}
	bySlug := make(map[string]string)
	bySlugOrgOwned := make(map[string]bool)
	allIDsBySlug := make(map[string][]string)
	slugByID := make(map[string]string)
	for rows.Next() {
		var (
			rid      string
			slug     string
			rowOrgID *string
		)
		if err := rows.Scan(&rid, &slug, &rowOrgID); err != nil {
			rows.Close()
			return nil, nil, err
		}
		slugByID[rid] = slug
		allIDsBySlug[slug] = append(allIDsBySlug[slug], rid)
		isOrgOwned := rowOrgID != nil
		if isOrgOwned || !bySlugOrgOwned[slug] {
			bySlug[slug] = rid
			if isOrgOwned {
				bySlugOrgOwned[slug] = true
			}
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}

	var controllableIDs []string
	for _, slug := range controllable {
		controllableIDs = append(controllableIDs, allIDsBySlug[slug]...)
	}
	if len(controllableIDs) == 0 {
		return nil, nil, nil
	}

	curRows, err := tx.Query(ctx,
		`SELECT role_id FROM membership_roles
		 WHERE membership_id = $1 AND role_id = ANY($2::uuid[])`,
		membershipID, controllableIDs,
	)
	if err != nil {
		return nil, nil, err
	}
	var currentIDs []string
	for curRows.Next() {
		var rid string
		if err := curRows.Scan(&rid); err != nil {
			curRows.Close()
			return nil, nil, err
		}
		currentIDs = append(currentIDs, rid)
	}
	curRows.Close()
	if err := curRows.Err(); err != nil {
		return nil, nil, err
	}

	desiredSet := make(map[string]struct{})
	for _, slug := range desiredSlugs {
		if rid, ok := bySlug[slug]; ok {
			desiredSet[rid] = struct{}{}
		}
	}
	// Protect the last active organisation-admin from losing admin role.
	if adminRoleID, ok := bySlug[string(permissions.RoleOrganisationAdmin)]; ok && membershipStatus == "active" {
		hasAdmin := false
		for _, cid := range currentIDs {
			if cid == adminRoleID {
				hasAdmin = true
				break
			}
		}
		_, wantsAdmin := desiredSet[adminRoleID]
		if hasAdmin && !wantsAdmin {
			only, err := isOnlyActiveAdministrator(ctx, tx, orgID, membershipID)
			if err != nil {
				return nil, nil, err
			}
			if only {
				desiredSet[adminRoleID] = struct{}{}
			}
		}
	}

	desiredIDs := make([]string, 0, len(desiredSet))
	for id := range desiredSet {
		desiredIDs = append(desiredIDs, id)
	}

	addIDs, removeIDs := DiffRoleIDs(currentIDs, desiredIDs)
	if len(removeIDs) > 0 {
		if _, err := tx.Exec(ctx,
			`DELETE FROM membership_roles
			 WHERE membership_id = $1 AND role_id = ANY($2::uuid[])`,
			membershipID, removeIDs,
		); err != nil {
			return nil, nil, err
		}
	}
	for _, rid := range addIDs {
		if _, err := tx.Exec(ctx,
			`INSERT INTO membership_roles (id, membership_id, role_id)
			 VALUES ($1, $2, $3)
			 ON CONFLICT (membership_id, role_id) DO NOTHING`,
			db.NewUUIDv7(), membershipID, rid,
		); err != nil {
			return nil, nil, err
		}
	}
	for _, rid := range addIDs {
		if slug, ok := slugByID[rid]; ok {
			added = append(added, slug)
		} else {
			added = append(added, rid)
		}
	}
	for _, rid := range removeIDs {
		if slug, ok := slugByID[rid]; ok {
			removed = append(removed, slug)
		} else {
			removed = append(removed, rid)
		}
	}
	return added, removed, nil
}

// POST /api/scim/v2/{orgId}/Users — provision or update a user membership.
func (h *Handler) handleSCIMPostUsers(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	orgID := chi.URLParam(r, "orgId")
	principal, err := h.authenticateSCIM(ctx, r, orgID)
	if err != nil {
		WriteSCIMError(w, r, err)
		return
	}

	var in SCIMUserInput
	if err := decodeJSONBody(r, &in); err != nil {
		WriteSCIMError(w, r, err)
		return
	}
	email, err := validateSCIMUser(in)
	if err != nil {
		WriteSCIMError(w, r, err)
		return
	}

	nextStatus := "active"
	if in.Active != nil && !*in.Active {
		nextStatus = "suspended"
	}
	desiredSlugs := MapSCIMGroupsToRoles(in, principal.AllowOrganisationAdmin)

	var foundUserID string
	err = h.pool.QueryRow(ctx, `SELECT id FROM users WHERE LOWER(email) = $1 LIMIT 1`, email).Scan(&foundUserID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		WriteSCIMError(w, r, err)
		return
	}
	userID := foundUserID
	if userID == "" {
		userID = db.NewUUIDv7()
	}

	scope := db.ScopeFor(h.pool, principal.OrganisationID)
	tx, err := scope.Begin(ctx)
	if err != nil {
		WriteSCIMError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockMembershipAccess(ctx, tx, principal.OrganisationID); err != nil {
		WriteSCIMError(w, r, err)
		return
	}

	var (
		existingMembershipID string
		existingStatus       string
		hasExisting          bool
	)
	if foundUserID != "" {
		err = tx.QueryRow(ctx,
			`SELECT id, status FROM memberships WHERE organisation_id = $1 AND user_id = $2 LIMIT 1`,
			principal.OrganisationID, foundUserID,
		).Scan(&existingMembershipID, &existingStatus)
		if err == nil {
			hasExisting = true
		} else if !errors.Is(err, pgx.ErrNoRows) {
			WriteSCIMError(w, r, err)
			return
		}
	}

	if hasExisting && existingStatus == "revoked" {
		_ = tx.Rollback(ctx)
		role := "scim"
		reason := "scim"
		_, _ = audit.RecordAudit(ctx, h.pool, audit.EventInput{
			Action:         "membership.reinstated",
			ResourceType:   "membership",
			ResourceID:     &existingMembershipID,
			Result:         audit.ResultDenied,
			Reason:         &reason,
			OrganisationID: &principal.OrganisationID,
			ActingRole:     &role,
		})
		WriteSCIMError(w, r, db.ErrForbidden())
		return
	}

	if foundUserID == "" {
		if _, err := tx.Exec(ctx,
			`INSERT INTO users (id, name, email, email_verified) VALUES ($1, $2, $3, true)`,
			userID, scimDisplayName(in), email,
		); err != nil {
			WriteSCIMError(w, r, err)
			return
		}
	}

	if hasExisting && existingStatus == "active" && nextStatus != "active" {
		only, err := isOnlyActiveAdministrator(ctx, tx, principal.OrganisationID, existingMembershipID)
		if err != nil {
			WriteSCIMError(w, r, err)
			return
		}
		if only {
			WriteSCIMError(w, r, db.ErrForbidden())
			return
		}
	}

	membershipID := existingMembershipID
	if hasExisting {
		if _, err := tx.Exec(ctx,
			`UPDATE memberships SET status = $1, updated_at = $2 WHERE id = $3`,
			nextStatus, h.now(), membershipID,
		); err != nil {
			WriteSCIMError(w, r, err)
			return
		}
	} else {
		membershipID = db.NewUUIDv7()
		if _, err := tx.Exec(ctx,
			`INSERT INTO memberships (id, organisation_id, user_id, status) VALUES ($1, $2, $3, $4)`,
			membershipID, principal.OrganisationID, userID, nextStatus,
		); err != nil {
			WriteSCIMError(w, r, err)
			return
		}
	}

	if err := withdrawPendingInvitationsForSCIM(ctx, tx, principal.OrganisationID, userID, h.now()); err != nil {
		WriteSCIMError(w, r, err)
		return
	}

	added, removed, err := replaceSCIMRoles(
		ctx, tx, principal.OrganisationID, membershipID, nextStatus, desiredSlugs, principal.AllowOrganisationAdmin,
	)
	if err != nil {
		WriteSCIMError(w, r, err)
		return
	}

	if nextStatus == "suspended" {
		revokedSessions, err := deleteOrgScopedSessions(ctx, tx, userID, principal.OrganisationID)
		if err != nil {
			WriteSCIMError(w, r, err)
			return
		}
		if err := auditSCIMSessionRevokes(ctx, tx, principal.OrganisationID, revokedSessions); err != nil {
			WriteSCIMError(w, r, err)
			return
		}
	}

	role := "scim"
	reason := "scim"
	for _, slug := range removed {
		if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
			Action:         "membership.role_removed",
			ResourceType:   "membership",
			ResourceID:     &membershipID,
			Result:         audit.ResultSuccess,
			Reason:         &reason,
			OrganisationID: &principal.OrganisationID,
			ActingRole:     &role,
			After: &audit.MetaInput{
				Data:  map[string]any{"role": slug, "scimAuthId": principal.CredentialID},
				Allow: []string{"role", "scimAuthId"},
			},
		}); err != nil {
			WriteSCIMError(w, r, err)
			return
		}
	}
	for _, slug := range added {
		if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
			Action:         "membership.role_assigned",
			ResourceType:   "membership",
			ResourceID:     &membershipID,
			Result:         audit.ResultSuccess,
			Reason:         &reason,
			OrganisationID: &principal.OrganisationID,
			ActingRole:     &role,
			After: &audit.MetaInput{
				Data:  map[string]any{"role": slug, "scimAuthId": principal.CredentialID},
				Allow: []string{"role", "scimAuthId"},
			},
		}); err != nil {
			WriteSCIMError(w, r, err)
			return
		}
	}

	if hasExisting && existingStatus != nextStatus {
		act := "membership.suspended"
		if nextStatus == "active" {
			act = "membership.reinstated"
		}
		if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
			Action:         act,
			ResourceType:   "membership",
			ResourceID:     &membershipID,
			Result:         audit.ResultSuccess,
			Reason:         &reason,
			OrganisationID: &principal.OrganisationID,
			ActingRole:     &role,
		}); err != nil {
			WriteSCIMError(w, r, err)
			return
		}
	}
	if !hasExisting {
		provReason := "scim.provision"
		if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
			Action:         "membership.invitation_accepted",
			ResourceType:   "membership",
			ResourceID:     &membershipID,
			Result:         audit.ResultSuccess,
			Reason:         &provReason,
			OrganisationID: &principal.OrganisationID,
			ActingRole:     &role,
			After: &audit.MetaInput{
				Data:  map[string]any{"scimAuthId": principal.CredentialID, "status": nextStatus},
				Allow: []string{"scimAuthId", "status"},
			},
		}); err != nil {
			WriteSCIMError(w, r, err)
			return
		}
	}

	if err := tx.Commit(ctx); err != nil {
		WriteSCIMError(w, r, err)
		return
	}

	middleware.WriteJSON(w, http.StatusCreated, map[string]any{
		"schemas":  []string{SCIMUserSchema},
		"id":       membershipID,
		"userName": email,
		"active":   nextStatus == "active",
	})
}

// PATCH /api/scim/v2/{orgId}/Users — update active flag (suspend or reinstate).
func (h *Handler) handleSCIMPatchUsers(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	orgID := chi.URLParam(r, "orgId")
	principal, err := h.authenticateSCIM(ctx, r, orgID)
	if err != nil {
		WriteSCIMError(w, r, err)
		return
	}

	var in SCIMPatchInput
	if err := decodeJSONBody(r, &in); err != nil {
		WriteSCIMError(w, r, err)
		return
	}

	userName := strings.TrimSpace(in.UserName)
	var activeVal *bool
	if in.Active != nil {
		activeVal = in.Active
	} else {
		for _, op := range in.Operations {
			if strings.EqualFold(op.Op, "replace") {
				if m, ok := op.Value.(map[string]any); ok {
					if v, ok := m["active"].(bool); ok {
						b := v
						activeVal = &b
						break
					}
				} else if strings.EqualFold(op.Path, "active") {
					if v, ok := op.Value.(bool); ok {
						b := v
						activeVal = &b
						break
					}
				}
			}
		}
	}
	if userName == "" || activeVal == nil {
		WriteSCIMError(w, r, db.ErrValidation())
		return
	}
	email := strings.ToLower(userName)
	active := *activeVal

	var userID string
	err = h.pool.QueryRow(ctx, `SELECT id FROM users WHERE LOWER(email) = $1 LIMIT 1`, email).Scan(&userID)
	if errors.Is(err, pgx.ErrNoRows) {
		WriteSCIMError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		WriteSCIMError(w, r, err)
		return
	}

	scope := db.ScopeFor(h.pool, principal.OrganisationID)
	tx, err := scope.Begin(ctx)
	if err != nil {
		WriteSCIMError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockMembershipAccess(ctx, tx, principal.OrganisationID); err != nil {
		WriteSCIMError(w, r, err)
		return
	}

	var (
		membershipID string
		curStatus    string
	)
	err = tx.QueryRow(ctx,
		`SELECT id, status FROM memberships WHERE organisation_id = $1 AND user_id = $2 LIMIT 1`,
		principal.OrganisationID, userID,
	).Scan(&membershipID, &curStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		WriteSCIMError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		WriteSCIMError(w, r, err)
		return
	}

	if curStatus == "revoked" && active {
		_ = tx.Rollback(ctx)
		role := "scim"
		reason := "scim"
		_, _ = audit.RecordAudit(ctx, h.pool, audit.EventInput{
			Action:         "membership.reinstated",
			ResourceType:   "membership",
			ResourceID:     &membershipID,
			Result:         audit.ResultDenied,
			Reason:         &reason,
			OrganisationID: &principal.OrganisationID,
			ActingRole:     &role,
		})
		WriteSCIMError(w, r, db.ErrForbidden())
		return
	}

	if !active {
		only, err := isOnlyActiveAdministrator(ctx, tx, principal.OrganisationID, membershipID)
		if err != nil {
			WriteSCIMError(w, r, err)
			return
		}
		if only {
			WriteSCIMError(w, r, db.ErrForbidden())
			return
		}
	}

	nextStatus := "suspended"
	if active {
		nextStatus = "active"
	}
	changed := curStatus != "revoked" && curStatus != nextStatus
	if changed {
		if _, err := tx.Exec(ctx,
			`UPDATE memberships SET status = $1, updated_at = $2 WHERE id = $3`,
			nextStatus, h.now(), membershipID,
		); err != nil {
			WriteSCIMError(w, r, err)
			return
		}
		if err := withdrawPendingInvitationsForSCIM(ctx, tx, principal.OrganisationID, userID, h.now()); err != nil {
			WriteSCIMError(w, r, err)
			return
		}
	}

	if !active {
		revokedSessions, err := deleteOrgScopedSessions(ctx, tx, userID, principal.OrganisationID)
		if err != nil {
			WriteSCIMError(w, r, err)
			return
		}
		if err := auditSCIMSessionRevokes(ctx, tx, principal.OrganisationID, revokedSessions); err != nil {
			WriteSCIMError(w, r, err)
			return
		}
	}

	if changed {
		role := "scim"
		reason := "scim"
		act := "membership.suspended"
		if active {
			act = "membership.reinstated"
		}
		if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
			Action:         act,
			ResourceType:   "membership",
			ResourceID:     &membershipID,
			Result:         audit.ResultSuccess,
			Reason:         &reason,
			OrganisationID: &principal.OrganisationID,
			ActingRole:     &role,
		}); err != nil {
			WriteSCIMError(w, r, err)
			return
		}
	}

	if err := tx.Commit(ctx); err != nil {
		WriteSCIMError(w, r, err)
		return
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"userName": userName,
		"active":   active,
	})
}

// DELETE /api/scim/v2/{orgId}/Users?userName=... — revoke membership & org-scoped sessions.
func (h *Handler) handleSCIMDeleteUsers(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	orgID := chi.URLParam(r, "orgId")
	principal, err := h.authenticateSCIM(ctx, r, orgID)
	if err != nil {
		WriteSCIMError(w, r, err)
		return
	}

	userName := strings.TrimSpace(r.URL.Query().Get("userName"))
	if userName == "" {
		WriteSCIMError(w, r, db.ErrValidation())
		return
	}
	email := strings.ToLower(userName)

	var userID string
	err = h.pool.QueryRow(ctx, `SELECT id FROM users WHERE LOWER(email) = $1 LIMIT 1`, email).Scan(&userID)
	if errors.Is(err, pgx.ErrNoRows) {
		WriteSCIMError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		WriteSCIMError(w, r, err)
		return
	}

	scope := db.ScopeFor(h.pool, principal.OrganisationID)
	tx, err := scope.Begin(ctx)
	if err != nil {
		WriteSCIMError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockMembershipAccess(ctx, tx, principal.OrganisationID); err != nil {
		WriteSCIMError(w, r, err)
		return
	}

	var (
		membershipID string
		curStatus    string
	)
	err = tx.QueryRow(ctx,
		`SELECT id, status FROM memberships WHERE organisation_id = $1 AND user_id = $2 LIMIT 1`,
		principal.OrganisationID, userID,
	).Scan(&membershipID, &curStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		WriteSCIMError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		WriteSCIMError(w, r, err)
		return
	}

	only, err := isOnlyActiveAdministrator(ctx, tx, principal.OrganisationID, membershipID)
	if err != nil {
		WriteSCIMError(w, r, err)
		return
	}
	if only {
		WriteSCIMError(w, r, db.ErrForbidden())
		return
	}

	if curStatus != "revoked" {
		if _, err := tx.Exec(ctx,
			`UPDATE memberships SET status = 'revoked', updated_at = $1 WHERE id = $2`,
			h.now(), membershipID,
		); err != nil {
			WriteSCIMError(w, r, err)
			return
		}
		if err := withdrawPendingInvitationsForSCIM(ctx, tx, principal.OrganisationID, userID, h.now()); err != nil {
			WriteSCIMError(w, r, err)
			return
		}
	}

	revokedSessions, err := deleteOrgScopedSessions(ctx, tx, userID, principal.OrganisationID)
	if err != nil {
		WriteSCIMError(w, r, err)
		return
	}
	if err := auditSCIMSessionRevokes(ctx, tx, principal.OrganisationID, revokedSessions); err != nil {
		WriteSCIMError(w, r, err)
		return
	}

	if curStatus != "revoked" {
		role := "scim"
		reason := "scim"
		if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
			Action:         "membership.revoked",
			ResourceType:   "membership",
			ResourceID:     &membershipID,
			Result:         audit.ResultSuccess,
			Reason:         &reason,
			OrganisationID: &principal.OrganisationID,
			ActingRole:     &role,
		}); err != nil {
			WriteSCIMError(w, r, err)
			return
		}
	}

	if err := tx.Commit(ctx); err != nil {
		WriteSCIMError(w, r, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}
