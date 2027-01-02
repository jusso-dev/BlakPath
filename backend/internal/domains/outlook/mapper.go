package outlook

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// MAPI PublicStrings GUID extended properties used to tag BlakPath-originated
// events in Outlook so delta pulls and re-links can identify them cleanly.
const (
	ExtendedPropEntityID = "String {00020329-0000-0000-C000-000000000046} Name BlakPathEntity"
	ExtendedPropOrgID    = "String {00020329-0000-0000-C000-000000000046} Name BlakPathOrgId"

	// MeetingStaticBody is the ONLY body text ever exported for confidential
	// committee meetings. Minutes, notes, quorum notes, agenda items, and packs
	// MUST NEVER be exported to Outlook.
	MeetingStaticBody = "Committee sitting scheduled in BlakPath"

	// RedactedPrivateTitle is stored locally when an Outlook event marked
	// private/confidential is imported with importPrivateAsBusy enabled.
	RedactedPrivateTitle = "Busy (Outlook)"
)

var (
	styleScriptRe = regexp.MustCompile(`(?is)<(?:style|script)[^>]*>.*?</(?:style|script)>`)
	blockBreakRe  = regexp.MustCompile(`(?i)<\s*(?:br\s*/?|/(?:p|div|li|tr|h[1-6]))\s*>`)
	htmlTagRe     = regexp.MustCompile(`(?s)<[^>]*>`)
	multiBlankRe  = regexp.MustCompile(`\n{3,}`)
)

// CalendarEventRecord is the subset of `calendar_events` columns synchronized
// with Microsoft Outlook.
type CalendarEventRecord struct {
	ID              string
	OrganisationID  string
	Title           string
	Description     *string
	Location        *string
	StartAt         time.Time
	EndAt           *time.Time
	AllDay          bool
	Timezone        string
	Status          string
	CreatedByUserID *string
	UpdatedAt       time.Time
	DeletedAt       *time.Time
}

// AttendeeRecord is the email/name pair exported for calendar_event_attendees.
type AttendeeRecord struct {
	Email       string
	DisplayName string
}

// MeetingRecord is the STRICT non-confidential subset of `meetings` columns
// permitted to sync with Microsoft Outlook. Confidential columns (`minutes`,
// `notes`, `quorum_note`, agenda items, and packs) are intentionally omitted
// from this struct and NEVER queried or exported.
type MeetingRecord struct {
	ID             string
	OrganisationID string
	Title          string
	ScheduledStart time.Time
	ScheduledEnd   *time.Time
	Location       *string
	Status         string
	UpdatedAt      time.Time
	DeletedAt      *time.Time
}

// LocalEventFields holds normalized local calendar fields derived from a GraphEvent.
type LocalEventFields struct {
	Title       string
	Description *string
	Location    *string
	StartAt     time.Time
	EndAt       *time.Time
	AllDay      bool
	Status      string
}

// StripHTML converts an Outlook HTML body to normalized plain text for local
// storage and deterministic loop-prevention hashing.
func StripHTML(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	s := styleScriptRe.ReplaceAllString(raw, "")
	s = blockBreakRe.ReplaceAllString(s, "\n")
	s = htmlTagRe.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimSpace(line)
	}
	s = strings.Join(lines, "\n")
	s = multiBlankRe.ReplaceAllString(s, "\n\n")
	return strings.TrimSpace(s)
}

// NormalizeTime formats t in UTC second precision for canonical hashing.
func NormalizeTime(t time.Time) string {
	return t.UTC().Truncate(time.Second).Format(time.RFC3339)
}

