package governance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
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

const BreakGlassReviewBusinessDays = 5

// BreakGlassRow represents a row from `break_glass_requests`.
type BreakGlassRow struct {
	ID                string     `json:"id"`
	OrganisationID    string     `json:"organisationId"`
	SupportCaseRef    string     `json:"supportCaseRef"`
	RequestedByUserID string     `json:"requestedByUserId"`
	Purpose           string     `json:"purpose"`
	Scope             string     `json:"scope"`
	Status            string     `json:"status"`
	DenialReason      *string    `json:"denialReason"`
	ApprovedByUserID  *string    `json:"approvedByUserId"`
	StepUpVerified    bool       `json:"stepUpVerified"`
	ExpiresAt         *time.Time `json:"expiresAt"`
	ActivatedAt       *time.Time `json:"activatedAt"`
	RevokedAt         *time.Time `json:"revokedAt"`
	TenantNotifiedAt  *time.Time `json:"tenantNotifiedAt"`
	ReviewDueAt       *time.Time `json:"reviewDueAt"`
	ReviewedAt        *time.Time `json:"reviewedAt"`
	ReviewedByUserID  *string    `json:"reviewedByUserId"`
	ReviewNotes       *string    `json:"reviewNotes"`
	CreatedAt         time.Time  `json:"createdAt"`
	UpdatedAt         time.Time  `json:"updatedAt"`
}

// BreakGlassApplicationView is the projected, read-only application summary
// returned under an active break-glass grant (omits intake JSON).
type BreakGlassApplicationView struct {
	ID            string     `json:"id"`
	Reference     string     `json:"reference"`
	ApplicantName string     `json:"applicantName"`
	Status        string     `json:"status"`
	Priority      string     `json:"priority"`
	CreatedAt     time.Time  `json:"createdAt"`
	SubmittedAt   *time.Time `json:"submittedAt"`
}

// BreakGlassEvidenceView is the projected, read-only evidence metadata returned
// under an active break-glass grant (omits object-storage keys and bytes).
type BreakGlassEvidenceView struct {
	ID                  string    `json:"id"`
	ApplicationID       *string   `json:"applicationId"`
	FileName            string    `json:"fileName"`
	Status              string    `json:"status"`
	Classification      *string   `json:"classification"`
	DeclaredContentType string    `json:"declaredContentType"`
	SizeBytes           int64     `json:"sizeBytes"`
	CreatedAt           time.Time `json:"createdAt"`
}

// BreakGlassAuditItem is the projected audit row returned under an active grant.
type BreakGlassAuditItem struct {
	ID                  string    `json:"id"`
	Timestamp           time.Time `json:"timestamp"`
	Action              string    `json:"action"`
	ResourceType        string    `json:"resourceType"`
	ResourceID          *string   `json:"resourceId"`
	Result              string    `json:"result"`
	ActingRole          *string   `json:"actingRole"`
	BreakGlass          bool      `json:"breakGlass"`
	BreakGlassRequestID *string   `json:"breakGlassRequestId"`
}

// AddSydneyBusinessDays advances start by businessDays weekdays in Australia/Sydney,
// preserving local wall-clock time of day (matching src/domains/break-glass/status.ts).
func AddSydneyBusinessDays(start time.Time, businessDays int) time.Time {
	if businessDays <= 0 {
		return start.UTC()
	}
	loc := sydneyLocation()
	cur := start.In(loc)
	remaining := businessDays
	for remaining > 0 {
		cur = time.Date(cur.Year(), cur.Month(), cur.Day()+1, cur.Hour(), cur.Minute(), cur.Second(), 0, loc)
		wd := cur.Weekday()
		if wd != time.Saturday && wd != time.Sunday {
			remaining--
		}
	}
	return cur.UTC()
}

func scanBreakGlassRow(row pgx.Row) (BreakGlassRow, error) {
	var b BreakGlassRow
	err := row.Scan(
		&b.ID, &b.OrganisationID, &b.SupportCaseRef, &b.RequestedByUserID,
		&b.Purpose, &b.Scope, &b.Status, &b.DenialReason, &b.ApprovedByUserID,
		&b.StepUpVerified, &b.ExpiresAt, &b.ActivatedAt, &b.RevokedAt,
		&b.TenantNotifiedAt, &b.ReviewDueAt, &b.ReviewedAt, &b.ReviewedByUserID,
		&b.ReviewNotes, &b.CreatedAt, &b.UpdatedAt,
	)
	return b, err
}

