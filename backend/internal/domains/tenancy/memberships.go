package tenancy

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/email"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
)

const (
	invitationLifetime = 14 * 24 * time.Hour
	orgAdminSlug       = string(permissions.RoleOrganisationAdmin)
)

type managedMemberDTO struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	Email            string   `json:"email"`
	Status           string   `json:"status"`
	RoleIDs          []string `json:"roleIds"`
	Roles            []string `json:"roles"`
	EmailSuppression *string  `json:"emailSuppression"`
}

type assignableRoleDTO struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Description *string `json:"description"`
}

type managedInvitationDTO struct {
	ID               string    `json:"id"`
	Email            string    `json:"email"`
	Status           string    `json:"status"`
	RoleID           string    `json:"roleId"`
	RoleName         string    `json:"roleName"`
	ExpiresAt        time.Time `json:"expiresAt"`
	LastSentAt       time.Time `json:"lastSentAt"`
	EmailSuppression *string   `json:"emailSuppression"`
}

func hashEmailAddress(addr string) string {
	return crypto.SHA256Hex(strings.ToLower(strings.TrimSpace(addr)))
}

func (h *Handler) suppressionsForEmails(ctx context.Context, emails []string) (map[string]string, error) {
	out := make(map[string]string)
	if len(emails) == 0 {
		return out, nil
	}
	byHash := make(map[string]string, len(emails))
	hashes := make([]string, 0, len(emails))
	for _, e := range emails {
		norm := strings.ToLower(strings.TrimSpace(e))
		if norm == "" {
			continue
		}
		hHex := crypto.SHA256Hex(norm)
		if _, exists := byHash[hHex]; !exists {
			byHash[hHex] = norm
			hashes = append(hashes, hHex)
		}
	}
	if len(hashes) == 0 {
		return out, nil
	}

	rows, err := h.Pool.Query(ctx, `
		SELECT address_hash, kind
		FROM email_suppressions
		WHERE address_hash = ANY($1::text[]) AND cleared_at IS NULL
	`, hashes)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var hHex, kind string
		if err := rows.Scan(&hHex, &kind); err != nil {
			return nil, err
		}
		if addr, ok := byHash[hHex]; ok {
			if kind != "complaint" {
				kind = "bounce"
			}
			out[addr] = kind
		}
	}
	return out, rows.Err()
}

func lockMembershipAccess(ctx context.Context, tx pgx.Tx, orgID string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "membership-access:"+orgID)
	return err
}

func isOnlyActiveAdministrator(ctx context.Context, tx pgx.Tx, orgID, membershipID string) (bool, error) {
	rows, err := tx.Query(ctx, `
		SELECT DISTINCT m.id
		FROM memberships m
		INNER JOIN membership_roles mr ON mr.membership_id = m.id
		INNER JOIN roles r ON r.id = mr.role_id
		WHERE m.organisation_id = $1 AND m.status = 'active' AND r.slug = $2
	`, orgID, orgAdminSlug)
	if err != nil {
		return false, err
	}
	defer rows.Close()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return false, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	return len(ids) == 1 && ids[0] == membershipID, nil
}

func withdrawPendingInvitations(ctx context.Context, tx pgx.Tx, orgID, userID string, now time.Time) error {
	var emailAddr string
	err := tx.QueryRow(ctx, `SELECT email FROM users WHERE id = $1 LIMIT 1`, userID).Scan(&emailAddr)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `
		UPDATE membership_invitations
		SET status = 'revoked', revoked_at = $1, token_seal = NULL, updated_at = $1
		WHERE organisation_id = $2 AND LOWER(email) = $3 AND status = 'pending'
		RETURNING id
	`, now, orgID, strings.ToLower(strings.TrimSpace(emailAddr)))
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
		}); err != nil {
			return err
		}
	}
	return nil
}

type assignableRoleRow struct {
	ID          string
	Name        string
	Description *string
	Slug        string
}

func (h *Handler) loadAssignableRole(ctx context.Context, orgID, roleID string) (*assignableRoleRow, error) {
	var r assignableRoleRow
	var roleOrgID *string
	var isSystem bool
	err := h.Pool.QueryRow(ctx, `
		SELECT id, name, description, slug, organisation_id, is_system
		FROM roles
		WHERE id = $1
		LIMIT 1
	`, roleID).Scan(&r.ID, &r.Name, &r.Description, &r.Slug, &roleOrgID, &isSystem)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrForbidden()
	}
	if err != nil {
		return nil, err
	}
	if !permissions.IsRoleAssignableToOrganisation(roleOrgID, isSystem, r.Slug, orgID) {
		return nil, db.ErrForbidden()
	}
	return &r, nil
}

func (h *Handler) recordMembershipDenied(ctx context.Context, action string, resourceID *string) {
	reason := "POLICY_DENIED"
	_, _ = audit.RecordAudit(ctx, h.Pool, audit.EventInput{
		Action:       action,
		ResourceType: "membership",
		ResourceID:   resourceID,
		Result:       audit.ResultDenied,
		Reason:       &reason,
	})
}

