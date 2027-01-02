package tenancy

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
)

var orgSlugPattern = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

type userMembershipDTO struct {
	OrganisationID   string `json:"organisationId"`
	OrganisationName string `json:"organisationName"`
	Slug             string `json:"slug"`
	Status           string `json:"status"`
}

func (h *Handler) handleListOrganisations(w http.ResponseWriter, r *http.Request) {
	sess, ok := middleware.GetAuthSession(r.Context())
	if !ok {
		middleware.WriteError(w, r, db.ErrUnauthorized())
		return
	}

	rows, err := h.Pool.Query(r.Context(), `
		SELECT m.organisation_id, o.legal_name, o.trading_name, o.slug, m.membership_status
		FROM public.blakpath_list_user_memberships($1) m
		INNER JOIN organisations o ON o.id = m.organisation_id
		WHERE m.membership_status = 'active'
		  AND o.status IN ('draft', 'onboarding', 'active')
		ORDER BY o.legal_name ASC
	`, sess.UserID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer rows.Close()

	orgs := make([]userMembershipDTO, 0)
	for rows.Next() {
		var orgID, legalName, slug, status string
		var tradingName *string
		if err := rows.Scan(&orgID, &legalName, &tradingName, &slug, &status); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		name := legalName
		if tradingName != nil && strings.TrimSpace(*tradingName) != "" {
			name = *tradingName
		}
		orgs = append(orgs, userMembershipDTO{
			OrganisationID:   orgID,
			OrganisationName: name,
			Slug:             slug,
			Status:           status,
		})
	}
	if err := rows.Err(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"organisations": orgs})
}

