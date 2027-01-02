package governance

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
)

const (
	AuditLogPageDefault = 50
	AuditLogPageMax     = 100
	AuditExportMaxRows  = 5000
)

var (
	auditDateOnlyRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	auditPeriodRe   = regexp.MustCompile(`^\d{4}-(0[1-9]|1[0-2])$`)
	auditActionRe   = regexp.MustCompile(`^[a-z0-9_.:-]{1,80}$`)
)

// AuditCSVHeaders are the exact column headers emitted by GET /api/audit/events/export.
var AuditCSVHeaders = []string{
	"timestamp",
	"actorUserId",
	"actorName",
	"actingRole",
	"action",
	"resourceType",
	"resourceId",
	"result",
	"reason",
	"ipAddress",
	"correlationId",
	"beforeMeta",
	"afterMeta",
}

// AuditLogFilters holds validated query parameters for tenant audit reads.
type AuditLogFilters struct {
	CaseID      string     `json:"caseId,omitempty"`
	ActorUserID string     `json:"actorUserId,omitempty"`
	Action      string     `json:"action,omitempty"`
	From        *time.Time `json:"from,omitempty"`
	To          *time.Time `json:"to,omitempty"`
	FromInput   string     `json:"fromInput,omitempty"`
	ToInput     string     `json:"toInput,omitempty"`
	BreakGlass  bool       `json:"breakGlass"`
	Denials     bool       `json:"denials"`
	Limit       int        `json:"limit"`
	Offset      int        `json:"offset"`
}

// AuditLogQuery holds raw string query params before validation.
type AuditLogQuery struct {
	Case        string
	CaseID      string
	User        string
	ActorUserID string
	Action      string
	From        string
	To          string
	BreakGlass  string
	Denials     string
	Limit       string
	Offset      string
}

// AuditLogEntry is one row in GET /api/audit/events.
type AuditLogEntry struct {
	ID           string  `json:"id"`
	Timestamp    string  `json:"timestamp"`
	ActorUserID  *string `json:"actorUserId"`
	ActorName    *string `json:"actorName"`
	ActingRole   *string `json:"actingRole"`
	Action       string  `json:"action"`
	ResourceType string  `json:"resourceType"`
	ResourceID   *string `json:"resourceId"`
	Result       string  `json:"result"`
	Reason       *string `json:"reason"`
}

type auditLogFullRow struct {
	AuditLogEntry
	IPAddress     *string
	CorrelationID *string
	BeforeMeta    []byte
	AfterMeta     []byte
}

// AuditLogPage is the JSON response for GET /api/audit/events.
type AuditLogPage struct {
	Items   []AuditLogEntry `json:"items"`
	Total   int             `json:"total"`
	Limit   int             `json:"limit"`
	Offset  int             `json:"offset"`
	Filters AuditLogFilters `json:"filters"`
}

// AuditLogExport is the result of ExportAuditLog.
type AuditLogExport struct {
	Filename  string
	CSV       string
	Truncated bool
	RowCount  int
}

// MonthlyAuditReviewInput is the strict body for POST /api/audit/reviews.
type MonthlyAuditReviewInput struct {
	Period        string `json:"period"`
	Outcome       string `json:"outcome"`
	FindingsCount *int   `json:"findingsCount"`
}

func parseAuditFlag(raw string) bool {
	return raw == "1" || raw == "true" || raw == "on"
}

func parseAuditDateBound(raw string, isEnd bool) (*time.Time, bool) {
	if raw == "" {
		return nil, true
	}
	if auditDateOnlyRe.MatchString(raw) {
		t, err := time.Parse("2006-01-02", raw)
		if err != nil {
			return nil, false
		}
		if isEnd {
			t = time.Date(t.Year(), t.Month(), t.Day(), 23, 59, 59, 999_000_000, time.UTC)
		} else {
			t = t.UTC()
		}
		return &t, true
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05"} {
		if t, err := time.Parse(layout, raw); err == nil {
			u := t.UTC()
			return &u, true
		}
	}
	return nil, false
}

