package integrations

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
)

var validApplicationStatuses = map[string]struct{}{
	"draft":                {},
	"submitted":            {},
	"under_review":         {},
	"information_required": {},
	"ready_for_committee":  {},
	"decided":              {},
	"withdrawn":            {},
	"closed":               {},
}

// ListApplicationsQuery holds validated pagination and filter options for v1 & MCP.
type ListApplicationsQuery struct {
	Status         string
	AssigneeUserID string
	Q              string
	Cursor         string
	Limit          int
	Offset         int
}

// V1ApplicationSummary is the safe list item returned by GET /api/v1/applications.
type V1ApplicationSummary struct {
	ID        string    `json:"id"`
	Reference string    `json:"reference"`
	Status    string    `json:"status"`
	Priority  string    `json:"priority"`
	CreatedAt time.Time `json:"createdAt"`
}

// V1ApplicationDetail is the single-record view returned by GET /api/v1/applications/{id}.
type V1ApplicationDetail struct {
	ID            string     `json:"id"`
	Reference     string     `json:"reference"`
	ApplicantName string     `json:"applicantName"`
	Status        string     `json:"status"`
	Priority      string     `json:"priority"`
	SubmittedAt   *time.Time `json:"submittedAt"`
	DecidedAt     *time.Time `json:"decidedAt"`
	CreatedAt     time.Time  `json:"createdAt"`
}

// ListApplicationsResult is the paginated response shape for application listing.
type ListApplicationsResult struct {
	Items      []V1ApplicationSummary `json:"items"`
	Limit      int                    `json:"limit"`
	Offset     int                    `json:"offset"`
	NextCursor *string                `json:"nextCursor"`
}

// ParseListApplicationsQuery validates query params prior to API key auth so
// bad params always yield 400 VALIDATION_ERROR.
func ParseListApplicationsQuery(r *http.Request) (ListApplicationsQuery, error) {
	q := r.URL.Query()
	out := ListApplicationsQuery{
		Status:         strings.TrimSpace(q.Get("status")),
		AssigneeUserID: strings.TrimSpace(q.Get("assigneeUserId")),
		Q:              strings.TrimSpace(q.Get("q")),
		Cursor:         strings.TrimSpace(q.Get("cursor")),
		Limit:          50,
		Offset:         0,
	}
	if out.Status != "" {
		if _, ok := validApplicationStatuses[out.Status]; !ok {
			return out, db.ErrValidation()
		}
	}
	if out.AssigneeUserID != "" && !db.IsUUID(out.AssigneeUserID) {
		return out, db.ErrValidation()
	}
	if len(out.Q) > 200 {
		return out, db.ErrValidation()
	}
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		n, err := strconv.Atoi(rawLimit)
		if err != nil || n < 1 || n > 100 {
			return out, db.ErrValidation()
		}
		out.Limit = n
	}
	if rawOffset := strings.TrimSpace(q.Get("offset")); rawOffset != "" {
		n, err := strconv.Atoi(rawOffset)
		if err != nil || n < 0 || n > 10_000 {
			return out, db.ErrValidation()
		}
		out.Offset = n
	}
	if out.Cursor != "" {
		if _, _, err := decodeAppCursor(out.Cursor); err != nil {
			return out, db.ErrValidation()
		}
	}
	return out, nil
}

func encodeAppCursor(createdAt time.Time, id string) string {
	raw := createdAt.UTC().Format(time.RFC3339Nano) + "|" + id
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func decodeAppCursor(cursor string) (time.Time, string, error) {
	b, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return time.Time{}, "", err
	}
	parts := strings.SplitN(string(b), "|", 2)
	if len(parts) != 2 || !db.IsUUID(parts[1]) {
		return time.Time{}, "", errors.New("invalid cursor")
	}
	ts, err := time.Parse(time.RFC3339Nano, parts[0])
	if err != nil {
		return time.Time{}, "", err
	}
	return ts.UTC(), parts[1], nil
}