// CanonicalEventHash computes a deterministic SHA-256 hex digest over
// normalized plain-text fields and UTC times for loop prevention.
func CanonicalEventHash(title, description, location string, startAt time.Time, endAt *time.Time, allDay bool, status string) string {
	effEnd := effectiveEndTime(startAt, endAt, allDay)
	payload := struct {
		Title       string `json:"title"`
		Description string `json:"description"`
		Location    string `json:"location"`
		StartAt     string `json:"startAt"`
		EndAt       string `json:"endAt"`
		AllDay      bool   `json:"allDay"`
		Status      string `json:"status"`
	}{
		Title:       strings.TrimSpace(title),
		Description: StripHTML(description),
		Location:    strings.TrimSpace(location),
		StartAt:     NormalizeTime(startAt),
		EndAt:       NormalizeTime(effEnd),
		AllDay:      allDay,
		Status:      strings.TrimSpace(strings.ToLower(status)),
	}
	raw, _ := json.Marshal(payload)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// CanonicalCalendarEventHash computes the canonical hash for a local CalendarEventRecord.
func CanonicalCalendarEventHash(ev CalendarEventRecord) string {
	return CanonicalEventHash(
		ev.Title,
		derefStr(ev.Description),
		derefStr(ev.Location),
		ev.StartAt,
		ev.EndAt,
		ev.AllDay,
		ev.Status,
	)
}

// CanonicalMeetingHash computes the canonical hash for the non-confidential
// projection of a committee MeetingRecord.
func CanonicalMeetingHash(m MeetingRecord) string {
	return CanonicalEventHash(
		m.Title,
		MeetingStaticBody,
		derefStr(m.Location),
		m.ScheduledStart,
		m.ScheduledEnd,
		false,
		m.Status,
	)
}

// IsPrivateOutlookEvent reports whether an Outlook event is marked private or
// confidential.
func IsPrivateOutlookEvent(ev GraphEvent) bool {
	s := strings.ToLower(strings.TrimSpace(ev.Sensitivity))
	return s == "private" || s == "confidential"
}

// ParseExtendedProperties extracts BlakPathEntity and BlakPathOrgId values from
// Graph singleValueExtendedProperties.
func ParseExtendedProperties(props []GraphSingleValueExtendedProperty) (entityType, entityID, orgID string) {
	wantEntity := strings.ToLower(ExtendedPropEntityID)
	wantOrg := strings.ToLower(ExtendedPropOrgID)
	for _, p := range props {
		idLow := strings.ToLower(strings.TrimSpace(p.ID))
		switch idLow {
		case wantEntity:
			parts := strings.SplitN(strings.TrimSpace(p.Value), ":", 2)
			if len(parts) == 2 && (parts[0] == EntityTypeCalendarEvent || parts[0] == EntityTypeMeeting) && parts[1] != "" {
				entityType = parts[0]
				entityID = parts[1]
			}
		case wantOrg:
			orgID = strings.TrimSpace(p.Value)
		}
	}
	return entityType, entityID, orgID
}

// MapCalendarEventToGraphPayload serializes a BlakPath calendar event into a
// Microsoft Graph event body tagged with MAPI PublicStrings extended properties.
func MapCalendarEventToGraphPayload(orgID string, ev CalendarEventRecord, attendees []AttendeeRecord) map[string]any {
	startDT, endDT := formatGraphDateRange(ev.StartAt, ev.EndAt, ev.AllDay)
	showAs := "busy"
	if ev.Status == "cancelled" {
		showAs = "free"
	}

	payload := map[string]any{
		"subject": strings.TrimSpace(ev.Title),
		"body": map[string]any{
			"contentType": "text",
			"content":     derefStr(ev.Description),
		},
		"location": map[string]any{
			"displayName": derefStr(ev.Location),
		},
		"start":    startDT,
		"end":      endDT,
		"isAllDay": ev.AllDay,
		"showAs":   showAs,
		"singleValueExtendedProperties": []map[string]string{
			{"id": ExtendedPropEntityID, "value": EntityTypeCalendarEvent + ":" + ev.ID},
			{"id": ExtendedPropOrgID, "value": orgID},
		},
	}

	if len(attendees) > 0 {
		graphAtts := make([]map[string]any, 0, len(attendees))
		for _, a := range attendees {
			addr := strings.TrimSpace(a.Email)
			if addr == "" {
				continue
			}
			emailObj := map[string]any{"address": addr}
			if dn := strings.TrimSpace(a.DisplayName); dn != "" {
				emailObj["name"] = dn
			}
			graphAtts = append(graphAtts, map[string]any{
				"emailAddress": emailObj,
				"type":         "required",
			})
		}
		if len(graphAtts) > 0 {
			payload["attendees"] = graphAtts
		}
	}

	return payload
}

// MapMeetingToGraphPayload serializes ONLY the safe, non-confidential fields of
// a committee meeting for Outlook export. Minutes, notes, quorum notes, agenda
// items, and confidential packs are NEVER exported.
func MapMeetingToGraphPayload(orgID string, m MeetingRecord) map[string]any {
	startDT, endDT := formatGraphDateRange(m.ScheduledStart, m.ScheduledEnd, false)
	showAs := "busy"
	if m.Status == "cancelled" {
		showAs = "free"
	}
	return map[string]any{
		"subject": strings.TrimSpace(m.Title),
		"body": map[string]any{
			"contentType": "text",
			"content":     MeetingStaticBody,
		},
		"location": map[string]any{
			"displayName": derefStr(m.Location),
		},
		"start":       startDT,
		"end":         endDT,
		"isAllDay":    false,
		"showAs":      showAs,
		"sensitivity": "normal",
		"singleValueExtendedProperties": []map[string]string{
			{"id": ExtendedPropEntityID, "value": EntityTypeMeeting + ":" + m.ID},
			{"id": ExtendedPropOrgID, "value": orgID},
		},
	}
}

// MapGraphEventToLocal converts an inbound Microsoft Graph event into normalized
// local fields, applying private-item redaction when importPrivateAsBusy is true.
func MapGraphEventToLocal(ev GraphEvent, importPrivateAsBusy bool) (fields LocalEventFields, redacted bool, err error) {
	if ev.Start == nil || strings.TrimSpace(ev.Start.DateTime) == "" {
		return LocalEventFields{}, false, fmt.Errorf("graph event %q missing start time", ev.ID)
	}
	startAt, err := ParseGraphDateTime(*ev.Start)
	if err != nil {
		return LocalEventFields{}, false, err
	}
	var endAt *time.Time
	if ev.End != nil && strings.TrimSpace(ev.End.DateTime) != "" {
		et, err := ParseGraphDateTime(*ev.End)
		if err == nil && et.After(startAt) {
			endAt = &et
		}
	}
	if endAt == nil {
		et := effectiveEndTime(startAt, nil, ev.IsAllDay)
		endAt = &et
	}

	status := "scheduled"
	if ev.IsCancelled {
		status = "cancelled"
	}

	if importPrivateAsBusy && IsPrivateOutlookEvent(ev) {
		return LocalEventFields{
			Title:       RedactedPrivateTitle,
			Description: nil,
			Location:    nil,
			StartAt:     startAt,
			EndAt:       endAt,
			AllDay:      ev.IsAllDay,
			Status:      status,
		}, true, nil
	}

	title := truncateString(strings.TrimSpace(ev.Subject), 200)
	if title == "" {
		title = "(No title)"
	}
	var descPtr *string
	if ev.Body != nil {
		plain := truncateString(StripHTML(ev.Body.Content), 5000)
		if plain != "" {
			descPtr = &plain
		}
	}
	var locPtr *string
	if ev.Location != nil {
		loc := truncateString(strings.TrimSpace(ev.Location.DisplayName), 300)
		if loc != "" {
			locPtr = &loc
		}
	}

	return LocalEventFields{
		Title:       title,
		Description: descPtr,
		Location:    locPtr,
		StartAt:     startAt,
		EndAt:       endAt,
		AllDay:      ev.IsAllDay,
		Status:      status,
	}, false, nil
}

// ParseGraphDateTime parses Microsoft Graph's dateTimeTimeZone pair into UTC.
func ParseGraphDateTime(dt GraphDateTimeZone) (time.Time, error) {
	raw := strings.TrimSpace(dt.DateTime)
	if raw == "" {
		return time.Time{}, fmt.Errorf("empty graph dateTime")
	}
	// If it already includes an explicit timezone suffix/offset, parse directly.
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC(), nil
		}
	}
	loc := resolveGraphLocation(dt.TimeZone)
	for _, layout := range []string{
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04:05",
		"2006-01-02T15:04",
		"2006-01-02",
	} {
		if t, err := time.ParseInLocation(layout, raw, loc); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("unparseable graph dateTime %q", raw)
}