func (h *Handler) handleSetActiveOrganisation(w http.ResponseWriter, r *http.Request) {
	sess, ok := middleware.GetAuthSession(r.Context())
	if !ok {
		middleware.WriteError(w, r, db.ErrUnauthorized())
		return
	}

	var req struct {
		OrganisationID string `json:"organisationId"`
	}
	if err := decodeJSON(r, &req); err != nil || !db.IsUUID(req.OrganisationID) {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}

	ctx := r.Context()
	// DB-verify active membership + operational organisation before writing advisory org ID.
	var orgStatus string
	err := db.ScopeFor(h.Pool, req.OrganisationID).QueryRow(ctx, `
		SELECT o.status
		FROM memberships m
		INNER JOIN organisations o ON o.id = m.organisation_id
		WHERE m.user_id = $1 AND m.organisation_id = $2 AND m.status = 'active'
		LIMIT 1
	`, sess.UserID, req.OrganisationID).Scan(&orgStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if orgStatus != "draft" && orgStatus != "onboarding" && orgStatus != "active" {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	if _, err := h.Pool.Exec(ctx, `
		UPDATE sessions SET active_organisation_id = $1, updated_at = $2 WHERE id = $3
	`, req.OrganisationID, h.now(), sess.ID); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	expireSessionDataCookies(w)
	middleware.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *Handler) handleStartPublicApplication(w http.ResponseWriter, r *http.Request) {
	sess, ok := middleware.GetAuthSession(r.Context())
	if !ok {
		middleware.WriteError(w, r, db.ErrUnauthorized())
		return
	}

	var req struct {
		Slug          string `json:"slug"`
		ApplicantName string `json:"applicantName"`
	}
	if err := decodeJSON(r, &req); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	slug := strings.TrimSpace(req.Slug)
	applicantName := strings.TrimSpace(req.ApplicantName)
	if len(slug) < 1 || len(slug) > 80 || !orgSlugPattern.MatchString(slug) || len(applicantName) < 1 || len(applicantName) > 200 {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}

	ctx := r.Context()
	var orgID string
	err := h.Pool.QueryRow(ctx, `
		SELECT id
		FROM organisations
		WHERE slug = $1 AND status = 'active' AND public_applications_open = true
		LIMIT 1
	`, slug).Scan(&orgID)
	if errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	// Resolve tenant context explicitly for the target organisation.
	scopedSess := *sess
	scopedSess.ActiveOrganisationID = &orgID
	tc, err := h.Authenticator.ResolveTenantContext(ctx, r, &scopedSess)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if !tc.HasPermission(string(permissions.PermApplicationCreate)) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	tctx := db.WithTenantContext(ctx, tc)

	appID := db.NewUUIDv7()
	now := h.now()
	hexTail := strings.ToUpper(strings.ReplaceAll(appID, "-", ""))
	if len(hexTail) > 6 {
		hexTail = hexTail[len(hexTail)-6:]
	}
	reference := fmt.Sprintf("APP-%d-%s", now.Year(), hexTail)

	sealedName, err := h.TenantCrypto.SealField(tctx, orgID, "applications", "applicant_name", appID, applicantName)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	bidxKey, err := h.TenantCrypto.BlindIndexKey(tctx, orgID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer crypto.ZeroBytes(bidxKey)

	refBidx := crypto.BlindIndex(bidxKey, reference)
	nameBidx := crypto.BlindIndex(bidxKey, applicantName)
	nameTokenBidx := crypto.BlindIndexTokens(bidxKey, applicantName)

	tx, err := db.ScopeFor(h.Pool, orgID).Begin(tctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(tctx) }()

	// Re-check public_applications_open inside the transaction.
	var stillOpen bool
	if err := tx.QueryRow(tctx, `
		SELECT (status = 'active' AND public_applications_open = true)
		FROM organisations WHERE id = $1 LIMIT 1
	`, orgID).Scan(&stillOpen); err != nil || !stillOpen {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	_, err = tx.Exec(tctx, `
		INSERT INTO applications (
			id, organisation_id, reference, reference_bidx, applicant_user_id,
			applicant_name, applicant_name_bidx, applicant_name_token_bidx,
			status, priority, created_by_user_id, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'draft', 'normal', $9, $10, $10)
	`, appID, orgID, reference, refBidx, tc.UserID, sealedName, nameBidx, nameTokenBidx, tc.UserID, now)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	_, err = tx.Exec(tctx, `
		INSERT INTO application_status_history (
			id, organisation_id, application_id, from_status, to_status,
			action, actor_user_id, created_at
		) VALUES ($1, $2, $3, NULL, 'draft', 'create', $4, $5)
	`, db.NewUUIDv7(), orgID, appID, tc.UserID, now)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	_, err = audit.RecordAudit(tctx, tx, audit.EventInput{
		Action:       "application.created",
		ResourceType: "application",
		ResourceID:   &appID,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data: map[string]any{
				"reference": reference,
				"status":    "draft",
				"priority":  "normal",
				"clientId":  nil,
			},
			Allow: []string{"reference", "status", "priority", "clientId"},
		},
	})
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if err := tx.Commit(tctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	middleware.WriteJSON(w, http.StatusCreated, map[string]any{
		"application": map[string]string{
			"id":             appID,
			"reference":      reference,
			"organisationId": orgID,
		},
	})
}

func (h *Handler) handleGetSessionPolicy(w http.ResponseWriter, r *http.Request) {
	tc, err := requirePerm(r.Context(), permissions.PermTenantConfigure)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	var sec int
	err = db.ScopeFor(h.Pool, tc.OrganisationID).QueryRow(r.Context(), `
		SELECT staff_idle_timeout_seconds
		FROM organisation_settings
		WHERE organisation_id = $1
		LIMIT 1
	`, tc.OrganisationID).Scan(&sec)
	if errors.Is(err, pgx.ErrNoRows) {
		sec = middleware.StaffIdleTimeoutDefaultSeconds
	} else if err != nil {
		middleware.WriteError(w, r, err)
		return
	} else {
		sec = middleware.ResolveStaffIdleTimeoutSeconds(&sec)
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]int{"idleTimeoutSeconds": sec})
}

func (h *Handler) handlePatchSessionPolicy(w http.ResponseWriter, r *http.Request) {
	tc, err := requirePerm(r.Context(), permissions.PermTenantConfigure)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	_, scope, err := requireWritableScope(r.Context(), h.Pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	var req struct {
		IdleTimeoutMinutes *int `json:"idleTimeoutMinutes"`
	}
	if err := decodeJSON(r, &req); err != nil || req.IdleTimeoutMinutes == nil {
		middleware.WriteError(w, r, db.ErrInvalidRequest())
		return
	}
	mins := *req.IdleTimeoutMinutes
	if mins < 30 || mins > 60 {
		middleware.WriteError(w, r, db.ErrInvalidRequest())
		return
	}
	sec := mins * 60
	now := h.now()
	_, err = scope.Exec(r.Context(), `
		INSERT INTO organisation_settings (id, organisation_id, staff_idle_timeout_seconds, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $4)
		ON CONFLICT (organisation_id) DO UPDATE
		SET staff_idle_timeout_seconds = EXCLUDED.staff_idle_timeout_seconds,
		    updated_at = EXCLUDED.updated_at
	`, db.NewUUIDv7(), tc.OrganisationID, sec, now)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]int{"idleTimeoutSeconds": sec})
}
