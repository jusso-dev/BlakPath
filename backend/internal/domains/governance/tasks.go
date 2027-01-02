package governance

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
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

var (
	validTaskColumns = map[string]bool{
		"todo":        true,
		"in_progress": true,
		"blocked":     true,
		"done":        true,
	}
	validTaskPriorities = map[string]bool{
		"low":    true,
		"normal": true,
		"high":   true,
		"urgent": true,
	}
)

// TaskRow represents a row in `tasks`.
type TaskRow struct {
	ID              string     `json:"id"`
	OrganisationID  string     `json:"organisationId"`
	Title           string     `json:"title"`
	Description     *string    `json:"description"`
	Status          string     `json:"status"`
	Priority        string     `json:"priority"`
	Position        float64    `json:"position"`
	AssigneeUserID  *string    `json:"assigneeUserId"`
	CreatedByUserID *string    `json:"createdByUserId"`
	ApplicationID   *string    `json:"applicationId"`
	DueAt           *time.Time `json:"dueAt"`
	CreatedAt       time.Time  `json:"createdAt"`
	UpdatedAt       time.Time  `json:"updatedAt"`
	Version         time.Time  `json:"version"`
	DeletedAt       *time.Time `json:"deletedAt"`
}

// BoardTaskView enriches TaskRow with the assignee's display name for pagedata.
type BoardTaskView struct {
	TaskRow
	AssigneeName *string `json:"assigneeName"`
}

// PositionBetween computes a fractional rank between two optional neighbour positions.
func PositionBetween(before, after *float64) float64 {
	if before != nil && after != nil {
		return (*before + *after) / 2
	}
	if before != nil {
		return *before + 1
	}
	if after != nil {
		return *after - 1
	}
	return 0
}

func scanTaskRow(row pgx.Row) (TaskRow, error) {
	var t TaskRow
	err := row.Scan(
		&t.ID, &t.OrganisationID, &t.Title, &t.Description, &t.Status, &t.Priority,
		&t.Position, &t.AssigneeUserID, &t.CreatedByUserID, &t.ApplicationID,
		&t.DueAt, &t.CreatedAt, &t.UpdatedAt, &t.Version, &t.DeletedAt,
	)
	return t, err
}

func (h *Handler) assertTenantAppForTask(ctx context.Context, scope *db.TenantScope, appID string) error {
	var id string
	err := scope.QueryRow(ctx, `
		SELECT id FROM applications
		WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
		LIMIT 1
	`, scope.OrgID, appID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.ErrForbidden()
	}
	return err
}

func (h *Handler) loadTaskInOrg(ctx context.Context, scope *db.TenantScope, id string) (TaskRow, bool, error) {
	if !db.IsUUID(id) {
		return TaskRow{}, false, nil
	}
	t, err := scanTaskRow(scope.QueryRow(ctx, `
		SELECT id, organisation_id, title, description, status, priority,
		       position, assignee_user_id, created_by_user_id, application_id,
		       due_at, created_at, updated_at, version, deleted_at
		FROM tasks
		WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
		LIMIT 1
	`, scope.OrgID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return TaskRow{}, false, nil
	}
	if err != nil {
		return TaskRow{}, false, err
	}
	if err := scope.AssertOwned(t.OrganisationID); err != nil {
		return TaskRow{}, false, err
	}
	return t, true, nil
}

// ListTasks returns every live task in the active organisation.
func (h *Handler) ListTasks(ctx context.Context) ([]TaskRow, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireAnyPerm(tc, permissions.PermApplicationReadAssigned, permissions.PermApplicationReadAny); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		return nil, err
	}
	rows, err := scope.Query(ctx, `
		SELECT id, organisation_id, title, description, status, priority,
		       position, assignee_user_id, created_by_user_id, application_id,
		       due_at, created_at, updated_at, version, deleted_at
		FROM tasks
		WHERE organisation_id = $1 AND deleted_at IS NULL
		ORDER BY status ASC, position ASC
	`, scope.OrgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]TaskRow, 0)
	for rows.Next() {
		t, err := scanTaskRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ListBoardTasks returns live tasks with assignee names for pagedata.
func (h *Handler) ListBoardTasks(ctx context.Context) ([]BoardTaskView, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireAnyPerm(tc, permissions.PermApplicationReadAssigned, permissions.PermApplicationReadAny); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		return nil, err
	}
	rows, err := scope.Query(ctx, `
		SELECT t.id, t.organisation_id, t.title, t.description, t.status, t.priority,
		       t.position, t.assignee_user_id, t.created_by_user_id, t.application_id,
		       t.due_at, t.created_at, t.updated_at, t.version, t.deleted_at,
		       u.name
		FROM tasks t
		LEFT JOIN memberships m ON m.organisation_id = $1 AND m.user_id = t.assignee_user_id
		LEFT JOIN users u ON u.id = m.user_id
		WHERE t.organisation_id = $1 AND t.deleted_at IS NULL
		ORDER BY t.status ASC, t.position ASC
	`, scope.OrgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]BoardTaskView, 0)
	for rows.Next() {
		var v BoardTaskView
		if err := rows.Scan(
			&v.ID, &v.OrganisationID, &v.Title, &v.Description, &v.Status, &v.Priority,
			&v.Position, &v.AssigneeUserID, &v.CreatedByUserID, &v.ApplicationID,
			&v.DueAt, &v.CreatedAt, &v.UpdatedAt, &v.Version, &v.DeletedAt,
			&v.AssigneeName,
		); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func parseFlexTime(raw json.RawMessage) (*time.Time, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, true
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, false
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			u := t.UTC()
			return &u, true
		}
	}
	return nil, false
}