// ParseGraphTimestamp parses an RFC3339 Graph metadata timestamp (e.g., lastModifiedDateTime).
func ParseGraphTimestamp(raw string) *time.Time {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			u := t.UTC()
			return &u
		}
	}
	return nil
}

func resolveGraphLocation(tz string) *time.Location {
	s := strings.TrimSpace(tz)
	if s == "" || strings.EqualFold(s, "UTC") || strings.EqualFold(s, "Etc/UTC") {
		return time.UTC
	}
	if mapped, ok := windowsToIANA[s]; ok {
		s = mapped
	}
	if loc, err := time.LoadLocation(s); err == nil {
		return loc
	}
	return time.UTC
}

var windowsToIANA = map[string]string{
	"AUS Eastern Standard Time":    "Australia/Sydney",
	"E. Australia Standard Time":   "Australia/Brisbane",
	"Cen. Australia Standard Time": "Australia/Adelaide",
	"AUS Central Standard Time":    "Australia/Darwin",
	"W. Australia Standard Time":   "Australia/Perth",
	"Tasmania Standard Time":       "Australia/Hobart",
	"New Zealand Standard Time":    "Pacific/Auckland",
	"GMT Standard Time":            "Europe/London",
	"Pacific Standard Time":        "America/Los_Angeles",
	"Eastern Standard Time":        "America/New_York",
}

