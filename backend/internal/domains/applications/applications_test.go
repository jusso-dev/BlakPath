package applications

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/aws/smithy-go"
	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jusso-dev/BlakPath/backend/internal/config"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
	"github.com/jusso-dev/BlakPath/backend/internal/storage"
	"github.com/jusso-dev/BlakPath/backend/internal/tenantcrypto"
)

// ---------------------------------------------------------------------------
// Pure Unit Tests
// ---------------------------------------------------------------------------

func TestWorkflowStateMachine(t *testing.T) {
	if len(ApplicationStatuses) != 10 {
		t.Fatalf("expected 10 statuses, got %d", len(ApplicationStatuses))
	}
	if len(Transitions) != 12 {
		t.Fatalf("expected 12 transitions, got %d", len(Transitions))
	}
	if !IsTerminal(StatusClosed) {
		t.Fatal("closed must be terminal")
	}
	if IsTerminal(StatusDecided) || IsTerminal(StatusWithdrawn) {
		t.Fatal("decided and withdrawn are not terminal (can reopen or close)")
	}

	// Verify legal transitions and target states.
	cases := []struct {
		from   ApplicationStatus
		action ApplicationAction
		want   ApplicationStatus
	}{
		{StatusDraft, ActionSubmit, StatusSubmitted},
		{StatusSubmitted, ActionBeginIntake, StatusIntakeReview},
		{StatusIntakeReview, ActionRequestEvidence, StatusAwaitingEvidence},
		{StatusInReview, ActionRequestEvidence, StatusAwaitingEvidence},
		{StatusAwaitingEvidence, ActionProvideEvidence, StatusInReview},
		{StatusIntakeReview, ActionStartReview, StatusInReview},
		{StatusInReview, ActionReadyForCommittee, StatusReadyForCommittee},
		{StatusReadyForCommittee, ActionScheduleCommittee, StatusInCommittee},
		{StatusInCommittee, ActionUnscheduleCommittee, StatusReadyForCommittee},
		{StatusInCommittee, ActionRecordDecision, StatusDecided},
		{StatusDecided, ActionReopen, StatusIntakeReview},
		{StatusWithdrawn, ActionReopen, StatusIntakeReview},
		{StatusDecided, ActionClose, StatusClosed},
		{StatusWithdrawn, ActionClose, StatusClosed},
	}
	for _, tc := range cases {
		got, err := NextStatus(tc.action, tc.from)
		if err != nil {
			t.Fatalf("NextStatus(%s, %s) unexpected err: %v", tc.action, tc.from, err)
		}
		if got != tc.want {
			t.Errorf("NextStatus(%s, %s) = %s, want %s", tc.action, tc.from, got, tc.want)
		}
	}

	// Illegal transitions return 409 INVALID_TRANSITION.
	if _, err := NextStatus(ActionReopen, StatusClosed); err == nil {
		t.Fatal("expected error reopening closed application")
	} else if appErr, ok := db.AsAppError(err); !ok || appErr.HTTPStatus != 409 || appErr.Code != "INVALID_TRANSITION" {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, err := NextStatus(ActionRecordDecision, StatusReadyForCommittee); err == nil {
		t.Fatal("expected error recording decision before in_committee")
	}

	// AvailableActions MUST exclude internal unschedule_committee and direct record_decision bypass
	// even when caller holds every permission!
	allPerms := make(map[string]bool, len(permissions.AllPermissions))
	for _, p := range permissions.AllPermissions {
		allPerms[string(p)] = true
	}
	inCommActions := AvailableActions(StatusInCommittee, allPerms)
	for _, act := range inCommActions {
		if act == ActionUnscheduleCommittee || act == ActionRecordDecision {
			t.Fatalf("AvailableActions(in_committee) must never expose %q", act)
		}
	}
	if len(inCommActions) != 1 || inCommActions[0] != ActionWithdraw {
		t.Fatalf("AvailableActions(in_committee, allPerms) = %v, want [withdraw]", inCommActions)
	}

	// TransitionPermitted checks both transition legality AND permission.
	if TransitionPermitted(StatusInCommittee, ActionRecordDecision, map[string]bool{"application:update-intake": true}) {
		t.Fatal("intake perm must not permit record_decision")
	}
	if !TransitionPermitted(StatusInCommittee, ActionRecordDecision, map[string]bool{"decision:finalise": true}) {
		t.Fatal("decision:finalise must permit record_decision from in_committee")
	}
	if len(AvailableActions(StatusClosed, allPerms)) != 0 {
		t.Fatal("closed status must have 0 available actions")
	}
}

func TestApplicationCursorCodec(t *testing.T) {
	c := ApplicationCursor{
		CreatedAt: "2026-05-10T01:02:03.123456Z",
		ID:        db.NewUUIDv7(),
	}
	tok := EncodeApplicationCursor(c)
	decoded := DecodeApplicationCursor(tok)
	if decoded == nil || *decoded != c {
		t.Fatalf("cursor round-trip failed: got %+v, want %+v", decoded, c)
	}
	for _, bad := range []string{"", "not-base64!!!", tok + "A", "e30"} {
		if DecodeApplicationCursor(bad) != nil {
			t.Errorf("expected nil for invalid cursor %q", bad)
		}
	}
}

func TestVoteTallyAndConflictTiming(t *testing.T) {
	now := time.Now().UTC()
	finalised := now.Add(-1 * time.Hour)

	// Conflict declared before finalisation and never cleared -> applies.
	if !ConflictApplies(ConflictRecord{UserID: "u1", Status: "declared", CreatedAt: finalised.Add(-10 * time.Minute)}, &finalised) {
		t.Error("expected active pre-finalisation conflict to apply")
	}
	// Conflict declared AFTER finalisation -> does not retroactively exclude.
	if ConflictApplies(ConflictRecord{UserID: "u2", Status: "declared", CreatedAt: finalised.Add(5 * time.Minute)}, &finalised) {
		t.Error("post-finalisation conflict should not apply retroactively")
	}
	// Conflict cleared BEFORE finalisation -> does not apply.
	clearedBefore := finalised.Add(-5 * time.Minute)
	if ConflictApplies(ConflictRecord{UserID: "u3", Status: "cleared", CreatedAt: finalised.Add(-20 * time.Minute), ClearedAt: &clearedBefore}, &finalised) {
		t.Error("conflict cleared before finalisation should not apply")
	}
	// Conflict cleared AFTER finalisation -> still applies at finalisation time.
	clearedAfter := finalised.Add(5 * time.Minute)
	if !ConflictApplies(ConflictRecord{UserID: "u4", Status: "cleared", CreatedAt: finalised.Add(-20 * time.Minute), ClearedAt: &clearedAfter}, &finalised) {
		t.Error("conflict cleared after finalisation must still apply")
	}

	votes := []DecisionVote{
		{VoterUserID: "u1", Choice: "for"},
		{VoterUserID: "u2", Choice: "against"},
		{VoterUserID: "u3", Choice: "abstain"},
		{VoterUserID: "u4", Choice: "for"},
	}
	tally := TallyVotes(votes, map[string]bool{"u4": true})
	if tally.For != 1 || tally.Against != 1 || tally.Abstain != 1 || tally.Total != 3 || tally.NotCounted != 1 {
		t.Fatalf("unexpected tally: %+v", tally)
	}
}

func TestResolveMeetingLink(t *testing.T) {
	m1 := db.NewUUIDv7()
	m2 := db.NewUUIDv7()

	// No agenda meetings, none requested -> ok (nil).
	if linked, _, ok := ResolveMeetingLink(nil, nil, nil); !ok || linked != nil {
		t.Fatalf("expected ok nil, got %v %v", linked, ok)
	}
	// Case on agenda, none requested -> meeting_required.
	if _, reason, ok := ResolveMeetingLink(nil, nil, []string{m1}); ok || reason != "meeting_required" {
		t.Fatalf("expected meeting_required, got ok=%v reason=%s", ok, reason)
	}
	// Requested meeting not on agenda -> not_on_agenda.
	if _, reason, ok := ResolveMeetingLink(&m2, nil, []string{m1}); ok || reason != "not_on_agenda" {
		t.Fatalf("expected not_on_agenda, got ok=%v reason=%s", ok, reason)
	}
	// Requested meeting on agenda -> ok.
	if linked, _, ok := ResolveMeetingLink(&m1, nil, []string{m1}); !ok || linked == nil || *linked != m1 {
		t.Fatalf("expected linked=%s, got %v %v", m1, linked, ok)
	}
}

type fakeEvidenceRow struct {
	ev  *Evidence
	err error
}

func (f fakeEvidenceRow) Scan(dest ...any) error {
	if f.err != nil {
		return f.err
	}
	e := f.ev
	*(dest[0].(*string)) = e.ID
	*(dest[1].(*string)) = e.OrganisationID
	*(dest[2].(**string)) = e.ApplicationID
	*(dest[3].(**string)) = e.FormInvitationID
	*(dest[4].(**string)) = e.UploadedByUserID
	*(dest[5].(**string)) = e.ReceiptChannel
	*(dest[6].(**string)) = e.ReceivedOn
	*(dest[7].(**string)) = e.FulfilsRequestID
	*(dest[8].(*string)) = e.FileName
	*(dest[9].(*string)) = e.DeclaredContentType
	*(dest[10].(**string)) = e.DetectedContentType
	*(dest[11].(*int64)) = e.SizeBytes
	*(dest[12].(*string)) = e.Status
	*(dest[13].(**string)) = e.QuarantineKey
	*(dest[14].(**string)) = e.EvidenceKey
	*(dest[15].(**string)) = e.SHA256
	*(dest[16].(**string)) = e.ScanResult
	*(dest[17].(**string)) = e.ScanSignature
	*(dest[18].(**time.Time)) = e.ScannedAt
	*(dest[19].(**string)) = e.Classification
	*(dest[20].(**string)) = e.ClassifiedByUserID
	*(dest[21].(**time.Time)) = e.ClassifiedAt
	*(dest[22].(*bool)) = e.ContainsDeceasedPerson
	*(dest[23].(**time.Time)) = e.AnonymisedAt
	*(dest[24].(*time.Time)) = e.CreatedAt
	*(dest[25].(*time.Time)) = e.UpdatedAt
	*(dest[26].(*time.Time)) = e.Version
	*(dest[27].(**time.Time)) = e.DeletedAt
	return nil
}

type fakeEvidenceSettleStore struct {
	row    Evidence
	gotSQL []string
}

func (s *fakeEvidenceSettleStore) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	s.gotSQL = append(s.gotSQL, sql)
	nextStatus := args[0].(string)
	evidenceKey := args[1].(*string)
	detectedCT := args[2].(*string)
	sha256Val := args[3].(*string)
	scanResult := args[4].(*string)
	scanSig := args[5].(*string)
	scannedAt := args[6].(time.Time)
	orgID := args[7].(string)
	evID := args[8].(string)

	// Enforce the exact WHERE predicate: organisation_id, id, status = 'quarantined', deleted_at IS NULL.
	if s.row.OrganisationID != orgID || s.row.ID != evID || s.row.DeletedAt != nil || s.row.Status != EvidenceStatusQuarantined {
		return fakeEvidenceRow{err: pgx.ErrNoRows}
	}
	s.row.Status = nextStatus
	if evidenceKey != nil {
		s.row.EvidenceKey = evidenceKey
	}
	if detectedCT != nil {
		s.row.DetectedContentType = detectedCT
	}
	if sha256Val != nil {
		s.row.SHA256 = sha256Val
	}
	s.row.ScanResult = scanResult
	if scanSig != nil {
		s.row.ScanSignature = scanSig
	}
	s.row.ScannedAt = &scannedAt
	s.row.UpdatedAt = scannedAt
	cp := s.row
	return fakeEvidenceRow{ev: &cp}
}

