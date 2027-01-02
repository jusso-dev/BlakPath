package governance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/go-chi/chi/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/config"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
)

type fakeS3PrefixAPI struct {
	mu           sync.Mutex
	listPages    []*s3.ListObjectVersionsOutput
	listCall     int
	listPrefixes []string
	deleted      []types.ObjectIdentifier
	deleteErr    error
	deleteErrors []types.Error
}

func (f *fakeS3PrefixAPI) ListObjectVersions(_ context.Context, params *s3.ListObjectVersionsInput, _ ...func(*s3.Options)) (*s3.ListObjectVersionsOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listPrefixes = append(f.listPrefixes, aws.ToString(params.Prefix))
	if f.listCall >= len(f.listPages) {
		return &s3.ListObjectVersionsOutput{}, nil
	}
	out := f.listPages[f.listCall]
	f.listCall++
	return out, nil
}

func (f *fakeS3PrefixAPI) DeleteObjects(_ context.Context, params *s3.DeleteObjectsInput, _ ...func(*s3.Options)) (*s3.DeleteObjectsOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deleteErr != nil {
		return nil, f.deleteErr
	}
	if params.Delete != nil {
		f.deleted = append(f.deleted, params.Delete.Objects...)
	}
	return &s3.DeleteObjectsOutput{Errors: f.deleteErrors}, nil
}

type purgeCall struct {
	Bucket string
	Prefix string
}

type mockOffboardingPurger struct {
	mu         sync.Mutex
	calls      []purgeCall
	countsByBk map[string]int
	errByBk    map[string]error
}

func (m *mockOffboardingPurger) PurgePrefixVersions(_ context.Context, bucket, prefix string) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, purgeCall{Bucket: bucket, Prefix: prefix})
	if m.errByBk != nil {
		if err, ok := m.errByBk[bucket]; ok && err != nil {
			return 0, err
		}
	}
	if m.countsByBk != nil {
		return m.countsByBk[bucket], nil
	}
	return 0, nil
}

func (m *mockOffboardingPurger) snapshotCalls() []purgeCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]purgeCall, len(m.calls))
	copy(out, m.calls)
	return out
}