func (h *Handler) handleListTasks(w http.ResponseWriter, r *http.Request) {
	list, err := h.ListTasks(r.Context())
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"tasks": list})
}

func (h *Handler) handleCreateTask(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := requireAnyPerm(tc, permissions.PermApplicationReadAny, permissions.PermApplicationAssign); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	var body struct {
		Title          string          `json:"title"`
		Description    *string         `json:"description"`
		Priority       *string         `json:"priority"`
		AssigneeUserID *string         `json:"assigneeUserId"`
		ApplicationID  *string         `json:"applicationId"`
		DueAt          json.RawMessage `json:"dueAt"`
	}
	if err := decodeJSON(r, &body); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	title := strings.TrimSpace(body.Title)
	if title == "" || utf8.RuneCountInString(title) > 200 {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	var desc *string
	if body.Description != nil {
		d := strings.TrimSpace(*body.Description)
		if utf8.RuneCountInString(d) > 5000 {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		desc = &d
	}
	priority := "normal"
	if body.Priority != nil && *body.Priority != "" {
		if !validTaskPriorities[*body.Priority] {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		priority = *body.Priority
	}
	dueAt, ok := parseFlexTime(body.DueAt)
	if !ok {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}

	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if body.AssigneeUserID != nil && *body.AssigneeUserID != "" {
		if !db.IsUUID(*body.AssigneeUserID) {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		if *body.AssigneeUserID != tc.UserID {
			if err := h.assertActiveMemberInOrg(ctx, scope, *body.AssigneeUserID); err != nil {
				middleware.WriteError(w, r, err)
				return
			}
		}
	} else {
		body.AssigneeUserID = nil
	}
	if body.ApplicationID != nil && *body.ApplicationID != "" {
		if !db.IsUUID(*body.ApplicationID) {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		if err := h.assertTenantAppForTask(ctx, scope, *body.ApplicationID); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
	} else {
		body.ApplicationID = nil
	}

	var maxPos *float64
	if err := scope.QueryRow(ctx, `
		SELECT max(position) FROM tasks
		WHERE organisation_id = $1 AND status = 'todo' AND deleted_at IS NULL
	`, scope.OrgID).Scan(&maxPos); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	pos := 0.0
	if maxPos != nil {
		pos = *maxPos + 1
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	row, err := scanTaskRow(tx.QueryRow(ctx, `
		INSERT INTO tasks (
			id, organisation_id, title, description, status, priority,
			position, assignee_user_id, created_by_user_id, application_id, due_at
		) VALUES ($1, $2, $3, $4, 'todo', $5, $6, $7, $8, $9, $10)
		RETURNING id, organisation_id, title, description, status, priority,
		          position, assignee_user_id, created_by_user_id, application_id,
		          due_at, created_at, updated_at, version, deleted_at
	`, db.NewUUIDv7(), scope.OrgID, title, desc, priority, pos, body.AssigneeUserID, tc.UserID, body.ApplicationID, dueAt))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "task.created",
		ResourceType: "task",
		ResourceID:   &row.ID,
		Result:       audit.ResultSuccess,
		After:        &audit.MetaInput{Data: map[string]any{"title": row.Title}, Allow: []string{"title"}},
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusCreated, map[string]any{"task": row})
}

func (h *Handler) handlePatchTask(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := requireAnyPerm(tc, permissions.PermApplicationReadAny, permissions.PermApplicationAssign); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	id := chi.URLParam(r, "id")
	var raw map[string]json.RawMessage
	if err := decodeJSON(r, &raw); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	// Assignment-only PATCH (only key is assigneeUserId, which may be null).
	if _, hasAssignee := raw["assigneeUserId"]; hasAssignee && len(raw) == 1 {
		var assignee *string
		if string(raw["assigneeUserId"]) != "null" {
			var uid string
			if err := json.Unmarshal(raw["assigneeUserId"], &uid); err != nil || !db.IsUUID(uid) {
				middleware.WriteError(w, r, db.ErrValidation())
				return
			}
			assignee = &uid
		}
		if _, found, err := h.loadTaskInOrg(ctx, scope, id); err != nil {
			middleware.WriteError(w, r, err)
			return
		} else if !found {
			middleware.WriteError(w, r, db.ErrForbidden())
			return
		}
		if assignee != nil && *assignee != tc.UserID {
			if err := h.assertActiveMemberInOrg(ctx, scope, *assignee); err != nil {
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
		row, err := scanTaskRow(tx.QueryRow(ctx, `
			UPDATE tasks SET assignee_user_id = $1, updated_at = now()
			WHERE organisation_id = $2 AND id = $3 AND deleted_at IS NULL
			RETURNING id, organisation_id, title, description, status, priority,
			          position, assignee_user_id, created_by_user_id, application_id,
			          due_at, created_at, updated_at, version, deleted_at
		`, assignee, scope.OrgID, id))
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
			Action:       "task.assigned",
			ResourceType: "task",
			ResourceID:   &id,
			Result:       audit.ResultSuccess,
			After:        &audit.MetaInput{Data: map[string]any{"assigneeUserId": assignee}, Allow: []string{"assigneeUserId"}},
		}); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		if err := tx.Commit(ctx); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		middleware.WriteJSON(w, http.StatusOK, map[string]any{"task": row})
		return
	}

	existing, found, err := h.loadTaskInOrg(ctx, scope, id)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if !found {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	title := existing.Title
	desc := existing.Description
	priority := existing.Priority
	assignee := existing.AssigneeUserID
	appID := existing.ApplicationID
	dueAt := existing.DueAt
	updatedAny := false

	if b, ok := raw["title"]; ok {
		var t string
		if err := json.Unmarshal(b, &t); err != nil {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		t = strings.TrimSpace(t)
		if t == "" || utf8.RuneCountInString(t) > 200 {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		title = t
		updatedAny = true
	}
	if b, ok := raw["description"]; ok {
		if string(b) == "null" {
			desc = nil
		} else {
			var d string
			if err := json.Unmarshal(b, &d); err != nil {
				middleware.WriteError(w, r, db.ErrValidation())
				return
			}
			d = strings.TrimSpace(d)
			if utf8.RuneCountInString(d) > 5000 {
				middleware.WriteError(w, r, db.ErrValidation())
				return
			}
			desc = &d
		}
		updatedAny = true
	}
	if b, ok := raw["priority"]; ok {
		var p string
		if err := json.Unmarshal(b, &p); err != nil || !validTaskPriorities[p] {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		priority = p
		updatedAny = true
	}
	if b, ok := raw["assigneeUserId"]; ok {
		var u string
		if err := json.Unmarshal(b, &u); err != nil || !db.IsUUID(u) {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		if u != tc.UserID {
			if err := h.assertActiveMemberInOrg(ctx, scope, u); err != nil {
				middleware.WriteError(w, r, err)
				return
			}
		}
		assignee = &u
		updatedAny = true
	}
	if b, ok := raw["applicationId"]; ok {
		var a string
		if err := json.Unmarshal(b, &a); err != nil || !db.IsUUID(a) {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		if err := h.assertTenantAppForTask(ctx, scope, a); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		appID = &a
		updatedAny = true
	}
	if b, ok := raw["dueAt"]; ok {
		parsed, valid := parseFlexTime(b)
		if !valid {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		dueAt = parsed
		updatedAny = true
	}
	if !updatedAny {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	row, err := scanTaskRow(tx.QueryRow(ctx, `
		UPDATE tasks
		SET title = $1, description = $2, priority = $3, assignee_user_id = $4,
		    application_id = $5, due_at = $6, updated_at = now()
		WHERE organisation_id = $7 AND id = $8 AND deleted_at IS NULL
		RETURNING id, organisation_id, title, description, status, priority,
		          position, assignee_user_id, created_by_user_id, application_id,
		          due_at, created_at, updated_at, version, deleted_at
	`, title, desc, priority, assignee, appID, dueAt, scope.OrgID, id))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "task.updated",
		ResourceType: "task",
		ResourceID:   &id,
		Result:       audit.ResultSuccess,
		After:        &audit.MetaInput{Data: map[string]any{"title": row.Title}, Allow: []string{"title"}},
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"task": row})
}

func (h *Handler) handleDeleteTask(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := requireAnyPerm(tc, permissions.PermApplicationReadAny, permissions.PermApplicationAssign); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	id := chi.URLParam(r, "id")
	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if _, found, err := h.loadTaskInOrg(ctx, scope, id); err != nil {
		middleware.WriteError(w, r, err)
		return
	} else if !found {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `
		UPDATE tasks SET deleted_at = now(), updated_at = now()
		WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
	`, scope.OrgID, id); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "task.deleted",
		ResourceType: "task",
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

func (h *Handler) handleMoveTask(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := requireAnyPerm(tc, permissions.PermApplicationReadAny, permissions.PermApplicationAssign); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	id := chi.URLParam(r, "id")
	var body struct {
		Status   string  `json:"status"`
		BeforeID *string `json:"beforeId"`
		AfterID  *string `json:"afterId"`
	}
	if err := decodeJSON(r, &body); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if !validTaskColumns[body.Status] {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	if body.BeforeID != nil && *body.BeforeID != "" && !db.IsUUID(*body.BeforeID) {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	if body.AfterID != nil && *body.AfterID != "" && !db.IsUUID(*body.AfterID) {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}

	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if _, found, err := h.loadTaskInOrg(ctx, scope, id); err != nil {
		middleware.WriteError(w, r, err)
		return
	} else if !found {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	posOf := func(neighbourID *string) (*float64, error) {
		if neighbourID == nil || *neighbourID == "" {
			return nil, nil
		}
		var pos float64
		err := scope.QueryRow(ctx, `
			SELECT position FROM tasks
			WHERE organisation_id = $1 AND id = $2 AND status = $3 AND deleted_at IS NULL
			LIMIT 1
		`, scope.OrgID, *neighbourID, body.Status).Scan(&pos)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		return &pos, nil
	}
	beforePos, err := posOf(body.BeforeID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	afterPos, err := posOf(body.AfterID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	newPos := PositionBetween(beforePos, afterPos)

	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	row, err := scanTaskRow(tx.QueryRow(ctx, `
		UPDATE tasks SET status = $1, position = $2, updated_at = now()
		WHERE organisation_id = $3 AND id = $4 AND deleted_at IS NULL
		RETURNING id, organisation_id, title, description, status, priority,
		          position, assignee_user_id, created_by_user_id, application_id,
		          due_at, created_at, updated_at, version, deleted_at
	`, body.Status, newPos, scope.OrgID, id))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "task.moved",
		ResourceType: "task",
		ResourceID:   &id,
		Result:       audit.ResultSuccess,
		After:        &audit.MetaInput{Data: map[string]any{"status": body.Status}, Allow: []string{"status"}},
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"task": row})
}
