package integrations

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jusso-dev/BlakPath/backend/internal/config"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
)

func openIntegrationsTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://blakpath:blakpath@127.0.0.1:5432/blakpath"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pool, err := db.NewPool(ctx, &config.Config{DatabaseURL: dsn, DatabasePoolMax: 5}, db.RoleWeb)
	if err != nil {
		t.Skipf("Postgres not available: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestV1QueryParsersValidationUnit(t *testing.T) {
	appID := db.NewUUIDv7()
	validCursor := encodeAppCursor(time.Now().UTC(), db.NewUUIDv7())

	// Decisions query parser
	reqOK := httptest.NewRequest(http.MethodGet, "/api/v1/decisions?applicationId="+appID+"&status=finalised&limit=25&offset=10&cursor="+validCursor, nil)
	dq, err := ParseListDecisionsQuery(reqOK)
	if err != nil {
		t.Fatalf("ParseListDecisionsQuery valid error: %v", err)
	}
	if dq.ApplicationID != appID || dq.Status != "finalised" || dq.Limit != 25 || dq.Offset != 10 || dq.Cursor != validCursor {
		t.Fatalf("unexpected parsed decisions query: %+v", dq)
	}

	for _, rawURL := range []string{
		"/api/v1/decisions?applicationId=not-a-uuid",
		"/api/v1/decisions?status=auto_approved",
		"/api/v1/decisions?limit=0",
		"/api/v1/decisions?limit=101",
		"/api/v1/decisions?offset=-1",
		"/api/v1/decisions?offset=10001",
		"/api/v1/decisions?cursor=not-valid-cursor",
	} {
		if _, err := ParseListDecisionsQuery(httptest.NewRequest(http.MethodGet, rawURL, nil)); err == nil {
			t.Errorf("ParseListDecisionsQuery(%s) expected validation error", rawURL)
		}
	}

	// Meetings query parser
	reqMeetOK := httptest.NewRequest(http.MethodGet, "/api/v1/meetings?status=scheduled&limit=10&offset=5&cursor="+validCursor, nil)
	mq, err := ParseListMeetingsQuery(reqMeetOK)
	if err != nil {
		t.Fatalf("ParseListMeetingsQuery valid error: %v", err)
	}
	if mq.Status != "scheduled" || mq.Limit != 10 || mq.Offset != 5 || mq.Cursor != validCursor {
		t.Fatalf("unexpected parsed meetings query: %+v", mq)
	}

	for _, rawURL := range []string{
		"/api/v1/meetings?status=secret_session",
		"/api/v1/meetings?limit=0",
		"/api/v1/meetings?limit=200",
		"/api/v1/meetings?offset=-5",
		"/api/v1/meetings?cursor=bad",
	} {
		if _, err := ParseListMeetingsQuery(httptest.NewRequest(http.MethodGet, rawURL, nil)); err == nil {
			t.Errorf("ParseListMeetingsQuery(%s) expected validation error", rawURL)
		}
	}

	// Bad query params must return 400 BEFORE API key auth even when Authorization header is absent.
	h := NewHandler(Deps{Config: testConfig()})
	r := newTestRouter(h)
	for _, target := range []string{
		"/api/v1/decisions?status=invalid",
		"/api/v1/meetings?limit=999",
	} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("GET %s without auth = %d, want 400", target, rec.Code)
		}
	}
}

