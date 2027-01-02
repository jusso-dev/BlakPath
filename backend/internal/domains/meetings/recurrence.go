package meetings

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultEventTimezone is the default authoring time zone for Australian orgs.
	DefaultEventTimezone = "Australia/Sydney"

	hourMs = int64(time.Hour / time.Millisecond)
	dayMs  = 24 * hourMs
	// BookingMarginMs exceeds the reach of any all-day event around its start/end.
	BookingMarginMs = 2 * dayMs
)

var (
	rrulePattern  = regexp.MustCompile(`^FREQ=(DAILY|WEEKLY);(COUNT=(\d{1,3})|UNTIL=(\d{8}T\d{6}Z))$`)
	exdatePattern = regexp.MustCompile(`^(\d{8}T\d{6}Z)(,\d{8}T\d{6}Z)*$`)
	utcBasicRe    = regexp.MustCompile(`^(\d{4})(\d{2})(\d{2})T(\d{2})(\d{2})(\d{2})Z$`)
)

// Occurrence is one expanded instance of a calendar event.
type Occurrence struct {
	Start time.Time
	End   *time.Time
}

// ParsedRule holds a validated BlakPath RRULE (DAILY or WEEKLY with COUNT or UNTIL).
type ParsedRule struct {
	Freq  string
	Count *int
	Until *time.Time
}

// ParseRRule parses BlakPath's supported RFC 5545 recurrence subset.
func ParseRRule(raw string) *ParsedRule {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	m := rrulePattern.FindStringSubmatch(trimmed)
	if m == nil {
		return nil
	}
	freq := m[1]
	if m[3] != "" {
		n, err := strconv.Atoi(m[3])
		if err != nil {
			return nil
		}
		if n < 1 {
			n = 1
		}
		if n > 365 {
			n = 365
		}
		return &ParsedRule{Freq: freq, Count: &n}
	}
	if m[4] != "" {
		t, ok := parseUTCBasic(m[4])
		if !ok {
			return nil
		}
		return &ParsedRule{Freq: freq, Until: &t}
	}
	return nil
}

// IsValidRRule reports whether raw matches the accepted RRULE grammar.
func IsValidRRule(raw string) bool {
	return rrulePattern.MatchString(strings.TrimSpace(raw))
}

// IsValidExDate reports whether raw is a valid comma-separated UTC basic EXDATE list.
func IsValidExDate(raw string) bool {
	return exdatePattern.MatchString(strings.TrimSpace(raw))
}

func parseUTCBasic(v string) (time.Time, bool) {
	m := utcBasicRe.FindStringSubmatch(strings.TrimSpace(v))
	if m == nil {
		return time.Time{}, false
	}
	y, _ := strconv.Atoi(m[1])
	mo, _ := strconv.Atoi(m[2])
	d, _ := strconv.Atoi(m[3])
	h, _ := strconv.Atoi(m[4])
	mi, _ := strconv.Atoi(m[5])
	s, _ := strconv.Atoi(m[6])
	if mo < 1 || mo > 12 || d < 1 || d > 31 || h > 23 || mi > 59 || s > 59 {
		return time.Time{}, false
	}
	t := time.Date(y, time.Month(mo), d, h, mi, s, 0, time.UTC)
	if t.Year() != y || int(t.Month()) != mo || t.Day() != d ||
		t.Hour() != h || t.Minute() != mi || t.Second() != s {
		return time.Time{}, false
	}
	return t, true
}

// ParseExDates parses a comma-separated UTC basic EXDATE list into Unix millisecond stamps.
func ParseExDates(exdate string) map[int64]bool {
	out := make(map[int64]bool)
	if strings.TrimSpace(exdate) == "" {
		return out
	}
	for _, part := range strings.Split(exdate, ",") {
		if t, ok := parseUTCBasic(part); ok {
			out[t.UnixMilli()] = true
		}
	}
	return out
}

