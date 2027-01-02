package meetings

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/email"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/tenantcrypto"
)

const maxICSBytes = 1024 * 1024

// Handler serves committee meeting, agenda, conflict, meeting pack, calendar,
// and ICS import/export endpoints.
type Handler struct {
	Pool                    *pgxpool.Pool
	Auth                    *middleware.Authenticator
	Crypto                  *tenantcrypto.Service
	Mailer                  *email.Sender
	EnqueueEmail            func(ctx context.Context, orgID, correlationID, messageID string) error
	EnqueueOutlookEventSync func(ctx context.Context, orgID, entityType, entityID string, deleted bool) error
}

func (h *Handler) notifyOutlookSync(ctx context.Context, orgID, entityType, entityID string, deleted bool) {
	if h == nil || h.EnqueueOutlookEventSync == nil || orgID == "" || entityID == "" {
		return
	}
	_ = h.EnqueueOutlookEventSync(ctx, orgID, entityType, entityID, deleted)
}

// NewHandler constructs a meetings/calendar Handler.
func NewHandler(pool *pgxpool.Pool, auth *middleware.Authenticator, cryptoSvc *tenantcrypto.Service, mailer *email.Sender) *Handler {
	return &Handler{
		Pool:   pool,
		Auth:   auth,
		Crypto: cryptoSvc,
		Mailer: mailer,
	}
}

// RegisterRoutes mounts all meetings, conflicts, and calendar HTTP routes on r.
func (h *Handler) RegisterRoutes(r chi.Router) {
	r.Group(func(r chi.Router) {
		if h.Auth != nil {
			r.Use(h.Auth.RequireTenant)
			r.Use(h.Auth.RequireStaffMFA)
		}

		// Meetings CRUD
		r.Get("/api/meetings", h.handleListMeetings)
		r.Post("/api/meetings", h.handleCreateMeeting)
		r.Get("/api/meetings/{id}", h.handleGetMeeting)
		r.Patch("/api/meetings/{id}", h.handleUpdateMeeting)
		r.Delete("/api/meetings/{id}", h.handleCancelMeeting)

		// Agenda
		r.Get("/api/meetings/{id}/agenda", h.handleListAgenda)
		r.Post("/api/meetings/{id}/agenda", h.handleAddAgendaItem)
		r.Post("/api/meetings/{id}/agenda/bulk", h.handleBulkAddAgendaItems)
		r.Delete("/api/meetings/{id}/agenda/{itemId}", h.handleRemoveAgendaItem)

		// Attendance, quorum, minutes
		r.Get("/api/meetings/{id}/attendance", h.handleListAttendance)
		r.Post("/api/meetings/{id}/attendance", h.handleRecordAttendance)
		r.Post("/api/meetings/{id}/quorum", h.handleAttestQuorum)
		r.Post("/api/meetings/{id}/minutes", h.handleRecordMinutes)

		// Conflicts
		r.Get("/api/meetings/{id}/conflicts", h.handleListConflicts)
		r.Post("/api/meetings/{id}/conflicts", h.handleDeclareConflict)
		r.Post("/api/conflicts/{id}/clear", h.handleClearConflict)

		// Confidential pack (10m step-up)
		r.Group(func(r chi.Router) {
			if h.Auth != nil {
				r.Use(h.Auth.RequireRecentAuth(middleware.StepUpWindows.SensitiveAction))
			}
			r.Get("/api/meetings/{id}/pack", h.handleGetMeetingPack)
		})

		// Calendar events
		r.Get("/api/calendar/events", h.handleListCalendarEvents)
		r.Post("/api/calendar/events", h.handleCreateCalendarEvent)
		r.Get("/api/calendar/events/{id}", h.handleGetCalendarEvent)
		r.Patch("/api/calendar/events/{id}", h.handleUpdateCalendarEvent)
		r.Delete("/api/calendar/events/{id}", h.handleDeleteCalendarEvent)
		r.Post("/api/calendar/events/{id}/attendees", h.handleAddAttendee)
		r.Patch("/api/calendar/attendees/{id}", h.handleRespondAttendee)
		r.Delete("/api/calendar/attendees/{id}", h.handleRemoveAttendee)
		r.Post("/api/calendar/events/{id}/invite", h.handleInviteAttendees)
		r.Post("/api/calendar/events/{id}/reminders", h.handleAddReminder)
		r.Delete("/api/calendar/events/{id}/reminders/{reminderId}", h.handleRemoveReminder)

		// ICS import & export
		r.Post("/api/calendar/import", h.handleImportICS)
		r.Get("/api/calendar/meetings", h.handleExportMeetingsICS)
	})
}