func TestV1ScopeChecksAndConfidentialityShapeUnit(t *testing.T) {
	mkTC := func(perms ...permissions.Permission) *db.TenantContext {
		pm := make(map[string]bool, len(perms))
		for _, p := range perms {
			pm[string(p)] = true
		}
		return &db.TenantContext{
			OrganisationID: db.NewUUIDv7(),
			UserID:         db.NewUUIDv7(),
			Permissions:    pm,
		}
	}

	// Decisions scope checks
	if canReadV1Decisions(nil) || canReadV1Decisions(mkTC(permissions.PermMeetingPackAccess, permissions.PermReportView, permissions.PermMCPRead)) {
		t.Fatal("non-decision scopes must NOT authorise /api/v1/decisions")
	}
	for _, p := range []permissions.Permission{
		permissions.PermApplicationReadAny,
		permissions.PermDecisionPropose,
		permissions.PermDecisionVote,
		permissions.PermDecisionFinalise,
	} {
		if !canReadV1Decisions(mkTC(p)) {
			t.Errorf("permission %s should authorise /api/v1/decisions", p)
		}
	}

	// Meetings scope checks
	if canReadV1Meetings(nil) || canReadV1Meetings(mkTC(permissions.PermApplicationReadAny, permissions.PermReportView)) {
		t.Fatal("non-meeting scopes must NOT authorise /api/v1/meetings")
	}
	for _, p := range []permissions.Permission{
		permissions.PermMeetingPackAccess,
		permissions.PermMeetingCreate,
		permissions.PermMeetingAgendaManage,
	} {
		if !canReadV1Meetings(mkTC(p)) {
			t.Errorf("permission %s should authorise /api/v1/meetings", p)
		}
	}

	// Statistics scope checks
	if canReadV1Statistics(nil) || canReadV1Statistics(mkTC(permissions.PermMeetingPackAccess, permissions.PermDecisionVote)) {
		t.Fatal("non-report/non-application scopes must NOT authorise /api/v1/statistics")
	}
	for _, p := range []permissions.Permission{
		permissions.PermReportView,
		permissions.PermApplicationReadAny,
	} {
		if !canReadV1Statistics(mkTC(p)) {
			t.Errorf("permission %s should authorise /api/v1/statistics", p)
		}
	}

	// Direct helper calls refuse insufficient scopes with 403 even without pool.
	h := NewHandler(Deps{Config: testConfig()})
	noScopeTC := mkTC(permissions.PermTenantConfigure)
	if _, err := h.listDecisionsForTenant(context.Background(), noScopeTC, ListDecisionsQuery{Limit: 10}); err == nil {
		t.Fatal("expected 403 for listDecisionsForTenant without scope")
	}
	if _, err := h.listMeetingsForTenant(context.Background(), noScopeTC, ListMeetingsQuery{Limit: 10}); err == nil {
		t.Fatal("expected 403 for listMeetingsForTenant without scope")
	}
	if _, err := h.getStatisticsForTenant(context.Background(), noScopeTC); err == nil {
		t.Fatal("expected 403 for getStatisticsForTenant without scope")
	}

	// JSON shape invariants: zero automated-determination fields on decisions, zero confidential fields on meetings.
	decJSON, _ := json.Marshal(V1DecisionSummary{})
	decStr := strings.ToLower(string(decJSON))
	for _, forbidden := range []string{"score", "confidence", "predict", "recommend", "rank", "eligib", "rationale", "proposedby", "finalisedby"} {
		if strings.Contains(decStr, forbidden) {
			t.Errorf("V1DecisionSummary JSON contains forbidden field %q: %s", forbidden, decStr)
		}
	}

	meetJSON, _ := json.Marshal(V1MeetingSummary{})
	meetStr := strings.ToLower(string(meetJSON))
	for _, forbidden := range []string{"minutes", "notes", "quorum_note", "quorumnote", "createdby"} {
		if strings.Contains(meetStr, forbidden) {
			t.Errorf("V1MeetingSummary JSON contains confidential field %q: %s", forbidden, meetStr)
		}
	}
}

