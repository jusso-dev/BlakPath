package meetings

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jusso-dev/BlakPath/backend/internal/config"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/applications"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
	"github.com/jusso-dev/BlakPath/backend/internal/tenantcrypto"
)

type outlookSyncEvent struct {
	OrgID      string
	EntityType string
	EntityID   string
	Deleted    bool
}

type queuedEmailEvent struct {
	OrgID         string
	CorrelationID string
	MessageID     string
}

type lifecycleFixture struct {
	pool      *pgxpool.Pool
	cfg       *config.Config
	cryptoSvc *tenantcrypto.Service
	handler   *Handler
	appH      *applications.Handler
	router    chi.Router

	mu           sync.Mutex
	outlookCalls []outlookSyncEvent
	emailCalls   []queuedEmailEvent
}

func newLifecycleFixture(t *testing.T) *lifecycleFixture {
	t.Helper()
	pool, cfg := openTestDB(t)
	provider, err := crypto.NewLocalKeyProvider(crypto.DevLocalKey)
	if err != nil {
		t.Fatalf("local key provider: %v", err)
	}
	cryptoSvc := tenantcrypto.NewService(pool, cfg, provider)

	lf := &lifecycleFixture{
		pool:      pool,
		cfg:       cfg,
		cryptoSvc: cryptoSvc,
	}

	h := NewHandler(pool, nil, cryptoSvc, nil)
	h.EnqueueOutlookEventSync = func(_ context.Context, orgID, entityType, entityID string, deleted bool) error {
		lf.mu.Lock()
		lf.outlookCalls = append(lf.outlookCalls, outlookSyncEvent{
			OrgID:      orgID,
			EntityType: entityType,
			EntityID:   entityID,
			Deleted:    deleted,
		})
		lf.mu.Unlock()
		return nil
	}
	h.EnqueueEmail = func(_ context.Context, orgID, correlationID, messageID string) error {
		lf.mu.Lock()
		lf.emailCalls = append(lf.emailCalls, queuedEmailEvent{
			OrgID:         orgID,
			CorrelationID: correlationID,
			MessageID:     messageID,
		})
		lf.mu.Unlock()
		return nil
	}

	appH := applications.NewHandler(pool, cfg, nil, cryptoSvc, nil, nil)

	r := chi.NewRouter()
	h.RegisterRoutes(r)
	appH.RegisterRoutes(r)

	lf.handler = h
	lf.appH = appH
	lf.router = r
	return lf
}

func (lf *lifecycleFixture) takeOutlookCalls() []outlookSyncEvent {
	lf.mu.Lock()
	defer lf.mu.Unlock()
	out := append([]outlookSyncEvent(nil), lf.outlookCalls...)
	lf.outlookCalls = nil
	return out
}

func (lf *lifecycleFixture) takeEmailCalls() []queuedEmailEvent {
	lf.mu.Lock()
	defer lf.mu.Unlock()
	out := append([]queuedEmailEvent(nil), lf.emailCalls...)
	lf.emailCalls = nil
	return out
}

func (lf *lifecycleFixture) seedOrg(t *testing.T, name string) string {
	t.Helper()
	orgID := db.NewUUIDv7()
	_, err := lf.pool.Exec(context.Background(),
		`INSERT INTO organisations (id, legal_name, slug, status) VALUES ($1, $2, $3, 'active')`,
		orgID, name, "test-lc-"+orgID,
	)
	if err != nil {
		t.Fatalf("seed org %s: %v", name, err)
	}
	return orgID
}

func (lf *lifecycleFixture) seedMember(t *testing.T, orgID, name string, roles []string, perms map[string]bool) *db.TenantContext {
	t.Helper()
	userID := db.NewUUIDv7()
	memID := db.NewUUIDv7()
	ctx := context.Background()
	if _, err := lf.pool.Exec(ctx,
		`INSERT INTO users (id, name, email, email_verified) VALUES ($1, $2, $3, true)`,
		userID, name, "u-"+userID+"@test.local",
	); err != nil {
		t.Fatalf("seed user %s: %v", name, err)
	}
	if _, err := lf.pool.Exec(ctx,
		`INSERT INTO memberships (id, organisation_id, user_id, status) VALUES ($1, $2, $3, 'active')`,
		memID, orgID, userID,
	); err != nil {
		t.Fatalf("seed membership %s: %v", name, err)
	}
	return &db.TenantContext{
		OrganisationID: orgID,
		UserID:         userID,
		MembershipID:   memID,
		Permissions:    perms,
		Roles:          roles,
		CorrelationID:  db.NewUUIDv7(),
		RequestID:      db.NewUUIDv7(),
	}
}

func (lf *lifecycleFixture) seedApplication(t *testing.T, orgID, status string) string {
	t.Helper()
	appID := db.NewUUIDv7()
	if _, err := lf.pool.Exec(context.Background(),
		`INSERT INTO applications (id, organisation_id, reference, applicant_name, status)
		 VALUES ($1, $2, $3, $4, $5)`,
		appID, orgID, "APP-"+appID[len(appID)-8:], "Applicant "+appID[len(appID)-4:], status,
	); err != nil {
		t.Fatalf("seed application: %v", err)
	}
	return appID
}

func committeeChairPerms() map[string]bool {
	return map[string]bool{
		string(permissions.PermMeetingCreate):       true,
		string(permissions.PermMeetingAgendaManage): true,
		string(permissions.PermMeetingPackAccess):   true,
		string(permissions.PermConflictDeclare):     true,
		string(permissions.PermDecisionPropose):     true,
		string(permissions.PermDecisionVote):        true,
		string(permissions.PermDecisionFinalise):    true,
		string(permissions.PermApplicationReadAny):  true,
		string(permissions.PermCalendarCreate):      true,
		string(permissions.PermCalendarReadAny):     true,
		string(permissions.PermCalendarUpdateAny):   true,
		string(permissions.PermCalendarDeleteAny):   true,
	}
}

func committeeMemberPerms() map[string]bool {
	return map[string]bool{
		string(permissions.PermMeetingPackAccess):  true,
		string(permissions.PermConflictDeclare):    true,
		string(permissions.PermDecisionPropose):    true,
		string(permissions.PermDecisionVote):       true,
		string(permissions.PermDecisionFinalise):   true,
		string(permissions.PermApplicationReadAny): true,
		string(permissions.PermCalendarReadAny):    true,
	}
}

