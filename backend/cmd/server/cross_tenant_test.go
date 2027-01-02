package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/config"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
	"github.com/jusso-dev/BlakPath/backend/internal/tenantcrypto"
)

const (
	defaultCrossTenantDSN = "postgres://blakpath:blakpath@127.0.0.1:5432/blakpath"
	crossTenantOrigin     = "http://localhost:3000"
	crossTenantAuthSecret = "cross-tenant-test-secret-0123456789abcdef"
	crossTenantPassword   = "BlakPath-CrossTenant-Test!2026"
)

type crossTenantOrgFixtures struct {
	OrgID                  string
	OrgSlug                string
	Canary                 string
	AdminUserID            string
	AdminEmail             string
	AdminMembershipID      string
	RoleID                 string
	TeamID                 string
	ClientID               string
	AppID                  string
	AppReference           string
	FamilyLinkID           string
	ReviewID               string
	DecisionID             string
	EvidenceID             string
	MeetingID              string
	CalendarEventID        string
	TaskID                 string
	FormID                 string
	ConsentID              string
	RightsRequestID        string
	RightsRequestVersion   string
	WebhookID              string
	APIKeyID               string
	RetentionPolicyID      string
	LegalHoldID            string
	ImportJobID            string
	CorrespondenceTmplID   string
	AuditEventID           string
	AllForbiddenSubstrings []string
}

func openCrossTenantTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = defaultCrossTenantDSN
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	pool, err := db.NewPool(ctx, &config.Config{
		DatabaseURL:     dsn,
		DatabasePoolMax: 6,
	}, db.RoleWeb)
	if err != nil {
		t.Skipf("Postgres not reachable at %s: %v", dsn, err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func ensureCrossTenantPermissions(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	for _, perm := range permissions.AllPermissions {
		def := permissions.PermissionCatalog[perm]
		if _, err := pool.Exec(ctx, `
			INSERT INTO permissions (key, description, category, created_at, updated_at)
			VALUES ($1, $2, $3, now(), now())
			ON CONFLICT (key) DO NOTHING
		`, string(def.Key), def.Description, string(def.Category)); err != nil {
			t.Fatalf("seed permission %s: %v", def.Key, err)
		}
	}
}

func seedTenantAdmin(
	t *testing.T,
	pool *pgxpool.Pool,
	label string,
	suffix string,
	passwordHash string,
) (orgID, orgSlug, canary, userID, email, membershipID, roleID string) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()

	orgID = db.NewUUIDv7()
	canary = fmt.Sprintf("canary-%s-%s", label, suffix)
	orgSlug = fmt.Sprintf("ct-%s-%s", label, suffix)

	if _, err := pool.Exec(ctx, `
		INSERT INTO organisations (id, legal_name, trading_name, organisation_type, slug, status, region, public_applications_open, created_at, updated_at)
		VALUES ($1, $2, $3, 'ACCO', $4, 'active', 'ap-southeast-2', true, $5, $5)
	`, orgID, "Organisation "+canary, "Org "+canary, orgSlug, now); err != nil {
		t.Fatalf("insert org %s: %v", label, err)
	}

	if _, err := pool.Exec(ctx, `
		INSERT INTO organisation_settings (id, organisation_id, staff_idle_timeout_seconds, created_at, updated_at)
		VALUES ($1, $2, 2700, $3, $3)
	`, db.NewUUIDv7(), orgID, now); err != nil {
		t.Fatalf("insert organisation_settings %s: %v", label, err)
	}

	roleID = db.NewUUIDv7()
	if _, err := pool.Exec(ctx, `
		INSERT INTO roles (id, organisation_id, slug, name, description, is_system, created_at, updated_at)
		VALUES ($1, $2, 'ct-full-admin', $3, 'Cross-tenant test full admin role', false, $4, $4)
	`, roleID, orgID, "Full Admin "+canary, now); err != nil {
		t.Fatalf("insert role %s: %v", label, err)
	}
	for _, perm := range permissions.AllPermissions {
		if _, err := pool.Exec(ctx, `
			INSERT INTO role_permissions (id, role_id, permission_key, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $4)
			ON CONFLICT DO NOTHING
		`, db.NewUUIDv7(), roleID, string(perm), now); err != nil {
			t.Fatalf("insert role_permission %s for %s: %v", perm, label, err)
		}
	}

	userID = db.NewUUIDv7()
	email = fmt.Sprintf("admin-%s-%s@example.test", label, suffix)
	if _, err := pool.Exec(ctx, `
		INSERT INTO users (id, name, email, email_verified, is_platform_operator, two_factor_enabled, created_at, updated_at)
		VALUES ($1, $2, $3, true, false, false, $4, $4)
	`, userID, "Admin "+canary, email, now); err != nil {
		t.Fatalf("insert user %s: %v", label, err)
	}

	if _, err := pool.Exec(ctx, `
		INSERT INTO accounts (id, user_id, provider_id, account_id, password, created_at, updated_at)
		VALUES ($1, $2, 'credential', $2, $3, $4, $4)
	`, db.NewUUIDv7(), userID, passwordHash, now); err != nil {
		t.Fatalf("insert credential account %s: %v", label, err)
	}

	// Register a passkey so RequireStaffMFA passes cleanly while /api/auth/sign-in/email
	// issues a real session cookie without TOTP redirect.
	if _, err := pool.Exec(ctx, `
		INSERT INTO passkeys (id, name, user_id, credential_id, public_key, counter, backed_up, created_at, updated_at)
		VALUES ($1, 'Test Passkey', $2, $3, 'cGtleQ==', 0, false, $4, $4)
	`, db.NewUUIDv7(), userID, fmt.Sprintf("pk-%s-%s", label, suffix), now); err != nil {
		t.Fatalf("insert passkey %s: %v", label, err)
	}

	membershipID = db.NewUUIDv7()
	if _, err := pool.Exec(ctx, `
		INSERT INTO memberships (id, organisation_id, user_id, status, created_at, updated_at)
		VALUES ($1, $2, $3, 'active', $4, $4)
	`, membershipID, orgID, userID, now); err != nil {
		t.Fatalf("insert membership %s: %v", label, err)
	}

	if _, err := pool.Exec(ctx, `
		INSERT INTO membership_roles (id, membership_id, role_id, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $4)
	`, db.NewUUIDv7(), membershipID, roleID, now); err != nil {
		t.Fatalf("insert membership_role %s: %v", label, err)
	}

	return orgID, orgSlug, canary, userID, email, membershipID, roleID
}

func seedOrgBResources(
	t *testing.T,
	pool *pgxpool.Pool,
	tcSvc *tenantcrypto.Service,
	f *crossTenantOrgFixtures,
) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	orgID := f.OrgID
	canary := f.Canary
	userID := f.AdminUserID

	// Team + team membership
	f.TeamID = db.NewUUIDv7()
	if _, err := pool.Exec(ctx, `
		INSERT INTO teams (id, organisation_id, slug, name, description, created_at, updated_at)
		VALUES ($1, $2, 'orgb-team', $3, $4, $5, $5)
	`, f.TeamID, orgID, "Team "+canary, "Team description "+canary, now); err != nil {
		t.Fatalf("insert orgB team: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO team_memberships (id, organisation_id, team_id, user_id, role, created_at)
		VALUES ($1, $2, $3, $4, 'lead', $5)
	`, db.NewUUIDv7(), orgID, f.TeamID, userID, now); err != nil {
		t.Fatalf("insert orgB team_membership: %v", err)
	}

	// Client (plaintext personal fields on purpose so any leak is never masked by decryption failure)
	f.ClientID = db.NewUUIDv7()
	if _, err := pool.Exec(ctx, `
		INSERT INTO clients (id, organisation_id, display_name, notes, assigned_team_id, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $6)
	`, f.ClientID, orgID, "Client "+canary, "Client notes "+canary, f.TeamID, now); err != nil {
		t.Fatalf("insert orgB client: %v", err)
	}

	// Application (in_committee so intake/family-link/review/decision/evidence routes are all live)
	f.AppID = db.NewUUIDv7()
	f.AppReference = fmt.Sprintf("APP-2026-%s", strings.ToUpper(f.AppID[len(f.AppID)-6:]))
	if _, err := pool.Exec(ctx, `
		INSERT INTO applications (
			id, organisation_id, reference, applicant_user_id, applicant_name,
			status, priority, current_assignee_user_id, client_id, created_by_user_id,
			created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, 'in_committee', 'normal', $4, $6, $4, $7, $7)
	`, f.AppID, orgID, f.AppReference, userID, "Applicant "+canary, f.ClientID, now); err != nil {
		t.Fatalf("insert orgB application: %v", err)
	}

	// Family link
	f.FamilyLinkID = db.NewUUIDv7()
	if _, err := pool.Exec(ctx, `
		INSERT INTO family_links (
			id, organisation_id, application_id, requested_by_user_id,
			relationship, relative_name, community, notes, status, created_at, updated_at
		) VALUES ($1, $2, $3, $4, 'Grandparent', $5, $6, $7, 'requested', $8, $8)
	`, f.FamilyLinkID, orgID, f.AppID, userID, "Relative "+canary, "Community "+canary, "Family note "+canary, now); err != nil {
		t.Fatalf("insert orgB family_link: %v", err)
	}

	// Review
	f.ReviewID = db.NewUUIDv7()
	if _, err := pool.Exec(ctx, `
		INSERT INTO reviews (
			id, organisation_id, application_id, reviewer_user_id, status, content, created_at, updated_at
		) VALUES ($1, $2, $3, $4, 'draft', $5, $6, $6)
	`, f.ReviewID, orgID, f.AppID, userID, "Review content "+canary, now); err != nil {
		t.Fatalf("insert orgB review: %v", err)
	}

	// Decision
	f.DecisionID = db.NewUUIDv7()
	if _, err := pool.Exec(ctx, `
		INSERT INTO decisions (
			id, organisation_id, application_id, proposed_by_user_id,
			proposed_outcome, rationale, status, created_at, updated_at
		) VALUES ($1, $2, $3, $4, 'confirmed', $5, 'proposed', $6, $6)
	`, f.DecisionID, orgID, f.AppID, userID, "Decision rationale "+canary, now); err != nil {
		t.Fatalf("insert orgB decision: %v", err)
	}

	// Evidence (clean)
	f.EvidenceID = db.NewUUIDv7()
	if _, err := pool.Exec(ctx, `
		INSERT INTO evidence (
			id, organisation_id, application_id, uploaded_by_user_id,
			file_name, declared_content_type, size_bytes, status, evidence_key,
			created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, 'application/pdf', 1024, 'clean', $6, $7, $7)
	`, f.EvidenceID, orgID, f.AppID, userID, canary+".pdf", orgID+"/fixtures/"+canary+".pdf", now); err != nil {
		t.Fatalf("insert orgB evidence: %v", err)
	}

	// Meeting
	f.MeetingID = db.NewUUIDv7()
	if _, err := pool.Exec(ctx, `
		INSERT INTO meetings (
			id, organisation_id, title, scheduled_start, scheduled_end, location,
			status, minutes, created_by_user_id, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, 'scheduled', $7, $8, $9, $9)
	`, f.MeetingID, orgID, "Meeting "+canary, now.Add(24*time.Hour), now.Add(26*time.Hour), "Boardroom "+canary, "Minutes "+canary, userID, now); err != nil {
		t.Fatalf("insert orgB meeting: %v", err)
	}

	// Calendar event
	f.CalendarEventID = db.NewUUIDv7()
	if _, err := pool.Exec(ctx, `
		INSERT INTO calendar_events (
			id, organisation_id, title, description, location, start_at, end_at,
			created_by_user_id, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $9)
	`, f.CalendarEventID, orgID, "Event "+canary, "Event desc "+canary, "Room "+canary, now.Add(48*time.Hour), now.Add(49*time.Hour), userID, now); err != nil {
		t.Fatalf("insert orgB calendar_event: %v", err)
	}

	// Task
	f.TaskID = db.NewUUIDv7()
	if _, err := pool.Exec(ctx, `
		INSERT INTO tasks (
			id, organisation_id, title, description, status, priority, position,
			assignee_user_id, created_by_user_id, application_id, created_at, updated_at
		) VALUES ($1, $2, $3, $4, 'todo', 'normal', 1000, $5, $5, $6, $7, $7)
	`, f.TaskID, orgID, "Task "+canary, "Task desc "+canary, userID, f.AppID, now); err != nil {
		t.Fatalf("insert orgB task: %v", err)
	}

	// Form
	f.FormID = db.NewUUIDv7()
	if _, err := pool.Exec(ctx, `
		INSERT INTO forms (
			id, organisation_id, title, description, status, fields, created_by_user_id, created_at, updated_at
		) VALUES ($1, $2, $3, $4, 'published', '[]'::jsonb, $5, $6, $6)
	`, f.FormID, orgID, "Form "+canary, "Form desc "+canary, userID, now); err != nil {
		t.Fatalf("insert orgB form: %v", err)
	}

	// Consent record (linked via client_id so DELETE FROM organisations cascades cleanly)
	f.ConsentID = db.NewUUIDv7()
	if _, err := pool.Exec(ctx, `
		INSERT INTO consent_records (
			id, organisation_id, client_id, recorded_by_user_id,
			purpose, status, notes, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, 'granted', $6, $7, $7)
	`, f.ConsentID, orgID, f.ClientID, userID, "Consent purpose "+canary, "Consent notes "+canary, now); err != nil {
		t.Fatalf("insert orgB consent_record: %v", err)
	}

	// Rights request
	f.RightsRequestID = db.NewUUIDv7()
	today := now.Format("2006-01-02")
	due := now.Add(30 * 24 * time.Hour).Format("2006-01-02")
	if err := pool.QueryRow(ctx, `
		INSERT INTO rights_requests (
			id, organisation_id, request_type, status, application_id, client_id,
			requester_name, notes, received_on, due_on, original_due_on,
			recorded_by_user_id, created_at, updated_at
		) VALUES ($1, $2, 'access', 'received', $3, $4, $5, $6, $7::date, $8::date, $8::date, $9, $10, $10)
		RETURNING to_char(version AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')
	`, f.RightsRequestID, orgID, f.AppID, f.ClientID, "Requester "+canary, "Rights notes "+canary, today, due, userID, now).Scan(&f.RightsRequestVersion); err != nil {
		t.Fatalf("insert orgB rights_request: %v", err)
	}

	// Webhook endpoint (secret must satisfy webhook_endpoints_secret_is_ciphertext CHECK)
	f.WebhookID = db.NewUUIDv7()
	tctxB := db.WithTenantContext(ctx, &db.TenantContext{
		OrganisationID: orgID,
		UserID:         userID,
		MembershipID:   f.AdminMembershipID,
	})
	sealedSecret, err := tcSvc.SealField(tctxB, orgID, "webhook_endpoints", "secret", f.WebhookID, "whsec_"+canary)
	if err != nil {
		t.Fatalf("seal orgB webhook secret: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO webhook_endpoints (
			id, organisation_id, url, secret, events, active, created_by_user_id, created_at, updated_at
		) VALUES ($1, $2, $3, $4, '["application.created"]'::jsonb, true, $5, $6, $6)
	`, f.WebhookID, orgID, "https://"+canary+".example.test/hook", sealedSecret, userID, now); err != nil {
		t.Fatalf("insert orgB webhook_endpoint: %v", err)
	}

	// API key
	f.APIKeyID = db.NewUUIDv7()
	if _, err := pool.Exec(ctx, `
		INSERT INTO api_keys (
			id, organisation_id, name, key_hash, prefix, scopes, created_by_user_id, created_at, updated_at
		) VALUES ($1, $2, $3, $4, 'bp_ctb_', '["application:read-any"]'::jsonb, $5, $6, $6)
	`, f.APIKeyID, orgID, "API Key "+canary, crypto.SHA256Hex("bp_ctb_"+canary), userID, now); err != nil {
		t.Fatalf("insert orgB api_key: %v", err)
	}

	// Retention policy
	f.RetentionPolicyID = db.NewUUIDv7()
	if _, err := pool.Exec(ctx, `
		INSERT INTO retention_policies (
			id, organisation_id, resource_type, retention_days, action, active,
			disposal_authority_ref, created_by_user_id, created_at, updated_at
		) VALUES ($1, $2, 'evidence', 2555, 'retain', false, $3, $4, $5, $5)
	`, f.RetentionPolicyID, orgID, "DA-"+canary, userID, now); err != nil {
		t.Fatalf("insert orgB retention_policy: %v", err)
	}

	// Legal hold
	f.LegalHoldID = db.NewUUIDv7()
	if _, err := pool.Exec(ctx, `
		INSERT INTO legal_holds (
			id, organisation_id, resource_type, resource_id, reason, placed_by_user_id, created_at, updated_at
		) VALUES ($1, $2, 'application', $3, $4, $5, $6, $6)
	`, f.LegalHoldID, orgID, f.AppID, "Hold reason "+canary, userID, now); err != nil {
		t.Fatalf("insert orgB legal_hold: %v", err)
	}

	// Import job
	f.ImportJobID = db.NewUUIDv7()
	if _, err := pool.Exec(ctx, `
		INSERT INTO import_jobs (
			id, organisation_id, created_by_user_id, status, total_rows, processed_rows,
			created_count, last_error, created_at, updated_at
		) VALUES ($1, $2, $3, 'completed', 5, 5, 5, $4, $5, $5)
	`, f.ImportJobID, orgID, userID, "Import summary "+canary, now); err != nil {
		t.Fatalf("insert orgB import_job: %v", err)
	}

	// Correspondence template
	f.CorrespondenceTmplID = db.NewUUIDv7()
	if _, err := pool.Exec(ctx, `
		INSERT INTO correspondence_templates (
			id, organisation_id, name, kind, subject_template, body_template,
			active, created_by_user_id, created_at, updated_at
		) VALUES ($1, $2, $3, 'general', $4, $5, true, $6, $7, $7)
	`, f.CorrespondenceTmplID, orgID, "Template "+canary, "Subject "+canary, "Body "+canary, userID, now); err != nil {
		t.Fatalf("insert orgB correspondence_template: %v", err)
	}

	// Audit event owned by orgB (append-only, recorded via audit.RecordAudit)
	ev, err := audit.RecordAudit(tctxB, pool, audit.EventInput{
		Action:       "cross_tenant.fixture_seeded." + canary,
		ResourceType: "application",
		ResourceID:   &f.AppID,
		Result:       audit.ResultSuccess,
		ActorUserID:  &userID,
	})
	if err != nil {
		t.Fatalf("record orgB audit event: %v", err)
	}
	f.AuditEventID = ev.ID

	f.AllForbiddenSubstrings = []string{
		f.Canary,
		f.OrgID,
		f.AppID,
		f.AppReference,
		f.FamilyLinkID,
		f.ReviewID,
		f.DecisionID,
		f.EvidenceID,
		f.MeetingID,
		f.CalendarEventID,
		f.TaskID,
		f.FormID,
		f.ClientID,
		f.TeamID,
		f.ConsentID,
		f.RightsRequestID,
		f.WebhookID,
		f.APIKeyID,
		f.RetentionPolicyID,
		f.LegalHoldID,
		f.ImportJobID,
		f.CorrespondenceTmplID,
		f.AuditEventID,
	}
}

type authedHTTPClient struct {
	t       *testing.T
	handler http.Handler
	cookies []*http.Cookie
}

func (c *authedHTTPClient) do(method, rawPath string, body any, extraHeaders map[string]string) *httptest.ResponseRecorder {
	c.t.Helper()
	var reqBody io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			c.t.Fatalf("marshal request body for %s %s: %v", method, rawPath, err)
		}
		reqBody = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, rawPath, reqBody)
	if method != http.MethodGet && method != http.MethodHead {
		req.Header.Set("Origin", crossTenantOrigin)
		req.Header.Set("Content-Type", "application/json")
	}
	for _, ck := range c.cookies {
		req.AddCookie(ck)
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}

	rec := httptest.NewRecorder()
	c.handler.ServeHTTP(rec, req)

	// Update stored cookies from Set-Cookie headers (ignoring expired cookies).
	for _, sc := range rec.Result().Cookies() {
		if sc.MaxAge < 0 {
			continue
		}
		replaced := false
		for i, existing := range c.cookies {
			if existing.Name == sc.Name {
				c.cookies[i] = sc
				replaced = true
				break
			}
		}
		if !replaced {
			c.cookies = append(c.cookies, sc)
		}
	}
	return rec
}

