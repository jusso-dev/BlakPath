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
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
)

func intPtr(v int) *int       { return &v }
func strPtr(v string) *string { return &v }

func TestRetentionSweepGateAndEffectiveDaysUnit(t *testing.T) {
	creator := db.NewUUIDv7()
	approver := db.NewUUIDv7()

	validSignoff := DisposalAuthoritySignoffRow{
		ID:                   db.NewUUIDv7(),
		Jurisdiction:         "nsw",
		DisposalClass:        "application_matter",
		CatalogueVersion:     DisposalCatalogueVersion,
		AuthorityReference:   "GA39-2026",
		Permanent:            false,
		MinimumRetentionDays: intPtr(365),
		SignedOffByUserID:    approver,
	}
	signoffs := map[string]DisposalAuthoritySignoffRow{
		"nsw|application_matter": validSignoff,
	}

	basePurge := func() RetentionPolicyRow {
		return RetentionPolicyRow{
			ID:                   db.NewUUIDv7(),
			ResourceType:         "application",
			DisposalClass:        strPtr("application_matter"),
			Jurisdiction:         strPtr("nsw"),
			RetentionDays:        intPtr(365),
			Action:               "purge",
			DisposalAuthorityRef: strPtr("GA39-2026"),
			Active:               true,
			CreatedByUserID:      strPtr(creator),
			ApprovedByUserID:     strPtr(approver),
		}
	}

	t.Run("inactive policy is blocked", func(t *testing.T) {
		p := basePurge()
		p.Active = false
		blk, auth, days := sweepGatePolicy(p, signoffs)
		if blk == nil || *blk != "inactive" || auth || days != 0 {
			t.Fatalf("got (%v, %v, %d), want (inactive, false, 0)", blk, auth, days)
		}
	})

	t.Run("unapproved policy is blocked (dual-control gate)", func(t *testing.T) {
		p := basePurge()
		p.ApprovedByUserID = nil
		blk, auth, _ := sweepGatePolicy(p, signoffs)
		if blk == nil || *blk != "not_approved" || auth {
			t.Fatalf("got (%v, %v), want (not_approved, false)", blk, auth)
		}
	})

	t.Run("same actor creator and approver is blocked (separation of duties)", func(t *testing.T) {
		p := basePurge()
		p.ApprovedByUserID = strPtr(creator)
		blk, auth, _ := sweepGatePolicy(p, signoffs)
		if blk == nil || *blk != "same_actor" || auth {
			t.Fatalf("got (%v, %v), want (same_actor, false)", blk, auth)
		}
		p2 := basePurge()
		p2.CreatedByUserID = nil
		blk2, _, _ := sweepGatePolicy(p2, signoffs)
		if blk2 == nil || *blk2 != "same_actor" {
			t.Fatalf("nil creator got %v, want same_actor", blk2)
		}
	})

	t.Run("retain action or nil retentionDays is permanent", func(t *testing.T) {
		p := basePurge()
		p.Action = "retain"
		blk, _, _ := sweepGatePolicy(p, signoffs)
		if blk == nil || *blk != "permanent" {
			t.Fatalf("retain action got %v, want permanent", blk)
		}
		p2 := basePurge()
		p2.RetentionDays = nil
		blk2, _, _ := sweepGatePolicy(p2, signoffs)
		if blk2 == nil || *blk2 != "permanent" {
			t.Fatalf("nil retentionDays got %v, want permanent", blk2)
		}
	})

	t.Run("effective retention days enforces MinRetentionDays floor", func(t *testing.T) {
		p := basePurge()
		p.Action = "anonymise"
		p.DisposalAuthorityRef = nil
		p.RetentionDays = intPtr(7) // below MinRetentionDays (30)
		blk, auth, days := sweepGatePolicy(p, nil)
		if blk != nil || auth || days != MinRetentionDays {
			t.Fatalf("anonymise 7d got (blk=%v, auth=%v, days=%d), want (nil, false, %d)", blk, auth, days, MinRetentionDays)
		}

		p.RetentionDays = intPtr(180)
		blk2, auth2, days2 := sweepGatePolicy(p, nil)
		if blk2 != nil || auth2 || days2 != 180 {
			t.Fatalf("anonymise 180d got (blk=%v, auth=%v, days=%d), want (nil, false, 180)", blk2, auth2, days2)
		}
	})

	t.Run("purge authority gates block missing, forbidden, unsigned, permanent, mismatched, or short retention", func(t *testing.T) {
		cases := []struct {
			name     string
			mutate   func(p *RetentionPolicyRow)
			signoffs map[string]DisposalAuthoritySignoffRow
			wantBlk  string
		}{
			{
				name:     "missing authority ref",
				mutate:   func(p *RetentionPolicyRow) { p.DisposalAuthorityRef = strPtr("   ") },
				signoffs: signoffs,
				wantBlk:  "missing_authority",
			},
			{
				name:     "forbidden class immutable_audit",
				mutate:   func(p *RetentionPolicyRow) { p.DisposalClass = strPtr("immutable_audit") },
				signoffs: signoffs,
				wantBlk:  "class_forbidden",
			},
			{
				name:     "forbidden class key_custody",
				mutate:   func(p *RetentionPolicyRow) { p.DisposalClass = strPtr("key_custody") },
				signoffs: signoffs,
				wantBlk:  "class_forbidden",
			},
			{
				name:     "forbidden class retention_control",
				mutate:   func(p *RetentionPolicyRow) { p.DisposalClass = strPtr("retention_control") },
				signoffs: signoffs,
				wantBlk:  "class_forbidden",
			},
			{
				name:     "no signoff",
				mutate:   func(p *RetentionPolicyRow) {},
				signoffs: map[string]DisposalAuthoritySignoffRow{},
				wantBlk:  "no_signoff",
			},
			{
				name:   "permanent signoff",
				mutate: func(p *RetentionPolicyRow) {},
				signoffs: map[string]DisposalAuthoritySignoffRow{
					"nsw|application_matter": {
						Jurisdiction:       "nsw",
						DisposalClass:      "application_matter",
						CatalogueVersion:   DisposalCatalogueVersion,
						AuthorityReference: "GA39-2026",
						Permanent:          true,
					},
				},
				wantBlk: "class_permanent",
			},
			{
				name:     "authority reference mismatch",
				mutate:   func(p *RetentionPolicyRow) { p.DisposalAuthorityRef = strPtr("GA99-OTHER") },
				signoffs: signoffs,
				wantBlk:  "authority_mismatch",
			},
			{
				name:     "retention days below signed minimum",
				mutate:   func(p *RetentionPolicyRow) { p.RetentionDays = intPtr(364) },
				signoffs: signoffs,
				wantBlk:  "below_signed_minimum",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				p := basePurge()
				tc.mutate(&p)
				blk, auth, _ := sweepGatePolicy(p, tc.signoffs)
				if blk == nil || *blk != tc.wantBlk || auth {
					t.Fatalf("got (blk=%v, auth=%v), want (%q, false)", blk, auth, tc.wantBlk)
				}
			})
		}
	})

	t.Run("valid purge policy with matching signoff is unblocked with authority=true", func(t *testing.T) {
		p := basePurge()
		blk, auth, days := sweepGatePolicy(p, signoffs)
		if blk != nil || !auth || days != 365 {
			t.Fatalf("got (blk=%v, auth=%v, days=%d), want (nil, true, 365)", blk, auth, days)
		}
	})
}