func TestV1ReadOnlyEndpointsIntegration(t *testing.T) {
	pool := openIntegrationsTestPool(t)
	ctx := context.Background()

	orgA := db.NewUUIDv7()
	orgB := db.NewUUIDv7()
	orgSusp := db.NewUUIDv7()
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM organisations WHERE id = ANY($1::uuid[])`, []string{orgA, orgB, orgSusp})
	})

	for _, o := range []struct {
		id, name, status string
	}{
		{orgA, "V1 Org A", "active"},
		{orgB, "V1 Org B", "active"},
		{orgSusp, "V1 Org Suspended", "suspended"},
	} {
		if _, err := pool.Exec(ctx,
			`INSERT INTO organisations (id, legal_name, slug, status) VALUES ($1, $2, $3, $4)`,
			o.id, o.name, "v1-"+o.id[len(o.id)-8:], o.status,
		); err != nil {
			t.Fatalf("insert org %s: %v", o.name, err)
		}
	}

	createKey := func(orgID, name string, scopes []permissions.Permission, revokedAt, expiresAt *time.Time) (keyID, raw string) {
		t.Helper()
		tok, err := crypto.GenerateAPIKey()
		if err != nil {
			t.Fatalf("GenerateAPIKey: %v", err)
		}
		keyID = db.NewUUIDv7()
		s := make([]string, len(scopes))
		for i, p := range scopes {
			s[i] = string(p)
		}
		scopesJSON, _ := json.Marshal(s)
		if _, err := pool.Exec(ctx, `
			INSERT INTO api_keys (id, organisation_id, name, key_hash, prefix, scopes, revoked_at, expires_at)
			VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7, $8)
		`, keyID, orgID, name, tok.Hash, tok.Prefix, string(scopesJSON), revokedAt, expiresAt); err != nil {
			t.Fatalf("insert api key %s: %v", name, err)
		}
		return keyID, tok.Raw
	}

	now := time.Now().UTC().Truncate(time.Second)
	past := now.Add(-1 * time.Hour)
	future := now.Add(24 * time.Hour)

	// Org A keys
	decKeyID, decKeyRaw := createKey(orgA, "decisions-only", []permissions.Permission{permissions.PermDecisionVote}, nil, &future)
	meetKeyID, meetKeyRaw := createKey(orgA, "meetings-only", []permissions.Permission{permissions.PermMeetingPackAccess}, nil, &future)
	statKeyID, statKeyRaw := createKey(orgA, "stats-only", []permissions.Permission{permissions.PermReportView}, nil, &future)
	_, appReadKeyRaw := createKey(orgA, "app-read-any", []permissions.Permission{permissions.PermApplicationReadAny}, nil, &future)
	_, revokedKeyRaw := createKey(orgA, "revoked", []permissions.Permission{permissions.PermApplicationReadAny, permissions.PermMeetingPackAccess}, &past, &future)
	_, expiredKeyRaw := createKey(orgA, "expired", []permissions.Permission{permissions.PermApplicationReadAny}, nil, &past)
	rateLimitedKeyID, rateLimitedKeyRaw := createKey(orgA, "rate-limited", []permissions.Permission{permissions.PermReportView}, nil, &future)

	// Suspended org key & Org B full-read key
	_, suspKeyRaw := createKey(orgSusp, "suspended-org", []permissions.Permission{permissions.PermApplicationReadAny, permissions.PermMeetingPackAccess, permissions.PermReportView}, nil, &future)
	_, orgBKeyRaw := createKey(orgB, "orgB-all", []permissions.Permission{permissions.PermApplicationReadAny, permissions.PermMeetingPackAccess, permissions.PermReportView}, nil, &future)

	// Seed applications, evidence, meetings (with confidential minutes/notes/quorum_note!), and decisions for Org A and Org B.
	appA1 := db.NewUUIDv7()
	appA2 := db.NewUUIDv7()
	appB1 := db.NewUUIDv7()
	for _, a := range []struct {
		id, orgID, ref, name, status string
	}{
		{appA1, orgA, "V1-A-001", "SECRET-PII-NAME-ALICE-A1", "submitted"},
		{appA2, orgA, "V1-A-002", "SECRET-PII-NAME-BOB-A2", "decided"},
		{appB1, orgB, "V1-B-001", "SECRET-PII-NAME-CAROL-B1", "submitted"},
	} {
		if _, err := pool.Exec(ctx, `
			INSERT INTO applications (id, organisation_id, reference, applicant_name, status, priority)
			VALUES ($1, $2, $3, $4, $5, 'normal')
		`, a.id, a.orgID, a.ref, a.name, a.status); err != nil {
			t.Fatalf("insert app %s: %v", a.ref, err)
		}
	}

	// Evidence counts (Org A: 1 quarantined, 1 infected; Org B: 1 quarantined, 1 infected)
	for _, e := range []struct {
		orgID, appID, status string
	}{
		{orgA, appA1, "quarantined"},
		{orgA, appA1, "infected"},
		{orgB, appB1, "quarantined"},
		{orgB, appB1, "infected"},
	} {
		if _, err := pool.Exec(ctx, `
			INSERT INTO evidence (id, organisation_id, application_id, file_name, declared_content_type, size_bytes, status)
			VALUES ($1, $2, $3, 'doc.pdf', 'application/pdf', 100, $4)
		`, db.NewUUIDv7(), e.orgID, e.appID, e.status); err != nil {
			t.Fatalf("insert evidence: %v", err)
		}
	}

	// Meetings: confidential minutes, notes, and quorum_note MUST NEVER leak in /api/v1/meetings!
	secretMinutesA := "TOP-SECRET-COMMITTEE-MINUTES-ORGA-991"
	secretNotesA := "CONFIDENTIAL-ELDER-DELIBERATION-NOTES-ORGA-992"
	secretQuorumA := "PRIVATE-QUORUM-ATTESTATION-NOTE-ORGA-993"
	secretMinutesB := "TOP-SECRET-COMMITTEE-MINUTES-ORGB-881"

	meetAUpcoming := db.NewUUIDv7()
	meetACompleted := db.NewUUIDv7()
	meetADeleted := db.NewUUIDv7()
	meetBUpcoming := db.NewUUIDv7()
	quorumTrue := true

	if _, err := pool.Exec(ctx, `
		INSERT INTO meetings (
			id, organisation_id, title, scheduled_start, scheduled_end, location,
			status, notes, minutes, quorum_present, quorum_note, deleted_at
		) VALUES
			($1, $5, 'Org A Upcoming Committee', $7, $8, 'Community Hall', 'scheduled', $11, $10, $13, $12, NULL),
			($2, $5, 'Org A Past Committee', $9, NULL, 'Boardroom', 'completed', $11, $10, $13, $12, NULL),
			($3, $5, 'Org A Deleted Committee', $7, NULL, NULL, 'scheduled', $11, $10, NULL, $12, $9),
			($4, $6, 'Org B Private Committee', $7, NULL, 'Org B Room', 'scheduled', 'orgB notes', $14, $13, 'orgB quorum', NULL)
	`,
		meetAUpcoming, meetACompleted, meetADeleted, meetBUpcoming,
		orgA, orgB,
		now.Add(48*time.Hour), now.Add(50*time.Hour), now.Add(-48*time.Hour),
		secretMinutesA, secretNotesA, secretQuorumA, quorumTrue, secretMinutesB,
	); err != nil {
		t.Fatalf("insert meetings: %v", err)
	}

	// Decisions for Org A (1 finalised, 1 proposed, 1 soft-deleted) and Org B (1 finalised).
	decAFinal := db.NewUUIDv7()
	decAProp := db.NewUUIDv7()
	decADel := db.NewUUIDv7()
	decBFinal := db.NewUUIDv7()
	secretRationaleA := "CONFIDENTIAL-DECISION-RATIONALE-ORGA-777"
	finAt := now.Add(-2 * time.Hour)

	if _, err := pool.Exec(ctx, `
		INSERT INTO decisions (
			id, organisation_id, application_id, meeting_id, proposed_outcome, rationale,
			status, final_outcome, finalised_at, created_at, deleted_at
		) VALUES
			($1, $5, $7, $10, 'confirmed', $12, 'finalised', 'confirmed', $13, $14, NULL),
			($2, $5, $8, $10, 'deferred', $12, 'proposed', NULL, NULL, $15, NULL),
			($3, $5, $7, NULL, 'confirmed', $12, 'finalised', 'confirmed', $13, $14, $13),
			($4, $6, $9, $11, 'confirmed', 'Org B rationale', 'finalised', 'confirmed', $13, $14, NULL)
	`,
		decAFinal, decAProp, decADel, decBFinal,
		orgA, orgB, appA2, appA1, appB1, meetACompleted, meetBUpcoming,
		secretRationaleA, finAt, now.Add(-3*time.Hour), now.Add(-1*time.Hour),
	); err != nil {
		t.Fatalf("insert decisions: %v", err)
	}

	store := middleware.NewMemoryCounterStore(func() time.Time { return now })
	limiter := middleware.NewRateLimiter(store, testConfig())
	h := NewHandler(Deps{
		Pool:    pool,
		Config:  testConfig(),
		Limiter: limiter,
		Now:     func() time.Time { return now },
	})
	router := newTestRouter(h)

	callV1 := func(path, bearer string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	// 1. Auth failures (401) & suspended org (403) across all three endpoints.
	for _, ep := range []string{"/api/v1/decisions", "/api/v1/meetings", "/api/v1/statistics"} {
		for _, tok := range []string{"", "not-an-api-key", "bp_000000000000000000000000000000000000000000000000", revokedKeyRaw, expiredKeyRaw} {
			if rec := callV1(ep, tok); rec.Code != http.StatusUnauthorized {
				t.Errorf("GET %s bad/revoked/expired auth = %d, want 401", ep, rec.Code)
			}
		}
		if rec := callV1(ep, suspKeyRaw); rec.Code != http.StatusForbidden {
			t.Errorf("GET %s suspended org = %d, want 403", ep, rec.Code)
		}
	}

	// 2. Rate limiting (429 RATE_LIMITED) enforced via ResolveAPIKey.
	if err := store.Set(ctx, middleware.CounterKey(middleware.RequestLimits.API.Scope, "key", rateLimitedKeyID), middleware.RequestLimits.API.SubjectMax, 60); err != nil {
		t.Fatalf("seed rate limit counter: %v", err)
	}
	if rec := callV1("/api/v1/statistics", rateLimitedKeyRaw); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("rate-limited key GET /api/v1/statistics = %d, want 429: %s", rec.Code, rec.Body.String())
	}

	// 3. Scope enforcement (403) for cross-resource keys.
	if rec := callV1("/api/v1/decisions", meetKeyRaw); rec.Code != http.StatusForbidden {
		t.Fatalf("meetings-only key on /api/v1/decisions = %d, want 403", rec.Code)
	}
	if rec := callV1("/api/v1/decisions", statKeyRaw); rec.Code != http.StatusForbidden {
		t.Fatalf("report:view key on /api/v1/decisions = %d, want 403", rec.Code)
	}
	if rec := callV1("/api/v1/meetings", decKeyRaw); rec.Code != http.StatusForbidden {
		t.Fatalf("decisions-only key on /api/v1/meetings = %d, want 403", rec.Code)
	}
	if rec := callV1("/api/v1/meetings", appReadKeyRaw); rec.Code != http.StatusForbidden {
		t.Fatalf("application:read-any key on /api/v1/meetings = %d, want 403", rec.Code)
	}
	if rec := callV1("/api/v1/statistics", meetKeyRaw); rec.Code != http.StatusForbidden {
		t.Fatalf("meetings-only key on /api/v1/statistics = %d, want 403", rec.Code)
	}
	if rec := callV1("/api/v1/statistics", decKeyRaw); rec.Code != http.StatusForbidden {
		t.Fatalf("decisions-only key on /api/v1/statistics = %d, want 403", rec.Code)
	}

	// 4. GET /api/v1/decisions — returns Org A decisions, respects filters & cursor, zero rationale/Org B rows.
	decRec := callV1("/api/v1/decisions?limit=1", decKeyRaw)
	if decRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/decisions = %d: %s", decRec.Code, decRec.Body.String())
	}
	if strings.Contains(decRec.Body.String(), secretRationaleA) || strings.Contains(decRec.Body.String(), decBFinal) || strings.Contains(decRec.Body.String(), decADel) {
		t.Fatalf("/api/v1/decisions leaked rationale, deleted row, or Org B row: %s", decRec.Body.String())
	}
	var decPage1 ListDecisionsResult
	if err := json.Unmarshal(decRec.Body.Bytes(), &decPage1); err != nil {
		t.Fatalf("decode decisions page 1: %v", err)
	}
	if len(decPage1.Items) != 1 || decPage1.Items[0].ID != decAProp || decPage1.NextCursor == nil {
		t.Fatalf("unexpected decisions page 1: %+v", decPage1)
	}
	decRec2 := callV1("/api/v1/decisions?limit=1&cursor="+*decPage1.NextCursor, decKeyRaw)
	var decPage2 ListDecisionsResult
	_ = json.Unmarshal(decRec2.Body.Bytes(), &decPage2)
	if len(decPage2.Items) != 1 || decPage2.Items[0].ID != decAFinal || decPage2.NextCursor != nil {
		t.Fatalf("unexpected decisions page 2: %+v", decPage2)
	}

	// Status & applicationId filters + application:read-any scope.
	decFinRec := callV1("/api/v1/decisions?status=finalised&applicationId="+appA2, appReadKeyRaw)
	if decFinRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/decisions filtered = %d: %s", decFinRec.Code, decFinRec.Body.String())
	}
	var decFin ListDecisionsResult
	_ = json.Unmarshal(decFinRec.Body.Bytes(), &decFin)
	if len(decFin.Items) != 1 || decFin.Items[0].ID != decAFinal || decFin.Items[0].FinalOutcome == nil || *decFin.Items[0].FinalOutcome != "confirmed" {
		t.Fatalf("filtered decisions = %+v, want only decAFinal", decFin)
	}
	// Querying Org B's applicationId with Org A key returns 0 items (tenant isolation).
	decCross := callV1("/api/v1/decisions?applicationId="+appB1, appReadKeyRaw)
	var decCrossRes ListDecisionsResult
	_ = json.Unmarshal(decCross.Body.Bytes(), &decCrossRes)
	if decCross.Code != http.StatusOK || len(decCrossRes.Items) != 0 {
		t.Fatalf("cross-tenant applicationId filter leaked rows: %+v", decCrossRes)
	}

	// 5. GET /api/v1/meetings — scheduling metadata only, ZERO confidential minutes/notes/quorum_note, tenant isolated.
	meetRec := callV1("/api/v1/meetings", meetKeyRaw)
	if meetRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/meetings = %d: %s", meetRec.Code, meetRec.Body.String())
	}
	meetBody := meetRec.Body.String()
	for _, secret := range []string{secretMinutesA, secretNotesA, secretQuorumA, secretMinutesB, meetADeleted, meetBUpcoming, `"minutes"`, `"notes"`, `"quorumNote"`, `"quorum_note"`} {
		if strings.Contains(meetBody, secret) {
			t.Fatalf("/api/v1/meetings leaked confidential or foreign data %q: %s", secret, meetBody)
		}
	}
	var meetRes ListMeetingsResult
	if err := json.Unmarshal(meetRec.Body.Bytes(), &meetRes); err != nil {
		t.Fatalf("decode meetings: %v", err)
	}
	if len(meetRes.Items) != 2 || meetRes.Items[0].ID != meetAUpcoming || meetRes.Items[1].ID != meetACompleted {
		t.Fatalf("unexpected Org A meetings: %+v", meetRes.Items)
	}

	// Status filter & Org B tenant isolation check.
	meetBSched := callV1("/api/v1/meetings?status=scheduled", orgBKeyRaw)
	var meetBRes ListMeetingsResult
	_ = json.Unmarshal(meetBSched.Body.Bytes(), &meetBRes)
	if meetBSched.Code != http.StatusOK || len(meetBRes.Items) != 1 || meetBRes.Items[0].ID != meetBUpcoming {
		t.Fatalf("Org B meetings = %+v, want only meetBUpcoming", meetBRes.Items)
	}
	if strings.Contains(meetBSched.Body.String(), secretMinutesB) || strings.Contains(meetBSched.Body.String(), meetAUpcoming) {
		t.Fatalf("Org B meetings leaked minutes or Org A row: %s", meetBSched.Body.String())
	}

	// 6. GET /api/v1/statistics — exact parity with MCP organisation_stats, zero PII, tenant isolated.
	statRec := callV1("/api/v1/statistics", statKeyRaw)
	if statRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/statistics = %d: %s", statRec.Code, statRec.Body.String())
	}
	statBody := statRec.Body.String()
	for _, pii := range []string{"SECRET-PII-NAME", "V1-A-001", "V1-B-001", secretMinutesA, secretRationaleA} {
		if strings.Contains(statBody, pii) {
			t.Fatalf("/api/v1/statistics leaked PII/secret %q: %s", pii, statBody)
		}
	}

	// Compare directly with MCP readOrganisationStats for exact structural & numeric parity.
	mcpStats, err := h.readOrganisationStats(ctx, orgA)
	if err != nil {
		t.Fatalf("readOrganisationStats: %v", err)
	}
	mcpJSON, _ := json.Marshal(mcpStats)
	var gotStats, wantStats map[string]any
	_ = json.Unmarshal(statRec.Body.Bytes(), &gotStats)
	_ = json.Unmarshal(mcpJSON, &wantStats)

	gotCounts := gotStats["counts"].(map[string]any)
	byStatus := gotCounts["applicationsByStatus"].(map[string]any)
	if byStatus["submitted"] != float64(1) || byStatus["decided"] != float64(1) {
		t.Fatalf("Org A applicationsByStatus = %+v, want submitted=1 decided=1 (Org B excluded)", byStatus)
	}
	if gotCounts["evidencePendingScan"] != float64(1) ||
		gotCounts["evidenceInfected"] != float64(1) ||
		gotCounts["decisionsPending"] != float64(1) ||
		gotCounts["meetingsUpcoming"] != float64(1) {
		t.Fatalf("Org A statistics counts = %+v, want all 1", gotCounts)
	}
	gotNorm, _ := json.Marshal(gotStats)
	wantNorm, _ := json.Marshal(wantStats)
	if string(gotNorm) != string(wantNorm) {
		t.Fatalf("/api/v1/statistics (%s) != MCP organisation_stats (%s)", gotNorm, wantNorm)
	}

	// 7. Verify audit events recorded for both allowed and denied /api/v1 reads.
	var successCount, deniedCount int
	if err := pool.QueryRow(ctx, `
		SELECT
			COUNT(*) FILTER (WHERE result = 'success' AND reason IN ('v1.decisions_listed', 'v1.meetings_listed', 'v1.statistics_viewed')),
			COUNT(*) FILTER (WHERE result = 'denied' AND reason = 'v1.scope_denied')
		FROM audit_events
		WHERE organisation_id = $1 AND resource_type = 'api_key' AND resource_id = ANY($2::text[])
	`, orgA, []string{decKeyID, meetKeyID, statKeyID}).Scan(&successCount, &deniedCount); err != nil {
		t.Fatalf("query audit_events: %v", err)
	}
	if successCount < 4 || deniedCount < 5 {
		t.Fatalf("audit counts = (success=%d, denied=%d), want at least (4, 5)", successCount, deniedCount)
	}
}