func (h *Handler) breakGlassApproverIDs(ctx context.Context, orgID string) ([]string, error) {
	rows, err := db.ScopeFor(h.pool, orgID).Query(ctx, `
		SELECT DISTINCT m.user_id
		FROM memberships m
		INNER JOIN membership_roles mr ON mr.membership_id = m.id
		INNER JOIN role_permissions rp ON rp.role_id = mr.role_id
		WHERE m.organisation_id = $1
		  AND m.status = 'active'
		  AND rp.permission_key = 'break-glass:approve'
	`, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var uid string
		if err := rows.Scan(&uid); err != nil {
			return nil, err
		}
		ids = append(ids, uid)
	}
	return ids, rows.Err()
}

func (h *Handler) notifyBreakGlassApprovers(ctx context.Context, orgID, correlationID, requestID, notifType, title, body string) error {
	approvers, err := h.breakGlassApproverIDs(ctx, orgID)
	if err != nil {
		return err
	}
	if len(approvers) == 0 {
		return db.NewAppError(409, "BREAK_GLASS_NOTIFY_FAILED", "No tenant approver is available to notify.")
	}
	scope := db.ScopeFor(h.pool, orgID)
	for _, userID := range approvers {
		notifID := db.NewUUIDv7()
		_, err := scope.Exec(ctx, `
			INSERT INTO notifications (
				id, organisation_id, user_id, type, title, body, resource_type, resource_id
			) VALUES ($1, $2, $3, $4, $5, $6, 'break_glass_request', $7)
		`, notifID, orgID, userID, notifType, title, body, requestID)
		if err != nil {
			return db.NewAppError(409, "BREAK_GLASS_NOTIFY_FAILED", "Tenant notification could not be sent.").WithCause(err)
		}
		if h.enqueueNotification != nil {
			var wantsEmail bool
			_ = scope.QueryRow(ctx, `
				SELECT COALESCE(email_notifications, true)
				FROM memberships WHERE organisation_id = $1 AND user_id = $2 LIMIT 1
			`, orgID, userID).Scan(&wantsEmail)
			if wantsEmail {
				if err := h.enqueueNotification(ctx, orgID, notifID, correlationID); err != nil {
					return db.NewAppError(409, "BREAK_GLASS_NOTIFY_FAILED", "Tenant notification could not be sent.").WithCause(err)
				}
			}
		}
	}
	return nil
}

func (h *Handler) expireElapsedBreakGlassInTenant(ctx context.Context, scope *db.TenantScope) error {
	if scope.IsBreakGlassReadOnly() {
		return nil
	}
	tx, err := scope.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	rows, err := tx.Query(ctx, `
		UPDATE break_glass_requests
		SET status = 'expired', updated_at = now()
		WHERE organisation_id = $1 AND status = 'active' AND expires_at < $2
		RETURNING id
	`, scope.OrgID, h.now())
	if err != nil {
		return err
	}
	var expiredIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		expiredIDs = append(expiredIDs, id)
	}
	rows.Close()

	role := "system"
	empty := ""
	orgID := scope.OrgID
	for _, id := range expiredIDs {
		rid := id
		if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
			Action:         "break_glass.expired",
			ResourceType:   "break_glass_request",
			ResourceID:     &rid,
			Result:         audit.ResultSuccess,
			OrganisationID: &orgID,
			ActorUserID:    &empty,
			ActingRole:     &role,
			SessionID:      &empty,
		}); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// ListBreakGlassRequests lists all break-glass requests for the active tenant.
