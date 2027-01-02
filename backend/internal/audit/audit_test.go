package audit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jusso-dev/BlakPath/backend/internal/config"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
)

func TestCanonicalPayloadAndHashMatchesTypeScript(t *testing.T) {
	orgID := "01900000-0000-7000-8000-000000000001"
	actorID := "01900000-0000-7000-8000-000000000002"
	role := "org-admin"
	ua := "Mozilla/5.0 (X11; Linux x86_64) <test&probe>"
	reason := "case.status_changed"
	ev := HashableAuditEvent{
		ID:             "01900000-0000-7000-8000-000000000099",
		OrganisationID: &orgID,
		Timestamp:      "2026-01-15T03:04:05.006Z",
		ActorUserID:    &actorID,
		ActingRole:     &role,
		Action:         "application.updated",
		ResourceType:   "application",
		Result:         ResultSuccess,
		Reason:         &reason,
		UserAgent:      &ua,
		BeforeMeta:     map[string]any{"status": "draft"},
		AfterMeta:      map[string]any{"status": "submitted", "count": 2},
	}

	got, err := CanonicalEventPayload(nil, ev)
	if err != nil {
		t.Fatalf("CanonicalEventPayload: %v", err)
	}

	// Exact 18 sorted keys, no HTML escaping of '<', '>', '&'.
	want := `{"actingRole":"org-admin","action":"application.updated","actorUserId":"01900000-0000-7000-8000-000000000002","afterMeta":{"count":2,"status":"submitted"},"beforeMeta":{"status":"draft"},"correlationId":null,"id":"01900000-0000-7000-8000-000000000099","ipAddress":null,"organisationId":"01900000-0000-7000-8000-000000000001","prevHash":null,"reason":"case.status_changed","requestId":null,"resourceId":null,"resourceType":"application","result":"success","sessionId":null,"timestamp":"2026-01-15T03:04:05.006Z","userAgent":"Mozilla/5.0 (X11; Linux x86_64) <test&probe>"}`
	if got != want {
		t.Fatalf("canonical payload mismatch:\ngot:  %s\nwant: %s", got, want)
	}

	hash, err := ComputeEventHash(nil, ev)
	if err != nil {
		t.Fatalf("ComputeEventHash: %v", err)
	}
	expectedSum := sha256.Sum256([]byte(want))
	if hash != hex.EncodeToString(expectedSum[:]) {
		t.Fatalf("hash = %s, want %s", hash, hex.EncodeToString(expectedSum[:]))
	}
}

func TestRedactionBreakGlassAndCodedReason(t *testing.T) {
	// All forbidden key fragments are caught case-insensitively.
	for _, k := range []string{
		"passwordHash", "totpSecret", "sessionToken", "applicantName",
		"emailAddress", "phoneNumber", "decisionNote", "fileName",
		"file_name", "raw_answer", "apiKey", "documentContent", "backup_code",
	} {
		if !IsForbiddenAuditKey(k) {
			t.Errorf("expected %q to be forbidden", k)
		}
	}
	if IsForbiddenAuditKey("status") || IsForbiddenAuditKey("applicationId") {
		t.Errorf("safe key falsely marked forbidden")
	}

	longStr := strings.Repeat("x", MaxMetaStringLength+50)
	redacted := RedactMeta(map[string]any{
		"status":        "submitted",
		"applicantName": "Private Person",
		"dropped":       "not-allowlisted",
		"nested": map[string]any{
			"email": "a@b.example",
			"safe":  longStr,
		},
	}, []string{"status", "applicantName", "nested"})

	if redacted["status"] != "submitted" {
		t.Errorf("status = %v", redacted["status"])
	}
	if redacted["applicantName"] != RedactedPlaceholder {
		t.Errorf("applicantName = %v, want %s", redacted["applicantName"], RedactedPlaceholder)
	}
	if _, exists := redacted["dropped"]; exists {
		t.Error("non-allowlisted key survived")
	}
	nested := redacted["nested"].(map[string]any)
	if nested["email"] != RedactedPlaceholder {
		t.Errorf("nested email = %v, want redacted", nested["email"])
	}
	if s := nested["safe"].(string); !strings.HasSuffix(s, "…") {
		t.Errorf("oversized string not truncated")
	}

	stamped := StampBreakGlassMeta(redacted, "bg-123")
	if stamped["breakGlass"] != true || stamped["breakGlassRequestId"] != "bg-123" {
		t.Errorf("break-glass stamp missing: %+v", stamped)
	}

	// Coded reason validation.
	for _, valid := range []string{"audit.viewed", "break_glass.approved:0190-abc_1", "simple"} {
		if !IsCodedAuditReason(valid) {
			t.Errorf("expected %q to be valid reason", valid)
		}
	}
	for _, bad := range []string{"free text with spaces", "123starts_digit", "a..b", "bad:has spaces"} {
		if IsCodedAuditReason(bad) {
			t.Errorf("expected %q to be rejected", bad)
		}
		_, err := AssertCodedAuditReason(&bad)
		if err == nil {
			t.Errorf("AssertCodedAuditReason(%q) should fail", bad)
		}
		if strings.Contains(err.Error(), bad) {
			t.Errorf("error echoed rejected reason text")
		}
	}
}

