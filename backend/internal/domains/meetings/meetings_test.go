package meetings

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jusso-dev/BlakPath/backend/internal/config"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
	"github.com/jusso-dev/BlakPath/backend/internal/tenantcrypto"
)

func TestRecurrenceAndOverlap(t *testing.T) {
	// Parse valid RRULEs and reject unsupported ones.
	r1 := ParseRRule("FREQ=WEEKLY;COUNT=4")
	if r1 == nil || r1.Freq != "WEEKLY" || r1.Count == nil || *r1.Count != 4 {
		t.Fatalf("unexpected parsed weekly rule: %+v", r1)
	}
	r2 := ParseRRule("FREQ=DAILY;UNTIL=20261015T000000Z")
	if r2 == nil || r2.Freq != "DAILY" || r2.Until == nil {
		t.Fatalf("unexpected parsed daily rule: %+v", r2)
	}
	if ParseRRule("FREQ=MONTHLY;COUNT=2") != nil {
		t.Fatal("unsupported MONTHLY rule should not parse")
	}

	// DST-aware expansion across Australia/Sydney spring-forward (Oct 4 2026).
	sydney, err := time.LoadLocation("Australia/Sydney")
	if err != nil {
		t.Fatalf("load Sydney tz: %v", err)
	}
	start := time.Date(2026, 10, 1, 9, 30, 0, 0, sydney).UTC()
	end := start.Add(time.Hour)
	occs := ExpandOccurrences(
		start, &end,
		"FREQ=WEEKLY;COUNT=3",
		"",
		"Australia/Sydney",
		start.Add(-time.Hour),
		start.Add(30*24*time.Hour),
	)
	if len(occs) != 3 {
		t.Fatalf("expected 3 occurrences, got %d", len(occs))
	}
	for i, occ := range occs {
		local := occ.Start.In(sydney)
		if local.Hour() != 9 || local.Minute() != 30 {
			t.Errorf("occurrence %d shifted wall time across DST: %v", i, local)
		}
	}

	// EXDATE excludes the second occurrence.
	ex := occs[1].Start.UTC().Format("20060102T150405Z")
	occsEx := ExpandOccurrences(start, &end, "FREQ=WEEKLY;COUNT=3", ex, "Australia/Sydney", start.Add(-time.Hour), start.Add(30*24*time.Hour))
	if len(occsEx) != 2 {
		t.Fatalf("expected 2 occurrences after EXDATE, got %d", len(occsEx))
	}

	// Overlap detection
	room := "Boardroom A"
	b1 := Booking{Resource: &room, StartAt: start, EndAt: &end, Timezone: "Australia/Sydney", Status: "scheduled"}
	midStart := start.Add(30 * time.Minute)
	midEnd := end.Add(30 * time.Minute)
	b2 := Booking{Resource: &room, StartAt: midStart, EndAt: &midEnd, Timezone: "Australia/Sydney", Status: "scheduled"}
	afterStart := end
	afterEnd := end.Add(time.Hour)
	b3 := Booking{Resource: &room, StartAt: afterStart, EndAt: &afterEnd, Timezone: "Australia/Sydney", Status: "scheduled"}

	if !AnyOverlap(BookedTimes(b1, nil), BookedTimes(b2, nil)) {
		t.Fatal("expected overlapping bookings to collide")
	}
	if AnyOverlap(BookedTimes(b1, nil), BookedTimes(b3, nil)) {
		t.Fatal("expected adjacent bookings not to collide")
	}
}

