package pagedata

import (
	"net/http"

	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
)

func (h *Handler) handleApplicantShell(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sess, err := h.requireSession(ctx, r)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if sess.ActiveOrganisationID == nil || *sess.ActiveOrganisationID == "" {
		middleware.WriteJSON(w, http.StatusOK, map[string]any{
			"redirect": "/select-organisation",
		})
		return
	}
	activeOrgID := *sess.ActiveOrganisationID

	orgs, err := h.listMembershipsForUser(ctx, sess.UserID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	access, err := h.organisationAccessForUser(ctx, sess.UserID, activeOrgID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if access == "unavailable" {
		middleware.WriteJSON(w, http.StatusOK, map[string]any{
			"unavailable":   true,
			"canSwitch":     len(orgs) > 0,
			"organisations": orgs,
		})
		return
	}

	var current *ShellOrganisation
	for i := range orgs {
		if orgs[i].OrganisationID == activeOrgID {
			c := orgs[i]
			current = &c
			break
		}
	}
	if current == nil {
		middleware.WriteJSON(w, http.StatusOK, map[string]any{
			"redirect": "/select-organisation",
		})
		return
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"activeOrganisationId": activeOrgID,
		"unavailable":          false,
		"canSwitch":            len(orgs) > 1,
		"organisations":        orgs,
		"current":              current,
		"currentOrganisation":  current,
	})
}

func (h *Handler) handleStaffShell(w http.ResponseWriter, r *http.Request) {
	h.serveStaffShell(w, r, true)
}

func (h *Handler) handleKeyCustodyShell(w http.ResponseWriter, r *http.Request) {
	h.serveStaffShell(w, r, false)
}

func (h *Handler) serveStaffShell(w http.ResponseWriter, r *http.Request, enforceMFAAndKeyLock bool) {
	ctx := r.Context()
	sess, err := h.requireSession(ctx, r)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if sess.ActiveOrganisationID == nil || *sess.ActiveOrganisationID == "" {
		middleware.WriteJSON(w, http.StatusOK, map[string]any{
			"redirect": "/select-organisation",
		})
		return
	}
	activeOrgID := *sess.ActiveOrganisationID

	orgs, err := h.listMembershipsForUser(ctx, sess.UserID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	access, err := h.organisationAccessForUser(ctx, sess.UserID, activeOrgID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if access == "unavailable" {
		middleware.WriteJSON(w, http.StatusOK, map[string]any{
			"unavailable":   true,
			"canSwitch":     len(orgs) > 0,
			"organisations": orgs,
		})
		return
	}

	found := false
	for _, org := range orgs {
		if org.OrganisationID == activeOrgID {
			found = true
			break
		}
	}
	if !found {
		middleware.WriteJSON(w, http.StatusOK, map[string]any{
			"redirect": "/select-organisation",
		})
		return
	}

	roleSlugs, err := h.listRoleSlugsForUserOrg(ctx, sess.UserID, activeOrgID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if isApplicantOnlyRoleSet(roleSlugs) {
		middleware.WriteJSON(w, http.StatusOK, map[string]any{
			"redirect": "/portal",
		})
		return
	}

	if enforceMFAAndKeyLock && h.deps.Auth != nil {
		if middleware.StaffMFAApplies(roleSlugs) {
			hasMFA, err := h.deps.Auth.HasVerifiedMFA(ctx, sess.UserID)
			if err != nil {
				middleware.WriteError(w, r, err)
				return
			}
			if !hasMFA {
				middleware.WriteError(w, r, db.ErrStaffMFARequired())
				return
			}
		}
	}

	tools := make([]StaffToolLink, 0)
	if tc, ok := db.GetTenantContext(ctx); ok {
		tools = visibleStaffTools(tc.Permissions)
	} else if h.deps.Auth != nil {
		if tc, err := h.deps.Auth.ResolveTenantContext(ctx, r, sess); err == nil && tc != nil {
			tools = visibleStaffTools(tc.Permissions)
		}
	}

	idleTimeoutMinutes := h.loadStaffIdleTimeoutMinutes(ctx, activeOrgID)

	resp := map[string]any{
		"activeOrganisationId": activeOrgID,
		"unavailable":          false,
		"canSwitch":            len(orgs) > 1,
		"organisations":        orgs,
		"tools":                tools,
		"idleTimeoutMinutes":   idleTimeoutMinutes,
	}
	if enforceMFAAndKeyLock {
		locked, err := h.loadOrgKeyLockedStatus(ctx, activeOrgID)
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		resp["locked"] = locked
		resp["keyLockedStatus"] = locked
	}

	middleware.WriteJSON(w, http.StatusOK, resp)
}

func (h *Handler) handleOperatorShell(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sess, err := h.requireSession(ctx, r)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	isOp := sess.User.IsPlatformOperator
	if h.deps.Auth != nil {
		isOp, err = h.deps.Auth.IsPlatformOperator(ctx, sess.UserID)
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
	}
	if !isOp {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	if h.deps.Auth != nil {
		hasMFA, err := h.deps.Auth.HasVerifiedMFA(ctx, sess.UserID)
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		if !hasMFA {
			middleware.WriteError(w, r, db.ErrStaffMFARequired())
			return
		}
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"operator": true,
		"userId":   sess.UserID,
		"user": map[string]any{
			"id":                 sess.User.ID,
			"name":               sess.User.Name,
			"email":              sess.User.Email,
			"emailVerified":      sess.User.EmailVerified,
			"isPlatformOperator": true,
		},
	})
}