// ParseAuditLogQuery validates query parameters into AuditLogFilters.
func ParseAuditLogQuery(q AuditLogQuery) (AuditLogFilters, error) {
	trim := strings.TrimSpace
	c1, c2 := trim(q.Case), trim(q.CaseID)
	if c1 != "" && !db.IsUUID(c1) {
		return AuditLogFilters{}, db.ErrValidation()
	}
	if c2 != "" && !db.IsUUID(c2) {
		return AuditLogFilters{}, db.ErrValidation()
	}
	if c1 != "" && c2 != "" && c1 != c2 {
		return AuditLogFilters{}, db.ErrValidation()
	}
	caseID := c2
	if caseID == "" {
		caseID = c1
	}

	u1, u2 := trim(q.User), trim(q.ActorUserID)
	if u1 != "" && !db.IsUUID(u1) {
		return AuditLogFilters{}, db.ErrValidation()
	}
	if u2 != "" && !db.IsUUID(u2) {
		return AuditLogFilters{}, db.ErrValidation()
	}
	if u1 != "" && u2 != "" && u1 != u2 {
		return AuditLogFilters{}, db.ErrValidation()
	}
	actorID := u2
	if actorID == "" {
		actorID = u1
	}

	action := trim(q.Action)
	if action != "" && !auditActionRe.MatchString(action) {
		return AuditLogFilters{}, db.ErrValidation()
	}

	fromInput, toInput := trim(q.From), trim(q.To)
	if len(fromInput) > 40 || len(toInput) > 40 {
		return AuditLogFilters{}, db.ErrValidation()
	}
	fromTime, ok := parseAuditDateBound(fromInput, false)
	if !ok {
		return AuditLogFilters{}, db.ErrValidation()
	}
	toTime, ok := parseAuditDateBound(toInput, true)
	if !ok {
		return AuditLogFilters{}, db.ErrValidation()
	}
	if fromTime != nil && toTime != nil && fromTime.After(*toTime) {
		return AuditLogFilters{}, db.ErrValidation()
	}

	limit := AuditLogPageDefault
	if s := trim(q.Limit); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > AuditLogPageMax {
			return AuditLogFilters{}, db.ErrValidation()
		}
		limit = n
	}
	offset := 0
	if s := trim(q.Offset); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 || n > 10_000 {
			return AuditLogFilters{}, db.ErrValidation()
		}
		offset = n
	}

	return AuditLogFilters{
		CaseID:      caseID,
		ActorUserID: actorID,
		Action:      action,
		From:        fromTime,
		To:          toTime,
		FromInput:   fromInput,
		ToInput:     toInput,
		BreakGlass:  parseAuditFlag(trim(q.BreakGlass)),
		Denials:     parseAuditFlag(trim(q.Denials)),
		Limit:       limit,
		Offset:      offset,
	}, nil
}

func (h *Handler) auditGate(ctx context.Context, deniedAction string) (*db.TenantContext, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if hasPerm(tc, permissions.PermAuditView) {
		return tc, nil
	}
	reason := "audit.permission_denied"
	_, _ = audit.RecordAudit(ctx, h.pool, audit.EventInput{
		Action:       deniedAction,
		ResourceType: "audit_log",
		Result:       audit.ResultDenied,
		Reason:       &reason,
	})
	return nil, db.ErrForbidden()
}

func buildAuditWhere(orgID string, f AuditLogFilters) (string, []any) {
	clauses := []string{"e.organisation_id = $1"}
	args := []any{orgID}
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}

	if f.CaseID != "" {
		p := arg(f.CaseID)
		clauses = append(clauses, fmt.Sprintf(
			"(e.resource_id = %s OR e.after_meta->>'applicationId' = %s OR e.before_meta->>'applicationId' = %s)",
			p, p, p,
		))
	}
	if f.ActorUserID != "" {
		clauses = append(clauses, "e.actor_user_id = "+arg(f.ActorUserID))
	}
	if f.Action != "" {
		clauses = append(clauses, "e.action = "+arg(f.Action))
	}
	if f.From != nil {
		clauses = append(clauses, "e.timestamp >= "+arg(*f.From))
	}
	if f.To != nil {
		clauses = append(clauses, "e.timestamp <= "+arg(*f.To))
	}
	if f.BreakGlass {
		clauses = append(clauses, `(e.resource_type = 'break_glass_request' OR e.action LIKE 'break\_glass.%')`)
	}
	if f.Denials {
		clauses = append(clauses, "e.result = 'denied'")
	}
	return strings.Join(clauses, " AND "), args
}

