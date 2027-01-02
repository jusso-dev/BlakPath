package pagedata

import (
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
)

const publicKeyUnavailableMessage = "This page can't be shown right now. The organisation's encryption key is unavailable. Contact the organisation."

func (h *Handler) handleHomeRedirect(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sess, err := h.loadOptionalSession(ctx, r)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if sess == nil {
		middleware.WriteJSON(w, http.StatusOK, map[string]string{
			"redirectTo": "/sign-in",
		})
		return
	}

	orgs, err := h.listMembershipsForUser(ctx, sess.UserID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	activeOrgID := ""
	if sess.ActiveOrganisationID != nil && *sess.ActiveOrganisationID != "" {
		for _, org := range orgs {
			if org.OrganisationID == *sess.ActiveOrganisationID {
				activeOrgID = org.OrganisationID
				break
			}
		}
	}

	if activeOrgID == "" {
		middleware.WriteJSON(w, http.StatusOK, map[string]string{
			"redirectTo": "/select-organisation",
		})
		return
	}

	roleSlugs, err := h.listRoleSlugsForUserOrg(ctx, sess.UserID, activeOrgID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	dest := "/dashboard"
	if isApplicantOnlyRoleSet(roleSlugs) {
		dest = "/portal"
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]string{
		"redirectTo": dest,
	})
}

func (h *Handler) handleSelectOrganisation(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sess, err := h.loadOptionalSession(ctx, r)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if sess == nil {
		middleware.WriteJSON(w, http.StatusOK, map[string]any{
			"signedIn":                 false,
			"activeOrganisationId":     nil,
			"organisations":            []ShellOrganisation{},
			"hasUnavailableMembership": false,
		})
		return
	}

	orgs, err := h.listMembershipsForUser(ctx, sess.UserID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	hasUnavail := false
	if len(orgs) == 0 {
		hasUnavail, err = h.hasUnavailableMembership(ctx, sess.UserID)
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"signedIn":                 true,
		"activeOrganisationId":     sess.ActiveOrganisationID,
		"organisations":            orgs,
		"hasUnavailableMembership": hasUnavail,
	})
}

// PublicOrganisationEntry matches OrganisationsPage.tsx / OrganisationApplyPage.tsx.
type PublicOrganisationEntry struct {
	ID               string  `json:"id"`
	Name             string  `json:"name"`
	OrganisationType *string `json:"organisationType"`
	Slug             string  `json:"slug"`
}

func (h *Handler) handlePublicOrganisations(w http.ResponseWriter, r *http.Request) {
	rows, err := h.deps.Pool.Query(r.Context(), `
		SELECT id, legal_name, trading_name, organisation_type, slug
		FROM organisations
		WHERE status = 'active' AND public_applications_open = true
	`)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer rows.Close()

	orgs := make([]PublicOrganisationEntry, 0)
	for rows.Next() {
		var (
			id, legalName, slug string
			tradingName         *string
			orgType             *string
		)
		if err := rows.Scan(&id, &legalName, &tradingName, &orgType, &slug); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		orgs = append(orgs, PublicOrganisationEntry{
			ID:               id,
			Name:             orgDisplayName(legalName, tradingName),
			OrganisationType: orgType,
			Slug:             slug,
		})
	}
	if err := rows.Err(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	sort.Slice(orgs, func(i, j int) bool {
		return strings.ToLower(orgs[i].Name) < strings.ToLower(orgs[j].Name)
	})

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"organisations": orgs,
	})
}

func (h *Handler) handleOrganisationApply(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	slug := strings.TrimSpace(chi.URLParam(r, "slug"))

	var org *PublicOrganisationEntry
	if slug != "" && len(slug) <= 80 {
		var (
			id, legalName, foundSlug string
			tradingName, orgType     *string
		)
		err := h.deps.Pool.QueryRow(ctx, `
			SELECT id, legal_name, trading_name, organisation_type, slug
			FROM organisations
			WHERE slug = $1 AND status = 'active' AND public_applications_open = true
			LIMIT 1
		`, slug).Scan(&id, &legalName, &tradingName, &orgType, &foundSlug)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			middleware.WriteError(w, r, err)
			return
		}
		if err == nil {
			org = &PublicOrganisationEntry{
				ID:               id,
				Name:             orgDisplayName(legalName, tradingName),
				OrganisationType: orgType,
				Slug:             foundSlug,
			}
		}
	}

	sess, err := h.loadOptionalSession(ctx, r)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"organisation": org,
		"signedIn":     sess != nil,
	})
}

