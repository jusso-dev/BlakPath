package tenancy

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
)

var customRoleSlugPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{1,48}[a-z0-9]$`)

// OrganisationRoleView mirrors OrganisationRoleView in src/domains/roles/service.ts.
type OrganisationRoleView struct {
	ID          string   `json:"id"`
	Slug        string   `json:"slug"`
	Name        string   `json:"name"`
	Description *string  `json:"description"`
	IsSystem    bool     `json:"isSystem"`
	Permissions []string `json:"permissions"`
	MemberCount int      `json:"memberCount"`
	Revision    string   `json:"revision"`
}

func computeRoleRevision(name string, description *string, sortedPerms []string) string {
	var desc any
	if description != nil {
		desc = *description
	}
	parts := []any{name, desc, sortedPerms}
	b, _ := json.Marshal(parts)
	return crypto.SHA256Hex(string(b))
}

func parsePermissionList(raw []string) ([]permissions.Permission, []string, error) {
	if len(raw) < 1 || len(raw) > 40 {
		return nil, nil, db.ErrValidation()
	}
	seen := make(map[string]bool, len(raw))
	strs := make([]string, 0, len(raw))
	for _, s := range raw {
		if !permissions.IsPermission(s) {
			return nil, nil, db.ErrValidation()
		}
		if !seen[s] {
			seen[s] = true
			strs = append(strs, s)
		}
	}
	sort.Strings(strs)
	typed := make([]permissions.Permission, len(strs))
	for i, s := range strs {
		typed[i] = permissions.Permission(s)
	}
	return typed, strs, nil
}

func (h *Handler) handleListRoles(w http.ResponseWriter, r *http.Request) {
	tc, err := requirePerm(r.Context(), permissions.PermMembershipManage)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	ctx := r.Context()
	rows, err := h.Pool.Query(ctx, `
		SELECT id, organisation_id, slug, name, description, is_system
		FROM roles
		WHERE slug <> 'platform-operator'
		  AND (organisation_id = $1 OR (organisation_id IS NULL AND is_system = true))
	`, tc.OrganisationID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer rows.Close()

	type roleRow struct {
		id       string
		orgID    *string
		slug     string
		name     string
		desc     *string
		isSystem bool
	}
	var all []roleRow
	tenantSlugs := make(map[string]bool)
	for rows.Next() {
		var rr roleRow
		if err := rows.Scan(&rr.id, &rr.orgID, &rr.slug, &rr.name, &rr.desc, &rr.isSystem); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		if rr.orgID != nil && *rr.orgID == tc.OrganisationID {
			tenantSlugs[rr.slug] = true
		}
		all = append(all, rr)
	}
	if err := rows.Err(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	visible := make([]roleRow, 0, len(all))
	roleIDs := make([]string, 0, len(all))
	for _, rr := range all {
		if (rr.orgID != nil && *rr.orgID == tc.OrganisationID) || !tenantSlugs[rr.slug] {
			visible = append(visible, rr)
			roleIDs = append(roleIDs, rr.id)
		}
	}
	if len(visible) == 0 {
		middleware.WriteJSON(w, http.StatusOK, map[string]any{"roles": []OrganisationRoleView{}})
		return
	}

	grantsByRole := make(map[string][]string)
	grantRows, err := h.Pool.Query(ctx, `
		SELECT role_id, permission_key
		FROM role_permissions
		WHERE role_id = ANY($1::uuid[])
	`, roleIDs)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	for grantRows.Next() {
		var rid, key string
		if err := grantRows.Scan(&rid, &key); err != nil {
			grantRows.Close()
			middleware.WriteError(w, r, err)
			return
		}
		if permissions.IsPermission(key) {
			grantsByRole[rid] = append(grantsByRole[rid], key)
		}
	}
	grantRows.Close()
	if err := grantRows.Err(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	membersByRole := make(map[string]map[string]struct{})
	memberRows, err := h.Pool.Query(ctx, `
		SELECT mr.role_id, mr.membership_id
		FROM membership_roles mr
		INNER JOIN memberships m ON m.id = mr.membership_id
		WHERE m.organisation_id = $1 AND mr.role_id = ANY($2::uuid[])
	`, tc.OrganisationID, roleIDs)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	for memberRows.Next() {
		var rid, mid string
		if err := memberRows.Scan(&rid, &mid); err != nil {
			memberRows.Close()
			middleware.WriteError(w, r, err)
			return
		}
		if membersByRole[rid] == nil {
			membersByRole[rid] = make(map[string]struct{})
		}
		membersByRole[rid][mid] = struct{}{}
	}
	memberRows.Close()
	if err := memberRows.Err(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	out := make([]OrganisationRoleView, 0, len(visible))
	for _, rr := range visible {
		perms := dedupSort(grantsByRole[rr.id])
		out = append(out, OrganisationRoleView{
			ID:          rr.id,
			Slug:        rr.slug,
			Name:        rr.name,
			Description: rr.desc,
			IsSystem:    rr.isSystem,
			Permissions: perms,
			MemberCount: len(membersByRole[rr.id]),
			Revision:    computeRoleRevision(rr.name, rr.desc, perms),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsSystem != out[j].IsSystem {
			return !out[i].IsSystem
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})

	middleware.WriteJSON(w, http.StatusOK, map[string]any{"roles": out})
}

func dedupSort(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

func (h *Handler) handleCreateRole(w http.ResponseWriter, r *http.Request) {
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
		Slug        string   `json:"slug"`
		Name        string   `json:"name"`
		Description *string  `json:"description"`
		Permissions []string `json:"permissions"`
	}
	if err := decodeJSON(r, &req); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	slug := strings.ToLower(strings.TrimSpace(req.Slug))
	name := strings.TrimSpace(req.Name)
	if !customRoleSlugPattern.MatchString(slug) || permissions.IsSystemRoleSlug(slug) || len(name) < 1 || len(name) > 80 {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	var descPtr *string
	if req.Description != nil {
		d := strings.TrimSpace(*req.Description)
		if len(d) > 300 {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		if d != "" {
			descPtr = &d
		}
	}
	typedPerms, sortedPerms, err := parsePermissionList(req.Permissions)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	ctx := r.Context()
	violations := permissions.ValidateCustomRolePermissions(typedPerms)
	if len(violations) > 0 {
		rules := make([]string, len(violations))
		for i, v := range violations {
			rules[i] = string(v.Rule)
		}
		reason := "role.separation_of_duties"
		_, _ = audit.RecordAudit(ctx, h.Pool, audit.EventInput{
			Action:       "role.created",
			ResourceType: "role",
			Result:       audit.ResultDenied,
			Reason:       &reason,
			After: &audit.MetaInput{
				Data:  map[string]any{"slug": slug, "rules": rules},
				Allow: []string{"slug", "rules"},
			},
		})
		middleware.WriteError(w, r, db.NewAppError(http.StatusBadRequest, "SEPARATION_OF_DUTIES", "This combination of permissions conflicts with separation of duties."))
		return
	}

	var exists bool
	if err := h.Pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM roles WHERE organisation_id = $1 AND slug = $2)
	`, tc.OrganisationID, slug).Scan(&exists); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if exists {
		middleware.WriteError(w, r, db.NewAppError(http.StatusConflict, "ROLE_SLUG_CONFLICT", "A role with that identifier already exists."))
		return
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	roleID := db.NewUUIDv7()
	now := h.now()
	_, err = tx.Exec(ctx, `
		INSERT INTO roles (id, organisation_id, slug, name, description, is_system, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, false, $6, $6)
	`, roleID, tc.OrganisationID, slug, name, descPtr, now)
	if err != nil {
		if isUniqueViolation(err) {
			middleware.WriteError(w, r, db.NewAppError(http.StatusConflict, "ROLE_SLUG_CONFLICT", "A role with that identifier already exists."))
			return
		}
		middleware.WriteError(w, r, err)
		return
	}
	for _, perm := range sortedPerms {
		if _, err := tx.Exec(ctx, `
			INSERT INTO role_permissions (id, role_id, permission_key, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $4)
		`, db.NewUUIDv7(), roleID, perm, now); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "role.created",
		ResourceType: "role",
		ResourceID:   &roleID,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data:  map[string]any{"slug": slug, "permissions": sortedPerms},
			Allow: []string{"slug", "permissions"},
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
		"role": OrganisationRoleView{
			ID:          roleID,
			Slug:        slug,
			Name:        name,
			Description: descPtr,
			IsSystem:    false,
			Permissions: sortedPerms,
			MemberCount: 0,
			Revision:    computeRoleRevision(name, descPtr, sortedPerms),
		},
	})
}