func loadLocationOrNil(tz string) *time.Location {
	tz = strings.TrimSpace(tz)
	if tz == "" || strings.EqualFold(tz, "Local") {
		return nil
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil
	}
	return loc
}

// wallTimeToUTC converts a local wall clock in loc to UTC, honouring DST transitions.
func wallTimeToUTC(year, month, day, hour, minute, second, nsec int, loc *time.Location) time.Time {
	targetWallUTC := time.Date(year, time.Month(month), day, hour, minute, second, nsec, time.UTC)
	_, offEarly := targetWallUTC.Add(-24 * time.Hour).In(loc).Zone()
	_, offLate := targetWallUTC.Add(24 * time.Hour).In(loc).Zone()

	candEarly := targetWallUTC.Add(-time.Duration(offEarly) * time.Second)
	candLate := targetWallUTC.Add(-time.Duration(offLate) * time.Second)

	matches := func(t time.Time) bool {
		in := t.In(loc)
		return in.Year() == year && int(in.Month()) == month && in.Day() == day &&
			in.Hour() == hour && in.Minute() == minute && in.Second() == second
	}

	eOK := matches(candEarly)
	lOK := matches(candLate)
	if eOK && lOK {
		if candEarly.Before(candLate) {
			return candEarly.UTC()
		}
		return candLate.UTC()
	}
	if eOK {
		return candEarly.UTC()
	}
	if lOK {
		return candLate.UTC()
	}
	return candEarly.UTC()
}

// ExpandOccurrences expands a single or recurring event into occurrences within [from, to].
// Caps at 365 occurrences. Advances wall-clock dates in timezone to preserve local times across DST.
func ExpandOccurrences(start time.Time, end *time.Time, rrule, exdate, timezone string, from, to time.Time) []Occurrence {
	rule := ParseRRule(rrule)
	if rule == nil {
		if !start.Before(from) && !start.After(to) {
			return []Occurrence{{Start: start, End: end}}
		}
		return nil
	}
	excluded := ParseExDates(exdate)
	stepDays := 7
	if rule.Freq == "DAILY" {
		stepDays = 1
	}
	var duration time.Duration
	if end != nil {
		duration = end.Sub(start)
	}
	loc := loadLocationOrNil(timezone)
	var baseWall time.Time
	if loc != nil {
		baseWall = start.In(loc)
	}
	startNsec := start.Nanosecond()

	maxCount := 365
	if rule.Count != nil {
		maxCount = *rule.Count
	}

	var out []Occurrence
	for i := 0; i < maxCount; i++ {
		var s time.Time
		if i == 0 {
			s = start.UTC()
		} else if loc != nil {
			cal := time.Date(baseWall.Year(), baseWall.Month(), baseWall.Day()+i*stepDays, 0, 0, 0, 0, time.UTC)
			s = wallTimeToUTC(
				cal.Year(), int(cal.Month()), cal.Day(),
				baseWall.Hour(), baseWall.Minute(), baseWall.Second(), startNsec,
				loc,
			)
		} else {
			s = start.UTC().Add(time.Duration(i*stepDays) * 24 * time.Hour)
		}
		if s.After(to) {
			break
		}
		if rule.Until != nil && s.After(*rule.Until) {
			break
		}
		if excluded[s.UnixMilli()] {
			continue
		}
		var e *time.Time
		if end != nil {
			et := s.Add(duration)
			e = &et
		}
		if !s.Before(from) && !s.After(to) {
			out = append(out, Occurrence{Start: s, End: e})
		}
		if len(out) >= 365 {
			break
		}
	}
	return out
}

// Booking holds the temporal/resource fields of a calendar event for conflict checking.
type Booking struct {
	Resource *string
	StartAt  time.Time
	EndAt    *time.Time
	AllDay   bool
	RRule    *string
	ExDate   *string
	Timezone string
	Status   string
}

// BookedTime is a half-open [StartMs, EndMs) interval in Unix milliseconds.
type BookedTime struct {
	Start int64
	End   int64
}

