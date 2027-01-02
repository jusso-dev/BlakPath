package governance

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
)

func TestConsentWithdrawalAndWordingUnit(t *testing.T) {
	t.Run("ExtractWordingMeta", func(t *testing.T) {
		raw := []byte(`{"title":"Community Consent","version":"2026-v3","body":"I consent to holding my records."}`)
		ver, sha, snap := extractConsentWordingMeta(raw)
		if ver == nil || *ver != "2026-v3" {
			t.Fatalf("version = %v, want 2026-v3", ver)
		}
		if sha == nil || len(*sha) != 64 {
			t.Fatalf("sha256 = %v, want 64 hex chars", sha)
		}
		if snap == nil || *snap != string(raw) {
			t.Fatalf("snapshot mismatch: %v", snap)
		}

		// Reordered keys with identical canonical title/version/body produce identical SHA-256.
		reordered := []byte(`{"body":"I consent to holding my records.","version":"2026-v3","title":"Community Consent"}`)
		ver2, sha2, _ := extractConsentWordingMeta(reordered)
		if ver2 == nil || *ver2 != *ver || sha2 == nil || *sha2 != *sha {
			t.Fatalf("canonical wording hash differed: (%v,%v) vs (%v,%v)", ver2, sha2, ver, sha)
		}

		// Empty / null wording returns nils.
		for _, empty := range [][]byte{nil, []byte(""), []byte("   "), []byte("null")} {
			v, s, sn := extractConsentWordingMeta(empty)
			if v != nil || s != nil || sn != nil {
				t.Fatalf("expected all nils for %q, got (%v, %v, %v)", string(empty), v, s, sn)
			}
		}

		// Overlong version is truncated to 40 runes.
		longVer := strings.Repeat("v", 55)
		vLong, _, _ := extractConsentWordingMeta([]byte(`{"version":"` + longVer + `","body":"Text"}`))
		if vLong == nil || len([]rune(*vLong)) != 40 {
			t.Fatalf("long version len = %d, want 40", len([]rune(*vLong)))
		}
	})

	t.Run("ValidationAndApplicantScoping", func(t *testing.T) {
		orgID := db.NewUUIDv7()
		staffID := db.NewUUIDv7()
		applicantID := db.NewUUIDv7()
		clientID := db.NewUUIDv7()

		h := NewHandler(Options{}) // nil pool/auth -> exercises handler validation & applicant scoping
		router := chi.NewRouter()
		h.RegisterRoutes(router)

		staffTC := &db.TenantContext{
			OrganisationID: orgID,
			UserID:         staffID,
			Roles:          []string{"intake-officer"},
			Permissions: map[string]bool{
				string(permissions.PermApplicationCreate):       true,
				string(permissions.PermApplicationUpdateIntake): true,
			},
		}
		applicantTC := &db.TenantContext{
			OrganisationID: orgID,
			UserID:         applicantID,
			Roles:          []string{"applicant"},
			Permissions: map[string]bool{
				string(permissions.PermApplicationCreate): true,
			},
		}
		noPermTC := &db.TenantContext{
			OrganisationID: orgID,
			UserID:         staffID,
			Roles:          []string{"observer"},
			Permissions:    map[string]bool{},
		}

		doReq := func(tc *db.TenantContext, method, target string, body any) *httptest.ResponseRecorder {
			t.Helper()
			var buf bytes.Buffer
			if body != nil {
				_ = json.NewEncoder(&buf).Encode(body)
			}
			req := httptest.NewRequest(method, target, &buf)
			req.Header.Set("Content-Type", "application/json")
			if tc != nil {
				req = req.WithContext(db.WithTenantContext(req.Context(), tc))
			}
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			return rec
		}

		// Missing permissions -> 403 across list, record, withdraw.
		if rec := doReq(noPermTC, "GET", "/api/consents?client="+clientID, nil); rec.Code != http.StatusForbidden {
			t.Fatalf("GET /api/consents without perm = %d, want 403", rec.Code)
		}
		if rec := doReq(noPermTC, "POST", "/api/consents", map[string]any{"clientId": clientID, "purpose": "intake"}); rec.Code != http.StatusForbidden {
			t.Fatalf("POST /api/consents without perm = %d, want 403", rec.Code)
		}
		if rec := doReq(noPermTC, "DELETE", "/api/consents/"+db.NewUUIDv7(), nil); rec.Code != http.StatusForbidden {
			t.Fatalf("DELETE /api/consents without perm = %d, want 403", rec.Code)
		}

		// Missing both subjectUserId and clientId -> 400.
		if rec := doReq(staffTC, "POST", "/api/consents", map[string]any{"purpose": "evidence-handling"}); rec.Code != http.StatusBadRequest {
			t.Fatalf("POST /api/consents without subject/client = %d, want 400", rec.Code)
		}
		// Invalid method -> 400.
		if rec := doReq(staffTC, "POST", "/api/consents", map[string]any{
			"clientId": clientID,
			"purpose":  "evidence-handling",
			"method":   "implied",
		}); rec.Code != http.StatusBadRequest {
			t.Fatalf("POST /api/consents invalid method = %d, want 400", rec.Code)
		}
		// verbal_witnessed requires witnessName -> 400.
		if rec := doReq(staffTC, "POST", "/api/consents", map[string]any{
			"clientId": clientID,
			"purpose":  "evidence-handling",
			"method":   "verbal_witnessed",
		}); rec.Code != http.StatusBadRequest {
			t.Fatalf("POST /api/consents verbal_witnessed without witness = %d, want 400", rec.Code)
		}
		// guardian_representative requires guardianName + guardianRelationship -> 400.
		if rec := doReq(staffTC, "POST", "/api/consents", map[string]any{
			"clientId":     clientID,
			"purpose":      "evidence-handling",
			"method":       "guardian_representative",
			"guardianName": "Aunty Pat",
		}); rec.Code != http.StatusBadRequest {
			t.Fatalf("POST /api/consents guardian_representative without relationship = %d, want 400", rec.Code)
		}
		// Invalid consent ID on withdraw -> 400.
		if rec := doReq(staffTC, "DELETE", "/api/consents/not-a-uuid", nil); rec.Code != http.StatusBadRequest {
			t.Fatalf("DELETE /api/consents invalid uuid = %d, want 400", rec.Code)
		}

		// Applicant-only role cannot record or view non-account client consents -> 403.
		if rec := doReq(applicantTC, "POST", "/api/consents", map[string]any{
			"clientId": clientID,
			"purpose":  "evidence-handling",
			"method":   "signed_form",
		}); rec.Code != http.StatusForbidden {
			t.Fatalf("applicant POST /api/consents for clientId = %d, want 403", rec.Code)
		}
		if rec := doReq(applicantTC, "GET", "/api/consents?client="+clientID, nil); rec.Code != http.StatusForbidden {
			t.Fatalf("applicant GET /api/consents?client= = %d, want 403", rec.Code)
		}
	})
}