func (h *Handler) handlePublicVerify(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	code := chi.URLParam(r, "code")
	ip := middleware.ClientIPForLimits(r, h.deps.Config)
	ua := r.UserAgent()

	if ok, _ := h.effectiveLimiter().EnforcePair(ctx, middleware.RequestLimits.VerifyPage, ip, code); !ok {
		middleware.WriteJSON(w, http.StatusOK, map[string]any{
			"status": "rate_limited",
		})
		return
	}

	if h.deps.Certificates == nil {
		middleware.WriteJSON(w, http.StatusOK, map[string]any{
			"status": "not_found",
		})
		return
	}

	lookup, err := h.deps.Certificates.VerifyCertificate(ctx, code, middleware.ClientIP(r, h.deps.Config), ua)
	if err != nil {
		if isTenantKeyError(err) {
			middleware.WriteJSON(w, http.StatusOK, map[string]any{
				"status":  "key_unavailable",
				"message": publicKeyUnavailableMessage,
			})
			return
		}
		middleware.WriteError(w, r, err)
		return
	}
	if lookup == nil {
		middleware.WriteJSON(w, http.StatusOK, map[string]any{
			"status": "not_found",
		})
		return
	}
	middleware.WriteJSON(w, http.StatusOK, lookup)
}

func (h *Handler) handlePublicForm(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	token := chi.URLParam(r, "token")
	ip := middleware.ClientIPForLimits(r, h.deps.Config)

	if ok, retry := h.effectiveLimiter().EnforcePair(ctx, middleware.RequestLimits.FormPage, ip, token); !ok {
		middleware.WriteError(w, r, db.ErrRateLimited(retry))
		return
	}

	if h.deps.Forms == nil {
		middleware.WriteJSON(w, http.StatusOK, map[string]any{
			"status": "invalid",
			"form":   nil,
		})
		return
	}

	form, err := h.deps.Forms.GetPublicForm(ctx, token)
	if err != nil {
		if appErr, ok := db.AsAppError(err); ok {
			switch appErr.Code {
			case "ORGANISATION_UNAVAILABLE":
				middleware.WriteJSON(w, http.StatusOK, map[string]any{
					"status": "organisation_unavailable",
					"form":   nil,
				})
				return
			case "TENANT_KEY_LOCKED", "TENANT_KEY_UNAVAILABLE":
				middleware.WriteJSON(w, http.StatusOK, map[string]any{
					"status":  "key_unavailable",
					"form":    nil,
					"message": publicKeyUnavailableMessage,
				})
				return
			case "FORM_TOKEN_INVALID", "NOT_FOUND":
				middleware.WriteJSON(w, http.StatusOK, map[string]any{
					"status": "invalid",
					"form":   nil,
				})
				return
			}
			if appErr.HTTPStatus == http.StatusNotFound || appErr.HTTPStatus == http.StatusForbidden {
				middleware.WriteJSON(w, http.StatusOK, map[string]any{
					"status": "invalid",
					"form":   nil,
				})
				return
			}
		}
		middleware.WriteError(w, r, err)
		return
	}
	if form == nil {
		middleware.WriteJSON(w, http.StatusOK, map[string]any{
			"status": "invalid",
			"form":   nil,
		})
		return
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
		"form":   form,
	})
}