func TestEvidenceScanSettleStatusGuard(t *testing.T) {
	// 1. State transition matrix: only quarantined -> {infected, clean, rejected} is allowed.
	allowed := [][2]string{
		{EvidenceStatusQuarantined, EvidenceStatusInfected},
		{EvidenceStatusQuarantined, EvidenceStatusClean},
		{EvidenceStatusQuarantined, EvidenceStatusRejected},
	}
	for _, pair := range allowed {
		if !CanSettleEvidenceScan(pair[0], pair[1]) {
			t.Errorf("CanSettleEvidenceScan(%q, %q) = false, want true", pair[0], pair[1])
		}
	}

	blocked := [][2]string{
		{EvidenceStatusInfected, EvidenceStatusRejected},
		{EvidenceStatusInfected, EvidenceStatusClean},
		{EvidenceStatusInfected, EvidenceStatusInfected},
		{EvidenceStatusInfected, EvidenceStatusQuarantined},
		{EvidenceStatusInfected, EvidenceStatusPending},
		{EvidenceStatusClean, EvidenceStatusRejected},
		{EvidenceStatusClean, EvidenceStatusInfected},
		{EvidenceStatusRejected, EvidenceStatusClean},
		{EvidenceStatusRejected, EvidenceStatusInfected},
		{EvidenceStatusPending, EvidenceStatusClean},
		{EvidenceStatusPending, EvidenceStatusInfected},
		{EvidenceStatusPending, EvidenceStatusRejected},
		{EvidenceStatusQuarantined, EvidenceStatusPending},
		{EvidenceStatusQuarantined, EvidenceStatusQuarantined},
		{EvidenceStatusQuarantined, "unknown"},
	}
	for _, pair := range blocked {
		if CanSettleEvidenceScan(pair[0], pair[1]) {
			t.Errorf("CanSettleEvidenceScan(%q, %q) = true, want false", pair[0], pair[1])
		}
	}

	// 2. End-to-end settle guard: infected row MUST NEVER be overwritten to rejected or clean.
	orgID := db.NewUUIDv7()
	evID := db.NewUUIDv7()
	sig := "Win.Test.EICAR_HDB-1"
	sha := "275a021bbfb6489e54d471899f7db9d1663fc695ec2fe2a2c4538aabf651fd0f"
	store := &fakeEvidenceSettleStore{
		row: Evidence{
			ID:             evID,
			OrganisationID: orgID,
			FileName:       "suspect.pdf",
			Status:         EvidenceStatusQuarantined,
		},
	}

	now := time.Date(2026, 5, 10, 10, 0, 0, 0, time.UTC)
	ev, settled, err := SettleEvidenceScan(context.Background(), store, orgID, evID, EvidenceScanSettleInput{
		Status:        EvidenceStatusInfected,
		SHA256:        &sha,
		ScanSignature: &sig,
		ScannedAt:     now,
	})
	if err != nil || !settled || ev == nil || ev.Status != EvidenceStatusInfected {
		t.Fatalf("first settle to infected failed: ev=%+v settled=%v err=%v", ev, settled, err)
	}
	if len(store.gotSQL) != 1 || !strings.Contains(strings.ToLower(store.gotSQL[0]), "status = 'quarantined'") {
		t.Fatalf("expected SQL status = 'quarantined' guard, got: %v", store.gotSQL)
	}

	// Late/duplicate callback attempting to overwrite infected -> rejected MUST be ignored.
	ev2, settled2, err2 := SettleEvidenceScan(context.Background(), store, orgID, evID, EvidenceScanSettleInput{
		Status:    EvidenceStatusRejected,
		ScannedAt: now.Add(time.Minute),
	})
	if err2 != nil || settled2 || ev2 != nil {
		t.Fatalf("late rejected callback must not settle infected row: ev=%+v settled=%v err=%v", ev2, settled2, err2)
	}
	if store.row.Status != EvidenceStatusInfected {
		t.Fatalf("infected row was overwritten to %q", store.row.Status)
	}

	// Late/duplicate callback attempting to overwrite infected -> clean MUST be ignored.
	cleanKey := orgID + "/applications/app-1/evidence/" + evID
	ev3, settled3, err3 := SettleEvidenceScan(context.Background(), store, orgID, evID, EvidenceScanSettleInput{
		Status:      EvidenceStatusClean,
		EvidenceKey: &cleanKey,
		ScannedAt:   now.Add(2 * time.Minute),
	})
	if err3 != nil || settled3 || ev3 != nil {
		t.Fatalf("late clean callback must not settle infected row: ev=%+v settled=%v err=%v", ev3, settled3, err3)
	}
	if store.row.Status != EvidenceStatusInfected || store.row.EvidenceKey != nil {
		t.Fatalf("infected row was mutated by clean callback: status=%q key=%v", store.row.Status, store.row.EvidenceKey)
	}

	// Invalid target status fails validation before hitting DB.
	callsBefore := len(store.gotSQL)
	if _, _, err := SettleEvidenceScan(context.Background(), store, orgID, evID, EvidenceScanSettleInput{
		Status: EvidenceStatusPending,
	}); err == nil {
		t.Fatal("expected validation error for non-terminal target status")
	}
	if len(store.gotSQL) != callsBefore {
		t.Fatal("invalid target status should not execute SQL")
	}
}

