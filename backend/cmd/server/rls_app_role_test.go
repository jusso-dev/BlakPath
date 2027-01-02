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

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/config"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/applications"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/forms"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/governance"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/integrations"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/meetings"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/outlook"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
	"github.com/jusso-dev/BlakPath/backend/internal/tenantcrypto"
)

func buildRoleDSN(t *testing.T, baseDSN, roleName, password string) (dsn string, dbName string) {
	t.Helper()
	u, err := url.Parse(baseDSN)
	if err != nil {
		t.Fatalf("parse DATABASE_URL: %v", err)
	}
	dbName = strings.TrimPrefix(u.Path, "/")
	if dbName == "" {
		t.Fatalf("DATABASE_URL %q missing database name", baseDSN)
	}
	u.User = url.UserPassword(roleName, password)
	return u.String(), dbName
}

func doVerifiedTCRequest(t *testing.T, h http.Handler, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body for %s %s: %v", method, path, err)
		}
		r = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, r)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestHTTPServerUnderNoBypassRLSRole(t *testing.T) {
	adminPool := openCrossTenantTestPool(t)
	ctx := context.Background()

	baseDSN := os.Getenv("DATABASE_URL")
	if baseDSN == "" {
		baseDSN = defaultCrossTenantDSN
	}

	// Verify migrations 0062 (blakpath_current_org_id + FORCE RLS) and 0064
	// (pre-tenant SECURITY DEFINER lookup helpers) are applied.
	var hasFn bool
	if err := adminPool.QueryRow(ctx, `
		SELECT to_regprocedure('public.blakpath_current_org_id()') IS NOT NULL
		   AND to_regprocedure('public.blakpath_list_user_memberships(uuid)') IS NOT NULL
	`).Scan(&hasFn); err != nil {
		t.Fatalf("check RLS helper functions: %v", err)
	}
	if !hasFn {
		t.Skip("migrations 0062/0064 (RLS helpers) not applied in target database")
	}

	ensureCrossTenantPermissions(t, adminPool)

	const roleName = "blakpath_app_http_itest"
	rolePassword := "itest_" + strings.ReplaceAll(db.NewUUIDv7(), "-", "")
	appDSN, dbName := buildRoleDSN(t, baseDSN, roleName, rolePassword)

	// Clean up any stale role left by an interrupted prior run, then recreate.
	roleIdent := pgx.Identifier{roleName}.Sanitize()
	dbIdent := pgx.Identifier{dbName}.Sanitize()
	_, _ = adminPool.Exec(ctx, fmt.Sprintf(`REVOKE ALL PRIVILEGES ON DATABASE %s FROM %s`, dbIdent, roleIdent))
	_, _ = adminPool.Exec(ctx, fmt.Sprintf(`DROP OWNED BY %s`, roleIdent))
	_, _ = adminPool.Exec(ctx, fmt.Sprintf(`DROP ROLE IF EXISTS %s`, roleIdent))

	// Create ephemeral LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS role.
	if _, err := adminPool.Exec(ctx, fmt.Sprintf(
		`CREATE ROLE %s LOGIN PASSWORD '%s' NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS`,
		roleIdent, rolePassword,
	)); err != nil {
		t.Fatalf("create NOBYPASSRLS role %s: %v", roleName, err)
	}

	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, _ = adminPool.Exec(cleanCtx, fmt.Sprintf(`REVOKE ALL PRIVILEGES ON DATABASE %s FROM %s`, dbIdent, roleIdent))
		_, _ = adminPool.Exec(cleanCtx, fmt.Sprintf(`DROP OWNED BY %s`, roleIdent))
		_, _ = adminPool.Exec(cleanCtx, fmt.Sprintf(`DROP ROLE IF EXISTS %s`, roleIdent))
	})

	grants := []string{
		fmt.Sprintf(`GRANT CONNECT ON DATABASE %s TO %s`, dbIdent, roleIdent),
		fmt.Sprintf(`GRANT USAGE ON SCHEMA public TO %s`, roleIdent),
		fmt.Sprintf(`GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO %s`, roleIdent),
		fmt.Sprintf(`GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO %s`, roleIdent),
		// Match infra/postgres/audit-roles.sql: audit tables are append-only (SELECT, INSERT only).
		fmt.Sprintf(`REVOKE UPDATE, DELETE ON public.audit_events, public.audit_integrity_checkpoints FROM %s`, roleIdent),
		fmt.Sprintf(`GRANT EXECUTE ON FUNCTION public.blakpath_current_org_id() TO %s`, roleIdent),
		fmt.Sprintf(`GRANT EXECUTE ON FUNCTION public.blakpath_list_user_memberships(uuid) TO %s`, roleIdent),
		fmt.Sprintf(`GRANT EXECUTE ON FUNCTION public.blakpath_lookup_api_key_org(text) TO %s`, roleIdent),
		fmt.Sprintf(`GRANT EXECUTE ON FUNCTION public.blakpath_lookup_form_invitation_org(text) TO %s`, roleIdent),
		fmt.Sprintf(`GRANT EXECUTE ON FUNCTION public.blakpath_lookup_correspondence_token_org(text) TO %s`, roleIdent),
		fmt.Sprintf(`GRANT EXECUTE ON FUNCTION public.blakpath_lookup_outlook_subscription_org(text) TO %s`, roleIdent),
		fmt.Sprintf(`GRANT EXECUTE ON FUNCTION public.blakpath_lookup_certificate_verify_org(text) TO %s`, roleIdent),
	}
	for _, stmt := range grants {
		if _, err := adminPool.Exec(ctx, stmt); err != nil {
			t.Fatalf("grant statement %q failed: %v", stmt, err)
		}
	}

	// Open runtime pgxpool connected strictly as the NOBYPASSRLS role.
	appPool, err := db.NewPool(ctx, &config.Config{
		DatabaseURL:     appDSN,
		DatabasePoolMax: 6,
	}, db.RoleWeb)
	if err != nil {
		t.Fatalf("connect appPool as %s: %v", roleName, err)
	}
	// Close appPool BEFORE dropping the role (t.Cleanup executes LIFO).
	t.Cleanup(appPool.Close)

	// Prove the live pool connection is a genuine non-superuser NOBYPASSRLS role
	// with append-only privileges on audit_events.
	var (
		gotUser    string
		isSuper    bool
		bypassRLS  bool
		canReadAud bool
		canInsAud  bool
		canUpdAud  bool
		canDelAud  bool
	)
	if err := appPool.QueryRow(ctx, `
		SELECT current_user,
		       r.rolsuper,
		       r.rolbypassrls,
		       has_table_privilege(current_user, 'public.audit_events', 'SELECT'),
		       has_table_privilege(current_user, 'public.audit_events', 'INSERT'),
		       has_table_privilege(current_user, 'public.audit_events', 'UPDATE'),
		       has_table_privilege(current_user, 'public.audit_events', 'DELETE')
		FROM pg_roles r
		WHERE r.rolname = current_user
	`).Scan(&gotUser, &isSuper, &bypassRLS, &canReadAud, &canInsAud, &canUpdAud, &canDelAud); err != nil {
		t.Fatalf("inspect appPool role privileges: %v", err)
	}
	if gotUser != roleName || isSuper || bypassRLS {
		t.Fatalf("unexpected appPool role: user=%q super=%v bypassrls=%v", gotUser, isSuper, bypassRLS)
	}
	if !canReadAud || !canInsAud || canUpdAud || canDelAud {
		t.Fatalf("audit_events privileges mismatch: select=%v insert=%v update=%v delete=%v", canReadAud, canInsAud, canUpdAud, canDelAud)
	}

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

	// Boot the REAL buildRouter backed strictly by the NOBYPASSRLS appPool.
	liveRouter, err := buildRouter(ctx, cfg, appPool, nil, nil, logger)
	if err != nil {
		t.Fatalf("buildRouter under NOBYPASSRLS failed: %v", err)
	}

	// Seed Org A and Org B fixtures using adminPool.
	adminCrypto := tenantcrypto.NewService(adminPool, cfg, nil)
	passwordHash, err := crypto.HashPassword(crossTenantPassword)
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}

	suffix := db.NewUUIDv7()
	suffix = suffix[len(suffix)-8:]

	orgA := &crossTenantOrgFixtures{}
	orgA.OrgID, orgA.OrgSlug, orgA.Canary, orgA.AdminUserID, orgA.AdminEmail, orgA.AdminMembershipID, orgA.RoleID =
		seedTenantAdmin(t, adminPool, "rlsa", suffix, passwordHash)

	orgB := &crossTenantOrgFixtures{}
	orgB.OrgID, orgB.OrgSlug, orgB.Canary, orgB.AdminUserID, orgB.AdminEmail, orgB.AdminMembershipID, orgB.RoleID =
		seedTenantAdmin(t, adminPool, "rlsb", suffix, passwordHash)

	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, _ = adminPool.Exec(cleanCtx, `DELETE FROM organisations WHERE id = ANY($1::uuid[])`, []string{orgA.OrgID, orgB.OrgID})
		_, _ = adminPool.Exec(cleanCtx, `DELETE FROM users WHERE id = ANY($1::uuid[])`, []string{orgA.AdminUserID, orgB.AdminUserID})
	})

	seedOrgBResources(t, adminPool, adminCrypto, orgA)
	seedOrgBResources(t, adminPool, adminCrypto, orgB)

	// Also seed active organisation_keys rows for Org A and Org B to exercise tenantcrypto under NOBYPASSRLS.
	for _, orgID := range []string{orgA.OrgID, orgB.OrgID} {
		if _, err := adminPool.Exec(ctx, `
			INSERT INTO organisation_keys (id, organisation_id, custody_mode, kms_key_arn, key_version, status, validation_status, created_at, updated_at)
			VALUES ($1, $2, 'blakpath_managed', $3, 1, 'active', 'passed', now(), now())
			ON CONFLICT (organisation_id) DO NOTHING
		`, db.NewUUIDv7(), orgID, crypto.DevTenantKeyARN); err != nil {
			t.Fatalf("seed organisation_keys for %s: %v", orgID, err)
		}
	}

	// Build a verified TenantContext for Org A's full-permission staff admin.
	allPerms := make(map[string]bool, len(permissions.AllPermissions))
	for _, p := range permissions.AllPermissions {
		allPerms[string(p)] = true
	}
	tcA := &db.TenantContext{
		OrganisationID: orgA.OrgID,
		UserID:         orgA.AdminUserID,
		MembershipID:   orgA.AdminMembershipID,
		Permissions:    allPerms,
		Roles:          []string{"organisation-admin"},
		SessionID:      db.NewUUIDv7(),
		CorrelationID:  db.NewUUIDv7(),
		RequestID:      db.NewUUIDv7(),
	}

	// 1. Direct tenantcrypto & audit.RecordAudit verification under NOBYPASSRLS.
	t.Run("tenantcrypto_and_audit_under_nobypassrls", func(t *testing.T) {
		appCrypto := tenantcrypto.NewService(appPool, cfg, nil)

		row, err := appCrypto.LoadKeyRow(ctx, orgA.OrgID)
		if err != nil {
			t.Fatalf("tenantcrypto.LoadKeyRow under NOBYPASSRLS: %v", err)
		}
		if row == nil || row.OrganisationID != orgA.OrgID {
			t.Fatalf("tenantcrypto.LoadKeyRow returned %+v, want orgA %s", row, orgA.OrgID)
		}

		bidxKey, err := appCrypto.BlindIndexKey(ctx, orgA.OrgID)
		if err != nil {
			t.Fatalf("tenantcrypto.BlindIndexKey under NOBYPASSRLS: %v", err)
		}
		if len(bidxKey) == 0 {
			t.Fatal("tenantcrypto.BlindIndexKey returned empty key")
		}

		sealed, err := appCrypto.SealField(ctx, orgA.OrgID, "applications", "applicant_name", orgA.AppID, "Test Person")
		if err != nil {
			t.Fatalf("tenantcrypto.SealField under NOBYPASSRLS: %v", err)
		}
		opened, err := appCrypto.OpenField(ctx, orgA.OrgID, "applications", "applicant_name", orgA.AppID, sealed)
		if err != nil || opened != "Test Person" {
			t.Fatalf("tenantcrypto.OpenField = (%q, %v), want (%q, nil)", opened, err, "Test Person")
		}

		// Record a tenant audit event directly against appPool (NOBYPASSRLS + append-only).
		tctxA := db.WithTenantContext(ctx, tcA)
		reason := "rls.itest_direct_audit"
		ev, err := audit.RecordAudit(tctxA, appPool, audit.EventInput{
			Action:       "rls.itest_verified",
			ResourceType: "application",
			ResourceID:   &orgA.AppID,
			Result:       audit.ResultSuccess,
			Reason:       &reason,
		})
		if err != nil {
			t.Fatalf("audit.RecordAudit(appPool) under NOBYPASSRLS: %v", err)
		}
		if ev.OrganisationID == nil || *ev.OrganisationID != orgA.OrgID {
			t.Fatalf("recorded audit event orgID = %v, want %s", ev.OrganisationID, orgA.OrgID)
		}
	})

	// 2. Domain HTTP handlers mounted on a router backed by NOBYPASSRLS appPool
	//    with verified TenantContext for Org A.
	appCrypto := tenantcrypto.NewService(appPool, cfg, nil)
	domainRouter := chi.NewRouter()
	domainRouter.Use(middleware.RequestID)
	domainRouter.Use(middleware.CorrelationID)
	domainRouter.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(db.WithTenantContext(r.Context(), tcA)))
		})
	})

	appsHandler := applications.NewHandler(appPool, cfg, nil, appCrypto, nil, nil)
	meetingsHandler := meetings.NewHandler(appPool, nil, appCrypto, nil)
	outlookSvc := outlook.NewService(outlook.ServiceOptions{
		Pool:   appPool,
		Config: cfg,
		Crypto: appCrypto,
		Logger: logger,
	})
	outlookHandler := outlook.NewHandler(outlookSvc, nil)
	formsSvc := forms.NewService(forms.ServiceOptions{
		Pool:   appPool,
		Config: cfg,
		Crypto: appCrypto,
	})
	formsHandler := forms.NewHandler(formsSvc, cfg, nil, nil)
	govHandler := governance.NewHandler(governance.Options{
		Pool:   appPool,
		Config: cfg,
		Crypto: appCrypto,
	})
	integrationsHandler := integrations.NewHandler(integrations.Deps{
		Pool:   appPool,
		Config: cfg,
		Crypto: appCrypto,
		Logger: logger,
	})

	appsHandler.RegisterRoutes(domainRouter)
	meetingsHandler.RegisterRoutes(domainRouter)
	outlookHandler.RegisterRoutes(domainRouter)
	formsHandler.RegisterRoutes(domainRouter)
	govHandler.RegisterRoutes(domainRouter)
	integrationsHandler.RegisterRoutes(domainRouter)

	assertDomainMatrix := func(t *testing.T, checkCleanAuditBeforeProbes bool, doReq func(method, path string, body any) *httptest.ResponseRecorder) {
		t.Helper()

		if checkCleanAuditBeforeProbes {
			// Check GET /api/audit/events BEFORE any cross-tenant denial probes so
			// Org A's audit stream contains zero Org B IDs (cross-tenant probes
			// legitimately record Org A's own denied-access audit entry with the
			// requested resourceId).
			t.Run("audit_events_only_orgA_before_denial_probes", func(t *testing.T) {
				rec := doReq(http.MethodGet, "/api/audit/events", nil)
				if rec.Code != http.StatusOK {
					t.Fatalf("GET /api/audit/events: got %d, want 200; body=%s", rec.Code, rec.Body.String())
				}
				body := rec.Body.String()
				if !strings.Contains(body, orgA.AuditEventID) {
					t.Fatalf("GET /api/audit/events missing orgA audit event %s; body=%s", orgA.AuditEventID, body)
				}
				if !strings.Contains(body, "rls.itest_verified") {
					t.Fatalf("GET /api/audit/events missing direct NOBYPASSRLS audit event; body=%s", body)
				}
				assertNoOrgBLeak(t, "GET /api/audit/events", body, orgB)
			})
		}

		t.Run("applications_list_create_and_cross_tenant_block", func(t *testing.T) {
			listRec := doReq(http.MethodGet, "/api/applications", nil)
			if listRec.Code != http.StatusOK {
				t.Fatalf("GET /api/applications: got %d, want 200; body=%s", listRec.Code, listRec.Body.String())
			}
			if !strings.Contains(listRec.Body.String(), orgA.AppID) {
				t.Fatalf("GET /api/applications missing orgA app %s; body=%s", orgA.AppID, listRec.Body.String())
			}
			assertNoOrgBLeak(t, "GET /api/applications", listRec.Body.String(), orgB)

			createRec := doReq(http.MethodPost, "/api/applications", map[string]any{
				"applicantName": "RLS Created Applicant " + orgA.Canary,
				"priority":      "normal",
			})
			if createRec.Code != http.StatusCreated && createRec.Code != http.StatusOK {
				t.Fatalf("POST /api/applications: got %d, want 201; body=%s", createRec.Code, createRec.Body.String())
			}
			var created struct {
				Application struct {
					ID string `json:"id"`
				} `json:"application"`
				ID string `json:"id"`
			}
			if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil {
				t.Fatalf("decode POST /api/applications: %v; body=%s", err, createRec.Body.String())
			}
			createdID := created.Application.ID
			if createdID == "" {
				createdID = created.ID
			}
			if createdID == "" {
				t.Fatalf("POST /api/applications returned no id; body=%s", createRec.Body.String())
			}

			// Org A's application family-links -> 200, ONLY Org A data.
			flARec := doReq(http.MethodGet, "/api/applications/"+orgA.AppID+"/family-links", nil)
			if flARec.Code != http.StatusOK {
				t.Fatalf("GET /api/applications/{orgA}/family-links: got %d, want 200; body=%s", flARec.Code, flARec.Body.String())
			}
			if !strings.Contains(flARec.Body.String(), orgA.FamilyLinkID) {
				t.Fatalf("GET /api/applications/{orgA}/family-links missing orgA link %s; body=%s", orgA.FamilyLinkID, flARec.Body.String())
			}
			assertNoOrgBLeak(t, "GET /api/applications/{orgA}/family-links", flARec.Body.String(), orgB)

			// Cross-tenant probes on Org B's application -> 403/404, 0 leaks.
			flBRec := doReq(http.MethodGet, "/api/applications/"+orgB.AppID+"/family-links", nil)
			if flBRec.Code != http.StatusNotFound && flBRec.Code != http.StatusForbidden {
				t.Fatalf("GET /api/applications/{orgB}/family-links: got %d, want 403/404; body=%s", flBRec.Code, flBRec.Body.String())
			}
			assertNoOrgBLeak(t, "GET /api/applications/{orgB}/family-links", flBRec.Body.String(), orgB)

			patchBRec := doReq(http.MethodPatch, "/api/applications/"+orgB.AppID, map[string]any{
				"operation":     "update_intake",
				"applicantName": "Cross Tenant Tamper Attempt",
			})
			if patchBRec.Code != http.StatusNotFound && patchBRec.Code != http.StatusForbidden {
				t.Fatalf("PATCH /api/applications/{orgB}: got %d, want 403/404; body=%s", patchBRec.Code, patchBRec.Body.String())
			}
			assertNoOrgBLeak(t, "PATCH /api/applications/{orgB}", patchBRec.Body.String(), orgB)
		})

		t.Run("calendar_meetings_and_outlook", func(t *testing.T) {
			meetingsRec := doReq(http.MethodGet, "/api/meetings", nil)
			if meetingsRec.Code != http.StatusOK {
				t.Fatalf("GET /api/meetings: got %d, want 200; body=%s", meetingsRec.Code, meetingsRec.Body.String())
			}
			if !strings.Contains(meetingsRec.Body.String(), orgA.MeetingID) {
				t.Fatalf("GET /api/meetings missing orgA meeting %s; body=%s", orgA.MeetingID, meetingsRec.Body.String())
			}
			assertNoOrgBLeak(t, "GET /api/meetings", meetingsRec.Body.String(), orgB)

			getBMeetingRec := doReq(http.MethodGet, "/api/meetings/"+orgB.MeetingID, nil)
			if getBMeetingRec.Code != http.StatusNotFound && getBMeetingRec.Code != http.StatusForbidden {
				t.Fatalf("GET /api/meetings/{orgB}: got %d, want 403/404; body=%s", getBMeetingRec.Code, getBMeetingRec.Body.String())
			}
			assertNoOrgBLeak(t, "GET /api/meetings/{orgB}", getBMeetingRec.Body.String(), orgB)

			icsRec := doReq(http.MethodGet, "/api/calendar/meetings", nil)
			if icsRec.Code != http.StatusOK {
				t.Fatalf("GET /api/calendar/meetings: got %d, want 200; body=%s", icsRec.Code, icsRec.Body.String())
			}
			if !strings.Contains(icsRec.Body.String(), orgA.Canary) {
				t.Fatalf("GET /api/calendar/meetings missing orgA meeting; body=%s", icsRec.Body.String())
			}
			assertNoOrgBLeak(t, "GET /api/calendar/meetings", icsRec.Body.String(), orgB)

			outlookRec := doReq(http.MethodGet, "/api/calendar/outlook", nil)
			if outlookRec.Code != http.StatusOK {
				t.Fatalf("GET /api/calendar/outlook: got %d, want 200; body=%s", outlookRec.Code, outlookRec.Body.String())
			}
			assertNoOrgBLeak(t, "GET /api/calendar/outlook", outlookRec.Body.String(), orgB)
		})

		t.Run("consents_only_orgA", func(t *testing.T) {
			rec := doReq(http.MethodGet, "/api/consents?client="+orgA.ClientID, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /api/consents: got %d, want 200; body=%s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), orgA.ConsentID) {
				t.Fatalf("GET /api/consents missing orgA consent %s; body=%s", orgA.ConsentID, rec.Body.String())
			}
			assertNoOrgBLeak(t, "GET /api/consents", rec.Body.String(), orgB)
		})

		t.Run("rights_requests_only_orgA", func(t *testing.T) {
			rec := doReq(http.MethodGet, "/api/rights-requests", nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /api/rights-requests: got %d, want 200; body=%s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), orgA.RightsRequestID) {
				t.Fatalf("GET /api/rights-requests missing orgA rights request %s; body=%s", orgA.RightsRequestID, rec.Body.String())
			}
			assertNoOrgBLeak(t, "GET /api/rights-requests", rec.Body.String(), orgB)

			getBRec := doReq(http.MethodGet, "/api/rights-requests/"+orgB.RightsRequestID, nil)
			if getBRec.Code != http.StatusNotFound && getBRec.Code != http.StatusForbidden {
				t.Fatalf("GET /api/rights-requests/{orgB}: got %d, want 403/404; body=%s", getBRec.Code, getBRec.Body.String())
			}
			assertNoOrgBLeak(t, "GET /api/rights-requests/{orgB}", getBRec.Body.String(), orgB)
		})

		t.Run("webhooks_only_orgA", func(t *testing.T) {
			rec := doReq(http.MethodGet, "/api/webhooks", nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /api/webhooks: got %d, want 200; body=%s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), orgA.WebhookID) {
				t.Fatalf("GET /api/webhooks missing orgA webhook %s; body=%s", orgA.WebhookID, rec.Body.String())
			}
			assertNoOrgBLeak(t, "GET /api/webhooks", rec.Body.String(), orgB)
		})

		t.Run("api_keys_only_orgA", func(t *testing.T) {
			rec := doReq(http.MethodGet, "/api/keys", nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /api/keys: got %d, want 200; body=%s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), orgA.APIKeyID) {
				t.Fatalf("GET /api/keys missing orgA API key %s; body=%s", orgA.APIKeyID, rec.Body.String())
			}
			assertNoOrgBLeak(t, "GET /api/keys", rec.Body.String(), orgB)
		})

		t.Run("forms_only_orgA", func(t *testing.T) {
			rec := doReq(http.MethodGet, "/api/forms", nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /api/forms: got %d, want 200; body=%s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), orgA.FormID) {
				t.Fatalf("GET /api/forms missing orgA form %s; body=%s", orgA.FormID, rec.Body.String())
			}
			assertNoOrgBLeak(t, "GET /api/forms", rec.Body.String(), orgB)
		})

		t.Run("audit_events_reflect_writes_and_zero_orgB_events", func(t *testing.T) {
			rec := doReq(http.MethodGet, "/api/audit/events", nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /api/audit/events: got %d, want 200; body=%s", rec.Code, rec.Body.String())
			}
			body := rec.Body.String()
			if !strings.Contains(body, "application.created") {
				t.Fatalf("GET /api/audit/events missing application.created event from POST /api/applications; body=%s", body)
			}
			var parsed struct {
				Items []map[string]any `json:"items"`
			}
			if err := json.Unmarshal([]byte(body), &parsed); err != nil {
				t.Fatalf("decode GET /api/audit/events: %v; body=%s", err, body)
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
	}

	t.Run("verified_tenant_context_domains_under_nobypassrls", func(t *testing.T) {
		assertDomainMatrix(t, true, func(method, path string, body any) *httptest.ResponseRecorder {
			return doVerifiedTCRequest(t, domainRouter, method, path, body)
		})
	})

	// 3. Full live buildRouter session-cookie flow under NOBYPASSRLS.
	t.Run("full_buildRouter_session_auth_under_nobypassrls", func(t *testing.T) {
		liveClient := &authedHTTPClient{t: t, handler: liveRouter}

		liveRec := liveClient.do(http.MethodGet, "/api/live", nil, nil)
		if liveRec.Code != http.StatusOK {
			t.Fatalf("GET /api/live under NOBYPASSRLS: got %d, want 200; body=%s", liveRec.Code, liveRec.Body.String())
		}

		// Sign in via real /api/auth/sign-in/email (touches users, accounts, sessions — non-RLS tables).
		signInRec := liveClient.do(http.MethodPost, "/api/auth/sign-in/email", map[string]any{
			"email":    orgA.AdminEmail,
			"password": crossTenantPassword,
		}, nil)
		if signInRec.Code != http.StatusOK {
			t.Fatalf("POST /api/auth/sign-in/email under NOBYPASSRLS: got %d, want 200; body=%s", signInRec.Code, signInRec.Body.String())
		}

		// Real POST /api/organisations/active under NOBYPASSRLS (db.ScopeFor sets app.org_id).
		activeRec := liveClient.do(http.MethodPost, "/api/organisations/active", map[string]string{
			"organisationId": orgA.OrgID,
		}, nil)
		if activeRec.Code != http.StatusOK {
			t.Fatalf("POST /api/organisations/active under NOBYPASSRLS: got %d, want 200; body=%s", activeRec.Code, activeRec.Body.String())
		}

		// Real RequireTenant middleware resolves membership & roles under NOBYPASSRLS.
		assertDomainMatrix(t, false, func(method, path string, body any) *httptest.ResponseRecorder {
			return liveClient.do(method, path, body, nil)
		})

		// 4. All 6 pre-tenant lookup paths exercised end-to-end through the real
		//    buildRouter backed strictly by the NOBYPASSRLS appPool.
		t.Run("pretenant_1_org_switcher_under_nobypassrls", func(t *testing.T) {
			rec := liveClient.do(http.MethodGet, "/api/organisations", nil, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /api/organisations under NOBYPASSRLS: got %d, want 200; body=%s", rec.Code, rec.Body.String())
			}
			body := rec.Body.String()
			if !strings.Contains(body, orgA.OrgID) || !strings.Contains(body, orgA.OrgSlug) {
				t.Fatalf("GET /api/organisations missing orgA (%s/%s); body=%s", orgA.OrgID, orgA.OrgSlug, body)
			}
			assertNoOrgBLeak(t, "GET /api/organisations", body, orgB)

			// Also verify pagedata select-organisation endpoint under NOBYPASSRLS.
			pdRec := liveClient.do(http.MethodGet, "/api/page-data/select-organisation", nil, nil)
			if pdRec.Code != http.StatusOK {
				t.Fatalf("GET /api/page-data/select-organisation under NOBYPASSRLS: got %d, want 200; body=%s", pdRec.Code, pdRec.Body.String())
			}
			if !strings.Contains(pdRec.Body.String(), orgA.OrgID) {
				t.Fatalf("GET /api/page-data/select-organisation missing orgA %s; body=%s", orgA.OrgID, pdRec.Body.String())
			}
			assertNoOrgBLeak(t, "GET /api/page-data/select-organisation", pdRec.Body.String(), orgB)
		})

		t.Run("pretenant_2_api_key_bearer_auth_under_nobypassrls", func(t *testing.T) {
			keyTokA, err := crypto.GenerateAPIKey()
			if err != nil {
				t.Fatalf("GenerateAPIKey orgA: %v", err)
			}
			if _, err := adminPool.Exec(ctx, `
				INSERT INTO api_keys (id, organisation_id, name, key_hash, prefix, scopes, created_by_user_id, created_at, updated_at)
				VALUES ($1, $2, 'RLS Live v1 Key A', $3, $4, '["application:read-any"]'::jsonb, $5, now(), now())
			`, db.NewUUIDv7(), orgA.OrgID, keyTokA.Hash, keyTokA.Prefix, orgA.AdminUserID); err != nil {
				t.Fatalf("seed orgA live API key: %v", err)
			}

			req := httptest.NewRequest(http.MethodGet, "/api/v1/applications", nil)
			req.Header.Set("Authorization", "Bearer "+keyTokA.Raw)
			rec := httptest.NewRecorder()
			liveRouter.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /api/v1/applications with Bearer orgA key under NOBYPASSRLS: got %d, want 200; body=%s", rec.Code, rec.Body.String())
			}
			body := rec.Body.String()
			if !strings.Contains(body, orgA.AppID) {
				t.Fatalf("GET /api/v1/applications missing orgA app %s; body=%s", orgA.AppID, body)
			}
			assertNoOrgBLeak(t, "GET /api/v1/applications", body, orgB)

			// Unknown API key fails closed with 401.
			badReq := httptest.NewRequest(http.MethodGet, "/api/v1/applications", nil)
			badReq.Header.Set("Authorization", "Bearer bp_0000000000000000000000000000000000000000")
			badRec := httptest.NewRecorder()
			liveRouter.ServeHTTP(badRec, badReq)
			if badRec.Code != http.StatusUnauthorized {
				t.Fatalf("GET /api/v1/applications with unknown key: got %d, want 401; body=%s", badRec.Code, badRec.Body.String())
			}
		})

		t.Run("pretenant_3_public_form_lookup_under_nobypassrls", func(t *testing.T) {
			rawFormToken, err := crypto.NanoID(36)
			if err != nil {
				t.Fatalf("NanoID form token: %v", err)
			}
			if _, err := adminPool.Exec(ctx, `
				INSERT INTO form_invitations (
					id, organisation_id, form_id, token_hash, recipient_name,
					status, expires_at, sent_by_user_id, created_at, updated_at
				) VALUES ($1, $2, $3, $4, 'Public Form Recipient', 'pending', now() + interval '7 days', $5, now(), now())
			`, db.NewUUIDv7(), orgA.OrgID, orgA.FormID, crypto.SHA256Hex(rawFormToken), orgA.AdminUserID); err != nil {
				t.Fatalf("seed orgA form_invitation: %v", err)
			}

			req := httptest.NewRequest(http.MethodGet, "/api/page-data/public-forms/"+rawFormToken, nil)
			rec := httptest.NewRecorder()
			liveRouter.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /api/page-data/public-forms/{token} under NOBYPASSRLS: got %d, want 200; body=%s", rec.Code, rec.Body.String())
			}
			body := rec.Body.String()
			if !strings.Contains(body, `"status":"ok"`) || !strings.Contains(body, orgA.FormID) {
				t.Fatalf("GET /api/page-data/public-forms/{token} did not resolve orgA form %s; body=%s", orgA.FormID, body)
			}
			assertNoOrgBLeak(t, "GET /api/page-data/public-forms/{token}", body, orgB)
		})

		t.Run("pretenant_4_public_certificate_verify_under_nobypassrls", func(t *testing.T) {
			verifyCode, err := crypto.GenerateVerificationCode()
			if err != nil {
				t.Fatalf("GenerateVerificationCode: %v", err)
			}
			certID := db.NewUUIDv7()
			certRef := "CERT-2026-" + strings.ToUpper(strings.ReplaceAll(certID, "-", "")[24:])
			signedAt := time.Now().UTC().Truncate(time.Millisecond)
			if _, err := adminPool.Exec(ctx, `
				INSERT INTO certificates (
					id, organisation_id, application_id, decision_id,
					reference, status, payload_version, verification_code,
					signed_by_user_id, signed_at, created_at, updated_at
				) VALUES ($1, $2, $3, $4, $5, 'signed', 'legacy', $6, $7, $8, now(), now())
			`, certID, orgA.OrgID, orgA.AppID, orgA.DecisionID, certRef, verifyCode, orgA.AdminUserID, signedAt); err != nil {
				t.Fatalf("seed orgA certificate: %v", err)
			}

			req := httptest.NewRequest(http.MethodGet, "/api/page-data/verify/"+verifyCode, nil)
			rec := httptest.NewRecorder()
			liveRouter.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /api/page-data/verify/{code} under NOBYPASSRLS: got %d, want 200; body=%s", rec.Code, rec.Body.String())
			}
			body := rec.Body.String()
			if !strings.Contains(body, `"status":"ok"`) || !strings.Contains(body, certRef) || !strings.Contains(body, `"valid":true`) {
				t.Fatalf("GET /api/page-data/verify/{code} did not verify orgA cert %s; body=%s", certRef, body)
			}
			assertNoOrgBLeak(t, "GET /api/page-data/verify/{code}", body, orgB)
		})

		t.Run("pretenant_5_outlook_webhook_lookup_under_nobypassrls", func(t *testing.T) {
			subID := "sub-rls-" + db.NewUUIDv7()
			clientState := "cs-secret-" + db.NewUUIDv7()
			if _, err := adminPool.Exec(ctx, `
				INSERT INTO outlook_calendar_connections (
					id, organisation_id, user_id, microsoft_user_id,
					access_token_enc, refresh_token_enc, token_expires_at,
					scopes, outlook_calendar_id, outlook_calendar_name,
					status, subscription_id, subscription_client_state_hash,
					subscription_expires_at, created_at, updated_at
				) VALUES (
					$1, $2, $3, $4,
					'enc:v1:access', 'enc:v1:refresh', now() + interval '1 hour',
					'Calendars.ReadWrite', 'cal-rls-a', 'Committee Calendar',
					'active', $5, $6,
					now() + interval '2 days', now(), now()
				)
			`, db.NewUUIDv7(), orgA.OrgID, orgA.AdminUserID, "ms-rls-"+suffix, subID, crypto.SHA256Hex(clientState)); err != nil {
				t.Fatalf("seed orgA outlook_calendar_connection: %v", err)
			}

			payload, err := json.Marshal(map[string]any{
				"value": []map[string]any{
					{
						"subscriptionId": subID,
						"clientState":    clientState,
						"changeType":     "updated",
						"resource":       "me/events/evt-1",
					},
				},
			})
			if err != nil {
				t.Fatalf("marshal webhook payload: %v", err)
			}
			req := httptest.NewRequest(http.MethodPost, "/api/calendar/outlook/webhook", bytes.NewReader(payload))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			liveRouter.ServeHTTP(rec, req)
			if rec.Code != http.StatusAccepted {
				t.Fatalf("POST /api/calendar/outlook/webhook under NOBYPASSRLS: got %d, want 202; body=%s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), `"accepted":1`) {
				t.Fatalf("POST /api/calendar/outlook/webhook did not accept orgA notification; body=%s", rec.Body.String())
			}

			// Mismatched clientState is rejected cleanly (accepted: 0).
			badPayload, _ := json.Marshal(map[string]any{
				"value": []map[string]any{
					{
						"subscriptionId": subID,
						"clientState":    "wrong-client-state",
						"changeType":     "updated",
						"resource":       "me/events/evt-1",
					},
				},
			})
			badReq := httptest.NewRequest(http.MethodPost, "/api/calendar/outlook/webhook", bytes.NewReader(badPayload))
			badReq.Header.Set("Content-Type", "application/json")
			badRec := httptest.NewRecorder()
			liveRouter.ServeHTTP(badRec, badReq)
			if badRec.Code != http.StatusAccepted || !strings.Contains(badRec.Body.String(), `"accepted":0`) {
				t.Fatalf("POST /api/calendar/outlook/webhook bad clientState: code=%d body=%s, want 202 accepted:0", badRec.Code, badRec.Body.String())
			}
		})

		t.Run("pretenant_6_public_correspondence_lookup_under_nobypassrls", func(t *testing.T) {
			rawCorrToken, err := crypto.NanoID(36)
			if err != nil {
				t.Fatalf("NanoID correspondence token: %v", err)
			}
			corrSubject := "RLS Public Letter Subject " + orgA.Canary
			corrBody := "RLS Public Letter Body " + orgA.Canary
			if _, err := adminPool.Exec(ctx, `
				INSERT INTO correspondence_items (
					id, organisation_id, application_id, kind, channel, status,
					subject_template, body_template, rendered_subject, rendered_body,
					portal_token_hash, portal_expires_at, sent_by_user_id, sent_at,
					created_by_user_id, created_at, updated_at
				) VALUES (
					$1, $2, $3, 'general', 'email', 'sent',
					$4, $5, $4, $5,
					$6, now() + interval '14 days', $7, now(),
					$7, now(), now()
				)
			`, db.NewUUIDv7(), orgA.OrgID, orgA.AppID, corrSubject, corrBody, crypto.SHA256Hex(rawCorrToken), orgA.AdminUserID); err != nil {
				t.Fatalf("seed orgA correspondence_item: %v", err)
			}

			req := httptest.NewRequest(http.MethodGet, "/api/page-data/public-correspondence/"+rawCorrToken, nil)
			rec := httptest.NewRecorder()
			liveRouter.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /api/page-data/public-correspondence/{token} under NOBYPASSRLS: got %d, want 200; body=%s", rec.Code, rec.Body.String())
			}
			body := rec.Body.String()
			if !strings.Contains(body, `"status":"ok"`) || !strings.Contains(body, corrSubject) || !strings.Contains(body, corrBody) {
				t.Fatalf("GET /api/page-data/public-correspondence/{token} did not resolve orgA letter; body=%s", body)
			}
			assertNoOrgBLeak(t, "GET /api/page-data/public-correspondence/{token}", body, orgB)
		})
	})
}
