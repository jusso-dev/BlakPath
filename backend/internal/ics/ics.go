// Package ics provides an RFC 5545 iCalendar serialiser and parser for
// BlakPath meeting exports and calendar imports.
//
// Times are serialised in UTC ("Z") so every calendar client converts to the
// viewer's local zone on import. Both serialisation and parsing are pure and
// free of database or network dependencies.
package ics

import (
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// StatusConfirmed indicates a confirmed calendar event.
	StatusConfirmed = "CONFIRMED"
	// StatusTentative indicates a tentative calendar event.
	StatusTentative = "TENTATIVE"
	// StatusCancelled indicates a cancelled calendar event.
	StatusCancelled = "CANCELLED"

	defaultDuration = time.Hour
	maxFoldBytes    = 75
)

// ICSEvent describes an event to serialise into a VCALENDAR document.
type ICSEvent struct {
	UID         string
	Start       time.Time
	End         *time.Time
	Summary     string
	Description string
	Location    string
	URL         string
	Status      string
	Categories  []string
	// RRule is the RFC 5545 recurrence rule value (without the "RRULE:" prefix).
	RRule string
	// ExDates are exception instants emitted as UTC EXDATE values.
	ExDates []time.Time
}

// ParsedICSEvent represents one VEVENT parsed from an .ics document.
type ParsedICSEvent struct {
	UID         string
	Start       time.Time
	End         *time.Time
	Summary     string
	Description string
	Location    string
	Status      string
	RRule       string
	Repeating   bool
	ExDates     []time.Time
}

// ParseResult holds parsed events alongside counts of unreadable and repeating entries.
type ParseResult struct {
	Events []ParsedICSEvent
	// Unreadable counts VEVENTs skipped because DTSTART is missing or a date/time
	// or time zone could not be parsed.
	Unreadable int
	// Repeating counts parsed VEVENTs carrying a non-empty RRULE.
	Repeating int
}

// FormatICSUTC formats t in UTC as YYYYMMDDTHHMMSSZ.
func FormatICSUTC(t time.Time) string {
	return t.UTC().Format("20060102T150405Z")
}

// EscapeICSText escapes text per RFC 5545 §3.3.11 (backslash, semicolon, comma, newline).
func EscapeICSText(value string) string {
	var b strings.Builder
	b.Grow(len(value))
	for i := 0; i < len(value); i++ {
		switch value[i] {
		case '\\':
			b.WriteString(`\\`)
		case ';':
			b.WriteString(`\;`)
		case ',':
			b.WriteString(`\,`)
		case '\r':
			if i+1 < len(value) && value[i+1] == '\n' {
				i++
			}
			b.WriteString(`\n`)
		case '\n':
			b.WriteString(`\n`)
		default:
			b.WriteByte(value[i])
		}
	}
	return b.String()
}

// UnescapeICSText reverses EscapeICSText in a single pass so an escaped
// backslash before 'n' (\\n) becomes \n rather than a newline.
func UnescapeICSText(value string) string {
	var b strings.Builder
	b.Grow(len(value))
	for i := 0; i < len(value); i++ {
		if value[i] == '\\' && i+1 < len(value) {
			switch value[i+1] {
			case 'n', 'N':
				b.WriteByte('\n')
				i++
				continue
			case ',', ';', '\\':
				b.WriteByte(value[i+1])
				i++
				continue
			}
		}
		b.WriteByte(value[i])
	}
	return b.String()
}

// FoldICSLine folds a single RFC 5545 content line to <=75 UTF-8 octets per
// physical line, prefixing continuation lines with a single space and never
// splitting multi-byte UTF-8 runes.
func FoldICSLine(line string) string {
	if len(line) <= maxFoldBytes {
		return line
	}

	var b strings.Builder
	b.Grow(len(line) + (len(line)/maxFoldBytes)*3)

	lineBytes := 0
	limit := maxFoldBytes
	for i := 0; i < len(line); {
		_, size := utf8.DecodeRuneInString(line[i:])
		if lineBytes > 0 && lineBytes+size > limit {
			b.WriteString("\r\n ")
			lineBytes = 0
			limit = maxFoldBytes - 1 // leading space consumes 1 octet
		}
		b.WriteString(line[i : i+size])
		lineBytes += size
		i += size
	}
	return b.String()
}