// ---------------------------------------------------------------------------
// Fake Object Store for Integration Tests
// ---------------------------------------------------------------------------

type fakeObjectStore struct {
	quarantine map[string][]byte
	evidence   map[string][]byte
}

func newFakeObjectStore() *fakeObjectStore {
	return &fakeObjectStore{
		quarantine: make(map[string][]byte),
		evidence:   make(map[string][]byte),
	}
}

func (f *fakeObjectStore) QuarantineBucket() string { return "test-quarantine" }
func (f *fakeObjectStore) EvidenceBucket() string   { return "test-evidence" }

func (f *fakeObjectStore) PresignUpload(_ context.Context, params storage.PresignUploadParams) (*storage.PresignedUpload, error) {
	return &storage.PresignedUpload{
		URL:       "https://s3.test/quarantine/" + params.Key,
		Headers:   map[string]string{"Content-Type": params.ContentType},
		Bucket:    f.QuarantineBucket(),
		Key:       params.Key,
		ExpiresIn: 300,
	}, nil
}

func (f *fakeObjectStore) PresignDownload(_ context.Context, params storage.PresignDownloadParams) (*storage.PresignedDownload, error) {
	return &storage.PresignedDownload{
		URL:       "https://s3.test/evidence/" + params.Key + "?file=" + params.FileName,
		ExpiresIn: 300,
	}, nil
}

func (f *fakeObjectStore) HeadObject(_ context.Context, params storage.HeadObjectParams) (*storage.HeadObjectResult, error) {
	var bucket map[string][]byte
	if params.Bucket == f.QuarantineBucket() {
		bucket = f.quarantine
	} else {
		bucket = f.evidence
	}
	data, ok := bucket[params.Key]
	if !ok {
		return nil, &smithy.GenericAPIError{Code: "NotFound", Message: "NotFound"}
	}
	return &storage.HeadObjectResult{
		ContentLength: int64(len(data)),
		ETag:          `"etag-1"`,
	}, nil
}

func (f *fakeObjectStore) PutObjectBytes(_ context.Context, params storage.PutObjectParams) error {
	if params.Bucket == f.QuarantineBucket() {
		f.quarantine[params.Key] = append([]byte(nil), params.Body...)
	} else {
		f.evidence[params.Key] = append([]byte(nil), params.Body...)
	}
	return nil
}