func (h *Handler) ListBreakGlassRequests(ctx context.Context) ([]BreakGlassRow, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermBreakGlassApprove); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		return nil, err
	}
	if err := h.expireElapsedBreakGlassInTenant(ctx, scope); err != nil {
		return nil, err
	}
	rows, err := scope.Query(ctx, `
		SELECT id, organisation_id, support_case_ref, requested_by_user_id,
		       purpose, scope, status, denial_reason, approved_by_user_id,
		       step_up_verified, expires_at, activated_at, revoked_at,
		       tenant_notified_at, review_due_at, reviewed_at, reviewed_by_user_id,
		       review_notes, created_at, updated_at
		FROM break_glass_requests
		WHERE organisation_id = $1
		ORDER BY created_at DESC
	`, scope.OrgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]BreakGlassRow, 0)
	for rows.Next() {
		b, err := scanBreakGlassRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// ListOwnBreakGlassRequests lists break-glass requests raised by userID across
// organisations (platform-operator cross-org view). Under a NOBYPASSRLS role
// with FORCE RLS on break_glass_requests, this requires a SECURITY DEFINER
// operator helper function.
func (h *Handler) ListOwnBreakGlassRequests(ctx context.Context, userID string) ([]BreakGlassRow, error) {
	rows, err := h.pool.Query(ctx, `
		SELECT id, organisation_id, support_case_ref, requested_by_user_id,
		       purpose, scope, status, denial_reason, approved_by_user_id,
		       step_up_verified, expires_at, activated_at, revoked_at,
		       tenant_notified_at, review_due_at, reviewed_at, reviewed_by_user_id,
		       review_notes, created_at, updated_at
		FROM break_glass_requests
		WHERE requested_by_user_id = $1
		ORDER BY created_at DESC
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]BreakGlassRow, 0)
	for rows.Next() {
		b, err := scanBreakGlassRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (h *Handler) handleListBreakGlass(w http.ResponseWriter, r *http.Request) {
	items, err := h.ListBreakGlassRequests(r.Context())
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) handleListOwnBreakGlass(w http.ResponseWriter, r *http.Request) {
	sess, ok := middleware.GetAuthSession(r.Context())
	if !ok {
		middleware.WriteError(w, r, db.ErrUnauthorized())
		return
	}
	items, err := h.ListOwnBreakGlassRequests(r.Context(), sess.UserID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) handleRequestBreakGlass(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sess, ok := middleware.GetAuthSession(ctx)
	if !ok {
		middleware.WriteError(w, r, db.ErrUnauthorized())
		return
	}

	var body struct {
		OrganisationID   string          `json:"organisationId"`
		SupportCaseRef   string          `json:"supportCaseRef"`
		Purpose          string          `json:"purpose"`
		Scope            string          `json:"scope"`
		ExpiresInMinutes json.RawMessage `json:"expiresInMinutes"`
	}
	if err := decodeJSON(r, &body); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	ref := strings.TrimSpace(body.SupportCaseRef)
	purpose := strings.TrimSpace(body.Purpose)
	scopeDesc := strings.TrimSpace(body.Scope)
	if !db.IsUUID(body.OrganisationID) ||
		ref == "" || utf8.RuneCountInString(ref) > 200 ||
		purpose == "" || utf8.RuneCountInString(purpose) > 2000 ||
		scopeDesc == "" || utf8.RuneCountInString(scopeDesc) > 2000 {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	expMins := 60
	if opt, valid := parseOptionalInt(body.ExpiresInMinutes); !valid {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	} else if opt != nil {
		expMins = *opt
	}
	if expMins < 5 || expMins > 480 {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}

	scope := db.ScopeFor(h.pool, body.OrganisationID)
	// Refuse if a previous post-use review is overdue for this org.
	var overdueExists bool
	if err := scope.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM break_glass_requests
			WHERE organisation_id = $1
			  AND reviewed_at IS NULL
			  AND review_due_at IS NOT NULL
			  AND review_due_at < $2
			  AND status IN ('active', 'expired', 'revoked')
		)
	`, body.OrganisationID, h.now()).Scan(&overdueExists); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if overdueExists {
		middleware.WriteError(w, r, db.NewAppError(409, "BREAK_GLASS_REVIEW_OVERDUE", "A previous emergency-access review is overdue for this organisation."))
		return
	}

	approvers, err := h.breakGlassApproverIDs(ctx, body.OrganisationID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if len(approvers) == 0 {
		middleware.WriteError(w, r, db.NewAppError(409, "BREAK_GLASS_NOTIFY_FAILED", "No tenant approver is available to notify."))
		return
	}

	now := h.now()
	expiresAt := now.Add(time.Duration(expMins) * time.Minute)
	corrID := middleware.GetCorrelationID(ctx)
	if corrID == "" {
		corrID = db.NewUUIDv7()
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	id := db.NewUUIDv7()
	row, err := scanBreakGlassRow(tx.QueryRow(ctx, `
		INSERT INTO break_glass_requests (
			id, organisation_id, support_case_ref, requested_by_user_id,
			purpose, scope, status, step_up_verified, expires_at
		) VALUES ($1, $2, $3, $4, $5, $6, 'requested', true, $7)
		RETURNING id, organisation_id, support_case_ref, requested_by_user_id,
		          purpose, scope, status, denial_reason, approved_by_user_id,
		          step_up_verified, expires_at, activated_at, revoked_at,
		          tenant_notified_at, review_due_at, reviewed_at, reviewed_by_user_id,
		          review_notes, created_at, updated_at
	`, id, body.OrganisationID, ref, sess.UserID, purpose, scopeDesc, expiresAt))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	role := "platform-operator"
	empty := ""
	orgID := body.OrganisationID
	actorID := sess.UserID
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:         "break_glass.requested",
		ResourceType:   "break_glass_request",
		ResourceID:     &row.ID,
		Result:         audit.ResultSuccess,
		OrganisationID: &orgID,
		ActorUserID:    &actorID,
		ActingRole:     &role,
		SessionID:      &empty,
		CorrelationID:  &corrID,
		After:          &audit.MetaInput{Data: map[string]any{"supportCaseRef": ref}, Allow: []string{"supportCaseRef"}},
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	notifBody := fmt.Sprintf("A platform operator requested emergency read access for support case %s. Open Break-glass in BlakPath to approve or deny it. This does not decide Aboriginality.", row.SupportCaseRef)
	if err := h.notifyBreakGlassApprovers(ctx, row.OrganisationID, corrID, row.ID, "break_glass.requested", "Emergency access requested", notifBody); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]string{
		"id":     row.ID,
		"status": row.Status,
	})
}

func (h *Handler) handleApproveBreakGlass(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := requirePerm(tc, permissions.PermBreakGlassApprove); err != nil {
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
	req, err := scanBreakGlassRow(scope.QueryRow(ctx, `
		SELECT id, organisation_id, support_case_ref, requested_by_user_id,
		       purpose, scope, status, denial_reason, approved_by_user_id,
		       step_up_verified, expires_at, activated_at, revoked_at,
		       tenant_notified_at, review_due_at, reviewed_at, reviewed_by_user_id,
		       review_notes, created_at, updated_at
		FROM break_glass_requests WHERE organisation_id = $1 AND id = $2 LIMIT 1
	`, scope.OrgID, id))
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && req.Status != "requested") {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := permissions.AssertDifferentActor(tc.UserID, req.RequestedByUserID); err != nil {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var status string
	err = tx.QueryRow(ctx, `
		UPDATE break_glass_requests
		SET status = 'approved', approved_by_user_id = $1, updated_at = now()
		WHERE organisation_id = $2 AND id = $3 AND status = 'requested'
		RETURNING status
	`, tc.UserID, scope.OrgID, id).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, db.ErrConcurrencyConflict("This request changed while you were working. Refresh and try again."))
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "break_glass.approved",
		ResourceType: "break_glass_request",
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
	middleware.WriteJSON(w, http.StatusOK, map[string]string{"id": id, "status": status})
}

func (h *Handler) handleDenyBreakGlass(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := requirePerm(tc, permissions.PermBreakGlassApprove); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	id := chi.URLParam(r, "id")
	var body struct {
		Reason string `json:"reason"`
	}
	if err := decodeJSON(r, &body); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	denialReason := strings.TrimSpace(body.Reason)
	if denialReason == "" || utf8.RuneCountInString(denialReason) > 2000 {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	if !db.IsUUID(id) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	var currentStatus string
	err = scope.QueryRow(ctx, `SELECT status FROM break_glass_requests WHERE organisation_id = $1 AND id = $2 LIMIT 1`, scope.OrgID, id).Scan(&currentStatus)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && currentStatus != "requested") {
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

	var status string
	err = tx.QueryRow(ctx, `
		UPDATE break_glass_requests
		SET status = 'denied', denial_reason = $1, updated_at = now()
		WHERE organisation_id = $2 AND id = $3 AND status = 'requested'
		RETURNING status
	`, denialReason, scope.OrgID, id).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, db.ErrConcurrencyConflict("This request changed while you were working. Refresh and try again."))
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	codedReason, _ := audit.AuditReason("break_glass.denied", id)
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "break_glass.denied",
		ResourceType: "break_glass_request",
		ResourceID:   &id,
		Result:       audit.ResultSuccess,
		Reason:       &codedReason,
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]string{"id": id, "status": status})
}