func (h *Handler) selectAuditRows(ctx context.Context, scope *db.TenantScope, f AuditLogFilters, limit, offset int) ([]auditLogFullRow, int, error) {
	whereSQL, args := buildAuditWhere(scope.OrgID, f)
	var total int
	if err := scope.QueryRow(ctx, "SELECT count(*) FROM audit_events e WHERE "+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	limitArg := fmt.Sprintf("$%d", len(args)+1)
	offsetArg := fmt.Sprintf("$%d", len(args)+2)
	qArgs := append(append([]any{}, args...), limit, offset)
	rows, err := scope.Query(ctx, `
		SELECT e.id, e.timestamp, e.actor_user_id, u.name, e.acting_role,
		       e.action, e.resource_type, e.resource_id, e.result, e.reason,
		       e.ip_address, e.correlation_id, e.before_meta, e.after_meta
		FROM audit_events e
		LEFT JOIN users u ON u.id = e.actor_user_id
		WHERE `+whereSQL+`
		ORDER BY e.timestamp DESC, e.id DESC
		LIMIT `+limitArg+` OFFSET `+offsetArg, qArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	out := make([]auditLogFullRow, 0)
	for rows.Next() {
		var (
			r  auditLogFullRow
			ts time.Time
		)
		if err := rows.Scan(
			&r.ID, &ts, &r.ActorUserID, &r.ActorName, &r.ActingRole,
			&r.Action, &r.ResourceType, &r.ResourceID, &r.Result, &r.Reason,
			&r.IPAddress, &r.CorrelationID, &r.BeforeMeta, &r.AfterMeta,
		); err != nil {
			return nil, 0, err
		}
		r.Timestamp = audit.ToISOTimestamp(ts)
		out = append(out, r)
	}
	return out, total, rows.Err()
}

func auditViewMeta(surface string, f AuditLogFilters, rowCount int, truncated bool) *audit.MetaInput {
	fromStr, toStr := "", ""
	if f.From != nil {
		fromStr = audit.ToISOTimestamp(*f.From)
	}
	if f.To != nil {
		toStr = audit.ToISOTimestamp(*f.To)
	}
	return &audit.MetaInput{
		Data: map[string]any{
			"surface":     surface,
			"caseId":      f.CaseID,
			"actorUserId": f.ActorUserID,
			"action":      f.Action,
			"from":        fromStr,
			"to":          toStr,
			"breakGlass":  f.BreakGlass,
			"denials":     f.Denials,
			"rowCount":    rowCount,
			"truncated":   truncated,
		},
		Allow: []string{
			"surface", "caseId", "actorUserId", "action", "from", "to",
			"breakGlass", "denials", "rowCount", "truncated",
		},
	}
}

// ListAuditLog returns one page of the active tenant's audit trail and audits the view.
func (h *Handler) ListAuditLog(ctx context.Context, q AuditLogQuery) (AuditLogPage, error) {
	if _, err := h.auditGate(ctx, "audit.viewed"); err != nil {
		return AuditLogPage{}, err
	}
	filters, err := ParseAuditLogQuery(q)
	if err != nil {
		reason := "audit.invalid_filters"
		_, _ = audit.RecordAudit(ctx, h.pool, audit.EventInput{
			Action:       "audit.viewed",
			ResourceType: "audit_log",
			Result:       audit.ResultFailure,
			Reason:       &reason,
		})
		return AuditLogPage{}, err
	}
	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		return AuditLogPage{}, err
	}
	rows, total, err := h.selectAuditRows(ctx, scope, filters, filters.Limit, filters.Offset)
	if err != nil {
		return AuditLogPage{}, err
	}
	if _, err := audit.RecordAudit(ctx, h.pool, audit.EventInput{
		Action:       "audit.viewed",
		ResourceType: "audit_log",
		Result:       audit.ResultSuccess,
		After:        auditViewMeta("list", filters, len(rows), false),
	}); err != nil {
		return AuditLogPage{}, err
	}
	items := make([]AuditLogEntry, len(rows))
	for i, r := range rows {
		items[i] = r.AuditLogEntry
	}
	return AuditLogPage{
		Items:   items,
		Total:   total,
		Limit:   filters.Limit,
		Offset:  filters.Offset,
		Filters: filters,
	}, nil
}

// ExportAuditLog exports filtered audit events as formula-safe UTF-8 CSV with BOM.
func (h *Handler) ExportAuditLog(ctx context.Context, q AuditLogQuery) (AuditLogExport, error) {
	if _, err := h.auditGate(ctx, "audit.exported"); err != nil {
		return AuditLogExport{}, err
	}
	q.Limit = ""
	q.Offset = ""
	filters, err := ParseAuditLogQuery(q)
	if err != nil {
		reason := "audit.invalid_filters"
		_, _ = audit.RecordAudit(ctx, h.pool, audit.EventInput{
			Action:       "audit.exported",
			ResourceType: "audit_log",
			Result:       audit.ResultFailure,
			Reason:       &reason,
		})
		return AuditLogExport{}, err
	}
	filters.Limit = AuditExportMaxRows
	filters.Offset = 0
	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		return AuditLogExport{}, err
	}
	rows, total, err := h.selectAuditRows(ctx, scope, filters, AuditExportMaxRows, 0)
	if err != nil {
		return AuditLogExport{}, err
	}
	truncated := total > len(rows)
	if _, err := audit.RecordAudit(ctx, h.pool, audit.EventInput{
		Action:       "audit.exported",
		ResourceType: "audit_log",
		Result:       audit.ResultSuccess,
		After:        auditViewMeta("export", filters, len(rows), truncated),
	}); err != nil {
		return AuditLogExport{}, err
	}

	csvRows := make([][]any, len(rows))
	for i, r := range rows {
		beforeStr := ""
		if len(r.BeforeMeta) > 0 && string(r.BeforeMeta) != "null" {
			beforeStr = string(r.BeforeMeta)
		}
		afterStr := ""
		if len(r.AfterMeta) > 0 && string(r.AfterMeta) != "null" {
			afterStr = string(r.AfterMeta)
		}
		csvRows[i] = []any{
			r.Timestamp,
			r.ActorUserID,
			r.ActorName,
			r.ActingRole,
			r.Action,
			r.ResourceType,
			r.ResourceID,
			r.Result,
			r.Reason,
			r.IPAddress,
			r.CorrelationID,
			beforeStr,
			afterStr,
		}
	}
	day := h.now().Format("2006-01-02")
	return AuditLogExport{
		Filename:  "audit-log-" + day + ".csv",
		CSV:       CSVBOM + ToCSV(AuditCSVHeaders, csvRows),
		Truncated: truncated,
		RowCount:  len(rows),
	}, nil
}

