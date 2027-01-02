package ics

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

var testNow = time.Date(2026, 7, 12, 3, 0, 0, 0, time.UTC)

func TestFormatICSUTC(t *testing.T) {
	got := FormatICSUTC(time.Date(2026, 8, 1, 9, 30, 0, 0, time.UTC))
	if got != "20260801T093000Z" {
		t.Fatalf("got %q, want 20260801T093000Z", got)
	}
}

func TestEscapeUnescapeSymmetry(t *testing.T) {
	raw := "Meeting; re: A, B\\C\nsecond line"
	escaped := EscapeICSText(raw)
	if got := UnescapeICSText(escaped); got != raw {
		t.Fatalf("round-trip got %q, want %q", got, raw)
	}
	if got := UnescapeICSText(`C:\\notes`); got != `C:\notes` {
		t.Fatalf("backslash-before-n got %q, want %q", got, `C:\notes`)
	}
}

func TestFoldICSLineUTF8(t *testing.T) {
	// Multi-byte UTF-8 characters (Yolŋu Matha ŋ = 2 bytes, em-dash — = 3 bytes)
	// must never be split across fold boundaries.
	line := "SUMMARY:" + strings.Repeat("Yolŋu—", 25)
	folded := FoldICSLine(line)
	if !strings.Contains(folded, "\r\n ") {
		t.Fatalf("expected folded line to contain CRLF+space")
	}
	parts := strings.Split(folded, "\r\n")
	for i, p := range parts {
		if len(p) > 75 {
			t.Fatalf("line %d exceeds 75 bytes (%d bytes): %q", i, len(p), p)
		}
		if !utf8.ValidString(p) {
			t.Fatalf("line %d split a multi-byte UTF-8 rune: %q", i, p)
		}
	}
	unfolded := unfoldLines(folded)
	if len(unfolded) != 1 || unfolded[0] != line {
		t.Fatalf("unfolded mismatch: got %q, want %q", unfolded, line)
	}
}

func TestBuildAndRoundTripICS(t *testing.T) {
	end := time.Date(2026, 8, 3, 15, 30, 0, 0, time.UTC)
	exdate := time.Date(2026, 8, 10, 14, 0, 0, 0, time.UTC)
	ev := ICSEvent{
		UID:         "m2@blakpath",
		Start:       time.Date(2026, 8, 3, 14, 0, 0, 0, time.UTC),
		End:         &end,
		Summary:     "Panel review; cohort A, B",
		Description: "Line one\nLine two",
		Location:    "Boardroom",
		URL:         "https://blakpath.example/meetings/m2",
		Status:      StatusConfirmed,
		Categories:  []string{"Committee", "Sitting, Special"},
		RRule:       "FREQ=WEEKLY;COUNT=4",
		ExDates:     []time.Time{exdate},
	}

	raw := BuildICSAt("Committee Calendar", []ICSEvent{ev}, testNow)
	if !strings.HasSuffix(raw, "\r\n") {
		t.Fatalf("expected trailing CRLF")
	}
	for _, want := range []string{
		"BEGIN:VCALENDAR\r\n",
		"VERSION:2.0\r\n",
		"PRODID:-//BlakPath//Meetings//EN\r\n",
		"X-WR-CALNAME:Committee Calendar\r\n",
		"UID:m2@blakpath\r\n",
		"DTSTART:20260803T140000Z\r\n",
		"DTEND:20260803T153000Z\r\n",
		"RRULE:FREQ=WEEKLY;COUNT=4\r\n",
		"EXDATE:20260810T140000Z\r\n",
		"END:VCALENDAR\r\n",
	} {
		if !strings.Contains(raw, want) {
			t.Fatalf("missing %q in built ICS:\n%s", want, raw)
		}
	}

	parsed := ParseICS(raw, "Australia/Sydney")
	if parsed.Unreadable != 0 {
		t.Fatalf("expected 0 unreadable, got %d", parsed.Unreadable)
	}
	if parsed.Repeating != 1 {
		t.Fatalf("expected 1 repeating, got %d", parsed.Repeating)
	}
	if len(parsed.Events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(parsed.Events))
	}
	p := parsed.Events[0]
	if p.UID != "m2@blakpath" || p.Summary != ev.Summary || p.Description != ev.Description || p.Location != ev.Location {
		t.Fatalf("unexpected parsed fields: %+v", p)
	}
	if !p.Start.Equal(ev.Start) || p.End == nil || !p.End.Equal(end) {
		t.Fatalf("unexpected parsed times: start=%v end=%v", p.Start, p.End)
	}
	if !p.Repeating || p.RRule != "FREQ=WEEKLY;COUNT=4" {
		t.Fatalf("expected repeating event with RRULE, got %+v", p)
	}
	if len(p.ExDates) != 1 || !p.ExDates[0].Equal(exdate) {
		t.Fatalf("expected 1 exdate %v, got %v", exdate, p.ExDates)
	}
}

