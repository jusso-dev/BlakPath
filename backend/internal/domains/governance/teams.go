package governance

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
)

const clientPageSize = 100

var slugPattern = regexp.MustCompile(`^[a-z0-9-]+$`)

// TeamRow represents a row in `teams`.
type TeamRow struct {
	ID             string    `json:"id"`
	OrganisationID string    `json:"organisationId"`
	Slug           string    `json:"slug"`
	Name           string    `json:"name"`
	Description    *string   `json:"description"`
	CreatedAt      time.Time `json:"createdAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
}

// TeamMembershipRow represents a row in `team_memberships`.
type TeamMembershipRow struct {
	ID             string    `json:"id"`
	OrganisationID string    `json:"organisationId"`
	TeamID         string    `json:"teamId"`
	UserID         string    `json:"userId"`
	Role           string    `json:"role"`
	CreatedAt      time.Time `json:"createdAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
}

// TeamMemberView joins team membership with the member's name and email.
type TeamMemberView struct {
	TeamID string `json:"teamId"`
	UserID string `json:"userId"`
	Role   string `json:"role"`
	Name   string `json:"name"`
	Email  string `json:"email"`
}

// GroupRow represents a row in `groups`.
type GroupRow struct {
	ID             string    `json:"id"`
	OrganisationID string    `json:"organisationId"`
	TeamID         *string   `json:"teamId"`
	Slug           string    `json:"slug"`
	Name           string    `json:"name"`
	Description    *string   `json:"description"`
	CreatedAt      time.Time `json:"createdAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
}

// GroupMembershipRow represents a row in `group_memberships`.
type GroupMembershipRow struct {
	ID             string    `json:"id"`
	OrganisationID string    `json:"organisationId"`
	GroupID        string    `json:"groupId"`
	UserID         string    `json:"userId"`
	CreatedAt      time.Time `json:"createdAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
}

// GroupMemberView joins group membership with user name and email.
type GroupMemberView struct {
	GroupID string `json:"groupId"`
	UserID  string `json:"userId"`
	Name    string `json:"name"`
	Email   string `json:"email"`
}

// ClientRow represents a decrypted row in `clients`.
type ClientRow struct {
	ID             string     `json:"id"`
	OrganisationID string     `json:"organisationId"`
	DisplayName    string     `json:"displayName"`
	ContactEmail   *string    `json:"contactEmail"`
	ContactPhone   *string    `json:"contactPhone"`
	LinkedUserID   *string    `json:"linkedUserId"`
	AssignedTeamID *string    `json:"assignedTeamId"`
	Notes          *string    `json:"notes"`
	CreatedAt      time.Time  `json:"createdAt"`
	UpdatedAt      time.Time  `json:"updatedAt"`
	DeletedAt      *time.Time `json:"deletedAt"`
}

// ClientPage is the paginated response for GET /api/clients.
type ClientPage struct {
	Clients []ClientRow `json:"clients"`
	Total   int         `json:"total"`
	Page    int         `json:"page"`
	Pages   int         `json:"pages"`
}

// ClientOption is a lightweight id + displayName projection for pickers.
type ClientOption struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
}

// TeamOption is a lightweight id + name projection for pickers.
type TeamOption struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// StaffOption is an active staff member selectable for teams or cases.
type StaffOption struct {
	UserID string `json:"userId"`
	Name   string `json:"name"`
	Email  string `json:"email"`
}

func validateSlug(s string) (string, bool) {
	trimmed := strings.TrimSpace(s)
	if len(trimmed) < 2 || len(trimmed) > 100 || !slugPattern.MatchString(trimmed) {
		return "", false
	}
	return trimmed, true
}

func (h *Handler) assertTeamInOrg(ctx context.Context, scope *db.TenantScope, teamID string) error {
	var id string
	err := scope.QueryRow(ctx, `SELECT id FROM teams WHERE organisation_id = $1 AND id = $2 LIMIT 1`, scope.OrgID, teamID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.ErrForbidden()
	}
	return err
}

func (h *Handler) assertGroupInOrg(ctx context.Context, scope *db.TenantScope, groupID string) error {
	var id string
	err := scope.QueryRow(ctx, `SELECT id FROM groups WHERE organisation_id = $1 AND id = $2 LIMIT 1`, scope.OrgID, groupID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.ErrForbidden()
	}
	return err
}