func (h *Handler) listApplicationsForTenant(ctx context.Context, tc *db.TenantContext, q ListApplicationsQuery) (ListApplicationsResult, error) {
	canAny := tc.HasPermission(string(permissions.PermApplicationReadAny))
	canAssigned := tc.HasPermission(string(permissions.PermApplicationReadAssigned))
	canOwn := tc.HasPermission(string(permissions.PermApplicationReadOwn))
	if !canAny && !canAssigned && !canOwn {
		return ListApplicationsResult{
			Items:      []V1ApplicationSummary{},
			Limit:      q.Limit,
			Offset:     q.Offset,
			NextCursor: nil,
		}, nil
	}

	var (
		clauses []string
		args    []any
	)
	addArg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}

	clauses = append(clauses, "organisation_id = "+addArg(tc.OrganisationID))
	clauses = append(clauses, "deleted_at IS NULL")

	if !canAny {
		var scopeOr []string
		if canAssigned {
			scopeOr = append(scopeOr, "current_assignee_user_id = "+addArg(tc.UserID))
		}
		if canOwn {
			scopeOr = append(scopeOr, "applicant_user_id = "+addArg(tc.UserID))
		}
		clauses = append(clauses, "("+strings.Join(scopeOr, " OR ")+")")
	}

	if q.Status != "" {
		clauses = append(clauses, "status = "+addArg(q.Status))
	}
	if q.AssigneeUserID != "" {
		clauses = append(clauses, "current_assignee_user_id = "+addArg(q.AssigneeUserID))
	}
	if q.Q != "" {
		if h.crypto == nil {
			return ListApplicationsResult{Items: []V1ApplicationSummary{}, Limit: q.Limit, Offset: q.Offset}, nil
		}
		bidxKey, err := h.crypto.BlindIndexKey(ctx, tc.OrganisationID)
		if err != nil {
			return ListApplicationsResult{}, err
		}
		digest := crypto.BlindIndex(bidxKey, q.Q)
		p := addArg(digest)
		clauses = append(clauses, fmt.Sprintf("(reference_bidx = %s OR applicant_name_bidx = %s OR %s = ANY(applicant_name_token_bidx))", p, p, p))
	}

	if q.Cursor != "" {
		curTS, curID, err := decodeAppCursor(q.Cursor)
		if err != nil {
			return ListApplicationsResult{}, db.ErrValidation()
		}
		tsArg := addArg(curTS)
		idArg := addArg(curID)
		clauses = append(clauses, fmt.Sprintf("(created_at < %s OR (created_at = %s AND id < %s))", tsArg, tsArg, idArg))
	}

	limitArg := addArg(q.Limit + 1)
	sqlQuery := `SELECT id, reference, status, priority, created_at
		FROM applications
		WHERE ` + strings.Join(clauses, " AND ") + `
		ORDER BY created_at DESC, id DESC
		LIMIT ` + limitArg
	if q.Cursor == "" && q.Offset > 0 {
		sqlQuery += " OFFSET " + addArg(q.Offset)
	}

	rows, err := h.pool.Query(ctx, sqlQuery, args...)
	if err != nil {
		return ListApplicationsResult{}, err
	}
	defer rows.Close()

	items := make([]V1ApplicationSummary, 0, q.Limit)
	for rows.Next() {
		var a V1ApplicationSummary
		if err := rows.Scan(&a.ID, &a.Reference, &a.Status, &a.Priority, &a.CreatedAt); err != nil {
			return ListApplicationsResult{}, err
		}
		items = append(items, a)
	}
	if err := rows.Err(); err != nil {
		return ListApplicationsResult{}, err
	}

	var nextCursor *string
	if len(items) > q.Limit {
		items = items[:q.Limit]
		tail := items[len(items)-1]
		c := encodeAppCursor(tail.CreatedAt, tail.ID)
		nextCursor = &c
	}

	return ListApplicationsResult{
		Items:      items,
		Limit:      q.Limit,
		Offset:     q.Offset,
		NextCursor: nextCursor,
	}, nil
}

func (h *Handler) getApplicationForTenant(ctx context.Context, tc *db.TenantContext, id string) (*V1ApplicationDetail, error) {
	if !db.IsUUID(id) {
		return nil, db.ErrForbidden()
	}
	canAny := tc.HasPermission(string(permissions.PermApplicationReadAny))
	canAssigned := tc.HasPermission(string(permissions.PermApplicationReadAssigned))
	canOwn := tc.HasPermission(string(permissions.PermApplicationReadOwn))
	if !canAny && !canAssigned && !canOwn {
		return nil, db.ErrForbidden()
	}

	var (
		detail          V1ApplicationDetail
		storedName      string
		assigneeUserID  *string
		applicantUserID *string
	)
	err := h.pool.QueryRow(ctx,
		`SELECT id, reference, applicant_name, status, priority, submitted_at, decided_at, created_at,
		        current_assignee_user_id, applicant_user_id
		 FROM applications
		 WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
		 LIMIT 1`,
		tc.OrganisationID, id,
	).Scan(
		&detail.ID, &detail.Reference, &storedName, &detail.Status, &detail.Priority,
		&detail.SubmittedAt, &detail.DecidedAt, &detail.CreatedAt,
		&assigneeUserID, &applicantUserID,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrForbidden()
	}
	if err != nil {
		return nil, err
	}

	allowed := canAny ||
		(canAssigned && assigneeUserID != nil && *assigneeUserID == tc.UserID) ||
		(canOwn && applicantUserID != nil && *applicantUserID == tc.UserID)
	if !allowed {
		return nil, db.ErrForbidden()
	}

	if h.crypto != nil {
		opened, err := h.crypto.OpenField(ctx, tc.OrganisationID, "applications", "applicant_name", detail.ID, storedName)
		if err != nil {
			return nil, err
		}
		detail.ApplicantName = opened
	} else {
		detail.ApplicantName = storedName
	}

	// Audit the view inside the API key's TenantContext.
	_, _ = audit.RecordAudit(db.WithTenantContext(ctx, tc), h.pool, audit.EventInput{
		Action:       "application.viewed",
		ResourceType: "application",
		ResourceID:   &detail.ID,
		Result:       audit.ResultSuccess,
	})

	return &detail, nil
}

// GET /api/v1/applications — list applications visible to the Bearer bp_... API key.
func (h *Handler) handleV1ListApplications(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	query, err := ParseListApplicationsQuery(r)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	tc, err := h.ResolveAPIKey(ctx, r, middleware.RequestLimits.API)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	res, err := h.listApplicationsForTenant(db.WithTenantContext(ctx, tc), tc, query)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, res)
}

// GET /api/v1/applications/{id} — fetch one application via Bearer bp_... API key.
func (h *Handler) handleV1GetApplication(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := chi.URLParam(r, "id")
	tc, err := h.ResolveAPIKey(ctx, r, middleware.RequestLimits.API)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	detail, err := h.getApplicationForTenant(db.WithTenantContext(ctx, tc), tc, id)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, detail)
}