// TestCommitteeMeetingLifecycleConflictsAndDecisions exercises the full human
// committee lifecycle against live Postgres: create/get/list/update meetings
// with optimistic concurrency, single & bulk agenda operations, attendance
// upsert & permissions, quorum & sealed minutes concurrency, confidential
// meeting pack access & denied audit trail, conflict declarations blocking
// committee votes/decisions while non-conflicted members succeed, MEETING_HELD
// immutability, and cancelled-meeting write guards.
func TestCommitteeMeetingLifecycleConflictsAndDecisions(t *testing.T) {
	lf := newLifecycleFixture(t)
	ctx := context.Background()

	orgID := lf.seedOrg(t, "Wiradjuri LALC")
	chair := lf.seedMember(t, orgID, "Chair Aunty Mary", []string{"committee-chair"}, committeeChairPerms())
	memberB := lf.seedMember(t, orgID, "Elder Bob", []string{"committee-member"}, committeeMemberPerms())
	memberC := lf.seedMember(t, orgID, "Elder Claire", []string{"committee-member"}, committeeMemberPerms())

	app1 := lf.seedApplication(t, orgID, "ready_for_committee")
	app2 := lf.seedApplication(t, orgID, "ready_for_committee")
	app3 := lf.seedApplication(t, orgID, "ready_for_committee")

	// Seed an evidence item on app1 so the confidential meeting pack includes it.
	evID := db.NewUUIDv7()
	if _, err := lf.pool.Exec(ctx,
		`INSERT INTO evidence (id, organisation_id, application_id, file_name, declared_content_type, size_bytes, evidence_key, status, classification)
		 VALUES ($1, $2, $3, 'elder-endorsement.pdf', 'application/pdf', 4096, $4, 'clean', 'community_record')`,
		evID, orgID, app1, "evidence/"+evID,
	); err != nil {
		t.Fatalf("seed evidence: %v", err)
	}

	start := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Second)
	end := start.Add(2 * time.Hour)

	// 1. Validation errors on create: empty title, end <= start, bad JSON.
	if rec := doJSON(t, lf.router, chair, http.MethodPost, "/api/meetings", map[string]any{
		"title":          "   ",
		"scheduledStart": start.Format(time.RFC3339),
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("blank title expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, lf.router, chair, http.MethodPost, "/api/meetings", map[string]any{
		"title":          "Backwards Sitting",
		"scheduledStart": start.Format(time.RFC3339),
		"scheduledEnd":   start.Add(-time.Minute).Format(time.RFC3339),
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("end before start expected 400, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. Create primary meeting with confidential notes.
	secretNotes := "CONFIDENTIAL-NOTES-DO-NOT-EXPORT-991"
	rec := doJSON(t, lf.router, chair, http.MethodPost, "/api/meetings", map[string]any{
		"title":          "June Elders Sitting",
		"scheduledStart": start.Format(time.RFC3339),
		"scheduledEnd":   end.Format(time.RFC3339),
		"location":       "Yarning Room",
		"notes":          secretNotes,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/meetings = %d: %s", rec.Code, rec.Body.String())
	}
	var createResp struct {
		Meeting Meeting `json:"meeting"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &createResp)
	meetingID := createResp.Meeting.ID
	if createResp.Meeting.Status != "scheduled" || createResp.Meeting.Notes == nil || *createResp.Meeting.Notes != secretNotes {
		t.Fatalf("unexpected created meeting: %+v", createResp.Meeting)
	}
	_ = lf.takeOutlookCalls()

	// 3. List & Get meeting.
	rec = doJSON(t, lf.router, memberB, http.MethodGet, "/api/meetings", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/meetings = %d: %s", rec.Code, rec.Body.String())
	}
	var listResp struct {
		Meetings []Meeting `json:"meetings"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &listResp)
	if len(listResp.Meetings) != 1 || listResp.Meetings[0].ID != meetingID {
		t.Fatalf("GET /api/meetings unexpected list: %+v", listResp.Meetings)
	}

	rec = doJSON(t, lf.router, memberB, http.MethodGet, "/api/meetings/"+meetingID, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/meetings/{id} = %d: %s", rec.Code, rec.Body.String())
	}
	// Non-UUID ID returns 403.
	if rec := doJSON(t, lf.router, memberB, http.MethodGet, "/api/meetings/not-a-uuid", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("GET non-uuid meeting expected 403, got %d", rec.Code)
	}

	// 4. Update meeting: empty body -> 400; stale expected -> 409; valid update -> 200; no-op -> 200 (no Outlook sync).
	if rec := doJSON(t, lf.router, chair, http.MethodPatch, "/api/meetings/"+meetingID, map[string]any{}); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty PATCH expected 400, got %d", rec.Code)
	}
	if rec := doJSON(t, lf.router, chair, http.MethodPatch, "/api/meetings/"+meetingID, map[string]any{
		"title": "Renamed Sitting",
		"expected": map[string]any{
			"title": "Wrong Previous Title",
		},
	}); rec.Code != http.StatusConflict {
		t.Fatalf("stale expected title expected 409, got %d: %s", rec.Code, rec.Body.String())
	}

	newStart := start.Add(2 * time.Hour)
	newEnd := newStart.Add(3 * time.Hour)
	rec = doJSON(t, lf.router, chair, http.MethodPatch, "/api/meetings/"+meetingID, map[string]any{
		"title":          "June Elders Sitting (Updated)",
		"scheduledStart": newStart.Format(time.RFC3339),
		"scheduledEnd":   newEnd.Format(time.RFC3339),
		"location":       "Main Hall",
		"expected": map[string]any{
			"title":          "June Elders Sitting",
			"scheduledStart": start.Format(time.RFC3339),
			"scheduledEnd":   end.Format(time.RFC3339),
			"location":       "Yarning Room",
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/meetings/{id} = %d: %s", rec.Code, rec.Body.String())
	}
	if calls := lf.takeOutlookCalls(); len(calls) != 1 || calls[0].EntityType != "meeting" || calls[0].Deleted {
		t.Fatalf("expected 1 meeting update Outlook sync, got %+v", calls)
	}

	// No-op PATCH should succeed without triggering Outlook sync.
	rec = doJSON(t, lf.router, chair, http.MethodPatch, "/api/meetings/"+meetingID, map[string]any{
		"title": "June Elders Sitting (Updated)",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("no-op PATCH expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if calls := lf.takeOutlookCalls(); len(calls) != 0 {
		t.Fatalf("expected 0 Outlook sync calls on no-op update, got %+v", calls)
	}

	// 5. Agenda management: single add with explicit position, duplicate reject, bulk add, list, remove.
	rec = doJSON(t, lf.router, chair, http.MethodPost, "/api/meetings/"+meetingID+"/agenda", map[string]any{
		"applicationId": app1,
		"position":      5,
		"notes":         "First item for Elders review",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST agenda app1 = %d: %s", rec.Code, rec.Body.String())
	}
	var addItemResp struct {
		Item AgendaItem `json:"item"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &addItemResp)
	if addItemResp.Item.Position != 5 {
		t.Fatalf("expected position 5, got %d", addItemResp.Item.Position)
	}

	// Duplicate agenda add returns 403.
	if rec := doJSON(t, lf.router, chair, http.MethodPost, "/api/meetings/"+meetingID+"/agenda", map[string]any{
		"applicationId": app1,
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("duplicate agenda add expected 403, got %d", rec.Code)
	}

	// Bulk add: app1 (already_on_agenda), app2 & app3 (new), ghostID (unavailable), duplicate app2 in input.
	ghostAppID := db.NewUUIDv7()
	rec = doJSON(t, lf.router, chair, http.MethodPost, "/api/meetings/"+meetingID+"/agenda/bulk", map[string]any{
		"applicationIds": []string{app1, app2, app2, app3, ghostAppID},
		"notes":          "Batch scheduled",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST agenda/bulk = %d: %s", rec.Code, rec.Body.String())
	}
	var bulkRes BulkAgendaResult
	_ = json.Unmarshal(rec.Body.Bytes(), &bulkRes)
	if len(bulkRes.Succeeded) != 2 || len(bulkRes.Skipped) != 2 {
		t.Fatalf("unexpected bulk agenda result: %+v", bulkRes)
	}

	// List agenda -> ordered by position ASC (app1@5, app2@6, app3@7).
	rec = doJSON(t, lf.router, memberB, http.MethodGet, "/api/meetings/"+meetingID+"/agenda", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET agenda = %d: %s", rec.Code, rec.Body.String())
	}
	var agendaList struct {
		Agenda []AgendaEntry `json:"agenda"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &agendaList)
	if len(agendaList.Agenda) != 3 || agendaList.Agenda[0].ApplicationID != app1 {
		t.Fatalf("unexpected agenda order: %+v", agendaList.Agenda)
	}
	item3ID := agendaList.Agenda[2].ID
	item2ID := agendaList.Agenda[1].ID

	// Create a second future sitting and place app2 on it too, then remove app2 & app3 from meetingID:
	// - app3 has NO other sitting -> transitions back to ready_for_committee.
	// - app2 STILL has meeting2 -> stays in_committee!
	rec = doJSON(t, lf.router, chair, http.MethodPost, "/api/meetings", map[string]any{
		"title":          "July Backup Sitting",
		"scheduledStart": start.Add(7 * 24 * time.Hour).Format(time.RFC3339),
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create meeting2 = %d: %s", rec.Code, rec.Body.String())
	}
	var m2Resp struct {
		Meeting Meeting `json:"meeting"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &m2Resp)
	meeting2ID := m2Resp.Meeting.ID

	if rec := doJSON(t, lf.router, chair, http.MethodPost, "/api/meetings/"+meeting2ID+"/agenda", map[string]any{
		"applicationId": app2,
	}); rec.Code != http.StatusCreated {
		t.Fatalf("add app2 to meeting2 = %d: %s", rec.Code, rec.Body.String())
	}

	if rec := doJSON(t, lf.router, chair, http.MethodDelete, "/api/meetings/"+meetingID+"/agenda/"+item3ID, nil); rec.Code != http.StatusOK {
		t.Fatalf("DELETE agenda item3 = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, lf.router, chair, http.MethodDelete, "/api/meetings/"+meetingID+"/agenda/"+item2ID, nil); rec.Code != http.StatusOK {
		t.Fatalf("DELETE agenda item2 = %d: %s", rec.Code, rec.Body.String())
	}

	var st2, st3 string
	_ = lf.pool.QueryRow(ctx, `SELECT status FROM applications WHERE id = $1`, app2).Scan(&st2)
	_ = lf.pool.QueryRow(ctx, `SELECT status FROM applications WHERE id = $1`, app3).Scan(&st3)
	if st2 != "in_committee" {
		t.Fatalf("app2 with second open sitting should stay in_committee, got %q", st2)
	}
	if st3 != "ready_for_committee" {
		t.Fatalf("app3 with no remaining sitting should return to ready_for_committee, got %q", st3)
	}

	// 6. Attendance: Chair records memberB, memberB updates own attendance (upsert + re-seal),
	// memberB CANNOT record attendance for memberC (403), GET attendance returns decrypted notes.
	rec = doJSON(t, lf.router, chair, http.MethodPost, "/api/meetings/"+meetingID+"/attendance", map[string]any{
		"userId":  memberB.UserID,
		"present": false,
		"note":    "Expected apology",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("chair record attendance = %d: %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, lf.router, memberB, http.MethodPost, "/api/meetings/"+meetingID+"/attendance", map[string]any{
		"userId":  memberB.UserID,
		"present": true,
		"note":    "Joined via video link",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("memberB self-attendance update = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, lf.router, memberB, http.MethodPost, "/api/meetings/"+meetingID+"/attendance", map[string]any{
		"userId":  memberC.UserID,
		"present": true,
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("memberB recording attendance for another member expected 403, got %d", rec.Code)
	}

	rec = doJSON(t, lf.router, chair, http.MethodGet, "/api/meetings/"+meetingID+"/attendance", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET attendance = %d: %s", rec.Code, rec.Body.String())
	}
	var attList struct {
		Attendance []Attendance `json:"attendance"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &attList)
	if len(attList.Attendance) != 1 || !attList.Attendance[0].Present || attList.Attendance[0].Note == nil || *attList.Attendance[0].Note != "Joined via video link" {
		t.Fatalf("unexpected attendance list after upsert: %+v", attList.Attendance)
	}
	// Verify attendance note is sealed in Postgres.
	var rawAttNote string
	_ = lf.pool.QueryRow(ctx, `SELECT note FROM meeting_attendance WHERE id = $1`, attList.Attendance[0].ID).Scan(&rawAttNote)
	if rawAttNote == "Joined via video link" {
		t.Fatal("meeting_attendance.note must be sealed at rest")
	}

	// 7. Quorum attestation with optimistic concurrency (seenRecordedAt).
	secretQuorumNote := "CONFIDENTIAL-QUORUM-NOTE-774"
	rec = doJSON(t, lf.router, chair, http.MethodPost, "/api/meetings/"+meetingID+"/quorum", map[string]any{
		"present":        true,
		"note":           secretQuorumNote,
		"seenRecordedAt": nil,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("first quorum attest = %d: %s", rec.Code, rec.Body.String())
	}
	var qResp struct {
		Meeting Meeting `json:"meeting"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &qResp)
	if qResp.Meeting.QuorumAttestedAt == nil {
		t.Fatal("expected QuorumAttestedAt to be populated")
	}
	// Stale seenRecordedAt: null now conflicts (409).
	if rec := doJSON(t, lf.router, chair, http.MethodPost, "/api/meetings/"+meetingID+"/quorum", map[string]any{
		"present":        false,
		"seenRecordedAt": nil,
	}); rec.Code != http.StatusConflict {
		t.Fatalf("stale quorum seenRecordedAt expected 409, got %d: %s", rec.Code, rec.Body.String())
	}
	// Matching seenRecordedAt succeeds.
	if rec := doJSON(t, lf.router, chair, http.MethodPost, "/api/meetings/"+meetingID+"/quorum", map[string]any{
		"present":        true,
		"note":           secretQuorumNote,
		"seenRecordedAt": qResp.Meeting.QuorumAttestedAt.UTC().Format(time.RFC3339Nano),
	}); rec.Code != http.StatusOK {
		t.Fatalf("matching quorum seenRecordedAt expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// 8. Confidential meeting pack includes evidence doc; actor lacking PermMeetingPackAccess gets 403 + denied audit.
	rec = doJSON(t, lf.router, memberB, http.MethodGet, "/api/meetings/"+meetingID+"/pack", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET pack = %d: %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected Cache-Control: no-store, got %q", rec.Header().Get("Cache-Control"))
	}
	var packResp struct {
		Pack MeetingPack `json:"pack"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &packResp)
	if len(packResp.Pack.Agenda) != 1 || len(packResp.Pack.Agenda[0].Documents) != 1 || packResp.Pack.Agenda[0].Documents[0].FileName != "elder-endorsement.pdf" {
		t.Fatalf("unexpected meeting pack contents: %+v", packResp.Pack)
	}

	noPackUser := lf.seedMember(t, orgID, "Scheduler Only", []string{"coordinator"}, map[string]bool{
		string(permissions.PermMeetingCreate): true,
	})
	if rec := doJSON(t, lf.router, noPackUser, http.MethodGet, "/api/meetings/"+meetingID+"/pack", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("pack access without PermMeetingPackAccess expected 403, got %d", rec.Code)
	}
	var deniedPackAudits int
	_ = lf.pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM audit_events WHERE organisation_id = $1 AND action = 'meeting_pack.viewed' AND result = 'denied'`,
		orgID,
	).Scan(&deniedPackAudits)
	if deniedPackAudits < 1 {
		t.Fatalf("expected meeting_pack.viewed denied audit event, got %d", deniedPackAudits)
	}

	// 9. Conflict of interest declaration blocks memberB from proposing, voting, and finalising
	// while non-conflicted chair & memberC succeed!
	rec = doJSON(t, lf.router, memberB, http.MethodPost, "/api/meetings/"+meetingID+"/conflicts", map[string]any{
		"applicationId": app1,
		"reason":        "Immediate family tie with applicant",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST conflicts = %d: %s", rec.Code, rec.Body.String())
	}
	var conflictResp struct {
		Conflict ConflictDeclaration `json:"conflict"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &conflictResp)
	conflictID := conflictResp.Conflict.ID

	// Verify conflict reason is sealed at rest in Postgres and opened on GET /api/meetings/{id}/conflicts.
	var rawConflictReason string
	_ = lf.pool.QueryRow(ctx, `SELECT reason FROM conflict_declarations WHERE id = $1`, conflictID).Scan(&rawConflictReason)
	if rawConflictReason == "Immediate family tie with applicant" {
		t.Fatal("conflict_declarations.reason must be sealed at rest")
	}
	rec = doJSON(t, lf.router, chair, http.MethodGet, "/api/meetings/"+meetingID+"/conflicts", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET conflicts = %d: %s", rec.Code, rec.Body.String())
	}
	var conflictsList struct {
		Conflicts []ConflictDeclaration `json:"conflicts"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &conflictsList)
	if len(conflictsList.Conflicts) != 1 || conflictsList.Conflicts[0].Reason == nil || *conflictsList.Conflicts[0].Reason != "Immediate family tie with applicant" {
		t.Fatalf("unexpected conflicts list: %+v", conflictsList.Conflicts)
	}

	// Conflicted memberB CANNOT propose a decision on app1 (403).
	if rec := doJSON(t, lf.router, memberB, http.MethodPost, "/api/applications/"+app1+"/decisions", map[string]any{
		"outcome":   "confirmed",
		"rationale": "Should be blocked by conflict",
		"meetingId": meetingID,
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("conflicted memberB propose decision expected 403, got %d: %s", rec.Code, rec.Body.String())
	}

	// Non-conflicted chair proposes a human decision linked to meetingID.
	rec = doJSON(t, lf.router, chair, http.MethodPost, "/api/applications/"+app1+"/decisions", map[string]any{
		"outcome":   "confirmed",
		"rationale": "Verified community recognition and family descent records",
		"meetingId": meetingID,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("chair propose decision = %d: %s", rec.Code, rec.Body.String())
	}
	var propResp struct {
		Decision applications.Decision `json:"decision"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &propResp)
	decisionID := propResp.Decision.ID

	// Conflicted memberB CANNOT cast a vote (403) and CANNOT finalise (403) and CANNOT self-clear (403).
	if rec := doJSON(t, lf.router, memberB, http.MethodPatch, "/api/decisions/"+decisionID, map[string]any{
		"operation": "vote",
		"choice":    "for",
		"note":      "Conflicted vote attempt",
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("conflicted memberB vote expected 403, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, lf.router, memberB, http.MethodPatch, "/api/decisions/"+decisionID, map[string]any{
		"operation": "finalise",
		"outcome":   "confirmed",
		"meetingId": meetingID,
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("conflicted memberB finalise expected 403, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, lf.router, memberB, http.MethodPost, "/api/conflicts/"+conflictID+"/clear", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("memberB self-clear expected 403, got %d", rec.Code)
	}

	// Non-conflicted chair and memberC cast votes -> both succeed!
	if rec := doJSON(t, lf.router, chair, http.MethodPatch, "/api/decisions/"+decisionID, map[string]any{
		"operation": "vote",
		"choice":    "for",
		"note":      "Chair concurs",
	}); rec.Code != http.StatusOK {
		t.Fatalf("chair vote = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, lf.router, memberC, http.MethodPatch, "/api/decisions/"+decisionID, map[string]any{
		"operation": "vote",
		"choice":    "for",
	}); rec.Code != http.StatusOK {
		t.Fatalf("memberC vote = %d: %s", rec.Code, rec.Body.String())
	}

	// Verify 2 votes stored in decision_votes (0 from conflicted memberB).
	var voteCount, memberBVotes int
	_ = lf.pool.QueryRow(ctx, `SELECT COUNT(*) FROM decision_votes WHERE decision_id = $1`, decisionID).Scan(&voteCount)
	_ = lf.pool.QueryRow(ctx, `SELECT COUNT(*) FROM decision_votes WHERE decision_id = $1 AND voter_user_id = $2`, decisionID, memberB.UserID).Scan(&memberBVotes)
	if voteCount != 2 || memberBVotes != 0 {
		t.Fatalf("unexpected vote counts: total=%d memberB=%d", voteCount, memberBVotes)
	}

	// Non-conflicted chair finalises the human decision -> app1 transitions to decided.
	if rec := doJSON(t, lf.router, chair, http.MethodPatch, "/api/decisions/"+decisionID, map[string]any{
		"operation": "finalise",
		"outcome":   "confirmed",
		"note":      "Confirmed unanimously by non-conflicted quorum",
		"meetingId": meetingID,
	}); rec.Code != http.StatusOK {
		t.Fatalf("chair finalise = %d: %s", rec.Code, rec.Body.String())
	}
	var app1Status string
	_ = lf.pool.QueryRow(ctx, `SELECT status FROM applications WHERE id = $1`, app1).Scan(&app1Status)
	if app1Status != "decided" {
		t.Fatalf("expected app1 status decided after finalise, got %q", app1Status)
	}

	// 10. MEETING_HELD immutability: once a decision is finalised on meetingID,
	// neither PATCH nor DELETE may alter or cancel the sitting (409 MEETING_HELD).
	for _, tc := range []struct {
		method string
		body   any
	}{
		{http.MethodPatch, map[string]any{"title": "Tampered After Decision"}},
		{http.MethodDelete, nil},
	} {
		rec := doJSON(t, lf.router, chair, tc.method, "/api/meetings/"+meetingID, tc.body)
		if rec.Code != http.StatusConflict {
			t.Fatalf("%s held meeting expected 409, got %d: %s", tc.method, rec.Code, rec.Body.String())
		}
		var env middleware.ErrorEnvelope
		_ = json.Unmarshal(rec.Body.Bytes(), &env)
		if env.Code != "MEETING_HELD" {
			t.Fatalf("expected MEETING_HELD code, got %+v", env)
		}
	}

	// 11. Confidential minutes recording + sealing + concurrency + MEETING_HELD on minutes-only meeting.
	secretMinutes := "CONFIDENTIAL-MINUTES-ELDERS-DELIBERATION-552"
	rec = doJSON(t, lf.router, chair, http.MethodPost, "/api/meetings/"+meetingID+"/minutes", map[string]any{
		"minutes":        secretMinutes,
		"seenRecordedAt": nil,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST minutes = %d: %s", rec.Code, rec.Body.String())
	}
	var minResp struct {
		Meeting Meeting `json:"meeting"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &minResp)
	if minResp.Meeting.Minutes == nil || *minResp.Meeting.Minutes != secretMinutes || minResp.Meeting.MinutesRecordedAt == nil {
		t.Fatalf("unexpected minutes response: %+v", minResp.Meeting)
	}
	var rawMinutes string
	_ = lf.pool.QueryRow(ctx, `SELECT minutes FROM meetings WHERE id = $1`, meetingID).Scan(&rawMinutes)
	if rawMinutes == secretMinutes {
		t.Fatal("meetings.minutes must be sealed at rest")
	}
	// Stale seenRecordedAt -> 409.
	if rec := doJSON(t, lf.router, chair, http.MethodPost, "/api/meetings/"+meetingID+"/minutes", map[string]any{
		"minutes":        "Overwrite attempt",
		"seenRecordedAt": nil,
	}); rec.Code != http.StatusConflict {
		t.Fatalf("stale minutes seenRecordedAt expected 409, got %d", rec.Code)
	}
	// Matching seenRecordedAt -> 200.
	if rec := doJSON(t, lf.router, chair, http.MethodPost, "/api/meetings/"+meetingID+"/minutes", map[string]any{
		"minutes":        secretMinutes + " (amended)",
		"seenRecordedAt": minResp.Meeting.MinutesRecordedAt.UTC().Format(time.RFC3339Nano),
	}); rec.Code != http.StatusOK {
		t.Fatalf("matching minutes seenRecordedAt expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// 12. Cancel meeting2 (unheld) and verify cancelled-meeting write guards + idempotent cancel.
	rec = doJSON(t, lf.router, chair, http.MethodDelete, "/api/meetings/"+meeting2ID, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("cancel meeting2 = %d: %s", rec.Code, rec.Body.String())
	}
	// Second cancel is idempotent (200).
	if rec := doJSON(t, lf.router, chair, http.MethodDelete, "/api/meetings/"+meeting2ID, nil); rec.Code != http.StatusOK {
		t.Fatalf("idempotent second cancel expected 200, got %d", rec.Code)
	}
	// Cancelled meeting rejects update, agenda add, bulk agenda add, attendance, quorum, minutes (all 403).
	for _, check := range []struct {
		name   string
		method string
		path   string
		body   any
	}{
		{"update", http.MethodPatch, "/api/meetings/" + meeting2ID, map[string]any{"title": "Revive"}},
		{"addAgenda", http.MethodPost, "/api/meetings/" + meeting2ID + "/agenda", map[string]any{"applicationId": app3}},
		{"bulkAgenda", http.MethodPost, "/api/meetings/" + meeting2ID + "/agenda/bulk", map[string]any{"applicationIds": []string{app3}}},
		{"attendance", http.MethodPost, "/api/meetings/" + meeting2ID + "/attendance", map[string]any{"userId": memberB.UserID, "present": true}},
		{"quorum", http.MethodPost, "/api/meetings/" + meeting2ID + "/quorum", map[string]any{"present": true}},
		{"minutes", http.MethodPost, "/api/meetings/" + meeting2ID + "/minutes", map[string]any{"minutes": "Late minutes"}},
	} {
		if rec := doJSON(t, lf.router, chair, check.method, check.path, check.body); rec.Code != http.StatusForbidden {
			t.Errorf("cancelled meeting %s expected 403, got %d: %s", check.name, rec.Code, rec.Body.String())
		}
	}

	// Verify audit trail captured core lifecycle actions.
	for _, action := range []string{
		"meeting.created",
		"meeting.updated",
		"meeting.cancelled",
		"meeting.agenda_changed",
		"meeting.attendance_recorded",
		"meeting.quorum_attested",
		"meeting.minutes_recorded",
		"meeting_pack.viewed",
		"conflict.declared",
		"decision.proposed",
		"vote.cast",
		"decision.finalised",
	} {
		var count int
		if err := lf.pool.QueryRow(ctx,
			`SELECT COUNT(*) FROM audit_events WHERE organisation_id = $1 AND action = $2`,
			orgID, action,
		).Scan(&count); err != nil {
			t.Fatalf("query audit %s: %v", action, err)
		}
		if count == 0 {
			t.Errorf("expected at least 1 audit_events row for action %q", action)
		}
	}
}

// TestCalendarLifecycleConfidentialityICSAndOutlookSync verifies:
//   - Confidential committee minutes, notes, and quorumNote NEVER leak into ICS
//     export (`GET /api/calendar/meetings`) or calendar event payloads.
//   - Full calendar events CRUD, optimistic concurrency, reschedule reminder
//     re-arming, attendees (internal + external), RSVP permission boundaries,
//     guest invitations (`POST /invite`), reminders + live Postgres
//     `FindDueReminders`, soft-delete guards against mutating attendees on a
//     deleted event, and ICS import edge cases (413, cancelled, unreadable, UID dedupe).
//   - `EnqueueOutlookEventSync` fires accurately on create, update, attendee
//     mutations, and delete/cancel — and carries ONLY IDs/flags, never confidential text.
func TestCalendarLifecycleConfidentialityICSAndOutlookSync(t *testing.T) {
	lf := newLifecycleFixture(t)
	ctx := context.Background()

	orgID := lf.seedOrg(t, "Gumbaynggirr LALC")
	chair := lf.seedMember(t, orgID, "Chair Sam", []string{"committee-chair"}, committeeChairPerms())
	viewer := lf.seedMember(t, orgID, "Member Pat", []string{"committee-member"}, map[string]bool{
		string(permissions.PermCalendarReadAny): true,
	})
	otherMember := lf.seedMember(t, orgID, "Member Lee", []string{"committee-member"}, map[string]bool{
		string(permissions.PermCalendarReadAny): true,
	})

	start := time.Now().UTC().Add(36 * time.Hour).Truncate(time.Second)
	end := start.Add(90 * time.Minute)

	secretNotes := "SUPER-SECRET-COMMITTEE-NOTES-8841"
	secretQuorum := "SUPER-SECRET-QUORUM-NOTE-8842"
	secretMinutes := "SUPER-SECRET-DELIBERATION-MINUTES-8843"

	// 1. Create meeting with confidential notes, quorumNote, and minutes.
	rec := doJSON(t, lf.router, chair, http.MethodPost, "/api/meetings", map[string]any{
		"title":          "Confidentiality Audit Sitting",
		"scheduledStart": start.Format(time.RFC3339),
		"scheduledEnd":   end.Format(time.RFC3339),
		"location":       "Elders Boardroom",
		"notes":          secretNotes,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create meeting = %d: %s", rec.Code, rec.Body.String())
	}
	var mResp struct {
		Meeting Meeting `json:"meeting"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &mResp)
	meetingID := mResp.Meeting.ID

	if calls := lf.takeOutlookCalls(); len(calls) != 1 || calls[0] != (outlookSyncEvent{
		OrgID: orgID, EntityType: "meeting", EntityID: meetingID, Deleted: false,
	}) {
		t.Fatalf("unexpected meeting create Outlook sync calls: %+v", calls)
	}

	if rec := doJSON(t, lf.router, chair, http.MethodPost, "/api/meetings/"+meetingID+"/quorum", map[string]any{
		"present": true,
		"note":    secretQuorum,
	}); rec.Code != http.StatusOK {
		t.Fatalf("attest quorum = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, lf.router, chair, http.MethodPost, "/api/meetings/"+meetingID+"/minutes", map[string]any{
		"minutes": secretMinutes,
	}); rec.Code != http.StatusOK {
		t.Fatalf("record minutes = %d: %s", rec.Code, rec.Body.String())
	}
	// Recording confidential quorum/minutes must NOT trigger Outlook sync.
	if calls := lf.takeOutlookCalls(); len(calls) != 0 {
		t.Fatalf("quorum/minutes must not fire Outlook sync, got %+v", calls)
	}

	// 2. ICS Export regression check: confidential notes, quorumNote, and minutes MUST NEVER appear!
	rec = doJSON(t, lf.router, chair, http.MethodGet, "/api/calendar/meetings", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/calendar/meetings = %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/calendar") {
		t.Fatalf("unexpected ICS Content-Type: %q", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "private, no-store" {
		t.Fatalf("unexpected ICS Cache-Control: %q", cc)
	}
	icsBody := rec.Body.String()
	if !strings.Contains(icsBody, "SUMMARY:Confidentiality Audit Sitting") || !strings.Contains(icsBody, "LOCATION:Elders Boardroom") {
		t.Fatalf("ICS missing public schedule fields:\n%s", icsBody)
	}
	for _, secret := range []string{secretNotes, secretQuorum, secretMinutes, "DESCRIPTION:"} {
		if strings.Contains(icsBody, secret) {
			t.Fatalf("CONFIDENTIALITY LEAK: ICS export contained %q:\n%s", secret, icsBody)
		}
	}

	// Re-importing our own exported ICS must deduplicate by <meetingID>@blakpath UID (AlreadyHere=1, Created=0).
	rec = doJSON(t, lf.router, chair, http.MethodPost, "/api/calendar/import", map[string]any{"ics": icsBody})
	if rec.Code != http.StatusOK {
		t.Fatalf("re-import exported ICS = %d: %s", rec.Code, rec.Body.String())
	}
	var reimpRes MeetingImportResult
	_ = json.Unmarshal(rec.Body.Bytes(), &reimpRes)
	if reimpRes.Created != 0 || reimpRes.AlreadyHere != 1 {
		t.Fatalf("expected exported UID dedupe (Created=0, AlreadyHere=1), got %+v", reimpRes)
	}

	// ICS import edge cases: empty -> 400, >1MiB -> 413, cancelled + unreadable + untitled.
	if rec := doJSON(t, lf.router, chair, http.MethodPost, "/api/calendar/import", map[string]any{"ics": ""}); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty ICS expected 400, got %d", rec.Code)
	}
	oversized := strings.Repeat("A", maxICSBytes+1)
	if rec := doJSON(t, lf.router, chair, http.MethodPost, "/api/calendar/import", map[string]any{"ics": oversized}); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized ICS expected 413, got %d", rec.Code)
	}
	mixedICS := strings.Join([]string{
		"BEGIN:VCALENDAR",
		"VERSION:2.0",
		"BEGIN:VEVENT",
		"UID:cancelled-1@ext",
		"DTSTART:" + start.Add(24*time.Hour).Format("20060102T150405Z"),
		"SUMMARY:Cancelled External",
		"STATUS:CANCELLED",
		"END:VEVENT",
		"BEGIN:VEVENT",
		"UID:bad-date@ext",
		"DTSTART:NOTADATE",
		"SUMMARY:Unreadable Event",
		"END:VEVENT",
		"BEGIN:VEVENT",
		"UID:untitled-1@ext",
		"DTSTART:" + start.Add(48*time.Hour).Format("20060102T150405Z"),
		"END:VEVENT",
		"END:VCALENDAR",
	}, "\r\n")
	rec = doJSON(t, lf.router, chair, http.MethodPost, "/api/calendar/import", map[string]any{"ics": mixedICS})
	if rec.Code != http.StatusOK {
		t.Fatalf("mixed ICS import = %d: %s", rec.Code, rec.Body.String())
	}
	var mixedRes MeetingImportResult
	_ = json.Unmarshal(rec.Body.Bytes(), &mixedRes)
	if mixedRes.Created != 1 || mixedRes.Cancelled != 1 || mixedRes.Unreadable != 1 {
		t.Fatalf("unexpected mixed ICS result: %+v", mixedRes)
	}

	// 3. Calendar Event CRUD + linked meetingId + soft-deleted meetingId guard.
	deletedMeetingID := db.NewUUIDv7()
	if _, err := lf.pool.Exec(ctx,
		`INSERT INTO meetings (id, organisation_id, title, scheduled_start, status, deleted_at)
		 VALUES ($1, $2, 'Deleted Sitting', $3, 'scheduled', now())`,
		deletedMeetingID, orgID, start,
	); err != nil {
		t.Fatalf("insert soft-deleted meeting: %v", err)
	}
	if rec := doJSON(t, lf.router, chair, http.MethodPost, "/api/calendar/events", map[string]any{
		"title":     "Linked To Deleted Meeting",
		"startAt":   start.Format(time.RFC3339),
		"meetingId": deletedMeetingID,
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("linking calendar event to soft-deleted meeting expected 403, got %d: %s", rec.Code, rec.Body.String())
	}

	// Validation checks on CreateCalendarEvent: invalid RRULE, invalid EXDATE, end <= start.
	if rec := doJSON(t, lf.router, chair, http.MethodPost, "/api/calendar/events", map[string]any{
		"title":   "Bad RRULE",
		"startAt": start.Format(time.RFC3339),
		"rrule":   "FREQ=MONTHLY;COUNT=2",
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid rrule expected 400, got %d", rec.Code)
	}
	if rec := doJSON(t, lf.router, chair, http.MethodPost, "/api/calendar/events", map[string]any{
		"title":   "Bad EXDATE",
		"startAt": start.Format(time.RFC3339),
		"exdate":  "2026-07-01",
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid exdate expected 400, got %d", rec.Code)
	}

	exDateVal := start.Add(7 * 24 * time.Hour).Format("20060102T150405Z")
	rec = doJSON(t, lf.router, chair, http.MethodPost, "/api/calendar/events", map[string]any{
		"title":       "Community Consultation",
		"description": "Public information session",
		"location":    "Cultural Centre",
		"resource":    "Meeting Room 2",
		"startAt":     start.Format(time.RFC3339),
		"endAt":       end.Format(time.RFC3339),
		"allDay":      false,
		"rrule":       "FREQ=WEEKLY;COUNT=4",
		"exdate":      exDateVal,
		"timezone":    "Australia/Sydney",
		"meetingId":   meetingID,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/calendar/events = %d: %s", rec.Code, rec.Body.String())
	}
	var evCreate CalendarEventMutationResult
	_ = json.Unmarshal(rec.Body.Bytes(), &evCreate)
	eventID := evCreate.Event.ID
	if calls := lf.takeOutlookCalls(); len(calls) != 1 || calls[0] != (outlookSyncEvent{
		OrgID: orgID, EntityType: "calendar_event", EntityID: eventID, Deleted: false,
	}) {
		t.Fatalf("expected calendar_event create Outlook sync, got %+v", calls)
	}

	// GET /api/calendar/events with range filters & invalid range (to < from -> 400).
	if rec := doJSON(t, lf.router, viewer, http.MethodGet,
		fmt.Sprintf("/api/calendar/events?from=%s&to=%s", end.Format(time.RFC3339), start.Add(-time.Hour).Format(time.RFC3339)), nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("inverted date range expected 400, got %d", rec.Code)
	}
	rec = doJSON(t, lf.router, viewer, http.MethodGet,
		fmt.Sprintf("/api/calendar/events?from=%s&to=%s", start.Add(-time.Hour).Format(time.RFC3339), end.Format(time.RFC3339)), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/calendar/events = %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), secretNotes) || strings.Contains(rec.Body.String(), secretMinutes) || strings.Contains(rec.Body.String(), secretQuorum) {
		t.Fatalf("calendar event list leaked confidential committee fields: %s", rec.Body.String())
	}

	// 4. Attendees (internal + external), RSVP permission boundary, InviteAttendees, RemoveAttendee.
	rec = doJSON(t, lf.router, chair, http.MethodPost, "/api/calendar/events/"+eventID+"/attendees", map[string]any{
		"userId":      viewer.UserID,
		"displayName": "Member Pat",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("add internal attendee = %d: %s", rec.Code, rec.Body.String())
	}
	var attInternal struct {
		Attendee CalendarAttendee `json:"attendee"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &attInternal)
	internalAttID := attInternal.Attendee.ID

	rec = doJSON(t, lf.router, chair, http.MethodPost, "/api/calendar/events/"+eventID+"/attendees", map[string]any{
		"email":       "guest.elder@example.org",
		"displayName": "Guest Elder",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("add external attendee = %d: %s", rec.Code, rec.Body.String())
	}
	var attExternal struct {
		Attendee CalendarAttendee `json:"attendee"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &attExternal)
	externalAttID := attExternal.Attendee.ID
	if calls := lf.takeOutlookCalls(); len(calls) != 2 {
		t.Fatalf("expected 2 Outlook sync calls for 2 attendees, got %+v", calls)
	}

	// Viewer CAN RSVP for self, CANNOT RSVP for external guest, invalid RSVP status -> 400.
	if rec := doJSON(t, lf.router, viewer, http.MethodPatch, "/api/calendar/attendees/"+internalAttID, map[string]any{
		"responseStatus": "tentative",
	}); rec.Code != http.StatusOK {
		t.Fatalf("self RSVP expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, lf.router, otherMember, http.MethodPatch, "/api/calendar/attendees/"+internalAttID, map[string]any{
		"responseStatus": "declined",
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("other member RSVP without update-any expected 403, got %d", rec.Code)
	}
	if rec := doJSON(t, lf.router, viewer, http.MethodPatch, "/api/calendar/attendees/"+internalAttID, map[string]any{
		"responseStatus": "maybe",
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid RSVP status expected 400, got %d", rec.Code)
	}
	if calls := lf.takeOutlookCalls(); len(calls) != 1 || calls[0].EntityID != eventID {
		t.Fatalf("expected 1 Outlook sync call on RSVP, got %+v", calls)
	}

	// POST /api/calendar/events/{id}/invite emails ONLY email-only external guests, seals in correspondence_messages, and enqueues email.
	rec = doJSON(t, lf.router, chair, http.MethodPost, "/api/calendar/events/"+eventID+"/invite", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /invite = %d: %s", rec.Code, rec.Body.String())
	}
	var invRes InviteAttendeesResult
	_ = json.Unmarshal(rec.Body.Bytes(), &invRes)
	if invRes.Invited != 1 || invRes.NotQueued != 0 {
		t.Fatalf("unexpected invite result: %+v", invRes)
	}
	emailCalls := lf.takeEmailCalls()
	if len(emailCalls) != 1 || emailCalls[0].OrgID != orgID {
		t.Fatalf("expected 1 queued email call, got %+v", emailCalls)
	}
	var rawSubj string
	if err := lf.pool.QueryRow(ctx, `SELECT subject FROM correspondence_messages WHERE id = $1`, emailCalls[0].MessageID).Scan(&rawSubj); err != nil {
		t.Fatalf("read correspondence_messages: %v", err)
	}
	if strings.Contains(rawSubj, "Community Consultation") {
		t.Fatal("correspondence_messages.subject must be sealed at rest")
	}

	// Remove external attendee -> fires Outlook sync.
	if rec := doJSON(t, lf.router, chair, http.MethodDelete, "/api/calendar/attendees/"+externalAttID, nil); rec.Code != http.StatusOK {
		t.Fatalf("DELETE attendee = %d: %s", rec.Code, rec.Body.String())
	}
	if calls := lf.takeOutlookCalls(); len(calls) != 1 || calls[0].Deleted {
		t.Fatalf("expected 1 non-deleted Outlook sync call on remove attendee, got %+v", calls)
	}

	// 5. Reminders + live Postgres FindDueReminders + UpdateCalendarEvent re-arming + concurrency.
	rec = doJSON(t, lf.router, chair, http.MethodPost, "/api/calendar/events/"+eventID+"/reminders", map[string]any{
		"minutesBefore": 60 * 48, // 2 days before -> due right now since event is 36h away!
		"channel":       "email",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST reminder = %d: %s", rec.Code, rec.Body.String())
	}
	var remResp struct {
		Reminder CalendarReminder `json:"reminder"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &remResp)
	remID := remResp.Reminder.ID

	// Validation errors on AddReminder: negative, >MaxReminderMinutesBefore, bad channel.
	if rec := doJSON(t, lf.router, chair, http.MethodPost, "/api/calendar/events/"+eventID+"/reminders", map[string]any{
		"minutesBefore": -1,
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("negative minutesBefore expected 400, got %d", rec.Code)
	}
	if rec := doJSON(t, lf.router, chair, http.MethodPost, "/api/calendar/events/"+eventID+"/reminders", map[string]any{
		"minutesBefore": MaxReminderMinutesBefore + 1,
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("excessive minutesBefore expected 400, got %d", rec.Code)
	}
	if rec := doJSON(t, lf.router, chair, http.MethodPost, "/api/calendar/events/"+eventID+"/reminders", map[string]any{
		"minutesBefore": 15,
		"channel":       "sms",
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid reminder channel expected 400, got %d", rec.Code)
	}

	// Live Postgres FindDueReminders check!
	due, err := FindDueReminders(ctx, lf.pool, orgID, time.Now().UTC(), 50)
	if err != nil {
		t.Fatalf("FindDueReminders live Postgres failed: %v", err)
	}
	if len(due) != 1 || due[0].ReminderID != remID {
		t.Fatalf("expected reminder %s in due list, got %+v", remID, due)
	}

	// Mark reminder as sent, then reschedule the event via PATCH -> sent_at MUST be cleared (re-armed)!
	if _, err := lf.pool.Exec(ctx, `UPDATE calendar_event_reminders SET sent_at = now() WHERE id = $1`, remID); err != nil {
		t.Fatalf("mark reminder sent: %v", err)
	}
	// GET /api/calendar/events/{id} verifies event + attendees + reminders (and NO confidential committee fields).
	rec = doJSON(t, lf.router, viewer, http.MethodGet, "/api/calendar/events/"+eventID, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/calendar/events/{id} = %d: %s", rec.Code, rec.Body.String())
	}
	var evDetails CalendarEventDetails
	_ = json.Unmarshal(rec.Body.Bytes(), &evDetails)
	if len(evDetails.Attendees) != 1 || len(evDetails.Reminders) != 1 || evDetails.Reminders[0].SentAt == nil {
		t.Fatalf("unexpected event details before reschedule: %+v", evDetails)
	}

	// Stale optimistic expected baseline on PATCH -> 409 CONCURRENCY_CONFLICT.
	if rec := doJSON(t, lf.router, chair, http.MethodPatch, "/api/calendar/events/"+eventID, map[string]any{
		"title": "Should Conflict",
		"expected": map[string]any{
			"title": "Stale Title",
		},
	}); rec.Code != http.StatusConflict {
		t.Fatalf("stale event expected expected 409, got %d: %s", rec.Code, rec.Body.String())
	}

	// Reschedule + update all fields with matching expected baseline.
	movedStart := start.Add(3 * time.Hour)
	movedEnd := movedStart.Add(2 * time.Hour)
	rec = doJSON(t, lf.router, chair, http.MethodPatch, "/api/calendar/events/"+eventID, map[string]any{
		"title":       "Community Consultation (Rescheduled)",
		"description": "Updated agenda summary",
		"location":    "Main Hall",
		"resource":    "Meeting Room 3",
		"startAt":     movedStart.Format(time.RFC3339),
		"endAt":       movedEnd.Format(time.RFC3339),
		"allDay":      false,
		"rrule":       nil,
		"exdate":      nil,
		"status":      "scheduled",
		"expected": map[string]any{
			"title":       "Community Consultation",
			"description": "Public information session",
			"location":    "Cultural Centre",
			"resource":    "Meeting Room 2",
			"startAt":     start.Format(time.RFC3339),
			"endAt":       end.Format(time.RFC3339),
			"allDay":      false,
			"rrule":       "FREQ=WEEKLY;COUNT=4",
			"status":      "scheduled",
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/calendar/events/{id} = %d: %s", rec.Code, rec.Body.String())
	}
	if calls := lf.takeOutlookCalls(); len(calls) != 1 || calls[0].EntityID != eventID || calls[0].Deleted {
		t.Fatalf("expected 1 Outlook sync call on calendar update, got %+v", calls)
	}
	// Verify reminder sent_at was re-armed (cleared to NULL).
	var remSentAt *time.Time
	_ = lf.pool.QueryRow(ctx, `SELECT sent_at FROM calendar_event_reminders WHERE id = $1`, remID).Scan(&remSentAt)
	if remSentAt != nil {
		t.Fatalf("expected reminder sent_at to be cleared on reschedule, got %v", *remSentAt)
	}

	// 6. Soft-delete calendar event -> fires Outlook sync with deleted=true AND blocks further attendee/reminder mutations!
	if rec := doJSON(t, lf.router, chair, http.MethodDelete, "/api/calendar/events/"+eventID, nil); rec.Code != http.StatusOK {
		t.Fatalf("DELETE /api/calendar/events/{id} = %d: %s", rec.Code, rec.Body.String())
	}
	if calls := lf.takeOutlookCalls(); len(calls) != 1 || calls[0] != (outlookSyncEvent{
		OrgID: orgID, EntityType: "calendar_event", EntityID: eventID, Deleted: true,
	}) {
		t.Fatalf("expected deleted=true Outlook sync call, got %+v", calls)
	}

	// Regression check: soft-deleted event rejects attendee RSVP/remove/add and does NOT fire a non-deleted Outlook sync!
	if rec := doJSON(t, lf.router, viewer, http.MethodPatch, "/api/calendar/attendees/"+internalAttID, map[string]any{
		"responseStatus": "accepted",
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("RSVP on soft-deleted event expected 403, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, lf.router, chair, http.MethodDelete, "/api/calendar/attendees/"+internalAttID, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("remove attendee on soft-deleted event expected 403, got %d", rec.Code)
	}
	if rec := doJSON(t, lf.router, chair, http.MethodGet, "/api/calendar/events/"+eventID, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("GET soft-deleted event expected 403, got %d", rec.Code)
	}
	if calls := lf.takeOutlookCalls(); len(calls) != 0 {
		t.Fatalf("mutations on soft-deleted event must not fire Outlook sync, got %+v", calls)
	}
}

// TestCrossTenantIsolationAndPermissionBoundaries verifies strict tenant
// boundaries between Org A and Org B across every meeting, agenda, attendance,
// quorum, minutes, conflict, pack, calendar event, attendee, reminder, and ICS
// endpoint — plus role/permission boundaries for applicant (zero perms) and
// read-only viewer roles.
func TestCrossTenantIsolationAndPermissionBoundaries(t *testing.T) {
	lf := newLifecycleFixture(t)

	orgA := lf.seedOrg(t, "Org Alpha LALC")
	orgB := lf.seedOrg(t, "Org Beta LALC")

	chairA := lf.seedMember(t, orgA, "Chair Alpha", []string{"committee-chair"}, committeeChairPerms())
	chairB := lf.seedMember(t, orgB, "Chair Beta", []string{"committee-chair"}, committeeChairPerms())
	memberB2 := lf.seedMember(t, orgB, "Member Beta 2", []string{"committee-member"}, committeeMemberPerms())

	applicantA := lf.seedMember(t, orgA, "Applicant Only", []string{"applicant"}, map[string]bool{})
	readOnlyA := lf.seedMember(t, orgA, "Records Viewer", []string{"records-officer"}, map[string]bool{
		string(permissions.PermMeetingPackAccess): true,
		string(permissions.PermCalendarReadAny):   true,
	})

	appA := lf.seedApplication(t, orgA, "ready_for_committee")
	appB := lf.seedApplication(t, orgB, "ready_for_committee")

	start := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Second)
	end := start.Add(time.Hour)

	// Seed Org A meeting & calendar event.
	rec := doJSON(t, lf.router, chairA, http.MethodPost, "/api/meetings", map[string]any{
		"title":          "Alpha Sitting",
		"scheduledStart": start.Format(time.RFC3339),
		"scheduledEnd":   end.Format(time.RFC3339),
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create meetingA = %d: %s", rec.Code, rec.Body.String())
	}
	var mAResp struct{ Meeting Meeting }
	_ = json.Unmarshal(rec.Body.Bytes(), &mAResp)
	meetingA := mAResp.Meeting.ID

	rec = doJSON(t, lf.router, chairA, http.MethodPost, "/api/calendar/events", map[string]any{
		"title":   "Alpha Calendar Event",
		"startAt": start.Format(time.RFC3339),
		"endAt":   end.Format(time.RFC3339),
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create eventA = %d", rec.Code)
	}
	var evAResp CalendarEventMutationResult
	_ = json.Unmarshal(rec.Body.Bytes(), &evAResp)
	eventA := evAResp.Event.ID

	// Seed Org B meeting, agenda item, conflict, calendar event, attendee, reminder.
	rec = doJSON(t, lf.router, chairB, http.MethodPost, "/api/meetings", map[string]any{
		"title":          "Beta Secret Sitting",
		"scheduledStart": start.Format(time.RFC3339),
		"scheduledEnd":   end.Format(time.RFC3339),
		"notes":          "BETA-PRIVATE-NOTES",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create meetingB = %d: %s", rec.Code, rec.Body.String())
	}
	var mBResp struct{ Meeting Meeting }
	_ = json.Unmarshal(rec.Body.Bytes(), &mBResp)
	meetingB := mBResp.Meeting.ID

	rec = doJSON(t, lf.router, chairB, http.MethodPost, "/api/meetings/"+meetingB+"/agenda", map[string]any{
		"applicationId": appB,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("agendaB = %d", rec.Code)
	}
	var itemBResp struct{ Item AgendaItem }
	_ = json.Unmarshal(rec.Body.Bytes(), &itemBResp)
	itemB := itemBResp.Item.ID

	rec = doJSON(t, lf.router, memberB2, http.MethodPost, "/api/meetings/"+meetingB+"/conflicts", map[string]any{
		"applicationId": appB,
		"reason":        "Beta private conflict",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("conflictB = %d", rec.Code)
	}
	var confBResp struct{ Conflict ConflictDeclaration }
	_ = json.Unmarshal(rec.Body.Bytes(), &confBResp)
	conflictB := confBResp.Conflict.ID

	rec = doJSON(t, lf.router, chairB, http.MethodPost, "/api/calendar/events", map[string]any{
		"title":   "Beta Private Event",
		"startAt": start.Format(time.RFC3339),
		"endAt":   end.Format(time.RFC3339),
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("eventB = %d", rec.Code)
	}
	var evBResp CalendarEventMutationResult
	_ = json.Unmarshal(rec.Body.Bytes(), &evBResp)
	eventB := evBResp.Event.ID

	rec = doJSON(t, lf.router, chairB, http.MethodPost, "/api/calendar/events/"+eventB+"/attendees", map[string]any{
		"userId": memberB2.UserID,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("attendeeB = %d", rec.Code)
	}
	var attBResp struct{ Attendee CalendarAttendee }
	_ = json.Unmarshal(rec.Body.Bytes(), &attBResp)
	attendeeB := attBResp.Attendee.ID

	rec = doJSON(t, lf.router, chairB, http.MethodPost, "/api/calendar/events/"+eventB+"/reminders", map[string]any{
		"minutesBefore": 30,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("reminderB = %d", rec.Code)
	}
	var remBResp struct{ Reminder CalendarReminder }
	_ = json.Unmarshal(rec.Body.Bytes(), &remBResp)
	reminderB := remBResp.Reminder.ID

	// 1. Cross-tenant isolation: Org A list/export endpoints MUST contain zero Org B data.
	for _, listCheck := range []struct {
		path   string
		mustIn string
		noLeak []string
	}{
		{"/api/meetings", "Alpha Sitting", []string{"Beta Secret Sitting", meetingB, "BETA-PRIVATE-NOTES"}},
		{"/api/calendar/meetings", "Alpha Sitting", []string{"Beta Secret Sitting", meetingB, "BETA-PRIVATE-NOTES"}},
		{"/api/calendar/events", "Alpha Calendar Event", []string{"Beta Private Event", eventB}},
	} {
		rec := doJSON(t, lf.router, chairA, http.MethodGet, listCheck.path, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d", listCheck.path, rec.Code)
		}
		body := rec.Body.String()
		if !strings.Contains(body, listCheck.mustIn) {
			t.Fatalf("GET %s missing Org A data %q", listCheck.path, listCheck.mustIn)
		}
		for _, leak := range listCheck.noLeak {
			if strings.Contains(body, leak) {
				t.Fatalf("CROSS-TENANT LEAK in GET %s: found %q", listCheck.path, leak)
			}
		}
	}

	// 2. Cross-tenant direct ID access from Org A targeting Org B resources -> ALL 403!
	crossTenantReqs := []struct {
		name   string
		method string
		path   string
		body   any
	}{
		{"getMeetingB", http.MethodGet, "/api/meetings/" + meetingB, nil},
		{"patchMeetingB", http.MethodPatch, "/api/meetings/" + meetingB, map[string]any{"title": "Hijack"}},
		{"deleteMeetingB", http.MethodDelete, "/api/meetings/" + meetingB, nil},
		{"listAgendaB", http.MethodGet, "/api/meetings/" + meetingB + "/agenda", nil},
		{"addAgendaOnMeetingB", http.MethodPost, "/api/meetings/" + meetingB + "/agenda", map[string]any{"applicationId": appA}},
		{"addAppBToMeetingA", http.MethodPost, "/api/meetings/" + meetingA + "/agenda", map[string]any{"applicationId": appB}},
		{"removeAgendaItemB", http.MethodDelete, "/api/meetings/" + meetingB + "/agenda/" + itemB, nil},
		{"listAttendanceB", http.MethodGet, "/api/meetings/" + meetingB + "/attendance", nil},
		{"recordAttendanceB", http.MethodPost, "/api/meetings/" + meetingB + "/attendance", map[string]any{"userId": chairA.UserID, "present": true}},
		{"recordOrgBUserOnMeetingA", http.MethodPost, "/api/meetings/" + meetingA + "/attendance", map[string]any{"userId": chairB.UserID, "present": true}},
		{"quorumB", http.MethodPost, "/api/meetings/" + meetingB + "/quorum", map[string]any{"present": true}},
		{"minutesB", http.MethodPost, "/api/meetings/" + meetingB + "/minutes", map[string]any{"minutes": "Injected"}},
		{"packB", http.MethodGet, "/api/meetings/" + meetingB + "/pack", nil},
		{"listConflictsB", http.MethodGet, "/api/meetings/" + meetingB + "/conflicts", nil},
		{"declareConflictOnMeetingB", http.MethodPost, "/api/meetings/" + meetingB + "/conflicts", map[string]any{"applicationId": appA}},
		{"declareConflictOnAppB", http.MethodPost, "/api/meetings/" + meetingA + "/conflicts", map[string]any{"applicationId": appB}},
		{"clearConflictB", http.MethodPost, "/api/conflicts/" + conflictB + "/clear", nil},
		{"getEventB", http.MethodGet, "/api/calendar/events/" + eventB, nil},
		{"patchEventB", http.MethodPatch, "/api/calendar/events/" + eventB, map[string]any{"title": "Hijack"}},
		{"deleteEventB", http.MethodDelete, "/api/calendar/events/" + eventB, nil},
		{"createEventLinkedToMeetingB", http.MethodPost, "/api/calendar/events", map[string]any{"title": "Cross Link", "startAt": start.Format(time.RFC3339), "meetingId": meetingB}},
		{"addAttendeeEventB", http.MethodPost, "/api/calendar/events/" + eventB + "/attendees", map[string]any{"email": "x@example.org"}},
		{"addOrgBUserToEventA", http.MethodPost, "/api/calendar/events/" + eventA + "/attendees", map[string]any{"userId": chairB.UserID}},
		{"rsvpAttendeeB", http.MethodPatch, "/api/calendar/attendees/" + attendeeB, map[string]any{"responseStatus": "declined"}},
		{"removeAttendeeB", http.MethodDelete, "/api/calendar/attendees/" + attendeeB, nil},
		{"inviteEventB", http.MethodPost, "/api/calendar/events/" + eventB + "/invite", nil},
		{"addReminderEventB", http.MethodPost, "/api/calendar/events/" + eventB + "/reminders", map[string]any{"minutesBefore": 15}},
		{"removeReminderEventB", http.MethodDelete, "/api/calendar/events/" + eventB + "/reminders/" + reminderB, nil},
	}
	for _, tc := range crossTenantReqs {
		rec := doJSON(t, lf.router, chairA, tc.method, tc.path, tc.body)
		if rec.Code != http.StatusForbidden {
			t.Errorf("cross-tenant %s (%s %s) expected 403, got %d: %s", tc.name, tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// 3. Low-privilege applicant (zero perms) gets 403 on ALL meeting, calendar, and decision routes.
	applicantDenied := []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/api/meetings", nil},
		{http.MethodPost, "/api/meetings", map[string]any{"title": "Rogue", "scheduledStart": start.Format(time.RFC3339)}},
		{http.MethodGet, "/api/meetings/" + meetingA, nil},
		{http.MethodPatch, "/api/meetings/" + meetingA, map[string]any{"title": "Rogue"}},
		{http.MethodDelete, "/api/meetings/" + meetingA, nil},
		{http.MethodGet, "/api/meetings/" + meetingA + "/agenda", nil},
		{http.MethodPost, "/api/meetings/" + meetingA + "/agenda", map[string]any{"applicationId": appA}},
		{http.MethodGet, "/api/meetings/" + meetingA + "/attendance", nil},
		{http.MethodPost, "/api/meetings/" + meetingA + "/attendance", map[string]any{"userId": applicantA.UserID, "present": true}},
		{http.MethodPost, "/api/meetings/" + meetingA + "/quorum", map[string]any{"present": true}},
		{http.MethodPost, "/api/meetings/" + meetingA + "/minutes", map[string]any{"minutes": "Rogue"}},
		{http.MethodGet, "/api/meetings/" + meetingA + "/conflicts", nil},
		{http.MethodPost, "/api/meetings/" + meetingA + "/conflicts", map[string]any{"applicationId": appA}},
		{http.MethodGet, "/api/meetings/" + meetingA + "/pack", nil},
		{http.MethodGet, "/api/calendar/meetings", nil},
		{http.MethodPost, "/api/calendar/import", map[string]any{"ics": "BEGIN:VCALENDAR\r\nEND:VCALENDAR"}},
		{http.MethodGet, "/api/calendar/events", nil},
		{http.MethodPost, "/api/calendar/events", map[string]any{"title": "Rogue", "startAt": start.Format(time.RFC3339)}},
		{http.MethodGet, "/api/calendar/events/" + eventA, nil},
		{http.MethodPatch, "/api/calendar/events/" + eventA, map[string]any{"title": "Rogue"}},
		{http.MethodDelete, "/api/calendar/events/" + eventA, nil},
		{http.MethodPost, "/api/applications/" + appA + "/decisions", map[string]any{"outcome": "confirmed"}},
	}
	for _, tc := range applicantDenied {
		rec := doJSON(t, lf.router, applicantA, tc.method, tc.path, tc.body)
		if rec.Code != http.StatusForbidden {
			t.Errorf("applicant %s %s expected 403, got %d: %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// 4. Read-only records-officer: CAN read meetings/pack/ICS/calendar, CANNOT mutate meetings/events/decisions.
	for _, path := range []string{
		"/api/meetings",
		"/api/meetings/" + meetingA,
		"/api/meetings/" + meetingA + "/agenda",
		"/api/meetings/" + meetingA + "/attendance",
		"/api/meetings/" + meetingA + "/conflicts",
		"/api/meetings/" + meetingA + "/pack",
		"/api/calendar/meetings",
		"/api/calendar/events",
		"/api/calendar/events/" + eventA,
	} {
		if rec := doJSON(t, lf.router, readOnlyA, http.MethodGet, path, nil); rec.Code != http.StatusOK {
			t.Errorf("readOnly GET %s expected 200, got %d: %s", path, rec.Code, rec.Body.String())
		}
	}
	for _, tc := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodPost, "/api/meetings", map[string]any{"title": "No Write", "scheduledStart": start.Format(time.RFC3339)}},
		{http.MethodPatch, "/api/meetings/" + meetingA, map[string]any{"title": "No Write"}},
		{http.MethodDelete, "/api/meetings/" + meetingA, nil},
		{http.MethodPost, "/api/meetings/" + meetingA + "/agenda", map[string]any{"applicationId": appA}},
		{http.MethodPost, "/api/meetings/" + meetingA + "/quorum", map[string]any{"present": true}},
		{http.MethodPost, "/api/meetings/" + meetingA + "/minutes", map[string]any{"minutes": "No Write"}},
		{http.MethodPost, "/api/meetings/" + meetingA + "/conflicts", map[string]any{"applicationId": appA}},
		{http.MethodPost, "/api/calendar/events", map[string]any{"title": "No Write", "startAt": start.Format(time.RFC3339)}},
		{http.MethodPatch, "/api/calendar/events/" + eventA, map[string]any{"title": "No Write"}},
		{http.MethodDelete, "/api/calendar/events/" + eventA, nil},
		{http.MethodPost, "/api/calendar/events/" + eventA + "/invite", nil},
		{http.MethodPost, "/api/calendar/import", map[string]any{"ics": "BEGIN:VCALENDAR\r\nEND:VCALENDAR"}},
		{http.MethodPost, "/api/applications/" + appA + "/decisions", map[string]any{"outcome": "confirmed"}},
	} {
		if rec := doJSON(t, lf.router, readOnlyA, tc.method, tc.path, tc.body); rec.Code != http.StatusForbidden {
			t.Errorf("readOnly %s %s expected 403, got %d: %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}

// TestRecurrenceAllDayDSTAndValidationEdgeCases covers pure recurrence,
// EXDATE, DST fold/gap, all-day booking overlap, and time-formatting edge cases.
func TestRecurrenceAllDayDSTAndValidationEdgeCases(t *testing.T) {
	// ParseRRule clamping & rejections.
	if ParseRRule("") != nil {
		t.Fatal("empty rrule must return nil")
	}
	rLow := ParseRRule("FREQ=DAILY;COUNT=0")
	if rLow == nil || rLow.Count == nil || *rLow.Count != 1 {
		t.Fatalf("COUNT=0 should clamp to 1, got %+v", rLow)
	}
	rHigh := ParseRRule("FREQ=DAILY;COUNT=999")
	if rHigh == nil || rHigh.Count == nil || *rHigh.Count != 365 {
		t.Fatalf("COUNT=999 should clamp to 365, got %+v", rHigh)
	}
	if ParseRRule("FREQ=DAILY;UNTIL=20260230T000000Z") != nil {
		t.Fatal("impossible calendar date Feb 30 must not parse")
	}

	// IsValidExDate.
	if !IsValidExDate("20261001T000000Z,20261008T000000Z") {
		t.Fatal("valid multi-EXDATE rejected")
	}
	if IsValidExDate("2026-10-01") || IsValidExDate("") {
		t.Fatal("invalid EXDATE accepted")
	}

	// DST fall-back fold & spring-forward gap in Australia/Sydney.
	sydney, err := time.LoadLocation("Australia/Sydney")
	if err != nil {
		t.Fatalf("load sydney: %v", err)
	}
	// Fall-back: 2026-04-05 02:30 occurs twice (AEDT UTC+11 then AEST UTC+10); must pick earlier instant.
	foldUTC := wallTimeToUTC(2026, 4, 5, 2, 30, 0, 0, sydney)
	if _, off := foldUTC.In(sydney).Zone(); off != 11*3600 {
		t.Fatalf("fall-back fold should pick earlier AEDT (+11h) instant, got offset=%d (%v)", off, foldUTC)
	}
	// Spring-forward: 2026-10-04 02:30 does not exist (clocks jump 02:00->03:00).
	gapUTC := wallTimeToUTC(2026, 10, 4, 2, 30, 0, 0, sydney)
	if gapUTC.IsZero() {
		t.Fatal("spring-forward gap returned zero time")
	}

	// All-day booking expands to local midnight-to-midnight and collides with timed event on same day.
	room := "Hall A"
	allDayStart := time.Date(2026, 7, 20, 0, 0, 0, 0, sydney).UTC()
	bAllDay := Booking{Resource: &room, StartAt: allDayStart, AllDay: true, Timezone: "Australia/Sydney", Status: "scheduled"}
	timedStart := time.Date(2026, 7, 20, 14, 0, 0, 0, sydney).UTC()
	timedEnd := timedStart.Add(time.Hour)
	bTimed := Booking{Resource: &room, StartAt: timedStart, EndAt: &timedEnd, Timezone: "Australia/Sydney", Status: "scheduled"}
	if !AnyOverlap(BookedTimes(bAllDay, nil), BookedTimes(bTimed, nil)) {
		t.Fatal("all-day booking must overlap timed booking on the same local date")
	}

	// IsOverBefore for UNTIL and DAILY COUNT rules.
	untilRule := "FREQ=DAILY;UNTIL=20260725T000000Z"
	bUntil := Booking{Resource: &room, StartAt: allDayStart, RRule: &untilRule, Timezone: "Australia/Sydney", Status: "scheduled"}
	if IsOverBefore(bUntil, allDayStart.Add(3*24*time.Hour).UnixMilli()) {
		t.Fatal("booking should not be over before UNTIL")
	}
	if !IsOverBefore(bUntil, allDayStart.Add(15*24*time.Hour).UnixMilli()) {
		t.Fatal("booking should be over well after UNTIL")
	}

	// FormatEventTime midnight (12:00 am) & noon (12:00 pm).
	mid := time.Date(2026, 7, 20, 0, 0, 0, 0, sydney)
	noon := time.Date(2026, 7, 20, 12, 0, 0, 0, sydney)
	if s := FormatEventTime(mid, "Australia/Sydney"); !strings.Contains(s, "12:00 am AEST") {
		t.Fatalf("unexpected midnight format: %q", s)
	}
	if s := FormatEventTime(noon, "Australia/Sydney"); !strings.Contains(s, "12:00 pm AEST") {
		t.Fatalf("unexpected noon format: %q", s)
	}
}