func (h *Handler) assertActiveMemberInOrg(ctx context.Context, scope *db.TenantScope, userID string) error {
	var id string
	err := scope.QueryRow(ctx, `
		SELECT id FROM memberships
		WHERE organisation_id = $1 AND user_id = $2 AND status = 'active'
		LIMIT 1
	`, scope.OrgID, userID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.ErrForbidden()
	}
	return err
}

// ListTeams lists all teams in the active organisation.
func (h *Handler) ListTeams(ctx context.Context) ([]TeamRow, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireAnyPerm(tc, permissions.PermTeamManage, permissions.PermMembershipManage); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		return nil, err
	}
	rows, err := scope.Query(ctx, `
		SELECT id, organisation_id, slug, name, description, created_at, updated_at
		FROM teams WHERE organisation_id = $1 ORDER BY name ASC
	`, scope.OrgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]TeamRow, 0)
	for rows.Next() {
		var t TeamRow
		if err := rows.Scan(&t.ID, &t.OrganisationID, &t.Slug, &t.Name, &t.Description, &t.CreatedAt, &t.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ListTeamOptions returns lightweight team pickers for pagedata.
func (h *Handler) ListTeamOptions(ctx context.Context) ([]TeamOption, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireAnyPerm(tc, permissions.PermTeamManage, permissions.PermMembershipManage, permissions.PermClientAssignTeam); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		return nil, err
	}
	rows, err := scope.Query(ctx, `SELECT id, name FROM teams WHERE organisation_id = $1 ORDER BY name ASC`, scope.OrgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]TeamOption, 0)
	for rows.Next() {
		var o TeamOption
		if err := rows.Scan(&o.ID, &o.Name); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// ListTeamMembers returns all team members in the active organisation (optionally filtered by teamID).
func (h *Handler) ListTeamMembers(ctx context.Context, teamID string) ([]TeamMemberView, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireAnyPerm(tc, permissions.PermTeamManage, permissions.PermMembershipManage); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		return nil, err
	}
	rows, err := scope.Query(ctx, `
		SELECT tm.team_id, tm.user_id, tm.role, u.name, u.email
		FROM team_memberships tm
		INNER JOIN users u ON u.id = tm.user_id
		WHERE tm.organisation_id = $1
		ORDER BY u.name ASC
	`, scope.OrgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]TeamMemberView, 0)
	for rows.Next() {
		var v TeamMemberView
		if err := rows.Scan(&v.TeamID, &v.UserID, &v.Role, &v.Name, &v.Email); err != nil {
			return nil, err
		}
		if teamID == "" || v.TeamID == teamID {
			out = append(out, v)
		}
	}
	return out, rows.Err()
}

// ListActiveStaff returns active staff members (never applicant-only accounts) for pagedata.
func (h *Handler) ListActiveStaff(ctx context.Context) ([]StaffOption, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireAnyPerm(tc, permissions.PermTeamManage, permissions.PermGroupManage, permissions.PermApplicationAssign); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		return nil, err
	}
	rows, err := scope.Query(ctx, `
		SELECT u.id, u.name, u.email
		FROM memberships m
		INNER JOIN users u ON u.id = m.user_id
		WHERE m.organisation_id = $1
		  AND m.status = 'active'
		  AND EXISTS (
		    SELECT 1 FROM membership_roles mr
		    INNER JOIN roles r ON r.id = mr.role_id
		    WHERE mr.membership_id = m.id
		      AND r.slug NOT IN ('applicant', 'applicant-representative')
		  )
		ORDER BY u.name ASC
	`, scope.OrgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]StaffOption, 0)
	for rows.Next() {
		var o StaffOption
		if err := rows.Scan(&o.UserID, &o.Name, &o.Email); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// ListGroups lists all groups in the active organisation.
func (h *Handler) ListGroups(ctx context.Context) ([]GroupRow, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireAnyPerm(tc, permissions.PermTeamManage, permissions.PermMembershipManage); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		return nil, err
	}
	rows, err := scope.Query(ctx, `
		SELECT id, organisation_id, team_id, slug, name, description, created_at, updated_at
		FROM groups WHERE organisation_id = $1 ORDER BY name ASC
	`, scope.OrgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]GroupRow, 0)
	for rows.Next() {
		var g GroupRow
		if err := rows.Scan(&g.ID, &g.OrganisationID, &g.TeamID, &g.Slug, &g.Name, &g.Description, &g.CreatedAt, &g.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// ListGroupMembers lists group members in the active organisation (optionally filtered by groupID).
func (h *Handler) ListGroupMembers(ctx context.Context, groupID string) ([]GroupMemberView, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireAnyPerm(tc, permissions.PermTeamManage, permissions.PermMembershipManage); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		return nil, err
	}
	rows, err := scope.Query(ctx, `
		SELECT gm.group_id, gm.user_id, u.name, u.email
		FROM group_memberships gm
		INNER JOIN users u ON u.id = gm.user_id
		WHERE gm.organisation_id = $1
		ORDER BY u.name ASC
	`, scope.OrgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]GroupMemberView, 0)
	for rows.Next() {
		var v GroupMemberView
		if err := rows.Scan(&v.GroupID, &v.UserID, &v.Name, &v.Email); err != nil {
			return nil, err
		}
		if groupID == "" || v.GroupID == groupID {
			out = append(out, v)
		}
	}
	return out, rows.Err()
}