func decodeJSON(r *http.Request, dst any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 2<<20))
	if err := dec.Decode(dst); err != nil {
		return db.NewAppError(400, "INVALID_JSON", "Invalid request")
	}
	return nil
}

func parseFlexibleTime(raw string) (time.Time, error) {
	s := strings.TrimSpace(raw)
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05",
		"2006-01-02T15:04",
		"2006-01-02",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, db.ErrValidation("Invalid request")
}

func parseOptionalTimeRaw(raw json.RawMessage) (*time.Time, bool, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, trimmed == "null", nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, false, db.ErrValidation("Invalid request")
	}
	t, err := parseFlexibleTime(s)
	if err != nil {
		return nil, false, err
	}
	return &t, true, nil
}

func (h *Handler) handleListMeetings(w http.ResponseWriter, r *http.Request) {
	list, err := h.ListMeetings(r.Context())
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"meetings": list})
}

func (h *Handler) handleCreateMeeting(w http.ResponseWriter, r *http.Request) {
	var raw struct {
		Title          string          `json:"title"`
		ScheduledStart json.RawMessage `json:"scheduledStart"`
		ScheduledEnd   json.RawMessage `json:"scheduledEnd"`
		Location       *string         `json:"location"`
		Notes          *string         `json:"notes"`
	}
	if err := decodeJSON(r, &raw); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	start, _, err := parseOptionalTimeRaw(raw.ScheduledStart)
	if err != nil || start == nil {
		middleware.WriteError(w, r, db.ErrValidation("Invalid request"))
		return
	}
	end, _, err := parseOptionalTimeRaw(raw.ScheduledEnd)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	m, err := h.CreateMeeting(r.Context(), CreateMeetingInput{
		Title:          raw.Title,
		ScheduledStart: start,
		ScheduledEnd:   end,
		Location:       raw.Location,
		Notes:          raw.Notes,
	})
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusCreated, map[string]any{"meeting": m})
}

func (h *Handler) handleGetMeeting(w http.ResponseWriter, r *http.Request) {
	m, err := h.GetMeeting(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"meeting": m})
}

func (h *Handler) handleUpdateMeeting(w http.ResponseWriter, r *http.Request) {
	var raw map[string]json.RawMessage
	if err := decodeJSON(r, &raw); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	var input UpdateMeetingInput
	if v, ok := raw["title"]; ok {
		input.HasTitle = true
		var s *string
		if err := json.Unmarshal(v, &s); err != nil {
			middleware.WriteError(w, r, db.ErrValidation("Invalid request"))
			return
		}
		input.Title = s
	}
	if v, ok := raw["scheduledStart"]; ok {
		input.HasStart = true
		t, _, err := parseOptionalTimeRaw(v)
		if err != nil || t == nil {
			middleware.WriteError(w, r, db.ErrValidation("Invalid request"))
			return
		}
		input.ScheduledStart = t
	}
	if v, ok := raw["scheduledEnd"]; ok {
		input.HasEnd = true
		t, _, err := parseOptionalTimeRaw(v)
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		input.ScheduledEnd = t
	}
	if v, ok := raw["location"]; ok {
		input.HasLocation = true
		var s *string
		if err := json.Unmarshal(v, &s); err != nil {
			middleware.WriteError(w, r, db.ErrValidation("Invalid request"))
			return
		}
		input.Location = s
	}
	if expRaw, ok := raw["expected"]; ok && strings.TrimSpace(string(expRaw)) != "null" {
		var exp map[string]json.RawMessage
		if err := json.Unmarshal(expRaw, &exp); err != nil {
			middleware.WriteError(w, r, db.ErrValidation("Invalid request"))
			return
		}
		if v, ok := exp["title"]; ok {
			input.Expected.HasTitle = true
			var s *string
			_ = json.Unmarshal(v, &s)
			input.Expected.Title = s
		}
		if v, ok := exp["scheduledStart"]; ok {
			input.Expected.HasStart = true
			t, _, err := parseOptionalTimeRaw(v)
			if err != nil {
				middleware.WriteError(w, r, err)
				return
			}
			input.Expected.ScheduledStart = t
		}
		if v, ok := exp["scheduledEnd"]; ok {
			input.Expected.HasEnd = true
			t, _, err := parseOptionalTimeRaw(v)
			if err != nil {
				middleware.WriteError(w, r, err)
				return
			}
			input.Expected.ScheduledEnd = t
		}
		if v, ok := exp["location"]; ok {
			input.Expected.HasLocation = true
			var s *string
			_ = json.Unmarshal(v, &s)
			input.Expected.Location = s
		}
	}

	m, err := h.UpdateMeeting(r.Context(), chi.URLParam(r, "id"), input)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"meeting": m})
}

