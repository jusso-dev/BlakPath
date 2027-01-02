package meetings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/email"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
)

const (
	maxAttendeesPerEvent = 100
	maxRemindersPerEvent = 50
	maxConflictsReported = 50

	// MaxReminderMinutesBefore is the maximum reminder lead time (7 days).
	MaxReminderMinutesBefore = 10080
	// MaxReminderLeadTime is the full 7-day lookahead window for reminder sweeps.
	MaxReminderLeadTime = MaxReminderMinutesBefore * time.Minute
)

var calendarReadPerms = []string{
	string(permissions.PermCalendarReadAny),
	string(permissions.PermMeetingPackAccess),
}

// CreateCalendarEventInput is the request payload for POST /api/calendar/events.
type CreateCalendarEventInput struct {
	Title       string     `json:"title"`
	Description *string    `json:"description"`
	Location    *string    `json:"location"`
	Resource    *string    `json:"resource"`
	StartAt     *time.Time `json:"startAt"`
	EndAt       *time.Time `json:"endAt"`
	AllDay      *bool      `json:"allDay"`
	RRule       *string    `json:"rrule"`
	Timezone    *string    `json:"timezone"`
	MeetingID   *string    `json:"meetingId"`
	ExDate      *string    `json:"exdate"`
	Force       *bool      `json:"force"`
}

// UpdateCalendarEventExpected holds optional optimistic-concurrency baselines.
type UpdateCalendarEventExpected struct {
	Title       *string
	HasTitle    bool
	Description *string
	HasDesc     bool
	Location    *string
	HasLoc      bool
	Resource    *string
	HasResource bool
	StartAt     *time.Time
	HasStart    bool
	EndAt       *time.Time
	HasEnd      bool
	AllDay      *bool
	HasAllDay   bool
	RRule       *string
	HasRRule    bool
	Status      *string
	HasStatus   bool
}

// UpdateCalendarEventInput is the request payload for PATCH /api/calendar/events/{id}.
type UpdateCalendarEventInput struct {
	Title       *string
	HasTitle    bool
	Description *string
	HasDesc     bool
	Location    *string
	HasLoc      bool
	Resource    *string
	HasResource bool
	StartAt     *time.Time
	HasStart    bool
	EndAt       *time.Time
	HasEnd      bool
	AllDay      *bool
	HasAllDay   bool
	RRule       *string
	HasRRule    bool
	ExDate      *string
	HasExDate   bool
	Status      *string
	HasStatus   bool
	Force       bool
	Expected    UpdateCalendarEventExpected
}

// AddAttendeeInput is the request payload for POST /api/calendar/events/{id}/attendees.
type AddAttendeeInput struct {
	UserID      *string `json:"userId"`
	Email       *string `json:"email"`
	DisplayName *string `json:"displayName"`
}

// AddReminderInput is the request payload for POST /api/calendar/events/{id}/reminders.
type AddReminderInput struct {
	MinutesBefore *int    `json:"minutesBefore"`
	Channel       *string `json:"channel"`
}

const calEventCols = `
	id, organisation_id, title, description, location, resource,
	start_at, end_at, all_day, rrule, exdate, timezone, status,
	meeting_id, created_by_user_id, created_at, updated_at, deleted_at`

func scanCalendarEvent(row pgx.Row) (CalendarEvent, error) {
	var e CalendarEvent
	err := row.Scan(
		&e.ID, &e.OrganisationID, &e.Title, &e.Description, &e.Location, &e.Resource,
		&e.StartAt, &e.EndAt, &e.AllDay, &e.RRule, &e.ExDate, &e.Timezone, &e.Status,
		&e.MeetingID, &e.CreatedByUserID, &e.CreatedAt, &e.UpdatedAt, &e.DeletedAt,
	)
	return e, err
}

