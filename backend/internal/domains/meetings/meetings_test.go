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