func TestOffboardingPrefixAndS3PurgerUnit(t *testing.T) {
	orgA := db.NewUUIDv7()
	orgB := db.NewUUIDv7()

	// Prefix validation must reject anything other than "<uuid>/".
	badPrefixes := []string{
		"",
		"/",
		orgA,
		"not-a-uuid/",
		orgA + "/sub/",
		"../" + orgA + "/",
		"/" + orgA + "/",
	}
	for _, p := range badPrefixes {
		if err := validateOffboardingPrefix(p); err == nil {
			t.Errorf("validateOffboardingPrefix(%q) = nil, want error", p)
		}
	}
	if err := validateOffboardingPrefix(orgA + "/"); err != nil {
		t.Fatalf("validateOffboardingPrefix(%q) unexpected error: %v", orgA+"/", err)
	}

	// Paginated ListObjectVersions + DeleteObjects purges versions & delete markers
	// strictly under orgA + "/" and ignores any out-of-prefix key.
	api := &fakeS3PrefixAPI{
		listPages: []*s3.ListObjectVersionsOutput{
			{
				IsTruncated:   aws.Bool(true),
				NextKeyMarker: aws.String(orgA + "/evidence/2.pdf"),
				Versions: []types.ObjectVersion{
					{Key: aws.String(orgA + "/evidence/1.pdf"), VersionId: aws.String("v1")},
					{Key: aws.String(orgB + "/evidence/other.pdf"), VersionId: aws.String("v-other")},
				},
				DeleteMarkers: []types.DeleteMarkerEntry{
					{Key: aws.String(orgA + "/evidence/old.pdf"), VersionId: aws.String("dm1")},
				},
			},
			{
				IsTruncated: aws.Bool(false),
				Versions: []types.ObjectVersion{
					{Key: aws.String(orgA + "/exports/bundle.zip"), VersionId: aws.String("v2")},
				},
			},
			// Second pass returns empty -> done.
			{IsTruncated: aws.Bool(false)},
		},
	}
	purger := newS3PrefixPurgerFromAPI(api)
	deletedCount, err := purger.PurgePrefixVersions(context.Background(), "blakpath-evidence", orgA+"/")
	if err != nil {
		t.Fatalf("PurgePrefixVersions: %v", err)
	}
	if deletedCount != 3 {
		t.Fatalf("deletedCount = %d, want 3", deletedCount)
	}
	if len(api.deleted) != 3 {
		t.Fatalf("len(api.deleted) = %d, want 3", len(api.deleted))
	}
	for _, obj := range api.deleted {
		k := aws.ToString(obj.Key)
		if !strings.HasPrefix(k, orgA+"/") {
			t.Fatalf("deleted key outside tenant prefix: %q", k)
		}
		if strings.HasPrefix(k, orgB+"/") {
			t.Fatalf("touched Org B key: %q", k)
		}
	}

	// Partial DeleteObjects errors fail closed.
	errAPI := &fakeS3PrefixAPI{
		listPages: []*s3.ListObjectVersionsOutput{
			{
				Versions: []types.ObjectVersion{
					{Key: aws.String(orgA + "/evidence/locked.pdf"), VersionId: aws.String("v9")},
				},
			},
		},
		deleteErrors: []types.Error{{Key: aws.String(orgA + "/evidence/locked.pdf"), Code: aws.String("AccessDenied")}},
	}
	if _, err := newS3PrefixPurgerFromAPI(errAPI).PurgePrefixVersions(context.Background(), "blakpath-evidence", orgA+"/"); err == nil || !strings.Contains(err.Error(), "AccessDenied") {
		t.Fatalf("expected AccessDenied error, got %v", err)
	}

	// Empty bucket or invalid prefix fails before touching S3.
	emptyAPI := &fakeS3PrefixAPI{}
	if _, err := newS3PrefixPurgerFromAPI(emptyAPI).PurgePrefixVersions(context.Background(), "", orgA+"/"); err == nil {
		t.Fatal("expected error for empty bucket")
	}
	if _, err := newS3PrefixPurgerFromAPI(emptyAPI).PurgePrefixVersions(context.Background(), "blakpath-evidence", ""); err == nil {
		t.Fatal("expected error for empty prefix")
	}
	if len(emptyAPI.listPrefixes) != 0 {
		t.Fatalf("expected 0 S3 calls on invalid args, got %d", len(emptyAPI.listPrefixes))
	}
}