func (b Booking) holdsResource() bool {
	return b.Resource != nil && strings.TrimSpace(*b.Resource) != "" && b.Status == "scheduled"
}

// BookedTimes returns every [Start, End) period in order during which booking holds its resource.
func BookedTimes(b Booking, beforeMs *int64) []BookedTime {
	loc := loadLocationOrNil(b.Timezone)
	if loc == nil {
		loc = time.UTC
	}
	midnight := func(ms int64, addDays int) int64 {
		in := time.UnixMilli(ms).In(loc)
		day := time.Date(in.Year(), in.Month(), in.Day()+addDays, 0, 0, 0, 0, time.UTC)
		return wallTimeToUTC(day.Year(), int(day.Month()), day.Day(), 0, 0, 0, 0, loc).UnixMilli()
	}

	to := time.Date(2999, 12, 31, 23, 59, 59, 0, time.UTC)
	if beforeMs != nil {
		to = time.UnixMilli(*beforeMs + BookingMarginMs).UTC()
	}

	rrule := ""
	if b.RRule != nil {
		rrule = *b.RRule
	}
	exdate := ""
	if b.ExDate != nil {
		exdate = *b.ExDate
	}

	occs := ExpandOccurrences(b.StartAt, b.EndAt, rrule, exdate, b.Timezone, b.StartAt, to)
	out := make([]BookedTime, 0, len(occs))
	for _, occ := range occs {
		start := occ.Start.UnixMilli()
		end := start + hourMs
		if occ.End != nil {
			end = occ.End.UnixMilli()
		}
		if !b.AllDay {
			out = append(out, BookedTime{Start: start, End: end})
			continue
		}
		lastTouched := end - 1
		if lastTouched < start {
			lastTouched = start
		}
		out = append(out, BookedTime{
			Start: midnight(start, 0),
			End:   midnight(lastTouched, 1),
		})
	}
	return out
}

// IsOverBefore reports whether a booking's final occurrence has definitely ended by timeMs.
func IsOverBefore(b Booking, timeMs int64) bool {
	rrule := ""
	if b.RRule != nil {
		rrule = *b.RRule
	}
	rule := ParseRRule(rrule)
	start := b.StartAt.UnixMilli()
	length := hourMs
	if b.EndAt != nil {
		length = b.EndAt.UnixMilli() - start
	}
	lastStart := start
	if rule != nil {
		if rule.Until != nil {
			lastStart = rule.Until.UnixMilli()
		} else {
			cnt := 365
			if rule.Count != nil {
				cnt = *rule.Count
			}
			step := int64(7)
			if rule.Freq == "DAILY" {
				step = 1
			}
			lastStart = start + int64(cnt)*step*dayMs
		}
	}
	return lastStart+length+BookingMarginMs <= timeMs
}

// AnyOverlap reports whether any period in sorted slice a overlaps any period in sorted slice b.
func AnyOverlap(a, b []BookedTime) bool {
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		x, y := a[i], b[j]
		if x.Start < y.End && y.Start < x.End {
			return true
		}
		if x.End <= y.End {
			i++
		} else {
			j++
		}
	}
	return false
}

// FormatEventTime formats an instant in the event's IANA time zone (defaulting to Australia/Sydney).
func FormatEventTime(at time.Time, tz string) string {
	loc := loadLocationOrNil(tz)
	if loc == nil {
		loc = loadLocationOrNil(DefaultEventTimezone)
	}
	if loc == nil {
		loc = time.UTC
	}
	local := at.In(loc)
	hour := local.Hour()
	ampm := "am"
	if hour >= 12 {
		ampm = "pm"
	}
	h12 := hour % 12
	if h12 == 0 {
		h12 = 12
	}
	zoneName, _ := local.Zone()
	return fmt.Sprintf("%s %d %s %d at %d:%02d %s %s",
		local.Weekday().String(),
		local.Day(),
		local.Month().String(),
		local.Year(),
		h12,
		local.Minute(),
		ampm,
		zoneName,
	)
}