func buildEventLines(event ICSEvent, stamp string) []string {
	end := event.Start.Add(defaultDuration)
	if event.End != nil && !event.End.IsZero() {
		end = *event.End
	}
	lines := []string{
		"BEGIN:VEVENT",
		"UID:" + EscapeICSText(event.UID),
		"DTSTAMP:" + stamp,
		"DTSTART:" + FormatICSUTC(event.Start),
		"DTEND:" + FormatICSUTC(end),
		"SUMMARY:" + EscapeICSText(event.Summary),
	}
	if event.Description != "" {
		lines = append(lines, "DESCRIPTION:"+EscapeICSText(event.Description))
	}
	if event.Location != "" {
		lines = append(lines, "LOCATION:"+EscapeICSText(event.Location))
	}
	if event.URL != "" {
		lines = append(lines, "URL:"+EscapeICSText(event.URL))
	}
	if event.Status != "" {
		lines = append(lines, "STATUS:"+event.Status)
	}
	if event.RRule != "" {
		lines = append(lines, "RRULE:"+event.RRule)
	}
	if len(event.ExDates) > 0 {
		formatted := make([]string, len(event.ExDates))
		for i, d := range event.ExDates {
			formatted[i] = FormatICSUTC(d)
		}
		lines = append(lines, "EXDATE:"+strings.Join(formatted, ","))
	}
	if len(event.Categories) > 0 {
		cats := make([]string, len(event.Categories))
		for i, c := range event.Categories {
			cats[i] = EscapeICSText(c)
		}
		lines = append(lines, "CATEGORIES:"+strings.Join(cats, ","))
	}
	lines = append(lines, "END:VEVENT")
	return lines
}

// BuildICS serialises events into an RFC 5545 VCALENDAR document using the
// current UTC time as DTSTAMP.
func BuildICS(calendarName string, events []ICSEvent) string {
	return BuildICSAt(calendarName, events, time.Now().UTC())
}

// BuildICSAt serialises events into an RFC 5545 VCALENDAR document using now
// as DTSTAMP.
func BuildICSAt(calendarName string, events []ICSEvent, now time.Time) string {
	if calendarName == "" {
		calendarName = "BlakPath Meetings"
	}
	stamp := FormatICSUTC(now)
	lines := make([]string, 0, 7+len(events)*10)
	lines = append(lines,
		"BEGIN:VCALENDAR",
		"VERSION:2.0",
		"PRODID:-//BlakPath//Meetings//EN",
		"CALSCALE:GREGORIAN",
		"METHOD:PUBLISH",
		"X-WR-CALNAME:"+EscapeICSText(calendarName),
	)
	for _, ev := range events {
		lines = append(lines, buildEventLines(ev, stamp)...)
	}
	lines = append(lines, "END:VCALENDAR")

	var b strings.Builder
	for _, line := range lines {
		b.WriteString(FoldICSLine(line))
		b.WriteString("\r\n")
	}
	return b.String()
}

// ---------------------------------------------------------------------------
// Time zone resolution and DST wall-clock conversion
// ---------------------------------------------------------------------------