func TestTenantOffboardingGuardsAndIsolation(t *testing.T) {
	pool := openGovernanceTestPool(t)
	ctx := context.Background()

	orgA := db.NewUUIDv7()
	orgB := db.NewUUIDv7()
	opUserID := db.NewUUIDv7()
	subjectUserID := db.NewUUIDv7()

	insertOrg := func(id, name, status string) {
		t.Helper()
		slug := "offboard-test-" + id[len(id)-8:]
		if _, err := pool.Exec(ctx, `
			INSERT INTO organisations (id, legal_name, slug, status)
			VALUES ($1, $2, $3, $4)
		`, id, name, slug, status); err != nil {
			t.Fatalf("insert org %s: %v", name, err)
		}
	}
	insertOrg(orgA, "Offboard Org A", "active")
	insertOrg(orgB, "Retained Org B", "active")

	insertUser := func(uid, name string, isOp bool) {
		t.Helper()
		email := "offboard-" + uid[len(uid)-8:] + "@example.test"
		if _, err := pool.Exec(ctx, `
			INSERT INTO users (id, name, email, email_verified, is_platform_operator)
			VALUES ($1, $2, $3, true, $4)
		`, uid, name, email, isOp); err != nil {
			t.Fatalf("insert user %s: %v", name, err)
		}
	}
	insertUser(opUserID, "Offboard Operator", true)
	insertUser(subjectUserID, "Consent Subject Person", false)

	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM destruction_certificates WHERE organisation_id IN ($1, $2)`, orgA, orgB)
		_, _ = pool.Exec(bg, `DELETE FROM organisations WHERE id IN ($1, $2)`, orgA, orgB)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id IN ($1, $2)`, opUserID, subjectUserID)
	})

	// Seed operational rows in both Org A and Org B.
	const (
		piiClientNameA = "Aunty Kirra SecretName"
		piiClientMailA = "kirra.secret@community.example"
		piiAppNameA    = "Jarrah Confidential Applicant"
	)

	seedOrgData := func(orgID, clientName, clientEmail, appName string) (appID string) {
		t.Helper()
		scope := db.ScopeFor(pool, orgID)
		tx, err := scope.Begin(ctx)
		if err != nil {
			t.Fatalf("begin seed tx for %s: %v", orgID, err)
		}
		defer func() { _ = tx.Rollback(ctx) }()

		clientID := db.NewUUIDv7()
		if _, err := tx.Exec(ctx, `
			INSERT INTO clients (id, organisation_id, display_name, contact_email, contact_phone)
			VALUES ($1, $2, $3, $4, '+61400000001')
		`, clientID, orgID, clientName, clientEmail); err != nil {
			t.Fatalf("insert client: %v", err)
		}

		appID = db.NewUUIDv7()
		if _, err := tx.Exec(ctx, `
			INSERT INTO applications (id, organisation_id, reference, applicant_name, client_id, status)
			VALUES ($1, $2, $3, $4, $5, 'submitted')
		`, appID, orgID, "REF-"+appID[len(appID)-6:], appName, clientID); err != nil {
			t.Fatalf("insert application: %v", err)
		}

		meetingID := db.NewUUIDv7()
		if _, err := tx.Exec(ctx, `
			INSERT INTO meetings (id, organisation_id, title, scheduled_start, status)
			VALUES ($1, $2, 'Monthly Determination Meeting', now(), 'scheduled')
		`, meetingID, orgID); err != nil {
			t.Fatalf("insert meeting: %v", err)
		}

		whID := db.NewUUIDv7()
		if _, err := tx.Exec(ctx, `
			INSERT INTO webhook_endpoints (id, organisation_id, url, secret, events, active)
			VALUES ($1, $2, 'https://hooks.example.test/events', '{"v":1,"alg":"aes-256-gcm","ct":"dummy"}', '["application.submitted"]'::jsonb, true)
		`, whID, orgID); err != nil {
			t.Fatalf("insert webhook_endpoint: %v", err)
		}

		keyID := db.NewUUIDv7()
		if _, err := tx.Exec(ctx, `
			INSERT INTO api_keys (id, organisation_id, name, key_hash, prefix, scopes)
			VALUES ($1, $2, 'Integration Key', $3, 'bp_live_', '["applications:read"]'::jsonb)
		`, keyID, orgID, "hash-"+keyID); err != nil {
			t.Fatalf("insert api_key: %v", err)
		}

		taskID := db.NewUUIDv7()
		if _, err := tx.Exec(ctx, `
			INSERT INTO tasks (id, organisation_id, title, application_id, status, priority, position)
			VALUES ($1, $2, 'Follow up evidence', $3, 'todo', 'normal', 1.0)
		`, taskID, orgID, appID); err != nil {
			t.Fatalf("insert task: %v", err)
		}

		// Tenant audit event (must be preserved append-only).
		oid := orgID
		aid := appID
		if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
			OrganisationID: &oid,
			Action:         "application.created",
			ResourceType:   "application",
			ResourceID:     &aid,
			Result:         audit.ResultSuccess,
		}); err != nil {
			t.Fatalf("record tenant audit event: %v", err)
		}

		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit seed tx: %v", err)
		}
		return appID
	}

	appA := seedOrgData(orgA, piiClientNameA, piiClientMailA, piiAppNameA)
	_ = seedOrgData(orgB, "Retained Client B", "retained@orgb.example", "Retained Applicant B")

	// Provision CMK custody row and append-only user consent record for Org A.
	const orgAKMSARN = "arn:aws:kms:ap-southeast-2:123456789012:key/11111111-2222-3333-4444-555555555555"
	if err := func() error {
		tx, err := db.ScopeFor(pool, orgA).Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `
			INSERT INTO organisation_keys (id, organisation_id, custody_mode, kms_key_arn, key_version, status, validation_status)
			VALUES ($1, $2, 'blakpath_managed', $3, 3, 'active', 'passed')
		`, db.NewUUIDv7(), orgA, orgAKMSARN); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO consent_records (id, organisation_id, subject_user_id, purpose, method, status)
			VALUES ($1, $2, $3, 'application-processing', 'staff_recorded', 'granted')
		`, db.NewUUIDv7(), orgA, subjectUserID); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}(); err != nil {
		t.Fatalf("seed orgA key & consent: %v", err)
	}

	countRows := func(orgID, table string) int64 {
		t.Helper()
		var n int64
		if err := db.ScopeFor(pool, orgID).QueryRow(ctx, `SELECT COUNT(*) FROM `+table+` WHERE organisation_id = $1`, orgID).Scan(&n); err != nil {
			t.Fatalf("count %s for %s: %v", table, orgID, err)
		}
		return n
	}

	assertOrgAIntact := func(label string) {
		t.Helper()
		for _, tbl := range []string{"applications", "clients", "meetings", "webhook_endpoints", "api_keys", "tasks"} {
			if got := countRows(orgA, tbl); got != 1 {
				t.Fatalf("%s: orgA %s count = %d, want 1", label, tbl, got)
			}
		}
	}

	// --- 1. Active org MUST be rejected with 409 ORG_NOT_CLOSED ---
	purger := &mockOffboardingPurger{
		countsByBk: map[string]int{
			"blakpath-evidence":   5,
			"blakpath-quarantine": 2,
		},
	}
	_, err := ExecuteTenantOffboarding(ctx, pool, purger, "blakpath-evidence", "blakpath-quarantine", orgA, opUserID, "Council offboarding complete")
	appErr, ok := db.AsAppError(err)
	if !ok || appErr.HTTPStatus != 409 || appErr.Code != "ORG_NOT_CLOSED" {
		t.Fatalf("active org error = %v, want 409 ORG_NOT_CLOSED", err)
	}
	if len(purger.snapshotCalls()) != 0 {
		t.Fatalf("active org must not call S3 purger, got %d calls", len(purger.snapshotCalls()))
	}
	assertOrgAIntact("after active rejection")

	// --- 1b. Suspended org MUST also be rejected with 409 ORG_NOT_CLOSED ---
	if _, err := pool.Exec(ctx, `UPDATE organisations SET status = 'suspended' WHERE id = $1`, orgA); err != nil {
		t.Fatalf("suspend orgA: %v", err)
	}
	_, err = ExecuteTenantOffboarding(ctx, pool, purger, "blakpath-evidence", "blakpath-quarantine", orgA, opUserID, "Council offboarding complete")
	appErr, ok = db.AsAppError(err)
	if !ok || appErr.HTTPStatus != 409 || appErr.Code != "ORG_NOT_CLOSED" {
		t.Fatalf("suspended org error = %v, want 409 ORG_NOT_CLOSED", err)
	}
	if len(purger.snapshotCalls()) != 0 {
		t.Fatalf("suspended org must not call S3 purger, got %d calls", len(purger.snapshotCalls()))
	}
	assertOrgAIntact("after suspended rejection")

	// --- 2. Closed org with active legal hold MUST be rejected with 409 OFFBOARDING_BLOCKED_LEGAL_HOLD ---
	if _, err := pool.Exec(ctx, `UPDATE organisations SET status = 'closed' WHERE id = $1`, orgA); err != nil {
		t.Fatalf("close orgA: %v", err)
	}
	holdID := db.NewUUIDv7()
	if _, err := db.ScopeFor(pool, orgA).Exec(ctx, `
		INSERT INTO legal_holds (id, organisation_id, resource_type, resource_id, reason, placed_by_user_id)
		VALUES ($1, $2, 'application', $3, 'Pending tribunal inquiry', $4)
	`, holdID, orgA, appA, opUserID); err != nil {
		t.Fatalf("insert legal hold: %v", err)
	}

	_, err = ExecuteTenantOffboarding(ctx, pool, purger, "blakpath-evidence", "blakpath-quarantine", orgA, opUserID, "Council offboarding complete")
	appErr, ok = db.AsAppError(err)
	if !ok || appErr.HTTPStatus != 409 || appErr.Code != "OFFBOARDING_BLOCKED_LEGAL_HOLD" {
		t.Fatalf("legal hold error = %v, want 409 OFFBOARDING_BLOCKED_LEGAL_HOLD", err)
	}
	if len(purger.snapshotCalls()) != 0 {
		t.Fatalf("legal-held org must not call S3 purger, got %d calls", len(purger.snapshotCalls()))
	}
	assertOrgAIntact("after legal hold rejection")

	// --- 2b. Validation errors & S3 fail-fast before DB mutation ---
	if _, err := ExecuteTenantOffboarding(ctx, pool, purger, "blakpath-evidence", "blakpath-quarantine", orgA, opUserID, "no"); err == nil {
		t.Fatal("short reason must fail validation")
	}
	if _, err := ExecuteTenantOffboarding(ctx, pool, purger, "blakpath-evidence", "blakpath-quarantine", "not-a-uuid", opUserID, "Valid reason text"); err == nil {
		t.Fatal("invalid orgID must fail validation")
	}

	// Release legal hold so only S3 error blocks next attempt.
	if _, err := db.ScopeFor(pool, orgA).Exec(ctx, `
		UPDATE legal_holds SET released_at = now(), released_by_user_id = $1 WHERE id = $2
	`, opUserID, holdID); err != nil {
		t.Fatalf("release legal hold: %v", err)
	}

	failingPurger := &mockOffboardingPurger{
		errByBk: map[string]error{"blakpath-evidence": errors.New("s3 simulated outage")},
	}
	if _, err := ExecuteTenantOffboarding(ctx, pool, failingPurger, "blakpath-evidence", "blakpath-quarantine", orgA, opUserID, "Council offboarding complete"); err == nil {
		t.Fatal("expected S3 failure to abort offboarding")
	}
	assertOrgAIntact("after S3 fail-fast")

	// Capture Org A's audit count before offboarding so we prove preservation.
	auditCountBefore := countRows(orgA, "audit_events")
	if auditCountBefore < 1 {
		t.Fatalf("expected >= 1 audit event for orgA before offboarding, got %d", auditCountBefore)
	}

	// --- 3. Closed org with zero active legal holds succeeds ---
	res, err := ExecuteTenantOffboarding(ctx, pool, purger, "blakpath-evidence", "blakpath-quarantine", orgA, opUserID, "Signed offboarding deed #2026-042")
	if err != nil {
		t.Fatalf("ExecuteTenantOffboarding: %v", err)
	}

	// Verify S3 purger received ONLY orgA + "/" on evidence & quarantine buckets (Org B never touched).
	calls := purger.snapshotCalls()
	if len(calls) != 2 {
		t.Fatalf("expected 2 S3 purge calls, got %d: %+v", len(calls), calls)
	}
	wantPrefix := orgA + "/"
	if calls[0].Bucket != "blakpath-evidence" || calls[0].Prefix != wantPrefix ||
		calls[1].Bucket != "blakpath-quarantine" || calls[1].Prefix != wantPrefix {
		t.Fatalf("unexpected S3 purge calls: %+v", calls)
	}
	for _, c := range calls {
		if strings.Contains(c.Prefix, orgB) {
			t.Fatalf("S3 purger must never touch Org B prefix: %+v", c)
		}
	}

	// Verify OffboardingResult metadata.
	if res.OrganisationID != orgA {
		t.Errorf("OrganisationID = %s, want %s", res.OrganisationID, orgA)
	}
	if !db.IsUUID(res.DestructionCertificateID) {
		t.Errorf("DestructionCertificateID = %q, want valid UUID", res.DestructionCertificateID)
	}
	if res.PurgedS3EvidenceObjects != 5 || res.PurgedS3QuarantineObjects != 2 {
		t.Errorf("S3 counts = (%d, %d), want (5, 2)", res.PurgedS3EvidenceObjects, res.PurgedS3QuarantineObjects)
	}
	if res.KMSKeyARN != orgAKMSARN || res.KeyVersion != 3 {
		t.Errorf("KMS = (%q, %d), want (%q, 3)", res.KMSKeyARN, res.KeyVersion, orgAKMSARN)
	}
	if res.PreservedAuditEvents != auditCountBefore {
		t.Errorf("PreservedAuditEvents = %d, want %d", res.PreservedAuditEvents, auditCountBefore)
	}
	if res.PreservedConsentRecords != 1 {
		t.Errorf("PreservedConsentRecords = %d, want 1", res.PreservedConsentRecords)
	}
	if res.CompletedAt.IsZero() {
		t.Error("CompletedAt must be set")
	}

	// Verify Org A operational tables are purged to 0.
	for _, tbl := range []string{"applications", "clients", "meetings", "webhook_endpoints", "api_keys", "tasks", "legal_holds"} {
		if got := countRows(orgA, tbl); got != 0 {
			t.Errorf("orgA %s remaining = %d, want 0", tbl, got)
		}
		if res.PurgedTableCounts[tbl] != 1 {
			t.Errorf("PurgedTableCounts[%s] = %d, want 1", tbl, res.PurgedTableCounts[tbl])
		}
	}

	// Verify Org B operational tables remain 100% intact.
	for _, tbl := range []string{"applications", "clients", "meetings", "webhook_endpoints", "api_keys", "tasks"} {
		if got := countRows(orgB, tbl); got != 1 {
			t.Errorf("orgB %s count = %d, want 1 (cross-tenant bleed!)", tbl, got)
		}
	}

	// Verify Org A's append-only audit_events and consent_records are preserved.
	if got := countRows(orgA, "audit_events"); got != auditCountBefore {
		t.Errorf("orgA audit_events = %d, want %d (must be preserved)", got, auditCountBefore)
	}
	if got := countRows(orgA, "consent_records"); got != 1 {
		t.Errorf("orgA consent_records = %d, want 1 (must be preserved)", got)
	}

	// Verify destruction_certificates row exists with ZERO PII.
	var (
		certKMSARN string
		certKeyVer int
		certRaw    string
	)
	if err := db.ScopeFor(pool, orgA).QueryRow(ctx, `
		SELECT kms_key_arn, key_version, certificate::text
		FROM destruction_certificates
		WHERE id = $1 AND organisation_id = $2
	`, res.DestructionCertificateID, orgA).Scan(&certKMSARN, &certKeyVer, &certRaw); err != nil {
		t.Fatalf("load destruction_certificates row: %v", err)
	}
	if certKMSARN != orgAKMSARN || certKeyVer != 3 {
		t.Errorf("destruction_certificates key = (%q, %d), want (%q, 3)", certKMSARN, certKeyVer, orgAKMSARN)
	}
	for _, pii := range []string{piiClientNameA, piiClientMailA, piiAppNameA, "+61400000001"} {
		if strings.Contains(certRaw, pii) {
			t.Errorf("destruction certificate leaked PII %q: %s", pii, certRaw)
		}
	}
	var certDoc map[string]any
	if err := json.Unmarshal([]byte(certRaw), &certDoc); err != nil {
		t.Fatalf("unmarshal destruction certificate JSON: %v", err)
	}
	if certDoc["reason"] != "Signed offboarding deed #2026-042" {
		t.Errorf("certificate reason = %v", certDoc["reason"])
	}

	// Verify platform-chain `organisation.offboarded` audit event (organisation_id IS NULL).
	var (
		auditID      string
		auditOrgID   *string
		auditActorID *string
		auditAfter   string
	)
	if err := pool.QueryRow(ctx, `
		SELECT id, organisation_id, actor_user_id, after_meta::text
		FROM audit_events
		WHERE action = 'organisation.offboarded'
		  AND resource_type = 'organisation'
		  AND resource_id = $1
		ORDER BY timestamp DESC
		LIMIT 1
	`, orgA).Scan(&auditID, &auditOrgID, &auditActorID, &auditAfter); err != nil {
		t.Fatalf("load platform organisation.offboarded audit event: %v", err)
	}
	if auditOrgID != nil {
		t.Errorf("platform audit event organisation_id = %v, want nil", *auditOrgID)
	}
	if auditActorID == nil || *auditActorID != opUserID {
		t.Errorf("platform audit event actor_user_id = %v, want %s", auditActorID, opUserID)
	}
	if !strings.Contains(auditAfter, res.DestructionCertificateID) {
		t.Errorf("platform audit event after_meta missing destructionCertificateId: %s", auditAfter)
	}
	for _, pii := range []string{piiClientNameA, piiClientMailA, piiAppNameA} {
		if strings.Contains(auditAfter, pii) {
			t.Errorf("platform audit event leaked PII %q: %s", pii, auditAfter)
		}
	}
}

func TestTenantOffboardingHTTPAuthorizationAndEndpoint(t *testing.T) {
	pool := openGovernanceTestPool(t)
	ctx := context.Background()
	cfg := &config.Config{
		NodeEnv:            "test",
		AppURL:             "http://localhost:3000",
		BetterAuthSecret:   "0123456789abcdef0123456789abcdef",
		S3BucketEvidence:   "test-evidence-bucket",
		S3BucketQuarantine: "test-quarantine-bucket",
	}

	orgID := db.NewUUIDv7()
	slug := "offboard-http-" + orgID[len(orgID)-8:]
	if _, err := pool.Exec(ctx, `
		INSERT INTO organisations (id, legal_name, slug, status)
		VALUES ($1, 'HTTP Offboard Org', $2, 'active')
	`, orgID, slug); err != nil {
		t.Fatalf("insert org: %v", err)
	}

	var cleanupUsers []string
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM destruction_certificates WHERE organisation_id = $1`, orgID)
		_, _ = pool.Exec(bg, `DELETE FROM organisations WHERE id = $1`, orgID)
		for _, uid := range cleanupUsers {
			_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = $1`, uid)
		}
	})

	createSessionUser := func(name string, isOp bool, authAt time.Time) string {
		t.Helper()
		uid := db.NewUUIDv7()
		email := "offhttp-" + uid[len(uid)-8:] + "@example.test"
		if _, err := pool.Exec(ctx, `
			INSERT INTO users (id, name, email, email_verified, is_platform_operator)
			VALUES ($1, $2, $3, true, $4)
		`, uid, name, email, isOp); err != nil {
			t.Fatalf("insert user: %v", err)
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO passkeys (id, user_id, credential_id, public_key, counter)
			VALUES ($1, $2, $3, 'pk', 0)
		`, db.NewUUIDv7(), uid, "cred-"+uid); err != nil {
			t.Fatalf("insert passkey: %v", err)
		}
		sid := db.NewUUIDv7()
		tok := "offhttp-sess-" + sid
		if _, err := pool.Exec(ctx, `
			INSERT INTO sessions (id, token, user_id, expires_at, last_authenticated_at)
			VALUES ($1, $2, $3, now() + interval '1 hour', $4)
		`, sid, tok, uid, authAt); err != nil {
			t.Fatalf("insert session: %v", err)
		}
		cleanupUsers = append(cleanupUsers, uid)
		return middleware.SignSessionToken(tok, cfg.BetterAuthSecret)
	}

	nonOpCookie := createSessionUser("Non Operator", false, time.Now().UTC())
	staleOpCookie := createSessionUser("Stale Operator", true, time.Now().UTC().Add(-20*time.Minute))
	freshOpCookie := createSessionUser("Fresh Operator", true, time.Now().UTC())

	purger := &mockOffboardingPurger{
		countsByBk: map[string]int{
			"test-evidence-bucket":   3,
			"test-quarantine-bucket": 1,
		},
	}
	auth := middleware.NewAuthenticator(pool, cfg)
	h := NewHandler(Options{
		Pool:              pool,
		Config:            cfg,
		Auth:              auth,
		OffboardingPurger: purger,
	})
	router := chi.NewRouter()
	router.Use(middleware.RequestID)
	h.RegisterRoutes(router)

	doOffboard := func(cookieVal, targetOrgID string, body any) *httptest.ResponseRecorder {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/admin/organisations/"+targetOrgID+"/offboard", &buf)
		req.Header.Set("Content-Type", "application/json")
		if cookieVal != "" {
			req.AddCookie(&http.Cookie{Name: middleware.SessionCookieName(cfg), Value: cookieVal})
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	payload := map[string]any{"reason": "Offboarding completed under deed #2026-99"}

	// Unauthenticated -> 401.
	if rec := doOffboard("", orgID, payload); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated POST offboard = %d, want 401: %s", rec.Code, rec.Body.String())
	}

	// Non-operator -> 403.
	if rec := doOffboard(nonOpCookie, orgID, payload); rec.Code != http.StatusForbidden {
		t.Fatalf("non-operator POST offboard = %d, want 403: %s", rec.Code, rec.Body.String())
	}

	// Operator with stale session (outside Destructive step-up window) -> 401 STEP_UP_REQUIRED.
	if rec := doOffboard(staleOpCookie, orgID, payload); rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "STEP_UP_REQUIRED") {
		t.Fatalf("stale operator POST offboard = %d, want 401 STEP_UP_REQUIRED: %s", rec.Code, rec.Body.String())
	}

	// Fresh operator on active org -> 409 ORG_NOT_CLOSED.
	if rec := doOffboard(freshOpCookie, orgID, payload); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "ORG_NOT_CLOSED") {
		t.Fatalf("active org POST offboard = %d, want 409 ORG_NOT_CLOSED: %s", rec.Code, rec.Body.String())
	}

	// Seed a client-linked consent_records row AND an unpinned client to verify
	// consent-pinned client scrubbing works cleanly without triggering 42501.
	pinnedClientID := db.NewUUIDv7()
	unpinnedClientID := db.NewUUIDv7()
	if err := func() error {
		tx, err := db.ScopeFor(pool, orgID).Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `
			INSERT INTO clients (id, organisation_id, display_name, contact_email, contact_phone, notes)
			VALUES ($1, $2, 'Pinned Consent Client', 'pinned@example.test', '+61411111111', 'Sensitive note')
		`, pinnedClientID, orgID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO clients (id, organisation_id, display_name, contact_email)
			VALUES ($1, $2, 'Unpinned Client', 'unpinned@example.test')
		`, unpinnedClientID, orgID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO consent_records (id, organisation_id, client_id, purpose, method, status)
			VALUES ($1, $2, $3, 'evidence-handling', 'staff_recorded', 'granted')
		`, db.NewUUIDv7(), orgID, pinnedClientID); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}(); err != nil {
		t.Fatalf("seed consent-pinned client: %v", err)
	}

	// Close org and execute via HTTP endpoint (org has no organisation_keys -> fallback "none"/0).
	if _, err := pool.Exec(ctx, `UPDATE organisations SET status = 'closed' WHERE id = $1`, orgID); err != nil {
		t.Fatalf("close org: %v", err)
	}
	rec := doOffboard(freshOpCookie, orgID, payload)
	if rec.Code != http.StatusOK {
		t.Fatalf("closed org POST offboard = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	var resp OffboardingResult
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode offboarding response: %v", err)
	}
	if resp.OrganisationID != orgID || resp.KMSKeyARN != "none" || resp.KeyVersion != 0 {
		t.Errorf("unexpected key fallback / orgID: %+v", resp)
	}
	if resp.PurgedS3EvidenceObjects != 3 || resp.PurgedS3QuarantineObjects != 1 {
		t.Errorf("unexpected S3 counts: %+v", resp)
	}
	if resp.PreservedConsentRecords != 1 {
		t.Errorf("PreservedConsentRecords = %d, want 1", resp.PreservedConsentRecords)
	}
	if resp.PurgedTableCounts["clients"] != 1 {
		t.Errorf("unpinned client purged count = %d, want 1", resp.PurgedTableCounts["clients"])
	}

	// Verify pinned client had all PII scrubbed while preserving the FK for consent_records.
	var displayName string
	var contactEmail, contactPhone, notes *string
	if err := db.ScopeFor(pool, orgID).QueryRow(ctx, `
		SELECT display_name, contact_email, contact_phone, notes
		FROM clients WHERE id = $1 AND organisation_id = $2
	`, pinnedClientID, orgID).Scan(&displayName, &contactEmail, &contactPhone, &notes); err != nil {
		t.Fatalf("read scrubbed pinned client: %v", err)
	}
	if displayName != "[offboarded]" || contactEmail != nil || contactPhone != nil || notes != nil {
		t.Errorf("pinned client not scrubbed cleanly: name=%q email=%v phone=%v notes=%v", displayName, contactEmail, contactPhone, notes)
	}
}