func signInAndSelectOrg(t *testing.T, handler http.Handler, email, password, orgID string) *authedHTTPClient {
	t.Helper()
	client := &authedHTTPClient{t: t, handler: handler}

	signInRec := client.do(http.MethodPost, "/api/auth/sign-in/email", map[string]any{
		"email":    email,
		"password": password,
	}, nil)
	if signInRec.Code != http.StatusOK {
		t.Fatalf("sign-in for %s failed: status=%d body=%s", email, signInRec.Code, signInRec.Body.String())
	}

	foundSessionCookie := false
	for _, ck := range client.cookies {
		if ck.Name == middleware.SessionCookieDev && ck.Value != "" {
			foundSessionCookie = true
			break
		}
	}
	if !foundSessionCookie {
		t.Fatalf("sign-in for %s did not set %s cookie", email, middleware.SessionCookieDev)
	}

	if orgID != "" {
		activeRec := client.do(http.MethodPost, "/api/organisations/active", map[string]string{
			"organisationId": orgID,
		}, nil)
		if activeRec.Code != http.StatusOK {
			t.Fatalf("set active org %s for %s failed: status=%d body=%s", orgID, email, activeRec.Code, activeRec.Body.String())
		}
	}

	return client
}

func appendSpoofedOrgQuery(rawPath, spoofedOrgID string) string {
	u, err := url.Parse(rawPath)
	if err != nil {
		return rawPath + "?organisationId=" + url.QueryEscape(spoofedOrgID)
	}
	q := u.Query()
	q.Set("organisationId", spoofedOrgID)
	u.RawQuery = q.Encode()
	return u.String()
}