func (h *Handler) openClientRow(ctx context.Context, orgID string, c *ClientRow) error {
	if h.crypto == nil {
		return nil
	}
	var err error
	if c.ContactEmail, err = h.crypto.OpenOptionalField(ctx, orgID, "clients", "contact_email", c.ID, c.ContactEmail); err != nil {
		return err
	}
	if c.ContactPhone, err = h.crypto.OpenOptionalField(ctx, orgID, "clients", "contact_phone", c.ID, c.ContactPhone); err != nil {
		return err
	}
	if c.Notes, err = h.crypto.OpenOptionalField(ctx, orgID, "clients", "notes", c.ID, c.Notes); err != nil {
		return err
	}
	return nil
}

// ListClients returns a team-scoped, paginated slice of clients in the active org.
func (h *Handler) ListClients(ctx context.Context, q string, page int) (ClientPage, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return ClientPage{}, err
	}
	if err := requireAnyPerm(tc, permissions.PermClientReadAny, permissions.PermClientReadAssigned); err != nil {
		return ClientPage{}, err
	}
	q = strings.TrimSpace(q)
	if utf8.RuneCountInString(q) > 200 {
		return ClientPage{}, db.ErrValidation()
	}
	if page < 1 {
		page = 1
	}
	if page > 100_000 {
		page = 1
	}

	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		return ClientPage{}, err
	}

	clauses := []string{"c.organisation_id = $1", "c.deleted_at IS NULL"}
	args := []any{scope.OrgID}
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}

	if !hasPerm(tc, permissions.PermClientReadAny) {
		uid := arg(tc.UserID)
		clauses = append(clauses, fmt.Sprintf(`(
			c.linked_user_id = %s
			OR EXISTS (
				SELECT 1 FROM team_memberships tm
				WHERE tm.organisation_id = c.organisation_id
				  AND tm.team_id = c.assigned_team_id
				  AND tm.user_id = %s
			)
		)`, uid, uid))
	}
	if q != "" {
		clauses = append(clauses, "c.display_name ILIKE "+arg("%"+escapeLike(q)+"%"))
	}
	whereSQL := strings.Join(clauses, " AND ")

	var total int
	if err := scope.QueryRow(ctx, "SELECT count(*) FROM clients c WHERE "+whereSQL, args...).Scan(&total); err != nil {
		return ClientPage{}, err
	}
	pages := int(math.Max(1, math.Ceil(float64(total)/float64(clientPageSize))))
	if page > pages {
		page = pages
	}
	offset := (page - 1) * clientPageSize

	limitArg := fmt.Sprintf("$%d", len(args)+1)
	offsetArg := fmt.Sprintf("$%d", len(args)+2)
	qArgs := append(append([]any{}, args...), clientPageSize, offset)
	rows, err := scope.Query(ctx, `
		SELECT c.id, c.organisation_id, c.display_name, c.contact_email, c.contact_phone,
		       c.linked_user_id, c.assigned_team_id, c.notes, c.created_at, c.updated_at, c.deleted_at
		FROM clients c
		WHERE `+whereSQL+`
		ORDER BY c.display_name ASC, c.id ASC
		LIMIT `+limitArg+` OFFSET `+offsetArg, qArgs...)
	if err != nil {
		return ClientPage{}, err
	}
	defer rows.Close()

	out := make([]ClientRow, 0)
	for rows.Next() {
		var c ClientRow
		if err := rows.Scan(
			&c.ID, &c.OrganisationID, &c.DisplayName, &c.ContactEmail, &c.ContactPhone,
			&c.LinkedUserID, &c.AssignedTeamID, &c.Notes, &c.CreatedAt, &c.UpdatedAt, &c.DeletedAt,
		); err != nil {
			return ClientPage{}, err
		}
		if err := h.openClientRow(ctx, scope.OrgID, &c); err != nil {
			return ClientPage{}, err
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return ClientPage{}, err
	}
	return ClientPage{
		Clients: out,
		Total:   total,
		Page:    page,
		Pages:   pages,
	}, nil
}