func TestParseICSLongFoldedLines(t *testing.T) {
	longTitle := strings.Repeat("A", 120)
	raw := BuildICSAt("", []ICSEvent{{UID: "x@bp", Start: testNow, Summary: longTitle}}, testNow)
	if !strings.Contains(raw, "\r\n ") {
		t.Fatalf("expected folded line")
	}
	res := ParseICS(raw, "")
	if len(res.Events) != 1 || res.Events[0].Summary != longTitle {
		t.Fatalf("folded summary did not round-trip: %+v", res)
	}
}

func TestParseICSNestedValarmIgnored(t *testing.T) {
	raw := strings.Join([]string{
		"BEGIN:VCALENDAR",
		"BEGIN:VEVENT",
		"DTSTART:20270201T100000Z",
		"SUMMARY:Committee Meeting",
		"DESCRIPTION:Bring the panel papers.",
		"BEGIN:VALARM",
		"ACTION:DISPLAY",
		"DESCRIPTION:REMINDER",
		"TRIGGER:-PT15M",
		"END:VALARM",
		"LOCATION:Boardroom",
		"END:VEVENT",
		"END:VCALENDAR",
	}, "\r\n")

	res := ParseICS(raw, "")
	if len(res.Events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(res.Events))
	}
	ev := res.Events[0]
	if ev.Description != "Bring the panel papers." {
		t.Fatalf("VALARM overwrote description: got %q", ev.Description)
	}
	if ev.Location != "Boardroom" {
		t.Fatalf("expected Boardroom, got %q", ev.Location)
	}
}

func TestParseICSTimeZonesAndWindowsMappings(t *testing.T) {
	wrap := func(header []string, eventLines []string) string {
		lines := []string{"BEGIN:VCALENDAR"}
		lines = append(lines, header...)
		lines = append(lines, "BEGIN:VEVENT", "SUMMARY:Sitting")
		lines = append(lines, eventLines...)
		lines = append(lines, "END:VEVENT", "END:VCALENDAR")
		return strings.Join(lines, "\r\n")
	}

	cases := []struct {
		name     string
		param    string
		value    string
		expected string
	}{
		{"Sydney summer AEDT", "TZID=Australia/Sydney", "20270201T100000", "2027-01-31T23:00:00Z"},
		{"Sydney winter AEST", "TZID=Australia/Sydney", "20270701T100000", "2027-07-01T00:00:00Z"},
		{"Brisbane no DST", "TZID=Australia/Brisbane", "20270201T100000", "2027-02-01T00:00:00Z"},
		{"Darwin half-hour", "TZID=Australia/Darwin", "20270201T100000", "2027-02-01T00:30:00Z"},
		{"Windows AUS Eastern", "TZID=AUS Eastern Standard Time", "20270201T100000", "2027-01-31T23:00:00Z"},
		{"Quoted Outlook UTC+10", `TZID="(UTC+10:00) Canberra, Melbourne, Sydney"`, "20270201T100000", "2027-01-31T23:00:00Z"},
		{"Quoted Outlook Perth", `TZID="(UTC+08:00) Perth"`, "20270201T100000", "2027-02-01T02:00:00Z"},
		{"Vendor prefix Perth", "TZID=/example.org/Australia/Perth", "20270201T100000", "2027-02-01T02:00:00Z"},
		{"Vendor prefix multi-segment", "TZID=/example.org/America/Argentina/Buenos_Aires", "20270201T100000", "2027-02-01T13:00:00Z"},
		{"Vendor prefix Etc/GMT+10", "TZID=/example.org/Etc/GMT+10", "20270201T100000", "2027-02-01T20:00:00Z"},
		{"Explicit Z overrides TZID", "TZID=Australia/Sydney", "20270201T100000Z", "2027-02-01T10:00:00Z"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := wrap(nil, []string{"DTSTART;" + tc.param + ":" + tc.value})
			res := ParseICS(raw, "Australia/Sydney")
			if len(res.Events) != 1 {
				t.Fatalf("expected 1 event, got %+v", res)
			}
			got := res.Events[0].Start.UTC().Format(time.RFC3339)
			if got != tc.expected {
				t.Fatalf("got %s, want %s", got, tc.expected)
			}
		})
	}

	// Verify all 15 Outlook/Windows zone mappings resolve to valid non-nil locations.
	if len(windowsZones) != 15 {
		t.Fatalf("expected 15 Windows zone mappings, got %d", len(windowsZones))
	}
	for winName := range windowsZones {
		if loc := ResolveTimeZone(winName); loc == nil {
			t.Fatalf("Windows zone %q did not resolve", winName)
		}
	}

	// Default TZ and X-WR-TIMEZONE precedence + DATE-only value.
	resDefault := ParseICS(wrap(nil, []string{"DTSTART:20270201T100000"}), "Australia/Sydney")
	if got := resDefault.Events[0].Start.UTC().Format(time.RFC3339); got != "2027-01-31T23:00:00Z" {
		t.Fatalf("default TZ got %s", got)
	}
	resFileZone := ParseICS(wrap([]string{"X-WR-TIMEZONE:Australia/Perth"}, []string{"DTSTART:20270201T100000"}), "Australia/Sydney")
	if got := resFileZone.Events[0].Start.UTC().Format(time.RFC3339); got != "2027-02-01T02:00:00Z" {
		t.Fatalf("X-WR-TIMEZONE got %s", got)
	}
	resDateOnly := ParseICS(wrap(nil, []string{"DTSTART;VALUE=DATE:20270201"}), "Australia/Sydney")
	if got := resDateOnly.Events[0].Start.UTC().Format(time.RFC3339); got != "2027-01-31T13:00:00Z" {
		t.Fatalf("DATE-only got %s", got)
	}
}