func TestChainLockKeyDeterminism(t *testing.T) {
	kPlat1 := ChainLockKey(nil)
	kPlat2 := ChainLockKey(nil)
	if kPlat1 != kPlat2 {
		t.Fatal("platform lock key non-deterministic")
	}
	org := "01900000-0000-7000-8000-000000000001"
	kOrg := ChainLockKey(&org)
	if kOrg == kPlat1 {
		t.Fatal("org lock key collided with platform lock key")
	}
}

func TestRecordAuditAndVerifyChainIntegration(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://blakpath:blakpath@localhost:5432/blakpath_test"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	pool, err := db.NewPool(ctx, &config.Config{DatabaseURL: dsn, DatabasePoolMax: 5}, db.RoleWeb)
	if err != nil {
		t.Skipf("Postgres not available at %s: %v", dsn, err)
	}
	defer pool.Close()

	// Ensure audit_events table exists in this test database.
	var exists bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('public.audit_events') IS NOT NULL`).Scan(&exists); err != nil || !exists {
		t.Skipf("audit_events table not present in test database")
	}

	// Use an isolated synthetic org UUID so concurrent tests never collide.
	orgID := db.NewUUIDv7()
	// Check whether audit_events has an FK on organisation_id (schema has refId without FK).
	tc := &db.TenantContext{
		OrganisationID: orgID,
		UserID:         db.NewUUIDv7(),
		MembershipID:   db.NewUUIDv7(),
		Roles:          []string{"org-admin"},
		SessionID:      db.NewUUIDv7(),
		CorrelationID:  db.NewUUIDv7(),
		RequestID:      db.NewUUIDv7(),
		BreakGlassID:   "bg-req-42",
	}
	tctx := db.WithTenantContext(ctx, tc)

	// Concurrently append 6 events to exercise pg_advisory_xact_lock + monotonic clock.
	const n = 6
	var wg sync.WaitGroup
	errs := make(chan error, n)
	recorded := make([]*RecordedAuditEvent, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			reason := "audit.test_event"
			ev, err := RecordAudit(tctx, pool, EventInput{
				Action:       "audit.viewed",
				ResourceType: "audit_log",
				Result:       ResultSuccess,
				Reason:       &reason,
				After: &MetaInput{
					Data:  map[string]any{"seq": idx, "applicantName": "Secret Name"},
					Allow: []string{"seq", "applicantName"},
				},
			})
			if err != nil {
				errs <- err
				return
			}
			recorded[idx] = ev
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent RecordAudit failed: %v", err)
	}

	// Verify the entire synthetic organisation chain.
	res, err := VerifyChain(ctx, pool, &orgID, nil)
	if err != nil {
		t.Fatalf("VerifyChain: %v", err)
	}
	if !res.OK || res.EventCount != n {
		t.Fatalf("VerifyChain = %+v (divergence=%+v), want OK with %d events", res, res.Divergence, n)
	}

	// Also verify resuming from the 3rd event by ID.
	var thirdID string
	if err := pool.QueryRow(ctx,
		`SELECT id FROM audit_events WHERE organisation_id = $1 ORDER BY timestamp ASC, id ASC OFFSET 2 LIMIT 1`,
		orgID,
	).Scan(&thirdID); err != nil {
		t.Fatalf("query third event id: %v", err)
	}
	partial, err := VerifyChain(ctx, pool, &orgID, &thirdID)
	if err != nil {
		t.Fatalf("VerifyChain from thirdID: %v", err)
	}
	if !partial.OK || partial.EventCount != n-2 {
		t.Fatalf("partial VerifyChain = %+v, want OK with %d events", partial, n-2)
	}
}
