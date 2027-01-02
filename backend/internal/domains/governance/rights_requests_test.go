package governance

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
)

func TestRightsRequestHelpersAndValidationUnit(t *testing.T) {
	// Statutory default due window is 30 calendar days.
	if RightsResponseTargetDays != 30 {
		t.Fatalf("RightsResponseTargetDays = %d, want 30", RightsResponseTargetDays)
	}
	if got := addCalendarDays("2026-03-01", RightsResponseTargetDays); got != "2026-03-31" {
		t.Fatalf("addCalendarDays(2026-03-01, 30) = %s, want 2026-03-31", got)
	}
	if !isCalendarDate("2026-02-28") || isCalendarDate("2026-02-29") || isCalendarDate("not-a-date") {
		t.Fatal("isCalendarDate validation mismatch")
	}

	// All 5 rights request types must be accepted.
	for _, rt := range []string{"access", "correction", "erasure", "complaint", "consent_withdrawal"} {
		if !validRightsRequestTypes[rt] {
			t.Errorf("expected request type %q to be valid", rt)
		}
	}

	// Due-state computation: overdue, due_soon, on_track, closed.
	over := computeRightsDueState("received", "2026-04-01", "2026-04-05")
	if over.Kind != "overdue" || over.Days == nil || *over.Days != 4 {
		t.Fatalf("unexpected overdue state: %+v", over)
	}
	soon := computeRightsDueState("in_progress", "2026-04-10", "2026-04-05")
	if soon.Kind != "due_soon" || soon.Days == nil || *soon.Days != 5 {
		t.Fatalf("unexpected due_soon state: %+v", soon)
	}
	ok := computeRightsDueState("received", "2026-05-01", "2026-04-05")
	if ok.Kind != "on_track" || ok.Days == nil || *ok.Days != 26 {
		t.Fatalf("unexpected on_track state: %+v", ok)
	}
	closed := computeRightsDueState("completed", "2026-04-01", "2026-04-05")
	if closed.Kind != "closed" || closed.Days != nil {
		t.Fatalf("unexpected closed state: %+v", closed)
	}
}