func (h *Handler) handleListMemberships(w http.ResponseWriter, r *http.Request) {
	tc, err := requirePerm(r.Context(), permissions.PermMembershipManage)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	ctx := r.Context()

	rows, err := h.Pool.Query(ctx, `
		SELECT m.id, u.name, u.email, m.status::text, r.id, r.name
		FROM memberships m
		INNER JOIN users u ON u.id = m.user_id
		LEFT JOIN membership_roles mr ON mr.membership_id = m.id
		LEFT JOIN roles r ON r.id = mr.role_id
		WHERE m.organisation_id = $1
	`, tc.OrganisationID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer rows.Close()

	byID := make(map[string]*managedMemberDTO)
	for rows.Next() {
		var id, name, emailAddr, status string
		var roleID, roleName *string
		if err := rows.Scan(&id, &name, &emailAddr, &status, &roleID, &roleName); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		m, ok := byID[id]
		if !ok {
			m = &managedMemberDTO{
				ID:      id,
				Name:    name,
				Email:   emailAddr,
				Status:  status,
				RoleIDs: make([]string, 0),
				Roles:   make([]string, 0),
			}
			byID[id] = m
		}
		if roleID != nil && roleName != nil {
			m.RoleIDs = append(m.RoleIDs, *roleID)
			m.Roles = append(m.Roles, *roleName)
		}
	}
	if err := rows.Err(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	members := make([]managedMemberDTO, 0, len(byID))
	emails := make([]string, 0, len(byID))
	for _, m := range byID {
		emails = append(emails, m.Email)
		members = append(members, *m)
	}
	suppressed, err := h.suppressionsForEmails(ctx, emails)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	for i := range members {
		if kind, ok := suppressed[strings.ToLower(strings.TrimSpace(members[i].Email))]; ok {
			k := kind
			members[i].EmailSuppression = &k
		}
	}
	sort.Slice(members, func(i, j int) bool {
		return strings.ToLower(members[i].Name) < strings.ToLower(members[j].Name)
	})

	assignableRoles, err := h.listAssignableRoles(ctx, tc.OrganisationID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"members": members,
		"roles":   assignableRoles,
	})
}

func (h *Handler) listAssignableRoles(ctx context.Context, orgID string) ([]assignableRoleDTO, error) {
	rows, err := h.Pool.Query(ctx, `
		SELECT id, organisation_id, slug, name, description
		FROM roles
		WHERE slug <> 'platform-operator'
		  AND (organisation_id = $1 OR (organisation_id IS NULL AND is_system = true))
	`, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type roleRow struct {
		id    string
		orgID *string
		slug  string
		name  string
		desc  *string
	}
	var all []roleRow
	tenantSlugs := make(map[string]bool)
	for rows.Next() {
		var rr roleRow
		if err := rows.Scan(&rr.id, &rr.orgID, &rr.slug, &rr.name, &rr.desc); err != nil {
			return nil, err
		}
		if rr.orgID != nil && *rr.orgID == orgID {
			tenantSlugs[rr.slug] = true
		}
		all = append(all, rr)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := make([]assignableRoleDTO, 0, len(all))
	for _, rr := range all {
		if (rr.orgID != nil && *rr.orgID == orgID) || !tenantSlugs[rr.slug] {
			out = append(out, assignableRoleDTO{
				ID:          rr.id,
				Name:        rr.name,
				Description: rr.desc,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

func (h *Handler) handleAddMember(w http.ResponseWriter, r *http.Request) {
	tc, err := requirePerm(r.Context(), permissions.PermMembershipManage)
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
		Email  string `json:"email"`
		RoleID string `json:"roleId"`
	}
	if err := decodeJSON(r, &req); err != nil || !strings.Contains(req.Email, "@") || !db.IsUUID(req.RoleID) {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}

	ctx := r.Context()
	normEmail := strings.ToLower(strings.TrimSpace(req.Email))
	var personID, personName, personEmail string
	err = h.Pool.QueryRow(ctx, `
		SELECT id, name, email FROM users WHERE LOWER(email) = $1 LIMIT 1
	`, normEmail).Scan(&personID, &personName, &personEmail)
	if errors.Is(err, pgx.ErrNoRows) {
		h.recordMembershipDenied(ctx, "membership.role_assigned", nil)
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	role, err := h.loadAssignableRole(ctx, tc.OrganisationID, req.RoleID)
	if err != nil {
		h.recordMembershipDenied(ctx, "membership.role_assigned", nil)
		middleware.WriteError(w, r, err)
		return
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockMembershipAccess(ctx, tx, tc.OrganisationID); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	var existingID, existingStatus string
	hasExisting := false
	err = tx.QueryRow(ctx, `
		SELECT id, status::text FROM memberships
		WHERE organisation_id = $1 AND user_id = $2
		LIMIT 1
	`, tc.OrganisationID, personID).Scan(&existingID, &existingStatus)
	if err == nil {
		hasExisting = true
	} else if !errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, err)
		return
	}

	if hasExisting && personID == tc.UserID {
		h.recordMembershipDenied(ctx, "membership.role_assigned", nil)
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if hasExisting && existingStatus == "active" && role.Slug != orgAdminSlug {
		onlyAdmin, err := isOnlyActiveAdministrator(ctx, tx, tc.OrganisationID, existingID)
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		if onlyAdmin {
			h.recordMembershipDenied(ctx, "membership.role_assigned", nil)
			middleware.WriteError(w, r, db.ErrForbidden())
			return
		}
	}

	now := h.now()
	membershipID := existingID
	action := "membership.role_assigned"
	if !hasExisting {
		membershipID = db.NewUUIDv7()
		action = "membership.invited"
		_, err = tx.Exec(ctx, `
			INSERT INTO memberships (id, organisation_id, user_id, invited_by_user_id, status, created_at, updated_at)
			VALUES ($1, $2, $3, $4, 'active', $5, $5)
		`, membershipID, tc.OrganisationID, personID, tc.UserID, now)
	} else {
		_, err = tx.Exec(ctx, `UPDATE memberships SET status = 'active', updated_at = $1 WHERE id = $2`, now, membershipID)
		if err == nil {
			_, err = tx.Exec(ctx, `DELETE FROM membership_roles WHERE membership_id = $1`, membershipID)
		}
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO membership_roles (id, membership_id, role_id, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $4)
	`, db.NewUUIDv7(), membershipID, role.ID, now); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if err := withdrawPendingInvitations(ctx, tx, tc.OrganisationID, personID, now); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       action,
		ResourceType: "membership",
		ResourceID:   &membershipID,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data:  map[string]any{"role": role.Name},
			Allow: []string{"role"},
		},
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	middleware.WriteJSON(w, http.StatusCreated, map[string]any{
		"member": managedMemberDTO{
			ID:      membershipID,
			Name:    personName,
			Email:   personEmail,
			Status:  "active",
			RoleIDs: []string{role.ID},
			Roles:   []string{role.Name},
		},
	})
}

func (h *Handler) handlePatchMembership(w http.ResponseWriter, r *http.Request) {
	tc, err := requirePerm(r.Context(), permissions.PermMembershipManage)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	_, scope, err := requireWritableScope(r.Context(), h.Pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	id := chi.URLParam(r, "id")
	if !db.IsUUID(id) {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}

	var req struct {
		Operation string `json:"operation"`
		Status    string `json:"status"`
		RoleID    string `json:"roleId"`
	}
	if err := decodeJSON(r, &req); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	ctx := r.Context()
	if req.Operation == "role" {
		if !db.IsUUID(req.RoleID) {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		role, err := h.loadAssignableRole(ctx, tc.OrganisationID, req.RoleID)
		if err != nil {
			h.recordMembershipDenied(ctx, "membership.role_assigned", &id)
			middleware.WriteError(w, r, err)
			return
		}
		tx, err := scope.Begin(ctx)
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		if err := lockMembershipAccess(ctx, tx, tc.OrganisationID); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		rows, err := tx.Query(ctx, `
			SELECT m.user_id, m.status::text, r.name
			FROM memberships m
			LEFT JOIN membership_roles mr ON mr.membership_id = m.id
			LEFT JOIN roles r ON r.id = mr.role_id
			WHERE m.id = $1 AND m.organisation_id = $2
		`, id, tc.OrganisationID)
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		var memberUserID, memberStatus string
		var beforeRoles []string
		found := false
		for rows.Next() {
			var uid, st string
			var rName *string
			if err := rows.Scan(&uid, &st, &rName); err != nil {
				rows.Close()
				middleware.WriteError(w, r, err)
				return
			}
			found = true
			memberUserID = uid
			memberStatus = st
			if rName != nil && *rName != "" {
				beforeRoles = append(beforeRoles, *rName)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		if !found || memberUserID == tc.UserID || memberStatus == "revoked" {
			h.recordMembershipDenied(ctx, "membership.role_assigned", &id)
			middleware.WriteError(w, r, db.ErrForbidden())
			return
		}
		if role.Slug != orgAdminSlug {
			onlyAdmin, err := isOnlyActiveAdministrator(ctx, tx, tc.OrganisationID, id)
			if err != nil {
				middleware.WriteError(w, r, err)
				return
			}
			if onlyAdmin {
				h.recordMembershipDenied(ctx, "membership.role_assigned", &id)
				middleware.WriteError(w, r, db.ErrForbidden())
				return
			}
		}

		now := h.now()
		if _, err := tx.Exec(ctx, `DELETE FROM membership_roles WHERE membership_id = $1`, id); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO membership_roles (id, membership_id, role_id, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $4)
		`, db.NewUUIDv7(), id, role.ID, now); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
			Action:       "membership.role_assigned",
			ResourceType: "membership",
			ResourceID:   &id,
			Result:       audit.ResultSuccess,
			Before: &audit.MetaInput{
				Data:  map[string]any{"roles": beforeRoles},
				Allow: []string{"roles"},
			},
			After: &audit.MetaInput{
				Data:  map[string]any{"role": role.Name},
				Allow: []string{"role"},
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
		return
	}

	// Status change operation ("status" or omitted)
	if req.Operation != "" && req.Operation != "status" {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	var action string
	switch req.Status {
	case "active":
		action = "membership.reinstated"
	case "suspended":
		action = "membership.suspended"
	case "revoked":
		action = "membership.revoked"
	default:
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockMembershipAccess(ctx, tx, tc.OrganisationID); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	var memberUserID string
	err = tx.QueryRow(ctx, `
		SELECT user_id FROM memberships WHERE id = $1 AND organisation_id = $2 LIMIT 1
	`, id, tc.OrganisationID).Scan(&memberUserID)
	if errors.Is(err, pgx.ErrNoRows) || memberUserID == tc.UserID {
		h.recordMembershipDenied(ctx, action, &id)
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if req.Status != "active" {
		onlyAdmin, err := isOnlyActiveAdministrator(ctx, tx, tc.OrganisationID, id)
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		if onlyAdmin {
			h.recordMembershipDenied(ctx, action, &id)
			middleware.WriteError(w, r, db.ErrForbidden())
			return
		}
	}

	now := h.now()
	if err := withdrawPendingInvitations(ctx, tx, tc.OrganisationID, memberUserID, now); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if _, err := tx.Exec(ctx, `
		UPDATE memberships SET status = $1::membership_status, updated_at = $2
		WHERE id = $3 AND organisation_id = $4
	`, req.Status, now, id, tc.OrganisationID); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       action,
		ResourceType: "membership",
		ResourceID:   &id,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data:  map[string]any{"status": req.Status},
			Allow: []string{"status"},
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

func (h *Handler) clearEmailSuppressionFor(w http.ResponseWriter, r *http.Request, kind string) {
	tc, err := requirePerm(r.Context(), permissions.PermMembershipManage)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	_, scope, err := requireWritableScope(r.Context(), h.Pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	id := chi.URLParam(r, "id")
	if !db.IsUUID(id) {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}

	ctx := r.Context()
	var emailAddr string
	if kind == "membership" {
		err = h.Pool.QueryRow(ctx, `
			SELECT u.email
			FROM memberships m
			INNER JOIN users u ON u.id = m.user_id
			WHERE m.id = $1 AND m.organisation_id = $2
			LIMIT 1
		`, id, tc.OrganisationID).Scan(&emailAddr)
	} else {
		err = h.Pool.QueryRow(ctx, `
			SELECT email
			FROM membership_invitations
			WHERE id = $1 AND organisation_id = $2
			LIMIT 1
		`, id, tc.OrganisationID).Scan(&emailAddr)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		reason := "POLICY_DENIED"
		_, _ = audit.RecordAudit(ctx, h.Pool, audit.EventInput{
			Action:       "email.suppression_cleared",
			ResourceType: "email_suppression",
			Result:       audit.ResultDenied,
			Reason:       &reason,
			After: &audit.MetaInput{
				Data:  map[string]any{"target": kind, "targetId": id},
				Allow: []string{"target", "targetId"},
			},
		})
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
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
	rows, err := tx.Query(ctx, `
		UPDATE email_suppressions
		SET cleared_at = $1, updated_at = $1
		WHERE address_hash = $2 AND cleared_at IS NULL
		RETURNING id, kind
	`, now, hashEmailAddress(emailAddr))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	type clearedRow struct {
		id   string
		kind string
	}
	var clearedRows []clearedRow
	for rows.Next() {
		var cr clearedRow
		if err := rows.Scan(&cr.id, &cr.kind); err != nil {
			rows.Close()
			middleware.WriteError(w, r, err)
			return
		}
		clearedRows = append(clearedRows, cr)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	for _, cr := range clearedRows {
		crID := cr.id
		if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
			Action:       "email.suppression_cleared",
			ResourceType: "email_suppression",
			ResourceID:   &crID,
			Result:       audit.ResultSuccess,
			After: &audit.MetaInput{
				Data:  map[string]any{"kind": cr.kind, "target": kind, "targetId": id},
				Allow: []string{"kind", "target", "targetId"},
			},
		}); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]bool{"cleared": len(clearedRows) > 0})
}

func (h *Handler) handleClearMembershipSuppression(w http.ResponseWriter, r *http.Request) {
	h.clearEmailSuppressionFor(w, r, "membership")
}

func (h *Handler) handleClearInvitationSuppression(w http.ResponseWriter, r *http.Request) {
	h.clearEmailSuppressionFor(w, r, "invitation")
}

// ---------------------------------------------------------------------------
// Membership Invitations
// ---------------------------------------------------------------------------

func (h *Handler) handleListInvitations(w http.ResponseWriter, r *http.Request) {
	tc, err := requirePerm(r.Context(), permissions.PermMembershipManage)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	ctx := r.Context()
	rows, err := h.Pool.Query(ctx, `
		SELECT i.id, i.email, i.status::text, i.role_id, r.name, i.expires_at, i.last_sent_at
		FROM membership_invitations i
		INNER JOIN roles r ON r.id = i.role_id
		WHERE i.organisation_id = $1
		ORDER BY i.created_at DESC
	`, tc.OrganisationID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer rows.Close()

	now := h.now()
	invitations := make([]managedInvitationDTO, 0)
	emails := make([]string, 0)
	for rows.Next() {
		var inv managedInvitationDTO
		if err := rows.Scan(&inv.ID, &inv.Email, &inv.Status, &inv.RoleID, &inv.RoleName, &inv.ExpiresAt, &inv.LastSentAt); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		if inv.Status == "pending" && inv.ExpiresAt.Before(now) {
			inv.Status = "expired"
		}
		emails = append(emails, inv.Email)
		invitations = append(invitations, inv)
	}
	if err := rows.Err(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	suppressed, err := h.suppressionsForEmails(ctx, emails)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	for i := range invitations {
		if kind, ok := suppressed[strings.ToLower(strings.TrimSpace(invitations[i].Email))]; ok {
			k := kind
			invitations[i].EmailSuppression = &k
		}
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]any{"invitations": invitations})
}

func (h *Handler) handleCreateInvitation(w http.ResponseWriter, r *http.Request) {
	tc, err := requirePerm(r.Context(), permissions.PermMembershipManage)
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
		Email  string  `json:"email"`
		RoleID string  `json:"roleId"`
		TeamID *string `json:"teamId"`
	}
	if err := decodeJSON(r, &req); err != nil || !strings.Contains(req.Email, "@") || !db.IsUUID(req.RoleID) {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	if req.TeamID != nil && *req.TeamID != "" && !db.IsUUID(*req.TeamID) {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}

	ctx := r.Context()
	normEmail := strings.ToLower(strings.TrimSpace(req.Email))
	role, err := h.loadAssignableRole(ctx, tc.OrganisationID, req.RoleID)
	if err != nil {
		h.recordMembershipDenied(ctx, "membership.invited", nil)
		middleware.WriteError(w, r, err)
		return
	}

	var orgName string
	if err := h.Pool.QueryRow(ctx, `SELECT legal_name FROM organisations WHERE id = $1 LIMIT 1`, tc.OrganisationID).Scan(&orgName); err != nil {
		h.recordMembershipDenied(ctx, "membership.invited", nil)
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	var teamID *string
	if req.TeamID != nil && *req.TeamID != "" {
		var tid string
		if err := h.Pool.QueryRow(ctx, `
			SELECT id FROM teams WHERE id = $1 AND organisation_id = $2 LIMIT 1
		`, *req.TeamID, tc.OrganisationID).Scan(&tid); err != nil {
			h.recordMembershipDenied(ctx, "membership.invited", nil)
			middleware.WriteError(w, r, db.ErrForbidden())
			return
		}
		teamID = &tid
	}

	token, err := crypto.NanoID(36)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	invID := db.NewUUIDv7()
	tokenSeal, err := h.TenantCrypto.SealField(ctx, tc.OrganisationID, "membership_invitations", "token_seal", invID, token)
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

	if err := lockMembershipAccess(ctx, tx, tc.OrganisationID); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	var existingStatus string
	err = tx.QueryRow(ctx, `
		SELECT m.status::text
		FROM memberships m
		INNER JOIN users u ON u.id = m.user_id
		WHERE m.organisation_id = $1 AND LOWER(u.email) = $2
		LIMIT 1
	`, tc.OrganisationID, normEmail).Scan(&existingStatus)
	if err == nil && existingStatus != "revoked" {
		h.recordMembershipDenied(ctx, "membership.invited", nil)
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, err)
		return
	}

	now := h.now()
	expiresAt := now.Add(invitationLifetime)
	if _, err := tx.Exec(ctx, `
		UPDATE membership_invitations
		SET status = 'revoked', revoked_at = $1, token_seal = NULL, updated_at = $1
		WHERE organisation_id = $2 AND LOWER(email) = $3 AND status = 'pending'
	`, now, tc.OrganisationID, normEmail); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	_, err = tx.Exec(ctx, `
		INSERT INTO membership_invitations (
			id, organisation_id, email, role_id, team_id, token_hash, token_seal,
			invited_by_user_id, status, expires_at, last_sent_at, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, $8, 'pending', $9, $10, $10, $10)
	`, invID, tc.OrganisationID, normEmail, role.ID, teamID, crypto.SHA256Hex(token), tokenSeal, tc.UserID, expiresAt, now)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "membership.invited",
		ResourceType: "membership",
		ResourceID:   &invID,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data:  map[string]any{"role": role.Name},
			Allow: []string{"role"},
		},
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	joinURL := h.requestOrigin(r) + "/join/" + token
	h.bestEffortSendInvitation(ctx, normEmail, orgName, role.Name, joinURL)

	middleware.WriteJSON(w, http.StatusCreated, map[string]any{
		"invitation": managedInvitationDTO{
			ID:         invID,
			Email:      normEmail,
			Status:     "pending",
			RoleID:     role.ID,
			RoleName:   role.Name,
			ExpiresAt:  expiresAt,
			LastSentAt: now,
		},
		"url": joinURL,
	})
}

func (h *Handler) handleResendInvitation(w http.ResponseWriter, r *http.Request) {
	tc, err := requirePerm(r.Context(), permissions.PermMembershipManage)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	_, scope, err := requireWritableScope(r.Context(), h.Pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	id := chi.URLParam(r, "id")
	if !db.IsUUID(id) {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}

	ctx := r.Context()
	var emailAddr, status, roleID, roleName, orgName string
	err = h.Pool.QueryRow(ctx, `
		SELECT i.email, i.status::text, i.role_id, r.name, o.legal_name
		FROM membership_invitations i
		INNER JOIN roles r ON r.id = i.role_id
		INNER JOIN organisations o ON o.id = i.organisation_id
		WHERE i.id = $1 AND i.organisation_id = $2
		LIMIT 1
	`, id, tc.OrganisationID).Scan(&emailAddr, &status, &roleID, &roleName, &orgName)
	if errors.Is(err, pgx.ErrNoRows) || status != "pending" {
		h.recordMembershipDenied(ctx, "membership.invited", &id)
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	token, err := crypto.NanoID(36)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	tokenSeal, err := h.TenantCrypto.SealField(ctx, tc.OrganisationID, "membership_invitations", "token_seal", id, token)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	now := h.now()
	expiresAt := now.Add(invitationLifetime)
	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, `
		UPDATE membership_invitations
		SET token_hash = $1, token_seal = $2::jsonb, expires_at = $3, last_sent_at = $4, updated_at = $4
		WHERE id = $5 AND organisation_id = $6 AND status = 'pending'
	`, crypto.SHA256Hex(token), tokenSeal, expiresAt, now, id, tc.OrganisationID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		h.recordMembershipDenied(ctx, "membership.invited", &id)
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "membership.invited",
		ResourceType: "membership",
		ResourceID:   &id,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data:  map[string]any{"resent": true},
			Allow: []string{"resent"},
		},
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	joinURL := h.requestOrigin(r) + "/join/" + token
	h.bestEffortSendInvitation(ctx, emailAddr, orgName, roleName, joinURL)

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"invitation": managedInvitationDTO{
			ID:         id,
			Email:      emailAddr,
			Status:     "pending",
			RoleID:     roleID,
			RoleName:   roleName,
			ExpiresAt:  expiresAt,
			LastSentAt: now,
		},
		"url": joinURL,
	})
}

func (h *Handler) handleRevokeInvitation(w http.ResponseWriter, r *http.Request) {
	tc, err := requirePerm(r.Context(), permissions.PermMembershipManage)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	_, scope, err := requireWritableScope(r.Context(), h.Pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	id := chi.URLParam(r, "id")
	if !db.IsUUID(id) {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}

	ctx := r.Context()
	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	now := h.now()
	tag, err := tx.Exec(ctx, `
		UPDATE membership_invitations
		SET status = 'revoked', revoked_at = $1, token_seal = NULL, updated_at = $1
		WHERE id = $2 AND organisation_id = $3 AND status = 'pending'
	`, now, id, tc.OrganisationID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		h.recordMembershipDenied(ctx, "membership.invitation_revoked", &id)
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "membership.invitation_revoked",
		ResourceType: "membership",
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

type pendingInvitation struct {
	ID               string
	OrganisationID   string
	OrganisationName string
	OrgStatus        string
	Email            string
	RoleID           string
	RoleName         string
	TeamID           *string
	Status           string
	ExpiresAt        time.Time
}

func (h *Handler) resolvePendingInvitation(ctx context.Context, rawToken string) (*pendingInvitation, error) {
	tokenHash := crypto.SHA256Hex(rawToken)
	var inv pendingInvitation
	err := h.Pool.QueryRow(ctx, `
		SELECT i.id, i.organisation_id, o.legal_name, o.status::text,
		       i.email, i.role_id, r.name, i.team_id, i.status::text, i.expires_at
		FROM membership_invitations i
		INNER JOIN organisations o ON o.id = i.organisation_id
		INNER JOIN roles r ON r.id = i.role_id
		WHERE i.token_hash = $1
		LIMIT 1
	`, tokenHash).Scan(
		&inv.ID, &inv.OrganisationID, &inv.OrganisationName, &inv.OrgStatus,
		&inv.Email, &inv.RoleID, &inv.RoleName, &inv.TeamID, &inv.Status, &inv.ExpiresAt,
	)
	if errors.Is(err, pgx.ErrNoRows) || inv.Status != "pending" {
		return nil, db.ErrForbidden()
	}
	if err != nil {
		return nil, err
	}
	if inv.ExpiresAt.Before(h.now()) {
		_, _ = h.Pool.Exec(ctx, `
			UPDATE membership_invitations
			SET status = 'expired', token_seal = NULL, updated_at = $1
			WHERE id = $2 AND status = 'pending' AND token_hash = $3
		`, h.now(), inv.ID, tokenHash)
		return nil, db.ErrForbidden()
	}
	if inv.OrgStatus != "draft" && inv.OrgStatus != "onboarding" && inv.OrgStatus != "active" {
		return nil, db.ErrForbidden()
	}
	return &inv, nil
}

func (h *Handler) handleAcceptInvitation(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if h.RateLimiter != nil {
		ip := middleware.ClientIPForLimits(r, h.Config)
		if ok, retry := h.RateLimiter.LimitIP(ctx, middleware.RequestLimits.InvitationAccept, ip); !ok {
			middleware.WriteError(w, r, db.ErrRateLimited(retry))
			return
		}
	}

	sess, err := h.Authenticator.LoadSession(ctx, r)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if sess == nil {
		middleware.WriteError(w, r, db.ErrUnauthorized())
		return
	}

	var req struct {
		Token string `json:"token"`
	}
	if err := decodeJSON(r, &req); err != nil || len(req.Token) < 20 || len(req.Token) > 200 {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	if h.RateLimiter != nil {
		if ok, retry := h.RateLimiter.LimitSubject(ctx, middleware.RequestLimits.InvitationAccept, req.Token); !ok {
			middleware.WriteError(w, r, db.ErrRateLimited(retry))
			return
		}
	}

	inv, err := h.resolvePendingInvitation(ctx, req.Token)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if !sess.User.EmailVerified || !strings.EqualFold(strings.TrimSpace(sess.User.Email), strings.TrimSpace(inv.Email)) {
		reason := "EMAIL_MISMATCH"
		_, _ = audit.RecordAudit(ctx, h.Pool, audit.EventInput{
			Action:         "membership.invitation_accepted",
			ResourceType:   "membership",
			ResourceID:     &inv.ID,
			Result:         audit.ResultDenied,
			Reason:         &reason,
			OrganisationID: &inv.OrganisationID,
			ActorUserID:    &sess.UserID,
			SessionID:      &sess.ID,
		})
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	tx, err := h.Pool.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockMembershipAccess(ctx, tx, inv.OrganisationID); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	now := h.now()
	var sentAt time.Time
	err = tx.QueryRow(ctx, `
		UPDATE membership_invitations
		SET status = 'accepted',
		    accepted_by_user_id = $1,
		    accepted_at = $2,
		    token_seal = NULL,
		    updated_at = $2
		WHERE id = $3 AND status = 'pending' AND token_hash = $4
		RETURNING last_sent_at
	`, sess.UserID, now, inv.ID, crypto.SHA256Hex(req.Token)).Scan(&sentAt)
	if errors.Is(err, pgx.ErrNoRows) {
		h.auditAcceptDenied(ctx, inv, sess)
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	var existingID, existingStatus string
	var existingUpdatedAt time.Time
	hasExisting := false
	err = tx.QueryRow(ctx, `
		SELECT id, status::text, updated_at
		FROM memberships
		WHERE organisation_id = $1 AND user_id = $2
		LIMIT 1
	`, inv.OrganisationID, sess.UserID).Scan(&existingID, &existingStatus, &existingUpdatedAt)
	if err == nil {
		hasExisting = true
	} else if !errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, err)
		return
	}

	if hasExisting && (existingStatus == "active" || existingStatus == "suspended" || (existingStatus == "revoked" && existingUpdatedAt.After(sentAt))) {
		h.auditAcceptDenied(ctx, inv, sess)
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	membershipID := existingID
	if hasExisting {
		if _, err := tx.Exec(ctx, `UPDATE memberships SET status = 'active', updated_at = $1 WHERE id = $2`, now, existingID); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		if _, err := tx.Exec(ctx, `DELETE FROM membership_roles WHERE membership_id = $1`, existingID); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
	} else {
		membershipID = db.NewUUIDv7()
		if _, err := tx.Exec(ctx, `
			INSERT INTO memberships (id, organisation_id, user_id, status, created_at, updated_at)
			VALUES ($1, $2, $3, 'active', $4, $4)
		`, membershipID, inv.OrganisationID, sess.UserID, now); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO membership_roles (id, membership_id, role_id, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $4)
	`, db.NewUUIDv7(), membershipID, inv.RoleID, now); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if inv.TeamID != nil && *inv.TeamID != "" {
		if _, err := tx.Exec(ctx, `
			INSERT INTO team_memberships (id, organisation_id, team_id, user_id, role, created_at, updated_at)
			VALUES ($1, $2, $3, $4, 'member', $5, $5)
			ON CONFLICT (team_id, user_id) DO NOTHING
		`, db.NewUUIDv7(), inv.OrganisationID, *inv.TeamID, sess.UserID, now); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
	}

	if _, err := tx.Exec(ctx, `
		UPDATE sessions SET active_organisation_id = $1, updated_at = $2
		WHERE id = $3 AND user_id = $4
	`, inv.OrganisationID, now, sess.ID, sess.UserID); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:         "membership.invitation_accepted",
		ResourceType:   "membership",
		ResourceID:     &membershipID,
		Result:         audit.ResultSuccess,
		OrganisationID: &inv.OrganisationID,
		ActorUserID:    &sess.UserID,
		SessionID:      &sess.ID,
		After: &audit.MetaInput{
			Data:  map[string]any{"role": inv.RoleName},
			Allow: []string{"role"},
		},
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if inv.TeamID != nil && *inv.TeamID != "" {
		if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
			Action:         "team.member_added",
			ResourceType:   "team",
			ResourceID:     inv.TeamID,
			Result:         audit.ResultSuccess,
			OrganisationID: &inv.OrganisationID,
			ActorUserID:    &sess.UserID,
			SessionID:      &sess.ID,
		}); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
	}

	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	expireSessionDataCookies(w)
	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"membership": map[string]string{
			"organisationId":   inv.OrganisationID,
			"organisationName": inv.OrganisationName,
		},
	})
}

func (h *Handler) auditAcceptDenied(ctx context.Context, inv *pendingInvitation, sess *middleware.AuthSession) {
	reason := "POLICY_DENIED"
	_, _ = audit.RecordAudit(ctx, h.Pool, audit.EventInput{
		Action:         "membership.invitation_accepted",
		ResourceType:   "membership",
		ResourceID:     &inv.ID,
		Result:         audit.ResultDenied,
		Reason:         &reason,
		OrganisationID: &inv.OrganisationID,
		ActorUserID:    &sess.UserID,
		SessionID:      &sess.ID,
	})
}

func (h *Handler) handleCreateInvitedAccount(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if h.RateLimiter != nil {
		ip := middleware.ClientIPForLimits(r, h.Config)
		if ok, retry := h.RateLimiter.LimitIP(ctx, middleware.RequestLimits.CreateAccount, ip); !ok {
			middleware.WriteError(w, r, db.ErrRateLimited(retry))
			return
		}
	}

	var rawBody map[string]json.RawMessage
	if err := decodeJSON(r, &rawBody); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	var token, name, password string
	_ = json.Unmarshal(rawBody["token"], &token)
	_ = json.Unmarshal(rawBody["name"], &name)
	_ = json.Unmarshal(rawBody["password"], &password)

	if token != "" && h.RateLimiter != nil {
		if ok, retry := h.RateLimiter.LimitSubject(ctx, middleware.RequestLimits.CreateAccount, token); !ok {
			middleware.WriteError(w, r, db.ErrRateLimited(retry))
			return
		}
	}

	name = strings.TrimSpace(name)
	if len(token) < 1 || len(token) > 200 || len(name) < 1 || len(name) > 200 || len(password) < 12 || len(password) > 256 {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}

	inv, err := h.resolvePendingInvitation(ctx, token)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	normEmail := strings.ToLower(strings.TrimSpace(inv.Email))
	var existingID string
	err = h.Pool.QueryRow(ctx, `SELECT id FROM users WHERE LOWER(email) = $1 LIMIT 1`, normEmail).Scan(&existingID)
	if err == nil {
		reason := "auth.account_exists"
		_, _ = audit.RecordAudit(ctx, h.Pool, audit.EventInput{
			Action:         "auth.signed_up",
			ResourceType:   "user",
			ResourceID:     &existingID,
			Result:         audit.ResultDenied,
			Reason:         &reason,
			OrganisationID: &inv.OrganisationID,
		})
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	} else if !errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, err)
		return
	}

	passwordHash, err := crypto.HashPassword(password)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	userID := db.NewUUIDv7()
	now := h.now()
	tx, err := h.Pool.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `
		INSERT INTO users (id, name, email, email_verified, is_platform_operator, two_factor_enabled, created_at, updated_at)
		VALUES ($1, $2, $3, true, false, false, $4, $4)
	`, userID, name, normEmail, now); err != nil {
		if isUniqueViolation(err) {
			middleware.WriteError(w, r, db.ErrForbidden())
			return
		}
		middleware.WriteError(w, r, err)
		return
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO accounts (id, user_id, provider_id, account_id, password, created_at, updated_at)
		VALUES ($1, $2, 'credential', $2, $3, $4, $4)
	`, db.NewUUIDv7(), userID, passwordHash, now); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	reason := "auth.invite_signup"
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:         "auth.signed_up",
		ResourceType:   "user",
		ResourceID:     &userID,
		Result:         audit.ResultSuccess,
		Reason:         &reason,
		OrganisationID: &inv.OrganisationID,
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	middleware.WriteJSON(w, http.StatusCreated, map[string]string{"userId": userID})
}

func (h *Handler) bestEffortSendInvitation(ctx context.Context, to, orgName, roleName, joinURL string) {
	if h.Mailer == nil {
		return
	}
	tpl := email.MembershipInvitationEmail(orgName, roleName, joinURL)
	_ = h.Mailer.Send(ctx, email.SendInput{
		To:      to,
		Subject: tpl.Subject,
		Text:    tpl.Text,
	})
}