// windowsZones maps the 15 Outlook/Windows zone identifiers relevant to
// Australian and New Zealand calendars to canonical IANA names.
var windowsZones = map[string]string{
	"AUS Eastern Standard Time":               "Australia/Sydney",
	"E. Australia Standard Time":              "Australia/Brisbane",
	"Tasmania Standard Time":                  "Australia/Hobart",
	"Cen. Australia Standard Time":            "Australia/Adelaide",
	"AUS Central Standard Time":               "Australia/Darwin",
	"W. Australia Standard Time":              "Australia/Perth",
	"Aus Central W. Standard Time":            "Australia/Eucla",
	"Lord Howe Standard Time":                 "Australia/Lord_Howe",
	"New Zealand Standard Time":               "Pacific/Auckland",
	"(UTC+10:00) Canberra, Melbourne, Sydney": "Australia/Sydney",
	"(UTC+10:00) Brisbane":                    "Australia/Brisbane",
	"(UTC+10:00) Hobart":                      "Australia/Hobart",
	"(UTC+09:30) Adelaide":                    "Australia/Adelaide",
	"(UTC+09:30) Darwin":                      "Australia/Darwin",
	"(UTC+08:00) Perth":                       "Australia/Perth",
}

func loadStrictLocation(name string) *time.Location {
	if name == "" || strings.EqualFold(name, "Local") {
		return nil
	}
	if name == "UTC" || name == "GMT" || name == "Etc/UTC" || name == "Etc/GMT" {
		return time.UTC
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil
	}
	return loc
}

// ResolveTimeZone resolves an IANA zone name, one of the 15 Outlook/Windows
// zone names, or an IANA zone behind a vendor prefix (e.g.
// "/example.org/America/Argentina/Buenos_Aires"). Returns nil if unrecognised.
func ResolveTimeZone(name string) *time.Location {
	zone := strings.TrimSpace(name)
	if zone == "" {
		return nil
	}
	if mapped, ok := windowsZones[zone]; ok {
		return loadStrictLocation(mapped)
	}
	if loc := loadStrictLocation(zone); loc != nil {
		return loc
	}
	// Strip vendor prefixes such as `/vendor.example/America/Argentina/Buenos_Aires`,
	// trying the longest suffix first.
	rawSegments := strings.Split(zone, "/")
	segments := make([]string, 0, len(rawSegments))
	for _, s := range rawSegments {
		if s != "" {
			segments = append(segments, s)
		}
	}
	for from := 1; from < len(segments)-1; from++ {
		candidate := strings.Join(segments[from:], "/")
		if loc := loadStrictLocation(candidate); loc != nil {
			return loc
		}
	}
	return nil
}

func matchesWall(t time.Time, loc *time.Location, year, month, day, hour, minute, second int) bool {
	inLoc := t.In(loc)
	return inLoc.Year() == year &&
		int(inLoc.Month()) == month &&
		inLoc.Day() == day &&
		inLoc.Hour() == hour &&
		inLoc.Minute() == minute &&
		inLoc.Second() == second
}

// wallTimeToUTC converts a wall-clock time in loc to a UTC instant following
// RFC 5545 DST rules:
//   - Fall-back fold (ambiguous wall time): choose the earlier instant.
//   - Spring-forward gap (nonexistent wall time): apply the pre-transition
//     offset (RFC 5545 §3.3.5 / Erratum 4271).
func wallTimeToUTC(year, month, day, hour, minute, second int, loc *time.Location) time.Time {
	targetWallUTC := time.Date(year, time.Month(month), day, hour, minute, second, 0, time.UTC)
	_, offEarly := targetWallUTC.Add(-24 * time.Hour).In(loc).Zone()
	_, offLate := targetWallUTC.Add(24 * time.Hour).In(loc).Zone()

	candEarly := targetWallUTC.Add(-time.Duration(offEarly) * time.Second)
	candLate := targetWallUTC.Add(-time.Duration(offLate) * time.Second)

	earlyMatches := matchesWall(candEarly, loc, year, month, day, hour, minute, second)
	lateMatches := matchesWall(candLate, loc, year, month, day, hour, minute, second)

	if earlyMatches && lateMatches {
		if candEarly.Before(candLate) {
			return candEarly.UTC()
		}
		return candLate.UTC()
	}
	if earlyMatches {
		return candEarly.UTC()
	}
	if lateMatches {
		return candLate.UTC()
	}
	return candEarly.UTC()
}

