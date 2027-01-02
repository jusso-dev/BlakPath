package applications

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
)

type stubImportEnqueuer struct {
	mu      sync.Mutex
	calls   []enqueuedImportCall
	failErr error
}

type enqueuedImportCall struct {
	OrgID         string
	ImportJobID   string
	CorrelationID string
}

func (s *stubImportEnqueuer) EnqueueMalwareScan(context.Context, string, string, string) error {
	return nil
}

func (s *stubImportEnqueuer) EnqueueEmailDelivery(context.Context, string, string, string) error {
	return nil
}

func (s *stubImportEnqueuer) EnqueueApplicationImport(_ context.Context, orgID, importJobID, correlationID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failErr != nil {
		return s.failErr
	}
	s.calls = append(s.calls, enqueuedImportCall{
		OrgID:         orgID,
		ImportJobID:   importJobID,
		CorrelationID: correlationID,
	})
	return nil
}

func TestValidateImportRowHistoricalAndLegacyCertificate(t *testing.T) {
	t.Run("maps all supported historical statuses", func(t *testing.T) {
		cases := []struct {
			input       string
			wantStatus  ApplicationStatus
			wantOutcome string
		}{
			{"draft", StatusDraft, ""},
			{"submitted", StatusSubmitted, ""},
			{"under_review", StatusInReview, ""},
			{"in_review", StatusInReview, ""},
			{"approved", StatusDecided, "confirmed"},
			{"not_approved", StatusDecided, "not_confirmed"},
			{"withdrawn", StatusWithdrawn, ""},
			{"closed", StatusClosed, ""},
		}
		for _, tc := range cases {
			parsed, err := validateImportRow(ImportApplicationRow{
				ApplicantName:    "Yolŋu Elder",
				HistoricalStatus: strPtr(tc.input),
			})
			if err != nil {
				t.Fatalf("status %q unexpected error: %v", tc.input, err)
			}
			if parsed.appStatus != tc.wantStatus || parsed.decisionOutcome != tc.wantOutcome {
				t.Errorf("status %q -> (%s, %s), want (%s, %s)",
					tc.input, parsed.appStatus, parsed.decisionOutcome, tc.wantStatus, tc.wantOutcome)
			}
			if !parsed.isHistorical {
				t.Errorf("status %q should set isHistorical=true", tc.input)
			}
		}
	})

	t.Run("legacy certificate without explicit status implies historical approved", func(t *testing.T) {
		parsed, err := validateImportRow(ImportApplicationRow{
			ApplicantName:           "Aunty Mary",
			LegacyCertificateNumber: strPtr("PRE-2018-0042"),
			LegacyIssuedAt:          strPtr("2018-05-14"),
			LegacyIssuedBy:          strPtr("Local Aboriginal Land Council"),
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if parsed.appStatus != StatusDecided || parsed.decisionOutcome != "confirmed" {
			t.Fatalf("got (%s, %s), want (decided, confirmed)", parsed.appStatus, parsed.decisionOutcome)
		}
		if parsed.legacyIssuedAt == nil || parsed.legacyIssuedAt.Format("2006-01-02") != "2018-05-14" {
			t.Fatalf("unexpected legacyIssuedAt: %v", parsed.legacyIssuedAt)
		}
	})

	t.Run("rejects invalid historical status, bad dates, and conflicting legacy cert status", func(t *testing.T) {
		badRows := []ImportApplicationRow{
			{ApplicantName: "Bad Status", HistoricalStatus: strPtr("auto_approved")},
			{ApplicantName: "Bad Date", LegacyCertificateNumber: strPtr("C-1"), LegacyIssuedAt: strPtr("14/05/2018")},
			{ApplicantName: "Cert On Withdrawn", HistoricalStatus: strPtr("withdrawn"), LegacyCertificateNumber: strPtr("C-2")},
			{ApplicantName: "Cert On Not Approved", HistoricalStatus: strPtr("not_approved"), LegacyCertificateNumber: strPtr("C-3")},
			{ApplicantName: "Control Chars", LegacyCertificateNumber: strPtr("C-4\nInjected")},
			{ApplicantName: "Control Issuer", LegacyIssuedBy: strPtr("Council\tBad")},
		}
		for _, row := range badRows {
			if _, err := validateImportRow(row); err == nil {
				t.Errorf("expected validation failure for %+v", row)
			}
		}
	})
}

func TestIntegrationImportV2HistoricalStatusAndLegacyCertificate(t *testing.T) {
	env := setupIntegration(t)
	intakeTC, _ := env.seedUser(t, "Legacy Importer", permissions.RoleIntakeOfficer)

	rows := []map[string]any{
		{
			"applicantName":           "Historical Confirmed Person",
			"externalReference":       "HIST-001",
			"priority":                "high",
			"historicalStatus":        "approved",
			"legacyCertificateNumber": "OLD-COA-2017-001",
			"legacyIssuedAt":          "2017-07-04",
			"legacyIssuedBy":          "Biripi Local Aboriginal Land Council",
		},
		{
			"applicantName":     "Historical Not Approved Person",
			"externalReference": "HIST-002",
			"historicalStatus":  "not_approved",
			"legacyIssuedAt":    "2018-03-20",
		},
		{
			"applicantName":     "Historical Withdrawn Person",
			"externalReference": "HIST-003",
			"historicalStatus":  "withdrawn",
		},
		{
			"applicantName":     "Historical Under Review Person",
			"externalReference": "HIST-004",
			"historicalStatus":  "under_review",
		},
		{
			"applicantName":     "Historical Submitted Person",
			"externalReference": "HIST-005",
			"historicalStatus":  "submitted",
		},
		{
			"applicantName":           "Duplicate Cert Conflict Person",
			"externalReference":       "HIST-006",
			"historicalStatus":        "approved",
			"legacyCertificateNumber": "OLD-COA-2017-001",
		},
	}

	// 1. Dry-run validates all rows and flags the duplicate legacy certificate number.
	dryRec := env.doJSON(t, intakeTC, http.MethodPost, "/api/imports/applications", map[string]any{
		"dryRun": true,
		"rows":   rows,
	})
	if dryRec.Code != http.StatusCreated {
		t.Fatalf("dryRun status=%d body=%s", dryRec.Code, dryRec.Body.String())
	}
	var dryRes ImportResult
	_ = json.Unmarshal(dryRec.Body.Bytes(), &dryRes)
	if !dryRes.DryRun || dryRes.Total != 6 || dryRes.Created != 0 || len(dryRes.Failures) != 1 || dryRes.Failures[0].Index != 5 {
		t.Fatalf("unexpected dryRun result: %+v", dryRes)
	}

	// 2. Live sync import creates 5 valid records and reports 1 duplicate cert conflict.
	liveRec := env.doJSON(t, intakeTC, http.MethodPost, "/api/imports/applications", map[string]any{
		"dryRun": false,
		"rows":   rows,
	})
	if liveRec.Code != http.StatusCreated {
		t.Fatalf("live import status=%d body=%s", liveRec.Code, liveRec.Body.String())
	}
	var liveRes ImportResult
	_ = json.Unmarshal(liveRec.Body.Bytes(), &liveRes)
	if liveRes.Created != 5 || liveRes.Skipped != 0 || len(liveRes.Failures) != 1 {
		t.Fatalf("unexpected live import result: %+v", liveRes)
	}

	ctx := context.Background()

	// 3. Verify historical approved row has decided status, legacy provenance history note,
	// finalised confirmed decision with sealed legacy rationale, and legacy certificate row.
	var (
		appID      string
		appStatus  string
		rawIntake  []byte
		histAction string
		histNote   *string
	)
	if err := env.pool.QueryRow(ctx,
		`SELECT id, status, intake FROM applications
		 WHERE organisation_id = $1 AND external_reference = 'HIST-001'`,
		env.orgID,
	).Scan(&appID, &appStatus, &rawIntake); err != nil {
		t.Fatalf("query HIST-001 app: %v", err)
	}
	if appStatus != "decided" {
		t.Fatalf("HIST-001 status = %q, want decided", appStatus)
	}
	if err := env.pool.QueryRow(ctx,
		`SELECT action, note FROM application_status_history
		 WHERE organisation_id = $1 AND application_id = $2`,
		env.orgID, appID,
	).Scan(&histAction, &histNote); err != nil {
		t.Fatalf("query status history: %v", err)
	}
	if histAction != "legacy_import" || histNote == nil || *histNote != LegacyProvenanceNote {
		t.Fatalf("unexpected status history: action=%q note=%v", histAction, histNote)
	}

	var (
		decID           string
		decStatus       string
		decOutcome      string
		decFinalisedBy  *string
		sealedRationale *string
	)
	if err := env.pool.QueryRow(ctx,
		`SELECT id, status, final_outcome, finalised_by_user_id, rationale
		 FROM decisions WHERE organisation_id = $1 AND application_id = $2`,
		env.orgID, appID,
	).Scan(&decID, &decStatus, &decOutcome, &decFinalisedBy, &sealedRationale); err != nil {
		t.Fatalf("query legacy decision: %v", err)
	}
	if decStatus != "finalised" || decOutcome != "confirmed" || decFinalisedBy != nil {
		t.Fatalf("unexpected legacy decision: status=%q outcome=%q finalisedBy=%v", decStatus, decOutcome, decFinalisedBy)
	}
	openedRationale, err := env.handler.Crypto.OpenOptionalField(ctx, env.orgID, "decisions", "rationale", decID, sealedRationale)
	if err != nil || openedRationale == nil || !strings.Contains(*openedRationale, LegacyProvenanceNote) {
		t.Fatalf("unexpected legacy decision rationale: %v err=%v", openedRationale, err)
	}

	var (
		certRef      string
		certStatus   string
		payloadVer   string
		signingAlg   *string
		signingKeyID *string
		signedBy     *string
		signedAt     *time.Time
		verifyCode   string
		provRaw      []byte
	)
	if err := env.pool.QueryRow(ctx,
		`SELECT reference, status, payload_version, signing_algorithm, signing_key_id,
		        signed_by_user_id, signed_at, verification_code, legacy_provenance
		 FROM certificates WHERE organisation_id = $1 AND application_id = $2`,
		env.orgID, appID,
	).Scan(&certRef, &certStatus, &payloadVer, &signingAlg, &signingKeyID, &signedBy, &signedAt, &verifyCode, &provRaw); err != nil {
		t.Fatalf("query legacy certificate: %v", err)
	}
	if certRef != "OLD-COA-2017-001" || certStatus != "signed" || payloadVer != LegacyPayloadVersion {
		t.Fatalf("unexpected cert fields: ref=%q status=%q ver=%q", certRef, certStatus, payloadVer)
	}
	if signingAlg == nil || *signingAlg != LegacySigningAlgorithm || signingKeyID == nil || *signingKeyID != LegacySigningKeyID {
		t.Fatalf("unexpected cert signing provenance: alg=%v key=%v", signingAlg, signingKeyID)
	}
	if signedBy != nil || signedAt == nil || signedAt.UTC().Format("2006-01-02") != "2017-07-04" || verifyCode == "" {
		t.Fatalf("unexpected cert signing metadata: signedBy=%v signedAt=%v code=%q", signedBy, signedAt, verifyCode)
	}
	var prov map[string]any
	if err := json.Unmarshal(provRaw, &prov); err != nil {
		t.Fatalf("unmarshal legacy_provenance: %v", err)
	}
	if prov["issuedBeforeBlakPath"] != true || prov["provenance"] != LegacyProvenanceNote || prov["legacyIssuedBy"] != "Biripi Local Aboriginal Land Council" {
		t.Fatalf("unexpected legacy_provenance JSON: %+v", prov)
	}

	// 4. Verify not_approved, withdrawn, under_review, submitted statuses in DB.
	checkStatus := func(extRef, wantStatus string) {
		t.Helper()
		var got string
		if err := env.pool.QueryRow(ctx,
			`SELECT status FROM applications WHERE organisation_id = $1 AND external_reference = $2`,
			env.orgID, extRef,
		).Scan(&got); err != nil {
			t.Fatalf("query %s: %v", extRef, err)
		}
		if got != wantStatus {
			t.Errorf("%s status = %q, want %q", extRef, got, wantStatus)
		}
	}
	checkStatus("HIST-002", "decided")
	checkStatus("HIST-003", "withdrawn")
	checkStatus("HIST-004", "in_review")
	checkStatus("HIST-005", "submitted")
}

func TestIntegrationAsyncImportJobChunkedAndIdempotent(t *testing.T) {
	env := setupIntegration(t)
	stubEnq := &stubImportEnqueuer{}
	env.handler.Enqueuer = stubEnq

	intakeTC, _ := env.seedUser(t, "Bulk Importer", permissions.RoleIntakeOfficer)
	applicantTC, _ := env.seedUser(t, "Applicant Blocked", permissions.RoleApplicant)

	// Applicant-only role refused on all import job endpoints.
	for _, tc := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodPost, "/api/imports/applications/jobs", map[string]any{"rows": []map[string]any{{"applicantName": "Nope"}}}},
		{http.MethodGet, "/api/imports/applications/jobs", nil},
		{http.MethodGet, "/api/imports/applications/jobs/" + db.NewUUIDv7(), nil},
	} {
		rec := env.doJSON(t, applicantTC, tc.method, tc.path, tc.body)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("applicant %s %s = %d, want 403", tc.method, tc.path, rec.Code)
		}
	}

	// Build 125 rows (> 100 triggers auto-async on POST /api/imports/applications),
	// including 2 invalid rows and 1 duplicate externalReference inside the same batch.
	rows := make([]map[string]any, 0, 125)
	for i := 0; i < 122; i++ {
		row := map[string]any{
			"applicantName":     fmt.Sprintf("Council Member %03d", i+1),
			"externalReference": fmt.Sprintf("ASYNC-%04d", i+1),
			"priority":          "normal",
		}
		if i == 0 {
			row["historicalStatus"] = "approved"
			row["legacyCertificateNumber"] = "ASYNC-CERT-001"
			row["legacyIssuedAt"] = "2016-01-15"
			row["legacyIssuedBy"] = "Regional Land Council"
		}
		rows = append(rows, row)
	}
	// Duplicate within batch
	rows = append(rows, map[string]any{
		"applicantName":     "Duplicate Within Batch",
		"externalReference": "ASYNC-0001",
	})
	// Two invalid rows
	rows = append(rows, map[string]any{"applicantName": "   "})
	rows = append(rows, map[string]any{"applicantName": "Bad Hist", "historicalStatus": "bogus"})

	// Dry-run works for >100 rows synchronously without creating anything.
	dryRec := env.doJSON(t, intakeTC, http.MethodPost, "/api/imports/applications", map[string]any{
		"dryRun": true,
		"rows":   rows,
	})
	if dryRec.Code != http.StatusCreated {
		t.Fatalf("dryRun 125 rows status=%d body=%s", dryRec.Code, dryRec.Body.String())
	}
	var dryRes ImportResult
	_ = json.Unmarshal(dryRec.Body.Bytes(), &dryRes)
	if !dryRes.DryRun || dryRes.Total != 125 || dryRes.Created != 0 || dryRes.Skipped != 1 || len(dryRes.Failures) != 2 {
		t.Fatalf("unexpected 125-row dryRun result: %+v", dryRes)
	}

	// Auto-async POST /api/imports/applications returns 202 Accepted with queued job.
	rec := env.doJSON(t, intakeTC, http.MethodPost, "/api/imports/applications", map[string]any{
		"dryRun": false,
		"rows":   rows,
	})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("auto-async status=%d body=%s", rec.Code, rec.Body.String())
	}
	var queued ImportJob
	if err := json.Unmarshal(rec.Body.Bytes(), &queued); err != nil {
		t.Fatalf("unmarshal queued job: %v", err)
	}
	if queued.Status != "queued" || queued.Total != 125 || !queued.Async || queued.ID == "" {
		t.Fatalf("unexpected queued job: %+v", queued)
	}
	if len(stubEnq.calls) != 1 || stubEnq.calls[0].ImportJobID != queued.ID || stubEnq.calls[0].OrgID != env.orgID {
		t.Fatalf("unexpected enqueued calls: %+v", stubEnq.calls)
	}

	// Verify staged payload in Postgres is tenant-encrypted (no plaintext PII at rest).
	ctx := context.Background()
	var rawSealed string
	if err := env.pool.QueryRow(ctx,
		`SELECT sealed_payload FROM import_jobs WHERE organisation_id = $1 AND id = $2`,
		env.orgID, queued.ID,
	).Scan(&rawSealed); err != nil {
		t.Fatalf("read sealed_payload: %v", err)
	}
	if !crypto.IsEnvelopeString(rawSealed) || strings.Contains(rawSealed, "Council Member 001") {
		t.Fatalf("import_jobs.sealed_payload must be encrypted envelope without plaintext PII")
	}

	// Execute background worker processor across 2 chunks (100 + 25).
	if err := ProcessImportJob(ctx, env.pool, env.handler.Crypto, env.orgID, queued.ID, "corr-test-1", nil); err != nil {
		t.Fatalf("ProcessImportJob: %v", err)
	}

	// Inspect job progress via GET /api/imports/applications/jobs/{id}.
	getRec := env.doJSON(t, intakeTC, http.MethodGet, "/api/imports/applications/jobs/"+queued.ID, nil)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET job status=%d body=%s", getRec.Code, getRec.Body.String())
	}
	var done ImportJob
	_ = json.Unmarshal(getRec.Body.Bytes(), &done)
	if done.Status != "completed" || done.Total != 125 || done.Processed != 125 ||
		done.Created != 122 || done.Skipped != 1 || done.Failed != 2 || len(done.Failures) != 2 {
		t.Fatalf("unexpected completed job: %+v", done)
	}

	// Verify sealed_payload was scrubbed to NULL upon completion.
	var afterSealed *string
	if err := env.pool.QueryRow(ctx,
		`SELECT sealed_payload FROM import_jobs WHERE organisation_id = $1 AND id = $2`,
		env.orgID, queued.ID,
	).Scan(&afterSealed); err != nil {
		t.Fatalf("check scrubbed sealed_payload: %v", err)
	}
	if afterSealed != nil {
		t.Fatalf("sealed_payload should be scrubbed to NULL after completion")
	}

	// List jobs via GET /api/imports/applications/jobs.
	listRec := env.doJSON(t, intakeTC, http.MethodGet, "/api/imports/applications/jobs", nil)
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET jobs status=%d body=%s", listRec.Code, listRec.Body.String())
	}
	var listRes ImportJobListResult
	_ = json.Unmarshal(listRec.Body.Bytes(), &listRes)
	if len(listRes.Jobs) < 1 || listRes.Jobs[0].ID != queued.ID {
		t.Fatalf("unexpected jobs list: %+v", listRes)
	}

	// Re-run the exact same valid rows via explicit POST /api/imports/applications/jobs:
	// MUST create zero duplicates (122 skipped, 0 created)!
	rerunRec := env.doJSON(t, intakeTC, http.MethodPost, "/api/imports/applications/jobs", map[string]any{
		"rows": rows[:122],
	})
	if rerunRec.Code != http.StatusAccepted {
		t.Fatalf("rerun job status=%d body=%s", rerunRec.Code, rerunRec.Body.String())
	}
	var rerunQueued ImportJob
	_ = json.Unmarshal(rerunRec.Body.Bytes(), &rerunQueued)
	if err := ProcessImportJob(ctx, env.pool, env.handler.Crypto, env.orgID, rerunQueued.ID, "corr-test-2", nil); err != nil {
		t.Fatalf("ProcessImportJob rerun: %v", err)
	}
	rerunGet := env.doJSON(t, intakeTC, http.MethodGet, "/api/imports/applications/jobs/"+rerunQueued.ID, nil)
	var rerunDone ImportJob
	_ = json.Unmarshal(rerunGet.Body.Bytes(), &rerunDone)
	if rerunDone.Status != "completed" || rerunDone.Created != 0 || rerunDone.Skipped != 122 || rerunDone.Failed != 0 {
		t.Fatalf("re-running identical file must create 0 duplicates, got %+v", rerunDone)
	}
}
