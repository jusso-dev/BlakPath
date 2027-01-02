package correspondence

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
)

var (
	dashboardReadPerms = []string{
		string(permissions.PermReportView),
		string(permissions.PermApplicationReadAny),
	}
	rightsRegisterPerms = []string{
		string(permissions.PermReportExport),
		string(permissions.PermCorrespondenceSend),
	}
	rightsCaseReadPerms = []string{
		string(permissions.PermApplicationReadAny),
		string(permissions.PermApplicationReadAssigned),
	}
	openApplicationStatuses = []string{
		"submitted",
		"intake_review",
		"awaiting_evidence",
		"in_review",
		"ready_for_committee",
		"in_committee",
	}
)

// GetDashboardLayout returns the current user's saved dashboard widget order, or nil if unset.
func (h *Handler) GetDashboardLayout(ctx context.Context) ([]string, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	var raw []byte
	err = scope.QueryRow(ctx,
		`SELECT widget_order FROM user_dashboard_layouts
		 WHERE organisation_id = $1 AND user_id = $2
		 LIMIT 1`,
		scope.OrgID, tc.UserID,
	).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var arr []any
	if err := json.Unmarshal(raw, &arr); err != nil {
		return nil, nil
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out, nil
}

// SaveDashboardLayout upserts the current user's widget order.
func (h *Handler) SaveDashboardLayout(ctx context.Context, order []string) error {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return err
	}
	if order == nil || len(order) > 50 {
		return db.ErrValidation("Invalid layout")
	}
	for _, item := range order {
		if len(item) < 1 || len(item) > 64 {
			return db.ErrValidation("Invalid layout")
		}
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(order)
	if err != nil {
		return err
	}
	_, err = scope.Exec(ctx,
		`INSERT INTO user_dashboard_layouts (id, organisation_id, user_id, widget_order)
		 VALUES ($1, $2, $3, $4::jsonb)
		 ON CONFLICT (organisation_id, user_id)
		 DO UPDATE SET widget_order = EXCLUDED.widget_order, updated_at = now()`,
		db.NewUUIDv7(), scope.OrgID, tc.UserID, string(encoded),
	)
	return err
}

// DeriveAttention produces the sorted operational "needs attention" list from PipelineCounts.
// Pure display logic — never scores, ranks, or determines identity.
func DeriveAttention(counts PipelineCounts) []AttentionItem {
	candidates := []AttentionItem{
		{
			Key:      "evidence-infected",
			Severity: "critical",
			Label:    "Infected evidence to remove",
			Count:    counts.EvidenceInfected,
		},
		{
			Key:      "rights-requests-overdue",
			Severity: "critical",
			Label:    "Overdue rights requests",
			Count:    counts.RightsRequestsOverdue,
			Href:     "/rights-requests?due=overdue",
		},
		{
			Key:      "rights-requests-due-soon",
			Severity: "warning",
			Label:    "Rights requests due soon",
			Count:    counts.RightsRequestsDueSoon,
			Href:     "/rights-requests?due=due_soon",
		},
		{
			Key:      "applications-nobody-assigned",
			Severity: "warning",
			Label:    "Open applications with nobody assigned",
			Count:    counts.ApplicationsNobodyAssigned,
			Href:     "/applications?assignee=none",
		},
		{
			Key:      "applications-awaiting-evidence",
			Severity: "warning",
			Label:    "Applications awaiting evidence",
			Count:    counts.ApplicationsByStatus["awaiting_evidence"],
		},
		{
			Key:      "decisions-pending",
			Severity: "warning",
			Label:    "Decisions awaiting a vote",
			Count:    counts.DecisionsPending,
		},
		{
			Key:      "tasks-overdue",
			Severity: "warning",
			Label:    "Overdue tasks",
			Count:    counts.TasksOverdue,
		},
		{
			Key:      "evidence-pending-scan",
			Severity: "info",
			Label:    "Evidence pending scan",
			Count:    counts.EvidencePendingScan,
		},
		{
			Key:      "family-links-pending",
			Severity: "info",
			Label:    "Family links pending",
			Count:    counts.FamilyLinksPending,
		},
	}

	rank := map[string]int{"critical": 0, "warning": 1, "info": 2}
	out := make([]AttentionItem, 0, len(candidates))
	for _, c := range candidates {
		if c.Count > 0 {
			out = append(out, c)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if rank[out[i].Severity] != rank[out[j].Severity] {
			return rank[out[i].Severity] < rank[out[j].Severity]
		}
		return out[i].Count > out[j].Count
	})
	return out
}

func startOfMonday(t time.Time) time.Time {
	u := t.UTC()
	dayStart := time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
	offset := (int(dayStart.Weekday()) + 6) % 7 // Monday = 0, Sunday = 6
	return dayStart.AddDate(0, 0, -offset)
}

func weekKey(t time.Time) string {
	return fmt.Sprintf("%d-%d-%d", t.Year(), int(t.Month()), t.Day())
}

// BuildApplicationActivity builds 8 complete weekly buckets ending with the current week.
func BuildApplicationActivity(createdTimes []time.Time, now time.Time) []ApplicationActivityPoint {
	currentWeek := startOfMonday(now)
	weeks := make([]time.Time, 8)
	counts := make(map[string]int, 8)
	for i := 0; i < 8; i++ {
		w := currentWeek.AddDate(0, 0, -(7-i)*7)
		weeks[i] = w
		counts[weekKey(w)] = 0
	}
	for _, ts := range createdTimes {
		k := weekKey(startOfMonday(ts))
		if _, ok := counts[k]; ok {
			counts[k]++
		}
	}
	out := make([]ApplicationActivityPoint, 8)
	for i, w := range weeks {
		out[i] = ApplicationActivityPoint{
			Label: fmt.Sprintf("%d %s", w.Day(), w.Month().String()[:3]),
			Count: counts[weekKey(w)],
		}
	}
	return out
}

func sydneyTodayISO(now time.Time) string {
	loc, err := time.LoadLocation("Australia/Sydney")
	if err != nil {
		loc = time.UTC
	}
	return now.In(loc).Format("2006-01-02")
}

// GetDashboardStats computes operational pipeline stats, attention items, and 8-week activity
// for GET /api/dashboard/stats and pagedata. Never scores or ranks Aboriginality.
func (h *Handler) GetDashboardStats(ctx context.Context) (*DashboardStats, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if !hasAnyPerm(tc, dashboardReadPerms...) {
		return nil, db.ErrForbidden()
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}

	now := time.Now().UTC()
	activityStart := now.AddDate(0, 0, -49)

	counts := PipelineCounts{
		ApplicationsByStatus: make(map[string]int),
		TasksByColumn:        make(map[string]int),
	}

	// 1. Applications by status
	rows, err := scope.Query(ctx,
		`SELECT status::text, COUNT(*) FROM applications
		 WHERE organisation_id = $1 AND deleted_at IS NULL
		 GROUP BY status`,
		scope.OrgID,
	)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			rows.Close()
			return nil, err
		}
		counts.ApplicationsByStatus[k] = n
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// 2. Application activity timestamps (last 7 weeks + current week)
	actRows, err := scope.Query(ctx,
		`SELECT created_at FROM applications
		 WHERE organisation_id = $1 AND created_at > $2 AND deleted_at IS NULL`,
		scope.OrgID, activityStart,
	)
	if err != nil {
		return nil, err
	}
	var createdTimes []time.Time
	for actRows.Next() {
		var ts time.Time
		if err := actRows.Scan(&ts); err != nil {
			actRows.Close()
			return nil, err
		}
		createdTimes = append(createdTimes, ts)
	}
	actRows.Close()
	if err := actRows.Err(); err != nil {
		return nil, err
	}

	// 3. Scalar operational pipeline counts
	_ = scope.QueryRow(ctx,
		`SELECT COUNT(*) FROM evidence
		 WHERE organisation_id = $1 AND status IN ('pending', 'quarantined') AND deleted_at IS NULL`,
		scope.OrgID,
	).Scan(&counts.EvidencePendingScan)

	_ = scope.QueryRow(ctx,
		`SELECT COUNT(*) FROM evidence
		 WHERE organisation_id = $1 AND status = 'infected' AND deleted_at IS NULL`,
		scope.OrgID,
	).Scan(&counts.EvidenceInfected)

	_ = scope.QueryRow(ctx,
		`SELECT COUNT(*) FROM decisions
		 WHERE organisation_id = $1 AND status = 'proposed' AND deleted_at IS NULL`,
		scope.OrgID,
	).Scan(&counts.DecisionsPending)

	_ = scope.QueryRow(ctx,
		`SELECT COUNT(*) FROM family_links
		 WHERE organisation_id = $1 AND status = 'requested' AND deleted_at IS NULL`,
		scope.OrgID,
	).Scan(&counts.FamilyLinksPending)

	_ = scope.QueryRow(ctx,
		`SELECT COUNT(*) FROM reviews
		 WHERE organisation_id = $1 AND status = 'draft' AND deleted_at IS NULL`,
		scope.OrgID,
	).Scan(&counts.ReviewsInDraft)

	_ = scope.QueryRow(ctx,
		`SELECT COUNT(*) FROM meetings
		 WHERE organisation_id = $1 AND status = 'scheduled' AND scheduled_start > $2 AND deleted_at IS NULL`,
		scope.OrgID, now,
	).Scan(&counts.MeetingsUpcoming)

	// 4. Tasks by column + overdue
	taskRows, err := scope.Query(ctx,
		`SELECT status::text, COUNT(*) FROM tasks
		 WHERE organisation_id = $1 AND deleted_at IS NULL
		 GROUP BY status`,
		scope.OrgID,
	)
	if err != nil {
		return nil, err
	}
	for taskRows.Next() {
		var k string
		var n int
		if err := taskRows.Scan(&k, &n); err != nil {
			taskRows.Close()
			return nil, err
		}
		counts.TasksByColumn[k] = n
	}
	taskRows.Close()
	if err := taskRows.Err(); err != nil {
		return nil, err
	}

	_ = scope.QueryRow(ctx,
		`SELECT COUNT(*) FROM tasks
		 WHERE organisation_id = $1 AND status IN ('todo', 'in_progress', 'blocked')
		   AND due_at < $2 AND deleted_at IS NULL`,
		scope.OrgID, now,
	).Scan(&counts.TasksOverdue)

	// 5. Open applications with nobody assigned (only when actor holds application:read-any)
	if tc.HasPermission(string(permissions.PermApplicationReadAny)) {
		_ = scope.QueryRow(ctx,
			`SELECT COUNT(*) FROM applications a
			 WHERE a.organisation_id = $1
			   AND a.deleted_at IS NULL
			   AND a.status::text = ANY($2::text[])
			   AND NOT EXISTS (
			     SELECT 1 FROM memberships m
			     WHERE m.organisation_id = a.organisation_id
			       AND m.user_id = a.current_assignee_user_id
			       AND m.status = 'active'
			   )
			   AND NOT EXISTS (
			     SELECT 1 FROM clients c
			     INNER JOIN team_memberships tm
			       ON tm.organisation_id = c.organisation_id AND tm.team_id = c.assigned_team_id
			     INNER JOIN memberships m
			       ON m.organisation_id = tm.organisation_id AND m.user_id = tm.user_id AND m.status = 'active'
			     WHERE c.organisation_id = a.organisation_id
			       AND c.id = a.client_id
			       AND c.deleted_at IS NULL
			   )`,
			scope.OrgID, openApplicationStatuses,
		).Scan(&counts.ApplicationsNobodyAssigned)
	}

	// 6. Rights requests overdue / due within 7 days (only when actor may access register)
	if hasAnyPerm(tc, rightsRegisterPerms...) && hasAnyPerm(tc, rightsCaseReadPerms...) {
		today := sydneyTodayISO(now)
		dueSoonLimit := sydneyTodayISO(now.AddDate(0, 0, 7))
		_ = scope.QueryRow(ctx,
			`SELECT COUNT(*) FROM rights_requests
			 WHERE organisation_id = $1
			   AND status IN ('received', 'in_progress')
			   AND due_on < $2::date`,
			scope.OrgID, today,
		).Scan(&counts.RightsRequestsOverdue)

		_ = scope.QueryRow(ctx,
			`SELECT COUNT(*) FROM rights_requests
			 WHERE organisation_id = $1
			   AND status IN ('received', 'in_progress')
			   AND due_on >= $2::date AND due_on <= $3::date`,
			scope.OrgID, today, dueSoonLimit,
		).Scan(&counts.RightsRequestsDueSoon)
	}

	return &DashboardStats{
		Counts:              counts,
		Attention:           DeriveAttention(counts),
		ApplicationActivity: BuildApplicationActivity(createdTimes, now),
	}, nil
}