func TestCalendarInvitationEmailTimezone(t *testing.T) {
	// 2026-07-15T00:30:00Z -> 10:30 am AEST in Australia/Sydney (winter), 8:30 am AWST in Australia/Perth.
	winterUTC := time.Date(2026, 7, 15, 0, 30, 0, 0, time.UTC)
	loc := "Community Hall"

	subject, body := FormatInvitationEmail(CalendarEvent{
		Title:    "Elders Committee Sitting",
		StartAt:  winterUTC,
		Timezone: "Australia/Sydney",
		Location: &loc,
	})
	if subject != "Invitation: Elders Committee Sitting" {
		t.Fatalf("subject = %q", subject)
	}
	if strings.Contains(body, winterUTC.Format(time.RFC3339)) || strings.Contains(body, "T00:30:00Z") {
		t.Fatalf("invitation body must not leak raw UTC RFC3339 timestamp:\n%s", body)
	}
	if !strings.Contains(body, "Wednesday 15 July 2026 at 10:30 am AEST at Community Hall.") {
		t.Fatalf("unexpected Sydney AEST invitation body:\n%s", body)
	}

	// DST summer in Australia/Sydney: 2026-11-10T03:00:00Z -> 2:00 pm AEDT.
	summerUTC := time.Date(2026, 11, 10, 3, 0, 0, 0, time.UTC)
	_, summerBody := FormatInvitationEmail(CalendarEvent{
		Title:    "Summer Sitting",
		StartAt:  summerUTC,
		Timezone: "Australia/Sydney",
	})
	if !strings.Contains(summerBody, "Tuesday 10 November 2026 at 2:00 pm AEDT.") {
		t.Fatalf("unexpected Sydney AEDT invitation body:\n%s", summerBody)
	}

	// Different Australian org timezone (Australia/Perth, AWST = UTC+8).
	_, perthBody := FormatInvitationEmail(CalendarEvent{
		Title:    "Perth Briefing",
		StartAt:  winterUTC,
		Timezone: "Australia/Perth",
	})
	if !strings.Contains(perthBody, "Wednesday 15 July 2026 at 8:30 am AWST.") {
		t.Fatalf("unexpected Perth AWST invitation body:\n%s", perthBody)
	}

	// Empty or invalid timezone falls back cleanly to DefaultEventTimezone (Australia/Sydney).
	for _, tz := range []string{"", "Not/A_Zone"} {
		_, fbBody := FormatInvitationEmail(CalendarEvent{
			Title:    "Fallback Sitting",
			StartAt:  winterUTC,
			Timezone: tz,
		})
		if !strings.Contains(fbBody, "10:30 am AEST") {
			t.Fatalf("tz=%q expected Australia/Sydney fallback, got:\n%s", tz, fbBody)
		}
	}
}