// ---------------------------------------------------------------------------
// Parser
// ---------------------------------------------------------------------------

var (
	icsDatePattern = regexp.MustCompile(`^(\d{4})(\d{2})(\d{2})(?:T(\d{2})(\d{2})(\d{2})(Z)?)?$`)
	tzidParamRe    = regexp.MustCompile(`(?i);TZID=(?:"([^"]*)"|([^;]*))`)
)

// ParseICSDate parses an RFC 5545 date or date-time value:
//   - UTC: YYYYMMDDTHHMMSSZ
//   - Local / floating: YYYYMMDDTHHMMSS (interpreted in loc, or UTC if loc is nil)
//   - Date-only: YYYYMMDD (midnight in loc, or UTC if loc is nil)
//
// Rejects impossible calendar dates (e.g. 31 February) and out-of-range times.
func ParseICSDate(value string, loc *time.Location) (time.Time, bool) {
	m := icsDatePattern.FindStringSubmatch(strings.TrimSpace(value))
	if m == nil {
		return time.Time{}, false
	}
	year, _ := strconv.Atoi(m[1])
	month, _ := strconv.Atoi(m[2])
	day, _ := strconv.Atoi(m[3])
	hour, minute, second := 0, 0, 0
	if m[4] != "" {
		hour, _ = strconv.Atoi(m[4])
		minute, _ = strconv.Atoi(m[5])
		second, _ = strconv.Atoi(m[6])
	}
	if month < 1 || month > 12 || day < 1 || day > 31 || hour > 23 || minute > 59 || second > 59 {
		return time.Time{}, false
	}
	utc := time.Date(year, time.Month(month), day, hour, minute, second, 0, time.UTC)
	if utc.Year() != year || int(utc.Month()) != month || utc.Day() != day ||
		utc.Hour() != hour || utc.Minute() != minute || utc.Second() != second {
		return time.Time{}, false
	}
	isUTC := m[7] == "Z"
	if loc != nil && !isUTC {
		return wallTimeToUTC(year, month, day, hour, minute, second, loc), true
	}
	return utc, true
}

func unfoldLines(text string) []string {
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	rawLines := strings.Split(normalized, "\n")
	out := make([]string, 0, len(rawLines))
	for _, line := range rawLines {
		if (strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")) && len(out) > 0 {
			out[len(out)-1] += line[1:]
		} else {
			out = append(out, line)
		}
	}
	return out
}

func indexOutsideQuotes(text string, ch byte) int {
	quoted := false
	for i := 0; i < len(text); i++ {
		if text[i] == '"' {
			quoted = !quoted
		} else if !quoted && text[i] == ch {
			return i
		}
	}
	return -1
}

type parsedProperty struct {
	name  string
	value string
	tzid  string
}

func splitProperty(line string) parsedProperty {
	colon := indexOutsideQuotes(line, ':')
	if colon == -1 {
		return parsedProperty{name: strings.ToUpper(line)}
	}
	prop := line[:colon]
	value := line[colon+1:]

	namePart := prop
	if semi := strings.IndexByte(prop, ';'); semi != -1 {
		namePart = prop[:semi]
	}
	name := strings.ToUpper(namePart)

	tzid := ""
	if m := tzidParamRe.FindStringSubmatch(prop); m != nil {
		if m[1] != "" {
			tzid = m[1]
		} else {
			tzid = m[2]
		}
	}
	return parsedProperty{name: name, value: value, tzid: tzid}
}

