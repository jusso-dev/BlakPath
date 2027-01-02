// Package meetings implements BlakPath's committee meetings, agendas,
// attendance, quorum, minutes, conflict declarations, confidential meeting
// packs, calendar events (with RFC 5545 recurrence and resource conflict
// checks), and ICS import/export.
//
// PRODUCT INVARIANT: meetings and calendar records organise the human
// committee process. Nothing here scores, ranks, predicts, or determines
// Aboriginality.
package meetings

import "time"

// Meeting represents one row of `meetings` with tenant-encrypted text opened.
type Meeting struct {
	ID                      string     `json:"id"`
	OrganisationID          string     `json:"organisationId"`
	Title                   string     `json:"title"`
	ScheduledStart          time.Time  `json:"scheduledStart"`
	ScheduledEnd            *time.Time `json:"scheduledEnd"`
	Location                *string    `json:"location"`
	Status                  string     `json:"status"`
	Notes                   *string    `json:"notes"`
	Minutes                 *string    `json:"minutes"`
	MinutesRecordedByUserID *string    `json:"minutesRecordedByUserId"`
	MinutesRecordedAt       *time.Time `json:"minutesRecordedAt"`
	QuorumPresent           *bool      `json:"quorumPresent"`
	QuorumNote              *string    `json:"quorumNote"`
	QuorumAttestedByUserID  *string    `json:"quorumAttestedByUserId"`
	QuorumAttestedAt        *time.Time `json:"quorumAttestedAt"`
	CreatedByUserID         *string    `json:"createdByUserId"`
	CreatedAt               time.Time  `json:"createdAt"`
	UpdatedAt               time.Time  `json:"updatedAt"`
	Version                 time.Time  `json:"version"`
	DeletedAt               *time.Time `json:"deletedAt"`
}

