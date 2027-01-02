package applications

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
)

func TestCulturalSafetyGenealogyAccessUnit(t *testing.T) {
	// Applicant must NEVER be allowed to read family links.
	applicantTC := &db.TenantContext{
		OrganisationID: db.NewUUIDv7(),
		UserID:         db.NewUUIDv7(),
		Roles:          []string{string(permissions.RoleApplicant)},
		Permissions: map[string]bool{
			string(permissions.PermApplicationReadOwn): true,
		},
	}
	if CanReadFamilyLinks(applicantTC) {
		t.Fatal("applicant must never satisfy CanReadFamilyLinks")
	}

	// Staff without family-link permission cannot read genealogy.
	caseOnlyTC := &db.TenantContext{
		OrganisationID: db.NewUUIDv7(),
		UserID:         db.NewUUIDv7(),
		Roles:          []string{string(permissions.RoleCaseOfficer)},
		Permissions: map[string]bool{
			string(permissions.PermApplicationReadAny): true,
		},
	}
	if CanReadFamilyLinks(caseOnlyTC) {
		t.Fatal("staff without family-link permission must not read family links")
	}

	// Family-link permission without staff case read cannot read genealogy.
	familyOnlyTC := &db.TenantContext{
		OrganisationID: db.NewUUIDv7(),
		UserID:         db.NewUUIDv7(),
		Permissions: map[string]bool{
			string(permissions.PermFamilyLinkRequest): true,
		},
	}
	if CanReadFamilyLinks(familyOnlyTC) {
		t.Fatal("family-link permission without staff case read must not satisfy CanReadFamilyLinks")
	}

	// Genealogy officer with staff case read IS permitted.
	genealogyTC := &db.TenantContext{
		OrganisationID: db.NewUUIDv7(),
		UserID:         db.NewUUIDv7(),
		Permissions: map[string]bool{
			string(permissions.PermFamilyLinkRequest):       true,
			string(permissions.PermApplicationReadAssigned): true,
		},
	}
	if !CanReadFamilyLinks(genealogyTC) {
		t.Fatal("genealogy officer with staff case read should satisfy CanReadFamilyLinks")
	}
}