// ViewAuditChecklist loads the 12 most recent monthly audit reviews for pagedata.
func (h *Handler) ViewAuditChecklist(ctx context.Context) ([]AuditLogEntry, error) {
	if _, err := h.auditGate(ctx, "audit.viewed"); err != nil {
		return nil, err
	}
	filters := AuditLogFilters{
		Action: "audit.monthly_review_recorded",
		Limit:  12,
		Offset: 0,
	}
	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		return nil, err
	}
	rows, _, err := h.selectAuditRows(ctx, scope, filters, 12, 0)
	if err != nil {
		return nil, err
	}
	if _, err := audit.RecordAudit(ctx, h.pool, audit.EventInput{
		Action:       "audit.viewed",
		ResourceType: "audit_log",
		Result:       audit.ResultSuccess,
		After:        auditViewMeta("checklist", filters, len(rows), false),
	}); err != nil {
		return nil, err
	}
	items := make([]AuditLogEntry, len(rows))
	for i, r := range rows {
		items[i] = r.AuditLogEntry
	}
	return items, nil
}

// RecordMonthlyAuditReview appends an immutable audit event acknowledging a
// monthly audit checklist review. Rejects free-text or inconsistent counts.
func (h *Handler) RecordMonthlyAuditReview(ctx context.Context, input MonthlyAuditReviewInput) (string, error) {
	if _, err := h.auditGate(ctx, "audit.monthly_review_recorded"); err != nil {
		return "", err
	}
	count := 0
	if input.FindingsCount != nil {
		count = *input.FindingsCount
	}
	valid := auditPeriodRe.MatchString(input.Period) &&
		(input.Outcome == "no_findings" || input.Outcome == "findings_raised") &&
		count >= 0 && count <= 1000 &&
		!(input.Outcome == "no_findings" && count != 0) &&
		!(input.Outcome == "findings_raised" && count < 1)
	if !valid {
		reason := "audit.invalid_review"
		_, _ = audit.RecordAudit(ctx, h.pool, audit.EventInput{
			Action:       "audit.monthly_review_recorded",
			ResourceType: "audit_log",
			Result:       audit.ResultFailure,
			Reason:       &reason,
		})
		return "", db.ErrValidation()
	}

	reason := "audit.monthly_review"
	period := input.Period
	if _, err := audit.RecordAudit(ctx, h.pool, audit.EventInput{
		Action:       "audit.monthly_review_recorded",
		ResourceType: "audit_log",
		ResourceID:   &period,
		Result:       audit.ResultSuccess,
		Reason:       &reason,
		After: &audit.MetaInput{
			Data: map[string]any{
				"period":        period,
				"outcome":       input.Outcome,
				"findingsCount": count,
			},
			Allow: []string{"period", "outcome", "findingsCount"},
		},
	}); err != nil {
		return "", err
	}
	return period, nil
}

