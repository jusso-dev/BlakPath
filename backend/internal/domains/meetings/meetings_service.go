package meetings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/ics"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
)

const (
	exportedUIDSuffix = "@blakpath"
	sittingOverAfter  = 24 * time.Hour
)

var (
	meetingReadPerms    = []string{string(permissions.PermMeetingPackAccess), string(permissions.PermMeetingCreate), string(permissions.PermMeetingAgendaManage)}
	meetingRunPerms     = []string{string(permissions.PermMeetingAgendaManage), string(permissions.PermMeetingCreate)}
	selfAttendancePerms = []string{string(permissions.PermDecisionVote), string(permissions.PermMeetingPackAccess), string(permissions.PermConflictDeclare)}
)

func hasPerm(tc *db.TenantContext, p permissions.Permission) bool {
	return tc != nil && tc.HasPermission(string(p))
}

func hasAnyPerm(tc *db.TenantContext, perms ...string) bool {
	if tc == nil {
		return false
	}
	for _, p := range perms {
		if tc.HasPermission(p) {
			return true
		}
	}
	return false
}

func requirePerm(tc *db.TenantContext, p permissions.Permission) error {
	if !hasPerm(tc, p) {
		return db.ErrForbidden()
	}
	return nil
}

func requireAnyPerm(tc *db.TenantContext, perms ...string) error {
	if !hasAnyPerm(tc, perms...) {
		return db.ErrForbidden()
	}
	return nil
}

// CreateMeetingInput is the request payload for POST /api/meetings.
type CreateMeetingInput struct {
	Title          string     `json:"title"`
	ScheduledStart *time.Time `json:"scheduledStart"`
	ScheduledEnd   *time.Time `json:"scheduledEnd"`
	Location       *string    `json:"location"`
	Notes          *string    `json:"notes"`
}

// UpdateMeetingExpected holds optional optimistic-concurrency baselines.
type UpdateMeetingExpected struct {
	Title          *string
	HasTitle       bool
	ScheduledStart *time.Time
	HasStart       bool
	ScheduledEnd   *time.Time
	HasEnd         bool
	Location       *string
	HasLocation    bool
}

// UpdateMeetingInput is the request payload for PATCH /api/meetings/{id}.
type UpdateMeetingInput struct {
	Title          *string
	HasTitle       bool
	ScheduledStart *time.Time
	HasStart       bool
	ScheduledEnd   *time.Time
	HasEnd         bool
	Location       *string
	HasLocation    bool
	Expected       UpdateMeetingExpected
}

// AddAgendaItemInput is the request payload for POST /api/meetings/{id}/agenda.
type AddAgendaItemInput struct {
	ApplicationID string  `json:"applicationId"`
	Position      *int    `json:"position"`
	Notes         *string `json:"notes"`
}

// BulkAddAgendaItemsInput is the request payload for POST /api/meetings/{id}/agenda/bulk.
type BulkAddAgendaItemsInput struct {
	ApplicationIDs []string `json:"applicationIds"`
	Notes          *string  `json:"notes"`
}

// RecordAttendanceInput is the request payload for POST /api/meetings/{id}/attendance.
type RecordAttendanceInput struct {
	UserID  string  `json:"userId"`
	Present *bool   `json:"present"`
	Note    *string `json:"note"`
}

// AttestQuorumInput is the request payload for POST /api/meetings/{id}/quorum.
type AttestQuorumInput struct {
	Present        *bool
	Note           *string
	SeenRecordedAt *time.Time
	HasSeenAt      bool
}

// RecordMinutesInput is the request payload for POST /api/meetings/{id}/minutes.
type RecordMinutesInput struct {
	Minutes        string
	SeenRecordedAt *time.Time
	HasSeenAt      bool
}

// DeclareConflictInput is the request payload for POST /api/meetings/{id}/conflicts.
type DeclareConflictInput struct {
	ApplicationID string  `json:"applicationId"`
	MeetingID     *string `json:"meetingId"`
	Reason        *string `json:"reason"`
}

func scanMeeting(row pgx.Row) (Meeting, error) {
	var m Meeting
	err := row.Scan(
		&m.ID, &m.OrganisationID, &m.Title, &m.ScheduledStart, &m.ScheduledEnd,
		&m.Location, &m.Status, &m.Notes, &m.Minutes, &m.MinutesRecordedByUserID,
		&m.MinutesRecordedAt, &m.QuorumPresent, &m.QuorumNote,
		&m.QuorumAttestedByUserID, &m.QuorumAttestedAt, &m.CreatedByUserID,
		&m.CreatedAt, &m.UpdatedAt, &m.Version, &m.DeletedAt,
	)
	return m, err
}

const meetingSelectCols = `
	id, organisation_id, title, scheduled_start, scheduled_end,
	location, status, notes, minutes, minutes_recorded_by_user_id,
	minutes_recorded_at, quorum_present, quorum_note,
	quorum_attested_by_user_id, quorum_attested_at, created_by_user_id,
	created_at, updated_at, version, deleted_at`

func (h *Handler) openMeeting(ctx context.Context, orgID string, m *Meeting) error {
	if h.Crypto == nil {
		return nil
	}
	var err error
	if m.Minutes != nil {
		m.Minutes, err = h.Crypto.OpenOptionalField(ctx, orgID, "meetings", "minutes", m.ID, m.Minutes)
		if err != nil {
			return err
		}
	}
	if m.QuorumNote != nil {
		m.QuorumNote, err = h.Crypto.OpenOptionalField(ctx, orgID, "meetings", "quorum_note", m.ID, m.QuorumNote)
		if err != nil {
			return err
		}
	}
	return nil
}