func TestIntegrationCulturalSafetyDeceasedFlagsAndSorryBusinessPause(t *testing.T) {
	env := setupIntegration(t)
	ctx := context.Background()

	// Seed a second tenant (orgB) to prove strict cross-tenant isolation.
	orgB := db.NewUUIDv7()
	userB := db.NewUUIDv7()
	memB := db.NewUUIDv7()
	if _, err := env.pool.Exec(ctx,
		`INSERT INTO organisations (id, legal_name, slug, status) VALUES ($1, 'Other Org', $2, 'active')`,
		orgB, "other-cs-"+orgB,
	); err != nil {
		t.Fatalf("seed orgB: %v", err)
	}
	if _, err := env.pool.Exec(ctx,
		`INSERT INTO organisation_keys (id, organisation_id, custody_mode, kms_key_arn, key_version, status)
		 VALUES ($1, $2, 'blakpath_managed', $3, 1, 'active')`,
		db.NewUUIDv7(), orgB, crypto.DevTenantKeyARN,
	); err != nil {
		t.Fatalf("seed orgB key: %v", err)
	}
	if _, err := env.pool.Exec(ctx,
		`INSERT INTO users (id, name, email, email_verified) VALUES ($1, 'Foreign Staff', $2, true)`,
		userB, "foreign-cs-"+userB+"@example.test",
	); err != nil {
		t.Fatalf("seed userB: %v", err)
	}
	if _, err := env.pool.Exec(ctx,
		`INSERT INTO memberships (id, organisation_id, user_id, status) VALUES ($1, $2, $3, 'active')`,
		memB, orgB, userB,
	); err != nil {
		t.Fatalf("seed memB: %v", err)
	}
	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = env.pool.Exec(cleanCtx, `DELETE FROM organisations WHERE id = $1`, orgB)
		_, _ = env.pool.Exec(cleanCtx, `DELETE FROM users WHERE id = $1`, userB)
	})
	orgBTC := &db.TenantContext{
		OrganisationID: orgB,
		UserID:         userB,
		MembershipID:   memB,
		Roles:          []string{string(permissions.RoleOrganisationAdmin)},
		Permissions: map[string]bool{
			string(permissions.PermApplicationReadAny): true,
			string(permissions.PermFamilyLinkRequest):  true,
			string(permissions.PermFamilyLinkApprove):  true,
			string(permissions.PermEvidenceClassify):   true,
			string(permissions.PermReportExport):       true,
		},
		SessionID:     db.NewUUIDv7(),
		CorrelationID: db.NewUUIDv7(),
		RequestID:     db.NewUUIDv7(),
	}

	// Configure custom organisation cultural-safety deceased warning copy.
	customWarning := "Cultural notice: this file names an Elder who has passed. Proceed only with community permission."
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO organisation_settings (id, organisation_id, terminology)
		VALUES ($1, $2, $3::jsonb)
		ON CONFLICT (organisation_id) DO UPDATE SET terminology = EXCLUDED.terminology
	`, db.NewUUIDv7(), env.orgID, `{"deceased_name_warning":"`+customWarning+`"}`); err != nil {
		t.Fatalf("upsert organisation_settings: %v", err)
	}

	adminTC, _ := env.seedUser(t, "Org Admin", permissions.RoleOrganisationAdmin)
	adminTC.Permissions[string(permissions.PermApplicationCreate)] = true
	adminTC.Permissions[string(permissions.PermApplicationUpdateIntake)] = true
	adminTC.Permissions[string(permissions.PermApplicationAssign)] = true
	adminTC.Permissions[string(permissions.PermApplicationReadAny)] = true
	adminTC.Permissions[string(permissions.PermFamilyLinkRequest)] = true
	adminTC.Permissions[string(permissions.PermFamilyLinkApprove)] = true
	adminTC.Permissions[string(permissions.PermReportExport)] = true
	adminTC.Permissions[string(permissions.PermCorrespondenceSend)] = true
	adminTC.Permissions[string(permissions.PermEvidenceUploadOnBehalf)] = true
	adminTC.Permissions[string(permissions.PermEvidenceRequest)] = true
	adminTC.Permissions[string(permissions.PermEvidenceClassify)] = true

	elderTC, _ := env.seedUser(t, "Elder Reviewer", permissions.RoleElderCulturalAuthority)
	applicantTC, _ := env.seedUser(t, "Applicant", permissions.RoleApplicant)

	// Create application with applicant email in intake for evidence-request notify test.
	app, err := env.handler.CreateApplication(db.WithTenantContext(ctx, adminTC), CreateApplicationInput{
		ApplicantName: "Jarrah Williams",
		Intake:        map[string]any{"email": "jarrah@example.test"},
	})
	if err != nil {
		t.Fatalf("CreateApplication: %v", err)
	}

	// -----------------------------------------------------------------------
	// 1. Deceased-person flags on family links: create, list (+ deceasedWarning),
	//    update via set_deceased, approve preservation, audit trail, tenant isolation.
	// -----------------------------------------------------------------------
	createLivingRec := env.doJSON(t, adminTC, http.MethodPost, "/api/applications/"+app.ID+"/family-links", map[string]any{
		"relationship":     "aunt",
		"relativeName":     "Aunty Ruby",
		"community":        "Bundjalung",
		"relativeDeceased": false,
	})
	if createLivingRec.Code != http.StatusCreated {
		t.Fatalf("create living family link = %d: %s", createLivingRec.Code, createLivingRec.Body.String())
	}
	var livingResp struct {
		Link FamilyLink `json:"link"`
	}
	_ = json.Unmarshal(createLivingRec.Body.Bytes(), &livingResp)
	if livingResp.Link.RelativeDeceased {
		t.Fatal("expected relativeDeceased=false on living link")
	}

	createDeceasedRec := env.doJSON(t, adminTC, http.MethodPost, "/api/applications/"+app.ID+"/family-links", map[string]any{
		"relationship":     "grandfather",
		"relativeName":     "Uncle Banjo",
		"community":        "Bundjalung",
		"relativeDeceased": true,
	})
	if createDeceasedRec.Code != http.StatusCreated {
		t.Fatalf("create deceased family link = %d: %s", createDeceasedRec.Code, createDeceasedRec.Body.String())
	}
	var deceasedResp struct {
		Link FamilyLink `json:"link"`
	}
	_ = json.Unmarshal(createDeceasedRec.Body.Bytes(), &deceasedResp)
	if !deceasedResp.Link.RelativeDeceased || deceasedResp.Link.RelativeName != "Uncle Banjo" {
		t.Fatalf("expected relativeDeceased=true and decrypted name, got %+v", deceasedResp.Link)
	}

	// Verify DB row stores sealed relative_name (not plaintext) and relative_deceased = true.
	var rawName string
	var dbDeceased bool
	if err := env.pool.QueryRow(ctx, `SELECT relative_name, relative_deceased FROM family_links WHERE id = $1`, deceasedResp.Link.ID).Scan(&rawName, &dbDeceased); err != nil {
		t.Fatalf("query family_links: %v", err)
	}
	if !dbDeceased || strings.Contains(rawName, "Uncle Banjo") {
		t.Fatalf("expected dbDeceased=true and sealed name, got deceased=%v rawName=%q", dbDeceased, rawName)
	}

	// Update living link -> relativeDeceased=true via PATCH operation=set_deceased.
	setDecRec := env.doJSON(t, adminTC, http.MethodPatch, "/api/applications/"+app.ID+"/family-links/"+livingResp.Link.ID, map[string]any{
		"operation":        "set_deceased",
		"relativeDeceased": true,
	})
	if setDecRec.Code != http.StatusOK {
		t.Fatalf("PATCH set_deceased = %d: %s", setDecRec.Code, setDecRec.Body.String())
	}
	var updatedResp struct {
		Link FamilyLink `json:"link"`
	}
	_ = json.Unmarshal(setDecRec.Body.Bytes(), &updatedResp)
	if !updatedResp.Link.RelativeDeceased {
		t.Fatalf("expected relativeDeceased=true after set_deceased, got %+v", updatedResp.Link)
	}

	// Missing relativeDeceased boolean on set_deceased -> 400.
	if badSet := env.doJSON(t, adminTC, http.MethodPatch, "/api/applications/"+app.ID+"/family-links/"+livingResp.Link.ID, map[string]any{
		"operation": "set_deceased",
	}); badSet.Code != http.StatusBadRequest {
		t.Fatalf("set_deceased missing bool = %d, want 400", badSet.Code)
	}

	// Verify family_link.updated audit event recorded before/after relativeDeceased transition.
	var auditUpdatedCount int
	if err := env.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM audit_events
		WHERE organisation_id = $1
		  AND action = 'family_link.updated'
		  AND resource_id = $2
		  AND before_meta->>'relativeDeceased' = 'false'
		  AND after_meta->>'relativeDeceased' = 'true'
	`, env.orgID, livingResp.Link.ID).Scan(&auditUpdatedCount); err != nil {
		t.Fatalf("query family_link.updated audit: %v", err)
	}
	if auditUpdatedCount != 1 {
		t.Fatalf("expected 1 family_link.updated audit row with before=false after=true, got %d", auditUpdatedCount)
	}

	// Approve deceased link by second actor (elderTC) -> preserves relativeDeceased=true.
	approveRec := env.doJSON(t, elderTC, http.MethodPatch, "/api/applications/"+app.ID+"/family-links/"+deceasedResp.Link.ID, map[string]any{
		"operation": "approve",
		"note":      "Confirmed by community elders",
	})
	if approveRec.Code != http.StatusOK {
		t.Fatalf("elder approve = %d: %s", approveRec.Code, approveRec.Body.String())
	}
	var approvedResp struct {
		Link FamilyLink `json:"link"`
	}
	_ = json.Unmarshal(approveRec.Body.Bytes(), &approvedResp)
	if !approvedResp.Link.RelativeDeceased || approvedResp.Link.Status != "approved" {
		t.Fatalf("expected approved link to retain relativeDeceased=true, got %+v", approvedResp.Link)
	}

	// List family links -> returns both links with relativeDeceased=true AND org's custom deceasedWarning!
	listRec := env.doJSON(t, adminTC, http.MethodGet, "/api/applications/"+app.ID+"/family-links", nil)
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET family-links = %d: %s", listRec.Code, listRec.Body.String())
	}
	var listResp struct {
		Links           []FamilyLink `json:"links"`
		DeceasedWarning string       `json:"deceasedWarning"`
	}
	_ = json.Unmarshal(listRec.Body.Bytes(), &listResp)
	if len(listResp.Links) != 2 {
		t.Fatalf("expected 2 family links, got %d", len(listResp.Links))
	}
	for _, l := range listResp.Links {
		if !l.RelativeDeceased {
			t.Fatalf("expected relativeDeceased=true in list for %s", l.ID)
		}
	}
	if listResp.DeceasedWarning != customWarning {
		t.Fatalf("deceasedWarning = %q, want %q", listResp.DeceasedWarning, customWarning)
	}

	// Applicant and cross-tenant orgB are BOTH refused (403).
	if rec := env.doJSON(t, applicantTC, http.MethodGet, "/api/applications/"+app.ID+"/family-links", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("applicant GET family-links = %d, want 403", rec.Code)
	}
	if rec := env.doJSON(t, orgBTC, http.MethodGet, "/api/applications/"+app.ID+"/family-links", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-tenant GET family-links = %d, want 403", rec.Code)
	}
	if rec := env.doJSON(t, orgBTC, http.MethodPatch, "/api/applications/"+app.ID+"/family-links/"+deceasedResp.Link.ID, map[string]any{
		"operation":        "set_deceased",
		"relativeDeceased": false,
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-tenant PATCH set_deceased = %d, want 403", rec.Code)
	}

	// -----------------------------------------------------------------------
	// 2. Deceased-person flag on evidence: create, toggle via classify, audit & bundle.
	// -----------------------------------------------------------------------
	evUploadRec := env.doJSON(t, adminTC, http.MethodPost, "/api/applications/"+app.ID+"/evidence", map[string]any{
		"fileName":               "historic-photo.jpg",
		"contentType":            "image/jpeg",
		"sizeBytes":              4096,
		"receiptChannel":         "in_person",
		"receivedOn":             "2026-01-02",
		"containsDeceasedPerson": true,
	})
	if evUploadRec.Code != http.StatusCreated {
		t.Fatalf("POST evidence = %d: %s", evUploadRec.Code, evUploadRec.Body.String())
	}
	var evResp struct {
		Evidence Evidence `json:"evidence"`
	}
	_ = json.Unmarshal(evUploadRec.Body.Bytes(), &evResp)
	if !evResp.Evidence.ContainsDeceasedPerson {
		t.Fatalf("expected containsDeceasedPerson=true on upload, got %+v", evResp.Evidence)
	}

	// Toggle containsDeceasedPerson false -> true via classification endpoint and verify audit.
	classOff := env.doJSON(t, adminTC, http.MethodPost, "/api/evidence/"+evResp.Evidence.ID+"/classification", map[string]any{
		"containsDeceasedPerson": false,
	})
	if classOff.Code != http.StatusOK {
		t.Fatalf("classify off = %d: %s", classOff.Code, classOff.Body.String())
	}
	classOn := env.doJSON(t, adminTC, http.MethodPost, "/api/evidence/"+evResp.Evidence.ID+"/classification", map[string]any{
		"classification":         "community_archive",
		"containsDeceasedPerson": true,
	})
	if classOn.Code != http.StatusOK {
		t.Fatalf("classify on = %d: %s", classOn.Code, classOn.Body.String())
	}
	var evUpdated struct {
		Evidence Evidence `json:"evidence"`
	}
	_ = json.Unmarshal(classOn.Body.Bytes(), &evUpdated)
	if !evUpdated.Evidence.ContainsDeceasedPerson || evUpdated.Evidence.Classification == nil || *evUpdated.Evidence.Classification != "community_archive" {
		t.Fatalf("unexpected classified evidence: %+v", evUpdated.Evidence)
	}

	// Subject bundle redacts deceased relative names by default, includes custom warning & evidence flag.
	bundleRec := env.doJSON(t, adminTC, http.MethodGet, "/api/applications/"+app.ID+"/subject-bundle?format=json", nil)
	if bundleRec.Code != http.StatusOK {
		t.Fatalf("GET subject-bundle = %d: %s", bundleRec.Code, bundleRec.Body.String())
	}
	var bundle ApplicationSubjectBundle
	_ = json.Unmarshal(bundleRec.Body.Bytes(), &bundle)
	if bundle.Notice.DeceasedWarning != customWarning || bundle.Notice.DeceasedNamesIncluded {
		t.Fatalf("unexpected bundle notice: %+v", bundle.Notice)
	}
	if len(bundle.Evidence) != 1 || !bundle.Evidence[0].ContainsDeceasedPerson {
		t.Fatalf("expected evidence containsDeceasedPerson=true in bundle: %+v", bundle.Evidence)
	}
	if bundle.FamilyLinks == nil || len(*bundle.FamilyLinks) != 2 {
		t.Fatalf("expected 2 family links in bundle, got %+v", bundle.FamilyLinks)
	}
	for _, fl := range *bundle.FamilyLinks {
		if !fl.RelativeNameRedacted || fl.RelativeName != DeceasedRelativeRedactedLabel {
			t.Fatalf("expected redacted deceased relative name in default bundle, got %+v", fl)
		}
	}

	// Explicit includeDeceasedNames=true reveals names while preserving deceased warning.
	bundleUnredacted := env.doJSON(t, adminTC, http.MethodGet, "/api/applications/"+app.ID+"/subject-bundle?format=json&includeDeceasedNames=true", nil)
	if bundleUnredacted.Code != http.StatusOK || !strings.Contains(bundleUnredacted.Body.String(), "Uncle Banjo") {
		t.Fatalf("expected unredacted name when includeDeceasedNames=true, got %d: %s", bundleUnredacted.Code, bundleUnredacted.Body.String())
	}

	// -----------------------------------------------------------------------
	// 3. Sorry Business pause on application blocks evidence-request outbound notify,
	//    audits pause/resume, and resuming restores sending.
	// -----------------------------------------------------------------------
	dueAt := time.Now().UTC().Add(7 * 24 * time.Hour).Format(time.RFC3339)
	evReqRec := env.doJSON(t, adminTC, http.MethodPost, "/api/applications/"+app.ID+"/evidence-requests", map[string]any{
		"description": "Community confirmation letter",
		"dueAt":       dueAt,
	})
	if evReqRec.Code != http.StatusCreated {
		t.Fatalf("POST evidence-requests = %d: %s", evReqRec.Code, evReqRec.Body.String())
	}
	var evReqResp struct {
		EvidenceRequest EvidenceRequest `json:"evidenceRequest"`
	}
	_ = json.Unmarshal(evReqRec.Body.Bytes(), &evReqResp)

	// Pause communications for Sorry Business.
	pauseRec := env.doJSON(t, adminTC, http.MethodPatch, "/api/applications/"+app.ID, map[string]any{
		"operation": "pause_communications",
		"reason":    "sorry_business",
	})
	if pauseRec.Code != http.StatusOK {
		t.Fatalf("pause_communications = %d: %s", pauseRec.Code, pauseRec.Body.String())
	}

	// Outbound evidence-request notify MUST be blocked with 409 CORRESPONDENCE_COMMUNICATIONS_PAUSED.
	notifyBlocked := env.doJSON(t, adminTC, http.MethodPost, "/api/applications/"+app.ID+"/evidence-requests/"+evReqResp.EvidenceRequest.ID+"/notify", map[string]any{
		"channel": "email",
	})
	if notifyBlocked.Code != http.StatusConflict || !strings.Contains(notifyBlocked.Body.String(), "CORRESPONDENCE_COMMUNICATIONS_PAUSED") {
		t.Fatalf("expected 409 CORRESPONDENCE_COMMUNICATIONS_PAUSED on notify, got %d: %s", notifyBlocked.Code, notifyBlocked.Body.String())
	}

	// Resume communications -> notify succeeds!
	resumeRec := env.doJSON(t, adminTC, http.MethodPatch, "/api/applications/"+app.ID, map[string]any{
		"operation": "resume_communications",
	})
	if resumeRec.Code != http.StatusOK {
		t.Fatalf("resume_communications = %d: %s", resumeRec.Code, resumeRec.Body.String())
	}

	notifyOK := env.doJSON(t, adminTC, http.MethodPost, "/api/applications/"+app.ID+"/evidence-requests/"+evReqResp.EvidenceRequest.ID+"/notify", map[string]any{
		"channel": "email",
	})
	if notifyOK.Code != http.StatusOK && notifyOK.Code != http.StatusCreated {
		t.Fatalf("expected notify to succeed after resume, got %d: %s", notifyOK.Code, notifyOK.Body.String())
	}

	// Verify both communications.paused and communications.resumed audit events exist.
	var pauseAudit, resumeAudit int
	_ = env.pool.QueryRow(ctx, `SELECT COUNT(*) FROM audit_events WHERE organisation_id = $1 AND resource_id = $2 AND reason = 'communications.paused'`, env.orgID, app.ID).Scan(&pauseAudit)
	_ = env.pool.QueryRow(ctx, `SELECT COUNT(*) FROM audit_events WHERE organisation_id = $1 AND resource_id = $2 AND reason = 'communications.resumed'`, env.orgID, app.ID).Scan(&resumeAudit)
	if pauseAudit < 1 || resumeAudit < 1 {
		t.Fatalf("expected communications.paused (%d) and communications.resumed (%d) audit rows", pauseAudit, resumeAudit)
	}
}
