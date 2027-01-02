package correspondence

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/db"
)

func noticeHref(resourceType, resourceID, applicationID *string) *string {
	if resourceType == nil {
		return nil
	}
	strPtr := func(s string) *string { return &s }
	switch *resourceType {
	case "application":
		if resourceID != nil && *resourceID != "" {
			return strPtr("/applications/" + *resourceID)
		}
	case "evidence", "evidence_request":
		if applicationID != nil && *applicationID != "" {
			return strPtr("/applications/" + *applicationID + "#evidence-heading")
		}
	case "decision":
		if applicationID != nil && *applicationID != "" {
			return strPtr("/applications/" + *applicationID + "#committee-heading")
		}
	case "meeting":
		if resourceID != nil && *resourceID != "" {
			return strPtr("/meetings/" + *resourceID)
		}
	case "calendar_event":
		return strPtr("/meetings")
	case "task":
		return strPtr("/board")
	case "break_glass_request":
		return strPtr("/settings/break-glass")
	case "organisation_key":
		return strPtr("/settings/encryption-keys")
	}
	return nil
}

// ListNotifications returns the signed-in member's tenant- and user-scoped inbox.
func (h *Handler) ListNotifications(ctx context.Context, limit int) ([]NotificationListItem, int, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, 0, err
	}
	if limit < 1 {
		limit = 50
	}
	if limit > 100 {
		limit = 100
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, 0, err
	}

	type rawNotice struct {
		NotificationListItem
		resourceType *string
		resourceID   *string
	}
	rows, err := scope.Query(ctx,
		`SELECT id, type, title, body, resource_type, resource_id, read_at, created_at
		 FROM notifications
		 WHERE organisation_id = $1 AND user_id = $2
		 ORDER BY created_at DESC
		 LIMIT $3`,
		scope.OrgID, tc.UserID, limit,
	)
	if err != nil {
		return nil, 0, err
	}
	var raw []rawNotice
	var evIDs, reqIDs, decIDs []string
	for rows.Next() {
		var n rawNotice
		if err := rows.Scan(&n.ID, &n.Type, &n.Title, &n.Body, &n.resourceType, &n.resourceID, &n.ReadAt, &n.CreatedAt); err != nil {
			rows.Close()
			return nil, 0, err
		}
		if n.resourceType != nil && n.resourceID != nil && db.IsUUID(*n.resourceID) {
			switch *n.resourceType {
			case "evidence":
				evIDs = append(evIDs, *n.resourceID)
			case "evidence_request":
				reqIDs = append(reqIDs, *n.resourceID)
			case "decision":
				decIDs = append(decIDs, *n.resourceID)
			}
		}
		raw = append(raw, n)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	caseMap := make(map[string]string)
	loadCaseMap := func(table string, ids []string) error {
		if len(ids) == 0 {
			return nil
		}
		r, err := scope.Query(ctx,
			`SELECT id, application_id FROM `+table+`
			 WHERE organisation_id = $1 AND id = ANY($2::uuid[])`,
			scope.OrgID, ids,
		)
		if err != nil {
			return err
		}
		defer r.Close()
		for r.Next() {
			var id string
			var appID *string
			if err := r.Scan(&id, &appID); err != nil {
				return err
			}
			if appID != nil && *appID != "" {
				caseMap[id] = *appID
			}
		}
		return r.Err()
	}
	if err := loadCaseMap("evidence", evIDs); err != nil {
		return nil, 0, err
	}
	if err := loadCaseMap("evidence_requests", reqIDs); err != nil {
		return nil, 0, err
	}
	if err := loadCaseMap("decisions", decIDs); err != nil {
		return nil, 0, err
	}

	var unread int
	if err := scope.QueryRow(ctx,
		`SELECT COUNT(*) FROM notifications
		 WHERE organisation_id = $1 AND user_id = $2 AND read_at IS NULL`,
		scope.OrgID, tc.UserID,
	).Scan(&unread); err != nil {
		return nil, 0, err
	}

	items := make([]NotificationListItem, len(raw))
	for i, n := range raw {
		var appIDPtr *string
		if n.resourceID != nil {
			if aid, ok := caseMap[*n.resourceID]; ok {
				appIDPtr = &aid
			}
		}
		n.NotificationListItem.Href = noticeHref(n.resourceType, n.resourceID, appIDPtr)
		items[i] = n.NotificationListItem
	}
	return items, unread, nil
}

// MarkNotificationRead marks one unread notification in the current user's inbox as read.
func (h *Handler) MarkNotificationRead(ctx context.Context, id string) (int, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return 0, err
	}
	if !db.IsUUID(id) {
		return 0, db.ErrValidation("Invalid request")
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return 0, err
	}
	tag, err := scope.Exec(ctx,
		`UPDATE notifications
		 SET read_at = now(), updated_at = now()
		 WHERE organisation_id = $1 AND user_id = $2 AND id = $3 AND read_at IS NULL`,
		scope.OrgID, tc.UserID, id,
	)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

// MarkAllNotificationsRead marks every unread notification in the current user's inbox as read.
func (h *Handler) MarkAllNotificationsRead(ctx context.Context) (int, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return 0, err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return 0, err
	}
	tag, err := scope.Exec(ctx,
		`UPDATE notifications
		 SET read_at = now(), updated_at = now()
		 WHERE organisation_id = $1 AND user_id = $2 AND read_at IS NULL`,
		scope.OrgID, tc.UserID,
	)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

// GetEmailNotificationPreference returns the current member's email-copy preference.
func (h *Handler) GetEmailNotificationPreference(ctx context.Context) (bool, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return false, err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return false, err
	}
	var enabled bool
	err = scope.QueryRow(ctx,
		`SELECT email_notifications FROM memberships
		 WHERE organisation_id = $1 AND user_id = $2 AND status = 'active'
		 LIMIT 1`,
		scope.OrgID, tc.UserID,
	).Scan(&enabled)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return enabled, nil
}

// SetEmailNotificationPreference toggles the current member's email-copy preference.
func (h *Handler) SetEmailNotificationPreference(ctx context.Context, enabled bool) (bool, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return false, err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return false, err
	}
	var out bool
	tx, err := scope.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	err = tx.QueryRow(ctx,
		`UPDATE memberships
		 SET email_notifications = $1, updated_at = now()
		 WHERE organisation_id = $2 AND user_id = $3 AND status = 'active'
		 RETURNING email_notifications`,
		enabled, scope.OrgID, tc.UserID,
	).Scan(&out)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, db.ErrForbidden()
	}
	if err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return out, nil
}
