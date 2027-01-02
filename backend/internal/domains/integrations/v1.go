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
	"draft":               {},
	"submitted":           {},
	"intake_review":       {},
	"awaiting_evidence":   {},
	"in_review":           {},
	"ready_for_committee": {},
	"in_committee":        {},
	"decided":             {},
	"withdrawn":           {},
	"closed":              {},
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

	rows, err := db.ScopeFor(h.pool, tc.OrganisationID).Query(ctx, sqlQuery, args...)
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
	err := db.ScopeFor(h.pool, tc.OrganisationID).QueryRow(ctx,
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

var (
	validDecisionStatuses = map[string]struct{}{
		"proposed":  {},
		"finalised": {},
		"withdrawn": {},
	}

	validMeetingStatuses = map[string]struct{}{
		"scheduled":   {},
		"in_progress": {},
		"completed":   {},
		"cancelled":   {},
	}
)

// ListDecisionsQuery holds validated pagination and filter options for GET /api/v1/decisions.
type ListDecisionsQuery struct {
	ApplicationID string
	Status        string
	Cursor        string
	Limit         int
	Offset        int
}

// V1DecisionSummary is the safe recorded-decision view returned by GET /api/v1/decisions.
// PRODUCT INVARIANT: Contains only recorded human decision metadata — zero
// automated-determination, score, confidence, or deliberation-rationale fields.
type V1DecisionSummary struct {
	ID              string     `json:"id"`
	ApplicationID   string     `json:"applicationId"`
	MeetingID       *string    `json:"meetingId"`
	ProposedOutcome string     `json:"proposedOutcome"`
	FinalOutcome    *string    `json:"finalOutcome"`
	Status          string     `json:"status"`
	FinalisedAt     *time.Time `json:"finalisedAt"`
	CreatedAt       time.Time  `json:"createdAt"`
}

// ListDecisionsResult is the paginated response shape for GET /api/v1/decisions.
type ListDecisionsResult struct {
	Items      []V1DecisionSummary `json:"items"`
	Limit      int                 `json:"limit"`
	Offset     int                 `json:"offset"`
	NextCursor *string             `json:"nextCursor"`
}

// ParseListDecisionsQuery validates GET /api/v1/decisions query parameters prior
// to API key auth so malformed params always yield 400 VALIDATION_ERROR.
func ParseListDecisionsQuery(r *http.Request) (ListDecisionsQuery, error) {
	q := r.URL.Query()
	out := ListDecisionsQuery{
		ApplicationID: strings.TrimSpace(q.Get("applicationId")),
		Status:        strings.TrimSpace(q.Get("status")),
		Cursor:        strings.TrimSpace(q.Get("cursor")),
		Limit:         50,
		Offset:        0,
	}
	if out.ApplicationID != "" && !db.IsUUID(out.ApplicationID) {
		return out, db.ErrValidation()
	}
	if out.Status != "" {
		if _, ok := validDecisionStatuses[out.Status]; !ok {
			return out, db.ErrValidation()
		}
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

// ListMeetingsQuery holds validated pagination and filter options for GET /api/v1/meetings.
type ListMeetingsQuery struct {
	Status string
	Cursor string
	Limit  int
	Offset int
}

// V1MeetingSummary is the non-confidential scheduling view returned by GET /api/v1/meetings.
// Confidential deliberation fields (minutes, notes, quorum_note) are NEVER projected.
type V1MeetingSummary struct {
	ID             string     `json:"id"`
	Title          string     `json:"title"`
	ScheduledStart time.Time  `json:"scheduledStart"`
	ScheduledEnd   *time.Time `json:"scheduledEnd"`
	Location       *string    `json:"location"`
	Status         string     `json:"status"`
	QuorumPresent  *bool      `json:"quorumPresent"`
	CreatedAt      time.Time  `json:"createdAt"`
}

// ListMeetingsResult is the paginated response shape for GET /api/v1/meetings.
type ListMeetingsResult struct {
	Items      []V1MeetingSummary `json:"items"`
	Limit      int                `json:"limit"`
	Offset     int                `json:"offset"`
	NextCursor *string            `json:"nextCursor"`
}

// ParseListMeetingsQuery validates GET /api/v1/meetings query parameters prior
// to API key auth so malformed params always yield 400 VALIDATION_ERROR.
func ParseListMeetingsQuery(r *http.Request) (ListMeetingsQuery, error) {
	q := r.URL.Query()
	out := ListMeetingsQuery{
		Status: strings.TrimSpace(q.Get("status")),
		Cursor: strings.TrimSpace(q.Get("cursor")),
		Limit:  50,
		Offset: 0,
	}
	if out.Status != "" {
		if _, ok := validMeetingStatuses[out.Status]; !ok {
			return out, db.ErrValidation()
		}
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

func canReadV1Decisions(tc *db.TenantContext) bool {
	if tc == nil {
		return false
	}
	return tc.HasPermission(string(permissions.PermApplicationReadAny)) ||
		tc.HasPermission(string(permissions.PermDecisionPropose)) ||
		tc.HasPermission(string(permissions.PermDecisionVote)) ||
		tc.HasPermission(string(permissions.PermDecisionFinalise))
}

func canReadV1Meetings(tc *db.TenantContext) bool {
	if tc == nil {
		return false
	}
	return tc.HasPermission(string(permissions.PermMeetingPackAccess)) ||
		tc.HasPermission(string(permissions.PermMeetingCreate)) ||
		tc.HasPermission(string(permissions.PermMeetingAgendaManage))
}

func canReadV1Statistics(tc *db.TenantContext) bool {
	if tc == nil {
		return false
	}
	return tc.HasPermission(string(permissions.PermReportView)) ||
		tc.HasPermission(string(permissions.PermApplicationReadAny))
}

func (h *Handler) recordV1ReadAudit(ctx context.Context, tc *db.TenantContext, result, reason, endpoint string, count *int) {
	if h.pool == nil || tc == nil {
		return
	}
	data := map[string]any{
		"keyId":    tc.UserID,
		"endpoint": endpoint,
	}
	allow := []string{"keyId", "endpoint"}
	if count != nil {
		data["count"] = *count
		allow = append(allow, "count")
	}
	r := reason
	_, _ = audit.RecordAudit(db.WithTenantContext(ctx, tc), h.pool, audit.EventInput{
		Action:       "search.performed",
		ResourceType: "api_key",
		ResourceID:   &tc.UserID,
		Result:       result,
		Reason:       &r,
		After: &audit.MetaInput{
			Data:  data,
			Allow: allow,
		},
	})
}

func (h *Handler) listDecisionsForTenant(ctx context.Context, tc *db.TenantContext, q ListDecisionsQuery) (ListDecisionsResult, error) {
	if !canReadV1Decisions(tc) {
		h.recordV1ReadAudit(ctx, tc, audit.ResultDenied, "v1.scope_denied", "/api/v1/decisions", nil)
		return ListDecisionsResult{}, db.ErrForbidden()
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

	if q.ApplicationID != "" {
		clauses = append(clauses, "application_id = "+addArg(q.ApplicationID))
	}
	if q.Status != "" {
		clauses = append(clauses, "status = "+addArg(q.Status))
	}
	if q.Cursor != "" {
		curTS, curID, err := decodeAppCursor(q.Cursor)
		if err != nil {
			return ListDecisionsResult{}, db.ErrValidation()
		}
		tsArg := addArg(curTS)
		idArg := addArg(curID)
		clauses = append(clauses, fmt.Sprintf("(created_at < %s OR (created_at = %s AND id < %s))", tsArg, tsArg, idArg))
	}

	limitArg := addArg(q.Limit + 1)
	sqlQuery := `SELECT id, application_id, meeting_id, proposed_outcome, final_outcome, status, finalised_at, created_at
		FROM decisions
		WHERE ` + strings.Join(clauses, " AND ") + `
		ORDER BY created_at DESC, id DESC
		LIMIT ` + limitArg
	if q.Cursor == "" && q.Offset > 0 {
		sqlQuery += " OFFSET " + addArg(q.Offset)
	}

	rows, err := db.ScopeFor(h.pool, tc.OrganisationID).Query(ctx, sqlQuery, args...)
	if err != nil {
		return ListDecisionsResult{}, err
	}
	defer rows.Close()

	items := make([]V1DecisionSummary, 0, q.Limit)
	for rows.Next() {
		var d V1DecisionSummary
		if err := rows.Scan(
			&d.ID, &d.ApplicationID, &d.MeetingID, &d.ProposedOutcome,
			&d.FinalOutcome, &d.Status, &d.FinalisedAt, &d.CreatedAt,
		); err != nil {
			return ListDecisionsResult{}, err
		}
		items = append(items, d)
	}
	if err := rows.Err(); err != nil {
		return ListDecisionsResult{}, err
	}

	var nextCursor *string
	if len(items) > q.Limit {
		items = items[:q.Limit]
		tail := items[len(items)-1]
		c := encodeAppCursor(tail.CreatedAt, tail.ID)
		nextCursor = &c
	}

	cnt := len(items)
	h.recordV1ReadAudit(ctx, tc, audit.ResultSuccess, "v1.decisions_listed", "/api/v1/decisions", &cnt)

	return ListDecisionsResult{
		Items:      items,
		Limit:      q.Limit,
		Offset:     q.Offset,
		NextCursor: nextCursor,
	}, nil
}

func (h *Handler) listMeetingsForTenant(ctx context.Context, tc *db.TenantContext, q ListMeetingsQuery) (ListMeetingsResult, error) {
	if !canReadV1Meetings(tc) {
		h.recordV1ReadAudit(ctx, tc, audit.ResultDenied, "v1.scope_denied", "/api/v1/meetings", nil)
		return ListMeetingsResult{}, db.ErrForbidden()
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

	if q.Status != "" {
		clauses = append(clauses, "status = "+addArg(q.Status))
	}
	if q.Cursor != "" {
		curTS, curID, err := decodeAppCursor(q.Cursor)
		if err != nil {
			return ListMeetingsResult{}, db.ErrValidation()
		}
		tsArg := addArg(curTS)
		idArg := addArg(curID)
		clauses = append(clauses, fmt.Sprintf("(scheduled_start < %s OR (scheduled_start = %s AND id < %s))", tsArg, tsArg, idArg))
	}

	limitArg := addArg(q.Limit + 1)
	// Deliberately NEVER select confidential minutes, notes, or quorum_note.
	sqlQuery := `SELECT id, title, scheduled_start, scheduled_end, location, status, quorum_present, created_at
		FROM meetings
		WHERE ` + strings.Join(clauses, " AND ") + `
		ORDER BY scheduled_start DESC, id DESC
		LIMIT ` + limitArg
	if q.Cursor == "" && q.Offset > 0 {
		sqlQuery += " OFFSET " + addArg(q.Offset)
	}

	rows, err := db.ScopeFor(h.pool, tc.OrganisationID).Query(ctx, sqlQuery, args...)
	if err != nil {
		return ListMeetingsResult{}, err
	}
	defer rows.Close()

	items := make([]V1MeetingSummary, 0, q.Limit)
	for rows.Next() {
		var m V1MeetingSummary
		if err := rows.Scan(
			&m.ID, &m.Title, &m.ScheduledStart, &m.ScheduledEnd,
			&m.Location, &m.Status, &m.QuorumPresent, &m.CreatedAt,
		); err != nil {
			return ListMeetingsResult{}, err
		}
		items = append(items, m)
	}
	if err := rows.Err(); err != nil {
		return ListMeetingsResult{}, err
	}

	var nextCursor *string
	if len(items) > q.Limit {
		items = items[:q.Limit]
		tail := items[len(items)-1]
		c := encodeAppCursor(tail.ScheduledStart, tail.ID)
		nextCursor = &c
	}

	cnt := len(items)
	h.recordV1ReadAudit(ctx, tc, audit.ResultSuccess, "v1.meetings_listed", "/api/v1/meetings", &cnt)

	return ListMeetingsResult{
		Items:      items,
		Limit:      q.Limit,
		Offset:     q.Offset,
		NextCursor: nextCursor,
	}, nil
}

func (h *Handler) getStatisticsForTenant(ctx context.Context, tc *db.TenantContext) (map[string]any, error) {
	if !canReadV1Statistics(tc) {
		h.recordV1ReadAudit(ctx, tc, audit.ResultDenied, "v1.scope_denied", "/api/v1/statistics", nil)
		return nil, db.ErrForbidden()
	}
	stats, err := h.readOrganisationStats(ctx, tc.OrganisationID)
	if err != nil {
		return nil, err
	}
	h.recordV1ReadAudit(ctx, tc, audit.ResultSuccess, "v1.statistics_viewed", "/api/v1/statistics", nil)
	return stats, nil
}

// GET /api/v1/decisions — list recorded committee decisions via Bearer bp_... API key.
func (h *Handler) handleV1ListDecisions(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	query, err := ParseListDecisionsQuery(r)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	tc, err := h.ResolveAPIKey(ctx, r, middleware.RequestLimits.API)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	res, err := h.listDecisionsForTenant(db.WithTenantContext(ctx, tc), tc, query)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, res)
}

// GET /api/v1/meetings — list non-confidential meeting scheduling metadata via Bearer bp_... API key.
func (h *Handler) handleV1ListMeetings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	query, err := ParseListMeetingsQuery(r)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	tc, err := h.ResolveAPIKey(ctx, r, middleware.RequestLimits.API)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	res, err := h.listMeetingsForTenant(db.WithTenantContext(ctx, tc), tc, query)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, res)
}

// GET /api/v1/statistics — return aggregate tenant counts matching MCP organisation_stats (zero PII).
func (h *Handler) handleV1GetStatistics(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := h.ResolveAPIKey(ctx, r, middleware.RequestLimits.API)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	stats, err := h.getStatisticsForTenant(db.WithTenantContext(ctx, tc), tc)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, stats)
}