func TestRightsRequestsFullLifecycleSubjectBundleErasureAndCrossTenantIntegration(t *testing.T) {
	env := setupGovernanceEnv(t)
	ctx := context.Background()

	// Seed a second organisation (orgB) + actor to verify strict cross-tenant isolation.
	orgB := db.NewUUIDv7()
	userB := db.NewUUIDv7()
	roleB := db.NewUUIDv7()
	memB := db.NewUUIDv7()
	sessB := db.NewUUIDv7()
	tokB := "gov-rr-orgb-" + sessB
	if _, err := env.pool.Exec(ctx, `INSERT INTO organisations (id, legal_name, slug, status) VALUES ($1, 'Foreign Org B', $2, 'active')`, orgB, "rr-orgb-"+orgB[len(orgB)-8:]); err != nil {
		t.Fatalf("insert orgB: %v", err)
	}
	if _, err := env.pool.Exec(ctx, `INSERT INTO users (id, name, email, email_verified) VALUES ($1, 'Foreign Admin', $2, true)`, userB, "foreign-rr-"+userB[len(userB)-8:]+"@example.test"); err != nil {
		t.Fatalf("insert userB: %v", err)
	}
	if _, err := env.pool.Exec(ctx, `INSERT INTO passkeys (id, user_id, credential_id, public_key, counter) VALUES ($1, $2, $3, 'pk', 0)`, db.NewUUIDv7(), userB, "cred-rr-"+userB); err != nil {
		t.Fatalf("insert passkeyB: %v", err)
	}
	if _, err := env.pool.Exec(ctx, `INSERT INTO roles (id, organisation_id, slug, name, is_system) VALUES ($1, $2, 'rr-foreign-admin', 'rr-foreign-admin', false)`, roleB, orgB); err != nil {
		t.Fatalf("insert roleB: %v", err)
	}
	for _, p := range []permissions.Permission{
		permissions.PermApplicationReadAny,
		permissions.PermClientReadAny,
		permissions.PermReportExport,
		permissions.PermCorrespondenceSend,
		permissions.PermRetentionManage,
	} {
		_, _ = env.pool.Exec(ctx, `INSERT INTO permissions (key, category, description) VALUES ($1, 'administration', 'test') ON CONFLICT DO NOTHING`, string(p))
		_, _ = env.pool.Exec(ctx, `INSERT INTO role_permissions (id, role_id, permission_key) VALUES ($1, $2, $3)`, db.NewUUIDv7(), roleB, string(p))
	}
	_, _ = env.pool.Exec(ctx, `INSERT INTO memberships (id, organisation_id, user_id, status) VALUES ($1, $2, $3, 'active')`, memB, orgB, userB)
	_, _ = env.pool.Exec(ctx, `INSERT INTO membership_roles (id, membership_id, role_id) VALUES ($1, $2, $3)`, db.NewUUIDv7(), memB, roleB)
	_, _ = env.pool.Exec(ctx, `
		INSERT INTO sessions (id, token, user_id, expires_at, active_organisation_id, last_authenticated_at)
		VALUES ($1, $2, $3, now() + interval '1 hour', $4, now())
	`, sessB, tokB, userB, orgB)
	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = env.pool.Exec(cleanCtx, `DELETE FROM organisations WHERE id = $1`, orgB)
		_, _ = env.pool.Exec(cleanCtx, `DELETE FROM users WHERE id = $1`, userB)
	})
	orgBActor := testActor{
		userID:    userB,
		sessionID: sessB,
		cookieVal: middleware.SignSessionToken(tokB, env.cfg.BetterAuthSecret),
	}

	// Grant family-link:request to adminA's role so subject bundle includes family links!
	var adminRoleID string
	if err := env.pool.QueryRow(ctx, `SELECT id FROM roles WHERE organisation_id = $1 AND slug = 'gov-full' LIMIT 1`, env.orgID).Scan(&adminRoleID); err != nil {
		t.Fatalf("find gov-full role: %v", err)
	}
	_, _ = env.pool.Exec(ctx, `INSERT INTO permissions (key, category, description) VALUES ('family-link:request', 'applications', 'test') ON CONFLICT DO NOTHING`)
	_, _ = env.pool.Exec(ctx, `INSERT INTO role_permissions (id, role_id, permission_key) VALUES ($1, $2, 'family-link:request')`, db.NewUUIDv7(), adminRoleID)

	// Seed rich multi-table data for a person in orgA + decoy rows in orgB.
	clientID := db.NewUUIDv7()
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO clients (id, organisation_id, display_name)
		VALUES ($1, $2, 'Kira Yunupingu')
	`, clientID, env.orgID); err != nil {
		t.Fatalf("insert client: %v", err)
	}

	appID := db.NewUUIDv7()
	sealedAppName, err := env.crypto.SealField(ctx, env.orgID, "applications", "applicant_name", appID, "Kira Yunupingu")
	if err != nil {
		t.Fatalf("seal app name: %v", err)
	}
	sealedIntake, err := env.crypto.SealJSON(ctx, env.orgID, "applications", "intake", appID, map[string]any{"community": "Yirrkala"})
	if err != nil {
		t.Fatalf("seal intake: %v", err)
	}
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO applications (id, organisation_id, client_id, reference, applicant_name, status, priority, intake)
		VALUES ($1, $2, $3, 'APP-2026-RR01', $4, 'in_review', 'normal', $5::jsonb)
	`, appID, env.orgID, clientID, sealedAppName, string(sealedIntake)); err != nil {
		t.Fatalf("insert app: %v", err)
	}

	// Seed a SHARED note (must appear) AND an INTERNAL staff-only note (must NEVER leak!).
	sharedNoteID := db.NewUUIDv7()
	staffNoteID := db.NewUUIDv7()
	sealedSharedNote, _ := env.crypto.SealField(ctx, env.orgID, "application_notes", "body", sharedNoteID, "Shared confirmation note for applicant")
	sealedStaffNote, _ := env.crypto.SealField(ctx, env.orgID, "application_notes", "body", staffNoteID, "SECRET_INTERNAL_STAFF_ONLY_NOTE_DO_NOT_LEAK")
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO application_notes (id, organisation_id, application_id, author_user_id, body, visibility)
		VALUES ($1, $2, $3, $4, $5, 'shared'),
		       ($6, $2, $3, $4, $7, 'staff')
	`, sharedNoteID, env.orgID, appID, env.adminA.userID, sealedSharedNote, staffNoteID, sealedStaffNote); err != nil {
		t.Fatalf("insert application_notes: %v", err)
	}

	// Seed evidence metadata (with deceased flag).
	evID := db.NewUUIDv7()
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO evidence (id, organisation_id, application_id, file_name, declared_content_type, size_bytes, status, classification, contains_deceased_person)
		VALUES ($1, $2, $3, 'birth-record.pdf', 'application/pdf', 2048, 'clean', 'identity', true)
	`, evID, env.orgID, appID); err != nil {
		t.Fatalf("insert evidence: %v", err)
	}

	// Seed form + form_response.
	formID := db.NewUUIDv7()
	frID := db.NewUUIDv7()
	sealedRespEmail, _ := env.crypto.SealField(ctx, env.orgID, "form_responses", "respondent_email", frID, "kira@example.test")
	sealedRespAns, _ := env.crypto.SealJSON(ctx, env.orgID, "form_responses", "answers", frID, map[string]any{"clan": "Gumatj"})
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO forms (id, organisation_id, application_id, title, status, fields)
		VALUES ($1, $2, $3, 'Community Intake Form', 'published', '[]'::jsonb)
	`, formID, env.orgID, appID); err != nil {
		t.Fatalf("insert form: %v", err)
	}
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO form_responses (id, organisation_id, form_id, application_id, respondent_name, respondent_email, answers)
		VALUES ($1, $2, $3, $4, 'Kira Yunupingu', $5, $6::jsonb)
	`, frID, env.orgID, formID, appID, sealedRespEmail, string(sealedRespAns)); err != nil {
		t.Fatalf("insert form_response: %v", err)
	}

	// Seed family_link (deceased relative -> redacted by default in bundle!).
	flID := db.NewUUIDv7()
	sealedRelName, _ := env.crypto.SealField(ctx, env.orgID, "family_links", "relative_name", flID, "Elder Deceased Name Secret")
	sealedComm, _ := env.crypto.SealField(ctx, env.orgID, "family_links", "community", flID, "Arnhem Land")
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO family_links (id, organisation_id, application_id, requested_by_user_id, relationship, relative_name, community, relative_deceased, status)
		VALUES ($1, $2, $3, $4, 'grandmother', $5, $6, true, 'approved')
	`, flID, env.orgID, appID, env.adminA.userID, sealedRelName, sealedComm); err != nil {
		t.Fatalf("insert family_link: %v", err)
	}

	// Seed consent_record for clientID (in orgA) + decoy consent in orgB.
	conID := db.NewUUIDv7()
	sealedConNote, _ := env.crypto.SealField(ctx, env.orgID, "consent_records", "notes", conID, "Consent recorded in person")
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO consent_records (id, organisation_id, client_id, recorded_by_user_id, purpose, method, status, notes)
		VALUES ($1, $2, $3, $4, 'evidence-handling', 'staff_recorded', 'granted', $5)
	`, conID, env.orgID, clientID, env.adminA.userID, sealedConNote); err != nil {
		t.Fatalf("insert consent: %v", err)
	}

	// Seed finalised decision AND draft decision (draft must be omitted from bundle!).
	decFinalID := db.NewUUIDv7()
	decDraftID := db.NewUUIDv7()
	sealedFinalRat, _ := env.crypto.SealField(ctx, env.orgID, "decisions", "rationale", decFinalID, "Confirmed by elders committee")
	sealedDraftRat, _ := env.crypto.SealField(ctx, env.orgID, "decisions", "rationale", decDraftID, "UNFINALISED_DRAFT_RATIONALE_SECRET")
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO decisions (id, organisation_id, application_id, proposed_outcome, status, final_outcome, rationale, finalised_at)
		VALUES ($1, $2, $3, 'confirmed', 'finalised', 'confirmed', $4, now()),
		       ($5, $2, $3, 'deferred', 'proposed', NULL, $6, NULL)
	`, decFinalID, env.orgID, appID, sealedFinalRat, decDraftID, sealedDraftRat); err != nil {
		t.Fatalf("insert decisions: %v", err)
	}

	// -----------------------------------------------------------------------
	// 1. Create access request -> verify 30-day statutory due date & validation
	// -----------------------------------------------------------------------
	today := env.handler.todayCalendarDate()
	expectedDue := addCalendarDays(today, RightsResponseTargetDays)

	// Invalid payloads rejected with 400: future date, empty applicationId, both linked & requesterName.
	for _, bad := range []map[string]any{
		{"requestType": "access", "receivedOn": addCalendarDays(today, 1), "applicationId": appID},
		{"requestType": "access", "receivedOn": today, "applicationId": "", "requesterName": "Jane"},
		{"requestType": "access", "receivedOn": today, "applicationId": appID, "requesterName": "Duplicate Name"},
		{"requestType": "access", "receivedOn": today},
		{"requestType": "invalid_type", "receivedOn": today, "requesterName": "Jane"},
	} {
		if rec := env.do(&env.adminA, "POST", "/api/rights-requests", bad); rec.Code != http.StatusBadRequest {
			t.Fatalf("POST invalid rights request %v = %d, want 400: %s", bad, rec.Code, rec.Body.String())
		}
	}

	createRec := env.do(&env.adminA, "POST", "/api/rights-requests", map[string]any{
		"requestType":      "access",
		"receivedOn":       today,
		"applicationId":    appID,
		"requesterContact": "kira@example.test",
		"notes":            "APP 12 full record request",
	})
	if createRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/rights-requests = %d: %s", createRec.Code, createRec.Body.String())
	}
	var createResp struct {
		RightsRequest RightsRequestDetail `json:"rightsRequest"`
	}
	_ = json.Unmarshal(createRec.Body.Bytes(), &createResp)
	rr := createResp.RightsRequest
	if rr.DueOn != expectedDue || rr.OriginalDueOn != expectedDue || rr.Status != "received" {
		t.Fatalf("expected 30-day due date %s & status received, got %+v", expectedDue, rr)
	}

	// -----------------------------------------------------------------------
	// 2. Extend due date (validates 'other' requires note, date must be later)
	// -----------------------------------------------------------------------
	if badExt := env.do(&env.adminA, "POST", "/api/rights-requests/"+rr.ID+"/extend", map[string]any{
		"version": rr.Version,
		"dueOn":   addCalendarDays(rr.DueOn, 14),
		"reason":  "other",
	}); badExt.Code != http.StatusBadRequest {
		t.Fatalf("extend reason=other without note = %d, want 400", badExt.Code)
	}
	if badDate := env.do(&env.adminA, "POST", "/api/rights-requests/"+rr.ID+"/extend", map[string]any{
		"version": rr.Version,
		"dueOn":   rr.DueOn,
		"reason":  "cultural_protocol",
	}); badDate.Code != http.StatusBadRequest || !strings.Contains(badDate.Body.String(), "DUE_DATE_NOT_LATER") {
		t.Fatalf("extend same dueOn = %d: %s, want 400 DUE_DATE_NOT_LATER", badDate.Code, badDate.Body.String())
	}

	extendedDue := addCalendarDays(rr.DueOn, 14)
	extRec := env.do(&env.adminA, "POST", "/api/rights-requests/"+rr.ID+"/extend", map[string]any{
		"version": rr.Version,
		"dueOn":   extendedDue,
		"reason":  "cultural_protocol",
		"note":    "Respecting Sorry Business before gathering family records",
	})
	if extRec.Code != http.StatusOK {
		t.Fatalf("POST extend = %d: %s", extRec.Code, extRec.Body.String())
	}
	var extResp struct {
		RightsRequest RightsRequestDetail `json:"rightsRequest"`
	}
	_ = json.Unmarshal(extRec.Body.Bytes(), &extResp)
	if extResp.RightsRequest.DueOn != extendedDue || extResp.RightsRequest.OriginalDueOn != expectedDue {
		t.Fatalf("unexpected extended due dates: %+v", extResp.RightsRequest)
	}

	// -----------------------------------------------------------------------
	// 3. Compile per-person subject bundle PDF via CompileRightsRequestSubjectBundle
	//    Verify ALL covered tables, NO internal staff notes, NO draft decision,
	//    redacted deceased relative name, valid %PDF output, and audit entry!
	// -----------------------------------------------------------------------
	adminTC := &db.TenantContext{
		OrganisationID: env.orgID,
		UserID:         env.adminA.userID,
		Permissions: map[string]bool{
			string(permissions.PermApplicationReadAny): true,
			string(permissions.PermClientReadAny):      true,
			string(permissions.PermReportExport):       true,
			string(permissions.PermCorrespondenceSend): true,
			string(permissions.PermFamilyLinkRequest):  true,
			string(permissions.PermRetentionManage):    true,
		},
		Roles:         []string{"org-admin"},
		CorrelationID: db.NewUUIDv7(),
		RequestID:     db.NewUUIDv7(),
	}
	orgBTC := &db.TenantContext{
		OrganisationID: orgB,
		UserID:         userB,
		Permissions: map[string]bool{
			string(permissions.PermApplicationReadAny): true,
			string(permissions.PermClientReadAny):      true,
			string(permissions.PermReportExport):       true,
			string(permissions.PermCorrespondenceSend): true,
			string(permissions.PermRetentionManage):    true,
		},
		Roles:         []string{"org-admin"},
		CorrelationID: db.NewUUIDv7(),
		RequestID:     db.NewUUIDv7(),
	}

	bundle, pdfBytes, err := env.handler.CompileRightsRequestSubjectBundle(db.WithTenantContext(ctx, adminTC), rr.ID, false)
	if err != nil {
		t.Fatalf("CompileRightsRequestSubjectBundle: %v", err)
	}
	if !bytes.HasPrefix(pdfBytes, []byte("%PDF-")) || len(pdfBytes) < 500 {
		t.Fatalf("expected valid PDF bytes, got len=%d prefix=%q", len(pdfBytes), string(pdfBytes[:min(10, len(pdfBytes))]))
	}
	if bundle.Application.ApplicantName != "Kira Yunupingu" {
		t.Fatalf("expected decrypted applicantName, got %q", bundle.Application.ApplicantName)
	}
	// Shared note included, internal staff-only note MUST NOT appear!
	if len(bundle.SharedNotes) != 1 || bundle.SharedNotes[0].Body != "Shared confirmation note for applicant" {
		t.Fatalf("unexpected shared notes: %+v", bundle.SharedNotes)
	}
	bundleJSON, _ := json.Marshal(bundle)
	if strings.Contains(string(bundleJSON), "SECRET_INTERNAL_STAFF_ONLY_NOTE_DO_NOT_LEAK") {
		t.Fatal("INTERNAL STAFF NOTE LEAKED INTO SUBJECT BUNDLE!")
	}
	if strings.Contains(string(bundleJSON), "UNFINALISED_DRAFT_RATIONALE_SECRET") {
		t.Fatal("UNFINALISED DRAFT DECISION LEAKED INTO SUBJECT BUNDLE!")
	}
	if strings.Contains(string(bundleJSON), "Elder Deceased Name Secret") {
		t.Fatal("DECEASED RELATIVE NAME MUST BE REDACTED BY DEFAULT!")
	}
	// All covered tables populated!
	if len(bundle.Evidence) != 1 || !bundle.Evidence[0].ContainsDeceasedPerson {
		t.Fatalf("unexpected evidence in bundle: %+v", bundle.Evidence)
	}
	if len(bundle.FormResponses) != 1 || bundle.FormResponses[0].RespondentEmail != "kira@example.test" {
		t.Fatalf("unexpected form responses in bundle: %+v", bundle.FormResponses)
	}
	if bundle.FamilyLinks == nil || len(*bundle.FamilyLinks) != 1 || !(*bundle.FamilyLinks)[0].RelativeNameRedacted {
		t.Fatalf("unexpected family links in bundle: %+v", bundle.FamilyLinks)
	}
	if len(bundle.ConsentRecords) != 1 || bundle.ConsentRecords[0].Purpose != "evidence-handling" {
		t.Fatalf("unexpected consents in bundle: %+v", bundle.ConsentRecords)
	}
	if len(bundle.Decisions) != 1 || bundle.Decisions[0].FinalOutcome != "confirmed" {
		t.Fatalf("unexpected decisions in bundle: %+v", bundle.Decisions)
	}

	// Verify subject bundle download was audited.
	var bundleAuditCount int
	_ = env.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM audit_events
		WHERE organisation_id = $1 AND action = 'export.downloaded'
		  AND resource_type = 'rights_request' AND resource_id = $2
		  AND reason = 'subject_access.app12'
	`, env.orgID, rr.ID).Scan(&bundleAuditCount)
	if bundleAuditCount != 1 {
		t.Fatalf("expected 1 subject bundle audit event, got %d", bundleAuditCount)
	}

	// Cross-tenant orgB MUST be refused (403) on HTTP GET/extend/transition AND service calls!
	if rec := env.do(&orgBActor, "GET", "/api/rights-requests/"+rr.ID, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-tenant HTTP GET = %d, want 403", rec.Code)
	}
	if rec := env.do(&orgBActor, "POST", "/api/rights-requests/"+rr.ID+"/extend", map[string]any{
		"version": extResp.RightsRequest.Version,
		"dueOn":   addCalendarDays(extendedDue, 7),
		"reason":  "large_search",
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-tenant HTTP extend = %d, want 403", rec.Code)
	}
	if rec := env.do(&orgBActor, "POST", "/api/rights-requests/"+rr.ID+"/transition", map[string]any{
		"version": extResp.RightsRequest.Version,
		"to":      "in_progress",
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-tenant HTTP transition = %d, want 403", rec.Code)
	}
	if _, err := env.handler.GetRightsRequest(db.WithTenantContext(ctx, orgBTC), rr.ID); err == nil {
		t.Fatal("cross-tenant GetRightsRequest must be refused")
	}
	if _, _, err := env.handler.CompileRightsRequestSubjectBundle(db.WithTenantContext(ctx, orgBTC), rr.ID, false); err == nil {
		t.Fatal("cross-tenant CompileRightsRequestSubjectBundle must be refused")
	}

	// -----------------------------------------------------------------------
	// 4. Transition to in_progress -> refuse validation (refusalReason required,
	//    reason="other" requires note) -> refuse closes with closed_by_user_id & closed_at
	// -----------------------------------------------------------------------
	inProgRec := env.do(&env.adminA, "POST", "/api/rights-requests/"+rr.ID+"/transition", map[string]any{
		"version": extResp.RightsRequest.Version,
		"to":      "in_progress",
	})
	if inProgRec.Code != http.StatusOK {
		t.Fatalf("transition in_progress = %d: %s", inProgRec.Code, inProgRec.Body.String())
	}
	var inProgResp struct {
		RightsRequest RightsRequestDetail `json:"rightsRequest"`
	}
	_ = json.Unmarshal(inProgRec.Body.Bytes(), &inProgResp)

	// Refusal WITHOUT refusalReason -> 400!
	if noReason := env.do(&env.adminA, "POST", "/api/rights-requests/"+rr.ID+"/transition", map[string]any{
		"version": inProgResp.RightsRequest.Version,
		"to":      "refused",
	}); noReason.Code != http.StatusBadRequest {
		t.Fatalf("refuse without refusalReason = %d, want 400", noReason.Code)
	}
	// Refusal with refusalReason="other" WITHOUT note -> 400!
	if otherNoNote := env.do(&env.adminA, "POST", "/api/rights-requests/"+rr.ID+"/transition", map[string]any{
		"version":       inProgResp.RightsRequest.Version,
		"to":            "refused",
		"refusalReason": "other",
	}); otherNoNote.Code != http.StatusBadRequest {
		t.Fatalf("refuse reason=other without note = %d, want 400", otherNoNote.Code)
	}

	// Valid refusal closes request and records closed_at + closed_by_user_id!
	refuseRec := env.do(&env.adminA, "POST", "/api/rights-requests/"+rr.ID+"/transition", map[string]any{
		"version":       inProgResp.RightsRequest.Version,
		"to":            "refused",
		"refusalReason": "privacy_of_others",
		"note":          "Third-party genealogy redacted under APP 12.3(b)",
	})
	if refuseRec.Code != http.StatusOK {
		t.Fatalf("transition refused = %d: %s", refuseRec.Code, refuseRec.Body.String())
	}
	var refusedResp struct {
		RightsRequest RightsRequestDetail `json:"rightsRequest"`
	}
	_ = json.Unmarshal(refuseRec.Body.Bytes(), &refusedResp)
	if refusedResp.RightsRequest.Status != "refused" ||
		refusedResp.RightsRequest.RefusalReason == nil || *refusedResp.RightsRequest.RefusalReason != "privacy_of_others" ||
		refusedResp.RightsRequest.ClosedAt == nil ||
		refusedResp.RightsRequest.ClosedByUserID == nil || *refusedResp.RightsRequest.ClosedByUserID != env.adminA.userID {
		t.Fatalf("expected closed refused request with closedAt & closedByUserId=%s, got %+v", env.adminA.userID, refusedResp.RightsRequest)
	}

	// Closed request cannot be extended or transitioned further (409 INVALID_TRANSITION).
	if closedExt := env.do(&env.adminA, "POST", "/api/rights-requests/"+rr.ID+"/extend", map[string]any{
		"version": refusedResp.RightsRequest.Version,
		"dueOn":   addCalendarDays(extendedDue, 5),
		"reason":  "large_search",
	}); closedExt.Code != http.StatusConflict {
		t.Fatalf("extend closed request = %d, want 409", closedExt.Code)
	}

	// -----------------------------------------------------------------------
	// 5. Erasure request:
	//    - Refused under official-record lock (finalised decision on appID)
	//    - Refused under active legal hold (on clean non-official app2)
	//    - Succeeds once legal hold released: anonymises PII across tables + audits!
	//    - Cross-tenant orgB refused!
	// -----------------------------------------------------------------------
	// 5a. Official-record lock on appID (has finalised decision).
	erOfficialRec := env.do(&env.adminA, "POST", "/api/rights-requests", map[string]any{
		"requestType":   "erasure",
		"receivedOn":    today,
		"applicationId": appID,
		"notes":         "Erasure requested on official record",
	})
	if erOfficialRec.Code != http.StatusCreated {
		t.Fatalf("POST erasure rights request (official) = %d: %s", erOfficialRec.Code, erOfficialRec.Body.String())
	}
	var erOfficialResp struct {
		RightsRequest RightsRequestDetail `json:"rightsRequest"`
	}
	_ = json.Unmarshal(erOfficialRec.Body.Bytes(), &erOfficialResp)

	if _, err := env.handler.ExecuteRightsRequestErasure(db.WithTenantContext(ctx, adminTC), erOfficialResp.RightsRequest.ID); err == nil {
		t.Fatal("expected erasure to be refused on official record")
	} else if appErr, ok := db.AsAppError(err); !ok || appErr.HTTPStatus != 409 || appErr.Code != "ERASURE_BLOCKED_OFFICIAL_RECORD" {
		t.Fatalf("expected 409 ERASURE_BLOCKED_OFFICIAL_RECORD, got %v", err)
	}

	// 5b. Non-official application (app2) with legal hold -> refused -> release hold -> anonymised!
	app2ID := db.NewUUIDv7()
	sealedApp2Name, _ := env.crypto.SealField(ctx, env.orgID, "applications", "applicant_name", app2ID, "Miriama Draft")
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO applications (id, organisation_id, reference, applicant_name, status, priority, intake)
		VALUES ($1, $2, 'APP-2026-ER02', $3, 'draft', 'normal', '{"phone":"0400999888"}'::jsonb)
	`, app2ID, env.orgID, sealedApp2Name); err != nil {
		t.Fatalf("insert app2: %v", err)
	}
	ev2ID := db.NewUUIDv7()
	_, _ = env.pool.Exec(ctx, `
		INSERT INTO evidence (id, organisation_id, application_id, file_name, declared_content_type, size_bytes, status)
		VALUES ($1, $2, $3, 'miriama-id.pdf', 'application/pdf', 1024, 'clean')
	`, ev2ID, env.orgID, app2ID)
	fl2ID := db.NewUUIDv7()
	sealedFl2, _ := env.crypto.SealField(ctx, env.orgID, "family_links", "relative_name", fl2ID, "Aunty Miri")
	_, _ = env.pool.Exec(ctx, `
		INSERT INTO family_links (id, organisation_id, application_id, requested_by_user_id, relationship, relative_name, status)
		VALUES ($1, $2, $3, $4, 'aunt', $5, 'requested')
	`, fl2ID, env.orgID, app2ID, env.adminA.userID, sealedFl2)

	er2Rec := env.do(&env.adminA, "POST", "/api/rights-requests", map[string]any{
		"requestType":   "erasure",
		"receivedOn":    today,
		"applicationId": app2ID,
		"notes":         "Withdraw and anonymise draft",
	})
	if er2Rec.Code != http.StatusCreated {
		t.Fatalf("POST erasure rights request (app2) = %d: %s", er2Rec.Code, er2Rec.Body.String())
	}
	var er2Resp struct {
		RightsRequest RightsRequestDetail `json:"rightsRequest"`
	}
	_ = json.Unmarshal(er2Rec.Body.Bytes(), &er2Resp)

	// Place active legal hold on app2.
	holdRec := env.do(&env.adminA, "POST", "/api/retention/holds", map[string]any{
		"resourceType": "application",
		"resourceId":   app2ID,
		"reason":       "Active tribunal inquiry",
	})
	if holdRec.Code != http.StatusOK {
		t.Fatalf("POST legal hold on app2 = %d: %s", holdRec.Code, holdRec.Body.String())
	}
	var holdResp struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(holdRec.Body.Bytes(), &holdResp)

	// Erasure MUST fail with 409 ERASURE_BLOCKED_LEGAL_HOLD!
	if _, err := env.handler.ExecuteRightsRequestErasure(db.WithTenantContext(ctx, adminTC), er2Resp.RightsRequest.ID); err == nil {
		t.Fatal("expected erasure to be refused while legal hold active")
	} else if appErr, ok := db.AsAppError(err); !ok || appErr.HTTPStatus != 409 || appErr.Code != "ERASURE_BLOCKED_LEGAL_HOLD" {
		t.Fatalf("expected 409 ERASURE_BLOCKED_LEGAL_HOLD, got %v", err)
	}

	// Cross-tenant orgB MUST be refused (403) on erasure!
	if _, err := env.handler.ExecuteRightsRequestErasure(db.WithTenantContext(ctx, orgBTC), er2Resp.RightsRequest.ID); err == nil {
		t.Fatal("cross-tenant erasure must be refused")
	}

	// Release legal hold -> erasure succeeds and anonymises PII across application, evidence, family_links!
	if rel := env.do(&env.adminA, "DELETE", "/api/retention/holds/"+holdResp.ID, nil); rel.Code != http.StatusOK {
		t.Fatalf("release legal hold = %d: %s", rel.Code, rel.Body.String())
	}
	erRes, err := env.handler.ExecuteRightsRequestErasure(db.WithTenantContext(ctx, adminTC), er2Resp.RightsRequest.ID)
	if err != nil {
		t.Fatalf("ExecuteRightsRequestErasure after hold release: %v", err)
	}
	if erRes.EvidenceAnonymised != 1 || erRes.FamilyLinksAnonymised != 1 {
		t.Fatalf("unexpected erasure counts: %+v", erRes)
	}

	// Verify DB columns were anonymised cleanly.
	var storedAppName string
	var storedIntake *string
	var appAnonAt *time.Time
	_ = env.pool.QueryRow(ctx, `SELECT applicant_name, intake::text, anonymised_at FROM applications WHERE id = $1`, app2ID).Scan(&storedAppName, &storedIntake, &appAnonAt)
	openedAnonApp, err := env.crypto.OpenField(ctx, env.orgID, "applications", "applicant_name", app2ID, storedAppName)
	if err != nil || openedAnonApp != rightsAnonymisedPlaceholder || storedIntake != nil || appAnonAt == nil {
		t.Fatalf("application not cleanly anonymised: name=%q err=%v intake=%v anonAt=%v", openedAnonApp, err, storedIntake, appAnonAt)
	}
	var storedEvName string
	_ = env.pool.QueryRow(ctx, `SELECT file_name FROM evidence WHERE id = $1`, ev2ID).Scan(&storedEvName)
	if storedEvName != rightsAnonymisedPlaceholder {
		t.Fatalf("evidence file_name = %q, want %q", storedEvName, rightsAnonymisedPlaceholder)
	}
	var storedFlName string
	_ = env.pool.QueryRow(ctx, `SELECT relative_name FROM family_links WHERE id = $1`, fl2ID).Scan(&storedFlName)
	openedFlName, _ := env.crypto.OpenField(ctx, env.orgID, "family_links", "relative_name", fl2ID, storedFlName)
	if openedFlName != rightsAnonymisedPlaceholder {
		t.Fatalf("family_link relative_name = %q, want %q", openedFlName, rightsAnonymisedPlaceholder)
	}

	// Close the erasure request (received -> in_progress -> completed) and confirm closed_by_user_id + closed_at.
	ip2 := env.do(&env.adminA, "POST", "/api/rights-requests/"+er2Resp.RightsRequest.ID+"/transition", map[string]any{
		"version": er2Resp.RightsRequest.Version,
		"to":      "in_progress",
	})
	var ip2Resp struct {
		RightsRequest RightsRequestDetail `json:"rightsRequest"`
	}
	_ = json.Unmarshal(ip2.Body.Bytes(), &ip2Resp)
	done2 := env.do(&env.adminA, "POST", "/api/rights-requests/"+er2Resp.RightsRequest.ID+"/transition", map[string]any{
		"version": ip2Resp.RightsRequest.Version,
		"to":      "completed",
		"note":    "PII anonymised and applicant notified",
	})
	if done2.Code != http.StatusOK {
		t.Fatalf("close erasure request = %d: %s", done2.Code, done2.Body.String())
	}
	var done2Resp struct {
		RightsRequest RightsRequestDetail `json:"rightsRequest"`
	}
	_ = json.Unmarshal(done2.Body.Bytes(), &done2Resp)
	if done2Resp.RightsRequest.ClosedAt == nil || done2Resp.RightsRequest.ClosedByUserID == nil || *done2Resp.RightsRequest.ClosedByUserID != env.adminA.userID {
		t.Fatalf("expected closedByUserId=%s & closedAt, got %+v", env.adminA.userID, done2Resp.RightsRequest)
	}

	// Verify erasure audit trail (2 refusals + 1 execution).
	var refusedAudit, execAudit int
	_ = env.pool.QueryRow(ctx, `SELECT COUNT(*) FROM audit_events WHERE organisation_id = $1 AND action = 'rights_request.erasure_refused' AND result = 'denied'`, env.orgID).Scan(&refusedAudit)
	_ = env.pool.QueryRow(ctx, `SELECT COUNT(*) FROM audit_events WHERE organisation_id = $1 AND action = 'rights_request.erasure_executed' AND resource_id = $2 AND result = 'success'`, env.orgID, er2Resp.RightsRequest.ID).Scan(&execAudit)
	if refusedAudit != 2 || execAudit != 1 {
		t.Fatalf("expected 2 erasure_refused + 1 erasure_executed audit rows, got refused=%d exec=%d", refusedAudit, execAudit)
	}
}

func TestRightsRequestHTTPBundleAndErasureIntegration(t *testing.T) {
	env := setupGovernanceEnv(t)
	ctx := context.Background()
	today := env.handler.todayCalendarDate()

	// Seed a second organisation + actor to verify cross-tenant HTTP refusal.
	orgB := db.NewUUIDv7()
	userB := db.NewUUIDv7()
	roleB := db.NewUUIDv7()
	memB := db.NewUUIDv7()
	sessB := db.NewUUIDv7()
	tokB := "gov-rr-http-orgb-" + sessB
	if _, err := env.pool.Exec(ctx, `INSERT INTO organisations (id, legal_name, slug, status) VALUES ($1, 'Foreign HTTP Org', $2, 'active')`, orgB, "rr-http-b-"+orgB[len(orgB)-8:]); err != nil {
		t.Fatalf("insert orgB: %v", err)
	}
	if _, err := env.pool.Exec(ctx, `INSERT INTO users (id, name, email, email_verified) VALUES ($1, 'Foreign HTTP Admin', $2, true)`, userB, "foreign-http-"+userB[len(userB)-8:]+"@example.test"); err != nil {
		t.Fatalf("insert userB: %v", err)
	}
	if _, err := env.pool.Exec(ctx, `INSERT INTO passkeys (id, user_id, credential_id, public_key, counter) VALUES ($1, $2, $3, 'pk', 0)`, db.NewUUIDv7(), userB, "cred-http-"+userB); err != nil {
		t.Fatalf("insert passkeyB: %v", err)
	}
	if _, err := env.pool.Exec(ctx, `INSERT INTO roles (id, organisation_id, slug, name, is_system) VALUES ($1, $2, 'rr-http-admin', 'rr-http-admin', false)`, roleB, orgB); err != nil {
		t.Fatalf("insert roleB: %v", err)
	}
	for _, p := range []permissions.Permission{
		permissions.PermApplicationReadAny,
		permissions.PermClientReadAny,
		permissions.PermReportExport,
		permissions.PermCorrespondenceSend,
		permissions.PermRetentionManage,
	} {
		_, _ = env.pool.Exec(ctx, `INSERT INTO permissions (key, category, description) VALUES ($1, 'administration', 'test') ON CONFLICT DO NOTHING`, string(p))
		_, _ = env.pool.Exec(ctx, `INSERT INTO role_permissions (id, role_id, permission_key) VALUES ($1, $2, $3)`, db.NewUUIDv7(), roleB, string(p))
	}
	_, _ = env.pool.Exec(ctx, `INSERT INTO memberships (id, organisation_id, user_id, status) VALUES ($1, $2, $3, 'active')`, memB, orgB, userB)
	_, _ = env.pool.Exec(ctx, `INSERT INTO membership_roles (id, membership_id, role_id) VALUES ($1, $2, $3)`, db.NewUUIDv7(), memB, roleB)
	_, _ = env.pool.Exec(ctx, `
		INSERT INTO sessions (id, token, user_id, expires_at, active_organisation_id, last_authenticated_at)
		VALUES ($1, $2, $3, now() + interval '1 hour', $4, now())
	`, sessB, tokB, userB, orgB)
	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = env.pool.Exec(cleanCtx, `DELETE FROM organisations WHERE id = $1`, orgB)
		_, _ = env.pool.Exec(cleanCtx, `DELETE FROM users WHERE id = $1`, userB)
	})
	orgBActor := testActor{
		userID:    userB,
		sessionID: sessB,
		cookieVal: middleware.SignSessionToken(tokB, env.cfg.BetterAuthSecret),
	}

	// Seed a draft application with evidence and an access + erasure rights request.
	appID := db.NewUUIDv7()
	sealedName, err := env.crypto.SealField(ctx, env.orgID, "applications", "applicant_name", appID, "Talia Ngal")
	if err != nil {
		t.Fatalf("seal applicant_name: %v", err)
	}
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO applications (id, organisation_id, reference, applicant_name, status, priority)
		VALUES ($1, $2, 'APP-2026-HTTP01', $3, 'draft', 'normal')
	`, appID, env.orgID, sealedName); err != nil {
		t.Fatalf("insert application: %v", err)
	}
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO evidence (id, organisation_id, application_id, file_name, declared_content_type, size_bytes, status)
		VALUES ($1, $2, $3, 'talia-doc.pdf', 'application/pdf', 512, 'clean')
	`, db.NewUUIDv7(), env.orgID, appID); err != nil {
		t.Fatalf("insert evidence: %v", err)
	}

	// 1. Access rights request -> GET /api/rights-requests/{id}/bundle returns audited PDF.
	accRec := env.do(&env.adminA, "POST", "/api/rights-requests", map[string]any{
		"requestType":   "access",
		"receivedOn":    today,
		"applicationId": appID,
	})
	if accRec.Code != http.StatusCreated {
		t.Fatalf("POST access request = %d: %s", accRec.Code, accRec.Body.String())
	}
	var accResp struct {
		RightsRequest RightsRequestDetail `json:"rightsRequest"`
	}
	_ = json.Unmarshal(accRec.Body.Bytes(), &accResp)

	bundleRec := env.do(&env.adminA, "GET", "/api/rights-requests/"+accResp.RightsRequest.ID+"/bundle", nil)
	if bundleRec.Code != http.StatusOK {
		t.Fatalf("GET /api/rights-requests/{id}/bundle = %d: %s", bundleRec.Code, bundleRec.Body.String())
	}
	if ct := bundleRec.Header().Get("Content-Type"); ct != "application/pdf" {
		t.Fatalf("Content-Type = %q, want application/pdf", ct)
	}
	if cc := bundleRec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", cc)
	}
	if xcto := bundleRec.Header().Get("X-Content-Type-Options"); xcto != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", xcto)
	}
	if cd := bundleRec.Header().Get("Content-Disposition"); !strings.Contains(cd, "subject-access-APP-2026-HTTP01.pdf") {
		t.Fatalf("unexpected Content-Disposition = %q", cd)
	}
	if !bytes.HasPrefix(bundleRec.Body.Bytes(), []byte("%PDF-")) {
		t.Fatalf("bundle response does not start with %%PDF-")
	}

	// Cross-tenant and unauthorised actors are refused on bundle download.
	if foreignBundle := env.do(&orgBActor, "GET", "/api/rights-requests/"+accResp.RightsRequest.ID+"/bundle", nil); foreignBundle.Code != http.StatusForbidden {
		t.Fatalf("cross-tenant GET bundle = %d, want 403", foreignBundle.Code)
	}
	if staffCBundle := env.do(&env.staffC, "GET", "/api/rights-requests/"+accResp.RightsRequest.ID+"/bundle", nil); staffCBundle.Code != http.StatusForbidden {
		t.Fatalf("limited staff GET bundle = %d, want 403", staffCBundle.Code)
	}

	// 2. Erasure rights request -> blocked under legal hold, succeeds via HTTP POST after release.
	erRec := env.do(&env.adminA, "POST", "/api/rights-requests", map[string]any{
		"requestType":   "erasure",
		"receivedOn":    today,
		"applicationId": appID,
	})
	if erRec.Code != http.StatusCreated {
		t.Fatalf("POST erasure request = %d: %s", erRec.Code, erRec.Body.String())
	}
	var erResp struct {
		RightsRequest RightsRequestDetail `json:"rightsRequest"`
	}
	_ = json.Unmarshal(erRec.Body.Bytes(), &erResp)

	holdRec := env.do(&env.adminA, "POST", "/api/retention/holds", map[string]any{
		"resourceType": "application",
		"resourceId":   appID,
		"reason":       "Pending review",
	})
	if holdRec.Code != http.StatusOK {
		t.Fatalf("POST legal hold = %d: %s", holdRec.Code, holdRec.Body.String())
	}
	var holdResp struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(holdRec.Body.Bytes(), &holdResp)

	blockedRec := env.do(&env.adminA, "POST", "/api/rights-requests/"+erResp.RightsRequest.ID+"/erasure", nil)
	if blockedRec.Code != http.StatusConflict || !strings.Contains(blockedRec.Body.String(), "ERASURE_BLOCKED_LEGAL_HOLD") {
		t.Fatalf("POST erasure under legal hold = %d: %s, want 409 ERASURE_BLOCKED_LEGAL_HOLD", blockedRec.Code, blockedRec.Body.String())
	}
	if foreignErasure := env.do(&orgBActor, "POST", "/api/rights-requests/"+erResp.RightsRequest.ID+"/erasure", nil); foreignErasure.Code != http.StatusForbidden {
		t.Fatalf("cross-tenant POST erasure = %d, want 403", foreignErasure.Code)
	}

	if rel := env.do(&env.adminA, "DELETE", "/api/retention/holds/"+holdResp.ID, nil); rel.Code != http.StatusOK {
		t.Fatalf("DELETE legal hold = %d: %s", rel.Code, rel.Body.String())
	}
	okRec := env.do(&env.adminA, "POST", "/api/rights-requests/"+erResp.RightsRequest.ID+"/erasure", nil)
	if okRec.Code != http.StatusOK {
		t.Fatalf("POST erasure after hold release = %d: %s", okRec.Code, okRec.Body.String())
	}
	var okResp struct {
		Erasure ErasureResult `json:"erasure"`
	}
	if err := json.Unmarshal(okRec.Body.Bytes(), &okResp); err != nil {
		t.Fatalf("decode erasure response: %v", err)
	}
	if okResp.Erasure.ApplicationID != appID || okResp.Erasure.EvidenceAnonymised != 1 {
		t.Fatalf("unexpected HTTP erasure result: %+v", okResp.Erasure)
	}
}