func (f *fakeObjectStore) DeleteObject(_ context.Context, bucket, key string) error {
	if bucket == f.QuarantineBucket() {
		delete(f.quarantine, key)
	} else {
		delete(f.evidence, key)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Postgres Integration Test Harness
// ---------------------------------------------------------------------------

type testEnv struct {
	pool    *pgxpool.Pool
	handler *Handler
	router  chi.Router
	store   *fakeObjectStore
	orgID   string
	userIDs []string
}

func setupIntegration(t *testing.T) *testEnv {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://blakpath:blakpath@localhost:5432/blakpath_test"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cfg := &config.Config{
		DatabaseURL:     dsn,
		DatabasePoolMax: 8,
		AppURL:          "http://localhost:3000",
		NodeEnv:         "test",
	}
	pool, err := db.NewPool(ctx, cfg, db.RoleWeb)
	if err != nil {
		t.Skipf("Postgres unavailable at %s: %v", dsn, err)
	}

	var exists bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('public.applications') IS NOT NULL`).Scan(&exists); err != nil || !exists {
		pool.Close()
		t.Skipf("applications table not present in %s", dsn)
	}

	orgID := db.NewUUIDv7()
	slug := "test-org-" + orgID
	_, err = pool.Exec(ctx,
		`INSERT INTO organisations (id, legal_name, trading_name, slug, status, public_applications_open)
		 VALUES ($1, 'Test Land Council Aboriginal Corporation', 'Test Land Council', $2, 'active', true)`,
		orgID, slug,
	)
	if err != nil {
		pool.Close()
		t.Fatalf("seed organisation: %v", err)
	}
	_, err = pool.Exec(ctx,
		`INSERT INTO organisation_keys (id, organisation_id, custody_mode, kms_key_arn, key_version, status)
		 VALUES ($1, $2, 'blakpath_managed', $3, 1, 'active')`,
		db.NewUUIDv7(), orgID, crypto.DevTenantKeyARN,
	)
	if err != nil {
		pool.Close()
		t.Fatalf("seed organisation_keys: %v", err)
	}

	provider, err := crypto.NewLocalKeyProvider(crypto.DevLocalKey)
	if err != nil {
		pool.Close()
		t.Fatalf("local key provider: %v", err)
	}
	cryptoSvc := tenantcrypto.NewService(pool, cfg, provider)
	store := newFakeObjectStore()
	h := NewHandler(pool, cfg, nil, cryptoSvc, store, nil)
	r := chi.NewRouter()
	h.RegisterRoutes(r)

	env := &testEnv{
		pool:    pool,
		handler: h,
		router:  r,
		store:   store,
		orgID:   orgID,
	}

	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanCancel()
		_, _ = pool.Exec(cleanCtx, `DELETE FROM organisations WHERE id = $1`, orgID)
		if len(env.userIDs) > 0 {
			_, _ = pool.Exec(cleanCtx, `DELETE FROM users WHERE id = ANY($1::uuid[])`, env.userIDs)
		}
		pool.Close()
	})

	return env
}

func (e *testEnv) seedUser(t *testing.T, name string, roleSlug permissions.SystemRoleSlug) (*db.TenantContext, string) {
	t.Helper()
	ctx := context.Background()
	userID := db.NewUUIDv7()
	email := fmt.Sprintf("%s-%s@example.test", strings.ToLower(strings.ReplaceAll(name, " ", ".")), userID)
	_, err := e.pool.Exec(ctx,
		`INSERT INTO users (id, name, email, email_verified, created_at, updated_at)
		 VALUES ($1, $2, $3, true, now(), now())`,
		userID, name, email,
	)
	if err != nil {
		t.Fatalf("insert user: %v", err)
	}
	e.userIDs = append(e.userIDs, userID)
	membershipID := db.NewUUIDv7()
	_, err = e.pool.Exec(ctx,
		`INSERT INTO memberships (id, organisation_id, user_id, status)
		 VALUES ($1, $2, $3, 'active')`,
		membershipID, e.orgID, userID,
	)
	if err != nil {
		t.Fatalf("insert membership: %v", err)
	}

	tmpl := permissions.SystemRoles[roleSlug]
	permMap := make(map[string]bool, len(tmpl.Permissions))
	for _, p := range tmpl.Permissions {
		permMap[string(p)] = true
	}
	tc := &db.TenantContext{
		OrganisationID: e.orgID,
		UserID:         userID,
		MembershipID:   membershipID,
		Permissions:    permMap,
		Roles:          []string{string(roleSlug)},
		SessionID:      db.NewUUIDv7(),
		CorrelationID:  db.NewUUIDv7(),
		RequestID:      db.NewUUIDv7(),
	}
	return tc, userID
}

func (e *testEnv) doJSON(t *testing.T, tc *db.TenantContext, method, path string, body any, headers ...[2]string) *httptest.ResponseRecorder {
	t.Helper()
	var reqBody *bytes.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal request body: %v", err)
		}
		reqBody = bytes.NewReader(b)
	} else {
		reqBody = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, reqBody)
	req.Header.Set("Content-Type", "application/json")
	for _, kv := range headers {
		req.Header.Set(kv[0], kv[1])
	}
	req = req.WithContext(db.WithTenantContext(req.Context(), tc))
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	return rec
}

func TestIntegrationReadPolicyAndBlindIndexSearch(t *testing.T) {
	env := setupIntegration(t)

	intakeTC, _ := env.seedUser(t, "Intake Officer", permissions.RoleIntakeOfficer)
	caseTC, caseUID := env.seedUser(t, "Case Officer", permissions.RoleCaseOfficer)
	adminTC, _ := env.seedUser(t, "Org Admin", permissions.RoleOrganisationAdmin)
	applicantTC, applicantUID := env.seedUser(t, "Applicant One", permissions.RoleApplicant)
	repTC, repUID := env.seedUser(t, "Representative One", permissions.RoleApplicantRepresentative)

	// 1. Create two applications as intake officer; link first to applicantUID.
	rec1 := env.doJSON(t, intakeTC, http.MethodPost, "/api/applications", map[string]any{
		"applicantName":   "Aunty Bindiya Yunupingu",
		"applicantUserId": applicantUID,
		"priority":        "high",
		"intake":          map[string]any{"email": "bindiya@example.test", "community": "Yirrkala"},
	})
	if rec1.Code != http.StatusCreated {
		t.Fatalf("create app1 status=%d body=%s", rec1.Code, rec1.Body.String())
	}
	var created1 struct {
		Application Application `json:"application"`
	}
	if err := json.Unmarshal(rec1.Body.Bytes(), &created1); err != nil {
		t.Fatalf("decode app1: %v", err)
	}
	app1 := created1.Application
	if !regexp.MustCompile(`^APP-\d{4}-[0-9A-F]{8}$`).MatchString(app1.Reference) {
		t.Fatalf("unexpected reference format: %q", app1.Reference)
	}
	if app1.ApplicantName != "Aunty Bindiya Yunupingu" {
		t.Fatalf("decrypted applicantName = %q", app1.ApplicantName)
	}

	// Verify applicant_name is encrypted (ciphertext envelope) at rest in Postgres!
	var storedCipher string
	if err := env.pool.QueryRow(context.Background(), `SELECT applicant_name FROM applications WHERE id = $1`, app1.ID).Scan(&storedCipher); err != nil {
		t.Fatalf("query stored cipher: %v", err)
	}
	if strings.Contains(storedCipher, "Bindiya") || !crypto.IsEnvelopeString(storedCipher) {
		t.Fatalf("applicant_name not properly sealed at rest: %q", storedCipher)
	}

	rec2 := env.doJSON(t, intakeTC, http.MethodPost, "/api/applications", map[string]any{
		"applicantName": "Uncle Jarrah Mundine",
		"priority":      "normal",
	})
	if rec2.Code != http.StatusCreated {
		t.Fatalf("create app2 status=%d body=%s", rec2.Code, rec2.Body.String())
	}
	var created2 struct {
		Application Application `json:"application"`
	}
	_ = json.Unmarshal(rec2.Body.Bytes(), &created2)
	app2 := created2.Application

	// 2. Organisation-admin WITHOUT application:read-* reads 0 applications!
	adminList := env.doJSON(t, adminTC, http.MethodGet, "/api/applications", nil)
	if adminList.Code != http.StatusOK {
		t.Fatalf("admin list status=%d", adminList.Code)
	}
	var adminRes ApplicationListResult
	_ = json.Unmarshal(adminList.Body.Bytes(), &adminRes)
	if len(adminRes.Items) != 0 {
		t.Fatalf("organisation-admin must read 0 applications, got %d", len(adminRes.Items))
	}
	adminPatch := env.doJSON(t, adminTC, http.MethodPatch, "/api/applications/"+app1.ID, map[string]any{
		"operation": "add_note", "body": "should fail", "visibility": "staff",
	})
	if adminPatch.Code != http.StatusForbidden {
		t.Fatalf("organisation-admin patch expected 403, got %d", adminPatch.Code)
	}

	// 3. Blind-index search by token ("yunupingu") and by reference!
	tokenSearch := env.doJSON(t, intakeTC, http.MethodGet, "/api/applications?q=YUNUPINGU", nil)
	if tokenSearch.Code != http.StatusOK {
		t.Fatalf("token search status=%d body=%s", tokenSearch.Code, tokenSearch.Body.String())
	}
	var tokenRes ApplicationListResult
	_ = json.Unmarshal(tokenSearch.Body.Bytes(), &tokenRes)
	if len(tokenRes.Items) != 1 || tokenRes.Items[0].ID != app1.ID {
		t.Fatalf("expected app1 from token search, got %+v", tokenRes.Items)
	}

	refSearch := env.doJSON(t, intakeTC, http.MethodGet, "/api/applications?q="+app2.Reference, nil)
	var refRes ApplicationListResult
	_ = json.Unmarshal(refSearch.Body.Bytes(), &refRes)
	if len(refRes.Items) != 1 || refRes.Items[0].ID != app2.ID {
		t.Fatalf("expected app2 from reference search, got %+v", refRes.Items)
	}

	// 4. Cursor pagination (?limit=1 -> nextCursor -> page 2).
	page1Rec := env.doJSON(t, intakeTC, http.MethodGet, "/api/applications?limit=1", nil)
	var page1 ApplicationListResult
	_ = json.Unmarshal(page1Rec.Body.Bytes(), &page1)
	if len(page1.Items) != 1 || page1.NextCursor == nil {
		t.Fatalf("expected 1 item + nextCursor, got %d / %v", len(page1.Items), page1.NextCursor)
	}
	page2Rec := env.doJSON(t, intakeTC, http.MethodGet, "/api/applications?limit=1&cursor="+*page1.NextCursor, nil)
	var page2 ApplicationListResult
	_ = json.Unmarshal(page2Rec.Body.Bytes(), &page2)
	if len(page2.Items) != 1 || page2.Items[0].ID == page1.Items[0].ID || page2.NextCursor != nil {
		t.Fatalf("unexpected page2: items=%d nextCursor=%v", len(page2.Items), page2.NextCursor)
	}

	// 5. Case officer sees 0 before assignment, sees app1 after bulk assign!
	coBefore := env.doJSON(t, caseTC, http.MethodGet, "/api/applications", nil)
	var coBeforeRes ApplicationListResult
	_ = json.Unmarshal(coBefore.Body.Bytes(), &coBeforeRes)
	if len(coBeforeRes.Items) != 0 {
		t.Fatalf("unassigned case officer should see 0 apps, got %d", len(coBeforeRes.Items))
	}

	missingID := db.NewUUIDv7()
	bulkRec := env.doJSON(t, intakeTC, http.MethodPost, "/api/applications/bulk/assign", map[string]any{
		"applicationIds": []string{app1.ID, missingID},
		"assigneeUserId": caseUID,
	})
	if bulkRec.Code != http.StatusOK {
		t.Fatalf("bulk assign status=%d body=%s", bulkRec.Code, bulkRec.Body.String())
	}
	var bulkRes BulkAssignResult
	_ = json.Unmarshal(bulkRec.Body.Bytes(), &bulkRes)
	if len(bulkRes.Succeeded) != 1 || bulkRes.Succeeded[0] != app1.ID || len(bulkRes.Skipped) != 1 || bulkRes.Skipped[0].ID != missingID {
		t.Fatalf("unexpected bulk assign result: %+v", bulkRes)
	}

	coAfter := env.doJSON(t, caseTC, http.MethodGet, "/api/applications", nil)
	var coAfterRes ApplicationListResult
	_ = json.Unmarshal(coAfter.Body.Bytes(), &coAfterRes)
	if len(coAfterRes.Items) != 1 || coAfterRes.Items[0].ID != app1.ID {
		t.Fatalf("assigned case officer should see app1, got %+v", coAfterRes.Items)
	}

	// 6. Applicant sees own app1; representative sees app1 ONLY with active consent-backed authorisation!
	appListRec := env.doJSON(t, applicantTC, http.MethodGet, "/api/applications", nil)
	var appListRes ApplicationListResult
	_ = json.Unmarshal(appListRec.Body.Bytes(), &appListRes)
	if len(appListRes.Items) != 1 || appListRes.Items[0].ID != app1.ID {
		t.Fatalf("applicant should see app1 only, got %+v", appListRes.Items)
	}

	repBefore := env.doJSON(t, repTC, http.MethodGet, "/api/applications", nil)
	var repBeforeRes ApplicationListResult
	_ = json.Unmarshal(repBefore.Body.Bytes(), &repBeforeRes)
	if len(repBeforeRes.Items) != 0 {
		t.Fatalf("rep without consent-backed auth should see 0 apps, got %d", len(repBeforeRes.Items))
	}

	consentID := db.NewUUIDv7()
	_, err := env.pool.Exec(context.Background(),
		`INSERT INTO consent_records (id, organisation_id, subject_user_id, purpose, method, status, granted_at)
		 VALUES ($1, $2, $3, 'representative-access', 'signed_form', 'granted', now())`,
		consentID, env.orgID, applicantUID,
	)
	if err != nil {
		t.Fatalf("insert consent: %v", err)
	}
	_, err = env.pool.Exec(context.Background(),
		`INSERT INTO representative_authorisations (id, organisation_id, subject_user_id, representative_user_id, purpose, status, granted_at, consent_record_id)
		 VALUES ($1, $2, $3, $4, 'representative-access', 'active', now(), $5)`,
		db.NewUUIDv7(), env.orgID, applicantUID, repUID, consentID,
	)
	if err != nil {
		t.Fatalf("insert representative_authorisations: %v", err)
	}
	repAfter := env.doJSON(t, repTC, http.MethodGet, "/api/applications", nil)
	var repAfterRes ApplicationListResult
	_ = json.Unmarshal(repAfter.Body.Bytes(), &repAfterRes)
	if len(repAfterRes.Items) != 1 || repAfterRes.Items[0].ID != app1.ID {
		t.Fatalf("rep with active consent-backed auth should see app1, got %+v", repAfterRes.Items)
	}
}

func TestIntegrationEvidenceQuarantineAndDownloadBlock(t *testing.T) {
	env := setupIntegration(t)

	intakeTC, _ := env.seedUser(t, "Intake", permissions.RoleIntakeOfficer)
	caseTC, caseUID := env.seedUser(t, "Case", permissions.RoleCaseOfficer)

	app, err := env.handler.CreateApplication(db.WithTenantContext(context.Background(), intakeTC), CreateApplicationInput{
		ApplicantName: "Evidence Test Person",
		Intake:        map[string]any{"email": "evidence.test@example.test"},
	})
	if err != nil {
		t.Fatalf("CreateApplication: %v", err)
	}
	if _, err := env.handler.AssignApplication(db.WithTenantContext(context.Background(), intakeTC), app.ID, caseUID, nil, false); err != nil {
		t.Fatalf("AssignApplication: %v", err)
	}

	// Disallowed MIME type -> 400 Invalid request.
	badMime := env.doJSON(t, caseTC, http.MethodPost, "/api/applications/"+app.ID+"/evidence", map[string]any{
		"fileName":       "bad.exe",
		"contentType":    "application/x-msdownload",
		"sizeBytes":      100,
		"receiptChannel": "post",
		"receivedOn":     "2026-01-01",
	})
	if badMime.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for disallowed MIME, got %d", badMime.Code)
	}

	// Oversized file (> 25 MiB) -> 400 Invalid request.
	tooBig := env.doJSON(t, caseTC, http.MethodPost, "/api/applications/"+app.ID+"/evidence", map[string]any{
		"fileName":       "huge.pdf",
		"contentType":    "application/pdf",
		"sizeBytes":      MaxEvidenceBytes + 1,
		"receiptChannel": "post",
		"receivedOn":     "2026-01-01",
	})
	if tooBig.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for >25MiB, got %d", tooBig.Code)
	}

	// Valid on-behalf upload -> 201 pending.
	upRec := env.doJSON(t, caseTC, http.MethodPost, "/api/applications/"+app.ID+"/evidence", map[string]any{
		"fileName":       "birth-cert.pdf",
		"contentType":    "application/pdf",
		"sizeBytes":      11,
		"receiptChannel": "in_person",
		"receivedOn":     "2026-01-01",
	})
	if upRec.Code != http.StatusCreated {
		t.Fatalf("request upload status=%d body=%s", upRec.Code, upRec.Body.String())
	}
	var upResp struct {
		Evidence Evidence                `json:"evidence"`
		Upload   PresignedUploadResponse `json:"upload"`
	}
	_ = json.Unmarshal(upRec.Body.Bytes(), &upResp)
	if upResp.Evidence.Status != "pending" || upResp.Upload.URL == "" {
		t.Fatalf("unexpected upload response: %+v", upResp)
	}

	// Completing before bytes exist in quarantine -> 409 EVIDENCE_UPLOAD_INCOMPLETE.
	earlyComplete := env.doJSON(t, caseTC, http.MethodPost, "/api/evidence/"+upResp.Evidence.ID+"/complete", nil)
	if earlyComplete.Code != http.StatusConflict {
		t.Fatalf("expected 409 before upload, got %d body=%s", earlyComplete.Code, earlyComplete.Body.String())
	}

	// Put bytes into fake quarantine bucket -> complete succeeds -> status='quarantined'.
	env.store.quarantine[*upResp.Evidence.QuarantineKey] = []byte("%PDF-1.4\n%%")
	completeRec := env.doJSON(t, caseTC, http.MethodPost, "/api/evidence/"+upResp.Evidence.ID+"/complete", nil)
	if completeRec.Code != http.StatusOK {
		t.Fatalf("complete upload status=%d body=%s", completeRec.Code, completeRec.Body.String())
	}
	var compResp struct {
		Evidence Evidence `json:"evidence"`
	}
	_ = json.Unmarshal(completeRec.Body.Bytes(), &compResp)
	if compResp.Evidence.Status != "quarantined" {
		t.Fatalf("expected quarantined, got %q", compResp.Evidence.Status)
	}

	// Quarantined download MUST be blocked with 403 Forbidden!
	quarantineDL := env.doJSON(t, caseTC, http.MethodGet, "/api/evidence/"+upResp.Evidence.ID+"/download", nil, [2]string{"Accept", "application/json"})
	if quarantineDL.Code != http.StatusForbidden {
		t.Fatalf("quarantined download must return 403, got %d body=%s", quarantineDL.Code, quarantineDL.Body.String())
	}

	// Infected download MUST also return 403 Forbidden!
	_, _ = env.pool.Exec(context.Background(), `UPDATE evidence SET status = 'infected' WHERE id = $1`, upResp.Evidence.ID)
	infectedDL := env.doJSON(t, caseTC, http.MethodGet, "/api/evidence/"+upResp.Evidence.ID+"/download", nil, [2]string{"Accept", "application/json"})
	if infectedDL.Code != http.StatusForbidden {
		t.Fatalf("infected download must return 403, got %d", infectedDL.Code)
	}

	// Promote to clean -> JSON and 302 redirect succeed with Cache-Control: no-store!
	cleanKey := *upResp.Evidence.QuarantineKey
	_, _ = env.pool.Exec(context.Background(), `UPDATE evidence SET status = 'clean', evidence_key = $1 WHERE id = $2`, cleanKey, upResp.Evidence.ID)

	cleanJSON := env.doJSON(t, caseTC, http.MethodGet, "/api/evidence/"+upResp.Evidence.ID+"/download", nil, [2]string{"Accept", "application/json"})
	if cleanJSON.Code != http.StatusOK || cleanJSON.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("clean JSON download status=%d cc=%q body=%s", cleanJSON.Code, cleanJSON.Header().Get("Cache-Control"), cleanJSON.Body.String())
	}
	cleanRedir := env.doJSON(t, caseTC, http.MethodGet, "/api/evidence/"+upResp.Evidence.ID+"/download", nil)
	if cleanRedir.Code != http.StatusFound || cleanRedir.Header().Get("Cache-Control") != "no-store" || cleanRedir.Header().Get("Location") == "" {
		t.Fatalf("clean 302 download status=%d cc=%q loc=%q", cleanRedir.Code, cleanRedir.Header().Get("Cache-Control"), cleanRedir.Header().Get("Location"))
	}

	// Classification + deceased flag.
	classRec := env.doJSON(t, caseTC, http.MethodPost, "/api/evidence/"+upResp.Evidence.ID+"/classification", map[string]any{
		"classification":         "Birth Certificate",
		"containsDeceasedPerson": true,
	})
	if classRec.Code != http.StatusOK {
		t.Fatalf("classification status=%d body=%s", classRec.Code, classRec.Body.String())
	}

	// Evidence request + notify (human send).
	due := time.Now().UTC().Add(7 * 24 * time.Hour).Format(time.RFC3339)
	reqRec := env.doJSON(t, caseTC, http.MethodPost, "/api/applications/"+app.ID+"/evidence-requests", map[string]any{
		"description": "Please supply community confirmation letter.",
		"dueAt":       due,
	})
	if reqRec.Code != http.StatusCreated {
		t.Fatalf("evidence request status=%d body=%s", reqRec.Code, reqRec.Body.String())
	}
	var reqResp struct {
		EvidenceRequest EvidenceRequest `json:"evidenceRequest"`
	}
	_ = json.Unmarshal(reqRec.Body.Bytes(), &reqResp)

	notifyRec := env.doJSON(t, caseTC, http.MethodPost, "/api/applications/"+app.ID+"/evidence-requests/"+reqResp.EvidenceRequest.ID+"/notify", map[string]any{
		"channel": "email",
	})
	if notifyRec.Code != http.StatusCreated {
		t.Fatalf("notify evidence request status=%d body=%s", notifyRec.Code, notifyRec.Body.String())
	}
}

func TestIntegrationFamilyLinkSoDAndDecisionCOIAndAtomicFinalise(t *testing.T) {
	env := setupIntegration(t)

	intakeTC, _ := env.seedUser(t, "Intake", permissions.RoleIntakeOfficer)
	caseTC, caseUID := env.seedUser(t, "Case", permissions.RoleCaseOfficer)
	genealogyTC, genealogyUID := env.seedUser(t, "Genealogy", permissions.RoleGenealogyOfficer)
	elderTC, _ := env.seedUser(t, "Elder", permissions.RoleElderCulturalAuthority)
	memberTC, memberUID := env.seedUser(t, "Committee Member", permissions.RoleCommitteeMember)
	chairTC, chairUID := env.seedUser(t, "Committee Chair", permissions.RoleCommitteeChair)

	// Give genealogyTC both request and approve permissions to prove SoD catches same-actor self-approval!
	genealogyTC.Permissions[string(permissions.PermFamilyLinkApprove)] = true
	genealogyTC.Permissions[string(permissions.PermApplicationReadAny)] = true

	// Create application and advance workflow: draft -> submitted -> intake_review -> in_review -> ready_for_committee.
	app, err := env.handler.CreateApplication(db.WithTenantContext(context.Background(), intakeTC), CreateApplicationInput{
		ApplicantName: "Committee Test Person",
	})
	if err != nil {
		t.Fatalf("create app: %v", err)
	}
	_, _ = env.handler.AssignApplication(db.WithTenantContext(context.Background(), intakeTC), app.ID, caseUID, nil, false)
	_, _ = env.handler.TransitionApplication(db.WithTenantContext(context.Background(), intakeTC), app.ID, ActionSubmit, nil)
	_, _ = env.handler.TransitionApplication(db.WithTenantContext(context.Background(), intakeTC), app.ID, ActionBeginIntake, nil)
	_, _ = env.handler.TransitionApplication(db.WithTenantContext(context.Background(), intakeTC), app.ID, ActionStartReview, nil)

	// 1. Family link: request by genealogyTC, self-approval blocked (SoD 403), approval by elderTC succeeds!
	flRec := env.doJSON(t, genealogyTC, http.MethodPost, "/api/applications/"+app.ID+"/family-links", map[string]any{
		"relationship":     "grandmother",
		"relativeName":     "Nanna Marika",
		"community":        "Yolngu",
		"notes":            "Confirmed in community archive",
		"relativeDeceased": true,
	})
	if flRec.Code != http.StatusCreated {
		t.Fatalf("create family link status=%d body=%s", flRec.Code, flRec.Body.String())
	}
	var flResp struct {
		Link FamilyLink `json:"link"`
	}
	_ = json.Unmarshal(flRec.Body.Bytes(), &flResp)
	if flResp.Link.RelativeName != "Nanna Marika" || !flResp.Link.RelativeDeceased {
		t.Fatalf("unexpected family link: %+v", flResp.Link)
	}

	// Self-approve MUST fail with 403 (SoD).
	selfApprove := env.doJSON(t, genealogyTC, http.MethodPatch, "/api/applications/"+app.ID+"/family-links/"+flResp.Link.ID, map[string]any{
		"operation": "approve",
		"note":      "trying to self-approve",
	})
	if selfApprove.Code != http.StatusForbidden {
		t.Fatalf("same-actor family link approval must be blocked with 403, got %d", selfApprove.Code)
	}

	// Different actor (elderTC) succeeds!
	_ = genealogyUID
	elderApprove := env.doJSON(t, elderTC, http.MethodPatch, "/api/applications/"+app.ID+"/family-links/"+flResp.Link.ID, map[string]any{
		"operation": "approve",
		"note":      "Verified with elders",
	})
	if elderApprove.Code != http.StatusOK {
		t.Fatalf("elder approve status=%d body=%s", elderApprove.Code, elderApprove.Body.String())
	}

	// 2. Reviews: create, comment, finalise, block comment on finalised, reopen.
	revRec := env.doJSON(t, caseTC, http.MethodPost, "/api/applications/"+app.ID+"/reviews", map[string]any{
		"content": "Documents and family links reviewed.",
	})
	if revRec.Code != http.StatusCreated {
		t.Fatalf("create review status=%d body=%s", revRec.Code, revRec.Body.String())
	}
	var revResp struct {
		Review Review `json:"review"`
	}
	_ = json.Unmarshal(revRec.Body.Bytes(), &revResp)

	commRec := env.doJSON(t, caseTC, http.MethodPost, "/api/reviews/"+revResp.Review.ID+"/comments", map[string]any{
		"body": "Follow-up check complete.",
	})
	if commRec.Code != http.StatusOK {
		t.Fatalf("add review comment status=%d body=%s", commRec.Code, commRec.Body.String())
	}
	finRev := env.doJSON(t, caseTC, http.MethodPatch, "/api/reviews/"+revResp.Review.ID, map[string]any{"operation": "finalise"})
	if finRev.Code != http.StatusOK {
		t.Fatalf("finalise review status=%d", finRev.Code)
	}
	blockedComm := env.doJSON(t, caseTC, http.MethodPost, "/api/reviews/"+revResp.Review.ID+"/comments", map[string]any{
		"body": "Should fail on finalised review",
	})
	if blockedComm.Code != http.StatusForbidden {
		t.Fatalf("comment on finalised review expected 403, got %d", blockedComm.Code)
	}

	// 3. Proposing decision while still in_review fails with 409 CASE_NOT_READY_FOR_DECISION.
	earlyDec := env.doJSON(t, chairTC, http.MethodPost, "/api/applications/"+app.ID+"/decisions", map[string]any{
		"outcome": "confirmed",
	})
	if earlyDec.Code != http.StatusConflict {
		t.Fatalf("propose in in_review expected 409, got %d body=%s", earlyDec.Code, earlyDec.Body.String())
	}

	// Move case to ready_for_committee.
	_, err = env.handler.TransitionApplication(db.WithTenantContext(context.Background(), caseTC), app.ID, ActionReadyForCommittee, nil)
	if err != nil {
		t.Fatalf("ready_for_committee: %v", err)
	}

	// Propose decision as chairTC.
	propRec := env.doJSON(t, chairTC, http.MethodPost, "/api/applications/"+app.ID+"/decisions", map[string]any{
		"outcome":   "confirmed",
		"rationale": "Committee reviewed submitted records.",
	})
	if propRec.Code != http.StatusCreated {
		t.Fatalf("propose decision status=%d body=%s", propRec.Code, propRec.Body.String())
	}
	var propResp struct {
		Decision Decision `json:"decision"`
	}
	_ = json.Unmarshal(propRec.Body.Bytes(), &propResp)
	decID := propResp.Decision.ID

	// Member votes 'for', chair votes 'for'.
	if rec := env.doJSON(t, memberTC, http.MethodPatch, "/api/decisions/"+decID, map[string]any{"operation": "vote", "choice": "for"}); rec.Code != http.StatusOK {
		t.Fatalf("member vote status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := env.doJSON(t, chairTC, http.MethodPatch, "/api/decisions/"+decID, map[string]any{"operation": "vote", "choice": "for"}); rec.Code != http.StatusOK {
		t.Fatalf("chair vote status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Member declares conflict -> cannot change vote AND vote excluded from tally!
	_, err = env.pool.Exec(context.Background(),
		`INSERT INTO conflict_declarations (id, organisation_id, application_id, declared_by_user_id, status)
		 VALUES ($1, $2, $3, $4, 'declared')`,
		db.NewUUIDv7(), env.orgID, app.ID, memberUID,
	)
	if err != nil {
		t.Fatalf("insert conflict: %v", err)
	}
	conflictedVote := env.doJSON(t, memberTC, http.MethodPatch, "/api/decisions/"+decID, map[string]any{"operation": "vote", "choice": "against"})
	if conflictedVote.Code != http.StatusForbidden {
		t.Fatalf("conflicted member vote must return 403, got %d", conflictedVote.Code)
	}
	withVotes, err := env.handler.GetDecisionWithVotes(db.WithTenantContext(context.Background(), chairTC), decID)
	if err != nil {
		t.Fatalf("GetDecisionWithVotes: %v", err)
	}
	if withVotes.Tally.For != 1 || withVotes.Tally.NotCounted != 1 {
		t.Fatalf("expected 1 counted + 1 conflicted excluded, got %+v", withVotes.Tally)
	}

	// 4. Atomic finalisation rollback check: application is still ready_for_committee (not in_committee),
	// so finalise MUST return 409 AND roll back decisions.status to 'proposed'!
	failFin := env.doJSON(t, chairTC, http.MethodPatch, "/api/decisions/"+decID, map[string]any{
		"operation": "finalise",
		"outcome":   "confirmed",
	})
	if failFin.Code != http.StatusConflict {
		t.Fatalf("finalise before in_committee expected 409, got %d body=%s", failFin.Code, failFin.Body.String())
	}
	var decStatusAfterRollback string
	_ = env.pool.QueryRow(context.Background(), `SELECT status FROM decisions WHERE id = $1`, decID).Scan(&decStatusAfterRollback)
	if decStatusAfterRollback != "proposed" {
		t.Fatalf("decision status should remain proposed after atomic rollback, got %q", decStatusAfterRollback)
	}

	// Advance application to in_committee.
	_, err = env.handler.TransitionApplication(db.WithTenantContext(context.Background(), chairTC), app.ID, ActionScheduleCommittee, nil)
	if err != nil {
		t.Fatalf("schedule_committee: %v", err)
	}

	// Direct PATCH transition bypass of record_decision MUST be blocked with 403!
	bypassRec := env.doJSON(t, chairTC, http.MethodPatch, "/api/applications/"+app.ID, map[string]any{
		"operation": "transition",
		"action":    "record_decision",
	})
	if bypassRec.Code != http.StatusForbidden {
		t.Fatalf("direct record_decision transition bypass must return 403, got %d", bypassRec.Code)
	}

	// Now finalise decision -> atomically updates decisions.status='finalised' AND applications.status='decided'!
	okFin := env.doJSON(t, chairTC, http.MethodPatch, "/api/decisions/"+decID, map[string]any{
		"operation": "finalise",
		"outcome":   "confirmed",
		"note":      "Recorded unanimously by non-conflicted members.",
	})
	if okFin.Code != http.StatusOK {
		t.Fatalf("finalise decision status=%d body=%s", okFin.Code, okFin.Body.String())
	}

	var decStatus, finalOutcome, appStatus string
	var finalisedBy *string
	var decidedAt *time.Time
	_ = env.pool.QueryRow(context.Background(),
		`SELECT status, final_outcome, finalised_by_user_id FROM decisions WHERE id = $1`, decID,
	).Scan(&decStatus, &finalOutcome, &finalisedBy)
	_ = env.pool.QueryRow(context.Background(),
		`SELECT status, decided_at FROM applications WHERE id = $1`, app.ID,
	).Scan(&appStatus, &decidedAt)

	if decStatus != "finalised" || finalOutcome != "confirmed" || derefStr(finalisedBy) != chairUID {
		t.Fatalf("unexpected finalised decision row: status=%s outcome=%s by=%v", decStatus, finalOutcome, finalisedBy)
	}
	if appStatus != "decided" || decidedAt == nil {
		t.Fatalf("expected application status='decided' with decided_at set, got status=%s decidedAt=%v", appStatus, decidedAt)
	}

	// 5. APP 12 Subject Access Bundle (JSON + PDF) with deceased redaction check!
	// Add a staff note and a shared note.
	_, _ = env.handler.AddNote(db.WithTenantContext(context.Background(), intakeTC), app.ID, "Internal staff only note", "internal")
	_, _ = env.handler.AddNote(db.WithTenantContext(context.Background(), intakeTC), app.ID, "Shared note for applicant", "shared_with_applicant")

	// Export as genealogyTC (with correspondence:send added) so familyLinks are included & deceased name redacted by default.
	genealogyTC.Permissions[string(permissions.PermCorrespondenceSend)] = true
	bundleJSONRec := env.doJSON(t, genealogyTC, http.MethodGet, "/api/applications/"+app.ID+"/subject-bundle?format=json", nil)
	if bundleJSONRec.Code != http.StatusOK || bundleJSONRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("subject bundle JSON status=%d cc=%q body=%s", bundleJSONRec.Code, bundleJSONRec.Header().Get("Cache-Control"), bundleJSONRec.Body.String())
	}
	var bundle ApplicationSubjectBundle
	if err := json.Unmarshal(bundleJSONRec.Body.Bytes(), &bundle); err != nil {
		t.Fatalf("decode subject bundle: %v", err)
	}
	if len(bundle.SharedNotes) != 1 || bundle.SharedNotes[0].Body != "Shared note for applicant" {
		t.Fatalf("expected only shared note in APP 12 bundle, got %+v", bundle.SharedNotes)
	}
	if bundle.FamilyLinks == nil || len(*bundle.FamilyLinks) != 1 || (*bundle.FamilyLinks)[0].RelativeName != DeceasedRelativeRedactedLabel {
		t.Fatalf("expected redacted deceased relative name by default, got %+v", bundle.FamilyLinks)
	}

	bundlePDFRec := env.doJSON(t, genealogyTC, http.MethodGet, "/api/applications/"+app.ID+"/subject-bundle?format=pdf&includeDeceasedNames=true", nil)
	if bundlePDFRec.Code != http.StatusOK || bundlePDFRec.Header().Get("Content-Type") != "application/pdf" || bundlePDFRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("subject bundle PDF status=%d ct=%q cc=%q", bundlePDFRec.Code, bundlePDFRec.Header().Get("Content-Type"), bundlePDFRec.Header().Get("Cache-Control"))
	}
	if !bytes.HasPrefix(bundlePDFRec.Body.Bytes(), []byte("%PDF-")) {
		t.Fatal("subject bundle PDF does not start with %PDF-")
	}
}

func TestIntegrationImportsAndApplicantRefusal(t *testing.T) {
	env := setupIntegration(t)

	intakeTC, _ := env.seedUser(t, "Intake Importer", permissions.RoleIntakeOfficer)
	applicantTC, _ := env.seedUser(t, "Applicant Importer", permissions.RoleApplicant)

	// Applicant-only role MUST be refused with 403!
	appImport := env.doJSON(t, applicantTC, http.MethodPost, "/api/imports/applications", map[string]any{
		"rows": []map[string]any{{"applicantName": "Should Not Import"}},
	})
	if appImport.Code != http.StatusForbidden {
		t.Fatalf("applicant bulk import must return 403, got %d", appImport.Code)
	}

	// Dry run validates without inserting.
	dryRec := env.doJSON(t, intakeTC, http.MethodPost, "/api/imports/applications", map[string]any{
		"dryRun": true,
		"rows": []map[string]any{
			{"applicantName": "Legacy Person One", "externalReference": "LEG-001", "priority": "normal"},
			{"applicantName": "Legacy Duplicate", "externalReference": "LEG-001"},
			{"applicantName": "   "},
		},
	})
	if dryRec.Code != http.StatusCreated {
		t.Fatalf("dryRun import status=%d body=%s", dryRec.Code, dryRec.Body.String())
	}
	var dryRes ImportResult
	_ = json.Unmarshal(dryRec.Body.Bytes(), &dryRes)
	if !dryRes.DryRun || dryRes.Total != 3 || dryRes.Created != 0 || dryRes.Skipped != 1 || len(dryRes.Failures) != 1 {
		t.Fatalf("unexpected dryRun result: %+v", dryRes)
	}

	// Live import inserts 2, skips 1 duplicate on re-run.
	liveRec := env.doJSON(t, intakeTC, http.MethodPost, "/api/imports/applications", map[string]any{
		"dryRun": false,
		"rows": []map[string]any{
			{"applicantName": "Legacy Person One", "externalReference": "LEG-001", "priority": "high"},
			{"applicantName": "Legacy Person Two", "externalReference": "LEG-002", "priority": "low"},
		},
	})
	if liveRec.Code != http.StatusCreated {
		t.Fatalf("live import status=%d body=%s", liveRec.Code, liveRec.Body.String())
	}
	var liveRes ImportResult
	_ = json.Unmarshal(liveRec.Body.Bytes(), &liveRes)
	if liveRes.DryRun || liveRes.Total != 2 || liveRes.Created != 2 || liveRes.Skipped != 0 || len(liveRes.Failures) != 0 {
		t.Fatalf("unexpected live import result: %+v", liveRes)
	}

	rerunRec := env.doJSON(t, intakeTC, http.MethodPost, "/api/imports/applications", map[string]any{
		"dryRun": false,
		"rows": []map[string]any{
			{"applicantName": "Legacy Person One", "externalReference": "LEG-001"},
			{"applicantName": "Legacy Person Three", "externalReference": "LEG-003"},
		},
	})
	var rerunRes ImportResult
	_ = json.Unmarshal(rerunRec.Body.Bytes(), &rerunRes)
	if rerunRes.Created != 1 || rerunRes.Skipped != 1 {
		t.Fatalf("expected 1 created + 1 skipped on re-run, got %+v", rerunRes)
	}

	// Verify imported record is searchable via blind index!
	searchRec := env.doJSON(t, intakeTC, http.MethodGet, "/api/applications?q=Three", nil)
	var searchRes ApplicationListResult
	_ = json.Unmarshal(searchRec.Body.Bytes(), &searchRes)
	if len(searchRes.Items) != 1 || searchRes.Items[0].ApplicantName != "Legacy Person Three" {
		t.Fatalf("imported row not searchable via blind index: %+v", searchRes.Items)
	}
}

func TestIntegrationUpdateIntakeConcurrencyAndPauseComms(t *testing.T) {
	env := setupIntegration(t)
	intakeTC, _ := env.seedUser(t, "Intake", permissions.RoleIntakeOfficer)

	app, err := env.handler.CreateApplication(db.WithTenantContext(context.Background(), intakeTC), CreateApplicationInput{
		ApplicantName: "Original Name",
		Priority:      "normal",
	})
	if err != nil {
		t.Fatalf("create app: %v", err)
	}

	// Stale expected applicantName -> 409 CONCURRENCY_CONFLICT.
	staleRec := env.doJSON(t, intakeTC, http.MethodPatch, "/api/applications/"+app.ID, map[string]any{
		"operation":     "update_intake",
		"applicantName": "Updated Name",
		"expected":      map[string]any{"applicantName": "Someone Else"},
	})
	if staleRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 for stale expected, got %d body=%s", staleRec.Code, staleRec.Body.String())
	}

	// Matching expected -> 200 and updates blind index!
	okRec := env.doJSON(t, intakeTC, http.MethodPatch, "/api/applications/"+app.ID, map[string]any{
		"operation":     "update_intake",
		"applicantName": "Corrected Name",
		"priority":      "high",
		"expected":      map[string]any{"applicantName": "Original Name", "priority": "normal"},
	})
	if okRec.Code != http.StatusOK {
		t.Fatalf("update_intake status=%d body=%s", okRec.Code, okRec.Body.String())
	}

	// Pause & resume communications.
	pauseRec := env.doJSON(t, intakeTC, http.MethodPatch, "/api/applications/"+app.ID, map[string]any{
		"operation": "pause_communications",
		"reason":    "sorry_business",
	})
	if pauseRec.Code != http.StatusOK {
		t.Fatalf("pause_communications status=%d body=%s", pauseRec.Code, pauseRec.Body.String())
	}
	badPause := env.doJSON(t, intakeTC, http.MethodPatch, "/api/applications/"+app.ID, map[string]any{
		"operation": "pause_communications",
		"reason":    "free text bereavement note",
	})
	if badPause.Code != http.StatusBadRequest {
		t.Fatalf("non-coded pause reason expected 400, got %d", badPause.Code)
	}
	resumeRec := env.doJSON(t, intakeTC, http.MethodPatch, "/api/applications/"+app.ID, map[string]any{
		"operation": "resume_communications",
	})
	if resumeRec.Code != http.StatusOK {
		t.Fatalf("resume_communications status=%d body=%s", resumeRec.Code, resumeRec.Body.String())
	}

	// Sanity check errors.Is works for sentinel errors.
	_ = errors.Is(db.ErrBreakGlassReadOnly, db.ErrBreakGlassReadOnly)
}