// ListClientOptions returns all readable clients' IDs and names for pickers.
func (h *Handler) ListClientOptions(ctx context.Context) ([]ClientOption, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireAnyPerm(tc, permissions.PermClientReadAny, permissions.PermClientReadAssigned); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		return nil, err
	}
	var (
		rows pgx.Rows
	)
	if hasPerm(tc, permissions.PermClientReadAny) {
		rows, err = scope.Query(ctx, `
			SELECT id, display_name FROM clients
			WHERE organisation_id = $1 AND deleted_at IS NULL
			ORDER BY display_name ASC, id ASC
		`, scope.OrgID)
	} else {
		rows, err = scope.Query(ctx, `
			SELECT c.id, c.display_name FROM clients c
			WHERE c.organisation_id = $1 AND c.deleted_at IS NULL
			  AND (
			    c.linked_user_id = $2
			    OR EXISTS (
			      SELECT 1 FROM team_memberships tm
			      WHERE tm.organisation_id = c.organisation_id
			        AND tm.team_id = c.assigned_team_id
			        AND tm.user_id = $2
			    )
			  )
			ORDER BY c.display_name ASC, c.id ASC
		`, scope.OrgID, tc.UserID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ClientOption, 0)
	for rows.Next() {
		var o ClientOption
		if err := rows.Scan(&o.ID, &o.DisplayName); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

func (h *Handler) handleListTeams(w http.ResponseWriter, r *http.Request) {
	list, err := h.ListTeams(r.Context())
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"teams": list})
}

func (h *Handler) handleCreateTeam(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := requirePerm(tc, permissions.PermTeamCreate); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	var body struct {
		Slug        string  `json:"slug"`
		Name        string  `json:"name"`
		Description *string `json:"description"`
	}
	if err := decodeJSON(r, &body); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	slug, ok := validateSlug(body.Slug)
	name := strings.TrimSpace(body.Name)
	if !ok || name == "" || utf8.RuneCountInString(name) > 200 {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	var desc *string
	if body.Description != nil {
		d := strings.TrimSpace(*body.Description)
		if utf8.RuneCountInString(d) > 2000 {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		desc = &d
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
	var row TeamRow
	if err := tx.QueryRow(ctx, `
		INSERT INTO teams (id, organisation_id, slug, name, description)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id, organisation_id, slug, name, description, created_at, updated_at
	`, id, scope.OrgID, slug, name, desc).Scan(
		&row.ID, &row.OrganisationID, &row.Slug, &row.Name, &row.Description, &row.CreatedAt, &row.UpdatedAt,
	); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "team.created",
		ResourceType: "team",
		ResourceID:   &row.ID,
		Result:       audit.ResultSuccess,
		After:        &audit.MetaInput{Data: map[string]any{"slug": row.Slug}, Allow: []string{"slug"}},
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusCreated, map[string]any{"team": row})
}

func (h *Handler) handleListTeamMembers(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	members, err := h.ListTeamMembers(r.Context(), id)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"members": members})
}