func TestRetentionAssertPurgeAllowedAndValidationUnit(t *testing.T) {
	validSignoff := &DisposalAuthoritySignoffRow{
		Jurisdiction:         "nsw",
		DisposalClass:        "application_matter",
		AuthorityReference:   "GA39-2026",
		Permanent:            false,
		MinimumRetentionDays: intPtr(365),
	}

	checkErr := func(t *testing.T, err error, wantStatus int, wantCode string) {
		t.Helper()
		appErr, ok := db.AsAppError(err)
		if !ok {
			t.Fatalf("expected AppError (%d %s), got %v", wantStatus, wantCode, err)
		}
		if appErr.HTTPStatus != wantStatus || appErr.Code != wantCode {
			t.Fatalf("got (%d %s), want (%d %s)", appErr.HTTPStatus, appErr.Code, wantStatus, wantCode)
		}
	}

	checkErr(t, assertPurgeAllowed(validSignoff, "GA39-2026", 365, "immutable_audit"), 409, "CLASS_FORBIDDEN")
	checkErr(t, assertPurgeAllowed(validSignoff, "GA39-2026", 365, "key_custody"), 409, "CLASS_FORBIDDEN")
	checkErr(t, assertPurgeAllowed(validSignoff, "GA39-2026", 365, "retention_control"), 409, "CLASS_FORBIDDEN")
	checkErr(t, assertPurgeAllowed(nil, "GA39-2026", 365, "application_matter"), 409, "SIGN_OFF_REQUIRED")
	checkErr(t, assertPurgeAllowed(&DisposalAuthoritySignoffRow{
		AuthorityReference: "GA39-2026",
		Permanent:          true,
	}, "GA39-2026", 365, "application_matter"), 409, "PERMANENT_CLASS")
	checkErr(t, assertPurgeAllowed(validSignoff, "WRONG-REF", 365, "application_matter"), 409, "AUTHORITY_REQUIRED")
	checkErr(t, assertPurgeAllowed(validSignoff, "GA39-2026", 180, "application_matter"), 409, "BELOW_SIGNED_MINIMUM")
	if err := assertPurgeAllowed(validSignoff, "GA39-2026", 365, "application_matter"); err != nil {
		t.Fatalf("valid purge rejected: %v", err)
	}

	// parseOptionalInt edge cases
	if v, ok := parseOptionalInt(nil); !ok || v != nil {
		t.Fatalf("nil raw -> (%v, %v)", v, ok)
	}
	if v, ok := parseOptionalInt(json.RawMessage(`null`)); !ok || v != nil {
		t.Fatalf("null raw -> (%v, %v)", v, ok)
	}
	if v, ok := parseOptionalInt(json.RawMessage(`"  "`)); !ok || v != nil {
		t.Fatalf("blank string -> (%v, %v)", v, ok)
	}
	if v, ok := parseOptionalInt(json.RawMessage(`365`)); !ok || v == nil || *v != 365 {
		t.Fatalf("365 -> (%v, %v)", v, ok)
	}
	if v, ok := parseOptionalInt(json.RawMessage(`"90"`)); !ok || v == nil || *v != 90 {
		t.Fatalf("\"90\" -> (%v, %v)", v, ok)
	}
	if _, ok := parseOptionalInt(json.RawMessage(`"abc"`)); ok {
		t.Fatal("expected parseOptionalInt(\"abc\") to fail")
	}

	// Handler validation & permission enforcement (nil pool/auth)
	h := NewHandler(Options{})
	router := chi.NewRouter()
	h.RegisterRoutes(router)

	orgID := db.NewUUIDv7()
	mgrTC := &db.TenantContext{
		OrganisationID: orgID,
		UserID:         db.NewUUIDv7(),
		Roles:          []string{"records-officer"},
		Permissions:    map[string]bool{string(permissions.PermRetentionManage): true},
	}
	noPermTC := &db.TenantContext{
		OrganisationID: orgID,
		UserID:         db.NewUUIDv7(),
		Roles:          []string{"case-officer"},
		Permissions:    map[string]bool{string(permissions.PermApplicationReadAny): true},
	}

	doReq := func(tc *db.TenantContext, method, target string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, target, &buf)
		req.Header.Set("Content-Type", "application/json")
		req = req.WithContext(db.WithTenantContext(req.Context(), tc))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	// Permission denied without retention:manage
	for _, ep := range []struct{ method, path string }{
		{"GET", "/api/retention/policies"},
		{"POST", "/api/retention/policies"},
		{"GET", "/api/retention/holds"},
		{"POST", "/api/retention/holds"},
		{"GET", "/api/retention/disposal-classes"},
		{"GET", "/api/retention/disposal-authorities"},
		{"POST", "/api/retention/disposal-authorities"},
		{"GET", "/api/retention/preview"},
		{"GET", "/api/retention/destruction-register"},
	} {
		if rec := doReq(noPermTC, ep.method, ep.path, map[string]any{}); rec.Code != http.StatusForbidden {
			t.Errorf("%s %s without retention:manage = %d, want 403", ep.method, ep.path, rec.Code)
		}
	}

	// Policy creation validation rejections (400)
	badPolicies := []map[string]any{
		{"resourceType": "audit_log", "retentionDays": 365, "action": "purge", "jurisdiction": "nsw", "authorityReference": "GA39"},
		{"resourceType": "organisation_key", "retentionDays": 365, "action": "anonymise", "jurisdiction": "nsw"},
		{"resourceType": "retention_policy", "retentionDays": 365, "action": "anonymise", "jurisdiction": "nsw"},
		{"resourceType": "application", "retentionDays": 29, "action": "anonymise", "jurisdiction": "nsw"},
		{"resourceType": "application", "retentionDays": 365, "action": "retain", "jurisdiction": "nsw"},
		{"resourceType": "application", "retentionDays": 365, "action": "purge", "jurisdiction": "nsw"}, // missing authorityReference
		{"resourceType": "application", "retentionDays": 365, "action": "destroy", "jurisdiction": "nsw"},
		{"resourceType": "application", "retentionDays": 365, "action": "anonymise", "jurisdiction": "mars"},
	}
	for i, payload := range badPolicies {
		if rec := doReq(mgrTC, "POST", "/api/retention/policies", payload); rec.Code != http.StatusBadRequest {
			t.Errorf("badPolicy[%d] status = %d, want 400: %s", i, rec.Code, rec.Body.String())
		}
	}

	// Disposal authority signing validation rejections (400)
	badSignoffs := []map[string]any{
		{"jurisdiction": "nsw", "disposalClass": "immutable_audit", "authorityReference": "GA39", "permanent": false},
		{"jurisdiction": "nsw", "disposalClass": "key_custody", "authorityReference": "GA39", "permanent": false},
		{"jurisdiction": "nsw", "disposalClass": "application_matter", "authorityReference": "GA39", "permanent": true, "minimumRetentionDays": 365},
		{"jurisdiction": "nsw", "disposalClass": "application_matter", "authorityReference": "   ", "permanent": true},
		{"jurisdiction": "invalid", "disposalClass": "application_matter", "authorityReference": "GA39", "permanent": true},
	}
	for i, payload := range badSignoffs {
		if rec := doReq(mgrTC, "POST", "/api/retention/disposal-authorities", payload); rec.Code != http.StatusBadRequest {
			t.Errorf("badSignoff[%d] status = %d, want 400: %s", i, rec.Code, rec.Body.String())
		}
	}
}