func (h *Handler) handleUpdateRole(w http.ResponseWriter, r *http.Request) {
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

	roleID := chi.URLParam(r, "id")
	if !db.IsUUID(roleID) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	var rawMap map[string]json.RawMessage
	if err := decodeJSON(r, &rawMap); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	hasName := false
	hasDesc := false
	hasPerms := false
	var newName string
	var newDesc *string
	var typedPerms []permissions.Permission
	var sortedPerms []string
	var seenRevision *string

	if raw, ok := rawMap["name"]; ok {
		hasName = true
		if err := json.Unmarshal(raw, &newName); err != nil {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		newName = strings.TrimSpace(newName)
		if len(newName) < 1 || len(newName) > 80 {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
	}
	if raw, ok := rawMap["description"]; ok {
		hasDesc = true
		if strings.TrimSpace(string(raw)) != "null" {
			var d string
			if err := json.Unmarshal(raw, &d); err != nil {
				middleware.WriteError(w, r, db.ErrValidation())
				return
			}
			d = strings.TrimSpace(d)
			if len(d) > 300 {
				middleware.WriteError(w, r, db.ErrValidation())
				return
			}
			if d != "" {
				newDesc = &d
			}
		}
	}
	if raw, ok := rawMap["permissions"]; ok {
		hasPerms = true
		var permStrs []string
		if err := json.Unmarshal(raw, &permStrs); err != nil {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		var pErr error
		typedPerms, sortedPerms, pErr = parsePermissionList(permStrs)
		if pErr != nil {
			middleware.WriteError(w, r, pErr)
			return
		}
	}
	if raw, ok := rawMap["seenRevision"]; ok && strings.TrimSpace(string(raw)) != "null" {
		var rev string
		if err := json.Unmarshal(raw, &rev); err != nil || len(rev) > 64 {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		seenRevision = &rev
	}

	if !hasName && !hasDesc && !hasPerms {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}

	ctx := r.Context()
	// Verify owned custom role exists before evaluating SoD (built-in roles are immutable).
	var existingSlug string
	err = h.Pool.QueryRow(ctx, `
		SELECT slug FROM roles
		WHERE id = $1 AND organisation_id = $2 AND is_system = false
		LIMIT 1
	`, roleID, tc.OrganisationID).Scan(&existingSlug)
	if errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if hasPerms {
		violations := permissions.ValidateCustomRolePermissions(typedPerms)
		if len(violations) > 0 {
			rules := make([]string, len(violations))
			for i, v := range violations {
				rules[i] = string(v.Rule)
			}
			reason := "role.separation_of_duties"
			_, _ = audit.RecordAudit(ctx, h.Pool, audit.EventInput{
				Action:       "role.permissions_changed",
				ResourceType: "role",
				ResourceID:   &roleID,
				Result:       audit.ResultDenied,
				Reason:       &reason,
				After: &audit.MetaInput{
					Data:  map[string]any{"slug": existingSlug, "rules": rules},
					Allow: []string{"slug", "rules"},
				},
			})
			middleware.WriteError(w, r, db.NewAppError(http.StatusBadRequest, "SEPARATION_OF_DUTIES", "This combination of permissions conflicts with separation of duties."))
			return
		}
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var curSlug, curName string
	var curDesc *string
	err = tx.QueryRow(ctx, `
		SELECT slug, name, description
		FROM roles
		WHERE id = $1 AND organisation_id = $2 AND is_system = false
		FOR NO KEY UPDATE
	`, roleID, tc.OrganisationID).Scan(&curSlug, &curName, &curDesc)
	if errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	grantRows, err := tx.Query(ctx, `SELECT permission_key FROM role_permissions WHERE role_id = $1`, roleID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	var curPerms []string
	for grantRows.Next() {
		var k string
		if err := grantRows.Scan(&k); err != nil {
			grantRows.Close()
			middleware.WriteError(w, r, err)
			return
		}
		if permissions.IsPermission(k) {
			curPerms = append(curPerms, k)
		}
	}
	grantRows.Close()
	curPerms = dedupSort(curPerms)

	if seenRevision != nil && *seenRevision != computeRoleRevision(curName, curDesc, curPerms) {
		middleware.WriteError(w, r, db.ErrConcurrencyConflict("Someone else changed this role after you opened it."))
		return
	}

	finalName := curName
	if hasName {
		finalName = newName
	}
	finalDesc := curDesc
	if hasDesc {
		finalDesc = newDesc
	}
	now := h.now()
	if _, err := tx.Exec(ctx, `
		UPDATE roles SET name = $1, description = $2, updated_at = $3
		WHERE id = $4 AND organisation_id = $5 AND is_system = false
	`, finalName, finalDesc, now, roleID, tc.OrganisationID); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	finalPerms := curPerms
	if hasPerms {
		finalPerms = sortedPerms
		if _, err := tx.Exec(ctx, `DELETE FROM role_permissions WHERE role_id = $1`, roleID); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		for _, p := range sortedPerms {
			if _, err := tx.Exec(ctx, `
				INSERT INTO role_permissions (id, role_id, permission_key, created_at, updated_at)
				VALUES ($1, $2, $3, $4, $4)
			`, db.NewUUIDv7(), roleID, p, now); err != nil {
				middleware.WriteError(w, r, err)
				return
			}
		}
		if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
			Action:       "role.permissions_changed",
			ResourceType: "role",
			ResourceID:   &roleID,
			Result:       audit.ResultSuccess,
			Before: &audit.MetaInput{
				Data:  map[string]any{"permissions": curPerms},
				Allow: []string{"permissions"},
			},
			After: &audit.MetaInput{
				Data:  map[string]any{"permissions": sortedPerms},
				Allow: []string{"permissions"},
			},
		}); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
	}

	if hasName || hasDesc {
		if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
			Action:       "role.updated",
			ResourceType: "role",
			ResourceID:   &roleID,
			Result:       audit.ResultSuccess,
			After: &audit.MetaInput{
				Data:  map[string]any{"slug": curSlug},
				Allow: []string{"slug"},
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

	var memberCount int
	_ = h.Pool.QueryRow(ctx, `
		SELECT COUNT(DISTINCT mr.membership_id)
		FROM membership_roles mr
		INNER JOIN memberships m ON m.id = mr.membership_id
		WHERE m.organisation_id = $1 AND mr.role_id = $2
	`, tc.OrganisationID, roleID).Scan(&memberCount)

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"role": OrganisationRoleView{
			ID:          roleID,
			Slug:        curSlug,
			Name:        finalName,
			Description: finalDesc,
			IsSystem:    false,
			Permissions: finalPerms,
			MemberCount: memberCount,
			Revision:    computeRoleRevision(finalName, finalDesc, finalPerms),
		},
	})
}

func (h *Handler) handleDeleteRole(w http.ResponseWriter, r *http.Request) {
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

	roleID := chi.URLParam(r, "id")
	if !db.IsUUID(roleID) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	ctx := r.Context()
	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var slug string
	err = tx.QueryRow(ctx, `
		SELECT slug FROM roles
		WHERE id = $1 AND organisation_id = $2 AND is_system = false
		FOR UPDATE
	`, roleID, tc.OrganisationID).Scan(&slug)
	if errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	var assigned bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM membership_roles mr
			INNER JOIN memberships m ON m.id = mr.membership_id
			WHERE m.organisation_id = $1 AND mr.role_id = $2
		)
	`, tc.OrganisationID, roleID).Scan(&assigned); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if assigned {
		middleware.WriteError(w, r, db.NewAppError(http.StatusConflict, "ROLE_IN_USE", "This role cannot be deleted while it is assigned to members or referenced by organisation invitations."))
		return
	}

	var linkedInvite bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM membership_invitations
			WHERE organisation_id = $1 AND role_id = $2
		)
	`, tc.OrganisationID, roleID).Scan(&linkedInvite); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if linkedInvite {
		middleware.WriteError(w, r, db.NewAppError(http.StatusConflict, "ROLE_IN_USE", "This role cannot be deleted while it is assigned to members or referenced by organisation invitations."))
		return
	}

	tag, err := tx.Exec(ctx, `
		DELETE FROM roles WHERE id = $1 AND organisation_id = $2 AND is_system = false
	`, roleID, tc.OrganisationID)
	if err != nil {
		if isForeignKeyViolation(err) {
			middleware.WriteError(w, r, db.NewAppError(http.StatusConflict, "ROLE_IN_USE", "This role cannot be deleted while it is assigned to members or referenced by organisation invitations."))
			return
		}
		middleware.WriteError(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "role.deleted",
		ResourceType: "role",
		ResourceID:   &roleID,
		Result:       audit.ResultSuccess,
		Before: &audit.MetaInput{
			Data:  map[string]any{"slug": slug},
			Allow: []string{"slug"},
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