func assertNoOrgBLeak(t *testing.T, label, body string, orgB *crossTenantOrgFixtures) {
	t.Helper()
	for _, forbidden := range orgB.AllForbiddenSubstrings {
		if forbidden != "" && strings.Contains(body, forbidden) {
			t.Errorf("[%s] CROSS-TENANT LEAK: response body contains orgB value %q; body=%s", label, forbidden, body)
		}
	}
}

func TestCrossTenantHTTPIsolationMatrix(t *testing.T) {
	pool := openCrossTenantTestPool(t)
	ctx := context.Background()

	ensureCrossTenantPermissions(t, pool)

	spaDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(spaDir, "index.html"), []byte(`<!doctype html><html><body><div id="root"></div></body></html>`), 0o600); err != nil {
		t.Fatalf("write temp index.html: %v", err)
	}

	cfg := &config.Config{
		Port:                    3000,
		NodeEnv:                 "test",
		AppURL:                  crossTenantOrigin,
		AppRegion:               "ap-southeast-2",
		BetterAuthSecret:        crossTenantAuthSecret,
		BetterAuthURL:           crossTenantOrigin,
		StaffIdleTimeoutMinutes: 45,
		S3Region:                "ap-southeast-2",
		S3ForcePathStyle:        true,
		S3BucketQuarantine:      "blakpath-quarantine",
		S3BucketEvidence:        "blakpath-evidence",
		EmailTransport:          "smtp",
		SMTPHost:                "127.0.0.1",
		SMTPPort:                1025,
		SMTPFrom:                "BlakPath <no-reply@blakpath.local>",
		FrontendDistDir:         spaDir,
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	router, err := buildRouter(ctx, cfg, pool, nil, nil, logger)
	if err != nil {
		t.Fatalf("buildRouter failed: %v", err)
	}

	tcSvc := tenantcrypto.NewService(pool, cfg, nil)
	passwordHash, err := crypto.HashPassword(crossTenantPassword)
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}

	suffix := db.NewUUIDv7()
	suffix = suffix[len(suffix)-8:]

	// Seed orgA and orgB with distinct full-permission admin users + passkey MFA.
	orgA := &crossTenantOrgFixtures{}
	orgA.OrgID, orgA.OrgSlug, orgA.Canary, orgA.AdminUserID, orgA.AdminEmail, orgA.AdminMembershipID, orgA.RoleID =
		seedTenantAdmin(t, pool, "orga", suffix, passwordHash)

	orgB := &crossTenantOrgFixtures{}
	orgB.OrgID, orgB.OrgSlug, orgB.Canary, orgB.AdminUserID, orgB.AdminEmail, orgB.AdminMembershipID, orgB.RoleID =
		seedTenantAdmin(t, pool, "orgb", suffix, passwordHash)

	// Clean up ephemeral organisations first (cascades org-owned rows), then users.
	t.Cleanup(func() {
		cleanCtx := context.Background()
		_, _ = pool.Exec(cleanCtx, `DELETE FROM organisations WHERE id = ANY($1::uuid[])`, []string{orgA.OrgID, orgB.OrgID})
		_, _ = pool.Exec(cleanCtx, `DELETE FROM users WHERE id = ANY($1::uuid[])`, []string{orgA.AdminUserID, orgB.AdminUserID})
	})

	// Seed a team in orgA so PATCH /api/clients/{orgBClientID} passes team-ownership validation
	// and truly exercises client cross-tenant isolation.
	orgA.TeamID = db.NewUUIDv7()
	if _, err := pool.Exec(ctx, `
		INSERT INTO teams (id, organisation_id, slug, name, created_at, updated_at)
		VALUES ($1, $2, 'orga-team', $3, now(), now())
	`, orgA.TeamID, orgA.OrgID, "Team "+orgA.Canary); err != nil {
		t.Fatalf("insert orgA team: %v", err)
	}

	// Seed the full set of tenant records in orgB.
	seedOrgBResources(t, pool, tcSvc, orgB)

	// 1. Authenticate as orgA admin via real /api/auth/sign-in/email.
	clientA := signInAndSelectOrg(t, router, orgA.AdminEmail, crossTenantPassword, "")

	// 2. Assert POST /api/organisations/active with orgB's ID as orgA-only user returns 403!
	t.Run("organisations/active_cross_tenant_refused", func(t *testing.T) {
		rec := clientA.do(http.MethodPost, "/api/organisations/active", map[string]string{
			"organisationId": orgB.OrgID,
		}, map[string]string{
			"X-Organisation-Id": orgB.OrgID,
		})
		if rec.Code != http.StatusForbidden {
			t.Fatalf("POST /api/organisations/active with orgB ID: got %d, want 403; body=%s", rec.Code, rec.Body.String())
		}
		assertNoOrgBLeak(t, "organisations/active", rec.Body.String(), orgB)
	})

	// Activate orgA on clientA's session via real /api/organisations/active.
	activateA := clientA.do(http.MethodPost, "/api/organisations/active", map[string]string{
		"organisationId": orgA.OrgID,
	}, nil)
	if activateA.Code != http.StatusOK {
		t.Fatalf("activate orgA failed: status=%d body=%s", activateA.Code, activateA.Body.String())
	}

	// Also authenticate as orgB admin to prove positive controls (fixtures are live & readable by orgB).
	clientB := signInAndSelectOrg(t, router, orgB.AdminEmail, crossTenantPassword, orgB.OrgID)

	t.Run("controls_orgB_can_read_own_records", func(t *testing.T) {
		controls := []struct {
			name string
			path string
		}{
			{"page_data_application", "/api/page-data/applications/" + orgB.AppID},
			{"family_links", "/api/applications/" + orgB.AppID + "/family-links"},
			{"meeting", "/api/meetings/" + orgB.MeetingID},
			{"page_data_meeting", "/api/page-data/meetings/" + orgB.MeetingID},
			{"calendar_event", "/api/calendar/events/" + orgB.CalendarEventID},
			{"form", "/api/forms/" + orgB.FormID},
			{"team_members", "/api/teams/" + orgB.TeamID + "/members"},
			{"rights_request", "/api/rights-requests/" + orgB.RightsRequestID},
			{"import_job", "/api/imports/applications/jobs/" + orgB.ImportJobID},
			{"audit_events", "/api/audit/events"},
		}
		for _, ctrl := range controls {
			rec := clientB.do(http.MethodGet, ctrl.path, nil, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("orgB control GET %s (%s): got %d, want 200; body=%s", ctrl.path, ctrl.name, rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), orgB.Canary) && !strings.Contains(rec.Body.String(), orgB.ImportJobID) {
				t.Fatalf("orgB control GET %s (%s) did not contain expected orgB fixture data; body=%s", ctrl.path, ctrl.name, rec.Body.String())
			}
		}
	})

	type isolationProbe struct {
		domain        string
		name          string
		method        string
		path          string
		body          any
		allowList     bool   // true for collection GETs where 200 with zero orgB rows is expected
		allowBlindAck bool   // true for idempotent DELETEs that return blind 200 {"ok":true} while modifying 0 orgB rows
		listKey       string // optional JSON key expected to contain a slice with 0 orgB records
	}

	// Verify GET /api/audit/events BEFORE any orgA->orgB denial probes so orgA's
	// audit stream is verified completely free of orgB events and orgB IDs.
	t.Run("audit/list_audit_events_clean_before_probes", func(t *testing.T) {
		spoofedPath := appendSpoofedOrgQuery("/api/audit/events", orgB.OrgID)
		rec := clientA.do(http.MethodGet, spoofedPath, nil, map[string]string{
			"X-Organisation-Id": orgB.OrgID,
			"X-Tenant-Id":       orgB.OrgID,
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/audit/events: got %d, want 200; body=%s", rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		assertNoOrgBLeak(t, "audit/list_audit_events_clean_before_probes", body, orgB)
		var parsed struct {
			Items []map[string]any `json:"items"`
		}
		if err := json.Unmarshal([]byte(body), &parsed); err != nil {
			t.Fatalf("decode /api/audit/events: %v; body=%s", err, body)
		}
		for i, ev := range parsed.Items {
			if eid, _ := ev["id"].(string); eid == orgB.AuditEventID {
				t.Fatalf("AUDIT LEAK: orgB audit event %s appeared in orgA items[%d]", orgB.AuditEventID, i)
			}
			if actor, _ := ev["actorUserId"].(string); actor == orgB.AdminUserID {
				t.Fatalf("AUDIT LEAK: orgB actor %s appeared in orgA items[%d]", orgB.AdminUserID, i)
			}
		}
	})

	probes := []isolationProbe{
		// 1. Applications
		{
			domain:    "applications",
			name:      "list_applications",
			method:    http.MethodGet,
			path:      "/api/applications",
			allowList: true,
			listKey:   "applications",
		},
		{
			domain: "applications",
			name:   "patch_application",
			method: http.MethodPatch,
			path:   "/api/applications/" + orgB.AppID,
			body: map[string]any{
				"operation":     "update_intake",
				"applicantName": "Tampered By OrgA",
			},
		},
		{
			domain: "applications",
			name:   "subject_bundle",
			method: http.MethodGet,
			path:   "/api/applications/" + orgB.AppID + "/subject-bundle",
		},

		// 2. Family links
		{
			domain: "family_links",
			name:   "get_family_links",
			method: http.MethodGet,
			path:   "/api/applications/" + orgB.AppID + "/family-links",
		},
		{
			domain: "family_links",
			name:   "post_family_links",
			method: http.MethodPost,
			path:   "/api/applications/" + orgB.AppID + "/family-links",
			body: map[string]any{
				"relationship": "Aunt",
				"relativeName": "Cross Tenant Relative",
			},
		},
		{
			domain: "family_links",
			name:   "patch_family_link",
			method: http.MethodPatch,
			path:   "/api/applications/" + orgB.AppID + "/family-links/" + orgB.FamilyLinkID,
			body: map[string]any{
				"operation": "approve",
				"note":      "Cross tenant approval attempt",
			},
		},

		// 3. Reviews
		{
			domain: "reviews",
			name:   "post_review",
			method: http.MethodPost,
			path:   "/api/applications/" + orgB.AppID + "/reviews",
			body: map[string]any{
				"content": "Cross tenant review attempt",
			},
		},
		{
			domain: "reviews",
			name:   "patch_review",
			method: http.MethodPatch,
			path:   "/api/reviews/" + orgB.ReviewID,
			body: map[string]any{
				"operation": "finalise",
			},
		},
		{
			domain: "reviews",
			name:   "post_review_comment",
			method: http.MethodPost,
			path:   "/api/reviews/" + orgB.ReviewID + "/comments",
			body: map[string]any{
				"body": "Cross tenant review comment attempt",
			},
		},

		// 4. Decisions
		{
			domain: "decisions",
			name:   "post_decision",
			method: http.MethodPost,
			path:   "/api/applications/" + orgB.AppID + "/decisions",
			body: map[string]any{
				"outcome":   "confirmed",
				"rationale": "Cross tenant proposal attempt",
			},
		},
		{
			domain: "decisions",
			name:   "patch_decision_vote",
			method: http.MethodPatch,
			path:   "/api/decisions/" + orgB.DecisionID,
			body: map[string]any{
				"operation": "vote",
				"choice":    "for",
			},
		},

		// 5. Evidence
		{
			domain: "evidence",
			name:   "post_application_evidence",
			method: http.MethodPost,
			path:   "/api/applications/" + orgB.AppID + "/evidence",
			body: map[string]any{
				"fileName":    "probe.pdf",
				"contentType": "application/pdf",
				"sizeBytes":   1024,
			},
		},
		{
			domain: "evidence",
			name:   "classify_evidence",
			method: http.MethodPost,
			path:   "/api/evidence/" + orgB.EvidenceID + "/classification",
			body: map[string]any{
				"classification": "supporting_letter",
			},
		},
		{
			domain: "evidence",
			name:   "download_evidence",
			method: http.MethodGet,
			path:   "/api/evidence/" + orgB.EvidenceID + "/download",
		},

		// 6. Meetings
		{
			domain:    "meetings",
			name:      "list_meetings",
			method:    http.MethodGet,
			path:      "/api/meetings",
			allowList: true,
			listKey:   "meetings",
		},
		{
			domain: "meetings",
			name:   "get_meeting",
			method: http.MethodGet,
			path:   "/api/meetings/" + orgB.MeetingID,
		},
		{
			domain: "meetings",
			name:   "patch_meeting",
			method: http.MethodPatch,
			path:   "/api/meetings/" + orgB.MeetingID,
			body: map[string]any{
				"title": "Tampered Meeting Title",
			},
		},
		{
			domain: "meetings",
			name:   "delete_meeting",
			method: http.MethodDelete,
			path:   "/api/meetings/" + orgB.MeetingID,
		},
		{
			domain: "meetings",
			name:   "get_meeting_pack",
			method: http.MethodGet,
			path:   "/api/meetings/" + orgB.MeetingID + "/pack",
		},

		// 7. Calendar events
		{
			domain:    "calendar",
			name:      "list_calendar_events",
			method:    http.MethodGet,
			path:      "/api/calendar/events",
			allowList: true,
			listKey:   "events",
		},
		{
			domain: "calendar",
			name:   "get_calendar_event",
			method: http.MethodGet,
			path:   "/api/calendar/events/" + orgB.CalendarEventID,
		},
		{
			domain: "calendar",
			name:   "patch_calendar_event",
			method: http.MethodPatch,
			path:   "/api/calendar/events/" + orgB.CalendarEventID,
			body: map[string]any{
				"title": "Tampered Event Title",
			},
		},
		{
			domain: "calendar",
			name:   "delete_calendar_event",
			method: http.MethodDelete,
			path:   "/api/calendar/events/" + orgB.CalendarEventID,
		},

		// 8. Tasks
		{
			domain:    "tasks",
			name:      "list_tasks",
			method:    http.MethodGet,
			path:      "/api/tasks",
			allowList: true,
			listKey:   "tasks",
		},
		{
			domain: "tasks",
			name:   "patch_task",
			method: http.MethodPatch,
			path:   "/api/tasks/" + orgB.TaskID,
			body: map[string]any{
				"title": "Tampered Task Title",
			},
		},
		{
			domain: "tasks",
			name:   "delete_task",
			method: http.MethodDelete,
			path:   "/api/tasks/" + orgB.TaskID,
		},

		// 9. Forms
		{
			domain:    "forms",
			name:      "list_forms",
			method:    http.MethodGet,
			path:      "/api/forms",
			allowList: true,
			listKey:   "forms",
		},
		{
			domain: "forms",
			name:   "get_form",
			method: http.MethodGet,
			path:   "/api/forms/" + orgB.FormID,
		},
		{
			domain: "forms",
			name:   "patch_form",
			method: http.MethodPatch,
			path:   "/api/forms/" + orgB.FormID,
			body: map[string]any{
				"title": "Tampered Form Title",
			},
		},

		// 10. Clients
		{
			domain:    "clients",
			name:      "list_clients",
			method:    http.MethodGet,
			path:      "/api/clients",
			allowList: true,
			listKey:   "clients",
		},
		{
			domain: "clients",
			name:   "patch_client",
			method: http.MethodPatch,
			path:   "/api/clients/" + orgB.ClientID,
			body: map[string]any{
				"assignedTeamId": orgA.TeamID,
			},
		},

		// 11. Teams
		{
			domain:    "teams",
			name:      "list_teams",
			method:    http.MethodGet,
			path:      "/api/teams",
			allowList: true,
			listKey:   "teams",
		},
		{
			domain: "teams",
			name:   "get_team_members",
			method: http.MethodGet,
			path:   "/api/teams/" + orgB.TeamID + "/members",
		},
		{
			domain: "teams",
			name:   "post_team_members",
			method: http.MethodPost,
			path:   "/api/teams/" + orgB.TeamID + "/members",
			body: map[string]any{
				"userId": orgA.AdminUserID,
				"role":   "member",
			},
		},
		{
			domain: "teams",
			name:   "delete_team_member",
			method: http.MethodDelete,
			path:   "/api/teams/" + orgB.TeamID + "/members/" + orgB.AdminUserID,
		},

		// 12. Consents (requires ?client= or ?subject= filter; probe orgB's client directly)
		{
			domain:    "consents",
			name:      "list_consents_for_orgB_client",
			method:    http.MethodGet,
			path:      "/api/consents?client=" + orgB.ClientID,
			allowList: true,
			listKey:   "consents",
		},
		{
			domain: "consents",
			name:   "delete_consent",
			method: http.MethodDelete,
			path:   "/api/consents/" + orgB.ConsentID,
		},

		// 13. Rights requests
		{
			domain:    "rights_requests",
			name:      "list_rights_requests",
			method:    http.MethodGet,
			path:      "/api/rights-requests",
			allowList: true,
			listKey:   "requests",
		},
		{
			domain: "rights_requests",
			name:   "get_rights_request",
			method: http.MethodGet,
			path:   "/api/rights-requests/" + orgB.RightsRequestID,
		},
		{
			domain: "rights_requests",
			name:   "transition_rights_request",
			method: http.MethodPost,
			path:   "/api/rights-requests/" + orgB.RightsRequestID + "/transition",
			body: map[string]any{
				"version": orgB.RightsRequestVersion,
				"to":      "in_progress",
			},
		},

		// 14. Webhooks
		{
			domain:    "webhooks",
			name:      "list_webhooks",
			method:    http.MethodGet,
			path:      "/api/webhooks",
			allowList: true,
			listKey:   "endpoints",
		},
		{
			domain: "webhooks",
			name:   "delete_webhook",
			method: http.MethodDelete,
			path:   "/api/webhooks/" + orgB.WebhookID,
		},
		{
			domain: "webhooks",
			name:   "get_webhook_deliveries",
			method: http.MethodGet,
			path:   "/api/webhooks/" + orgB.WebhookID + "/deliveries",
		},

		// 15. API keys
		{
			domain:    "api_keys",
			name:      "list_api_keys",
			method:    http.MethodGet,
			path:      "/api/keys",
			allowList: true,
			listKey:   "keys",
		},
		{
			domain: "api_keys",
			name:   "delete_api_key",
			method: http.MethodDelete,
			path:   "/api/keys/" + orgB.APIKeyID,
		},

		// 16. Retention policies
		{
			domain:    "retention_policies",
			name:      "list_retention_policies",
			method:    http.MethodGet,
			path:      "/api/retention/policies",
			allowList: true,
			listKey:   "policies",
		},
		{
			domain: "retention_policies",
			name:   "activate_retention_policy",
			method: http.MethodPost,
			path:   "/api/retention/policies/" + orgB.RetentionPolicyID + "/activate",
			body:   map[string]any{},
		},
		{
			// DELETE /api/retention/policies/{id} intentionally returns blind idempotent
			// 200 {"ok":true} on 0 affected rows so callers cannot probe foreign IDs;
			// orgB's policy row integrity is verified in DB immediately after all probes.
			domain:        "retention_policies",
			name:          "delete_retention_policy_noop",
			method:        http.MethodDelete,
			path:          "/api/retention/policies/" + orgB.RetentionPolicyID,
			allowBlindAck: true,
		},

		// 17. Legal holds
		{
			domain:    "legal_holds",
			name:      "list_legal_holds",
			method:    http.MethodGet,
			path:      "/api/retention/holds",
			allowList: true,
			listKey:   "holds",
		},
		{
			domain: "legal_holds",
			name:   "delete_legal_hold",
			method: http.MethodDelete,
			path:   "/api/retention/holds/" + orgB.LegalHoldID,
		},

		// 18. Import jobs
		{
			domain:    "imports",
			name:      "list_import_jobs",
			method:    http.MethodGet,
			path:      "/api/imports/applications/jobs",
			allowList: true,
			listKey:   "jobs",
		},
		{
			domain: "imports",
			name:   "get_import_job",
			method: http.MethodGet,
			path:   "/api/imports/applications/jobs/" + orgB.ImportJobID,
		},

		// 19. Correspondence templates & case correspondence
		{
			domain:    "correspondence",
			name:      "list_correspondence_templates",
			method:    http.MethodGet,
			path:      "/api/correspondence/templates",
			allowList: true,
			listKey:   "templates",
		},
		{
			domain: "correspondence",
			name:   "patch_correspondence_template",
			method: http.MethodPatch,
			path:   "/api/correspondence/templates/" + orgB.CorrespondenceTmplID,
			body: map[string]any{
				"name": "Tampered Template Name",
			},
		},
		{
			domain: "correspondence",
			name:   "get_application_correspondence",
			method: http.MethodGet,
			path:   "/api/applications/" + orgB.AppID + "/correspondence",
		},

		// 20. Audit events (post-probe check: only orgA's own denial logs may appear, ZERO orgB events)
		{
			domain:    "audit",
			name:      "list_audit_events_after_probes",
			method:    http.MethodGet,
			path:      "/api/audit/events",
			allowList: true,
			listKey:   "items",
		},

		// 21. Page-data aggregates
		{
			domain: "page_data_applications",
			name:   "get_page_data_application",
			method: http.MethodGet,
			path:   "/api/page-data/applications/" + orgB.AppID,
		},
		{
			domain:    "page_data_applications",
			name:      "list_page_data_applications",
			method:    http.MethodGet,
			path:      "/api/page-data/applications",
			allowList: true,
		},
		{
			domain: "page_data_meetings",
			name:   "get_page_data_meeting",
			method: http.MethodGet,
			path:   "/api/page-data/meetings/" + orgB.MeetingID,
		},
		{
			domain:    "page_data_meetings",
			name:      "list_page_data_meetings",
			method:    http.MethodGet,
			path:      "/api/page-data/meetings",
			allowList: true,
		},
		{
			domain: "page_data_forms",
			name:   "get_page_data_form",
			method: http.MethodGet,
			path:   "/api/page-data/forms/" + orgB.FormID,
		},
	}

	testedDomains := make(map[string]struct{})
	spoofHeaders := map[string]string{
		"X-Organisation-Id": orgB.OrgID,
		"X-Tenant-Id":       orgB.OrgID,
	}

	for _, probe := range probes {
		testedDomains[probe.domain] = struct{}{}
		probe := probe
		t.Run(probe.domain+"/"+probe.name, func(t *testing.T) {
			spoofedPath := appendSpoofedOrgQuery(probe.path, orgB.OrgID)
			rec := clientA.do(probe.method, spoofedPath, probe.body, spoofHeaders)
			body := rec.Body.String()

			if probe.domain == "audit" {
				// For post-probe /api/audit/events, orgA's own audit log legitimately records
				// orgA's own denied probes (actorUserId == orgA.AdminUserID, result == "denied"),
				// which echo the requested resourceId string. Verify ZERO orgB events, ZERO orgB
				// canary text, ZERO orgB actors, and ZERO orgB orgIDs appear.
				if rec.Code != http.StatusOK {
					t.Fatalf("GET /api/audit/events: got status %d, want 200; body=%s", rec.Code, body)
				}
				for _, forbidden := range []string{orgB.Canary, orgB.OrgID, orgB.AdminUserID, orgB.AuditEventID} {
					if strings.Contains(body, forbidden) {
						t.Fatalf("AUDIT LEAK: response contains orgB value %q; body=%s", forbidden, body)
					}
				}
				var parsed struct {
					Items []map[string]any `json:"items"`
				}
				if err := json.Unmarshal([]byte(body), &parsed); err != nil {
					t.Fatalf("GET /api/audit/events non-JSON response: %v; body=%s", err, body)
				}
				for i, ev := range parsed.Items {
					if eid, _ := ev["id"].(string); eid == orgB.AuditEventID {
						t.Fatalf("AUDIT LEAK: orgB audit event %s appeared in orgA items[%d]", orgB.AuditEventID, i)
					}
					if actor, _ := ev["actorUserId"].(string); actor != "" && actor != orgA.AdminUserID {
						t.Fatalf("AUDIT LEAK: unexpected foreign actorUserId %q in orgA audit items[%d]: %v", actor, i, ev)
					}
					if res, _ := ev["result"].(string); res == "success" {
						if rid, _ := ev["resourceId"].(string); rid == orgB.AppID {
							t.Fatalf("AUDIT LEAK: orgB resource success event appeared in orgA audit items[%d]: %v", i, ev)
						}
					}
				}
				return
			}

			// NEVER leak orgB canary, IDs, titles, or names in ANY non-audit response.
			assertNoOrgBLeak(t, probe.domain+"/"+probe.name, body, orgB)

			if probe.allowList {
				if rec.Code != http.StatusOK && rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
					t.Fatalf("%s %s: got status %d, want 200 (empty/own-org list), 403, or 404; body=%s",
						probe.method, spoofedPath, rec.Code, body)
				}
				if rec.Code == http.StatusOK {
					var parsed map[string]any
					if err := json.Unmarshal([]byte(body), &parsed); err != nil {
						t.Fatalf("%s %s returned non-JSON 200 body: %v; body=%s", probe.method, spoofedPath, err, body)
					}
				}
				return
			}

			if probe.allowBlindAck && rec.Code == http.StatusOK {
				var parsed map[string]any
				if err := json.Unmarshal([]byte(body), &parsed); err != nil || len(parsed) != 1 || parsed["ok"] != true {
					t.Fatalf("%s %s returned unexpected 200 body for blind no-op ack: %s", probe.method, spoofedPath, body)
				}
				return
			}

			// Direct cross-tenant resource probe: MUST be refused with 403 or 404
			// (or, for list sub-resources, 200 with an empty array — never 200/201 with orgB data).
			switch rec.Code {
			case http.StatusForbidden, http.StatusNotFound:
				// Expected strict tenancy refusal.
			case http.StatusOK:
				// Only acceptable if it is a GET returning an empty collection (never a record).
				if probe.method != http.MethodGet {
					t.Fatalf("CROSS-TENANT MUTATION ACCEPTED: %s %s returned 200; body=%s", probe.method, spoofedPath, body)
				}
				var parsed map[string]any
				if err := json.Unmarshal([]byte(body), &parsed); err != nil {
					t.Fatalf("%s %s returned 200 non-JSON; body=%s", probe.method, spoofedPath, body)
				}
				hasNonEmpty := false
				for _, v := range parsed {
					if arr, ok := v.([]any); ok && len(arr) > 0 {
						hasNonEmpty = true
					}
				}
				if hasNonEmpty {
					t.Fatalf("CROSS-TENANT READ LEAK: %s %s returned non-empty 200; body=%s", probe.method, spoofedPath, body)
				}
			default:
				t.Fatalf("%s %s: got unexpected status %d, want 403 or 404; body=%s",
					probe.method, spoofedPath, rec.Code, body)
			}
		})
	}

	// Assert we covered >= 18 distinct cross-tenant HTTP domains.
	if len(testedDomains) < 18 {
		t.Fatalf("expected >= 18 cross-tenant HTTP domain cases, got %d", len(testedDomains))
	}
	t.Logf("Verified %d cross-tenant HTTP probes across %d distinct domains (plus org-switch 403)", len(probes), len(testedDomains))

	// Post-probe DB integrity verification: confirm every single orgB record is completely untouched.
	t.Run("orgB_records_untouched_after_all_probes", func(t *testing.T) {
		var appName string
		if err := pool.QueryRow(ctx, `SELECT applicant_name FROM applications WHERE id = $1 AND organisation_id = $2 AND deleted_at IS NULL`, orgB.AppID, orgB.OrgID).Scan(&appName); err != nil || appName != "Applicant "+orgB.Canary {
			t.Errorf("orgB application altered or missing: name=%q err=%v", appName, err)
		}

		var linkStatus string
		if err := pool.QueryRow(ctx, `SELECT status::text FROM family_links WHERE id = $1 AND organisation_id = $2 AND deleted_at IS NULL`, orgB.FamilyLinkID, orgB.OrgID).Scan(&linkStatus); err != nil || linkStatus != "requested" {
			t.Errorf("orgB family_link altered: status=%q err=%v", linkStatus, err)
		}

		var reviewStatus string
		if err := pool.QueryRow(ctx, `SELECT status::text FROM reviews WHERE id = $1 AND organisation_id = $2 AND deleted_at IS NULL`, orgB.ReviewID, orgB.OrgID).Scan(&reviewStatus); err != nil || reviewStatus != "draft" {
			t.Errorf("orgB review altered: status=%q err=%v", reviewStatus, err)
		}

		var voteCount int
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM decision_votes WHERE decision_id = $1`, orgB.DecisionID).Scan(&voteCount); err != nil || voteCount != 0 {
			t.Errorf("orgB decision received cross-tenant vote: count=%d err=%v", voteCount, err)
		}

		var evClass *string
		if err := pool.QueryRow(ctx, `SELECT classification FROM evidence WHERE id = $1 AND organisation_id = $2 AND deleted_at IS NULL`, orgB.EvidenceID, orgB.OrgID).Scan(&evClass); err != nil || evClass != nil {
			t.Errorf("orgB evidence altered: classification=%v err=%v", evClass, err)
		}

		var meetingTitle, meetingStatus string
		if err := pool.QueryRow(ctx, `SELECT title, status::text FROM meetings WHERE id = $1 AND organisation_id = $2 AND deleted_at IS NULL`, orgB.MeetingID, orgB.OrgID).Scan(&meetingTitle, &meetingStatus); err != nil || meetingTitle != "Meeting "+orgB.Canary || meetingStatus != "scheduled" {
			t.Errorf("orgB meeting altered: title=%q status=%q err=%v", meetingTitle, meetingStatus, err)
		}

		var eventTitle string
		if err := pool.QueryRow(ctx, `SELECT title FROM calendar_events WHERE id = $1 AND organisation_id = $2 AND deleted_at IS NULL`, orgB.CalendarEventID, orgB.OrgID).Scan(&eventTitle); err != nil || eventTitle != "Event "+orgB.Canary {
			t.Errorf("orgB calendar_event altered: title=%q err=%v", eventTitle, err)
		}

		var taskTitle string
		if err := pool.QueryRow(ctx, `SELECT title FROM tasks WHERE id = $1 AND organisation_id = $2 AND deleted_at IS NULL`, orgB.TaskID, orgB.OrgID).Scan(&taskTitle); err != nil || taskTitle != "Task "+orgB.Canary {
			t.Errorf("orgB task altered: title=%q err=%v", taskTitle, err)
		}

		var formTitle string
		if err := pool.QueryRow(ctx, `SELECT title FROM forms WHERE id = $1 AND organisation_id = $2`, orgB.FormID, orgB.OrgID).Scan(&formTitle); err != nil || formTitle != "Form "+orgB.Canary {
			t.Errorf("orgB form altered: title=%q err=%v", formTitle, err)
		}

		var clientTeamID string
		if err := pool.QueryRow(ctx, `SELECT assigned_team_id FROM clients WHERE id = $1 AND organisation_id = $2`, orgB.ClientID, orgB.OrgID).Scan(&clientTeamID); err != nil || clientTeamID != orgB.TeamID {
			t.Errorf("orgB client reassigned: team=%q want=%q err=%v", clientTeamID, orgB.TeamID, err)
		}

		var teamMemberCount int
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM team_memberships WHERE team_id = $1 AND organisation_id = $2`, orgB.TeamID, orgB.OrgID).Scan(&teamMemberCount); err != nil || teamMemberCount != 1 {
			t.Errorf("orgB team_memberships altered: count=%d err=%v", teamMemberCount, err)
		}

		var consentStatus string
		if err := pool.QueryRow(ctx, `SELECT status FROM consent_records WHERE id = $1 AND organisation_id = $2 AND revoked_at IS NULL`, orgB.ConsentID, orgB.OrgID).Scan(&consentStatus); err != nil || consentStatus != "granted" {
			t.Errorf("orgB consent altered: status=%q err=%v", consentStatus, err)
		}

		var rightsStatus string
		if err := pool.QueryRow(ctx, `SELECT status FROM rights_requests WHERE id = $1 AND organisation_id = $2`, orgB.RightsRequestID, orgB.OrgID).Scan(&rightsStatus); err != nil || rightsStatus != "received" {
			t.Errorf("orgB rights_request altered: status=%q err=%v", rightsStatus, err)
		}

		var webhookActive bool
		if err := pool.QueryRow(ctx, `SELECT active FROM webhook_endpoints WHERE id = $1 AND organisation_id = $2 AND deleted_at IS NULL`, orgB.WebhookID, orgB.OrgID).Scan(&webhookActive); err != nil || !webhookActive {
			t.Errorf("orgB webhook altered: active=%v err=%v", webhookActive, err)
		}

		var apiKeyActive bool
		if err := pool.QueryRow(ctx, `SELECT (revoked_at IS NULL) FROM api_keys WHERE id = $1 AND organisation_id = $2`, orgB.APIKeyID, orgB.OrgID).Scan(&apiKeyActive); err != nil || !apiKeyActive {
			t.Errorf("orgB api_key revoked: active=%v err=%v", apiKeyActive, err)
		}

		var policyActive bool
		if err := pool.QueryRow(ctx, `SELECT (deleted_at IS NULL) FROM retention_policies WHERE id = $1 AND organisation_id = $2`, orgB.RetentionPolicyID, orgB.OrgID).Scan(&policyActive); err != nil || !policyActive {
			t.Errorf("orgB retention_policy deleted: intact=%v err=%v", policyActive, err)
		}

		var holdActive bool
		if err := pool.QueryRow(ctx, `SELECT (released_at IS NULL) FROM legal_holds WHERE id = $1 AND organisation_id = $2`, orgB.LegalHoldID, orgB.OrgID).Scan(&holdActive); err != nil || !holdActive {
			t.Errorf("orgB legal_hold released: intact=%v err=%v", holdActive, err)
		}

		var tmplName string
		if err := pool.QueryRow(ctx, `SELECT name FROM correspondence_templates WHERE id = $1 AND organisation_id = $2`, orgB.CorrespondenceTmplID, orgB.OrgID).Scan(&tmplName); err != nil || tmplName != "Template "+orgB.Canary {
			t.Errorf("orgB correspondence_template altered: name=%q err=%v", tmplName, err)
		}
	})
}