func auditQueryFromRequest(r *http.Request) AuditLogQuery {
	q := r.URL.Query()
	return AuditLogQuery{
		Case:        q.Get("case"),
		CaseID:      q.Get("caseId"),
		User:        q.Get("user"),
		ActorUserID: q.Get("actorUserId"),
		Action:      q.Get("action"),
		From:        q.Get("from"),
		To:          q.Get("to"),
		BreakGlass:  q.Get("breakGlass"),
		Denials:     q.Get("denials"),
		Limit:       q.Get("limit"),
		Offset:      q.Get("offset"),
	}
}

func (h *Handler) handleListAuditEvents(w http.ResponseWriter, r *http.Request) {
	page, err := h.ListAuditLog(r.Context(), auditQueryFromRequest(r))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, page)
}

func (h *Handler) handleExportAuditEvents(w http.ResponseWriter, r *http.Request) {
	exported, err := h.ExportAuditLog(r.Context(), auditQueryFromRequest(r))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, exported.Filename))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if exported.Truncated {
		w.Header().Set("X-Audit-Export-Truncated", "true")
	} else {
		w.Header().Set("X-Audit-Export-Truncated", "false")
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(exported.CSV))
}

func (h *Handler) handleRecordAuditReview(w http.ResponseWriter, r *http.Request) {
	var raw map[string]json.RawMessage
	if err := decodeJSON(r, &raw); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	for k := range raw {
		if k != "period" && k != "outcome" && k != "findingsCount" {
			// Still enforce audit:view gate before returning 400.
			if _, err := h.auditGate(r.Context(), "audit.monthly_review_recorded"); err != nil {
				middleware.WriteError(w, r, err)
				return
			}
			reason := "audit.invalid_review"
			_, _ = audit.RecordAudit(r.Context(), h.pool, audit.EventInput{
				Action:       "audit.monthly_review_recorded",
				ResourceType: "audit_log",
				Result:       audit.ResultFailure,
				Reason:       &reason,
			})
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
	}
	var input MonthlyAuditReviewInput
	if b, ok := raw["period"]; ok {
		if err := json.Unmarshal(b, &input.Period); err != nil {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
	}
	if b, ok := raw["outcome"]; ok {
		if err := json.Unmarshal(b, &input.Outcome); err != nil {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
	}
	if b, ok := raw["findingsCount"]; ok {
		var n int
		if err := json.Unmarshal(b, &n); err != nil {
			var s string
			if err2 := json.Unmarshal(b, &s); err2 == nil {
				if parsed, err3 := strconv.Atoi(strings.TrimSpace(s)); err3 == nil {
					n = parsed
				} else {
					middleware.WriteError(w, r, db.ErrValidation())
					return
				}
			} else {
				middleware.WriteError(w, r, db.ErrValidation())
				return
			}
		}
		input.FindingsCount = &n
	}

	period, err := h.RecordMonthlyAuditReview(r.Context(), input)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]string{"period": period})
}