// ParseICS parses an RFC 5545 .ics document into events. Bad VEVENT entries
// are skipped and counted in ParseResult.Unreadable rather than rejecting the
// entire file. Floating times resolve via the property TZID, then the file's
// X-WR-TIMEZONE, then defaultTZ, then UTC. Unknown time zones cause the event
// to be counted as unreadable rather than guessed.
func ParseICS(raw string, defaultTZ string) ParseResult {
	lines := unfoldLines(raw)
	result := ParseResult{
		Events: []ParsedICSEvent{},
	}

	var fileZone string
	for _, line := range lines {
		p := splitProperty(line)
		if p.name == "X-WR-TIMEZONE" {
			fileZone = strings.TrimSpace(p.value)
			break
		}
	}

	zoneCache := make(map[string]*time.Location)
	zoneResolved := make(map[string]bool)

	readDate := func(val, tzid string) (time.Time, bool) {
		trimmed := strings.TrimSpace(val)
		if strings.HasSuffix(trimmed, "Z") {
			return ParseICSDate(trimmed, nil)
		}
		name := tzid
		if name == "" {
			name = fileZone
		}
		if name == "" {
			name = defaultTZ
		}
		if name == "" {
			name = "UTC"
		}
		loc, ok := zoneCache[name]
		if !zoneResolved[name] {
			loc = ResolveTimeZone(name)
			zoneCache[name] = loc
			zoneResolved[name] = true
			ok = loc != nil
		} else {
			ok = loc != nil
		}
		if !ok {
			return time.Time{}, false
		}
		return ParseICSDate(trimmed, loc)
	}

	type eventDraft struct {
		uid         string
		hasStart    bool
		startValid  bool
		start       time.Time
		hasEnd      bool
		endValid    bool
		end         time.Time
		hasSummary  bool
		summary     string
		description string
		location    string
		status      string
		rrule       string
		exdates     []time.Time
	}

	inEvent := false
	nested := 0
	var cur eventDraft

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "BEGIN:VEVENT" {
			inEvent = true
			nested = 0
			cur = eventDraft{}
			continue
		}
		if trimmed == "END:VEVENT" {
			inEvent = false
			if cur.hasStart && cur.startValid && (!cur.hasEnd || cur.endValid) {
				summary := cur.summary
				if !cur.hasSummary {
					summary = "(untitled)"
				}
				ev := ParsedICSEvent{
					UID:         cur.uid,
					Start:       cur.start,
					Summary:     summary,
					Description: cur.description,
					Location:    cur.location,
					Status:      cur.status,
					RRule:       cur.rrule,
					Repeating:   cur.rrule != "",
					ExDates:     cur.exdates,
				}
				if cur.hasEnd && cur.endValid {
					endCopy := cur.end
					ev.End = &endCopy
				}
				result.Events = append(result.Events, ev)
				if ev.Repeating {
					result.Repeating++
				}
			} else {
				result.Unreadable++
			}
			continue
		}
		if !inEvent {
			continue
		}

		prop := splitProperty(line)
		if prop.name == "BEGIN" {
			nested++
			continue
		}
		if prop.name == "END" {
			if nested > 0 {
				nested--
			}
			continue
		}
		if nested > 0 {
			continue
		}

		switch prop.name {
		case "UID":
			cur.uid = UnescapeICSText(prop.value)
		case "DTSTART":
			cur.hasStart = true
			t, ok := readDate(prop.value, prop.tzid)
			cur.start = t
			cur.startValid = ok
		case "DTEND":
			cur.hasEnd = true
			t, ok := readDate(prop.value, prop.tzid)
			cur.end = t
			cur.endValid = ok
		case "SUMMARY":
			cur.hasSummary = true
			cur.summary = UnescapeICSText(prop.value)
		case "DESCRIPTION":
			cur.description = UnescapeICSText(prop.value)
		case "LOCATION":
			cur.location = UnescapeICSText(prop.value)
		case "STATUS":
			cur.status = strings.ToUpper(strings.TrimSpace(prop.value))
		case "RRULE":
			cur.rrule = strings.TrimSpace(prop.value)
		case "EXDATE":
			for _, part := range strings.Split(prop.value, ",") {
				if d, ok := readDate(part, prop.tzid); ok {
					cur.exdates = append(cur.exdates, d)
				}
			}
		}
	}

	return result
}