func (h *Handler) loadMeeting(ctx context.Context, scope *db.TenantScope, id string) (*Meeting, error) {
	if !db.IsUUID(id) {
		return nil, nil
	}
	m, err := scanMeeting(scope.QueryRow(ctx,
		`SELECT `+meetingSelectCols+`
		 FROM meetings
		 WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
		 LIMIT 1`,
		scope.OrgID, id,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := scope.AssertOwned(m.OrganisationID); err != nil {
		return nil, err
	}
	if err := h.openMeeting(ctx, scope.OrgID, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

// CreateMeeting schedules a committee meeting.
func (h *Handler) CreateMeeting(ctx context.Context, input CreateMeetingInput) (*Meeting, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermMeetingCreate); err != nil {
		return nil, err
	}
	title := strings.TrimSpace(input.Title)
	if title == "" || len(title) > 200 || input.ScheduledStart == nil || input.ScheduledStart.IsZero() {
		return nil, db.ErrValidation("Invalid request")
	}
	if input.ScheduledEnd != nil && !input.ScheduledEnd.After(*input.ScheduledStart) {
		return nil, db.ErrValidation("The meeting must end after it starts.")
	}
	var loc *string
	if input.Location != nil {
		s := strings.TrimSpace(*input.Location)
		if len(s) > 300 {
			return nil, db.ErrValidation("Invalid request")
		}
		if s != "" {
			loc = &s
		}
	}
	var notes *string
	if input.Notes != nil {
		s := strings.TrimSpace(*input.Notes)
		if len(s) > 5000 {
			return nil, db.ErrValidation("Invalid request")
		}
		if s != "" {
			notes = &s
		}
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	id := db.NewUUIDv7()
	m, err := scanMeeting(tx.QueryRow(ctx,
		`INSERT INTO meetings (
			id, organisation_id, title, scheduled_start, scheduled_end,
			location, notes, created_by_user_id, status
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'scheduled')
		RETURNING `+meetingSelectCols,
		id, scope.OrgID, title, input.ScheduledStart.UTC(), input.ScheduledEnd,
		loc, notes, tc.UserID,
	))
	if err != nil {
		return nil, err
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "meeting.created",
		ResourceType: "meeting",
		ResourceID:   &m.ID,
		Result:       audit.ResultSuccess,
		After:        &audit.MetaInput{Data: map[string]any{"title": m.Title}, Allow: []string{"title"}},
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	h.notifyOutlookSync(ctx, scope.OrgID, "meeting", m.ID, false)
	return &m, nil
}

// ListMeetings returns all non-deleted meetings in the active tenant ordered by scheduled_start ASC.
func (h *Handler) ListMeetings(ctx context.Context) ([]Meeting, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireAnyPerm(tc, meetingReadPerms...); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	rows, err := scope.Query(ctx,
		`SELECT `+meetingSelectCols+`
		 FROM meetings
		 WHERE organisation_id = $1 AND deleted_at IS NULL
		 ORDER BY scheduled_start ASC`,
		scope.OrgID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]Meeting, 0)
	for rows.Next() {
		m, err := scanMeeting(rows)
		if err != nil {
			return nil, err
		}
		if err := h.openMeeting(ctx, scope.OrgID, &m); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// GetMeeting returns a single meeting the actor may read.
func (h *Handler) GetMeeting(ctx context.Context, meetingID string) (*Meeting, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireAnyPerm(tc, meetingReadPerms...); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	m, err := h.loadMeeting(ctx, scope, meetingID)
	if err != nil {
		return nil, err
	}
	if m == nil {
		return nil, db.ErrForbidden()
	}
	return m, nil
}

func (h *Handler) refuseIfHeld(ctx context.Context, tx pgx.Tx, orgID string, m *Meeting, verb string) error {
	var finalisedCount int
	err := tx.QueryRow(ctx,
		`SELECT COUNT(*) FROM decisions
		 WHERE organisation_id = $1 AND meeting_id = $2 AND status = 'finalised' AND deleted_at IS NULL`,
		orgID, m.ID,
	).Scan(&finalisedCount)
	if err != nil {
		return err
	}
	if m.MinutesRecordedAt != nil || finalisedCount > 0 {
		return db.NewAppError(409, "MEETING_HELD",
			fmt.Sprintf("This meeting has minutes or a recorded outcome, so it cannot be %s.", verb))
	}
	return nil
}

func sameTimePtr(a, b *time.Time) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.UnixMilli() == b.UnixMilli()
}

func sameStrPtr(a, b *string) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

// UpdateMeeting changes title, time, or place unless cancelled, held, or concurrently edited.
func (h *Handler) UpdateMeeting(ctx context.Context, meetingID string, input UpdateMeetingInput) (*Meeting, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermMeetingCreate); err != nil {
		return nil, err
	}
	if !db.IsUUID(meetingID) {
		return nil, db.ErrForbidden()
	}
	if !input.HasTitle && !input.HasStart && !input.HasEnd && !input.HasLocation {
		return nil, db.ErrValidation("Provide at least one field to update.")
	}
	if input.HasTitle {
		if input.Title == nil {
			return nil, db.ErrValidation("Invalid request")
		}
		t := strings.TrimSpace(*input.Title)
		if t == "" || len(t) > 200 {
			return nil, db.ErrValidation("Invalid request")
		}
		input.Title = &t
	}
	if input.HasStart && (input.ScheduledStart == nil || input.ScheduledStart.IsZero()) {
		return nil, db.ErrValidation("Invalid request")
	}
	if input.HasLocation && input.Location != nil {
		s := strings.TrimSpace(*input.Location)
		if len(s) > 300 {
			return nil, db.ErrValidation("Invalid request")
		}
		if s == "" {
			input.Location = nil
		} else {
			input.Location = &s
		}
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	existing, err := scanMeeting(tx.QueryRow(ctx,
		`SELECT `+meetingSelectCols+`
		 FROM meetings
		 WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL AND status <> 'cancelled'
		 FOR UPDATE`,
		scope.OrgID, meetingID,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrForbidden()
	}
	if err != nil {
		return nil, err
	}
	if err := h.refuseIfHeld(ctx, tx, scope.OrgID, &existing, "changed"); err != nil {
		return nil, err
	}

	// Optimistic concurrency baseline check.
	if input.Expected.HasTitle && (input.Expected.Title == nil || *input.Expected.Title != existing.Title) {
		return nil, db.ErrConcurrencyConflict("Someone else changed this meeting after you opened it.")
	}
	if input.Expected.HasStart && (input.Expected.ScheduledStart == nil || input.Expected.ScheduledStart.UnixMilli() != existing.ScheduledStart.UnixMilli()) {
		return nil, db.ErrConcurrencyConflict("Someone else changed this meeting after you opened it.")
	}
	if input.Expected.HasEnd && !sameTimePtr(input.Expected.ScheduledEnd, existing.ScheduledEnd) {
		return nil, db.ErrConcurrencyConflict("Someone else changed this meeting after you opened it.")
	}
	if input.Expected.HasLocation && !sameStrPtr(input.Expected.Location, existing.Location) {
		return nil, db.ErrConcurrencyConflict("Someone else changed this meeting after you opened it.")
	}

	nextTitle := existing.Title
	if input.HasTitle && input.Title != nil {
		nextTitle = *input.Title
	}
	nextStart := existing.ScheduledStart
	if input.HasStart && input.ScheduledStart != nil {
		nextStart = input.ScheduledStart.UTC()
	}
	nextEnd := existing.ScheduledEnd
	if input.HasEnd {
		if input.ScheduledEnd != nil {
			u := input.ScheduledEnd.UTC()
			nextEnd = &u
		} else {
			nextEnd = nil
		}
	}
	nextLoc := existing.Location
	if input.HasLocation {
		nextLoc = input.Location
	}

	if nextEnd != nil && !nextEnd.After(nextStart) {
		return nil, db.ErrValidation("The meeting must end after it starts.")
	}

	var changed []string
	if nextTitle != existing.Title {
		changed = append(changed, "title")
	}
	if nextStart.UnixMilli() != existing.ScheduledStart.UnixMilli() {
		changed = append(changed, "scheduledStart")
	}
	if !sameTimePtr(nextEnd, existing.ScheduledEnd) {
		changed = append(changed, "scheduledEnd")
	}
	if !sameStrPtr(nextLoc, existing.Location) {
		changed = append(changed, "location")
	}

	saved := existing
	if len(changed) > 0 {
		saved, err = scanMeeting(tx.QueryRow(ctx,
			`UPDATE meetings
			 SET title = $1, scheduled_start = $2, scheduled_end = $3, location = $4, updated_at = now()
			 WHERE organisation_id = $5 AND id = $6
			 RETURNING `+meetingSelectCols,
			nextTitle, nextStart, nextEnd, nextLoc, scope.OrgID, meetingID,
		))
		if err != nil {
			return nil, err
		}
		if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
			Action:       "meeting.updated",
			ResourceType: "meeting",
			ResourceID:   &meetingID,
			Result:       audit.ResultSuccess,
			After:        &audit.MetaInput{Data: map[string]any{"changed": changed}, Allow: []string{"changed"}},
		}); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	if len(changed) > 0 {
		h.notifyOutlookSync(ctx, scope.OrgID, "meeting", saved.ID, false)
	}
	if err := h.openMeeting(ctx, scope.OrgID, &saved); err != nil {
		return nil, err
	}
	return &saved, nil
}

// CancelMeeting marks a meeting cancelled and returns non-decided agenda cases to ready_for_committee.
func (h *Handler) CancelMeeting(ctx context.Context, meetingID string) (*CancelMeetingResult, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermMeetingCreate); err != nil {
		return nil, err
	}
	if !db.IsUUID(meetingID) {
		return nil, db.ErrForbidden()
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	existing, err := scanMeeting(tx.QueryRow(ctx,
		`SELECT `+meetingSelectCols+`
		 FROM meetings
		 WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
		 FOR UPDATE`,
		scope.OrgID, meetingID,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrForbidden()
	}
	if err != nil {
		return nil, err
	}

	agendaRows, err := tx.Query(ctx,
		`SELECT application_id FROM meeting_agenda_items
		 WHERE organisation_id = $1 AND meeting_id = $2`,
		scope.OrgID, meetingID,
	)
	if err != nil {
		return nil, err
	}
	var appIDs []string
	for agendaRows.Next() {
		var appID string
		if err := agendaRows.Scan(&appID); err != nil {
			agendaRows.Close()
			return nil, err
		}
		appIDs = append(appIDs, appID)
	}
	agendaRows.Close()
	if err := agendaRows.Err(); err != nil {
		return nil, err
	}

	cancelled := existing
	if existing.Status != "cancelled" {
		if err := h.refuseIfHeld(ctx, tx, scope.OrgID, &existing, "cancelled"); err != nil {
			return nil, err
		}
		cancelled, err = scanMeeting(tx.QueryRow(ctx,
			`UPDATE meetings SET status = 'cancelled', updated_at = now()
			 WHERE organisation_id = $1 AND id = $2
			 RETURNING `+meetingSelectCols,
			scope.OrgID, meetingID,
		))
		if err != nil {
			return nil, err
		}
		if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
			Action:       "meeting.cancelled",
			ResourceType: "meeting",
			ResourceID:   &meetingID,
			Result:       audit.ResultSuccess,
		}); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	h.notifyOutlookSync(ctx, scope.OrgID, "meeting", cancelled.ID, true)

	notReturned := h.returnCasesWithoutASitting(ctx, scope, tc, appIDs)
	if err := h.openMeeting(ctx, scope.OrgID, &cancelled); err != nil {
		return nil, err
	}
	return &CancelMeetingResult{
		Meeting:          cancelled,
		CasesNotReturned: notReturned,
	}, nil
}

func holdOpenMeeting(ctx context.Context, tx pgx.Tx, orgID, meetingID string) (bool, error) {
	var status string
	err := tx.QueryRow(ctx,
		`SELECT status FROM meetings
		 WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
		 FOR SHARE`,
		orgID, meetingID,
	).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return status != "cancelled", nil
}

func transitionCaseStatus(ctx context.Context, tx pgx.Tx, orgID, actorUserID, appID, fromStatus, toStatus, action string) error {
	var versionText string
	var currentStatus string
	err := tx.QueryRow(ctx,
		`SELECT status, version::text FROM applications
		 WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
		 FOR UPDATE`,
		orgID, appID,
	).Scan(&currentStatus, &versionText)
	if errors.Is(err, pgx.ErrNoRows) || currentStatus != fromStatus {
		return nil
	}
	if err != nil {
		return err
	}

	tag, err := tx.Exec(ctx,
		`UPDATE applications
		 SET status = $1, version = clock_timestamp(), updated_at = now()
		 WHERE organisation_id = $2 AND id = $3 AND status = $4 AND version = $5::timestamptz`,
		toStatus, orgID, appID, fromStatus, versionText,
	)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return db.ErrConcurrencyConflict("This application changed while you were working. Refresh and try again.")
	}

	historyID := db.NewUUIDv7()
	if _, err := tx.Exec(ctx,
		`INSERT INTO application_status_history (
			id, organisation_id, application_id, from_status, to_status, action, actor_user_id, note
		) VALUES ($1, $2, $3, $4, $5, $6, $7, NULL)`,
		historyID, orgID, appID, fromStatus, toStatus, action, actorUserID,
	); err != nil {
		return err
	}

	_, err = audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "workflow.transitioned",
		ResourceType: "application",
		ResourceID:   &appID,
		Result:       audit.ResultSuccess,
		Before:       &audit.MetaInput{Data: map[string]any{"status": fromStatus}, Allow: []string{"status"}},
		After: &audit.MetaInput{
			Data: map[string]any{
				"status":          toStatus,
				"action":          action,
				"statusHistoryId": historyID,
			},
			Allow: []string{"status", "action", "statusHistoryId"},
		},
	})
	return err
}

func (h *Handler) scheduleForSitting(ctx context.Context, scope *db.TenantScope, tc *db.TenantContext, meetingID, appID string) error {
	tx, err := scope.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	open, err := holdOpenMeeting(ctx, tx, scope.OrgID, meetingID)
	if err != nil || !open {
		return err
	}
	if err := transitionCaseStatus(ctx, tx, scope.OrgID, tc.UserID, appID, "ready_for_committee", "in_committee", "schedule_committee"); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (h *Handler) returnCasesWithoutASitting(ctx context.Context, scope *db.TenantScope, tc *db.TenantContext, appIDs []string) int {
	failed := 0
	for _, appID := range appIDs {
		if err := h.returnCaseWithoutASitting(ctx, scope, tc, appID); err != nil {
			failed++
		}
	}
	return failed
}

func (h *Handler) returnCaseWithoutASitting(ctx context.Context, scope *db.TenantScope, tc *db.TenantContext, appID string) error {
	tx, err := scope.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var status string
	err = tx.QueryRow(ctx,
		`SELECT status FROM applications
		 WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
		 FOR UPDATE`,
		scope.OrgID, appID,
	).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) || status != "in_committee" {
		return nil
	}
	if err != nil {
		return err
	}

	stillSitting := time.Now().UTC().Add(-sittingOverAfter)
	var otherSitting string
	err = tx.QueryRow(ctx,
		`SELECT mai.id
		 FROM meeting_agenda_items mai
		 INNER JOIN meetings m ON m.id = mai.meeting_id
		 WHERE mai.organisation_id = $1
		   AND mai.application_id = $2
		   AND m.status <> 'cancelled'
		   AND m.deleted_at IS NULL
		   AND m.scheduled_start > $3
		 LIMIT 1`,
		scope.OrgID, appID, stillSitting,
	).Scan(&otherSitting)
	if err == nil {
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}

	var openDecision string
	err = tx.QueryRow(ctx,
		`SELECT id FROM decisions
		 WHERE organisation_id = $1 AND application_id = $2 AND status = 'proposed' AND deleted_at IS NULL
		 LIMIT 1`,
		scope.OrgID, appID,
	).Scan(&openDecision)
	if err == nil {
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}

	if err := transitionCaseStatus(ctx, tx, scope.OrgID, tc.UserID, appID, "in_committee", "ready_for_committee", "unschedule_committee"); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (h *Handler) loadAgendaEntries(ctx context.Context, scope *db.TenantScope, meetingID string) ([]AgendaEntry, error) {
	rows, err := scope.Query(ctx,
		`SELECT mai.id, mai.organisation_id, mai.meeting_id, mai.application_id,
		        mai.position, mai.notes, mai.created_at, mai.updated_at,
		        a.reference, a.status
		 FROM meeting_agenda_items mai
		 INNER JOIN applications a ON a.id = mai.application_id AND a.organisation_id = $1
		 WHERE mai.organisation_id = $1 AND mai.meeting_id = $2 AND a.deleted_at IS NULL
		 ORDER BY mai.position ASC, mai.created_at ASC`,
		scope.OrgID, meetingID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	entries := make([]AgendaEntry, 0)
	for rows.Next() {
		var e AgendaEntry
		if err := rows.Scan(
			&e.ID, &e.OrganisationID, &e.MeetingID, &e.ApplicationID,
			&e.Position, &e.Notes, &e.CreatedAt, &e.UpdatedAt,
			&e.Reference, &e.ApplicationStatus,
		); err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}
	return entries, rows.Err()
}

// ListAgenda lists a meeting's agenda in sitting order.
func (h *Handler) ListAgenda(ctx context.Context, meetingID string) ([]AgendaEntry, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireAnyPerm(tc, meetingReadPerms...); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	m, err := h.loadMeeting(ctx, scope, meetingID)
	if err != nil {
		return nil, err
	}
	if m == nil {
		return nil, db.ErrForbidden()
	}
	return h.loadAgendaEntries(ctx, scope, meetingID)
}

// AddAgendaItem places an application on a meeting agenda and moves ready_for_committee -> in_committee.
func (h *Handler) AddAgendaItem(ctx context.Context, meetingID string, input AddAgendaItemInput) (*AgendaItem, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermMeetingAgendaManage); err != nil {
		return nil, err
	}
	if !db.IsUUID(input.ApplicationID) {
		return nil, db.ErrValidation("Invalid request")
	}
	if input.Position != nil && *input.Position < 0 {
		return nil, db.ErrValidation("Invalid request")
	}
	var notes *string
	if input.Notes != nil {
		s := strings.TrimSpace(*input.Notes)
		if len(s) > 2000 {
			return nil, db.ErrValidation("Invalid request")
		}
		if s != "" {
			notes = &s
		}
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	m, err := h.loadMeeting(ctx, scope, meetingID)
	if err != nil {
		return nil, err
	}
	if m == nil || m.Status == "cancelled" {
		return nil, db.ErrForbidden()
	}

	var appOrgID string
	err = scope.QueryRow(ctx,
		`SELECT organisation_id FROM applications
		 WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
		 LIMIT 1`,
		scope.OrgID, input.ApplicationID,
	).Scan(&appOrgID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrForbidden()
	}
	if err != nil {
		return nil, err
	}

	var dupID string
	err = scope.QueryRow(ctx,
		`SELECT id FROM meeting_agenda_items
		 WHERE organisation_id = $1 AND meeting_id = $2 AND application_id = $3
		 LIMIT 1`,
		scope.OrgID, meetingID, input.ApplicationID,
	).Scan(&dupID)
	if err == nil {
		return nil, db.ErrForbidden()
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}

	pos := 0
	if input.Position != nil {
		pos = *input.Position
	} else {
		var maxPos *int
		_ = scope.QueryRow(ctx,
			`SELECT MAX(position) FROM meeting_agenda_items
			 WHERE organisation_id = $1 AND meeting_id = $2`,
			scope.OrgID, meetingID,
		).Scan(&maxPos)
		if maxPos != nil {
			pos = *maxPos + 1
		}
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	open, err := holdOpenMeeting(ctx, tx, scope.OrgID, meetingID)
	if err != nil {
		return nil, err
	}
	if !open {
		return nil, db.ErrForbidden()
	}

	var item AgendaItem
	id := db.NewUUIDv7()
	err = tx.QueryRow(ctx,
		`INSERT INTO meeting_agenda_items (id, organisation_id, meeting_id, application_id, position, notes)
		 VALUES ($1, $2, $3, $4, $5, $6)
		 RETURNING id, organisation_id, meeting_id, application_id, position, notes, created_at, updated_at`,
		id, scope.OrgID, meetingID, input.ApplicationID, pos, notes,
	).Scan(&item.ID, &item.OrganisationID, &item.MeetingID, &item.ApplicationID,
		&item.Position, &item.Notes, &item.CreatedAt, &item.UpdatedAt)
	if err != nil {
		return nil, err
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "meeting.agenda_changed",
		ResourceType: "agenda_item",
		ResourceID:   &item.ID,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data:  map[string]any{"meetingId": meetingID, "applicationId": input.ApplicationID},
			Allow: []string{"meetingId", "applicationId"},
		},
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	if err := h.scheduleForSitting(ctx, scope, tc, meetingID, input.ApplicationID); err != nil {
		if appErr, ok := db.AsAppError(err); !ok || appErr.Code != "CONCURRENCY_CONFLICT" {
			return nil, err
		}
	}
	return &item, nil
}

// BulkAddAgendaItems adds up to 50 live tenant applications to a meeting agenda.
func (h *Handler) BulkAddAgendaItems(ctx context.Context, meetingID string, input BulkAddAgendaItemsInput) (*BulkAgendaResult, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermMeetingAgendaManage); err != nil {
		return nil, err
	}
	if len(input.ApplicationIDs) == 0 || len(input.ApplicationIDs) > 50 {
		return nil, db.ErrValidation("Invalid request")
	}
	var notes *string
	if input.Notes != nil {
		s := strings.TrimSpace(*input.Notes)
		if len(s) > 2000 {
			return nil, db.ErrValidation("Invalid request")
		}
		if s != "" {
			notes = &s
		}
	}

	seen := make(map[string]bool, len(input.ApplicationIDs))
	uniqueIDs := make([]string, 0, len(input.ApplicationIDs))
	for _, id := range input.ApplicationIDs {
		if !db.IsUUID(id) {
			return nil, db.ErrValidation("Invalid request")
		}
		if !seen[id] {
			seen[id] = true
			uniqueIDs = append(uniqueIDs, id)
		}
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	m, err := h.loadMeeting(ctx, scope, meetingID)
	if err != nil {
		return nil, err
	}
	if m == nil || m.Status == "cancelled" {
		return nil, db.ErrForbidden()
	}

	rows, err := scope.Query(ctx,
		`SELECT id, status FROM applications
		 WHERE organisation_id = $1 AND id = ANY($2::uuid[]) AND deleted_at IS NULL`,
		scope.OrgID, uniqueIDs,
	)
	if err != nil {
		return nil, err
	}
	statusByID := make(map[string]string)
	for rows.Next() {
		var aid, st string
		if err := rows.Scan(&aid, &st); err != nil {
			rows.Close()
			return nil, err
		}
		statusByID[aid] = st
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	foundIDs := make([]string, 0, len(statusByID))
	skipped := make([]BulkAgendaSkipped, 0)
	for _, id := range uniqueIDs {
		if _, ok := statusByID[id]; ok {
			foundIDs = append(foundIDs, id)
		} else {
			skipped = append(skipped, BulkAgendaSkipped{ID: id, Reason: "unavailable"})
		}
	}

	if len(foundIDs) == 0 {
		return &BulkAgendaResult{
			Succeeded:         []string{},
			Skipped:           skipped,
			SchedulingPending: []string{},
		}, nil
	}

	existingRows, err := scope.Query(ctx,
		`SELECT application_id FROM meeting_agenda_items
		 WHERE organisation_id = $1 AND meeting_id = $2 AND application_id = ANY($3::uuid[])`,
		scope.OrgID, meetingID, foundIDs,
	)
	if err != nil {
		return nil, err
	}
	existingSet := make(map[string]bool)
	for existingRows.Next() {
		var aid string
		if err := existingRows.Scan(&aid); err != nil {
			existingRows.Close()
			return nil, err
		}
		existingSet[aid] = true
	}
	existingRows.Close()
	if err := existingRows.Err(); err != nil {
		return nil, err
	}

	toAdd := make([]string, 0)
	for _, id := range foundIDs {
		if existingSet[id] {
			skipped = append(skipped, BulkAgendaSkipped{ID: id, Reason: "already_on_agenda"})
		} else {
			toAdd = append(toAdd, id)
		}
	}

	succeeded := make([]string, 0)
	if len(toAdd) > 0 {
		tx, err := scope.Begin(ctx)
		if err != nil {
			return nil, err
		}
		defer func() { _ = tx.Rollback(ctx) }()

		open, err := holdOpenMeeting(ctx, tx, scope.OrgID, meetingID)
		if err != nil {
			return nil, err
		}
		if !open {
			return nil, db.ErrForbidden()
		}

		var maxPos *int
		_ = tx.QueryRow(ctx,
			`SELECT MAX(position) FROM meeting_agenda_items
			 WHERE organisation_id = $1 AND meeting_id = $2`,
			scope.OrgID, meetingID,
		).Scan(&maxPos)
		startPos := 0
		if maxPos != nil {
			startPos = *maxPos + 1
		}

		insertedSet := make(map[string]bool)
		for idx, appID := range toAdd {
			itemID := db.NewUUIDv7()
			var gotID string
			err := tx.QueryRow(ctx,
				`INSERT INTO meeting_agenda_items (id, organisation_id, meeting_id, application_id, position, notes)
				 VALUES ($1, $2, $3, $4, $5, $6)
				 ON CONFLICT (meeting_id, application_id) DO NOTHING
				 RETURNING id`,
				itemID, scope.OrgID, meetingID, appID, startPos+idx, notes,
			).Scan(&gotID)
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return nil, err
			}
			insertedSet[appID] = true
			if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
				Action:       "meeting.agenda_changed",
				ResourceType: "agenda_item",
				ResourceID:   &gotID,
				Result:       audit.ResultSuccess,
				After: &audit.MetaInput{
					Data:  map[string]any{"meetingId": meetingID, "applicationId": appID},
					Allow: []string{"meetingId", "applicationId"},
				},
			}); err != nil {
				return nil, err
			}
		}

		if err := tx.Commit(ctx); err != nil {
			return nil, err
		}
		for _, id := range toAdd {
			if insertedSet[id] {
				succeeded = append(succeeded, id)
			} else {
				skipped = append(skipped, BulkAgendaSkipped{ID: id, Reason: "already_on_agenda"})
			}
		}
	}

	toSchedule := append([]string{}, succeeded...)
	for _, s := range skipped {
		if s.Reason == "already_on_agenda" && statusByID[s.ID] == "ready_for_committee" {
			toSchedule = append(toSchedule, s.ID)
		}
	}

	pending := make([]string, 0)
	for _, appID := range toSchedule {
		if err := h.scheduleForSitting(ctx, scope, tc, meetingID, appID); err != nil {
			if appErr, ok := db.AsAppError(err); ok && appErr.Code == "CONCURRENCY_CONFLICT" {
				continue
			}
			pending = append(pending, appID)
		}
	}

	return &BulkAgendaResult{
		Succeeded:         succeeded,
		Skipped:           skipped,
		SchedulingPending: pending,
	}, nil
}

// RemoveAgendaItem removes an item from an open meeting's agenda and returns the case if it has no other sitting.
func (h *Handler) RemoveAgendaItem(ctx context.Context, meetingID, itemID string) (int, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return 0, err
	}
	if err := requirePerm(tc, permissions.PermMeetingAgendaManage); err != nil {
		return 0, err
	}
	if !db.IsUUID(itemID) {
		return 0, db.ErrForbidden()
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return 0, err
	}
	tx, err := scope.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var itemMeetingID string
	err = tx.QueryRow(ctx,
		`SELECT meeting_id FROM meeting_agenda_items
		 WHERE organisation_id = $1 AND id = $2
		 LIMIT 1`,
		scope.OrgID, itemID,
	).Scan(&itemMeetingID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, db.ErrForbidden()
	}
	if err != nil {
		return 0, err
	}
	if meetingID != "" && itemMeetingID != meetingID {
		return 0, db.ErrForbidden()
	}

	open, err := holdOpenMeeting(ctx, tx, scope.OrgID, itemMeetingID)
	if err != nil {
		return 0, err
	}
	if !open {
		return 0, db.ErrForbidden()
	}

	var appID string
	err = tx.QueryRow(ctx,
		`DELETE FROM meeting_agenda_items
		 WHERE organisation_id = $1 AND id = $2
		 RETURNING application_id`,
		scope.OrgID, itemID,
	).Scan(&appID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, db.ErrForbidden()
	}
	if err != nil {
		return 0, err
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "meeting.agenda_changed",
		ResourceType: "agenda_item",
		ResourceID:   &itemID,
		Result:       audit.ResultSuccess,
	}); err != nil {
		return 0, err
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return h.returnCasesWithoutASitting(ctx, scope, tc, []string{appID}), nil
}

// GetMeetingPack returns the confidential sitting pack (meeting + agenda + evidence list) and audits both grants and denials.
func (h *Handler) GetMeetingPack(ctx context.Context, meetingID string) (*MeetingPack, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if !hasPerm(tc, permissions.PermMeetingPackAccess) {
		resID := meetingID
		_, _ = audit.RecordAudit(ctx, h.Pool, audit.EventInput{
			Action:       "meeting_pack.viewed",
			ResourceType: "meeting_pack",
			ResourceID:   &resID,
			Result:       audit.ResultDenied,
		})
		return nil, db.ErrForbidden()
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	m, err := h.loadMeeting(ctx, scope, meetingID)
	if err != nil {
		return nil, err
	}
	if m == nil {
		return nil, db.ErrForbidden()
	}

	agenda, err := h.loadAgendaEntries(ctx, scope, meetingID)
	if err != nil {
		return nil, err
	}

	byApp := make(map[string][]PackDocument)
	if len(agenda) > 0 {
		appIDs := make([]string, len(agenda))
		for i, a := range agenda {
			appIDs[i] = a.ApplicationID
		}
		rows, err := scope.Query(ctx,
			`SELECT id, application_id, file_name, status, classification
			 FROM evidence
			 WHERE organisation_id = $1 AND application_id = ANY($2::uuid[]) AND deleted_at IS NULL
			 ORDER BY created_at ASC`,
			scope.OrgID, appIDs,
		)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var doc PackDocument
			var appID *string
			if err := rows.Scan(&doc.ID, &appID, &doc.FileName, &doc.Status, &doc.Classification); err != nil {
				rows.Close()
				return nil, err
			}
			if appID != nil {
				byApp[*appID] = append(byApp[*appID], doc)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}

	packAgenda := make([]PackAgendaEntry, len(agenda))
	for i, a := range agenda {
		docs := byApp[a.ApplicationID]
		if docs == nil {
			docs = []PackDocument{}
		}
		packAgenda[i] = PackAgendaEntry{
			AgendaEntry: a,
			Documents:   docs,
		}
	}

	if _, err := audit.RecordAudit(ctx, h.Pool, audit.EventInput{
		Action:       "meeting_pack.viewed",
		ResourceType: "meeting_pack",
		ResourceID:   &meetingID,
		Result:       audit.ResultSuccess,
	}); err != nil {
		return nil, err
	}

	return &MeetingPack{
		Meeting: *m,
		Agenda:  packAgenda,
	}, nil
}

// ListAttendance returns recorded human attendance attestations for a meeting.
func (h *Handler) ListAttendance(ctx context.Context, meetingID string) ([]Attendance, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireAnyPerm(tc, meetingReadPerms...); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	m, err := h.loadMeeting(ctx, scope, meetingID)
	if err != nil {
		return nil, err
	}
	if m == nil {
		return nil, db.ErrForbidden()
	}

	rows, err := scope.Query(ctx,
		`SELECT id, organisation_id, meeting_id, user_id, present, note, attested_by_user_id, created_at, updated_at
		 FROM meeting_attendance
		 WHERE organisation_id = $1 AND meeting_id = $2
		 ORDER BY created_at ASC`,
		scope.OrgID, meetingID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]Attendance, 0)
	for rows.Next() {
		var a Attendance
		if err := rows.Scan(
			&a.ID, &a.OrganisationID, &a.MeetingID, &a.UserID, &a.Present,
			&a.Note, &a.AttestedByUserID, &a.CreatedAt, &a.UpdatedAt,
		); err != nil {
			return nil, err
		}
		if h.Crypto != nil && a.Note != nil {
			opened, err := h.Crypto.OpenOptionalField(ctx, scope.OrgID, "meeting_attendance", "note", a.ID, a.Note)
			if err != nil {
				return nil, err
			}
			a.Note = opened
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// RecordAttendance records that a member was present or absent, sealing any note.
func (h *Handler) RecordAttendance(ctx context.Context, meetingID string, input RecordAttendanceInput) (*Attendance, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	allAllowed := append(append([]string{}, meetingRunPerms...), selfAttendancePerms...)
	if err := requireAnyPerm(tc, allAllowed...); err != nil {
		return nil, err
	}
	if !db.IsUUID(input.UserID) || input.Present == nil {
		return nil, db.ErrValidation("Invalid request")
	}
	managing := hasAnyPerm(tc, meetingRunPerms...)
	self := input.UserID == tc.UserID && hasAnyPerm(tc, selfAttendancePerms...)
	if !managing && !self {
		return nil, db.ErrForbidden()
	}

	var note *string
	if input.Note != nil {
		s := strings.TrimSpace(*input.Note)
		if len(s) > 2000 {
			return nil, db.ErrValidation("Invalid request")
		}
		if s != "" {
			note = &s
		}
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	m, err := h.loadMeeting(ctx, scope, meetingID)
	if err != nil {
		return nil, err
	}
	if m == nil || m.Status == "cancelled" {
		return nil, db.ErrForbidden()
	}

	var memberUserID string
	err = scope.QueryRow(ctx,
		`SELECT user_id FROM memberships
		 WHERE organisation_id = $1 AND user_id = $2 AND status = 'active'
		 LIMIT 1`,
		scope.OrgID, input.UserID,
	).Scan(&memberUserID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrForbidden()
	}
	if err != nil {
		return nil, err
	}

	candidateID := db.NewUUIDv7()
	candidateNote := note
	if h.Crypto != nil && note != nil {
		candidateNote, err = h.Crypto.SealOptionalField(ctx, scope.OrgID, "meeting_attendance", "note", candidateID, note)
		if err != nil {
			return nil, err
		}
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var saved Attendance
	err = tx.QueryRow(ctx,
		`INSERT INTO meeting_attendance (id, organisation_id, meeting_id, user_id, present, note, attested_by_user_id)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)
		 ON CONFLICT (meeting_id, user_id) DO NOTHING
		 RETURNING id, organisation_id, meeting_id, user_id, present, note, attested_by_user_id, created_at, updated_at`,
		candidateID, scope.OrgID, meetingID, input.UserID, *input.Present, candidateNote, tc.UserID,
	).Scan(&saved.ID, &saved.OrganisationID, &saved.MeetingID, &saved.UserID,
		&saved.Present, &saved.Note, &saved.AttestedByUserID, &saved.CreatedAt, &saved.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		var existingID string
		if err := tx.QueryRow(ctx,
			`SELECT id FROM meeting_attendance
			 WHERE organisation_id = $1 AND meeting_id = $2 AND user_id = $3
			 LIMIT 1`,
			scope.OrgID, meetingID, input.UserID,
		).Scan(&existingID); err != nil {
			return nil, err
		}
		sealedNote := note
		if h.Crypto != nil && note != nil {
			sealedNote, err = h.Crypto.SealOptionalField(ctx, scope.OrgID, "meeting_attendance", "note", existingID, note)
			if err != nil {
				return nil, err
			}
		}
		err = tx.QueryRow(ctx,
			`UPDATE meeting_attendance
			 SET present = $1, note = $2, attested_by_user_id = $3, updated_at = now()
			 WHERE organisation_id = $4 AND id = $5
			 RETURNING id, organisation_id, meeting_id, user_id, present, note, attested_by_user_id, created_at, updated_at`,
			*input.Present, sealedNote, tc.UserID, scope.OrgID, existingID,
		).Scan(&saved.ID, &saved.OrganisationID, &saved.MeetingID, &saved.UserID,
			&saved.Present, &saved.Note, &saved.AttestedByUserID, &saved.CreatedAt, &saved.UpdatedAt)
		if err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "meeting.attendance_recorded",
		ResourceType: "meeting",
		ResourceID:   &meetingID,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data:  map[string]any{"userId": input.UserID, "present": *input.Present},
			Allow: []string{"userId", "present"},
		},
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	saved.Note = note
	return &saved, nil
}

// AttestQuorum records a human's quorum attestation, sealing quorum_note at rest.
func (h *Handler) AttestQuorum(ctx context.Context, meetingID string, input AttestQuorumInput) (*Meeting, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireAnyPerm(tc, meetingRunPerms...); err != nil {
		return nil, err
	}
	if input.Present == nil {
		return nil, db.ErrValidation("Invalid request")
	}
	var note *string
	if input.Note != nil {
		s := strings.TrimSpace(*input.Note)
		if len(s) > 2000 {
			return nil, db.ErrValidation("Invalid request")
		}
		if s != "" {
			note = &s
		}
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	m, err := h.loadMeeting(ctx, scope, meetingID)
	if err != nil {
		return nil, err
	}
	if m == nil || m.Status == "cancelled" {
		return nil, db.ErrForbidden()
	}

	sealedNote := note
	if h.Crypto != nil && note != nil {
		sealedNote, err = h.Crypto.SealOptionalField(ctx, scope.OrgID, "meetings", "quorum_note", meetingID, note)
		if err != nil {
			return nil, err
		}
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	args := []any{*input.Present, sealedNote, tc.UserID, scope.OrgID, meetingID}
	whereExtra := ""
	if input.HasSeenAt {
		if input.SeenRecordedAt == nil {
			whereExtra = " AND quorum_attested_at IS NULL"
		} else {
			whereExtra = " AND quorum_attested_at = $6"
			args = append(args, input.SeenRecordedAt.UTC())
		}
	}

	saved, err := scanMeeting(tx.QueryRow(ctx,
		`UPDATE meetings
		 SET quorum_present = $1, quorum_note = $2, quorum_attested_by_user_id = $3,
		     quorum_attested_at = now(), version = clock_timestamp(), updated_at = now()
		 WHERE organisation_id = $4 AND id = $5 AND deleted_at IS NULL AND status <> 'cancelled'`+whereExtra+`
		 RETURNING `+meetingSelectCols,
		args...,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrConcurrencyConflict("Someone else recorded quorum after you opened this meeting.")
	}
	if err != nil {
		return nil, err
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "meeting.quorum_attested",
		ResourceType: "meeting",
		ResourceID:   &meetingID,
		Result:       audit.ResultSuccess,
		After:        &audit.MetaInput{Data: map[string]any{"present": *input.Present}, Allow: []string{"present"}},
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	if err := h.openMeeting(ctx, scope.OrgID, &saved); err != nil {
		return nil, err
	}
	return &saved, nil
}

// RecordMinutes stores human-written minutes, sealing them under the tenant key.
func (h *Handler) RecordMinutes(ctx context.Context, meetingID string, input RecordMinutesInput) (*Meeting, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireAnyPerm(tc, meetingRunPerms...); err != nil {
		return nil, err
	}
	text := strings.TrimSpace(input.Minutes)
	if text == "" || len(text) > 20000 {
		return nil, db.ErrValidation("Invalid request")
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	m, err := h.loadMeeting(ctx, scope, meetingID)
	if err != nil {
		return nil, err
	}
	if m == nil || m.Status == "cancelled" {
		return nil, db.ErrForbidden()
	}

	sealedMinutes := text
	if h.Crypto != nil {
		sealedMinutes, err = h.Crypto.SealField(ctx, scope.OrgID, "meetings", "minutes", meetingID, text)
		if err != nil {
			return nil, err
		}
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	args := []any{sealedMinutes, tc.UserID, scope.OrgID, meetingID}
	whereExtra := ""
	if input.HasSeenAt {
		if input.SeenRecordedAt == nil {
			whereExtra = " AND minutes_recorded_at IS NULL"
		} else {
			whereExtra = " AND minutes_recorded_at = $5"
			args = append(args, input.SeenRecordedAt.UTC())
		}
	}

	saved, err := scanMeeting(tx.QueryRow(ctx,
		`UPDATE meetings
		 SET minutes = $1, minutes_recorded_by_user_id = $2,
		     minutes_recorded_at = now(), version = clock_timestamp(), updated_at = now()
		 WHERE organisation_id = $3 AND id = $4 AND deleted_at IS NULL AND status <> 'cancelled'`+whereExtra+`
		 RETURNING `+meetingSelectCols,
		args...,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrConcurrencyConflict("Someone else saved minutes after you opened this meeting.")
	}
	if err != nil {
		return nil, err
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "meeting.minutes_recorded",
		ResourceType: "meeting",
		ResourceID:   &meetingID,
		Result:       audit.ResultSuccess,
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	if err := h.openMeeting(ctx, scope.OrgID, &saved); err != nil {
		return nil, err
	}
	return &saved, nil
}

// ListMeetingConflicts returns conflicts relevant to the agenda items on meetingID.
func (h *Handler) ListMeetingConflicts(ctx context.Context, meetingID string) ([]ConflictDeclaration, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireAnyPerm(tc, meetingReadPerms...); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	m, err := h.loadMeeting(ctx, scope, meetingID)
	if err != nil {
		return nil, err
	}
	if m == nil {
		return nil, db.ErrForbidden()
	}

	agenda, err := h.loadAgendaEntries(ctx, scope, meetingID)
	if err != nil {
		return nil, err
	}

	var rows pgx.Rows
	if len(agenda) > 0 {
		appIDs := make([]string, len(agenda))
		for i, a := range agenda {
			appIDs[i] = a.ApplicationID
		}
		rows, err = scope.Query(ctx,
			`SELECT id, organisation_id, application_id, meeting_id, declared_by_user_id,
			        status, reason, cleared_by_user_id, cleared_at, created_at, updated_at
			 FROM conflict_declarations
			 WHERE organisation_id = $1 AND application_id = ANY($2::uuid[])
			 ORDER BY created_at DESC`,
			scope.OrgID, appIDs,
		)
	} else {
		rows, err = scope.Query(ctx,
			`SELECT id, organisation_id, application_id, meeting_id, declared_by_user_id,
			        status, reason, cleared_by_user_id, cleared_at, created_at, updated_at
			 FROM conflict_declarations
			 WHERE organisation_id = $1 AND meeting_id = $2
			 ORDER BY created_at DESC`,
			scope.OrgID, meetingID,
		)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]ConflictDeclaration, 0)
	for rows.Next() {
		var c ConflictDeclaration
		if err := rows.Scan(
			&c.ID, &c.OrganisationID, &c.ApplicationID, &c.MeetingID,
			&c.DeclaredByUserID, &c.Status, &c.Reason, &c.ClearedByUserID,
			&c.ClearedAt, &c.CreatedAt, &c.UpdatedAt,
		); err != nil {
			return nil, err
		}
		if h.Crypto != nil && c.Reason != nil {
			opened, err := h.Crypto.OpenOptionalField(ctx, scope.OrgID, "conflict_declarations", "reason", c.ID, c.Reason)
			if err != nil {
				return nil, err
			}
			c.Reason = opened
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// DeclareConflict records a declared conflict of interest, sealing reason under the tenant key.
func (h *Handler) DeclareConflict(ctx context.Context, input DeclareConflictInput) (*ConflictDeclaration, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermConflictDeclare); err != nil {
		return nil, err
	}
	if !db.IsUUID(input.ApplicationID) {
		return nil, db.ErrValidation("Invalid request")
	}
	if input.MeetingID != nil && *input.MeetingID != "" && !db.IsUUID(*input.MeetingID) {
		return nil, db.ErrValidation("Invalid request")
	}
	var reason *string
	if input.Reason != nil {
		s := strings.TrimSpace(*input.Reason)
		if len(s) > 2000 {
			return nil, db.ErrValidation("Invalid request")
		}
		if s != "" {
			reason = &s
		}
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	var appID string
	err = scope.QueryRow(ctx,
		`SELECT id FROM applications
		 WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
		 LIMIT 1`,
		scope.OrgID, input.ApplicationID,
	).Scan(&appID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrForbidden()
	}
	if err != nil {
		return nil, err
	}

	if input.MeetingID != nil && *input.MeetingID != "" {
		m, err := h.loadMeeting(ctx, scope, *input.MeetingID)
		if err != nil {
			return nil, err
		}
		if m == nil {
			return nil, db.ErrForbidden()
		}
	}

	id := db.NewUUIDv7()
	sealedReason := reason
	if h.Crypto != nil && reason != nil {
		sealedReason, err = h.Crypto.SealOptionalField(ctx, scope.OrgID, "conflict_declarations", "reason", id, reason)
		if err != nil {
			return nil, err
		}
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var c ConflictDeclaration
	err = tx.QueryRow(ctx,
		`INSERT INTO conflict_declarations (
			id, organisation_id, application_id, meeting_id, declared_by_user_id, reason, status
		) VALUES ($1, $2, $3, $4, $5, $6, 'declared')
		RETURNING id, organisation_id, application_id, meeting_id, declared_by_user_id,
		          status, reason, cleared_by_user_id, cleared_at, created_at, updated_at`,
		id, scope.OrgID, input.ApplicationID, input.MeetingID, tc.UserID, sealedReason,
	).Scan(&c.ID, &c.OrganisationID, &c.ApplicationID, &c.MeetingID,
		&c.DeclaredByUserID, &c.Status, &c.Reason, &c.ClearedByUserID,
		&c.ClearedAt, &c.CreatedAt, &c.UpdatedAt)
	if err != nil {
		return nil, err
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "conflict.declared",
		ResourceType: "conflict",
		ResourceID:   &c.ID,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data:  map[string]any{"applicationId": input.ApplicationID},
			Allow: []string{"applicationId"},
		},
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	c.Reason = reason
	return &c, nil
}

// ClearConflict clears a declared conflict. Enforces meeting:agenda-manage AND
// AssertDifferentActor(tc.UserID, declaredByUserID) so nobody can clear their own conflict.
func (h *Handler) ClearConflict(ctx context.Context, conflictID string) (*ConflictDeclaration, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermMeetingAgendaManage); err != nil {
		return nil, err
	}
	if !db.IsUUID(conflictID) {
		return nil, db.ErrForbidden()
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var existing ConflictDeclaration
	err = tx.QueryRow(ctx,
		`SELECT id, organisation_id, application_id, meeting_id, declared_by_user_id,
		        status, reason, cleared_by_user_id, cleared_at, created_at, updated_at
		 FROM conflict_declarations
		 WHERE organisation_id = $1 AND id = $2
		 FOR UPDATE`,
		scope.OrgID, conflictID,
	).Scan(&existing.ID, &existing.OrganisationID, &existing.ApplicationID, &existing.MeetingID,
		&existing.DeclaredByUserID, &existing.Status, &existing.Reason, &existing.ClearedByUserID,
		&existing.ClearedAt, &existing.CreatedAt, &existing.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrForbidden()
	}
	if err != nil {
		return nil, err
	}

	// Two-person control: nobody may clear their own conflict of interest.
	if err := permissions.AssertDifferentActor(tc.UserID, existing.DeclaredByUserID); err != nil {
		return nil, db.ErrForbidden()
	}

	result := existing
	if existing.Status != "cleared" {
		err = tx.QueryRow(ctx,
			`UPDATE conflict_declarations
			 SET status = 'cleared', cleared_by_user_id = $1, cleared_at = now(), updated_at = now()
			 WHERE organisation_id = $2 AND id = $3 AND status <> 'cleared'
			 RETURNING id, organisation_id, application_id, meeting_id, declared_by_user_id,
			           status, reason, cleared_by_user_id, cleared_at, created_at, updated_at`,
			tc.UserID, scope.OrgID, conflictID,
		).Scan(&result.ID, &result.OrganisationID, &result.ApplicationID, &result.MeetingID,
			&result.DeclaredByUserID, &result.Status, &result.Reason, &result.ClearedByUserID,
			&result.ClearedAt, &result.CreatedAt, &result.UpdatedAt)
		if err != nil {
			return nil, err
		}

		if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
			Action:       "conflict.cleared",
			ResourceType: "conflict",
			ResourceID:   &conflictID,
			Result:       audit.ResultSuccess,
		}); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	if h.Crypto != nil && result.Reason != nil {
		opened, err := h.Crypto.OpenOptionalField(ctx, scope.OrgID, "conflict_declarations", "reason", result.ID, result.Reason)
		if err != nil {
			return nil, err
		}
		result.Reason = opened
	}
	return &result, nil
}

// ExportMeetingsICS serialises the tenant's committee meetings to RFC 5545 .ics.
// Confidential committee fields (`minutes`, `notes`, `quorum_note`, agenda items,
// and packs) are NEVER queried or emitted in the exported calendar feed.
func (h *Handler) ExportMeetingsICS(ctx context.Context, now time.Time) (string, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return "", err
	}
	if err := requireAnyPerm(tc, meetingReadPerms...); err != nil {
		return "", err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return "", err
	}
	rows, err := scope.Query(ctx,
		`SELECT id, title, scheduled_start, scheduled_end, location, status
		 FROM meetings
		 WHERE organisation_id = $1 AND deleted_at IS NULL
		 ORDER BY scheduled_start ASC`,
		scope.OrgID,
	)
	if err != nil {
		return "", err
	}
	defer rows.Close()

	events := make([]ics.ICSEvent, 0)
	for rows.Next() {
		var (
			id, title, meetingStatus string
			start                    time.Time
			end                      *time.Time
			location                 *string
		)
		if err := rows.Scan(&id, &title, &start, &end, &location, &meetingStatus); err != nil {
			return "", err
		}
		status := ics.StatusConfirmed
		if meetingStatus == "cancelled" {
			status = ics.StatusCancelled
		}
		ev := ics.ICSEvent{
			UID:        id + exportedUIDSuffix,
			Start:      start,
			End:        end,
			Summary:    title,
			Status:     status,
			Categories: []string{"Committee meeting"},
		}
		if location != nil {
			ev.Location = *location
		}
		events = append(events, ev)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	return ics.BuildICSAt("BlakPath Committee Meetings", events, now), nil
}

func exportedMeetingID(uid string) string {
	if !strings.HasSuffix(uid, exportedUIDSuffix) {
		return ""
	}
	id := strings.TrimSuffix(uid, exportedUIDSuffix)
	if !db.IsUUID(id) {
		return ""
	}
	return strings.ToLower(id)
}

func importedTitle(ev ics.ParsedICSEvent) string {
	if strings.TrimSpace(ev.Summary) != "" {
		return ev.Summary
	}
	return "Imported meeting"
}

func meetingDedupeKey(title string, start time.Time, location *string) string {
	var locVal any
	if location != nil && *location != "" {
		locVal = *location
	}
	b, _ := json.Marshal([]any{title, start.UTC().UnixMilli(), locVal})
	return string(b)
}

// ImportMeetingsICS parses an RFC 5545 .ics payload and inserts deduplicated meetings.
func (h *Handler) ImportMeetingsICS(ctx context.Context, rawICS string) (*MeetingImportResult, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermMeetingCreate); err != nil {
		return nil, err
	}

	parsed := ics.ParseICS(rawICS, DefaultEventTimezone)
	going := make([]ics.ParsedICSEvent, 0, len(parsed.Events))
	for _, ev := range parsed.Events {
		if ev.Status != ics.StatusCancelled {
			going = append(going, ev)
		}
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	lockName := "meeting-import:" + scope.OrgID
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, lockName); err != nil {
		return nil, err
	}

	fresh, err := filterKnownMeetings(ctx, tx, scope.OrgID, going)
	if err != nil {
		return nil, err
	}

	repeating := 0
	for _, ev := range fresh {
		if ev.Repeating || ev.RRule != "" {
			repeating++
		}
		id := db.NewUUIDv7()
		title := importedTitle(ev)
		var loc, notes *string
		if ev.Location != "" {
			s := ev.Location
			loc = &s
		}
		if ev.Description != "" {
			s := ev.Description
			notes = &s
		}
		var insertedID string
		err := tx.QueryRow(ctx,
			`INSERT INTO meetings (
				id, organisation_id, title, scheduled_start, scheduled_end,
				location, notes, created_by_user_id, status
			) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'scheduled')
			RETURNING id`,
			id, scope.OrgID, title, ev.Start.UTC(), ev.End, loc, notes, tc.UserID,
		).Scan(&insertedID)
		if err != nil {
			return nil, err
		}
		reason := "meeting.imported"
		if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
			Action:       "meeting.created",
			ResourceType: "meeting",
			ResourceID:   &insertedID,
			Result:       audit.ResultSuccess,
			Reason:       &reason,
			After:        &audit.MetaInput{Data: map[string]any{"title": title}, Allow: []string{"title"}},
		}); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return &MeetingImportResult{
		Created:     len(fresh),
		AlreadyHere: len(going) - len(fresh),
		Cancelled:   len(parsed.Events) - len(going),
		Unreadable:  parsed.Unreadable,
		Repeating:   repeating,
	}, nil
}

func filterKnownMeetings(ctx context.Context, tx pgx.Tx, orgID string, events []ics.ParsedICSEvent) ([]ics.ParsedICSEvent, error) {
	if len(events) == 0 {
		return nil, nil
	}
	var ids []string
	earliest := events[0].Start
	latest := events[0].Start
	for _, ev := range events {
		if id := exportedMeetingID(ev.UID); id != "" {
			ids = append(ids, id)
		}
		if ev.Start.Before(earliest) {
			earliest = ev.Start
		}
		if ev.Start.After(latest) {
			latest = ev.Start
		}
	}

	var rows pgx.Rows
	var err error
	if len(ids) > 0 {
		rows, err = tx.Query(ctx,
			`SELECT id, title, scheduled_start, location
			 FROM meetings
			 WHERE organisation_id = $1 AND deleted_at IS NULL
			   AND ((scheduled_start >= $2 AND scheduled_start <= $3) OR id = ANY($4::uuid[]))`,
			orgID, earliest.UTC(), latest.UTC(), ids,
		)
	} else {
		rows, err = tx.Query(ctx,
			`SELECT id, title, scheduled_start, location
			 FROM meetings
			 WHERE organisation_id = $1 AND deleted_at IS NULL
			   AND scheduled_start >= $2 AND scheduled_start <= $3`,
			orgID, earliest.UTC(), latest.UTC(),
		)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	knownIDs := make(map[string]bool)
	seenKeys := make(map[string]bool)
	for rows.Next() {
		var id, title string
		var start time.Time
		var loc *string
		if err := rows.Scan(&id, &title, &start, &loc); err != nil {
			return nil, err
		}
		knownIDs[strings.ToLower(id)] = true
		seenKeys[meetingDedupeKey(title, start, loc)] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	fresh := make([]ics.ParsedICSEvent, 0, len(events))
	for _, ev := range events {
		if id := exportedMeetingID(ev.UID); id != "" && knownIDs[id] {
			continue
		}
		var loc *string
		if ev.Location != "" {
			s := ev.Location
			loc = &s
		}
		key := meetingDedupeKey(importedTitle(ev), ev.Start, loc)
		if seenKeys[key] {
			continue
		}
		seenKeys[key] = true
		fresh = append(fresh, ev)
	}
	return fresh, nil
}