func TestCalendarReminderSweepAndRescheduleRearm(t *testing.T) {
	now := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)
	sentAt := now.Add(-10 * time.Minute)
	deletedAt := now.Add(-5 * time.Minute)
	rrule := "FREQ=DAILY;COUNT=5"
	exdate := now.Add(48 * time.Hour).Format("20060102T150405Z")

	candidates := []DueReminderCandidate{
		// Due now, 7-day lead reminder for an event 6 days 23 hours ahead (MUST NOT be truncated to 24h!).
		{
			ReminderID:    "rem-7d-due",
			EventID:       "ev-7d",
			EventStartAt:  now.Add(6*24*time.Hour + 23*time.Hour),
			EventTimezone: DefaultEventTimezone,
			EventStatus:   "scheduled",
			MinutesBefore: MaxReminderMinutesBefore, // 10080 min = 7 days
		},
		// Not due yet: 7-day lead reminder for an event 8 days ahead.
		{
			ReminderID:    "rem-8d-future",
			EventID:       "ev-8d",
			EventStartAt:  now.Add(8 * 24 * time.Hour),
			EventTimezone: DefaultEventTimezone,
			EventStatus:   "scheduled",
			MinutesBefore: MaxReminderMinutesBefore,
		},
		// Due earlier (tie-break test B - deliberately listed before A).
		{
			ReminderID:    "rem-tie-b",
			EventID:       "ev-tie",
			EventStartAt:  now.Add(30 * time.Minute),
			EventTimezone: DefaultEventTimezone,
			EventStatus:   "scheduled",
			MinutesBefore: 60, // TriggerAt = now - 30m
		},
		// Due earlier (tie-break test A - same TriggerAt as rem-tie-b, smaller ID).
		{
			ReminderID:    "rem-tie-a",
			EventID:       "ev-tie",
			EventStartAt:  now.Add(30 * time.Minute),
			EventTimezone: DefaultEventTimezone,
			EventStatus:   "scheduled",
			MinutesBefore: 60, // TriggerAt = now - 30m
		},
		// Already sent -> excluded.
		{
			ReminderID:    "rem-sent",
			EventID:       "ev-sent",
			EventStartAt:  now.Add(15 * time.Minute),
			EventTimezone: DefaultEventTimezone,
			EventStatus:   "scheduled",
			MinutesBefore: 30,
			SentAt:        &sentAt,
		},
		// Cancelled event -> excluded.
		{
			ReminderID:    "rem-cancelled",
			EventID:       "ev-cancelled",
			EventStartAt:  now.Add(15 * time.Minute),
			EventTimezone: DefaultEventTimezone,
			EventStatus:   "cancelled",
			MinutesBefore: 30,
		},
		// Deleted event -> excluded.
		{
			ReminderID:     "rem-deleted",
			EventID:        "ev-deleted",
			EventStartAt:   now.Add(15 * time.Minute),
			EventTimezone:  DefaultEventTimezone,
			EventStatus:    "scheduled",
			EventDeletedAt: &deletedAt,
			MinutesBefore:  30,
		},
		// Recurring event starting in 48h (excluded by EXDATE) with next occurrence at +72h;
		// 4-day (5760m) reminder is due at now - 24h for the +72h occurrence!
		{
			ReminderID:    "rem-recurring",
			EventID:       "ev-rec",
			EventStartAt:  now.Add(48 * time.Hour),
			EventRRule:    &rrule,
			EventExDate:   &exdate,
			EventTimezone: DefaultEventTimezone,
			EventStatus:   "scheduled",
			MinutesBefore: 4 * 24 * 60,
		},
	}

	got := SelectDueReminders(candidates, now, 100)
	wantOrder := []string{"rem-recurring", "rem-7d-due", "rem-tie-a", "rem-tie-b"}
	if len(got) != len(wantOrder) {
		var ids []string
		for _, g := range got {
			ids = append(ids, g.ReminderID)
		}
		t.Fatalf("SelectDueReminders returned %v, want %v", ids, wantOrder)
	}
	for i, wantID := range wantOrder {
		if got[i].ReminderID != wantID {
			t.Errorf("got[%d].ReminderID = %q, want %q", i, got[i].ReminderID, wantID)
		}
	}
	// Verify recurring reminder skipped the excluded +48h occurrence and picked +72h.
	if !got[0].OccurrenceStart.Equal(now.Add(72 * time.Hour)) {
		t.Errorf("recurring OccurrenceStart = %v, want %v", got[0].OccurrenceStart, now.Add(72*time.Hour))
	}

	// Verify deterministic truncation when limit < len(due).
	limited := SelectDueReminders(candidates, now, 2)
	if len(limited) != 2 || limited[0].ReminderID != "rem-recurring" || limited[1].ReminderID != "rem-7d-due" {
		t.Fatalf("limited sweep not deterministic: %+v", limited)
	}

	// Verify DueCalendarRemindersSQL uses 7-day lookahead and deterministic ORDER BY.
	sqlLower := strings.ToLower(DueCalendarRemindersSQL)
	if !strings.Contains(sqlLower, "interval '7 days'") {
		t.Fatalf("DueCalendarRemindersSQL must use 7-day window:\n%s", DueCalendarRemindersSQL)
	}
	if !strings.Contains(sqlLower, "order by") || !strings.Contains(sqlLower, "r.id asc") {
		t.Fatalf("DueCalendarRemindersSQL must have deterministic ORDER BY:\n%s", DueCalendarRemindersSQL)
	}

	// Verify reschedule re-arming logic.
	base := CalendarEvent{
		StartAt: now.Add(24 * time.Hour),
		AllDay:  false,
		RRule:   &rrule,
		ExDate:  &exdate,
	}
	if shouldRearmReminders(base, base.StartAt, base.AllDay, base.RRule, base.ExDate) {
		t.Error("unchanged schedule should not re-arm reminders")
	}
	if !shouldRearmReminders(base, base.StartAt.Add(time.Hour), base.AllDay, base.RRule, base.ExDate) {
		t.Error("rescheduled startAt must re-arm reminders")
	}
	if !shouldRearmReminders(base, base.StartAt, true, base.RRule, base.ExDate) {
		t.Error("changing allDay must re-arm reminders")
	}
	newRRule := "FREQ=WEEKLY;COUNT=5"
	if !shouldRearmReminders(base, base.StartAt, base.AllDay, &newRRule, base.ExDate) {
		t.Error("changing rrule must re-arm reminders")
	}
	if !shouldRearmReminders(base, base.StartAt, base.AllDay, base.RRule, nil) {
		t.Error("changing exdate must re-arm reminders")
	}
}