func (h *Handler) handleCancelMeeting(w http.ResponseWriter, r *http.Request) {
	res, err := h.CancelMeeting(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) handleListAgenda(w http.ResponseWriter, r *http.Request) {
	agenda, err := h.ListAgenda(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"agenda": agenda})
}

func (h *Handler) handleAddAgendaItem(w http.ResponseWriter, r *http.Request) {
	var input AddAgendaItemInput
	if err := decodeJSON(r, &input); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	item, err := h.AddAgendaItem(r.Context(), chi.URLParam(r, "id"), input)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusCreated, map[string]any{"item": item})
}

func (h *Handler) handleBulkAddAgendaItems(w http.ResponseWriter, r *http.Request) {
	var input BulkAddAgendaItemsInput
	if err := decodeJSON(r, &input); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	res, err := h.BulkAddAgendaItems(r.Context(), chi.URLParam(r, "id"), input)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) handleRemoveAgendaItem(w http.ResponseWriter, r *http.Request) {
	notReturned, err := h.RemoveAgendaItem(r.Context(), chi.URLParam(r, "id"), chi.URLParam(r, "itemId"))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"casesNotReturned": notReturned,
	})
}

func (h *Handler) handleListAttendance(w http.ResponseWriter, r *http.Request) {
	list, err := h.ListAttendance(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"attendance": list})
}

func (h *Handler) handleRecordAttendance(w http.ResponseWriter, r *http.Request) {
	var input RecordAttendanceInput
	if err := decodeJSON(r, &input); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	att, err := h.RecordAttendance(r.Context(), chi.URLParam(r, "id"), input)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"attendance": att})
}

func (h *Handler) handleAttestQuorum(w http.ResponseWriter, r *http.Request) {
	var raw map[string]json.RawMessage
	if err := decodeJSON(r, &raw); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	var input AttestQuorumInput
	if v, ok := raw["present"]; ok {
		var b bool
		if err := json.Unmarshal(v, &b); err != nil {
			middleware.WriteError(w, r, db.ErrValidation("Invalid request"))
			return
		}
		input.Present = &b
	}
	if v, ok := raw["note"]; ok {
		var s *string
		if err := json.Unmarshal(v, &s); err != nil {
			middleware.WriteError(w, r, db.ErrValidation("Invalid request"))
			return
		}
		input.Note = s
	}
	if v, ok := raw["seenRecordedAt"]; ok {
		input.HasSeenAt = true
		t, _, err := parseOptionalTimeRaw(v)
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		input.SeenRecordedAt = t
	}
	m, err := h.AttestQuorum(r.Context(), chi.URLParam(r, "id"), input)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"meeting": m})
}

func (h *Handler) handleRecordMinutes(w http.ResponseWriter, r *http.Request) {
	var raw map[string]json.RawMessage
	if err := decodeJSON(r, &raw); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	var input RecordMinutesInput
	if v, ok := raw["minutes"]; ok {
		if err := json.Unmarshal(v, &input.Minutes); err != nil {
			middleware.WriteError(w, r, db.ErrValidation("Invalid request"))
			return
		}
	}
	if v, ok := raw["seenRecordedAt"]; ok {
		input.HasSeenAt = true
		t, _, err := parseOptionalTimeRaw(v)
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		input.SeenRecordedAt = t
	}
	m, err := h.RecordMinutes(r.Context(), chi.URLParam(r, "id"), input)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"meeting": m})
}

func (h *Handler) handleListConflicts(w http.ResponseWriter, r *http.Request) {
	list, err := h.ListMeetingConflicts(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"conflicts": list})
}

func (h *Handler) handleDeclareConflict(w http.ResponseWriter, r *http.Request) {
	var input DeclareConflictInput
	if err := decodeJSON(r, &input); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	meetingID := chi.URLParam(r, "id")
	input.MeetingID = &meetingID
	c, err := h.DeclareConflict(r.Context(), input)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusCreated, map[string]any{"conflict": c})
}

func (h *Handler) handleClearConflict(w http.ResponseWriter, r *http.Request) {
	c, err := h.ClearConflict(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"conflict": c})
}

func (h *Handler) handleGetMeetingPack(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	pack, err := h.GetMeetingPack(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"pack": pack})
}