func decodePreviewItems(t *testing.T, body []byte) map[string]RetentionPreviewItem {
	t.Helper()
	var resp struct {
		Items []RetentionPreviewItem `json:"items"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode preview items: %v (%s)", err, string(body))
	}
	byPolicy := make(map[string]RetentionPreviewItem, len(resp.Items))
	for _, it := range resp.Items {
		byPolicy[it.PolicyID] = it
	}
	return byPolicy
}

func TestRetentionPolicyActivationDeactivationAndEffectiveDaysIntegration(t *testing.T) {
	env := setupGovernanceEnv(t)
	ctx := context.Background()

	// Seed 3 applications with distinct ages: 20d, 45d, 120d.
	now := time.Now().UTC()
	seedApp := func(ref string, ageDays int) string {
		id := db.NewUUIDv7()
		sealed, err := env.crypto.SealField(ctx, env.orgID, "applications", "applicant_name", id, "Applicant "+ref)
		if err != nil {
			t.Fatalf("seal name: %v", err)
		}
		createdAt := now.Add(-time.Duration(ageDays) * 24 * time.Hour)
		if _, err := env.pool.Exec(ctx, `
			INSERT INTO applications (id, organisation_id, reference, applicant_name, status, priority, created_at, updated_at)
			VALUES ($1, $2, $3, $4, 'submitted', 'normal', $5, $5)
		`, id, env.orgID, ref, sealed, createdAt); err != nil {
			t.Fatalf("insert app %s: %v", ref, err)
		}
		return id
	}
	seedApp("RET-20D", 20)
	seedApp("RET-45D", 45)
	seedApp("RET-120D", 120)

	// 1. Draft 90-day anonymise policy (adminA). Must start inactive and NOT appear in preview.
	pol90Rec := env.do(&env.adminA, "POST", "/api/retention/policies", map[string]any{
		"resourceType":  "application",
		"retentionDays": 90,
		"action":        "anonymise",
		"jurisdiction":  "nsw",
	})
	if pol90Rec.Code != http.StatusOK {
		t.Fatalf("POST policy 90d = %d: %s", pol90Rec.Code, pol90Rec.Body.String())
	}
	var pol90 struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(pol90Rec.Body.Bytes(), &pol90)

	prevBefore := env.do(&env.adminA, "GET", "/api/retention/preview", nil)
	if prevBefore.Code != http.StatusOK {
		t.Fatalf("GET preview before activation = %d", prevBefore.Code)
	}
	if _, found := decodePreviewItems(t, prevBefore.Body.Bytes())[pol90.ID]; found {
		t.Fatal("inactive draft policy must not appear in retention preview")
	}

	// 2. Same actor cannot activate (403); different actor activates (200); second activation fails 409 ALREADY_ACTIVE.
	if rec := env.do(&env.adminA, "POST", "/api/retention/policies/"+pol90.ID+"/activate", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("same-actor activate = %d, want 403", rec.Code)
	}
	if rec := env.do(&env.adminB, "POST", "/api/retention/policies/"+pol90.ID+"/activate", nil); rec.Code != http.StatusOK {
		t.Fatalf("second-actor activate = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := env.do(&env.adminB, "POST", "/api/retention/policies/"+pol90.ID+"/activate", nil); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "ALREADY_ACTIVE") {
		t.Fatalf("re-activate active policy = %d: %s, want 409 ALREADY_ACTIVE", rec.Code, rec.Body.String())
	}

	// 3. Preview with 90-day policy: only the 120d app is due (due == 1).
	prev90 := env.do(&env.adminA, "GET", "/api/retention/preview", nil)
	item90, ok := decodePreviewItems(t, prev90.Body.Bytes())[pol90.ID]
	if !ok || item90.Blocked != nil || item90.Due != 1 {
		t.Fatalf("90d policy preview = %+v (ok=%v), want unblocked due=1", item90, ok)
	}

	// 4. Draft + activate 30-day policy: both 45d and 120d apps are due (due == 2), 20d app is NOT due.
	pol30Rec := env.do(&env.adminA, "POST", "/api/retention/policies", map[string]any{
		"resourceType":  "application",
		"retentionDays": 30,
		"action":        "anonymise",
		"jurisdiction":  "nsw",
	})
	var pol30 struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(pol30Rec.Body.Bytes(), &pol30)
	if rec := env.do(&env.adminB, "POST", "/api/retention/policies/"+pol30.ID+"/activate", nil); rec.Code != http.StatusOK {
		t.Fatalf("activate 30d = %d: %s", rec.Code, rec.Body.String())
	}
	prev30 := env.do(&env.adminA, "GET", "/api/retention/preview", nil)
	item30 := decodePreviewItems(t, prev30.Body.Bytes())[pol30.ID]
	if item30.Blocked != nil || item30.Due != 2 {
		t.Fatalf("30d policy preview = %+v, want unblocked due=2", item30)
	}

	// 5. Force retention_days below MinRetentionDays (10d) in DB: effective retention floor MUST still stay 30d (due == 2, 20d app stays safe!).
	if _, err := env.pool.Exec(ctx, `UPDATE retention_policies SET retention_days = 10 WHERE organisation_id = $1 AND id = $2`, env.orgID, pol30.ID); err != nil {
		t.Fatalf("force retention_days=10: %v", err)
	}
	prevFloor := env.do(&env.adminA, "GET", "/api/retention/preview", nil)
	itemFloor := decodePreviewItems(t, prevFloor.Body.Bytes())[pol30.ID]
	if itemFloor.Blocked != nil || itemFloor.Due != 2 {
		t.Fatalf("10d forced policy preview = %+v, want MinRetentionDays floor keeping due=2 (20d app protected)", itemFloor)
	}

	// 6. Deactivating (DELETE) policy removes it from GET /api/retention/policies and preview.
	if delRec := env.do(&env.adminA, "DELETE", "/api/retention/policies/"+pol90.ID, nil); delRec.Code != http.StatusOK {
		t.Fatalf("DELETE policy 90d = %d: %s", delRec.Code, delRec.Body.String())
	}
	listRec := env.do(&env.adminA, "GET", "/api/retention/policies", nil)
	if strings.Contains(listRec.Body.String(), pol90.ID) {
		t.Fatalf("deleted policy %s still listed in GET /api/retention/policies", pol90.ID)
	}
	prevAfterDel := env.do(&env.adminA, "GET", "/api/retention/preview", nil)
	if _, exists := decodePreviewItems(t, prevAfterDel.Body.Bytes())[pol90.ID]; exists {
		t.Fatalf("deleted policy %s still appears in retention preview", pol90.ID)
	}
}

func TestRetentionDualControlAndDisposalAuthorityGatingIntegration(t *testing.T) {
	env := setupGovernanceEnv(t)
	ctx := context.Background()

	// Seed one non-official old app (400d) and one official decided old app (400d).
	oldAt := time.Now().UTC().Add(-400 * 24 * time.Hour)
	for _, tc := range []struct {
		ref    string
		status string
	}{
		{"AUTH-SUB-1", "submitted"},
		{"AUTH-DEC-1", "decided"},
	} {
		id := db.NewUUIDv7()
		sealed, _ := env.crypto.SealField(ctx, env.orgID, "applications", "applicant_name", id, "Person "+tc.ref)
		if _, err := env.pool.Exec(ctx, `
			INSERT INTO applications (id, organisation_id, reference, applicant_name, status, priority, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, 'normal', $6, $6)
		`, id, env.orgID, tc.ref, sealed, tc.status, oldAt); err != nil {
			t.Fatalf("insert app %s: %v", tc.ref, err)
		}
	}

	// 1. Drafting a purge policy without any disposal authority signoff -> 409 SIGN_OFF_REQUIRED.
	noSign := env.do(&env.adminA, "POST", "/api/retention/policies", map[string]any{
		"resourceType":       "application",
		"retentionDays":      365,
		"action":             "purge",
		"jurisdiction":       "nsw",
		"authorityReference": "GA39-2026",
	})
	if noSign.Code != http.StatusConflict || !strings.Contains(noSign.Body.String(), "SIGN_OFF_REQUIRED") {
		t.Fatalf("purge without signoff = %d: %s, want 409 SIGN_OFF_REQUIRED", noSign.Code, noSign.Body.String())
	}

	// 2. Signing disposal authority as permanent -> drafting purge fails 409 PERMANENT_CLASS.
	permSign := env.do(&env.adminA, "POST", "/api/retention/disposal-authorities", map[string]any{
		"jurisdiction":       "nsw",
		"disposalClass":      "application_matter",
		"authorityReference": "GA39-PERM",
		"permanent":          true,
	})
	if permSign.Code != http.StatusOK {
		t.Fatalf("sign permanent authority = %d: %s", permSign.Code, permSign.Body.String())
	}
	permPurge := env.do(&env.adminA, "POST", "/api/retention/policies", map[string]any{
		"resourceType":       "application",
		"retentionDays":      365,
		"action":             "purge",
		"jurisdiction":       "nsw",
		"authorityReference": "GA39-PERM",
	})
	if permPurge.Code != http.StatusConflict || !strings.Contains(permPurge.Body.String(), "PERMANENT_CLASS") {
		t.Fatalf("purge against permanent authority = %d: %s, want 409 PERMANENT_CLASS", permPurge.Code, permPurge.Body.String())
	}

	// 3. Supersede with non-permanent authority (min 365d, ref GA39-2026).
	if rec := env.do(&env.adminA, "POST", "/api/retention/disposal-authorities", map[string]any{
		"jurisdiction":         "nsw",
		"disposalClass":        "application_matter",
		"authorityReference":   "GA39-2026",
		"permanent":            false,
		"minimumRetentionDays": 365,
	}); rec.Code != http.StatusOK {
		t.Fatalf("sign non-permanent authority = %d: %s", rec.Code, rec.Body.String())
	}

	// Wrong authority ref -> 409 AUTHORITY_REQUIRED; below min retention days -> 409 BELOW_SIGNED_MINIMUM.
	if rec := env.do(&env.adminA, "POST", "/api/retention/policies", map[string]any{
		"resourceType":       "application",
		"retentionDays":      365,
		"action":             "purge",
		"jurisdiction":       "nsw",
		"authorityReference": "GA39-WRONG",
	}); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "AUTHORITY_REQUIRED") {
		t.Fatalf("wrong authority ref = %d: %s, want 409 AUTHORITY_REQUIRED", rec.Code, rec.Body.String())
	}
	if rec := env.do(&env.adminA, "POST", "/api/retention/policies", map[string]any{
		"resourceType":       "application",
		"retentionDays":      180,
		"action":             "purge",
		"jurisdiction":       "nsw",
		"authorityReference": "GA39-2026",
	}); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "BELOW_SIGNED_MINIMUM") {
		t.Fatalf("below minimum retention days = %d: %s, want 409 BELOW_SIGNED_MINIMUM", rec.Code, rec.Body.String())
	}

	// 4. Draft valid purge policy by adminA.
	draftRec := env.do(&env.adminA, "POST", "/api/retention/policies", map[string]any{
		"resourceType":       "application",
		"retentionDays":      365,
		"action":             "purge",
		"jurisdiction":       "nsw",
		"authorityReference": "GA39-2026",
	})
	if draftRec.Code != http.StatusOK {
		t.Fatalf("draft valid purge = %d: %s", draftRec.Code, draftRec.Body.String())
	}
	var draft struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(draftRec.Body.Bytes(), &draft)

	// Same person (adminA) CANNOT approve/activate their own policy (separation of duties!).
	if rec := env.do(&env.adminA, "POST", "/api/retention/policies/"+draft.ID+"/activate", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("same-actor purge activation = %d, want 403", rec.Code)
	}

	// If authority is superseded to permanent BEFORE adminB activates, activation MUST be refused (409 PERMANENT_CLASS).
	if rec := env.do(&env.adminA, "POST", "/api/retention/disposal-authorities", map[string]any{
		"jurisdiction":       "nsw",
		"disposalClass":      "application_matter",
		"authorityReference": "GA39-PERM-2",
		"permanent":          true,
	}); rec.Code != http.StatusOK {
		t.Fatalf("supersede permanent = %d", rec.Code)
	}
	if rec := env.do(&env.adminB, "POST", "/api/retention/policies/"+draft.ID+"/activate", nil); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "PERMANENT_CLASS") {
		t.Fatalf("activate after permanent supersession = %d: %s, want 409 PERMANENT_CLASS", rec.Code, rec.Body.String())
	}

	// Re-sign non-permanent GA39-2026, then adminB activates cleanly!
	if rec := env.do(&env.adminA, "POST", "/api/retention/disposal-authorities", map[string]any{
		"jurisdiction":         "nsw",
		"disposalClass":        "application_matter",
		"authorityReference":   "GA39-2026",
		"permanent":            false,
		"minimumRetentionDays": 365,
	}); rec.Code != http.StatusOK {
		t.Fatalf("re-sign GA39-2026 = %d", rec.Code)
	}
	if rec := env.do(&env.adminB, "POST", "/api/retention/policies/"+draft.ID+"/activate", nil); rec.Code != http.StatusOK {
		t.Fatalf("adminB activate purge = %d: %s", rec.Code, rec.Body.String())
	}

	// With active purge + signed authority, both submitted and decided apps are due (due=2, protectedOfficial=0).
	prevActive := decodePreviewItems(t, env.do(&env.adminA, "GET", "/api/retention/preview", nil).Body.Bytes())[draft.ID]
	if prevActive.Blocked != nil || prevActive.Due != 2 || prevActive.ProtectedOfficial != 0 {
		t.Fatalf("active purge preview = %+v, want unblocked due=2 protectedOfficial=0", prevActive)
	}

	// 5. Also verify an anonymise policy WITHOUT disposal authority protects official ('decided') records.
	anonRec := env.do(&env.adminA, "POST", "/api/retention/policies", map[string]any{
		"resourceType":  "application",
		"retentionDays": 365,
		"action":        "anonymise",
		"jurisdiction":  "vic", // no VIC signoff
	})
	var anon struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(anonRec.Body.Bytes(), &anon)
	if rec := env.do(&env.adminB, "POST", "/api/retention/policies/"+anon.ID+"/activate", nil); rec.Code != http.StatusOK {
		t.Fatalf("activate anonymise = %d", rec.Code)
	}
	prevAnon := decodePreviewItems(t, env.do(&env.adminA, "GET", "/api/retention/preview", nil).Body.Bytes())[anon.ID]
	if prevAnon.Blocked != nil || prevAnon.Due != 1 || prevAnon.ProtectedOfficial != 1 {
		t.Fatalf("anonymise without authority = %+v, want due=1 protectedOfficial=1", prevAnon)
	}

	// 6. Superseding signoff AFTER activation blocks active purge immediately in preview!
	if rec := env.do(&env.adminA, "POST", "/api/retention/disposal-authorities", map[string]any{
		"jurisdiction":         "nsw",
		"disposalClass":        "application_matter",
		"authorityReference":   "GA39-2027-NEW",
		"permanent":            false,
		"minimumRetentionDays": 365,
	}); rec.Code != http.StatusOK {
		t.Fatalf("supersede authority ref = %d", rec.Code)
	}
	prevMismatch := decodePreviewItems(t, env.do(&env.adminA, "GET", "/api/retention/preview", nil).Body.Bytes())[draft.ID]
	if prevMismatch.Blocked == nil || *prevMismatch.Blocked != "authority_mismatch" || prevMismatch.Due != 0 {
		t.Fatalf("post-supersession mismatch preview = %+v, want blocked=authority_mismatch due=0", prevMismatch)
	}

	// 7. Defense-in-depth DB check: if created_by_user_id == approved_by_user_id or approved_by_user_id IS NULL, preview blocks!
	sameActorID := db.NewUUIDv7()
	unapprovedID := db.NewUUIDv7()
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO retention_policies (
			id, organisation_id, resource_type, disposal_class, jurisdiction,
			retention_days, action, disposal_authority_ref, active, created_by_user_id, approved_by_user_id
		) VALUES
			($1, $3, 'application', 'application_matter', 'nsw', 365, 'anonymise', NULL, true, $4, $4),
			($2, $3, 'application', 'application_matter', 'nsw', 365, 'anonymise', NULL, true, $4, NULL)
	`, sameActorID, unapprovedID, env.orgID, env.adminA.userID); err != nil {
		t.Fatalf("insert tampered policies: %v", err)
	}
	prevTampered := decodePreviewItems(t, env.do(&env.adminA, "GET", "/api/retention/preview", nil).Body.Bytes())
	if it := prevTampered[sameActorID]; it.Blocked == nil || *it.Blocked != "same_actor" || it.Due != 0 {
		t.Fatalf("same-actor active policy preview = %+v, want blocked=same_actor due=0", it)
	}
	if it := prevTampered[unapprovedID]; it.Blocked == nil || *it.Blocked != "not_approved" || it.Due != 0 {
		t.Fatalf("unapproved active policy preview = %+v, want blocked=not_approved due=0", it)
	}
}