func (h *Handler) handleAddTeamMember(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := requirePerm(tc, permissions.PermTeamManage); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	teamID := chi.URLParam(r, "id")
	var body struct {
		UserID string  `json:"userId"`
		Role   *string `json:"role"`
	}
	_ = decodeJSON(r, &body)
	role := "member"
	if body.Role != nil && *body.Role != "" {
		role = *body.Role
	}
	if !db.IsUUID(teamID) || !db.IsUUID(body.UserID) || (role != "lead" && role != "member") {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}

	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := h.assertTeamInOrg(ctx, scope, teamID); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := h.assertActiveMemberInOrg(ctx, scope, body.UserID); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var row TeamMembershipRow
	err = tx.QueryRow(ctx, `
		INSERT INTO team_memberships (id, organisation_id, team_id, user_id, role)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (team_id, user_id) DO NOTHING
		RETURNING id, organisation_id, team_id, user_id, role, created_at, updated_at
	`, db.NewUUIDv7(), scope.OrgID, teamID, body.UserID, role).Scan(
		&row.ID, &row.OrganisationID, &row.TeamID, &row.UserID, &row.Role, &row.CreatedAt, &row.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		if err := tx.QueryRow(ctx, `
			SELECT id, organisation_id, team_id, user_id, role, created_at, updated_at
			FROM team_memberships
			WHERE organisation_id = $1 AND team_id = $2 AND user_id = $3
			LIMIT 1
		`, scope.OrgID, teamID, body.UserID).Scan(
			&row.ID, &row.OrganisationID, &row.TeamID, &row.UserID, &row.Role, &row.CreatedAt, &row.UpdatedAt,
		); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		_ = tx.Commit(ctx)
		middleware.WriteJSON(w, http.StatusCreated, map[string]any{"member": row})
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "team.member_added",
		ResourceType: "team",
		ResourceID:   &teamID,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data:  map[string]any{"userId": body.UserID, "role": row.Role},
			Allow: []string{"userId", "role"},
		},
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusCreated, map[string]any{"member": row})
}