func TestParseICSDSTFoldAndGap(t *testing.T) {
	// Australia/Sydney fall-back: 2027-04-04 03:00 AEDT (+11) -> 02:00 AEST (+10).
	// 02:30 occurs twice: 2027-04-03T15:30:00Z (AEDT) and 2027-04-03T16:30:00Z (AEST).
	// RFC 5545 chooses the earlier instant.
	foldRaw := "BEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\nDTSTART;TZID=Australia/Sydney:20270404T023000\r\nSUMMARY:Fold\r\nEND:VEVENT\r\nEND:VCALENDAR"
	resFold := ParseICS(foldRaw, "")
	if len(resFold.Events) != 1 {
		t.Fatalf("expected 1 fold event, got %+v", resFold)
	}
	if got := resFold.Events[0].Start.UTC().Format(time.RFC3339); got != "2027-04-03T15:30:00Z" {
		t.Fatalf("DST fold got %s, want 2027-04-03T15:30:00Z", got)
	}

	// Australia/Sydney spring-forward: 2027-10-03 02:00 AEST (+10) -> 03:00 AEDT (+11).
	// 02:30 does not exist; pre-transition offset (+10) gives 2027-10-02T16:30:00Z.
	gapRaw := "BEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\nDTSTART;TZID=Australia/Sydney:20271003T023000\r\nSUMMARY:Gap\r\nEND:VEVENT\r\nEND:VCALENDAR"
	resGap := ParseICS(gapRaw, "")
	if len(resGap.Events) != 1 {
		t.Fatalf("expected 1 gap event, got %+v", resGap)
	}
	if got := resGap.Events[0].Start.UTC().Format(time.RFC3339); got != "2027-10-02T16:30:00Z" {
		t.Fatalf("DST gap got %s, want 2027-10-02T16:30:00Z", got)
	}
}

func TestParseICSUnreadableEventsRejected(t *testing.T) {
	wrap := func(header []string, eventLines []string) string {
		lines := []string{"BEGIN:VCALENDAR"}
		lines = append(lines, header...)
		lines = append(lines, "BEGIN:VEVENT", "SUMMARY:Bad")
		lines = append(lines, eventLines...)
		lines = append(lines, "END:VEVENT", "END:VCALENDAR")
		return strings.Join(lines, "\r\n")
	}

	cases := []struct {
		name   string
		header []string
		lines  []string
	}{
		{"missing start", nil, nil},
		{"unknown TZID", nil, []string{"DTSTART;TZID=Custom Zone 1:20270201T100000"}},
		{"unknown file zone", []string{"X-WR-TIMEZONE:Custom Zone 1"}, []string{"DTSTART:20270201T100000"}},
		{"unreadable DTEND", nil, []string{"DTSTART:20270201T100000Z", "DTEND;TZID=Custom Zone 1:20270201T220000"}},
		{"impossible date Feb 31", nil, []string{"DTSTART;TZID=Australia/Sydney:20270231T100000"}},
		{"impossible hour 25", nil, []string{"DTSTART:20270201T250000Z"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := ParseICS(wrap(tc.header, tc.lines), "Australia/Sydney")
			if len(res.Events) != 0 || res.Unreadable != 1 {
				t.Fatalf("expected 0 events & 1 unreadable, got %+v", res)
			}
		})
	}
}