func TestRetentionLegalHoldCreationReleaseAndBlockingIntegration(t *testing.T) {
	env := setupGovernanceEnv(t)
	ctx := context.Background()

	oldAt := time.Now().UTC().Add(-400 * 24 * time.Hour)
	softDeletedAt := time.Now().UTC().Add(-45 * 24 * time.Hour) // older than HardDeleteGraceDays (30d)

	appID := db.NewUUIDv7()
	sealedName, _ := env.crypto.SealField(ctx, env.orgID, "applications", "applicant_name", appID, "Held Applicant")
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO applications (id, organisation_id, reference, applicant_name, status, priority, created_at, updated_at)
		VALUES ($1, $2, 'HOLD-APP-1', $3, 'submitted', 'normal', $4, $4)
	`, appID, env.orgID, sealedName, oldAt); err != nil {
		t.Fatalf("insert app: %v", err)
	}

	// Second soft-deleted application past HardDeleteGraceDays to test hardDeleteDue blocking.
	softAppID := db.NewUUIDv7()
	sealedSoft, _ := env.crypto.SealField(ctx, env.orgID, "applications", "applicant_name", softAppID, "Soft Deleted")
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO applications (id, organisation_id, reference, applicant_name, status, priority, created_at, updated_at, deleted_at)
		VALUES ($1, $2, 'HOLD-APP-SOFT', $3, 'submitted', 'normal', $4, $4, $5)
	`, softAppID, env.orgID, sealedSoft, oldAt, softDeletedAt); err != nil {
		t.Fatalf("insert soft-deleted app: %v", err)
	}

	// Child evidence attached to appID.
	evID := db.NewUUIDv7()
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO evidence (
			id, organisation_id, application_id, file_name, declared_content_type,
			size_bytes, status, created_at, updated_at
		) VALUES ($1, $2, $3, 'letter.pdf', 'application/pdf', 1024, 'clean', $4, $4)
	`, evID, env.orgID, appID, oldAt); err != nil {
		t.Fatalf("insert evidence: %v", err)
	}

	// Sign disposal authority for both application_matter and supporting_evidence, then activate purge policies.
	for _, dc := range []string{"application_matter", "supporting_evidence"} {
		if rec := env.do(&env.adminA, "POST", "/api/retention/disposal-authorities", map[string]any{
			"jurisdiction":         "nsw",
			"disposalClass":        dc,
			"authorityReference":   "GA39-HOLD",
			"permanent":            false,
			"minimumRetentionDays": 365,
		}); rec.Code != http.StatusOK {
			t.Fatalf("sign authority %s = %d: %s", dc, rec.Code, rec.Body.String())
		}
	}

	activatePurge := func(rt string) string {
		draftRec := env.do(&env.adminA, "POST", "/api/retention/policies", map[string]any{
			"resourceType":       rt,
			"retentionDays":      365,
			"action":             "purge",
			"jurisdiction":       "nsw",
			"authorityReference": "GA39-HOLD",
		})
		if draftRec.Code != http.StatusOK {
			t.Fatalf("draft %s purge = %d: %s", rt, draftRec.Code, draftRec.Body.String())
		}
		var d struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(draftRec.Body.Bytes(), &d)
		if rec := env.do(&env.adminB, "POST", "/api/retention/policies/"+d.ID+"/activate", nil); rec.Code != http.StatusOK {
			t.Fatalf("activate %s purge = %d: %s", rt, rec.Code, rec.Body.String())
		}
		return d.ID
	}
	appPolID := activatePurge("application")
	evPolID := activatePurge("evidence")

	// 1. Before any holds: app due=1, hardDeleteDue=1; evidence due=1.
	prev0 := decodePreviewItems(t, env.do(&env.adminA, "GET", "/api/retention/preview", nil).Body.Bytes())
	if prev0[appPolID].Due != 1 || prev0[appPolID].HardDeleteDue != 1 || prev0[evPolID].Due != 1 {
		t.Fatalf("before hold preview: app=%+v ev=%+v", prev0[appPolID], prev0[evPolID])
	}

	// 2. Place legal hold on appID AND softAppID: blocks app due, app hardDeleteDue, AND cascading child evidence due!
	holdAppRec := env.do(&env.adminA, "POST", "/api/retention/holds", map[string]any{
		"resourceType": "application",
		"resourceId":   appID,
		"reason":       "Active tribunal review",
	})
	if holdAppRec.Code != http.StatusOK {
		t.Fatalf("place app hold = %d: %s", holdAppRec.Code, holdAppRec.Body.String())
	}
	var holdApp struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(holdAppRec.Body.Bytes(), &holdApp)

	holdSoftRec := env.do(&env.adminA, "POST", "/api/retention/holds", map[string]any{
		"resourceType": "application",
		"resourceId":   softAppID,
		"reason":       "Preserve soft-deleted file for audit",
	})
	if holdSoftRec.Code != http.StatusOK {
		t.Fatalf("place softApp hold = %d: %s", holdSoftRec.Code, holdSoftRec.Body.String())
	}
	var holdSoft struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(holdSoftRec.Body.Bytes(), &holdSoft)

	prevHeld := decodePreviewItems(t, env.do(&env.adminA, "GET", "/api/retention/preview", nil).Body.Bytes())
	if prevHeld[appPolID].Due != 0 || prevHeld[appPolID].HardDeleteDue != 0 || prevHeld[evPolID].Due != 0 {
		t.Fatalf("while held preview must be 0 everywhere: app=%+v ev=%+v", prevHeld[appPolID], prevHeld[evPolID])
	}

	// 3. Release both holds: counts return to 1; releasing again fails 403.
	if rec := env.do(&env.adminA, "DELETE", "/api/retention/holds/"+holdApp.ID, nil); rec.Code != http.StatusOK {
		t.Fatalf("release app hold = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := env.do(&env.adminA, "DELETE", "/api/retention/holds/"+holdApp.ID, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("double-release hold = %d, want 403", rec.Code)
	}
	if rec := env.do(&env.adminA, "DELETE", "/api/retention/holds/"+holdSoft.ID, nil); rec.Code != http.StatusOK {
		t.Fatalf("release soft hold = %d: %s", rec.Code, rec.Body.String())
	}
	prevReleased := decodePreviewItems(t, env.do(&env.adminA, "GET", "/api/retention/preview", nil).Body.Bytes())
	if prevReleased[appPolID].Due != 1 || prevReleased[appPolID].HardDeleteDue != 1 || prevReleased[evPolID].Due != 1 {
		t.Fatalf("after release preview should restore due=1: app=%+v ev=%+v", prevReleased[appPolID], prevReleased[evPolID])
	}

	// 4. Child evidence legal hold MUST ALSO block parent application disposal preview!
	holdEvRec := env.do(&env.adminA, "POST", "/api/retention/holds", map[string]any{
		"resourceType": "evidence",
		"resourceId":   evID,
		"reason":       "Evidence disputed",
	})
	if holdEvRec.Code != http.StatusOK {
		t.Fatalf("place evidence hold = %d: %s", holdEvRec.Code, holdEvRec.Body.String())
	}
	var holdEv struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(holdEvRec.Body.Bytes(), &holdEv)

	prevEvHeld := decodePreviewItems(t, env.do(&env.adminA, "GET", "/api/retention/preview", nil).Body.Bytes())
	if prevEvHeld[appPolID].Due != 0 || prevEvHeld[evPolID].Due != 0 {
		t.Fatalf("child evidence hold must block both parent app & evidence: app=%+v ev=%+v", prevEvHeld[appPolID], prevEvHeld[evPolID])
	}
	if rec := env.do(&env.adminA, "DELETE", "/api/retention/holds/"+holdEv.ID, nil); rec.Code != http.StatusOK {
		t.Fatalf("release evidence hold = %d", rec.Code)
	}

	// 5. Open rights request ('received') also blocks disposal preview for the application and its evidence.
	today := env.handler.todayCalendarDate()
	rrRec := env.do(&env.adminA, "POST", "/api/rights-requests", map[string]any{
		"requestType":      "access",
		"receivedOn":       today,
		"applicationId":    appID,
		"requesterContact": "held@example.test",
	})
	if rrRec.Code != http.StatusCreated {
		t.Fatalf("create rights request = %d: %s", rrRec.Code, rrRec.Body.String())
	}
	prevRR := decodePreviewItems(t, env.do(&env.adminA, "GET", "/api/retention/preview", nil).Body.Bytes())
	if prevRR[appPolID].Due != 0 || prevRR[evPolID].Due != 0 {
		t.Fatalf("open rights request must block disposal preview: app=%+v ev=%+v", prevRR[appPolID], prevRR[evPolID])
	}
}

func TestRetentionCrossTenantIsolationIntegration(t *testing.T) {
	envA := setupGovernanceEnv(t)
	envB := setupGovernanceEnv(t)
	ctx := context.Background()

	oldAt := time.Now().UTC().Add(-400 * 24 * time.Hour)
	seedOldApp := func(env *testEnv, ref string) string {
		id := db.NewUUIDv7()
		sealed, err := env.crypto.SealField(ctx, env.orgID, "applications", "applicant_name", id, "Tenant "+ref)
		if err != nil {
			t.Fatalf("seal name: %v", err)
		}
		if _, err := env.pool.Exec(ctx, `
			INSERT INTO applications (id, organisation_id, reference, applicant_name, status, priority, created_at, updated_at)
			VALUES ($1, $2, $3, $4, 'submitted', 'normal', $5, $5)
		`, id, env.orgID, ref, sealed, oldAt); err != nil {
			t.Fatalf("insert app %s: %v", ref, err)
		}
		return id
	}
	appA := seedOldApp(envA, "ISO-ORG-A")
	appB := seedOldApp(envB, "ISO-ORG-B")

	// Org A signs authority, drafts a pending policy AND activates another policy, and places a legal hold.
	if rec := envA.do(&envA.adminA, "POST", "/api/retention/disposal-authorities", map[string]any{
		"jurisdiction":         "nsw",
		"disposalClass":        "application_matter",
		"authorityReference":   "GA39-ORGA",
		"permanent":            false,
		"minimumRetentionDays": 365,
	}); rec.Code != http.StatusOK {
		t.Fatalf("Org A sign authority = %d: %s", rec.Code, rec.Body.String())
	}

	draftARec := envA.do(&envA.adminA, "POST", "/api/retention/policies", map[string]any{
		"resourceType":       "application",
		"retentionDays":      365,
		"action":             "purge",
		"jurisdiction":       "nsw",
		"authorityReference": "GA39-ORGA",
	})
	var draftA struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(draftARec.Body.Bytes(), &draftA)

	activeARec := envA.do(&envA.adminA, "POST", "/api/retention/policies", map[string]any{
		"resourceType":       "application",
		"retentionDays":      365,
		"action":             "purge",
		"jurisdiction":       "nsw",
		"authorityReference": "GA39-ORGA",
	})
	var activeA struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(activeARec.Body.Bytes(), &activeA)
	if rec := envA.do(&envA.adminB, "POST", "/api/retention/policies/"+activeA.ID+"/activate", nil); rec.Code != http.StatusOK {
		t.Fatalf("Org A activate = %d", rec.Code)
	}

	holdARec := envA.do(&envA.adminA, "POST", "/api/retention/holds", map[string]any{
		"resourceType": "application",
		"resourceId":   appA,
		"reason":       "Org A legal hold",
	})
	if holdARec.Code != http.StatusOK {
		t.Fatalf("Org A hold = %d: %s", holdARec.Code, holdARec.Body.String())
	}
	var holdA struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(holdARec.Body.Bytes(), &holdA)

	// Org B MUST NOT see Org A's policies, authorities, legal holds, or previews.
	if body := envB.do(&envB.adminA, "GET", "/api/retention/policies", nil).Body.String(); strings.Contains(body, draftA.ID) || strings.Contains(body, activeA.ID) {
		t.Fatalf("Org B leaked Org A policies: %s", body)
	}
	if body := envB.do(&envB.adminA, "GET", "/api/retention/disposal-authorities", nil).Body.String(); strings.Contains(body, "GA39-ORGA") {
		t.Fatalf("Org B leaked Org A disposal authorities: %s", body)
	}
	if body := envB.do(&envB.adminA, "GET", "/api/retention/holds", nil).Body.String(); strings.Contains(body, holdA.ID) || strings.Contains(body, appA) {
		t.Fatalf("Org B leaked Org A legal holds: %s", body)
	}
	if body := envB.do(&envB.adminA, "GET", "/api/retention/preview", nil).Body.String(); strings.Contains(body, activeA.ID) {
		t.Fatalf("Org B leaked Org A preview: %s", body)
	}

	// Org B CANNOT activate or delete Org A's policies.
	if rec := envB.do(&envB.adminB, "POST", "/api/retention/policies/"+draftA.ID+"/activate", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("Org B cross-tenant activate = %d, want 403", rec.Code)
	}
	_ = envB.do(&envB.adminA, "DELETE", "/api/retention/policies/"+activeA.ID, nil)
	var stillActive bool
	if err := envA.pool.QueryRow(ctx, `SELECT active FROM retention_policies WHERE id = $1 AND deleted_at IS NULL`, activeA.ID).Scan(&stillActive); err != nil || !stillActive {
		t.Fatalf("Org B DELETE affected Org A policy: err=%v stillActive=%v", err, stillActive)
	}

	// Org B CANNOT place a legal hold on Org A's application (404) or release Org A's hold (403).
	if rec := envB.do(&envB.adminA, "POST", "/api/retention/holds", map[string]any{
		"resourceType": "application",
		"resourceId":   appA,
		"reason":       "Cross-tenant hold attempt",
	}); rec.Code != http.StatusNotFound {
		t.Fatalf("Org B cross-tenant hold placement = %d, want 404", rec.Code)
	}
	if rec := envB.do(&envB.adminA, "DELETE", "/api/retention/holds/"+holdA.ID, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("Org B cross-tenant hold release = %d, want 403", rec.Code)
	}

	// Org B activates its own policy: preview counts ONLY Org B's appB (due=1), completely isolated from Org A's appA and holds.
	if rec := envB.do(&envB.adminA, "POST", "/api/retention/disposal-authorities", map[string]any{
		"jurisdiction":         "nsw",
		"disposalClass":        "application_matter",
		"authorityReference":   "GA39-ORGB",
		"permanent":            false,
		"minimumRetentionDays": 365,
	}); rec.Code != http.StatusOK {
		t.Fatalf("Org B sign authority = %d", rec.Code)
	}
	polBRec := envB.do(&envB.adminA, "POST", "/api/retention/policies", map[string]any{
		"resourceType":       "application",
		"retentionDays":      365,
		"action":             "purge",
		"jurisdiction":       "nsw",
		"authorityReference": "GA39-ORGB",
	})
	var polB struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(polBRec.Body.Bytes(), &polB)
	if rec := envB.do(&envB.adminB, "POST", "/api/retention/policies/"+polB.ID+"/activate", nil); rec.Code != http.StatusOK {
		t.Fatalf("Org B activate = %d", rec.Code)
	}

	prevB := decodePreviewItems(t, envB.do(&envB.adminA, "GET", "/api/retention/preview", nil).Body.Bytes())
	if len(prevB) != 1 || prevB[polB.ID].Due != 1 {
		t.Fatalf("Org B preview = %+v, want only polB with due=1 (appB=%s)", prevB, appB)
	}
	prevA := decodePreviewItems(t, envA.do(&envA.adminA, "GET", "/api/retention/preview", nil).Body.Bytes())
	if len(prevA) != 1 || prevA[activeA.ID].Due != 0 {
		t.Fatalf("Org A preview = %+v, want only activeA with due=0 (held)", prevA)
	}
}