func (h *Handler) handleRemoveTeamMember(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := requirePerm(tc, permissions.PermTeamManage); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	teamID := chi.URLParam(r, "id")
	userID := chi.URLParam(r, "userId")
	if !db.IsUUID(teamID) || !db.IsUUID(userID) {
		middleware.WriteError(w, r, db.ErrValidation())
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

	tag, err := tx.Exec(ctx, `
		DELETE FROM team_memberships
		WHERE organisation_id = $1 AND team_id = $2 AND user_id = $3
	`, scope.OrgID, teamID, userID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "team.member_removed",
		ResourceType: "team",
		ResourceID:   &teamID,
		Result:       audit.ResultSuccess,
		After:        &audit.MetaInput{Data: map[string]any{"userId": userID}, Allow: []string{"userId"}},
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

func (h *Handler) handleListGroups(w http.ResponseWriter, r *http.Request) {
	list, err := h.ListGroups(r.Context())
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"groups": list})
}

func (h *Handler) handleCreateGroup(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := requirePerm(tc, permissions.PermGroupCreate); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	var body struct {
		Slug        string  `json:"slug"`
		Name        string  `json:"name"`
		Description *string `json:"description"`
		TeamID      *string `json:"teamId"`
	}
	if err := decodeJSON(r, &body); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	slug, ok := validateSlug(body.Slug)
	name := strings.TrimSpace(body.Name)
	if !ok || name == "" || utf8.RuneCountInString(name) > 200 {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	var desc *string
	if body.Description != nil {
		d := strings.TrimSpace(*body.Description)
		if utf8.RuneCountInString(d) > 2000 {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		desc = &d
	}
	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if body.TeamID != nil && *body.TeamID != "" {
		if !db.IsUUID(*body.TeamID) {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		if err := h.assertTeamInOrg(ctx, scope, *body.TeamID); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
	} else {
		body.TeamID = nil
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var row GroupRow
	if err := tx.QueryRow(ctx, `
		INSERT INTO groups (id, organisation_id, team_id, slug, name, description)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING id, organisation_id, team_id, slug, name, description, created_at, updated_at
	`, db.NewUUIDv7(), scope.OrgID, body.TeamID, slug, name, desc).Scan(
		&row.ID, &row.OrganisationID, &row.TeamID, &row.Slug, &row.Name, &row.Description, &row.CreatedAt, &row.UpdatedAt,
	); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "group.created",
		ResourceType: "group",
		ResourceID:   &row.ID,
		Result:       audit.ResultSuccess,
		After:        &audit.MetaInput{Data: map[string]any{"slug": row.Slug}, Allow: []string{"slug"}},
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusCreated, map[string]any{"group": row})
}

func (h *Handler) handleListGroupMembers(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	members, err := h.ListGroupMembers(r.Context(), id)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"members": members})
}

func (h *Handler) handleAddGroupMember(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := requirePerm(tc, permissions.PermGroupManage); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	groupID := chi.URLParam(r, "id")
	var body struct {
		UserID string `json:"userId"`
	}
	_ = decodeJSON(r, &body)
	if !db.IsUUID(groupID) || !db.IsUUID(body.UserID) {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}

	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := h.assertGroupInOrg(ctx, scope, groupID); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := h.assertActiveMemberInOrg(ctx, scope, body.UserID); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var row GroupMembershipRow
	err = tx.QueryRow(ctx, `
		INSERT INTO group_memberships (id, organisation_id, group_id, user_id)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (group_id, user_id) DO NOTHING
		RETURNING id, organisation_id, group_id, user_id, created_at, updated_at
	`, db.NewUUIDv7(), scope.OrgID, groupID, body.UserID).Scan(
		&row.ID, &row.OrganisationID, &row.GroupID, &row.UserID, &row.CreatedAt, &row.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		if err := tx.QueryRow(ctx, `
			SELECT id, organisation_id, group_id, user_id, created_at, updated_at
			FROM group_memberships
			WHERE organisation_id = $1 AND group_id = $2 AND user_id = $3
			LIMIT 1
		`, scope.OrgID, groupID, body.UserID).Scan(
			&row.ID, &row.OrganisationID, &row.GroupID, &row.UserID, &row.CreatedAt, &row.UpdatedAt,
		); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		_ = tx.Commit(ctx)
		middleware.WriteJSON(w, http.StatusCreated, map[string]any{"member": row})
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "group.member_added",
		ResourceType: "group",
		ResourceID:   &groupID,
		Result:       audit.ResultSuccess,
		After:        &audit.MetaInput{Data: map[string]any{"userId": body.UserID}, Allow: []string{"userId"}},
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusCreated, map[string]any{"member": row})
}

func (h *Handler) handleRemoveGroupMember(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := requirePerm(tc, permissions.PermGroupManage); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	groupID := chi.URLParam(r, "id")
	userID := chi.URLParam(r, "userId")
	if !db.IsUUID(groupID) || !db.IsUUID(userID) {
		middleware.WriteError(w, r, db.ErrValidation())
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

	tag, err := tx.Exec(ctx, `
		DELETE FROM group_memberships
		WHERE organisation_id = $1 AND group_id = $2 AND user_id = $3
	`, scope.OrgID, groupID, userID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "group.member_removed",
		ResourceType: "group",
		ResourceID:   &groupID,
		Result:       audit.ResultSuccess,
		After:        &audit.MetaInput{Data: map[string]any{"userId": userID}, Allow: []string{"userId"}},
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

func (h *Handler) handleListClients(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	page := 1
	if raw := strings.TrimSpace(r.URL.Query().Get("page")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 1 && n <= 100_000 {
			page = n
		}
	}
	res, err := h.ListClients(r.Context(), q, page)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) handleCreateClient(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := requirePerm(tc, permissions.PermClientCreate); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	var body struct {
		DisplayName    string  `json:"displayName"`
		ContactEmail   *string `json:"contactEmail"`
		ContactPhone   *string `json:"contactPhone"`
		LinkedUserID   *string `json:"linkedUserId"`
		AssignedTeamID *string `json:"assignedTeamId"`
		Notes          *string `json:"notes"`
	}
	if err := decodeJSON(r, &body); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	displayName := strings.TrimSpace(body.DisplayName)
	if displayName == "" || utf8.RuneCountInString(displayName) > 200 {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	var email, phone, notes *string
	if body.ContactEmail != nil {
		e := strings.TrimSpace(*body.ContactEmail)
		if !isValidEmail(e) {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		email = &e
	}
	if body.ContactPhone != nil {
		p := strings.TrimSpace(*body.ContactPhone)
		if utf8.RuneCountInString(p) > 50 {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		phone = &p
	}
	if body.Notes != nil {
		n := strings.TrimSpace(*body.Notes)
		if utf8.RuneCountInString(n) > 5000 {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		notes = &n
	}

	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if body.AssignedTeamID != nil && *body.AssignedTeamID != "" {
		if !db.IsUUID(*body.AssignedTeamID) {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		if err := h.assertTeamInOrg(ctx, scope, *body.AssignedTeamID); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
	} else {
		body.AssignedTeamID = nil
	}
	if body.LinkedUserID != nil && *body.LinkedUserID != "" {
		if !db.IsUUID(*body.LinkedUserID) {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		if *body.LinkedUserID != tc.UserID {
			if err := h.assertActiveMemberInOrg(ctx, scope, *body.LinkedUserID); err != nil {
				middleware.WriteError(w, r, err)
				return
			}
		}
	} else {
		body.LinkedUserID = nil
	}

	id := db.NewUUIDv7()
	sealedEmail, sealedPhone, sealedNotes := email, phone, notes
	if h.crypto != nil {
		if sealedEmail, err = h.crypto.SealOptionalField(ctx, scope.OrgID, "clients", "contact_email", id, email); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		if sealedPhone, err = h.crypto.SealOptionalField(ctx, scope.OrgID, "clients", "contact_phone", id, phone); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		if sealedNotes, err = h.crypto.SealOptionalField(ctx, scope.OrgID, "clients", "notes", id, notes); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var row ClientRow
	if err := tx.QueryRow(ctx, `
		INSERT INTO clients (id, organisation_id, display_name, contact_email, contact_phone, linked_user_id, assigned_team_id, notes)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		RETURNING id, organisation_id, display_name, contact_email, contact_phone,
		          linked_user_id, assigned_team_id, notes, created_at, updated_at, deleted_at
	`, id, scope.OrgID, displayName, sealedEmail, sealedPhone, body.LinkedUserID, body.AssignedTeamID, sealedNotes).Scan(
		&row.ID, &row.OrganisationID, &row.DisplayName, &row.ContactEmail, &row.ContactPhone,
		&row.LinkedUserID, &row.AssignedTeamID, &row.Notes, &row.CreatedAt, &row.UpdatedAt, &row.DeletedAt,
	); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "client.created",
		ResourceType: "client",
		ResourceID:   &row.ID,
		Result:       audit.ResultSuccess,
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := h.openClientRow(ctx, scope.OrgID, &row); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusCreated, map[string]any{"client": row})
}

func (h *Handler) handleAssignClient(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := requirePerm(tc, permissions.PermClientAssignTeam); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	clientID := chi.URLParam(r, "id")
	if !db.IsUUID(clientID) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	var body struct {
		AssignedTeamID string `json:"assignedTeamId"`
	}
	_ = decodeJSON(r, &body)
	if !db.IsUUID(body.AssignedTeamID) {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}

	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := h.assertTeamInOrg(ctx, scope, body.AssignedTeamID); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var row ClientRow
	err = tx.QueryRow(ctx, `
		UPDATE clients
		SET assigned_team_id = $1, updated_at = now()
		WHERE organisation_id = $2 AND id = $3 AND deleted_at IS NULL
		RETURNING id, organisation_id, display_name, contact_email, contact_phone,
		          linked_user_id, assigned_team_id, notes, created_at, updated_at, deleted_at
	`, body.AssignedTeamID, scope.OrgID, clientID).Scan(
		&row.ID, &row.OrganisationID, &row.DisplayName, &row.ContactEmail, &row.ContactPhone,
		&row.LinkedUserID, &row.AssignedTeamID, &row.Notes, &row.CreatedAt, &row.UpdatedAt, &row.DeletedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "client.assigned",
		ResourceType: "client",
		ResourceID:   &clientID,
		Result:       audit.ResultSuccess,
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := h.openClientRow(ctx, scope.OrgID, &row); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"client": row})
}