func (h *Handler) handlePublicCorrespondence(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	token := chi.URLParam(r, "token")
	ip := middleware.ClientIPForLimits(r, h.deps.Config)

	if ok, retry := h.effectiveLimiter().EnforcePair(ctx, middleware.RequestLimits.CorrespondencePage, ip, token); !ok {
		middleware.WriteError(w, r, db.ErrRateLimited(retry))
		return
	}

	if h.deps.Correspondence == nil {
		middleware.WriteJSON(w, http.StatusOK, map[string]any{
			"status": "invalid",
			"letter": nil,
		})
		return
	}

	letter, err := h.deps.Correspondence.GetPublicCorrespondence(ctx, token)
	if err != nil {
		if isTenantKeyError(err) {
			middleware.WriteJSON(w, http.StatusOK, map[string]any{
				"status":  "key_unavailable",
				"letter":  nil,
				"message": publicKeyUnavailableMessage,
			})
			return
		}
		if appErr, ok := db.AsAppError(err); ok && (appErr.HTTPStatus == http.StatusNotFound || appErr.HTTPStatus == http.StatusForbidden) {
			middleware.WriteJSON(w, http.StatusOK, map[string]any{
				"status": "invalid",
				"letter": nil,
			})
			return
		}
		middleware.WriteError(w, r, err)
		return
	}
	if letter == nil {
		middleware.WriteJSON(w, http.StatusOK, map[string]any{
			"status": "invalid",
			"letter": nil,
		})
		return
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
		"letter": letter,
	})
}

// MembershipInvitationPreview matches MembershipInvitationPreview in src/domains/memberships/service.ts.
type MembershipInvitationPreview struct {
	OrganisationName string `json:"organisationName"`
	RoleName         string `json:"roleName"`
	EmailHint        string `json:"emailHint"`
}

func maskEmail(email string) string {
	parts := strings.SplitN(email, "@", 2)
	local := parts[0]
	domain := ""
	if len(parts) == 2 {
		domain = parts[1]
	}
	runes := []rune(local)
	visLen := 2
	if len(runes) < visLen {
		visLen = len(runes)
	}
	visible := string(runes[:visLen])
	dots := len(runes) - visLen
	if dots < 3 {
		dots = 3
	}
	return visible + strings.Repeat("•", dots) + "@" + domain
}

func (h *Handler) handleJoinInvitation(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	token := chi.URLParam(r, "token")

	var preview *MembershipInvitationPreview
	if token != "" && len(token) <= 256 {
		tokenHash := crypto.SHA256Hex(token)
		var (
			invID, orgName, orgStatus, invEmail, roleName, invStatus string
			expiresAt                                                time.Time
		)
		err := h.deps.Pool.QueryRow(ctx, `
			SELECT mi.id, o.legal_name, o.status, mi.email, r.name, mi.status::text, mi.expires_at
			FROM membership_invitations mi
			INNER JOIN organisations o ON o.id = mi.organisation_id
			INNER JOIN roles r ON r.id = mi.role_id
			WHERE mi.token_hash = $1
			LIMIT 1
		`, tokenHash).Scan(&invID, &orgName, &orgStatus, &invEmail, &roleName, &invStatus, &expiresAt)
		if err == nil && invStatus == "pending" && (orgStatus == "draft" || orgStatus == "onboarding" || orgStatus == "active") {
			if expiresAt.Before(h.now()) {
				_, _ = h.deps.Pool.Exec(ctx, `
					UPDATE membership_invitations
					SET status = 'expired', updated_at = $1
					WHERE id = $2 AND status = 'pending' AND token_hash = $3
				`, h.now(), invID, tokenHash)
			} else {
				preview = &MembershipInvitationPreview{
					OrganisationName: orgName,
					RoleName:         roleName,
					EmailHint:        maskEmail(invEmail),
				}
			}
		} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			middleware.WriteError(w, r, err)
			return
		}
	}

	sess, err := h.loadOptionalSession(ctx, r)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	var signedInEmail *string
	emailVerified := false
	if sess != nil {
		e := sess.User.Email
		signedInEmail = &e
		emailVerified = sess.User.EmailVerified
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"preview":       preview,
		"signedIn":      sess != nil,
		"signedInEmail": signedInEmail,
		"emailVerified": emailVerified,
	})
}