func effectiveEndTime(startAt time.Time, endAt *time.Time, allDay bool) time.Time {
	s := startAt.UTC()
	if allDay {
		dayStart := time.Date(s.Year(), s.Month(), s.Day(), 0, 0, 0, 0, time.UTC)
		if endAt != nil && endAt.UTC().After(dayStart) {
			e := endAt.UTC()
			dayEnd := time.Date(e.Year(), e.Month(), e.Day(), 0, 0, 0, 0, time.UTC)
			if e.After(dayEnd) || !dayEnd.After(dayStart) {
				dayEnd = dayEnd.AddDate(0, 0, 1)
			}
			return dayEnd
		}
		return dayStart.AddDate(0, 0, 1)
	}
	if endAt != nil && endAt.UTC().After(s) {
		return endAt.UTC()
	}
	return s.Add(time.Hour)
}

func formatGraphDateRange(startAt time.Time, endAt *time.Time, allDay bool) (GraphDateTimeZone, GraphDateTimeZone) {
	s := startAt.UTC()
	if allDay {
		dayStart := time.Date(s.Year(), s.Month(), s.Day(), 0, 0, 0, 0, time.UTC)
		dayEnd := effectiveEndTime(s, endAt, true)
		return GraphDateTimeZone{
				DateTime: dayStart.Format("2006-01-02T00:00:00"),
				TimeZone: "UTC",
			}, GraphDateTimeZone{
				DateTime: dayEnd.Format("2006-01-02T00:00:00"),
				TimeZone: "UTC",
			}
	}
	effEnd := effectiveEndTime(s, endAt, false)
	return GraphDateTimeZone{
			DateTime: s.Format("2006-01-02T15:04:05"),
			TimeZone: "UTC",
		}, GraphDateTimeZone{
			DateTime: effEnd.Format("2006-01-02T15:04:05"),
			TimeZone: "UTC",
		}
}

func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func truncateString(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes])
}