func (h *Handler) loadCalendarEvent(ctx context.Context, scope *db.TenantScope, id string) (*CalendarEvent, error) {
	if !db.IsUUID(id) {
		return nil, nil
	}
	e, err := scanCalendarEvent(scope.QueryRow(ctx,
		`SELECT `+calEventCols+`
		 FROM calendar_events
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
	if err := scope.AssertOwned(e.OrganisationID); err != nil {
		return nil, err
	}
	return &e, nil
}

func (h *Handler) resourceHardBlock(ctx context.Context, orgID string) (bool, error) {
	rows, err := h.Pool.Query(ctx,
		`SELECT organisation_id, enabled FROM feature_flags
		 WHERE key = 'calendar-resource-hard-block'
		   AND (organisation_id = $1 OR organisation_id IS NULL)`,
		orgID,
	)
	if err != nil {
		return false, err
	}
	defer rows.Close()

	var (
		hasOrg      bool
		orgEnabled  bool
		hasPlat     bool
		platEnabled bool
	)
	for rows.Next() {
		var oid *string
		var enabled bool
		if err := rows.Scan(&oid, &enabled); err != nil {
			return false, err
		}
		if oid != nil && *oid == orgID {
			hasOrg = true
			orgEnabled = enabled
		} else if oid == nil {
			hasPlat = true
			platEnabled = enabled
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	if hasOrg {
		return orgEnabled, nil
	}
	if hasPlat {
		return platEnabled, nil
	}
	return false, nil
}

func lockCalendarResource(ctx context.Context, tx pgx.Tx, orgID string, b Booking) error {
	if !b.holdsResource() {
		return nil
	}
	name := fmt.Sprintf("calendar-resource:%s:%s", orgID, *b.Resource)
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, name)
	return err
}

func findResourceConflicts(ctx context.Context, tx pgx.Tx, orgID string, b Booking, ignoreID string) ([]CalendarEvent, error) {
	if !b.holdsResource() {
		return []CalendarEvent{}, nil
	}
	times := BookedTimes(b, nil)
	if len(times) == 0 {
		return []CalendarEvent{}, nil
	}
	first := times[0]
	last := times[len(times)-1]

	upperBound := time.UnixMilli(last.End + BookingMarginMs).UTC()
	lowerBound := time.UnixMilli(first.Start - BookingMarginMs).UTC()

	var rows pgx.Rows
	var err error
	if ignoreID != "" {
		rows, err = tx.Query(ctx,
			`SELECT `+calEventCols+`
			 FROM calendar_events
			 WHERE organisation_id = $1
			   AND resource = $2
			   AND status = 'scheduled'
			   AND deleted_at IS NULL
			   AND id <> $3
			   AND start_at < $4
			   AND (rrule IS NOT NULL OR COALESCE(end_at, start_at) > $5)
			 ORDER BY start_at ASC`,
			orgID, *b.Resource, ignoreID, upperBound, lowerBound,
		)
	} else {
		rows, err = tx.Query(ctx,
			`SELECT `+calEventCols+`
			 FROM calendar_events
			 WHERE organisation_id = $1
			   AND resource = $2
			   AND status = 'scheduled'
			   AND deleted_at IS NULL
			   AND start_at < $3
			   AND (rrule IS NOT NULL OR COALESCE(end_at, start_at) > $4)
			 ORDER BY start_at ASC`,
			orgID, *b.Resource, upperBound, lowerBound,
		)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	conflicts := make([]CalendarEvent, 0)
	for rows.Next() {
		ev, err := scanCalendarEvent(rows)
		if err != nil {
			return nil, err
		}
		other := Booking{
			Resource: ev.Resource,
			StartAt:  ev.StartAt,
			EndAt:    ev.EndAt,
			AllDay:   ev.AllDay,
			RRule:    ev.RRule,
			ExDate:   ev.ExDate,
			Timezone: ev.Timezone,
			Status:   ev.Status,
		}
		if IsOverBefore(other, first.Start) {
			continue
		}
		endCap := last.End
		if AnyOverlap(times, BookedTimes(other, &endCap)) {
			conflicts = append(conflicts, ev)
			if len(conflicts) >= maxConflictsReported {
				break
			}
		}
	}
	return conflicts, rows.Err()
}

func checkHardBlock(conflicts []CalendarEvent, force, hardBlock bool) error {
	if len(conflicts) == 0 || !hardBlock || force {
		return nil
	}
	rc := make([]db.ResourceConflict, len(conflicts))
	for i, c := range conflicts {
		rc[i] = db.ResourceConflict{
			ID:      c.ID,
			Title:   c.Title,
			StartAt: c.StartAt,
		}
	}
	return db.ErrResourceConflict(rc)
}

func trimOptStr(p *string, maxLen int) (*string, error) {
	if p == nil {
		return nil, nil
	}
	s := strings.TrimSpace(*p)
	if len(s) > maxLen {
		return nil, db.ErrValidation("Invalid request")
	}
	if s == "" {
		return nil, nil
	}
	return &s, nil
}

// ListCalendarEvents returns tenant calendar events optionally bounded by [from, to].
func (h *Handler) ListCalendarEvents(ctx context.Context, from, to *time.Time) ([]CalendarEvent, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireAnyPerm(tc, calendarReadPerms...); err != nil {
		return nil, err
	}
	if from != nil && to != nil && to.Before(*from) {
		return nil, db.ErrValidation("Range end must be on or after range start.")
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}

	args := []any{scope.OrgID}
	where := "organisation_id = $1 AND deleted_at IS NULL"
	if from != nil {
		args = append(args, from.UTC())
		where += fmt.Sprintf(" AND start_at >= $%d", len(args))
	}
	if to != nil {
		args = append(args, to.UTC())
		where += fmt.Sprintf(" AND start_at <= $%d", len(args))
	}

	rows, err := scope.Query(ctx,
		`SELECT `+calEventCols+` FROM calendar_events WHERE `+where+` ORDER BY start_at ASC, id ASC`,
		args...,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]CalendarEvent, 0)
	for rows.Next() {
		ev, err := scanCalendarEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

// CreateCalendarEvent creates a calendar event and detects overlapping resource bookings.
func (h *Handler) CreateCalendarEvent(ctx context.Context, input CreateCalendarEventInput) (*CalendarEventMutationResult, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermCalendarCreate); err != nil {
		return nil, err
	}

	title := strings.TrimSpace(input.Title)
	if title == "" || len(title) > 200 || input.StartAt == nil || input.StartAt.IsZero() {
		return nil, db.ErrValidation("Invalid request")
	}
	if input.EndAt != nil && !input.EndAt.After(*input.StartAt) {
		return nil, db.ErrValidation("Event must end after it starts.")
	}
	desc, err := trimOptStr(input.Description, 5000)
	if err != nil {
		return nil, err
	}
	loc, err := trimOptStr(input.Location, 300)
	if err != nil {
		return nil, err
	}
	res, err := trimOptStr(input.Resource, 200)
	if err != nil {
		return nil, err
	}
	rrule, err := trimOptStr(input.RRule, 300)
	if err != nil {
		return nil, err
	}
	if rrule != nil && !IsValidRRule(*rrule) {
		return nil, db.ErrValidation("Recurrence must be FREQ=DAILY|WEEKLY with COUNT or UNTIL.")
	}
	exdate, err := trimOptStr(input.ExDate, 2000)
	if err != nil {
		return nil, err
	}
	if exdate != nil && !IsValidExDate(*exdate) {
		return nil, db.ErrValidation("Exceptions must be comma-separated UTC timestamps.")
	}
	tz := DefaultEventTimezone
	if input.Timezone != nil && strings.TrimSpace(*input.Timezone) != "" {
		tz = strings.TrimSpace(*input.Timezone)
		if len(tz) > 100 {
			return nil, db.ErrValidation("Invalid request")
		}
	}
	var meetingID *string
	if input.MeetingID != nil && *input.MeetingID != "" {
		if !db.IsUUID(*input.MeetingID) {
			return nil, db.ErrValidation("Invalid request")
		}
		mID := *input.MeetingID
		meetingID = &mID
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	if meetingID != nil {
		var foundOrg string
		err := scope.QueryRow(ctx,
			`SELECT organisation_id FROM meetings WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL LIMIT 1`,
			scope.OrgID, *meetingID,
		).Scan(&foundOrg)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, db.ErrForbidden()
		}
		if err != nil {
			return nil, err
		}
	}

	allDay := input.AllDay != nil && *input.AllDay
	force := input.Force != nil && *input.Force
	booking := Booking{
		Resource: res,
		StartAt:  input.StartAt.UTC(),
		EndAt:    input.EndAt,
		AllDay:   allDay,
		RRule:    rrule,
		ExDate:   exdate,
		Timezone: tz,
		Status:   "scheduled",
	}

	hardBlock, err := h.resourceHardBlock(ctx, scope.OrgID)
	if err != nil {
		return nil, err
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockCalendarResource(ctx, tx, scope.OrgID, booking); err != nil {
		return nil, err
	}
	conflicts, err := findResourceConflicts(ctx, tx, scope.OrgID, booking, "")
	if err != nil {
		return nil, err
	}
	if err := checkHardBlock(conflicts, force, hardBlock); err != nil {
		return nil, err
	}

	id := db.NewUUIDv7()
	created, err := scanCalendarEvent(tx.QueryRow(ctx,
		`INSERT INTO calendar_events (
			id, organisation_id, title, description, location, resource,
			start_at, end_at, all_day, rrule, exdate, timezone, status,
			meeting_id, created_by_user_id
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, 'scheduled', $13, $14)
		RETURNING `+calEventCols,
		id, scope.OrgID, title, desc, loc, res,
		booking.StartAt, booking.EndAt, allDay, rrule, exdate, tz,
		meetingID, tc.UserID,
	))
	if err != nil {
		return nil, err
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "calendar.created",
		ResourceType: "calendar_event",
		ResourceID:   &created.ID,
		Result:       audit.ResultSuccess,
		After:        &audit.MetaInput{Data: map[string]any{"title": created.Title}, Allow: []string{"title"}},
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	h.notifyOutlookSync(ctx, scope.OrgID, "calendar_event", created.ID, false)
	return &CalendarEventMutationResult{Event: created, Conflicts: conflicts}, nil
}

// GetCalendarEventDetails returns a calendar event with its attendees and reminders.
func (h *Handler) GetCalendarEventDetails(ctx context.Context, eventID string) (*CalendarEventDetails, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireAnyPerm(tc, calendarReadPerms...); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	ev, err := h.loadCalendarEvent(ctx, scope, eventID)
	if err != nil {
		return nil, err
	}
	if ev == nil {
		return nil, db.ErrForbidden()
	}

	attRows, err := scope.Query(ctx,
		`SELECT id, organisation_id, event_id, user_id, email, display_name, response_status, created_at, updated_at
		 FROM calendar_event_attendees
		 WHERE organisation_id = $1 AND event_id = $2
		 ORDER BY created_at ASC
		 LIMIT $3`,
		scope.OrgID, eventID, maxAttendeesPerEvent,
	)
	if err != nil {
		return nil, err
	}
	attendees := make([]CalendarAttendee, 0)
	for attRows.Next() {
		var a CalendarAttendee
		if err := attRows.Scan(&a.ID, &a.OrganisationID, &a.EventID, &a.UserID, &a.Email,
			&a.DisplayName, &a.ResponseStatus, &a.CreatedAt, &a.UpdatedAt); err != nil {
			attRows.Close()
			return nil, err
		}
		attendees = append(attendees, a)
	}
	attRows.Close()
	if err := attRows.Err(); err != nil {
		return nil, err
	}

	remRows, err := scope.Query(ctx,
		`SELECT id, organisation_id, event_id, minutes_before, channel, sent_at, created_at, updated_at
		 FROM calendar_event_reminders
		 WHERE organisation_id = $1 AND event_id = $2
		 ORDER BY minutes_before ASC, created_at ASC
		 LIMIT $3`,
		scope.OrgID, eventID, maxRemindersPerEvent,
	)
	if err != nil {
		return nil, err
	}
	reminders := make([]CalendarReminder, 0)
	for remRows.Next() {
		var r CalendarReminder
		if err := remRows.Scan(&r.ID, &r.OrganisationID, &r.EventID, &r.MinutesBefore,
			&r.Channel, &r.SentAt, &r.CreatedAt, &r.UpdatedAt); err != nil {
			remRows.Close()
			return nil, err
		}
		reminders = append(reminders, r)
	}
	remRows.Close()
	if err := remRows.Err(); err != nil {
		return nil, err
	}

	return &CalendarEventDetails{
		Event:     *ev,
		Attendees: attendees,
		Reminders: reminders,
	}, nil
}

func sameBooking(a, b Booking) bool {
	k := func(x Booking) string {
		raw, _ := json.Marshal([]any{x.Resource, x.StartAt.UnixMilli(), x.EndAt, x.AllDay, x.RRule, x.ExDate, x.Timezone, x.Status})
		return string(raw)
	}
	return k(a) == k(b)
}

// UpdateCalendarEvent reschedules or edits an existing calendar event.
func (h *Handler) UpdateCalendarEvent(ctx context.Context, eventID string, input UpdateCalendarEventInput) (*CalendarEventMutationResult, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermCalendarUpdateAny); err != nil {
		return nil, err
	}
	if !db.IsUUID(eventID) {
		return nil, db.ErrForbidden()
	}
	if !input.HasTitle && !input.HasDesc && !input.HasLoc && !input.HasResource &&
		!input.HasStart && !input.HasEnd && !input.HasAllDay && !input.HasRRule &&
		!input.HasExDate && !input.HasStatus {
		return nil, db.ErrValidation("At least one field must change.")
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
	if input.HasDesc {
		d, err := trimOptStr(input.Description, 5000)
		if err != nil {
			return nil, err
		}
		input.Description = d
	}
	if input.HasLoc {
		l, err := trimOptStr(input.Location, 300)
		if err != nil {
			return nil, err
		}
		input.Location = l
	}
	if input.HasResource {
		r, err := trimOptStr(input.Resource, 200)
		if err != nil {
			return nil, err
		}
		input.Resource = r
	}
	if input.HasRRule && input.RRule != nil {
		rr, err := trimOptStr(input.RRule, 300)
		if err != nil {
			return nil, err
		}
		if rr != nil && !IsValidRRule(*rr) {
			return nil, db.ErrValidation("Invalid request")
		}
		input.RRule = rr
	}
	if input.HasExDate && input.ExDate != nil {
		ex, err := trimOptStr(input.ExDate, 2000)
		if err != nil {
			return nil, err
		}
		if ex != nil && !IsValidExDate(*ex) {
			return nil, db.ErrValidation("Invalid request")
		}
		input.ExDate = ex
	}
	if input.HasStatus {
		if input.Status == nil {
			return nil, db.ErrValidation("Invalid request")
		}
		switch *input.Status {
		case "scheduled", "cancelled", "completed":
		default:
			return nil, db.ErrValidation("Invalid request")
		}
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	hardBlock, err := h.resourceHardBlock(ctx, scope.OrgID)
	if err != nil {
		return nil, err
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	existing, err := scanCalendarEvent(tx.QueryRow(ctx,
		`SELECT `+calEventCols+`
		 FROM calendar_events
		 WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
		 FOR UPDATE`,
		scope.OrgID, eventID,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrForbidden()
	}
	if err != nil {
		return nil, err
	}

	// Optimistic concurrency baseline checks.
	exp := input.Expected
	if (exp.HasTitle && (exp.Title == nil || *exp.Title != existing.Title)) ||
		(exp.HasDesc && !sameStrPtr(exp.Description, existing.Description)) ||
		(exp.HasLoc && !sameStrPtr(exp.Location, existing.Location)) ||
		(exp.HasResource && !sameStrPtr(exp.Resource, existing.Resource)) ||
		(exp.HasStart && (exp.StartAt == nil || exp.StartAt.UnixMilli() != existing.StartAt.UnixMilli())) ||
		(exp.HasEnd && !sameTimePtr(exp.EndAt, existing.EndAt)) ||
		(exp.HasAllDay && (exp.AllDay == nil || *exp.AllDay != existing.AllDay)) ||
		(exp.HasRRule && !sameStrPtr(exp.RRule, existing.RRule)) ||
		(exp.HasStatus && (exp.Status == nil || *exp.Status != existing.Status)) {
		return nil, db.ErrConcurrencyConflict("Someone else changed this event after you opened it.")
	}

	nextTitle := existing.Title
	if input.HasTitle && input.Title != nil {
		nextTitle = *input.Title
	}
	nextDesc := existing.Description
	if input.HasDesc {
		nextDesc = input.Description
	}
	nextLoc := existing.Location
	if input.HasLoc {
		nextLoc = input.Location
	}
	nextRes := existing.Resource
	if input.HasResource {
		nextRes = input.Resource
	}
	nextStart := existing.StartAt
	if input.HasStart && input.StartAt != nil {
		nextStart = input.StartAt.UTC()
	}
	nextEnd := existing.EndAt
	if input.HasEnd {
		if input.EndAt != nil {
			u := input.EndAt.UTC()
			nextEnd = &u
		} else {
			nextEnd = nil
		}
	}
	nextAllDay := existing.AllDay
	if input.HasAllDay && input.AllDay != nil {
		nextAllDay = *input.AllDay
	}
	nextRRule := existing.RRule
	if input.HasRRule {
		nextRRule = input.RRule
	}
	nextExDate := existing.ExDate
	if input.HasExDate {
		nextExDate = input.ExDate
	}
	nextStatus := existing.Status
	if input.HasStatus && input.Status != nil {
		nextStatus = *input.Status
	}

	if nextEnd != nil && !nextEnd.After(nextStart) {
		return nil, db.ErrValidation("Event must end after it starts.")
	}

	nextBooking := Booking{
		Resource: nextRes,
		StartAt:  nextStart,
		EndAt:    nextEnd,
		AllDay:   nextAllDay,
		RRule:    nextRRule,
		ExDate:   nextExDate,
		Timezone: existing.Timezone,
		Status:   nextStatus,
	}
	prevBooking := Booking{
		Resource: existing.Resource,
		StartAt:  existing.StartAt,
		EndAt:    existing.EndAt,
		AllDay:   existing.AllDay,
		RRule:    existing.RRule,
		ExDate:   existing.ExDate,
		Timezone: existing.Timezone,
		Status:   existing.Status,
	}

	if err := lockCalendarResource(ctx, tx, scope.OrgID, nextBooking); err != nil {
		return nil, err
	}
	conflicts, err := findResourceConflicts(ctx, tx, scope.OrgID, nextBooking, eventID)
	if err != nil {
		return nil, err
	}
	if !sameBooking(nextBooking, prevBooking) {
		if err := checkHardBlock(conflicts, input.Force, hardBlock); err != nil {
			return nil, err
		}
	}

	saved, err := scanCalendarEvent(tx.QueryRow(ctx,
		`UPDATE calendar_events
		 SET title = $1, description = $2, location = $3, resource = $4,
		     start_at = $5, end_at = $6, all_day = $7, rrule = $8, exdate = $9,
		     status = $10, updated_at = now()
		 WHERE organisation_id = $11 AND id = $12
		 RETURNING `+calEventCols,
		nextTitle, nextDesc, nextLoc, nextRes,
		nextStart, nextEnd, nextAllDay, nextRRule, nextExDate,
		nextStatus, scope.OrgID, eventID,
	))
	if err != nil {
		return nil, err
	}

	if shouldRearmReminders(existing, nextStart, nextAllDay, nextRRule, nextExDate) {
		if _, err := tx.Exec(ctx,
			`UPDATE calendar_event_reminders SET sent_at = NULL, updated_at = now()
			 WHERE organisation_id = $1 AND event_id = $2`,
			scope.OrgID, eventID,
		); err != nil {
			return nil, err
		}
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "calendar.updated",
		ResourceType: "calendar_event",
		ResourceID:   &eventID,
		Result:       audit.ResultSuccess,
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	h.notifyOutlookSync(ctx, scope.OrgID, "calendar_event", saved.ID, false)
	return &CalendarEventMutationResult{Event: saved, Conflicts: conflicts}, nil
}

// DeleteCalendarEvent soft-deletes a calendar event.
func (h *Handler) DeleteCalendarEvent(ctx context.Context, eventID string) error {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return err
	}
	if err := requirePerm(tc, permissions.PermCalendarDeleteAny); err != nil {
		return err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return err
	}
	ev, err := h.loadCalendarEvent(ctx, scope, eventID)
	if err != nil {
		return err
	}
	if ev == nil {
		return db.ErrForbidden()
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx,
		`UPDATE calendar_events SET deleted_at = now(), updated_at = now()
		 WHERE organisation_id = $1 AND id = $2`,
		scope.OrgID, eventID,
	); err != nil {
		return err
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "calendar.deleted",
		ResourceType: "calendar_event",
		ResourceID:   &eventID,
		Result:       audit.ResultSuccess,
	}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	h.notifyOutlookSync(ctx, scope.OrgID, "calendar_event", eventID, true)
	return nil
}

// AddAttendee attaches an internal member or external email guest to an event.
func (h *Handler) AddAttendee(ctx context.Context, eventID string, input AddAttendeeInput) (*CalendarAttendee, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermCalendarUpdateAny); err != nil {
		return nil, err
	}

	var userID *string
	if input.UserID != nil && strings.TrimSpace(*input.UserID) != "" {
		u := strings.TrimSpace(*input.UserID)
		if !db.IsUUID(u) {
			return nil, db.ErrValidation("Invalid request")
		}
		userID = &u
	}
	var emailAddr *string
	if input.Email != nil && strings.TrimSpace(*input.Email) != "" {
		e := strings.TrimSpace(*input.Email)
		if len(e) > 320 {
			return nil, db.ErrValidation("Invalid request")
		}
		if parsed, err := mail.ParseAddress(e); err != nil || parsed.Address != e || !strings.Contains(e, "@") {
			return nil, db.ErrValidation("Invalid request")
		}
		emailAddr = &e
	}
	if userID == nil && emailAddr == nil {
		return nil, db.ErrValidation("Provide an attendee user or email address.")
	}
	displayName, err := trimOptStr(input.DisplayName, 200)
	if err != nil {
		return nil, err
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	ev, err := h.loadCalendarEvent(ctx, scope, eventID)
	if err != nil {
		return nil, err
	}
	if ev == nil {
		return nil, db.ErrForbidden()
	}

	if userID != nil {
		var mID string
		err := scope.QueryRow(ctx,
			`SELECT id FROM memberships
			 WHERE organisation_id = $1 AND user_id = $2 AND status = 'active'
			 LIMIT 1`,
			scope.OrgID, *userID,
		).Scan(&mID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, db.ErrForbidden()
		}
		if err != nil {
			return nil, err
		}
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var lockedID string
	if err := tx.QueryRow(ctx,
		`SELECT id FROM calendar_events WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL FOR UPDATE`,
		scope.OrgID, eventID,
	).Scan(&lockedID); err != nil {
		return nil, db.ErrForbidden()
	}

	var count int
	if err := tx.QueryRow(ctx,
		`SELECT COUNT(*) FROM calendar_event_attendees
		 WHERE organisation_id = $1 AND event_id = $2`,
		scope.OrgID, eventID,
	).Scan(&count); err != nil {
		return nil, err
	}
	if count >= maxAttendeesPerEvent {
		return nil, db.ErrValidation("An event can have at most 100 attendees.")
	}

	var att CalendarAttendee
	id := db.NewUUIDv7()
	err = tx.QueryRow(ctx,
		`INSERT INTO calendar_event_attendees (id, organisation_id, event_id, user_id, email, display_name, response_status)
		 VALUES ($1, $2, $3, $4, $5, $6, 'needs-action')
		 RETURNING id, organisation_id, event_id, user_id, email, display_name, response_status, created_at, updated_at`,
		id, scope.OrgID, eventID, userID, emailAddr, displayName,
	).Scan(&att.ID, &att.OrganisationID, &att.EventID, &att.UserID, &att.Email,
		&att.DisplayName, &att.ResponseStatus, &att.CreatedAt, &att.UpdatedAt)
	if err != nil {
		return nil, err
	}

	reason := "calendar.attendee_added"
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "calendar.updated",
		ResourceType: "calendar_event",
		ResourceID:   &eventID,
		Result:       audit.ResultSuccess,
		Reason:       &reason,
	}); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	h.notifyOutlookSync(ctx, scope.OrgID, "calendar_event", eventID, false)
	return &att, nil
}

// RespondAttendee updates RSVP status on an attendee row (self or calendar:update-any).
func (h *Handler) RespondAttendee(ctx context.Context, attendeeID, responseStatus string) (*CalendarAttendee, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	switch responseStatus {
	case "accepted", "declined", "tentative", "needs-action":
	default:
		return nil, db.ErrValidation("Invalid request")
	}
	if !db.IsUUID(attendeeID) {
		return nil, db.ErrForbidden()
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	var existing CalendarAttendee
	err = scope.QueryRow(ctx,
		`SELECT a.id, a.organisation_id, a.event_id, a.user_id, a.email, a.display_name, a.response_status, a.created_at, a.updated_at
		 FROM calendar_event_attendees a
		 INNER JOIN calendar_events e ON e.id = a.event_id AND e.organisation_id = $1
		 WHERE a.organisation_id = $1 AND a.id = $2 AND e.deleted_at IS NULL
		 LIMIT 1`,
		scope.OrgID, attendeeID,
	).Scan(&existing.ID, &existing.OrganisationID, &existing.EventID, &existing.UserID, &existing.Email,
		&existing.DisplayName, &existing.ResponseStatus, &existing.CreatedAt, &existing.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrForbidden()
	}
	if err != nil {
		return nil, err
	}

	if !hasPerm(tc, permissions.PermCalendarUpdateAny) {
		if err := requireAnyPerm(tc, calendarReadPerms...); err != nil {
			return nil, err
		}
		if existing.UserID == nil || *existing.UserID != tc.UserID {
			return nil, db.ErrForbidden()
		}
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var updated CalendarAttendee
	err = tx.QueryRow(ctx,
		`UPDATE calendar_event_attendees
		 SET response_status = $1, updated_at = now()
		 WHERE organisation_id = $2 AND id = $3
		 RETURNING id, organisation_id, event_id, user_id, email, display_name, response_status, created_at, updated_at`,
		responseStatus, scope.OrgID, attendeeID,
	).Scan(&updated.ID, &updated.OrganisationID, &updated.EventID, &updated.UserID, &updated.Email,
		&updated.DisplayName, &updated.ResponseStatus, &updated.CreatedAt, &updated.UpdatedAt)
	if err != nil {
		return nil, err
	}

	reason, _ := audit.AuditReason("calendar.rsvp", responseStatus)
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "calendar.updated",
		ResourceType: "calendar_event",
		ResourceID:   &existing.EventID,
		Result:       audit.ResultSuccess,
		Reason:       &reason,
	}); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	h.notifyOutlookSync(ctx, scope.OrgID, "calendar_event", existing.EventID, false)
	return &updated, nil
}

// RemoveAttendee deletes an attendee from a calendar event.
func (h *Handler) RemoveAttendee(ctx context.Context, attendeeID string) error {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return err
	}
	if err := requirePerm(tc, permissions.PermCalendarUpdateAny); err != nil {
		return err
	}
	if !db.IsUUID(attendeeID) {
		return db.ErrForbidden()
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return err
	}
	var eventID string
	err = scope.QueryRow(ctx,
		`SELECT a.event_id
		 FROM calendar_event_attendees a
		 INNER JOIN calendar_events e ON e.id = a.event_id AND e.organisation_id = $1
		 WHERE a.organisation_id = $1 AND a.id = $2 AND e.deleted_at IS NULL
		 LIMIT 1`,
		scope.OrgID, attendeeID,
	).Scan(&eventID)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.ErrForbidden()
	}
	if err != nil {
		return err
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx,
		`DELETE FROM calendar_event_attendees WHERE organisation_id = $1 AND id = $2`,
		scope.OrgID, attendeeID,
	); err != nil {
		return err
	}
	reason := "calendar.attendee_removed"
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "calendar.updated",
		ResourceType: "calendar_event",
		ResourceID:   &eventID,
		Result:       audit.ResultSuccess,
		Reason:       &reason,
	}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	h.notifyOutlookSync(ctx, scope.OrgID, "calendar_event", eventID, false)
	return nil
}

// InviteAttendees emails email-only attendees (those with email and no userId).
func (h *Handler) InviteAttendees(ctx context.Context, eventID string) (*InviteAttendeesResult, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermCalendarUpdateAny); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	ev, err := h.loadCalendarEvent(ctx, scope, eventID)
	if err != nil {
		return nil, err
	}
	if ev == nil {
		return nil, db.ErrForbidden()
	}

	rows, err := scope.Query(ctx,
		`SELECT email FROM calendar_event_attendees
		 WHERE organisation_id = $1 AND event_id = $2 AND email IS NOT NULL AND user_id IS NULL
		 LIMIT $3`,
		scope.OrgID, eventID, maxAttendeesPerEvent,
	)
	if err != nil {
		return nil, err
	}
	var guests []string
	for rows.Next() {
		var addr string
		if err := rows.Scan(&addr); err != nil {
			rows.Close()
			return nil, err
		}
		if strings.TrimSpace(addr) != "" {
			guests = append(guests, strings.TrimSpace(addr))
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	subject, body := FormatInvitationEmail(*ev)

	invited := 0
	for _, to := range guests {
		if h.EnqueueEmail != nil {
			msgID, err := h.storeSealedEmailMessage(ctx, scope, to, subject, body)
			if err != nil {
				break
			}
			if err := h.EnqueueEmail(ctx, scope.OrgID, tc.CorrelationID, msgID); err != nil {
				break
			}
			invited++
		} else if h.Mailer != nil {
			if err := h.Mailer.Send(ctx, email.SendInput{To: to, Subject: subject, Text: body}); err != nil {
				break
			}
			invited++
		} else {
			// Store sealed message row when no external mailer/queue is wired.
			if _, err := h.storeSealedEmailMessage(ctx, scope, to, subject, body); err != nil {
				break
			}
			invited++
		}
	}

	reason := "calendar.attendees_invited"
	if _, err := audit.RecordAudit(ctx, h.Pool, audit.EventInput{
		Action:       "calendar.updated",
		ResourceType: "calendar_event",
		ResourceID:   &eventID,
		Result:       audit.ResultSuccess,
		Reason:       &reason,
		After:        &audit.MetaInput{Data: map[string]any{"invited": invited}, Allow: []string{"invited"}},
	}); err != nil {
		return nil, err
	}

	return &InviteAttendeesResult{
		Invited:   invited,
		NotQueued: len(guests) - invited,
	}, nil
}

func (h *Handler) storeSealedEmailMessage(ctx context.Context, scope *db.TenantScope, to, subject, textBody string) (string, error) {
	id := db.NewUUIDv7()
	sealedTo, sealedSub, sealedBody := to, subject, textBody
	if h.Crypto != nil {
		var err error
		if sealedTo, err = h.Crypto.SealField(ctx, scope.OrgID, "correspondence_messages", "recipient", id, to); err != nil {
			return "", err
		}
		if sealedSub, err = h.Crypto.SealField(ctx, scope.OrgID, "correspondence_messages", "subject", id, subject); err != nil {
			return "", err
		}
		if sealedBody, err = h.Crypto.SealField(ctx, scope.OrgID, "correspondence_messages", "text_body", id, textBody); err != nil {
			return "", err
		}
	}
	_, err := scope.Exec(ctx,
		`INSERT INTO correspondence_messages (id, organisation_id, recipient, subject, text_body, html_body, awaiting_delivery)
		 VALUES ($1, $2, $3, $4, $5, NULL, false)`,
		id, scope.OrgID, sealedTo, sealedSub, sealedBody,
	)
	return id, err
}

// AddReminder adds a reminder (0..10080 minutes before, in-app or email) to a calendar event.
func (h *Handler) AddReminder(ctx context.Context, eventID string, input AddReminderInput) (*CalendarReminder, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermCalendarUpdateAny); err != nil {
		return nil, err
	}
	if input.MinutesBefore == nil || *input.MinutesBefore < 0 || *input.MinutesBefore > MaxReminderMinutesBefore {
		return nil, db.ErrValidation("Invalid request")
	}
	channel := "in-app"
	if input.Channel != nil && *input.Channel != "" {
		switch *input.Channel {
		case "in-app", "email":
			channel = *input.Channel
		default:
			return nil, db.ErrValidation("Invalid request")
		}
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	ev, err := h.loadCalendarEvent(ctx, scope, eventID)
	if err != nil {
		return nil, err
	}
	if ev == nil {
		return nil, db.ErrForbidden()
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var lockedID string
	if err := tx.QueryRow(ctx,
		`SELECT id FROM calendar_events WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL FOR UPDATE`,
		scope.OrgID, eventID,
	).Scan(&lockedID); err != nil {
		return nil, db.ErrForbidden()
	}

	var count int
	if err := tx.QueryRow(ctx,
		`SELECT COUNT(*) FROM calendar_event_reminders
		 WHERE organisation_id = $1 AND event_id = $2`,
		scope.OrgID, eventID,
	).Scan(&count); err != nil {
		return nil, err
	}
	if count >= maxRemindersPerEvent {
		return nil, db.ErrValidation("An event can have at most 50 reminders.")
	}

	var rem CalendarReminder
	id := db.NewUUIDv7()
	err = tx.QueryRow(ctx,
		`INSERT INTO calendar_event_reminders (id, organisation_id, event_id, minutes_before, channel)
		 VALUES ($1, $2, $3, $4, $5)
		 RETURNING id, organisation_id, event_id, minutes_before, channel, sent_at, created_at, updated_at`,
		id, scope.OrgID, eventID, *input.MinutesBefore, channel,
	).Scan(&rem.ID, &rem.OrganisationID, &rem.EventID, &rem.MinutesBefore,
		&rem.Channel, &rem.SentAt, &rem.CreatedAt, &rem.UpdatedAt)
	if err != nil {
		return nil, err
	}

	reason := "calendar.reminder_added"
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "calendar.updated",
		ResourceType: "calendar_event",
		ResourceID:   &eventID,
		Result:       audit.ResultSuccess,
		Reason:       &reason,
	}); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &rem, nil
}

// RemoveReminder deletes a reminder from a calendar event.
func (h *Handler) RemoveReminder(ctx context.Context, eventID, reminderID string) error {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return err
	}
	if err := requirePerm(tc, permissions.PermCalendarUpdateAny); err != nil {
		return err
	}
	if !db.IsUUID(reminderID) {
		return db.ErrForbidden()
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return err
	}
	ev, err := h.loadCalendarEvent(ctx, scope, eventID)
	if err != nil {
		return err
	}
	if ev == nil {
		return db.ErrForbidden()
	}

	var foundID string
	err = scope.QueryRow(ctx,
		`SELECT id FROM calendar_event_reminders
		 WHERE organisation_id = $1 AND event_id = $2 AND id = $3
		 LIMIT 1`,
		scope.OrgID, eventID, reminderID,
	).Scan(&foundID)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.ErrForbidden()
	}
	if err != nil {
		return err
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx,
		`DELETE FROM calendar_event_reminders
		 WHERE organisation_id = $1 AND event_id = $2 AND id = $3`,
		scope.OrgID, eventID, reminderID,
	); err != nil {
		return err
	}

	reason := "calendar.reminder_removed"
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "calendar.updated",
		ResourceType: "calendar_event",
		ResourceID:   &eventID,
		Result:       audit.ResultSuccess,
		Reason:       &reason,
	}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// FormatInvitationEmail renders the subject and plain-text body for a calendar
// invitation email, formatting the event time in the event/organisation time
// zone (defaulting to Australia/Sydney) rather than raw UTC ISO strings.
func FormatInvitationEmail(ev CalendarEvent) (subject, body string) {
	when := FormatEventTime(ev.StartAt, ev.Timezone)
	locSuffix := ""
	if ev.Location != nil && strings.TrimSpace(*ev.Location) != "" {
		locSuffix = " at " + strings.TrimSpace(*ev.Location)
	}
	subject = "Invitation: " + ev.Title
	body = strings.Join([]string{
		fmt.Sprintf("You are invited: %s.", ev.Title),
		fmt.Sprintf("When: %s%s.", when, locSuffix),
		"Sign in to BlakPath to respond.",
	}, "\n")
	return subject, body
}

// shouldRearmReminders reports whether rescheduling or changing recurrence on a
// calendar event should clear sent_at on its reminders so they fire for the new
// schedule.
func shouldRearmReminders(existing CalendarEvent, nextStart time.Time, nextAllDay bool, nextRRule, nextExDate *string) bool {
	return nextStart.UnixMilli() != existing.StartAt.UnixMilli() ||
		nextAllDay != existing.AllDay ||
		!sameStrPtr(nextRRule, existing.RRule) ||
		!sameStrPtr(nextExDate, existing.ExDate)
}

// DueReminderCandidate pairs a reminder row with its calendar event schedule
// for deterministic due-reminder sweep evaluation across the full 7-day window.
type DueReminderCandidate struct {
	ReminderID      string
	OrganisationID  string
	EventID         string
	CreatedByUserID *string
	EventStartAt    time.Time
	EventEndAt      *time.Time
	EventAllDay     bool
	EventRRule      *string
	EventExDate     *string
	EventTimezone   string
	EventStatus     string
	EventDeletedAt  *time.Time
	MinutesBefore   int
	Channel         string
	SentAt          *time.Time
	OccurrenceStart time.Time
	TriggerAt       time.Time
}

// DueCalendarRemindersSQL selects unsent reminders for active scheduled events
// across the full 7-day lead window (not truncated to 24h) with deterministic
// ordering by trigger time then reminder ID.
const DueCalendarRemindersSQL = `
SELECT r.id, r.organisation_id, r.event_id, e.created_by_user_id,
       e.start_at, e.end_at, e.all_day, e.rrule, e.exdate, e.timezone,
       e.status, e.deleted_at, r.minutes_before, r.channel, r.sent_at
FROM calendar_event_reminders r
INNER JOIN calendar_events e ON e.id = r.event_id AND e.organisation_id = $1
WHERE r.organisation_id = $1
  AND r.sent_at IS NULL
  AND e.status = 'scheduled'
  AND e.deleted_at IS NULL
  AND (
    (e.rrule IS NULL AND e.start_at <= ($2::timestamptz + interval '7 days') AND e.start_at - (r.minutes_before * interval '1 minute') <= $2::timestamptz)
    OR (e.rrule IS NOT NULL AND e.start_at <= ($2::timestamptz + interval '7 days'))
  )
ORDER BY (e.start_at - (r.minutes_before * interval '1 minute')) ASC, r.id ASC
LIMIT $3`

// SelectDueReminders evaluates reminder candidates at `now` across the full
// 7-day lead window (MaxReminderLeadTime), resolving single and recurring
// occurrences and returning due reminders in deterministic order
// (TriggerAt ASC, ReminderID ASC), capped to limit when limit > 0.
func SelectDueReminders(candidates []DueReminderCandidate, now time.Time, limit int) []DueReminderCandidate {
	nowUTC := now.UTC()
	horizon := nowUTC.Add(MaxReminderLeadTime)
	due := make([]DueReminderCandidate, 0, len(candidates))

	for _, c := range candidates {
		if c.SentAt != nil || c.EventDeletedAt != nil || c.EventStatus != "scheduled" {
			continue
		}
		if c.MinutesBefore < 0 || c.MinutesBefore > MaxReminderMinutesBefore {
			continue
		}
		lead := time.Duration(c.MinutesBefore) * time.Minute

		rrule := ""
		if c.EventRRule != nil {
			rrule = strings.TrimSpace(*c.EventRRule)
		}
		exdate := ""
		if c.EventExDate != nil {
			exdate = strings.TrimSpace(*c.EventExDate)
		}

		var occStart time.Time
		var found bool
		if rrule == "" {
			if c.EventStartAt.After(horizon) {
				continue
			}
			trigger := c.EventStartAt.UTC().Add(-lead)
			if !trigger.After(nowUTC) {
				occStart = c.EventStartAt.UTC()
				found = true
			}
		} else {
			occs := ExpandOccurrences(c.EventStartAt, c.EventEndAt, rrule, exdate, c.EventTimezone, nowUTC, horizon)
			for _, occ := range occs {
				trigger := occ.Start.UTC().Add(-lead)
				if !trigger.After(nowUTC) {
					occStart = occ.Start.UTC()
					found = true
					break
				}
			}
		}
		if !found {
			continue
		}

		item := c
		item.OccurrenceStart = occStart
		item.TriggerAt = occStart.Add(-lead)
		due = append(due, item)
	}

	sort.Slice(due, func(i, j int) bool {
		if !due[i].TriggerAt.Equal(due[j].TriggerAt) {
			return due[i].TriggerAt.Before(due[j].TriggerAt)
		}
		return due[i].ReminderID < due[j].ReminderID
	})

	if limit > 0 && len(due) > limit {
		due = due[:limit]
	}
	return due
}

type calendarRowsQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// FindDueReminders loads and deterministically selects due reminders for orgID
// across the full 7-day lead window.
func FindDueReminders(ctx context.Context, q calendarRowsQuerier, orgID string, now time.Time, limit int) ([]DueReminderCandidate, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := q.Query(ctx, DueCalendarRemindersSQL, orgID, now.UTC(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var candidates []DueReminderCandidate
	for rows.Next() {
		var c DueReminderCandidate
		if err := rows.Scan(
			&c.ReminderID, &c.OrganisationID, &c.EventID, &c.CreatedByUserID,
			&c.EventStartAt, &c.EventEndAt, &c.EventAllDay, &c.EventRRule, &c.EventExDate, &c.EventTimezone,
			&c.EventStatus, &c.EventDeletedAt, &c.MinutesBefore, &c.Channel, &c.SentAt,
		); err != nil {
			return nil, err
		}
		candidates = append(candidates, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return SelectDueReminders(candidates, now, limit), nil
}
