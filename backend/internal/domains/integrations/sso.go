package integrations

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
)

// SSOProviderView represents a tenant OIDC SSO binding row.
type SSOProviderView struct {
	ID             string    `json:"id"`
	OrganisationID string    `json:"organisationId"`
	ProviderKey    string    `json:"providerKey"`
	Issuer         string    `json:"issuer"`
	ClientID       string    `json:"clientId"`
	Domain         string    `json:"domain"`
	Enabled        bool      `json:"enabled"`
	CreatedAt      time.Time `json:"createdAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
}

// CreateSSOProviderInput is the request payload for POST /api/sso/providers.
type CreateSSOProviderInput struct {
	ProviderKey string `json:"providerKey"`
	Issuer      string `json:"issuer"`
	ClientID    string `json:"clientId"`
	Domain      string `json:"domain"`
}

// PatchSSOProviderInput is the request payload for PATCH /api/sso/providers/{id}.
type PatchSSOProviderInput struct {
	Enabled *bool `json:"enabled"`
}

// ValidateCreateSSOProviderInput validates providerKey, HTTPS non-private-IP
// issuer (including single-tenant Entra enforcement), clientId, and domain.
func ValidateCreateSSOProviderInput(ctx context.Context, in CreateSSOProviderInput, denyCIDRs string, resolver HostResolver) (providerKey, issuer, clientID, domain string, err error) {
	providerKey = strings.TrimSpace(in.ProviderKey)
	if len(providerKey) == 0 || len(providerKey) > 100 {
		return "", "", "", "", db.ErrValidation()
	}
	clientID = strings.TrimSpace(in.ClientID)
	if len(clientID) == 0 || len(clientID) > 300 {
		return "", "", "", "", db.ErrValidation()
	}
	domain = strings.ToLower(strings.TrimSpace(in.Domain))
	if !IsValidDomain(domain) {
		return "", "", "", "", db.ErrValidation()
	}
	issuer = strings.TrimSpace(in.Issuer)
	if err := ValidateSSOIssuer(issuer, providerKey, denyCIDRs); err != nil {
		return "", "", "", "", db.ErrValidation()
	}
	if resolver != nil {
		if _, err := AssertPublicHTTPSDestination(ctx, issuer, denyCIDRs, resolver); err != nil {
			return "", "", "", "", db.ErrValidation()
		}
	}
	return providerKey, issuer, clientID, domain, nil
}

// GET /api/sso/providers — list tenant SSO bindings (`tenant:configure`).
func (h *Handler) handleListSSOProviders(w http.ResponseWriter, r *http.Request) {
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
		`SELECT id, organisation_id, provider_key, issuer, client_id, domain, enabled, created_at, updated_at
		 FROM organisation_sso_providers
		 WHERE organisation_id = $1
		 ORDER BY provider_key ASC`,
		tc.OrganisationID,
	)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer rows.Close()

	providers := make([]SSOProviderView, 0)
	for rows.Next() {
		var p SSOProviderView
		if err := rows.Scan(
			&p.ID, &p.OrganisationID, &p.ProviderKey, &p.Issuer,
			&p.ClientID, &p.Domain, &p.Enabled, &p.CreatedAt, &p.UpdatedAt,
		); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		providers = append(providers, p)
	}
	if err := rows.Err(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"providers": providers})
}

// POST /api/sso/providers — create a disabled SSO binding (5m step-up).
func (h *Handler) handleCreateSSOProvider(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := requirePerm(ctx, string(permissions.PermTenantConfigure))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	var in CreateSSOProviderInput
	if err := decodeJSONBody(r, &in); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	providerKey, issuer, clientID, domain, err := ValidateCreateSSOProviderInput(
		ctx, in, h.denyCIDRs(), h.hostResolver,
	)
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
	var created SSOProviderView
	if err := tx.QueryRow(ctx,
		`INSERT INTO organisation_sso_providers (
			id, organisation_id, provider_key, issuer, client_id, domain, enabled
		) VALUES ($1, $2, $3, $4, $5, $6, false)
		RETURNING id, organisation_id, provider_key, issuer, client_id, domain, enabled, created_at, updated_at`,
		id, tc.OrganisationID, providerKey, issuer, clientID, domain,
	).Scan(
		&created.ID, &created.OrganisationID, &created.ProviderKey, &created.Issuer,
		&created.ClientID, &created.Domain, &created.Enabled, &created.CreatedAt, &created.UpdatedAt,
	); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			middleware.WriteError(w, r, db.ErrConflict())
			return
		}
		middleware.WriteError(w, r, err)
		return
	}

	reason := "sso.binding_created"
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "admin.settings_updated",
		ResourceType: "organisation",
		ResourceID:   &tc.OrganisationID,
		Result:       audit.ResultSuccess,
		Reason:       &reason,
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	middleware.WriteJSON(w, http.StatusCreated, map[string]any{"provider": created})
}

// PATCH /api/sso/providers/{id} — enable or disable an SSO binding (5m step-up).
// Enabling requires that the binding's domain is verified in organisation_domains.
func (h *Handler) handlePatchSSOProvider(w http.ResponseWriter, r *http.Request) {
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

	var in PatchSSOProviderInput
	if err := decodeJSONBody(r, &in); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if in.Enabled == nil {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	enabled := *in.Enabled

	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	var (
		bindingOrgID  string
		bindingDomain string
	)
	err = scope.QueryRow(ctx,
		`SELECT organisation_id, domain
		 FROM organisation_sso_providers
		 WHERE organisation_id = $1 AND id = $2
		 LIMIT 1`,
		tc.OrganisationID, id,
	).Scan(&bindingOrgID, &bindingDomain)
	if errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if enabled {
		var verified bool
		err = scope.QueryRow(ctx,
			`SELECT EXISTS (
				SELECT 1 FROM organisation_domains
				WHERE organisation_id = $1 AND domain = $2 AND verified = true
			)`,
			tc.OrganisationID, bindingDomain,
		).Scan(&verified)
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		if !verified {
			middleware.WriteError(w, r, db.ErrForbidden())
			return
		}
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var (
		updatedID    string
		providerKey  string
		domain       string
		updatedState bool
	)
	err = tx.QueryRow(ctx,
		`UPDATE organisation_sso_providers
		 SET enabled = $1, updated_at = $2
		 WHERE organisation_id = $3 AND id = $4
		 RETURNING id, provider_key, domain, enabled`,
		enabled, h.now(), tc.OrganisationID, id,
	).Scan(&updatedID, &providerKey, &domain, &updatedState)
	if errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	reason := "sso.binding_disabled"
	if enabled {
		reason = "sso.binding_enabled"
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "admin.settings_updated",
		ResourceType: "organisation",
		ResourceID:   &tc.OrganisationID,
		Result:       audit.ResultSuccess,
		Reason:       &reason,
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"provider": map[string]any{
			"id":          updatedID,
			"providerKey": providerKey,
			"domain":      domain,
			"enabled":     updatedState,
		},
	})
}