func (h *Handler) handleListCalendarEvents(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var fromPtr, toPtr *time.Time
	if f := strings.TrimSpace(q.Get("from")); f != "" {
		t, err := parseFlexibleTime(f)
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		fromPtr = &t
	}
	if to := strings.TrimSpace(q.Get("to")); to != "" {
		t, err := parseFlexibleTime(to)
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		toPtr = &t
	}
	events, err := h.ListCalendarEvents(r.Context(), fromPtr, toPtr)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"events": events})
}

func (h *Handler) handleCreateCalendarEvent(w http.ResponseWriter, r *http.Request) {
	var raw struct {
		Title       string          `json:"title"`
		Description *string         `json:"description"`
		Location    *string         `json:"location"`
		Resource    *string         `json:"resource"`
		StartAt     json.RawMessage `json:"startAt"`
		EndAt       json.RawMessage `json:"endAt"`
		AllDay      *bool           `json:"allDay"`
		RRule       *string         `json:"rrule"`
		Timezone    *string         `json:"timezone"`
		MeetingID   *string         `json:"meetingId"`
		ExDate      *string         `json:"exdate"`
		Force       *bool           `json:"force"`
	}
	if err := decodeJSON(r, &raw); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	start, _, err := parseOptionalTimeRaw(raw.StartAt)
	if err != nil || start == nil {
		middleware.WriteError(w, r, db.ErrValidation("Invalid request"))
		return
	}
	end, _, err := parseOptionalTimeRaw(raw.EndAt)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	res, err := h.CreateCalendarEvent(r.Context(), CreateCalendarEventInput{
		Title:       raw.Title,
		Description: raw.Description,
		Location:    raw.Location,
		Resource:    raw.Resource,
		StartAt:     start,
		EndAt:       end,
		AllDay:      raw.AllDay,
		RRule:       raw.RRule,
		Timezone:    raw.Timezone,
		MeetingID:   raw.MeetingID,
		ExDate:      raw.ExDate,
		Force:       raw.Force,
	})
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusCreated, res)
}

func (h *Handler) handleGetCalendarEvent(w http.ResponseWriter, r *http.Request) {
	details, err := h.GetCalendarEventDetails(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, details)
}

func (h *Handler) handleUpdateCalendarEvent(w http.ResponseWriter, r *http.Request) {
	var raw map[string]json.RawMessage
	if err := decodeJSON(r, &raw); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	var input UpdateCalendarEventInput
	parseOptStrField := func(key string, has *bool, dst **string) bool {
		v, ok := raw[key]
		if !ok {
			return true
		}
		*has = true
		var s *string
		if err := json.Unmarshal(v, &s); err != nil {
			middleware.WriteError(w, r, db.ErrValidation("Invalid request"))
			return false
		}
		*dst = s
		return true
	}
	if !parseOptStrField("title", &input.HasTitle, &input.Title) ||
		!parseOptStrField("description", &input.HasDesc, &input.Description) ||
		!parseOptStrField("location", &input.HasLoc, &input.Location) ||
		!parseOptStrField("resource", &input.HasResource, &input.Resource) ||
		!parseOptStrField("rrule", &input.HasRRule, &input.RRule) ||
		!parseOptStrField("exdate", &input.HasExDate, &input.ExDate) ||
		!parseOptStrField("status", &input.HasStatus, &input.Status) {
		return
	}
	if v, ok := raw["startAt"]; ok {
		input.HasStart = true
		t, _, err := parseOptionalTimeRaw(v)
		if err != nil || t == nil {
			middleware.WriteError(w, r, db.ErrValidation("Invalid request"))
			return
		}
		input.StartAt = t
	}
	if v, ok := raw["endAt"]; ok {
		input.HasEnd = true
		t, _, err := parseOptionalTimeRaw(v)
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		input.EndAt = t
	}
	if v, ok := raw["allDay"]; ok {
		input.HasAllDay = true
		var b bool
		if err := json.Unmarshal(v, &b); err != nil {
			middleware.WriteError(w, r, db.ErrValidation("Invalid request"))
			return
		}
		input.AllDay = &b
	}
	if v, ok := raw["force"]; ok {
		_ = json.Unmarshal(v, &input.Force)
	}
	if expRaw, ok := raw["expected"]; ok && strings.TrimSpace(string(expRaw)) != "null" {
		var exp map[string]json.RawMessage
		if err := json.Unmarshal(expRaw, &exp); err != nil {
			middleware.WriteError(w, r, db.ErrValidation("Invalid request"))
			return
		}
		if v, ok := exp["title"]; ok {
			input.Expected.HasTitle = true
			_ = json.Unmarshal(v, &input.Expected.Title)
		}
		if v, ok := exp["description"]; ok {
			input.Expected.HasDesc = true
			_ = json.Unmarshal(v, &input.Expected.Description)
		}
		if v, ok := exp["location"]; ok {
			input.Expected.HasLoc = true
			_ = json.Unmarshal(v, &input.Expected.Location)
		}
		if v, ok := exp["resource"]; ok {
			input.Expected.HasResource = true
			_ = json.Unmarshal(v, &input.Expected.Resource)
		}
		if v, ok := exp["startAt"]; ok {
			input.Expected.HasStart = true
			t, _, err := parseOptionalTimeRaw(v)
			if err != nil {
				middleware.WriteError(w, r, err)
				return
			}
			input.Expected.StartAt = t
		}
		if v, ok := exp["endAt"]; ok {
			input.Expected.HasEnd = true
			t, _, err := parseOptionalTimeRaw(v)
			if err != nil {
				middleware.WriteError(w, r, err)
				return
			}
			input.Expected.EndAt = t
		}
		if v, ok := exp["allDay"]; ok {
			input.Expected.HasAllDay = true
			_ = json.Unmarshal(v, &input.Expected.AllDay)
		}
		if v, ok := exp["rrule"]; ok {
			input.Expected.HasRRule = true
			_ = json.Unmarshal(v, &input.Expected.RRule)
		}
		if v, ok := exp["status"]; ok {
			input.Expected.HasStatus = true
			_ = json.Unmarshal(v, &input.Expected.Status)
		}
	}

	res, err := h.UpdateCalendarEvent(r.Context(), chi.URLParam(r, "id"), input)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) handleDeleteCalendarEvent(w http.ResponseWriter, r *http.Request) {
	if err := h.DeleteCalendarEvent(r.Context(), chi.URLParam(r, "id")); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (h *Handler) handleAddAttendee(w http.ResponseWriter, r *http.Request) {
	var input AddAttendeeInput
	if err := decodeJSON(r, &input); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	att, err := h.AddAttendee(r.Context(), chi.URLParam(r, "id"), input)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusCreated, map[string]any{"attendee": att})
}