func openTestDB(t *testing.T) (*pgxpool.Pool, *config.Config) {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://blakpath:blakpath@localhost:5432/blakpath_test"
	}
	cfg := &config.Config{
		NodeEnv:          "test",
		AppURL:           "http://localhost:3000",
		DatabaseURL:      dsn,
		DatabasePoolMax:  5,
		BetterAuthSecret: "0123456789abcdef0123456789abcdef",
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	pool, err := db.NewPool(ctx, cfg, db.RoleWeb)
	if err != nil {
		t.Skipf("Postgres unavailable: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool, cfg
}

type testFixture struct {
	orgID   string
	userA   string
	userB   string
	appID   string
	tcA     *db.TenantContext
	tcB     *db.TenantContext
	handler *Handler
	router  chi.Router
}

func setupMeetingsFixture(t *testing.T) *testFixture {
	t.Helper()
	pool, cfg := openTestDB(t)
	ctx := context.Background()

	orgID := db.NewUUIDv7()
	userA := db.NewUUIDv7()
	userB := db.NewUUIDv7()
	memA := db.NewUUIDv7()
	memB := db.NewUUIDv7()
	appID := db.NewUUIDv7()

	_, err := pool.Exec(ctx,
		`INSERT INTO organisations (id, legal_name, slug, status) VALUES ($1, $2, $3, 'active')`,
		orgID, "Test LALC", "test-meetings-"+orgID,
	)
	if err != nil {
		t.Fatalf("insert org: %v", err)
	}
	for _, u := range []struct{ id, name, email string }{
		{userA, "Chair Alice", "alice-" + userA + "@test.local"},
		{userB, "Member Bob", "bob-" + userB + "@test.local"},
	} {
		if _, err := pool.Exec(ctx,
			`INSERT INTO users (id, name, email, email_verified) VALUES ($1, $2, $3, true)`,
			u.id, u.name, u.email,
		); err != nil {
			t.Fatalf("insert user: %v", err)
		}
	}
	for _, m := range []struct{ id, uid string }{
		{memA, userA},
		{memB, userB},
	} {
		if _, err := pool.Exec(ctx,
			`INSERT INTO memberships (id, organisation_id, user_id, status) VALUES ($1, $2, $3, 'active')`,
			m.id, orgID, m.uid,
		); err != nil {
			t.Fatalf("insert membership: %v", err)
		}
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO applications (id, organisation_id, reference, applicant_name, status)
		 VALUES ($1, $2, $3, $4, 'ready_for_committee')`,
		appID, orgID, "APP-2026-"+appID[len(appID)-6:], "Test Applicant",
	); err != nil {
		t.Fatalf("insert application: %v", err)
	}

	provider, err := crypto.NewLocalKeyProvider(crypto.DevLocalKey)
	if err != nil {
		t.Fatalf("local key provider: %v", err)
	}
	cryptoSvc := tenantcrypto.NewService(pool, cfg, provider)

	allPerms := map[string]bool{
		string(permissions.PermMeetingCreate):       true,
		string(permissions.PermMeetingAgendaManage): true,
		string(permissions.PermMeetingPackAccess):   true,
		string(permissions.PermConflictDeclare):     true,
		string(permissions.PermDecisionVote):        true,
		string(permissions.PermCalendarCreate):      true,
		string(permissions.PermCalendarReadAny):     true,
		string(permissions.PermCalendarUpdateAny):   true,
		string(permissions.PermCalendarDeleteAny):   true,
	}

	tcA := &db.TenantContext{
		OrganisationID: orgID,
		UserID:         userA,
		MembershipID:   memA,
		Permissions:    allPerms,
		Roles:          []string{"committee-chair"},
		CorrelationID:  db.NewUUIDv7(),
		RequestID:      db.NewUUIDv7(),
	}
	tcB := &db.TenantContext{
		OrganisationID: orgID,
		UserID:         userB,
		MembershipID:   memB,
		Permissions:    allPerms,
		Roles:          []string{"committee-member"},
		CorrelationID:  db.NewUUIDv7(),
		RequestID:      db.NewUUIDv7(),
	}

	// Pass auth=nil so we can inject TenantContext directly in HTTP tests;
	// step-up middleware is tested separately in TestMeetingPackStepUp.
	h := NewHandler(pool, nil, cryptoSvc, nil)
	r := chi.NewRouter()
	h.RegisterRoutes(r)

	return &testFixture{
		orgID:   orgID,
		userA:   userA,
		userB:   userB,
		appID:   appID,
		tcA:     tcA,
		tcB:     tcB,
		handler: h,
		router:  r,
	}
}

func doJSON(t *testing.T, r http.Handler, tc *db.TenantContext, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode json: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	if tc != nil {
		req = req.WithContext(db.WithTenantContext(req.Context(), tc))
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestMeetingsAgendaConflictsPackAndICSIntegration(t *testing.T) {
	f := setupMeetingsFixture(t)
	ctx := context.Background()

	start := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Second)
	end := start.Add(2 * time.Hour)

	// 1. Create meeting (201 { meeting })
	rec := doJSON(t, f.router, f.tcA, http.MethodPost, "/api/meetings", map[string]any{
		"title":          "May Committee Sitting",
		"scheduledStart": start.Format(time.RFC3339),
		"scheduledEnd":   end.Format(time.RFC3339),
		"location":       "Community Hall",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/meetings = %d: %s", rec.Code, rec.Body.String())
	}
	var createdResp struct {
		Meeting Meeting `json:"meeting"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &createdResp); err != nil {
		t.Fatalf("unmarshal meeting: %v", err)
	}
	meetingID := createdResp.Meeting.ID
	if meetingID == "" || createdResp.Meeting.Title != "May Committee Sitting" {
		t.Fatalf("unexpected meeting: %+v", createdResp.Meeting)
	}

	// 2. Add agenda item -> moves ready_for_committee -> in_committee
	rec = doJSON(t, f.router, f.tcA, http.MethodPost, "/api/meetings/"+meetingID+"/agenda", map[string]any{
		"applicationId": f.appID,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST agenda = %d: %s", rec.Code, rec.Body.String())
	}
	var appStatus string
	if err := f.handler.Pool.QueryRow(ctx, `SELECT status FROM applications WHERE id = $1`, f.appID).Scan(&appStatus); err != nil {
		t.Fatalf("read app status: %v", err)
	}
	if appStatus != "in_committee" {
		t.Fatalf("expected application status in_committee after agenda add, got %q", appStatus)
	}

	// 3. Record attendance, quorum (sealed), minutes (sealed)
	rec = doJSON(t, f.router, f.tcA, http.MethodPost, "/api/meetings/"+meetingID+"/attendance", map[string]any{
		"userId":  f.userB,
		"present": true,
		"note":    "Attended in person",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST attendance = %d: %s", rec.Code, rec.Body.String())
	}

	rec = doJSON(t, f.router, f.tcA, http.MethodPost, "/api/meetings/"+meetingID+"/quorum", map[string]any{
		"present": true,
		"note":    "Quorum confirmed by Chair",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST quorum = %d: %s", rec.Code, rec.Body.String())
	}
	var rawQuorum string
	if err := f.handler.Pool.QueryRow(ctx, `SELECT quorum_note FROM meetings WHERE id = $1`, meetingID).Scan(&rawQuorum); err != nil {
		t.Fatalf("read raw quorum_note: %v", err)
	}
	if rawQuorum == "Quorum confirmed by Chair" {
		t.Fatal("quorum_note must be sealed at rest, found plaintext")
	}

	// 4. Declare conflict as userA; verify userA CANNOT clear their own conflict (SoD)
	rec = doJSON(t, f.router, f.tcA, http.MethodPost, "/api/meetings/"+meetingID+"/conflicts", map[string]any{
		"applicationId": f.appID,
		"reason":        "Close family relation",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST conflicts = %d: %s", rec.Code, rec.Body.String())
	}
	var conflictResp struct {
		Conflict ConflictDeclaration `json:"conflict"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &conflictResp)
	conflictID := conflictResp.Conflict.ID
	if conflictResp.Conflict.Reason == nil || *conflictResp.Conflict.Reason != "Close family relation" {
		t.Fatalf("expected opened conflict reason, got %+v", conflictResp.Conflict.Reason)
	}

	// Self-clear MUST fail with 403
	rec = doJSON(t, f.router, f.tcA, http.MethodPost, "/api/conflicts/"+conflictID+"/clear", nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when clearing own conflict, got %d: %s", rec.Code, rec.Body.String())
	}

	// Different actor (userB) clearing succeeds
	rec = doJSON(t, f.router, f.tcB, http.MethodPost, "/api/conflicts/"+conflictID+"/clear", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 when different actor clears conflict, got %d: %s", rec.Code, rec.Body.String())
	}

	// 5. Meeting pack returns Cache-Control: no-store and agenda entry
	rec = doJSON(t, f.router, f.tcA, http.MethodGet, "/api/meetings/"+meetingID+"/pack", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET pack = %d: %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected Cache-Control: no-store on pack, got %q", rec.Header().Get("Cache-Control"))
	}

	// 6. Cancel meeting returns non-decided case to ready_for_committee
	rec = doJSON(t, f.router, f.tcA, http.MethodDelete, "/api/meetings/"+meetingID, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE meeting = %d: %s", rec.Code, rec.Body.String())
	}
	if err := f.handler.Pool.QueryRow(ctx, `SELECT status FROM applications WHERE id = $1`, f.appID).Scan(&appStatus); err != nil {
		t.Fatalf("read app status after cancel: %v", err)
	}
	if appStatus != "ready_for_committee" {
		t.Fatalf("expected application returned to ready_for_committee, got %q", appStatus)
	}

	// 7. ICS export + idempotent import
	rec = doJSON(t, f.router, f.tcA, http.MethodGet, "/api/calendar/meetings", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/calendar/meetings = %d", rec.Code)
	}
	if !strings.Contains(rec.Header().Get("Content-Type"), "text/calendar") {
		t.Fatalf("unexpected Content-Type: %q", rec.Header().Get("Content-Type"))
	}
	icsDoc := rec.Body.String()
	if !strings.Contains(icsDoc, "SUMMARY:May Committee Sitting") {
		t.Fatalf("exported ICS missing meeting summary:\n%s", icsDoc)
	}

	// Import a fresh recurring ICS event + re-import same file -> deduplicated
	impStart := time.Now().UTC().Add(96 * time.Hour).Truncate(time.Second)
	impICS := fmt.Sprintf("BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:unique-ics-%s@ext\r\nDTSTART:%s\r\nDTEND:%s\r\nSUMMARY:Imported Panel\r\nRRULE:FREQ=WEEKLY;COUNT=3\r\nLOCATION:Hall B\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n",
		meetingID[:8], impStart.Format("20060102T150405Z"), impStart.Add(time.Hour).Format("20060102T150405Z"))

	rec = doJSON(t, f.router, f.tcA, http.MethodPost, "/api/calendar/import", map[string]any{"ics": impICS})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/calendar/import = %d: %s", rec.Code, rec.Body.String())
	}
	var impRes MeetingImportResult
	_ = json.Unmarshal(rec.Body.Bytes(), &impRes)
	if impRes.Created != 1 || impRes.Repeating != 1 || impRes.AlreadyHere != 0 {
		t.Fatalf("unexpected first import result: %+v", impRes)
	}

	rec = doJSON(t, f.router, f.tcA, http.MethodPost, "/api/calendar/import", map[string]any{"ics": impICS})
	_ = json.Unmarshal(rec.Body.Bytes(), &impRes)
	if impRes.Created != 0 || impRes.AlreadyHere != 1 {
		t.Fatalf("expected duplicate import to be skipped, got %+v", impRes)
	}
}

func TestCalendarResourceConflictHardBlockAndAttendeesIntegration(t *testing.T) {
	f := setupMeetingsFixture(t)
	ctx := context.Background()

	start := time.Now().UTC().Add(72 * time.Hour).Truncate(time.Second)
	end := start.Add(time.Hour)

	// Create first event holding "Boardroom 1"
	rec := doJSON(t, f.router, f.tcA, http.MethodPost, "/api/calendar/events", map[string]any{
		"title":    "Morning Panel",
		"resource": "Boardroom 1",
		"startAt":  start.Format(time.RFC3339),
		"endAt":    end.Format(time.RFC3339),
		"rrule":    "FREQ=WEEKLY;COUNT=4",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST event 1 = %d: %s", rec.Code, rec.Body.String())
	}
	var ev1Resp CalendarEventMutationResult
	_ = json.Unmarshal(rec.Body.Bytes(), &ev1Resp)
	eventID := ev1Resp.Event.ID

	// Default tenant (warn-only): overlapping booking succeeds with conflicts array
	rec = doJSON(t, f.router, f.tcA, http.MethodPost, "/api/calendar/events", map[string]any{
		"title":    "Overlapping Warn",
		"resource": "Boardroom 1",
		"startAt":  start.Add(30 * time.Minute).Format(time.RFC3339),
		"endAt":    end.Add(30 * time.Minute).Format(time.RFC3339),
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST warn overlap = %d: %s", rec.Code, rec.Body.String())
	}
	var warnResp CalendarEventMutationResult
	_ = json.Unmarshal(rec.Body.Bytes(), &warnResp)
	if len(warnResp.Conflicts) != 1 {
		t.Fatalf("expected 1 conflict in warn mode, got %d", len(warnResp.Conflicts))
	}

	// Enable hard-block feature flag for this org -> overlapping booking returns 409 RESOURCE_CONFLICT
	if _, err := f.handler.Pool.Exec(ctx,
		`INSERT INTO feature_flags (id, organisation_id, key, enabled) VALUES ($1, $2, 'calendar-resource-hard-block', true)`,
		db.NewUUIDv7(), f.orgID,
	); err != nil {
		t.Fatalf("insert feature flag: %v", err)
	}
	rec = doJSON(t, f.router, f.tcA, http.MethodPost, "/api/calendar/events", map[string]any{
		"title":    "Blocked Overlap",
		"resource": "Boardroom 1",
		"startAt":  start.Add(15 * time.Minute).Format(time.RFC3339),
		"endAt":    end.Add(15 * time.Minute).Format(time.RFC3339),
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 RESOURCE_CONFLICT on hard-block, got %d: %s", rec.Code, rec.Body.String())
	}
	var errEnv middleware.ErrorEnvelope
	_ = json.Unmarshal(rec.Body.Bytes(), &errEnv)
	if errEnv.Code != "RESOURCE_CONFLICT" || len(errEnv.Conflicts) == 0 {
		t.Fatalf("unexpected conflict envelope: %+v", errEnv)
	}

	// Attendees + RSVP + Reminders
	rec = doJSON(t, f.router, f.tcA, http.MethodPost, "/api/calendar/events/"+eventID+"/attendees", map[string]any{
		"userId":      f.userB,
		"displayName": "Member Bob",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST attendee = %d: %s", rec.Code, rec.Body.String())
	}
	var attResp struct {
		Attendee CalendarAttendee `json:"attendee"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &attResp)

	rec = doJSON(t, f.router, f.tcB, http.MethodPatch, "/api/calendar/attendees/"+attResp.Attendee.ID, map[string]any{
		"responseStatus": "accepted",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH attendee RSVP = %d: %s", rec.Code, rec.Body.String())
	}

	rec = doJSON(t, f.router, f.tcA, http.MethodPost, "/api/calendar/events/"+eventID+"/reminders", map[string]any{
		"minutesBefore": 30,
		"channel":       "in-app",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST reminder = %d: %s", rec.Code, rec.Body.String())
	}
	var remResp struct {
		Reminder CalendarReminder `json:"reminder"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &remResp)

	rec = doJSON(t, f.router, f.tcA, http.MethodDelete, "/api/calendar/events/"+eventID+"/reminders/"+remResp.Reminder.ID, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE reminder = %d: %s", rec.Code, rec.Body.String())
	}
}