// AgendaItem represents one row of `meeting_agenda_items`.
type AgendaItem struct {
	ID             string    `json:"id"`
	OrganisationID string    `json:"organisationId"`
	MeetingID      string    `json:"meetingId"`
	ApplicationID  string    `json:"applicationId"`
	Position       int       `json:"position"`
	Notes          *string   `json:"notes"`
	CreatedAt      time.Time `json:"createdAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
}

// AgendaEntry pairs an agenda item with its case reference and workflow status.
type AgendaEntry struct {
	AgendaItem
	Reference         string `json:"reference"`
	ApplicationStatus string `json:"applicationStatus"`
}

// PackDocument summarises one evidence file inside the confidential meeting pack.
type PackDocument struct {
	ID             string  `json:"id"`
	FileName       string  `json:"fileName"`
	Status         string  `json:"status"`
	Classification *string `json:"classification"`
}

// PackAgendaEntry is an agenda item plus its attached evidence document summaries.
type PackAgendaEntry struct {
	AgendaEntry
	Documents []PackDocument `json:"documents"`
}

// MeetingPack is the confidential sitting pack returned by GET /api/meetings/{id}/pack.
type MeetingPack struct {
	Meeting Meeting           `json:"meeting"`
	Agenda  []PackAgendaEntry `json:"agenda"`
}

// Attendance represents one row of `meeting_attendance` with its note opened.
type Attendance struct {
	ID               string    `json:"id"`
	OrganisationID   string    `json:"organisationId"`
	MeetingID        string    `json:"meetingId"`
	UserID           string    `json:"userId"`
	Present          bool      `json:"present"`
	Note             *string   `json:"note"`
	AttestedByUserID *string   `json:"attestedByUserId"`
	CreatedAt        time.Time `json:"createdAt"`
	UpdatedAt        time.Time `json:"updatedAt"`
}

// ConflictDeclaration represents one row of `conflict_declarations` with its reason opened.
type ConflictDeclaration struct {
	ID               string     `json:"id"`
	OrganisationID   string     `json:"organisationId"`
	ApplicationID    string     `json:"applicationId"`
	MeetingID        *string    `json:"meetingId"`
	DeclaredByUserID string     `json:"declaredByUserId"`
	Status           string     `json:"status"`
	Reason           *string    `json:"reason"`
	ClearedByUserID  *string    `json:"clearedByUserId"`
	ClearedAt        *time.Time `json:"clearedAt"`
	CreatedAt        time.Time  `json:"createdAt"`
	UpdatedAt        time.Time  `json:"updatedAt"`
}

// BulkAgendaSkipped describes one application skipped during bulk agenda add.
type BulkAgendaSkipped struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

// BulkAgendaResult is returned by POST /api/meetings/{id}/agenda/bulk.
type BulkAgendaResult struct {
	Succeeded         []string            `json:"succeeded"`
	Skipped           []BulkAgendaSkipped `json:"skipped"`
	SchedulingPending []string            `json:"schedulingPending"`
}

// CancelMeetingResult is returned by DELETE /api/meetings/{id}.
type CancelMeetingResult struct {
	Meeting          Meeting `json:"meeting"`
	CasesNotReturned int     `json:"casesNotReturned"`
}

// MeetingImportResult is returned by POST /api/calendar/import.
type MeetingImportResult struct {
	Created     int `json:"created"`
	AlreadyHere int `json:"alreadyHere"`
	Cancelled   int `json:"cancelled"`
	Unreadable  int `json:"unreadable"`
	Repeating   int `json:"repeating"`
}

// CalendarEvent represents one row of `calendar_events`.
type CalendarEvent struct {
	ID              string     `json:"id"`
	OrganisationID  string     `json:"organisationId"`
	Title           string     `json:"title"`
	Description     *string    `json:"description"`
	Location        *string    `json:"location"`
	Resource        *string    `json:"resource"`
	StartAt         time.Time  `json:"startAt"`
	EndAt           *time.Time `json:"endAt"`
	AllDay          bool       `json:"allDay"`
	RRule           *string    `json:"rrule"`
	ExDate          *string    `json:"exdate"`
	Timezone        string     `json:"timezone"`
	Status          string     `json:"status"`
	MeetingID       *string    `json:"meetingId"`
	CreatedByUserID *string    `json:"createdByUserId"`
	CreatedAt       time.Time  `json:"createdAt"`
	UpdatedAt       time.Time  `json:"updatedAt"`
	DeletedAt       *time.Time `json:"deletedAt"`
}

// CalendarAttendee represents one row of `calendar_event_attendees`.
type CalendarAttendee struct {
	ID             string    `json:"id"`
	OrganisationID string    `json:"organisationId"`
	EventID        string    `json:"eventId"`
	UserID         *string   `json:"userId"`
	Email          *string   `json:"email"`
	DisplayName    *string   `json:"displayName"`
	ResponseStatus string    `json:"responseStatus"`
	CreatedAt      time.Time `json:"createdAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
}

// CalendarReminder represents one row of `calendar_event_reminders`.
type CalendarReminder struct {
	ID             string     `json:"id"`
	OrganisationID string     `json:"organisationId"`
	EventID        string     `json:"eventId"`
	MinutesBefore  int        `json:"minutesBefore"`
	Channel        string     `json:"channel"`
	SentAt         *time.Time `json:"sentAt"`
	CreatedAt      time.Time  `json:"createdAt"`
	UpdatedAt      time.Time  `json:"updatedAt"`
}

// CalendarEventDetails is returned by GET /api/calendar/events/{id}.
type CalendarEventDetails struct {
	Event     CalendarEvent      `json:"event"`
	Attendees []CalendarAttendee `json:"attendees"`
	Reminders []CalendarReminder `json:"reminders"`
}

// CalendarEventMutationResult is returned by POST and PATCH /api/calendar/events.
type CalendarEventMutationResult struct {
	Event     CalendarEvent   `json:"event"`
	Conflicts []CalendarEvent `json:"conflicts"`
}

// InviteAttendeesResult is returned by POST /api/calendar/events/{id}/invite.
type InviteAttendeesResult struct {
	Invited   int `json:"invited"`
	NotQueued int `json:"notQueued"`
}