func (h *Handler) handleRespondAttendee(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ResponseStatus string `json:"responseStatus"`
	}
	if err := decodeJSON(r, &body); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	att, err := h.RespondAttendee(r.Context(), chi.URLParam(r, "id"), body.ResponseStatus)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"attendee": att})
}

func (h *Handler) handleRemoveAttendee(w http.ResponseWriter, r *http.Request) {
	if err := h.RemoveAttendee(r.Context(), chi.URLParam(r, "id")); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (h *Handler) handleInviteAttendees(w http.ResponseWriter, r *http.Request) {
	res, err := h.InviteAttendees(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) handleAddReminder(w http.ResponseWriter, r *http.Request) {
	var input AddReminderInput
	if err := decodeJSON(r, &input); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	rem, err := h.AddReminder(r.Context(), chi.URLParam(r, "id"), input)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusCreated, map[string]any{"reminder": rem})
}

func (h *Handler) handleRemoveReminder(w http.ResponseWriter, r *http.Request) {
	if err := h.RemoveReminder(r.Context(), chi.URLParam(r, "id"), chi.URLParam(r, "reminderId")); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (h *Handler) handleImportICS(w http.ResponseWriter, r *http.Request) {
	// Allow slightly over 1 MiB for JSON framing so we can accurately check ics length > 1 MiB -> 413.
	rawBytes, err := io.ReadAll(io.LimitReader(r.Body, maxICSBytes+64*1024))
	if err != nil {
		middleware.WriteError(w, r, db.ErrValidation("Empty request body"))
		return
	}
	var body struct {
		ICS *string `json:"ics"`
	}
	if err := json.Unmarshal(rawBytes, &body); err != nil || body.ICS == nil || len(*body.ICS) == 0 {
		middleware.WriteError(w, r, db.ErrValidation("Empty request body"))
		return
	}
	if len(*body.ICS) > maxICSBytes {
		middleware.WriteError(w, r, db.NewAppError(413, "PAYLOAD_TOO_LARGE", "Calendar file too large"))
		return
	}
	res, err := h.ImportMeetingsICS(r.Context(), *body.ICS)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) handleExportMeetingsICS(w http.ResponseWriter, r *http.Request) {
	doc, err := h.ExportMeetingsICS(r.Context(), time.Now().UTC())
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="blakpath-meetings.ics"`)
	w.Header().Set("Cache-Control", "private, no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, doc)
}
