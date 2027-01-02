package governance

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
	"github.com/jusso-dev/BlakPath/backend/internal/storage"
)

var (
	exportDateRe     = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	validReportTypes = map[string]bool{
		"applications":         true,
		"decisions":            true,
		"certificates":         true,
		"destruction_register": true,
	}
	validAppStatuses = map[string]bool{
		"draft":               true,
		"submitted":           true,
		"intake_review":       true,
		"awaiting_evidence":   true,
		"in_review":           true,
		"ready_for_committee": true,
		"in_committee":        true,
		"decided":             true,
		"withdrawn":           true,
		"closed":              true,
	}
)

// ExportRequestRow represents a row from `export_requests`.
type ExportRequestRow struct {
	ID                string          `json:"id"`
	OrganisationID    string          `json:"organisationId"`
	RequestedByUserID *string         `json:"requestedByUserId"`
	Type              string          `json:"type"`
	Params            json.RawMessage `json:"params"`
	Status            string          `json:"status"`
	StartedAt         *time.Time      `json:"startedAt"`
	Attempts          int             `json:"attempts"`
	ObjectKey         *string         `json:"objectKey"`
	RowCount          *int64          `json:"rowCount"`
	Error             *string         `json:"error"`
	ExpiresAt         *time.Time      `json:"expiresAt"`
	CompletedAt       *time.Time      `json:"completedAt"`
	CreatedAt         time.Time       `json:"createdAt"`
	UpdatedAt         time.Time       `json:"updatedAt"`
}

func scanExportRow(row pgx.Row) (ExportRequestRow, error) {
	var e ExportRequestRow
	var paramsRaw []byte
	err := row.Scan(
		&e.ID, &e.OrganisationID, &e.RequestedByUserID, &e.Type, &paramsRaw,
		&e.Status, &e.StartedAt, &e.Attempts, &e.ObjectKey, &e.RowCount,
		&e.Error, &e.ExpiresAt, &e.CompletedAt, &e.CreatedAt, &e.UpdatedAt,
	)
	if len(paramsRaw) > 0 {
		e.Params = json.RawMessage(paramsRaw)
	} else {
		e.Params = json.RawMessage("null")
	}
	return e, err
}

// ListExports lists export requests for the active organisation.
func (h *Handler) ListExports(ctx context.Context) ([]ExportRequestRow, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireAnyPerm(tc, permissions.PermReportView, permissions.PermReportExport); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		return nil, err
	}
	rows, err := scope.Query(ctx, `
		SELECT id, organisation_id, requested_by_user_id, type, params, status,
		       started_at, attempts, object_key, row_count, error, expires_at,
		       completed_at, created_at, updated_at
		FROM export_requests
		WHERE organisation_id = $1
		ORDER BY created_at DESC
	`, scope.OrgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ExportRequestRow, 0)
	for rows.Next() {
		e, err := scanExportRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (h *Handler) handleListExports(w http.ResponseWriter, r *http.Request) {
	items, err := h.ListExports(r.Context())
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) handleRequestExport(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := requirePerm(tc, permissions.PermReportExport); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	var body struct {
		Type   string  `json:"type"`
		Status *string `json:"status"`
		From   *string `json:"from"`
		To     *string `json:"to"`
	}
	if err := decodeJSON(r, &body); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if !validReportTypes[body.Type] {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	filters := make(map[string]any)
	var fromVal, toVal string
	if body.Status != nil && *body.Status != "" {
		if body.Type != "applications" || !validAppStatuses[*body.Status] {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		filters["status"] = *body.Status
	}
	if body.From != nil && *body.From != "" {
		if !exportDateRe.MatchString(*body.From) {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		fromVal = *body.From
		filters["from"] = fromVal
	}
	if body.To != nil && *body.To != "" {
		if !exportDateRe.MatchString(*body.To) {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		toVal = *body.To
		filters["to"] = toVal
	}
	if fromVal != "" && toVal != "" && fromVal > toVal {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}

	var paramsJSON *string
	if len(filters) > 0 {
		b, err := json.Marshal(filters)
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		s := string(b)
		paramsJSON = &s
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
	row, err := scanExportRow(tx.QueryRow(ctx, `
		INSERT INTO export_requests (id, organisation_id, requested_by_user_id, type, status, params)
		VALUES ($1, $2, $3, $4, 'pending', $5::jsonb)
		RETURNING id, organisation_id, requested_by_user_id, type, params, status,
		          started_at, attempts, object_key, row_count, error, expires_at,
		          completed_at, created_at, updated_at
	`, id, scope.OrgID, tc.UserID, body.Type, paramsJSON))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	afterData := map[string]any{"type": body.Type}
	for k, v := range filters {
		afterData[k] = v
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "export.requested",
		ResourceType: "export",
		ResourceID:   &row.ID,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data:  afterData,
			Allow: []string{"type", "status", "from", "to"},
		},
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if h.enqueueExport != nil {
		_ = h.enqueueExport(ctx, scope.OrgID, row.ID, tc.CorrelationID)
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"id":     row.ID,
		"type":   row.Type,
		"status": row.Status,
	})
}

func (h *Handler) handleDownloadExport(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	w.Header().Set("Cache-Control", "no-store")
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := requirePerm(tc, permissions.PermReportExport); err != nil {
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
	row, err := scanExportRow(scope.QueryRow(ctx, `
		SELECT id, organisation_id, requested_by_user_id, type, params, status,
		       started_at, attempts, object_key, row_count, error, expires_at,
		       completed_at, created_at, updated_at
		FROM export_requests
		WHERE organisation_id = $1 AND id = $2
		LIMIT 1
	`, scope.OrgID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if row.Status != "ready" || row.ObjectKey == nil || *row.ObjectKey == "" {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if row.ExpiresAt != nil && row.ExpiresAt.Before(h.now()) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if h.store == nil {
		middleware.WriteError(w, r, errors.New("object storage is not configured"))
		return
	}

	signed, err := h.store.PresignDownload(ctx, storage.PresignDownloadParams{
		OrgID:    tc.OrganisationID,
		Key:      *row.ObjectKey,
		FileName: row.Type + "-" + row.ID + ".csv",
	})
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if _, err := audit.RecordAudit(ctx, h.pool, audit.EventInput{
		Action:       "export.downloaded",
		ResourceType: "export",
		ResourceID:   &id,
		Result:       audit.ResultSuccess,
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		middleware.WriteJSON(w, http.StatusOK, map[string]string{"url": signed.URL})
		return
	}
	http.Redirect(w, r, signed.URL, http.StatusTemporaryRedirect)
}