func TestConsentLedgerV2ClientAndDownstreamWithdrawalIntegration(t *testing.T) {
	env := setupGovernanceEnv(t)
	ctx := context.Background()

	// Seed organisation consent wording so wordingVersion, wordingSha256, and encrypted snapshot are populated.
	wordingJSON := `{"title":"Community Privacy & Consent","version":"2026-v3","body":"I consent to this organisation recording and managing my Confirmation of Aboriginality application."}`
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO organisation_settings (id, organisation_id, consent_wording)
		VALUES ($1, $2, $3::jsonb)
		ON CONFLICT (organisation_id) DO UPDATE SET consent_wording = EXCLUDED.consent_wording
	`, db.NewUUIDv7(), env.orgID, wordingJSON); err != nil {
		t.Fatalf("seed organisation_settings consent_wording: %v", err)
	}
	wantVer, wantSHA, _ := extractConsentWordingMeta([]byte(wordingJSON))

	// Create an applicant-only user in env.orgID to verify non-account client consent scoping.
	applicantUserID := db.NewUUIDv7()
	applicantRoleID := db.NewUUIDv7()
	applicantMemID := db.NewUUIDv7()
	applicantSessID := db.NewUUIDv7()
	applicantTok := "gov-consent-app-" + applicantSessID
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO users (id, name, email, email_verified)
		VALUES ($1, 'Portal Applicant', $2, true)
	`, applicantUserID, "consent-app-"+applicantUserID[len(applicantUserID)-8:]+"@example.test"); err != nil {
		t.Fatalf("insert applicant user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = env.pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, applicantUserID)
	})
	if err := env.pool.QueryRow(ctx, `
		INSERT INTO roles (id, organisation_id, slug, name, is_system)
		VALUES ($1, $2, 'applicant', 'Applicant', true)
		ON CONFLICT (organisation_id, slug) DO UPDATE SET name = EXCLUDED.name
		RETURNING id
	`, applicantRoleID, env.orgID).Scan(&applicantRoleID); err != nil {
		t.Fatalf("ensure applicant role: %v", err)
	}
	_, _ = env.pool.Exec(ctx, `INSERT INTO permissions (key, category, description) VALUES ('application:create', 'applications', 'test') ON CONFLICT DO NOTHING`)
	_, _ = env.pool.Exec(ctx, `
		INSERT INTO role_permissions (id, role_id, permission_key)
		VALUES ($1, $2, 'application:create')
		ON CONFLICT DO NOTHING
	`, db.NewUUIDv7(), applicantRoleID)
	if _, err := env.pool.Exec(ctx, `INSERT INTO memberships (id, organisation_id, user_id, status) VALUES ($1, $2, $3, 'active')`, applicantMemID, env.orgID, applicantUserID); err != nil {
		t.Fatalf("insert applicant membership: %v", err)
	}
	if _, err := env.pool.Exec(ctx, `INSERT INTO membership_roles (id, membership_id, role_id) VALUES ($1, $2, $3)`, db.NewUUIDv7(), applicantMemID, applicantRoleID); err != nil {
		t.Fatalf("insert applicant membership_role: %v", err)
	}
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO sessions (id, token, user_id, expires_at, active_organisation_id, last_authenticated_at)
		VALUES ($1, $2, $3, now() + interval '1 hour', $4, now())
	`, applicantSessID, applicantTok, applicantUserID, env.orgID); err != nil {
		t.Fatalf("insert applicant session: %v", err)
	}
	applicant := testActor{
		userID:    applicantUserID,
		sessionID: applicantSessID,
		cookieVal: middleware.SignSessionToken(applicantTok, env.cfg.BetterAuthSecret),
	}

	t.Run("NonAccountClientConsentLifecycleAndWithdrawal", func(t *testing.T) {
		// Create a client record WITHOUT any linked user account.
		clientRec := env.do(&env.adminA, "POST", "/api/clients", map[string]any{
			"displayName":  "Uncle Billy (Walk-in)",
			"contactPhone": "0412345678",
		})
		if clientRec.Code != http.StatusCreated {
			t.Fatalf("POST /api/clients = %d: %s", clientRec.Code, clientRec.Body.String())
		}
		var clientResp struct {
			Client ClientRow `json:"client"`
		}
		if err := json.Unmarshal(clientRec.Body.Bytes(), &clientResp); err != nil {
			t.Fatalf("decode client: %v", err)
		}
		clientID := clientResp.Client.ID

		// Record consent for this non-account client (clientId ONLY, no subjectUserId).
		rec := env.do(&env.adminA, "POST", "/api/consents", map[string]any{
			"clientId":             clientID,
			"purpose":              "evidence-handling",
			"method":               "guardian_representative",
			"guardianName":         "Aunty May",
			"guardianRelationship": "elder_spokesperson",
			"notes":                "Recorded in person at community office",
		})
		if rec.Code != http.StatusCreated {
			t.Fatalf("POST /api/consents (client-only) = %d: %s", rec.Code, rec.Body.String())
		}
		var createResp struct {
			Consent ConsentRow `json:"consent"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &createResp); err != nil {
			t.Fatalf("decode consent: %v", err)
		}
		c := createResp.Consent

		if c.SubjectUserID != nil {
			t.Fatalf("expected subjectUserId == nil for non-account client, got %v", *c.SubjectUserID)
		}
		if c.ClientID == nil || *c.ClientID != clientID {
			t.Fatalf("clientId = %v, want %s", c.ClientID, clientID)
		}
		if c.Method != "guardian_representative" {
			t.Fatalf("method = %q, want guardian_representative", c.Method)
		}
		if c.GuardianName == nil || *c.GuardianName != "Aunty May" {
			t.Fatalf("guardianName = %v, want Aunty May", c.GuardianName)
		}
		if c.GuardianRelationship == nil || *c.GuardianRelationship != "elder_spokesperson" {
			t.Fatalf("guardianRelationship = %v, want elder_spokesperson", c.GuardianRelationship)
		}
		if c.WordingVersion == nil || *c.WordingVersion != *wantVer {
			t.Fatalf("wordingVersion = %v, want %s", c.WordingVersion, *wantVer)
		}
		if c.WordingSHA256 == nil || *c.WordingSHA256 != *wantSHA {
			t.Fatalf("wordingSha256 = %v, want %s", c.WordingSHA256, *wantSHA)
		}
		if c.WordingSnapshot == nil || !strings.Contains(*c.WordingSnapshot, "Community Privacy & Consent") {
			t.Fatalf("expected decrypted wordingSnapshot, got %v", c.WordingSnapshot)
		}

		// Verify Postgres stores subject_user_id IS NULL and encrypted sensitive columns.
		var (
			dbSubjectID *string
			dbClientID  *string
			rawGuardian string
			rawSnap     string
		)
		if err := env.pool.QueryRow(ctx, `
			SELECT subject_user_id, client_id, guardian_name, wording_snapshot
			FROM consent_records
			WHERE organisation_id = $1 AND id = $2
		`, env.orgID, c.ID).Scan(&dbSubjectID, &dbClientID, &rawGuardian, &rawSnap); err != nil {
			t.Fatalf("query consent_records: %v", err)
		}
		if dbSubjectID != nil || dbClientID == nil || *dbClientID != clientID {
			t.Fatalf("DB linkage mismatch: subject=%v client=%v", dbSubjectID, dbClientID)
		}
		if strings.Contains(rawGuardian, "Aunty May") || strings.Contains(rawSnap, "Community Privacy") {
			t.Fatal("expected guardian_name and wording_snapshot to be encrypted at rest in Postgres")
		}

		// Verify consent.recorded audit event captures wording version, method, and hasClient=true.
		var recordedMeta []byte
		if err := env.pool.QueryRow(ctx, `
			SELECT after_meta FROM audit_events
			WHERE organisation_id = $1 AND action = 'consent.recorded' AND resource_id = $2 AND result = 'success'
			ORDER BY timestamp DESC LIMIT 1
		`, env.orgID, c.ID).Scan(&recordedMeta); err != nil {
			t.Fatalf("query consent.recorded audit: %v", err)
		}
		var recMetaMap map[string]any
		if err := json.Unmarshal(recordedMeta, &recMetaMap); err != nil {
			t.Fatalf("unmarshal consent.recorded after_meta: %v", err)
		}
		if recMetaMap["method"] != "guardian_representative" || recMetaMap["wordingVersion"] != *wantVer || recMetaMap["hasClient"] != true {
			t.Fatalf("unexpected consent.recorded after_meta: %+v", recMetaMap)
		}

		// Applicant-only role CANNOT withdraw a non-account client consent -> 403 + denied audit.
		if denyRec := env.do(&applicant, "DELETE", "/api/consents/"+c.ID, nil); denyRec.Code != http.StatusForbidden {
			t.Fatalf("applicant DELETE client-only consent = %d, want 403", denyRec.Code)
		}
		var deniedCount int
		if err := env.pool.QueryRow(ctx, `
			SELECT count(*) FROM audit_events
			WHERE organisation_id = $1 AND action = 'consent.withdrawn' AND resource_id = $2
			  AND result = 'denied' AND reason = 'consent.subject_not_self'
		`, env.orgID, c.ID).Scan(&deniedCount); err != nil || deniedCount < 1 {
			t.Fatalf("expected denied consent.withdrawn audit event, count=%d err=%v", deniedCount, err)
		}

		// Staff withdraws the non-account client consent.
		wRec := env.do(&env.adminA, "DELETE", "/api/consents/"+c.ID, nil)
		if wRec.Code != http.StatusOK {
			t.Fatalf("DELETE /api/consents/%s = %d: %s", c.ID, wRec.Code, wRec.Body.String())
		}

		// Verify DB state updated to withdrawn with revoked_at timestamp.
		var status string
		var revokedAt *time.Time
		if err := env.pool.QueryRow(ctx, `
			SELECT status, revoked_at FROM consent_records
			WHERE organisation_id = $1 AND id = $2
		`, env.orgID, c.ID).Scan(&status, &revokedAt); err != nil {
			t.Fatalf("query withdrawn client consent: %v", err)
		}
		if status != "withdrawn" || revokedAt == nil {
			t.Fatalf("withdrawn client consent status=%q revoked_at=%v", status, revokedAt)
		}

		// Verify consent.withdrawn audit event exists with revokedRepresentativeCount == 0.
		var withdrawMeta []byte
		if err := env.pool.QueryRow(ctx, `
			SELECT after_meta FROM audit_events
			WHERE organisation_id = $1 AND action = 'consent.withdrawn' AND resource_id = $2 AND result = 'success'
			ORDER BY timestamp DESC LIMIT 1
		`, env.orgID, c.ID).Scan(&withdrawMeta); err != nil {
			t.Fatalf("query consent.withdrawn audit: %v", err)
		}
		var wMetaMap map[string]any
		if err := json.Unmarshal(withdrawMeta, &wMetaMap); err != nil {
			t.Fatalf("unmarshal consent.withdrawn after_meta: %v", err)
		}
		if cnt, _ := wMetaMap["revokedRepresentativeCount"].(float64); int(cnt) != 0 {
			t.Fatalf("revokedRepresentativeCount = %v, want 0", wMetaMap["revokedRepresentativeCount"])
		}

		// Repeating withdrawal is idempotent (HTTP 200) and does not emit duplicate audit rows.
		wAgain := env.do(&env.adminA, "DELETE", "/api/consents/"+c.ID, nil)
		if wAgain.Code != http.StatusOK {
			t.Fatalf("idempotent DELETE /api/consents/%s = %d, want 200", c.ID, wAgain.Code)
		}
		var withdrawAuditCount int
		if err := env.pool.QueryRow(ctx, `
			SELECT count(*) FROM audit_events
			WHERE organisation_id = $1 AND action = 'consent.withdrawn' AND resource_id = $2 AND result = 'success'
		`, env.orgID, c.ID).Scan(&withdrawAuditCount); err != nil || withdrawAuditCount != 1 {
			t.Fatalf("expected exactly 1 consent.withdrawn success audit event, got %d (err=%v)", withdrawAuditCount, err)
		}
	})

	t.Run("WithdrawConsentCascadesToLinkedRepresentativeAuthorisationsAndAudits", func(t *testing.T) {
		// 1. Grant a representative-access consent for applicant with verbal_witnessed method.
		conRec := env.do(&env.adminA, "POST", "/api/consents", map[string]any{
			"subjectUserId": applicant.userID,
			"purpose":       "representative-access",
			"method":        "verbal_witnessed",
			"witnessName":   "Elder Witness",
		})
		if conRec.Code != http.StatusCreated {
			t.Fatalf("POST /api/consents = %d: %s", conRec.Code, conRec.Body.String())
		}
		var conResp struct {
			Consent ConsentRow `json:"consent"`
		}
		_ = json.Unmarshal(conRec.Body.Bytes(), &conResp)
		consentID := conResp.Consent.ID

		// 2. Grant an independent control consent for staffC so we verify isolation.
		ctrlConRec := env.do(&env.adminA, "POST", "/api/consents", map[string]any{
			"subjectUserId": env.staffC.userID,
			"purpose":       "representative-access",
			"method":        "signed_form",
		})
		if ctrlConRec.Code != http.StatusCreated {
			t.Fatalf("POST control consent = %d: %s", ctrlConRec.Code, ctrlConRec.Body.String())
		}
		var ctrlConResp struct {
			Consent ConsentRow `json:"consent"`
		}
		_ = json.Unmarshal(ctrlConRec.Body.Bytes(), &ctrlConResp)

		createRep := func(subjectID, repUserID, cid, purpose string) RepresentativeRow {
			t.Helper()
			r := env.do(&env.adminA, "POST", "/api/representatives", map[string]any{
				"subjectUserId":        subjectID,
				"representativeUserId": repUserID,
				"purpose":              purpose,
				"consentRecordId":      cid,
			})
			if r.Code != http.StatusCreated {
				t.Fatalf("POST /api/representatives = %d: %s", r.Code, r.Body.String())
			}
			var resp struct {
				Authorisation RepresentativeRow `json:"authorisation"`
			}
			_ = json.Unmarshal(r.Body.Bytes(), &resp)
			return resp.Authorisation
		}

		// Seed both a pending and an active representative authorisation backed by consentID.
		repPending := createRep(applicant.userID, env.adminB.userID, consentID, "Pending family advocate")
		repActive := createRep(applicant.userID, env.staffC.userID, consentID, "Active community advocate")
		if act := env.do(&env.adminA, "PATCH", "/api/representatives/"+repActive.ID, map[string]any{"operation": "activate"}); act.Code != http.StatusOK {
			t.Fatalf("activate repActive = %d: %s", act.Code, act.Body.String())
		}

		// Seed an unrelated active representative authorisation backed by ctrlConResp.Consent.ID.
		repControl := createRep(env.staffC.userID, env.adminB.userID, ctrlConResp.Consent.ID, "Unrelated control representative")
		if act := env.do(&env.adminA, "PATCH", "/api/representatives/"+repControl.ID, map[string]any{"operation": "activate"}); act.Code != http.StatusOK {
			t.Fatalf("activate repControl = %d: %s", act.Code, act.Body.String())
		}

		// 3. Withdraw consentID -> both linked authorisations must be revoked atomically in Postgres.
		wRec := env.do(&env.adminA, "DELETE", "/api/consents/"+consentID, nil)
		if wRec.Code != http.StatusOK {
			t.Fatalf("DELETE /api/consents/%s = %d: %s", consentID, wRec.Code, wRec.Body.String())
		}

		checkRep := func(repID, wantStatus string, wantRevoked bool) {
			t.Helper()
			var st string
			var revAt *time.Time
			if err := env.pool.QueryRow(ctx, `
				SELECT status::text, revoked_at FROM representative_authorisations
				WHERE organisation_id = $1 AND id = $2
			`, env.orgID, repID).Scan(&st, &revAt); err != nil {
				t.Fatalf("query representative_authorisations %s: %v", repID, err)
			}
			if st != wantStatus {
				t.Fatalf("rep %s status = %q, want %q", repID, st, wantStatus)
			}
			if wantRevoked && revAt == nil {
				t.Fatalf("rep %s expected non-nil revoked_at", repID)
			}
			if !wantRevoked && revAt != nil {
				t.Fatalf("rep %s expected nil revoked_at, got %v", repID, revAt)
			}
		}

		checkRep(repPending.ID, "revoked", true)
		checkRep(repActive.ID, "revoked", true)
		checkRep(repControl.ID, "active", false)

		// 4. Verify audit trail: consent.withdrawn with count=2 AND representative.revoked for both IDs.
		var withdrawMeta []byte
		var actorID *string
		if err := env.pool.QueryRow(ctx, `
			SELECT actor_user_id, after_meta FROM audit_events
			WHERE organisation_id = $1 AND action = 'consent.withdrawn' AND resource_id = $2 AND result = 'success'
			ORDER BY timestamp DESC LIMIT 1
		`, env.orgID, consentID).Scan(&actorID, &withdrawMeta); err != nil {
			t.Fatalf("query consent.withdrawn audit: %v", err)
		}
		if actorID == nil || *actorID != env.adminA.userID {
			t.Fatalf("consent.withdrawn actor = %v, want %s", actorID, env.adminA.userID)
		}
		var meta map[string]any
		if err := json.Unmarshal(withdrawMeta, &meta); err != nil {
			t.Fatalf("unmarshal consent.withdrawn meta: %v", err)
		}
		if cnt, _ := meta["revokedRepresentativeCount"].(float64); int(cnt) != 2 {
			t.Fatalf("revokedRepresentativeCount = %v, want 2", meta["revokedRepresentativeCount"])
		}

		for _, revokedID := range []string{repPending.ID, repActive.ID} {
			var repActorID *string
			var reason *string
			if err := env.pool.QueryRow(ctx, `
				SELECT actor_user_id, reason FROM audit_events
				WHERE organisation_id = $1 AND action = 'representative.revoked'
				  AND resource_type = 'representative_authorisation' AND resource_id = $2 AND result = 'success'
				ORDER BY timestamp DESC LIMIT 1
			`, env.orgID, revokedID).Scan(&repActorID, &reason); err != nil {
				t.Fatalf("expected representative.revoked audit for %s: %v", revokedID, err)
			}
			if reason == nil || *reason != "consent.withdrawn" {
				t.Fatalf("rep %s audit reason = %v, want consent.withdrawn", revokedID, reason)
			}
			if repActorID == nil || *repActorID != env.adminA.userID {
				t.Fatalf("rep %s audit actor = %v, want %s", revokedID, repActorID, env.adminA.userID)
			}
		}

		// 5. Attempting to request a new representative authorisation using the withdrawn consent is refused.
		afterRec := env.do(&env.adminA, "POST", "/api/representatives", map[string]any{
			"subjectUserId":        applicant.userID,
			"representativeUserId": env.adminB.userID,
			"purpose":              "Should be refused after withdrawal",
			"consentRecordId":      consentID,
		})
		if afterRec.Code != http.StatusForbidden {
			t.Fatalf("POST /api/representatives after consent withdrawal = %d, want 403", afterRec.Code)
		}
	})
}