func (h *Handler) handleRevokeBreakGlass(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := requirePerm(tc, permissions.PermBreakGlassApprove); err != nil {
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
	var currentStatus string
	err = scope.QueryRow(ctx, `SELECT status FROM break_glass_requests WHERE organisation_id = $1 AND id = $2 LIMIT 1`, scope.OrgID, id).Scan(&currentStatus)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && currentStatus != "approved" && currentStatus != "active") {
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

	var status string
	err = tx.QueryRow(ctx, `
		UPDATE break_glass_requests
		SET status = 'revoked', revoked_at = now(), updated_at = now()
		WHERE organisation_id = $1 AND id = $2 AND status IN ('approved', 'active')
		RETURNING status
	`, scope.OrgID, id).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, db.ErrConcurrencyConflict("This request changed while you were working. Refresh and try again."))
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "break_glass.revoked",
		ResourceType: "break_glass_request",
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
	middleware.WriteJSON(w, http.StatusOK, map[string]string{"id": id, "status": status})
}

func (h *Handler) handleReviewBreakGlass(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := requirePerm(tc, permissions.PermBreakGlassApprove); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	id := chi.URLParam(r, "id")
	var body struct {
		Notes string `json:"notes"`
	}
	if err := decodeJSON(r, &body); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	notes := strings.TrimSpace(body.Notes)
	if notes == "" || utf8.RuneCountInString(notes) > 2000 {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	if !db.IsUUID(id) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	req, err := scanBreakGlassRow(scope.QueryRow(ctx, `
		SELECT id, organisation_id, support_case_ref, requested_by_user_id,
		       purpose, scope, status, denial_reason, approved_by_user_id,
		       step_up_verified, expires_at, activated_at, revoked_at,
		       tenant_notified_at, review_due_at, reviewed_at, reviewed_by_user_id,
		       review_notes, created_at, updated_at
		FROM break_glass_requests WHERE organisation_id = $1 AND id = $2 LIMIT 1
	`, scope.OrgID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	reviewable := req.Status == "active" || req.Status == "expired" || req.Status == "revoked"
	if !reviewable || req.ReviewedAt != nil || req.ActivatedAt == nil {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if err := permissions.AssertDifferentActor(tc.UserID, req.RequestedByUserID); err != nil {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var (
		status     string
		reviewedAt time.Time
	)
	err = tx.QueryRow(ctx, `
		UPDATE break_glass_requests
		SET reviewed_at = now(), reviewed_by_user_id = $1, review_notes = $2, updated_at = now()
		WHERE organisation_id = $3 AND id = $4 AND reviewed_at IS NULL
		RETURNING status, reviewed_at
	`, tc.UserID, notes, scope.OrgID, id).Scan(&status, &reviewedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	reason := "break_glass.reviewed"
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "break_glass.reviewed",
		ResourceType: "break_glass_request",
		ResourceID:   &id,
		Result:       audit.ResultSuccess,
		Reason:       &reason,
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"id":         id,
		"status":     status,
		"reviewedAt": reviewedAt,
	})
}

func (h *Handler) handleActivateBreakGlass(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sess, ok := middleware.GetAuthSession(ctx)
	if !ok {
		middleware.WriteError(w, r, db.ErrUnauthorized())
		return
	}
	id := chi.URLParam(r, "id")
	if !db.IsUUID(id) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	// Pre-tenant platform-operator lookup: orgID is unknown until break-glass
	// request ID is resolved. Under a NOBYPASSRLS role with FORCE RLS on
	// break_glass_requests, this lookup requires a SECURITY DEFINER helper.
	req, err := scanBreakGlassRow(h.pool.QueryRow(ctx, `
		SELECT id, organisation_id, support_case_ref, requested_by_user_id,
		       purpose, scope, status, denial_reason, approved_by_user_id,
		       step_up_verified, expires_at, activated_at, revoked_at,
		       tenant_notified_at, review_due_at, reviewed_at, reviewed_by_user_id,
		       review_notes, created_at, updated_at
		FROM break_glass_requests WHERE id = $1 LIMIT 1
	`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	now := h.now()
	if req.Status != "approved" || req.RequestedByUserID != sess.UserID || (req.ExpiresAt != nil && req.ExpiresAt.Before(now)) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	approvers, err := h.breakGlassApproverIDs(ctx, req.OrganisationID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if len(approvers) == 0 {
		middleware.WriteError(w, r, db.NewAppError(409, "BREAK_GLASS_NOTIFY_FAILED", "No tenant approver is available to notify."))
		return
	}

	scope := db.ScopeFor(h.pool, req.OrganisationID)
	reviewDueAt := AddSydneyBusinessDays(now, BreakGlassReviewBusinessDays)
	tag, err := scope.Exec(ctx, `
		UPDATE break_glass_requests
		SET status = 'active', activated_at = $1, review_due_at = $2, updated_at = now()
		WHERE organisation_id = $3 AND id = $4 AND status = 'approved' AND requested_by_user_id = $5
	`, now, reviewDueAt, req.OrganisationID, id, sess.UserID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	corrID := middleware.GetCorrelationID(ctx)
	if corrID == "" {
		corrID = db.NewUUIDv7()
	}
	dueStr := reviewDueAt.In(sydneyLocation()).Format("Monday, 2 January 2006 at 15:04")
	notifBody := fmt.Sprintf("Emergency read access is active for support case %s. It is read-only and ends at expiry. A review record is due by %s (5 business days, Australia/Sydney, weekends excluded). Open Break-glass in BlakPath. This does not decide Aboriginality.", req.SupportCaseRef, dueStr)
	if err := h.notifyBreakGlassApprovers(ctx, req.OrganisationID, corrID, id, "break_glass.activated", "Emergency access is active", notifBody); err != nil {
		_, _ = scope.Exec(ctx, `
			UPDATE break_glass_requests
			SET status = 'approved', activated_at = NULL, review_due_at = NULL, updated_at = now()
			WHERE organisation_id = $1 AND id = $2 AND status = 'active' AND tenant_notified_at IS NULL
		`, req.OrganisationID, id)
		middleware.WriteError(w, r, err)
		return
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `
		UPDATE break_glass_requests SET tenant_notified_at = now(), updated_at = now()
		WHERE organisation_id = $1 AND id = $2
	`, req.OrganisationID, id); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	role := "platform-operator"
	empty := ""
	orgID := req.OrganisationID
	actorID := sess.UserID
	reviewDueISO := audit.ToISOTimestamp(reviewDueAt)
	for _, action := range []string{"break_glass.activated", "break_glass.tenant_notified"} {
		if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
			Action:         action,
			ResourceType:   "break_glass_request",
			ResourceID:     &id,
			Result:         audit.ResultSuccess,
			OrganisationID: &orgID,
			ActorUserID:    &actorID,
			ActingRole:     &role,
			SessionID:      &empty,
			CorrelationID:  &corrID,
			After:          &audit.MetaInput{Data: map[string]any{"reviewDueAt": reviewDueISO}, Allow: []string{"reviewDueAt"}},
		}); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]string{"id": id, "status": "active"})
}

func (h *Handler) resolveBreakGlassContext(ctx context.Context, r *http.Request, requestID, operatorUserID string) (*db.TenantContext, error) {
	if !db.IsUUID(requestID) {
		return nil, db.ErrForbidden()
	}
	// Pre-tenant platform-operator lookup: orgID is unknown until grant ID is
	// resolved. Under a NOBYPASSRLS role with FORCE RLS on break_glass_requests,
	// this lookup requires a SECURITY DEFINER helper.
	req, err := scanBreakGlassRow(h.pool.QueryRow(ctx, `
		SELECT id, organisation_id, support_case_ref, requested_by_user_id,
		       purpose, scope, status, denial_reason, approved_by_user_id,
		       step_up_verified, expires_at, activated_at, revoked_at,
		       tenant_notified_at, review_due_at, reviewed_at, reviewed_by_user_id,
		       review_notes, created_at, updated_at
		FROM break_glass_requests
		WHERE id = $1 AND requested_by_user_id = $2
		LIMIT 1
	`, requestID, operatorUserID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrForbidden()
	}
	if err != nil {
		return nil, err
	}

	corrID := middleware.GetCorrelationID(ctx)
	if corrID == "" {
		corrID = db.NewUUIDv7()
	}
	reqID := middleware.GetRequestID(ctx)
	if reqID == "" {
		reqID = db.NewUUIDv7()
	}

	auditDenied := func(reason string) {
		orgID := req.OrganisationID
		actorID := operatorUserID
		role := "break-glass"
		sessID := req.ID
		_, _ = audit.RecordAudit(ctx, h.pool, audit.EventInput{
			Action:         "break_glass.accessed",
			ResourceType:   "break_glass_request",
			ResourceID:     &req.ID,
			Result:         audit.ResultDenied,
			Reason:         &reason,
			OrganisationID: &orgID,
			ActorUserID:    &actorID,
			ActingRole:     &role,
			SessionID:      &sessID,
			CorrelationID:  &corrID,
			RequestID:      &reqID,
			After: &audit.MetaInput{
				Data:  map[string]any{"breakGlass": true, "breakGlassRequestId": req.ID},
				Allow: []string{"breakGlass", "breakGlassRequestId"},
			},
		})
	}

	now := h.now()
	if req.Status == "active" && req.ExpiresAt != nil && !req.ExpiresAt.After(now) {
		tx, txErr := db.ScopeFor(h.pool, req.OrganisationID).Begin(ctx)
		if txErr == nil {
			tag, uErr := tx.Exec(ctx, `
				UPDATE break_glass_requests SET status = 'expired', updated_at = now()
				WHERE organisation_id = $1 AND id = $2 AND status = 'active'
			`, req.OrganisationID, req.ID)
			if uErr == nil && tag.RowsAffected() > 0 {
				orgID := req.OrganisationID
				role := "system"
				empty := ""
				_, _ = audit.RecordAudit(ctx, tx, audit.EventInput{
					Action:         "break_glass.expired",
					ResourceType:   "break_glass_request",
					ResourceID:     &req.ID,
					Result:         audit.ResultSuccess,
					OrganisationID: &orgID,
					ActorUserID:    &empty,
					ActingRole:     &role,
					SessionID:      &empty,
				})
			}
			_ = tx.Commit(ctx)
		}
		auditDenied("break_glass.grant_expired")
		return nil, db.ErrForbidden()
	}

	isLive := req.Status == "active" && (req.ExpiresAt == nil || req.ExpiresAt.After(now))
	if req.TenantNotifiedAt == nil || !isLive {
		auditDenied("break_glass.grant_not_live")
		return nil, db.ErrForbidden()
	}

	var ipAddr, ua string
	if r != nil {
		ipAddr = middleware.ClientIP(r, h.cfg)
		ua = r.UserAgent()
	}

	return &db.TenantContext{
		OrganisationID: req.OrganisationID,
		UserID:         operatorUserID,
		MembershipID:   req.ID,
		Permissions: map[string]bool{
			string(permissions.PermApplicationReadAny):   true,
			string(permissions.PermEvidenceReadAssigned): true,
			string(permissions.PermAuditView):            true,
		},
		Roles:            []string{"break-glass"},
		SessionID:        req.ID,
		CorrelationID:    corrID,
		RequestID:        reqID,
		IPAddress:        ipAddr,
		UserAgent:        ua,
		BreakGlassID:     req.ID,
		BreakGlassReason: req.Purpose,
	}, nil
}

func (h *Handler) withBreakGlassAccess(w http.ResponseWriter, r *http.Request, fn func(ctx context.Context, tc *db.TenantContext, scope *db.TenantScope) (any, error)) {
	sess, ok := middleware.GetAuthSession(r.Context())
	if !ok {
		middleware.WriteError(w, r, db.ErrUnauthorized())
		return
	}
	grantID := chi.URLParam(r, "id")
	tc, err := h.resolveBreakGlassContext(r.Context(), r, grantID, sess.UserID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	bgCtx := db.WithTenantContext(r.Context(), tc)
	scope, err := db.ScopeFromContext(bgCtx, h.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	result, err := fn(bgCtx, tc, scope)
	if err != nil {
		_, _ = audit.RecordAudit(bgCtx, h.pool, audit.EventInput{
			Action:       "break_glass.accessed",
			ResourceType: "break_glass_request",
			ResourceID:   &grantID,
			Result:       audit.ResultDenied,
		})
		middleware.WriteError(w, r, err)
		return
	}

	if _, err := audit.RecordAudit(bgCtx, h.pool, audit.EventInput{
		Action:       "break_glass.accessed",
		ResourceType: "break_glass_request",
		ResourceID:   &grantID,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data:  map[string]any{"breakGlass": true, "breakGlassRequestId": grantID},
			Allow: []string{"breakGlass", "breakGlassRequestId"},
		},
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, result)
}

func (h *Handler) handleBreakGlassApplications(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 1 && n <= 100 {
			limit = n
		}
	}
	offset := 0
	if raw := strings.TrimSpace(r.URL.Query().Get("offset")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
			offset = n
		}
	}
	h.withBreakGlassAccess(w, r, func(ctx context.Context, _ *db.TenantContext, scope *db.TenantScope) (any, error) {
		rows, err := scope.Query(ctx, `
			SELECT id, reference, applicant_name, status, priority, created_at, submitted_at
			FROM applications
			WHERE organisation_id = $1 AND deleted_at IS NULL
			ORDER BY created_at DESC
			LIMIT $2 OFFSET $3
		`, scope.OrgID, limit, offset)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		items := make([]BreakGlassApplicationView, 0)
		for rows.Next() {
			var v BreakGlassApplicationView
			if err := rows.Scan(&v.ID, &v.Reference, &v.ApplicantName, &v.Status, &v.Priority, &v.CreatedAt, &v.SubmittedAt); err != nil {
				return nil, err
			}
			if h.crypto != nil {
				opened, err := h.crypto.OpenField(ctx, scope.OrgID, "applications", "applicant_name", v.ID, v.ApplicantName)
				if err != nil {
					return nil, err
				}
				v.ApplicantName = opened
			}
			items = append(items, v)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return map[string]any{
			"items":  items,
			"limit":  limit,
			"offset": offset,
		}, nil
	})
}

func (h *Handler) handleBreakGlassApplicationDetail(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "applicationId")
	h.withBreakGlassAccess(w, r, func(ctx context.Context, _ *db.TenantContext, scope *db.TenantScope) (any, error) {
		if !db.IsUUID(appID) {
			return nil, db.ErrForbidden()
		}
		var app BreakGlassApplicationView
		err := scope.QueryRow(ctx, `
			SELECT id, reference, applicant_name, status, priority, created_at, submitted_at
			FROM applications
			WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
			LIMIT 1
		`, scope.OrgID, appID).Scan(&app.ID, &app.Reference, &app.ApplicantName, &app.Status, &app.Priority, &app.CreatedAt, &app.SubmittedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, db.ErrForbidden()
		}
		if err != nil {
			return nil, err
		}
		if h.crypto != nil {
			opened, err := h.crypto.OpenField(ctx, scope.OrgID, "applications", "applicant_name", app.ID, app.ApplicantName)
			if err != nil {
				return nil, err
			}
			app.ApplicantName = opened
		}

		// Audit application view (stamped with breakGlass automatically by RecordAudit).
		if _, err := audit.RecordAudit(ctx, h.pool, audit.EventInput{
			Action:       "application.viewed",
			ResourceType: "application",
			ResourceID:   &appID,
			Result:       audit.ResultSuccess,
		}); err != nil {
			return nil, err
		}

		evRows, err := scope.Query(ctx, `
			SELECT id, application_id, file_name, status, classification,
			       declared_content_type, size_bytes, created_at
			FROM evidence
			WHERE organisation_id = $1 AND application_id = $2 AND deleted_at IS NULL
			ORDER BY created_at DESC
		`, scope.OrgID, appID)
		if err != nil {
			return nil, err
		}
		defer evRows.Close()
		evList := make([]BreakGlassEvidenceView, 0)
		for evRows.Next() {
			var e BreakGlassEvidenceView
			if err := evRows.Scan(&e.ID, &e.ApplicationID, &e.FileName, &e.Status, &e.Classification, &e.DeclaredContentType, &e.SizeBytes, &e.CreatedAt); err != nil {
				return nil, err
			}
			evList = append(evList, e)
		}
		if err := evRows.Err(); err != nil {
			return nil, err
		}
		return map[string]any{
			"application": app,
			"evidence":    evList,
		}, nil
	})
}

func (h *Handler) handleBreakGlassAudit(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			if n < 1 {
				n = 1
			}
			if n > 100 {
				n = 100
			}
			limit = n
		}
	}
	h.withBreakGlassAccess(w, r, func(ctx context.Context, _ *db.TenantContext, scope *db.TenantScope) (any, error) {
		rows, err := scope.Query(ctx, `
			SELECT id, timestamp, action, resource_type, resource_id, result, acting_role, after_meta
			FROM audit_events
			WHERE organisation_id = $1
			ORDER BY timestamp DESC
			LIMIT $2
		`, scope.OrgID, limit)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		items := make([]BreakGlassAuditItem, 0)
		for rows.Next() {
			var (
				item     BreakGlassAuditItem
				afterRaw []byte
			)
			if err := rows.Scan(&item.ID, &item.Timestamp, &item.Action, &item.ResourceType, &item.ResourceID, &item.Result, &item.ActingRole, &afterRaw); err != nil {
				return nil, err
			}
			if len(afterRaw) > 0 {
				var meta map[string]any
				if json.Unmarshal(afterRaw, &meta) == nil && meta != nil {
					if bg, ok := meta["breakGlass"].(bool); ok && bg {
						item.BreakGlass = true
					}
					if reqID, ok := meta["breakGlassRequestId"].(string); ok {
						item.BreakGlassRequestID = &reqID
					}
				}
			}
			items = append(items, item)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return map[string]any{"items": items}, nil
	})
}
