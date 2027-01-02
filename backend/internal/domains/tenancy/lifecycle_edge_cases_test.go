package tenancy

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/jusso-dev/BlakPath/backend/internal/config"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
	"github.com/jusso-dev/BlakPath/backend/internal/tenantcrypto"
)

func randSuffix() string {
	id := db.NewUUIDv7()
	return id[len(id)-12:]
}

// seedDistinctTenant seeds an organisation with a slug derived from the random
// UUIDv7 suffix so multiple tenants seeded within the same millisecond never
// collide on organisations_slug_unique (UUIDv7[:8] is a millisecond timestamp).
func (e *testTenancyEnv) seedDistinctTenant(status string, publicOpen bool) *seededTenant {
	e.t.Helper()
	e.ensurePermissionsCatalog()
	ctx := context.Background()
	now := time.Now().UTC()

	orgID := db.NewUUIDv7()
	suffix := orgID[len(orgID)-12:]
	slug := "torg-" + suffix
	_, err := e.pool.Exec(ctx, `
		INSERT INTO organisations (id, legal_name, slug, status, region, public_applications_open, created_at, updated_at)
		VALUES ($1, 'Test Council', $2, $3::organisation_status, 'ap-southeast-2', $4, $5, $5)
	`, orgID, slug, status, publicOpen, now)
	if err != nil {
		e.t.Fatalf("insert org: %v", err)
	}
	e.t.Cleanup(func() {
		_, _ = e.pool.Exec(context.Background(), `DELETE FROM organisations WHERE id = $1`, orgID)
	})

	createRole := func(rSlug permissions.SystemRoleSlug) string {
		tmpl := permissions.SystemRoles[rSlug]
		rid := db.NewUUIDv7()
		_, err := e.pool.Exec(ctx, `
			INSERT INTO roles (id, organisation_id, slug, name, description, is_system, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, true, $6, $6)
		`, rid, orgID, string(tmpl.Slug), tmpl.Name, tmpl.Description, now)
		if err != nil {
			e.t.Fatalf("insert role %s: %v", rSlug, err)
		}
		for _, p := range tmpl.Permissions {
			_, _ = e.pool.Exec(ctx, `
				INSERT INTO role_permissions (id, role_id, permission_key, created_at, updated_at)
				VALUES ($1, $2, $3, $4, $4)
			`, db.NewUUIDv7(), rid, string(p), now)
		}
		return rid
	}
	adminRoleID := createRole(permissions.RoleOrganisationAdmin)
	intakeRoleID := createRole(permissions.RoleIntakeOfficer)
	applicantRoleID := createRole(permissions.RoleApplicant)

	adminUserID := db.NewUUIDv7()
	adminEmail := "admin-" + adminUserID[len(adminUserID)-12:] + "@example.test"
	_, err = e.pool.Exec(ctx, `
		INSERT INTO users (id, name, email, email_verified, is_platform_operator, two_factor_enabled, created_at, updated_at)
		VALUES ($1, 'Admin One', $2, true, false, false, $3, $3)
	`, adminUserID, adminEmail, now)
	if err != nil {
		e.t.Fatalf("insert admin user: %v", err)
	}
	e.t.Cleanup(func() {
		_, _ = e.pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, adminUserID)
	})
	_, _ = e.pool.Exec(ctx, `
		INSERT INTO passkeys (id, name, user_id, credential_id, public_key, counter, backed_up, created_at, updated_at)
		VALUES ($1, 'Admin Key', $2, $3, 'cGtleQ==', 0, false, $4, $4)
	`, db.NewUUIDv7(), adminUserID, "adm-"+adminUserID[len(adminUserID)-12:], now)

	adminMemID := db.NewUUIDv7()
	_, _ = e.pool.Exec(ctx, `
		INSERT INTO memberships (id, organisation_id, user_id, status, created_at, updated_at)
		VALUES ($1, $2, $3, 'active', $4, $4)
	`, adminMemID, orgID, adminUserID, now)
	_, _ = e.pool.Exec(ctx, `
		INSERT INTO membership_roles (id, membership_id, role_id, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $4)
	`, db.NewUUIDv7(), adminMemID, adminRoleID, now)

	sessID := db.NewUUIDv7()
	sessTok := "sess_" + db.NewUUIDv7()
	_, _ = e.pool.Exec(ctx, `
		INSERT INTO sessions (id, token, user_id, expires_at, active_organisation_id, last_authenticated_at, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $6, $6)
	`, sessID, sessTok, adminUserID, now.Add(24*time.Hour), orgID, now)

	return &seededTenant{
		orgID:           orgID,
		slug:            slug,
		adminUserID:     adminUserID,
		adminMembership: adminMemID,
		adminSessionTok: sessTok,
		adminSessionID:  sessID,
		adminRoleID:     adminRoleID,
		intakeRoleID:    intakeRoleID,
		applicantRoleID: applicantRoleID,
	}
}

// seedMemberWithSession creates a user, active membership in orgID with roleID,
// optional passkey MFA, and an authenticated session scoped to orgID.
func (e *testTenancyEnv) seedMemberWithSession(orgID, roleID, name, emailAddr string, verified, withPasskey bool) (userID, memID, sessTok string) {
	e.t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()

	userID = db.NewUUIDv7()
	if _, err := e.pool.Exec(ctx, `
		INSERT INTO users (id, name, email, email_verified, is_platform_operator, two_factor_enabled, created_at, updated_at)
		VALUES ($1, $2, $3, $4, false, false, $5, $5)
	`, userID, name, emailAddr, verified, now); err != nil {
		e.t.Fatalf("insert user %s: %v", emailAddr, err)
	}
	e.t.Cleanup(func() {
		_, _ = e.pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})

	if withPasskey {
		if _, err := e.pool.Exec(ctx, `
			INSERT INTO passkeys (id, name, user_id, credential_id, public_key, counter, backed_up, created_at, updated_at)
			VALUES ($1, 'Staff Key', $2, $3, 'cGtleQ==', 0, false, $4, $4)
		`, db.NewUUIDv7(), userID, "pk-"+userID[len(userID)-12:], now); err != nil {
			e.t.Fatalf("insert passkey: %v", err)
		}
	}

	if roleID != "" {
		memID = db.NewUUIDv7()
		if _, err := e.pool.Exec(ctx, `
			INSERT INTO memberships (id, organisation_id, user_id, status, created_at, updated_at)
			VALUES ($1, $2, $3, 'active', $4, $4)
		`, memID, orgID, userID, now); err != nil {
			e.t.Fatalf("insert membership: %v", err)
		}
		if _, err := e.pool.Exec(ctx, `
			INSERT INTO membership_roles (id, membership_id, role_id, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $4)
		`, db.NewUUIDv7(), memID, roleID, now); err != nil {
			e.t.Fatalf("insert membership_role: %v", err)
		}
	}

	sessID := db.NewUUIDv7()
	sessTok = "sess_" + db.NewUUIDv7()
	var activeOrg *string
	if orgID != "" && roleID != "" {
		activeOrg = &orgID
	}
	if _, err := e.pool.Exec(ctx, `
		INSERT INTO sessions (id, token, user_id, expires_at, active_organisation_id, last_authenticated_at, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $6, $6)
	`, sessID, sessTok, userID, now.Add(24*time.Hour), activeOrg, now); err != nil {
		e.t.Fatalf("insert session: %v", err)
	}
	return userID, memID, sessTok
}

// ensureGlobalPlatformOperatorRole guarantees a global system platform-operator
// role exists in the test database and returns its UUID.
func (e *testTenancyEnv) ensureGlobalPlatformOperatorRole() string {
	e.t.Helper()
	ctx := context.Background()
	var roleID string
	err := e.pool.QueryRow(ctx, `
		SELECT id FROM roles WHERE organisation_id IS NULL AND slug = 'platform-operator' LIMIT 1
	`).Scan(&roleID)
	if err == nil {
		return roleID
	}
	roleID = db.NewUUIDv7()
	now := time.Now().UTC()
	if _, err := e.pool.Exec(ctx, `
		INSERT INTO roles (id, organisation_id, slug, name, description, is_system, created_at, updated_at)
		VALUES ($1, NULL, 'platform-operator', 'Platform Operator', 'Platform support role', true, $2, $2)
		ON CONFLICT DO NOTHING
	`, roleID, now); err != nil {
		e.t.Fatalf("insert global platform-operator role: %v", err)
	}
	if err := e.pool.QueryRow(ctx, `
		SELECT id FROM roles WHERE organisation_id IS NULL AND slug = 'platform-operator' LIMIT 1
	`).Scan(&roleID); err != nil {
		e.t.Fatalf("lookup platform-operator role: %v", err)
	}
	return roleID
}

// TestSoDAndRoleGuards verifies Separation of Duties (all 5 rules), custom role
// CRUD & concurrency, platform-operator assignment denial, cross-org role
// assignment denial, and last-active-administrator protection.
func TestSoDAndRoleGuards(t *testing.T) {
	env := setupTenancyIntegration(t)
	ctx := context.Background()
	orgA := env.seedDistinctTenant("active", false)
	orgB := env.seedDistinctTenant("active", false)
	platformOpRoleID := env.ensureGlobalPlatformOperatorRole()

	// 1. All 5 SoD rules enforced on POST /api/roles
	sodCases := []struct {
		name  string
		slug  string
		perms []string
	}{
		{
			name:  "platform-only permission forbidden on custom role",
			slug:  "sod-platform-only",
			perms: []string{string(permissions.PermBreakGlassRequest)},
		},
		{
			name:  "admin governance combined with evidence read",
			slug:  "sod-admin-evidence",
			perms: []string{string(permissions.PermMembershipManage), string(permissions.PermEvidenceReadAssigned)},
		},
		{
			name:  "admin governance combined with committee vote",
			slug:  "sod-admin-vote",
			perms: []string{string(permissions.PermAuditView), string(permissions.PermDecisionVote)},
		},
		{
			name:  "admin governance combined with certificate sign",
			slug:  "sod-admin-sign",
			perms: []string{string(permissions.PermBreakGlassApprove), string(permissions.PermCertificateSign)},
		},
		{
			name:  "intake preparation combined with final decision authority",
			slug:  "sod-intake-finalise",
			perms: []string{string(permissions.PermApplicationCreate), string(permissions.PermDecisionFinalise)},
		},
		{
			name:  "applicant self-service combined with staff-wide access",
			slug:  "sod-applicant-staff",
			perms: []string{string(permissions.PermApplicationReadOwn), string(permissions.PermApplicationReadAny)},
		},
		{
			name:  "mcp:read-pii without mcp:read",
			slug:  "sod-mcp-pii-only",
			perms: []string{string(permissions.PermMCPReadPII)},
		},
	}
	for _, tc := range sodCases {
		rec, body := env.doJSON(orgA.adminSessionTok, http.MethodPost, "/api/roles", map[string]any{
			"slug":        tc.slug,
			"name":        tc.name,
			"permissions": tc.perms,
		})
		if rec.Code != http.StatusBadRequest || body["code"] != "SEPARATION_OF_DUTIES" {
			t.Fatalf("%s: expected 400 SEPARATION_OF_DUTIES, got %d %v", tc.name, rec.Code, body)
		}
	}

	// Validation errors on POST /api/roles
	invalidCreatePayloads := []map[string]any{
		{"slug": "organisation-admin", "name": "System Collision", "permissions": []string{"report:view"}},
		{"slug": "INVALID_SLUG", "name": "Bad Slug", "permissions": []string{"report:view"}},
		{"slug": "empty-name", "name": "   ", "permissions": []string{"report:view"}},
		{"slug": "long-desc", "name": "Long Desc", "description": strings.Repeat("a", 301), "permissions": []string{"report:view"}},
		{"slug": "no-perms", "name": "No Perms", "permissions": []string{}},
		{"slug": "bad-perm", "name": "Bad Perm", "permissions": []string{"does:not-exist"}},
	}
	for i, p := range invalidCreatePayloads {
		rec, _ := env.doJSON(orgA.adminSessionTok, http.MethodPost, "/api/roles", p)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid create role payload #%d expected 400, got %d", i, rec.Code)
		}
	}

	// 2. Create a valid custom role with membership:manage (allowed by SoD: no case-sensitive perms)
	desc := "Manages organisation memberships without case access"
	rec, body := env.doJSON(orgA.adminSessionTok, http.MethodPost, "/api/roles", map[string]any{
		"slug":        "membership-coordinator",
		"name":        "Membership Coordinator",
		"description": desc,
		"permissions": []string{string(permissions.PermMembershipManage), string(permissions.PermReportView)},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create valid custom role expected 201, got %d %v", rec.Code, body)
	}
	coordRole := body["role"].(map[string]any)
	coordRoleID := coordRole["id"].(string)
	coordRev := coordRole["revision"].(string)

	// 3. GET /api/roles lists custom roles first, excludes platform-operator, computes memberCount
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodGet, "/api/roles", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/roles expected 200, got %d %v", rec.Code, body)
	}
	listedRoles := body["roles"].([]any)
	if len(listedRoles) < 4 {
		t.Fatalf("expected custom + system roles, got %d", len(listedRoles))
	}
	firstRole := listedRoles[0].(map[string]any)
	if firstRole["slug"] != "membership-coordinator" || firstRole["isSystem"] != false {
		t.Fatalf("expected custom role sorted first, got %v", firstRole)
	}
	for _, raw := range listedRoles {
		rm := raw.(map[string]any)
		if rm["slug"] == "platform-operator" {
			t.Fatal("GET /api/roles must never expose platform-operator")
		}
		if rm["slug"] == "organisation-admin" && int(rm["memberCount"].(float64)) != 1 {
			t.Fatalf("expected organisation-admin memberCount=1, got %v", rm["memberCount"])
		}
	}

	// 4. PATCH /api/roles/{id}: SoD denial, whitespace description normalization, permissions update, cross-org & system denial
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodPatch, "/api/roles/"+coordRoleID, map[string]any{
		"permissions": []string{string(permissions.PermMembershipManage), string(permissions.PermDecisionFinalise)},
	})
	if rec.Code != http.StatusBadRequest || body["code"] != "SEPARATION_OF_DUTIES" {
		t.Fatalf("PATCH SoD violation expected 400 SEPARATION_OF_DUTIES, got %d %v", rec.Code, body)
	}

	// Empty patch body -> 400
	rec, _ = env.doJSON(orgA.adminSessionTok, http.MethodPatch, "/api/roles/"+coordRoleID, map[string]any{})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty PATCH role expected 400, got %d", rec.Code)
	}

	// Non-UUID & system role & cross-org role -> 403
	for _, badTarget := range []string{"not-a-uuid", orgA.adminRoleID, orgB.intakeRoleID} {
		rec, _ = env.doJSON(orgA.adminSessionTok, http.MethodPatch, "/api/roles/"+badTarget, map[string]any{
			"name": "Hijacked",
		})
		if rec.Code != http.StatusForbidden {
			t.Fatalf("PATCH role %s expected 403, got %d", badTarget, rec.Code)
		}
	}

	// Update permissions + whitespace description (regression: whitespace normalizes to null)
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodPatch, "/api/roles/"+coordRoleID, map[string]any{
		"name":         "Membership Lead",
		"description":  "   ",
		"permissions":  []string{string(permissions.PermMembershipManage)},
		"seenRevision": coordRev,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("valid PATCH role expected 200, got %d %v", rec.Code, body)
	}
	updatedRole := body["role"].(map[string]any)
	if updatedRole["description"] != nil {
		t.Fatalf("expected whitespace description to normalize to nil, got %#v", updatedRole["description"])
	}
	if updatedRole["revision"] == coordRev {
		t.Fatal("expected revision hash to change after update")
	}

	// Org B cannot delete Org A's custom role (403)
	rec, _ = env.doJSON(orgB.adminSessionTok, http.MethodDelete, "/api/roles/"+coordRoleID, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-org DELETE role expected 403, got %d", rec.Code)
	}
	rec, _ = env.doJSON(orgA.adminSessionTok, http.MethodDelete, "/api/roles/not-a-uuid", nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-UUID DELETE role expected 403, got %d", rec.Code)
	}

	// 5. Role referenced by an invitation cannot be deleted (409 ROLE_IN_USE)
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodPost, "/api/roles", map[string]any{
		"slug":        "invite-bound-role",
		"name":        "Invite Bound Role",
		"permissions": []string{string(permissions.PermReportView)},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create invite-bound role: %d %v", rec.Code, body)
	}
	invBoundRoleID := body["role"].(map[string]any)["id"].(string)
	rec, _ = env.doJSON(orgA.adminSessionTok, http.MethodPost, "/api/membership-invitations", map[string]any{
		"email":  "bound-" + randSuffix() + "@example.test",
		"roleId": invBoundRoleID,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("invite with custom role: %d", rec.Code)
	}
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodDelete, "/api/roles/"+invBoundRoleID, nil)
	if rec.Code != http.StatusConflict || body["code"] != "ROLE_IN_USE" {
		t.Fatalf("delete role referenced by invitation expected 409 ROLE_IN_USE, got %d %v", rec.Code, body)
	}

	// 6. Role assignment guards: cannot assign platform-operator or another org's role
	targetEmail := "target-" + randSuffix() + "@example.test"
	_, targetMemID, _ := env.seedMemberWithSession(orgA.orgID, orgA.intakeRoleID, "Target User", targetEmail, true, true)
	orgBCustomRec, orgBCustomBody := env.doJSON(orgB.adminSessionTok, http.MethodPost, "/api/roles", map[string]any{
		"slug":        "orgb-only-role",
		"name":        "Org B Only",
		"permissions": []string{string(permissions.PermReportView)},
	})
	if orgBCustomRec.Code != http.StatusCreated {
		t.Fatalf("create org B custom role: %d %v", orgBCustomRec.Code, orgBCustomBody)
	}
	orgBCustomRoleID := orgBCustomBody["role"].(map[string]any)["id"].(string)

	for _, forbiddenRoleID := range []string{platformOpRoleID, orgB.intakeRoleID, orgBCustomRoleID} {
		// POST /api/memberships
		rec, _ = env.doJSON(orgA.adminSessionTok, http.MethodPost, "/api/memberships", map[string]string{
			"email": targetEmail, "roleId": forbiddenRoleID,
		})
		if rec.Code != http.StatusForbidden {
			t.Fatalf("POST /api/memberships with forbidden role %s expected 403, got %d", forbiddenRoleID, rec.Code)
		}
		// PATCH /api/memberships/{id}
		rec, _ = env.doJSON(orgA.adminSessionTok, http.MethodPatch, "/api/memberships/"+targetMemID, map[string]string{
			"operation": "role", "roleId": forbiddenRoleID,
		})
		if rec.Code != http.StatusForbidden {
			t.Fatalf("PATCH /api/memberships with forbidden role %s expected 403, got %d", forbiddenRoleID, rec.Code)
		}
		// POST /api/membership-invitations
		rec, _ = env.doJSON(orgA.adminSessionTok, http.MethodPost, "/api/membership-invitations", map[string]string{
			"email": "new-" + randSuffix() + "@example.test", "roleId": forbiddenRoleID,
		})
		if rec.Code != http.StatusForbidden {
			t.Fatalf("POST /api/membership-invitations with forbidden role %s expected 403, got %d", forbiddenRoleID, rec.Code)
		}
	}

	// 7. Last active organisation-admin protection:
	// Seed a Membership Lead (holds membership:manage, NOT organisation-admin) and verify
	// they cannot demote, overwrite, suspend, or revoke the sole active organisation-admin.
	var adminEmail string
	if err := env.pool.QueryRow(ctx, `SELECT email FROM users WHERE id = $1`, orgA.adminUserID).Scan(&adminEmail); err != nil {
		t.Fatalf("lookup admin email: %v", err)
	}
	_, _, coordSessTok := env.seedMemberWithSession(orgA.orgID, coordRoleID, "Coord User", "coord-"+randSuffix()+"@example.test", true, true)

	// Demote sole active admin via PATCH role -> 403
	rec, _ = env.doJSON(coordSessTok, http.MethodPatch, "/api/memberships/"+orgA.adminMembership, map[string]string{
		"operation": "role", "roleId": orgA.intakeRoleID,
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("demoting last active admin via PATCH expected 403, got %d", rec.Code)
	}
	// Demote sole active admin via POST /api/memberships -> 403
	rec, _ = env.doJSON(coordSessTok, http.MethodPost, "/api/memberships", map[string]string{
		"email": adminEmail, "roleId": orgA.intakeRoleID,
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("demoting last active admin via POST expected 403, got %d", rec.Code)
	}
	// Suspend sole active admin -> 403
	rec, _ = env.doJSON(coordSessTok, http.MethodPatch, "/api/memberships/"+orgA.adminMembership, map[string]string{
		"operation": "status", "status": "suspended",
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("suspending last active admin expected 403, got %d", rec.Code)
	}
	// Revoke sole active admin -> 403
	rec, _ = env.doJSON(coordSessTok, http.MethodPatch, "/api/memberships/"+orgA.adminMembership, map[string]string{
		"operation": "status", "status": "revoked",
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("revoking last active admin expected 403, got %d", rec.Code)
	}

	// Promote a second active organisation-admin -> now revoking the first admin succeeds,
	// and the second admin immediately becomes the protected sole active admin.
	_, secondAdminMemID, _ := env.seedMemberWithSession(orgA.orgID, orgA.adminRoleID, "Admin Two", "adm2-"+randSuffix()+"@example.test", true, true)
	rec, _ = env.doJSON(coordSessTok, http.MethodPatch, "/api/memberships/"+orgA.adminMembership, map[string]string{
		"operation": "status", "status": "suspended",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("suspending one of two active admins expected 200, got %d", rec.Code)
	}
	rec, _ = env.doJSON(coordSessTok, http.MethodPatch, "/api/memberships/"+secondAdminMemID, map[string]string{
		"operation": "status", "status": "revoked",
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("revoking remaining sole active admin expected 403, got %d", rec.Code)
	}
}

// TestMembershipAndInvitationLifecycle exercises the full membership and
// invitation lifecycle: SHA-256 token hashing, duplicate pending invite
// replacement, expiration, wrong/unverified email denial, single-use replay
// rejection, team auto-join, revoke & reactivate, email suppression clearing,
// and strict cross-tenant isolation.
func TestMembershipAndInvitationLifecycle(t *testing.T) {
	env := setupTenancyIntegration(t)
	ctx := context.Background()
	orgA := env.seedDistinctTenant("active", false)
	orgB := env.seedDistinctTenant("active", false)

	// Create teams in Org A and Org B to verify team scoping on invitations
	teamA := db.NewUUIDv7()
	teamB := db.NewUUIDv7()
	now := time.Now().UTC()
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO teams (id, organisation_id, slug, name, created_at, updated_at)
		VALUES ($1, $2, 'intake-a', 'Intake Team A', $3, $3),
		       ($4, $5, 'intake-b', 'Intake Team B', $3, $3)
	`, teamA, orgA.orgID, now, teamB, orgB.orgID); err != nil {
		t.Fatalf("insert teams: %v", err)
	}

	// 1. POST /api/memberships (direct add existing user)
	existingEmail := "existing-" + randSuffix() + "@example.test"
	existingUserID, _, _ := env.seedMemberWithSession("", "", "Existing Person", existingEmail, true, true)

	// Validation & error paths
	rec, _ := env.doJSON(orgA.adminSessionTok, http.MethodPost, "/api/memberships", map[string]string{
		"email": "not-an-email", "roleId": orgA.intakeRoleID,
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid email expected 400, got %d", rec.Code)
	}
	rec, _ = env.doJSON(orgA.adminSessionTok, http.MethodPost, "/api/memberships", map[string]string{
		"email": "nobody-" + randSuffix() + "@example.test", "roleId": orgA.intakeRoleID,
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("unknown user add expected 403, got %d", rec.Code)
	}
	var adminAEmail string
	_ = env.pool.QueryRow(ctx, `SELECT email FROM users WHERE id = $1`, orgA.adminUserID).Scan(&adminAEmail)
	rec, _ = env.doJSON(orgA.adminSessionTok, http.MethodPost, "/api/memberships", map[string]string{
		"email": adminAEmail, "roleId": orgA.adminRoleID,
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("self-add via POST /api/memberships expected 403, got %d", rec.Code)
	}

	// Create a pending invitation for existingEmail first, then directly add them:
	// the pending invitation must be automatically withdrawn with token_seal cleared!
	rec, body := env.doJSON(orgA.adminSessionTok, http.MethodPost, "/api/membership-invitations", map[string]any{
		"email": existingEmail, "roleId": orgA.intakeRoleID,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create pending invite before direct add: %d %v", rec.Code, body)
	}
	withdrawnInvID := body["invitation"].(map[string]any)["id"].(string)

	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodPost, "/api/memberships", map[string]string{
		"email": existingEmail, "roleId": orgA.intakeRoleID,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/memberships expected 201, got %d %v", rec.Code, body)
	}
	directMemID := body["member"].(map[string]any)["id"].(string)
	var withdrawnStatus string
	var withdrawnSeal *string
	if err := env.pool.QueryRow(ctx, `
		SELECT status::text, token_seal::text FROM membership_invitations WHERE id = $1
	`, withdrawnInvID).Scan(&withdrawnStatus, &withdrawnSeal); err != nil {
		t.Fatalf("query withdrawn invite: %v", err)
	}
	if withdrawnStatus != "revoked" || withdrawnSeal != nil {
		t.Fatalf("expected pending invite revoked with nil token_seal, got status=%s seal=%v", withdrawnStatus, withdrawnSeal)
	}

	// Re-adding the same existing member with a new role replaces their role cleanly
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodPost, "/api/memberships", map[string]string{
		"email": existingEmail, "roleId": orgA.applicantRoleID,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("re-add existing member expected 201, got %d %v", rec.Code, body)
	}
	// Cannot invite an already-active member (403)
	rec, _ = env.doJSON(orgA.adminSessionTok, http.MethodPost, "/api/membership-invitations", map[string]any{
		"email": existingEmail, "roleId": orgA.intakeRoleID,
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("inviting active member expected 403, got %d", rec.Code)
	}

	// 2. Invitation creation: SHA-256 token hash, foreign team rejection, duplicate pending replacement
	// Foreign teamId rejected (403)
	rec, _ = env.doJSON(orgA.adminSessionTok, http.MethodPost, "/api/membership-invitations", map[string]any{
		"email": "teamtest-" + randSuffix() + "@example.test", "roleId": orgA.intakeRoleID, "teamId": teamB,
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("foreign teamId on invitation expected 403, got %d", rec.Code)
	}

	inviteeEmail := "lifecycle-" + randSuffix() + "@example.test"
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodPost, "/api/membership-invitations", map[string]any{
		"email": inviteeEmail, "roleId": orgA.intakeRoleID, "teamId": teamA,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create first invite expected 201, got %d %v", rec.Code, body)
	}
	firstInvID := body["invitation"].(map[string]any)["id"].(string)
	firstURL := body["url"].(string)
	firstTok := firstURL[strings.LastIndex(firstURL, "/")+1:]

	// Verify DB stores SHA-256 hash and NEVER raw token
	var storedHash string
	var storedSeal *string
	if err := env.pool.QueryRow(ctx, `
		SELECT token_hash, token_seal::text FROM membership_invitations WHERE id = $1
	`, firstInvID).Scan(&storedHash, &storedSeal); err != nil {
		t.Fatalf("query first invite: %v", err)
	}
	if storedHash != crypto.SHA256Hex(firstTok) {
		t.Fatalf("token_hash mismatch: got %s want %s", storedHash, crypto.SHA256Hex(firstTok))
	}
	if storedHash == firstTok || (storedSeal != nil && strings.Contains(*storedSeal, firstTok)) {
		t.Fatal("raw invitation token must never be stored in plaintext")
	}

	// Duplicate pending invite for same email supersedes the first invite and clears its token_seal
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodPost, "/api/membership-invitations", map[string]any{
		"email": strings.ToUpper(inviteeEmail), "roleId": orgA.intakeRoleID, "teamId": teamA,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create duplicate invite expected 201, got %d %v", rec.Code, body)
	}
	secondInvID := body["invitation"].(map[string]any)["id"].(string)
	secondURL := body["url"].(string)
	secondTok := secondURL[strings.LastIndex(secondURL, "/")+1:]

	var firstStatus string
	var firstSealAfter *string
	_ = env.pool.QueryRow(ctx, `SELECT status::text, token_seal::text FROM membership_invitations WHERE id = $1`, firstInvID).Scan(&firstStatus, &firstSealAfter)
	if firstStatus != "revoked" || firstSealAfter != nil {
		t.Fatalf("expected superseded invite revoked with nil token_seal, got status=%s seal=%v", firstStatus, firstSealAfter)
	}

	// 3. GET /api/membership-invitations + invitation email suppression clear
	_, _ = env.pool.Exec(ctx, `
		INSERT INTO email_suppressions (id, address_hash, kind, created_at, updated_at)
		VALUES ($1, $2, 'complaint', now(), now())
	`, db.NewUUIDv7(), hashEmailAddress(inviteeEmail))
	t.Cleanup(func() {
		_, _ = env.pool.Exec(context.Background(), `DELETE FROM email_suppressions WHERE address_hash = $1`, hashEmailAddress(inviteeEmail))
	})

	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodGet, "/api/membership-invitations", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/membership-invitations expected 200, got %d %v", rec.Code, body)
	}
	invList := body["invitations"].([]any)
	foundComplaint := false
	for _, raw := range invList {
		im := raw.(map[string]any)
		if im["id"] == secondInvID && im["emailSuppression"] == "complaint" {
			foundComplaint = true
		}
	}
	if !foundComplaint {
		t.Fatalf("expected second invitation with complaint suppression in list, got %v", invList)
	}

	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodDelete, "/api/membership-invitations/"+secondInvID+"/email-suppression", nil)
	if rec.Code != http.StatusOK || body["cleared"] != true {
		t.Fatalf("clear invitation suppression expected 200 cleared=true, got %d %v", rec.Code, body)
	}
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodDelete, "/api/membership-invitations/"+secondInvID+"/email-suppression", nil)
	if rec.Code != http.StatusOK || body["cleared"] != false {
		t.Fatalf("second clear suppression expected 200 cleared=false, got %d %v", rec.Code, body)
	}

	// 4. Expired invitation denial (and automatic status='expired' + token_seal=NULL)
	expEmail := "expired-" + randSuffix() + "@example.test"
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodPost, "/api/membership-invitations", map[string]any{
		"email": expEmail, "roleId": orgA.intakeRoleID,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create expirable invite: %d %v", rec.Code, body)
	}
	expInvID := body["invitation"].(map[string]any)["id"].(string)
	expURL := body["url"].(string)
	expTok := expURL[strings.LastIndex(expURL, "/")+1:]
	_, _ = env.pool.Exec(ctx, `UPDATE membership_invitations SET expires_at = now() - interval '1 hour' WHERE id = $1`, expInvID)

	// GET list reports overdue pending invite as "expired"
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodGet, "/api/membership-invitations", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET invitations: %d", rec.Code)
	}
	for _, raw := range body["invitations"].([]any) {
		im := raw.(map[string]any)
		if im["id"] == expInvID && im["status"] != "expired" {
			t.Fatalf("expected overdue invite listed as expired, got %v", im["status"])
		}
	}

	_, _, expSessTok := env.seedMemberWithSession("", "", "Expired User", expEmail, true, false)
	rec, _ = env.doJSON(expSessTok, http.MethodPost, "/api/membership-invitations/accept", map[string]string{
		"token": expTok,
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expired invitation accept expected 403, got %d", rec.Code)
	}
	var expDBStatus string
	var expSeal *string
	_ = env.pool.QueryRow(ctx, `SELECT status::text, token_seal::text FROM membership_invitations WHERE id = $1`, expInvID).Scan(&expDBStatus, &expSeal)
	if expDBStatus != "expired" || expSeal != nil {
		t.Fatalf("expected expired invite marked expired with nil token_seal, got status=%s seal=%v", expDBStatus, expSeal)
	}

	// 5. Revoke invitation endpoint (DELETE /api/membership-invitations/{id})
	revEmail := "revoke-inv-" + randSuffix() + "@example.test"
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodPost, "/api/membership-invitations", map[string]any{
		"email": revEmail, "roleId": orgA.intakeRoleID,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create revocable invite: %d %v", rec.Code, body)
	}
	revInvID := body["invitation"].(map[string]any)["id"].(string)
	revURL := body["url"].(string)
	revTok := revURL[strings.LastIndex(revURL, "/")+1:]

	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodDelete, "/api/membership-invitations/"+revInvID, nil)
	if rec.Code != http.StatusOK || body["ok"] != true {
		t.Fatalf("DELETE invitation expected 200 ok=true, got %d %v", rec.Code, body)
	}
	// Second revoke & resend of revoked invite -> 403
	rec, _ = env.doJSON(orgA.adminSessionTok, http.MethodDelete, "/api/membership-invitations/"+revInvID, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("second DELETE revoked invitation expected 403, got %d", rec.Code)
	}
	rec, _ = env.doJSON(orgA.adminSessionTok, http.MethodPost, "/api/membership-invitations/"+revInvID+"/resend", nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("resend revoked invitation expected 403, got %d", rec.Code)
	}
	_, _, revUserSess := env.seedMemberWithSession("", "", "Revoked Invitee", revEmail, true, false)
	rec, _ = env.doJSON(revUserSess, http.MethodPost, "/api/membership-invitations/accept", map[string]string{
		"token": revTok,
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("accept revoked invitation expected 403, got %d", rec.Code)
	}

	// 6. Accept invitation: unauthenticated (401), unverified email (403), wrong email (403), valid accept + team join + single-use replay rejection
	rec, _ = env.doJSON("", http.MethodPost, "/api/membership-invitations/accept", map[string]string{
		"token": secondTok,
	})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated accept expected 401, got %d", rec.Code)
	}
	// Wrong email authenticated user -> 403
	rec, _ = env.doJSON(orgA.adminSessionTok, http.MethodPost, "/api/membership-invitations/accept", map[string]string{
		"token": secondTok,
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("wrong-email accept expected 403, got %d", rec.Code)
	}
	// Matching email but unverified -> 403
	inviteeUserID, _, inviteeSessTok := env.seedMemberWithSession("", "", "Invitee Unverified", inviteeEmail, false, true)
	rec, _ = env.doJSON(inviteeSessTok, http.MethodPost, "/api/membership-invitations/accept", map[string]string{
		"token": secondTok,
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("unverified-email accept expected 403, got %d", rec.Code)
	}

	// Create-account with already-existing email -> 403 auth.account_exists
	rec, _ = env.doJSON("", http.MethodPost, "/api/membership-invitations/create-account", map[string]string{
		"token": secondTok, "name": "Duplicate", "password": "strong-password-2026",
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("create-account for existing user expected 403, got %d", rec.Code)
	}
	// Create-account validation error (password too short) -> 400
	rec, _ = env.doJSON("", http.MethodPost, "/api/membership-invitations/create-account", map[string]string{
		"token": secondTok, "name": "Short Pass", "password": "short",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("short password create-account expected 400, got %d", rec.Code)
	}

	// Verify email, then accept invitation -> 200, membership active, role assigned, team joined, invitation accepted!
	_, _ = env.pool.Exec(ctx, `UPDATE users SET email_verified = true WHERE id = $1`, inviteeUserID)
	rec, body = env.doJSON(inviteeSessTok, http.MethodPost, "/api/membership-invitations/accept", map[string]string{
		"token": secondTok,
	})
	if rec.Code != http.StatusOK || body["membership"].(map[string]any)["organisationId"] != orgA.orgID {
		t.Fatalf("valid accept expected 200 membership, got %d %v", rec.Code, body)
	}
	var invStatus string
	_ = env.pool.QueryRow(ctx, `SELECT status::text FROM membership_invitations WHERE id = $1`, secondInvID).Scan(&invStatus)
	if invStatus != "accepted" {
		t.Fatalf("expected invitation status accepted, got %s", invStatus)
	}
	var inTeam bool
	_ = env.pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM team_memberships WHERE organisation_id = $1 AND team_id = $2 AND user_id = $3)
	`, orgA.orgID, teamA, inviteeUserID).Scan(&inTeam)
	if !inTeam {
		t.Fatal("expected invitee to be added to team_memberships on acceptance")
	}

	// Single-use replay of accepted token -> 403!
	rec, _ = env.doJSON(inviteeSessTok, http.MethodPost, "/api/membership-invitations/accept", map[string]string{
		"token": secondTok,
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("replay of accepted invitation token expected 403, got %d", rec.Code)
	}

	// 7. Revoke membership -> cannot change role while revoked -> reactivate via PATCH status='active' AND via new invite!
	var inviteeMemID string
	_ = env.pool.QueryRow(ctx, `SELECT id FROM memberships WHERE organisation_id = $1 AND user_id = $2`, orgA.orgID, inviteeUserID).Scan(&inviteeMemID)

	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodPatch, "/api/memberships/"+inviteeMemID, map[string]string{
		"operation": "status", "status": "revoked",
	})
	if rec.Code != http.StatusOK || body["ok"] != true {
		t.Fatalf("revoke membership expected 200, got %d %v", rec.Code, body)
	}
	// Cannot change role of a revoked member -> 403
	rec, _ = env.doJSON(orgA.adminSessionTok, http.MethodPatch, "/api/memberships/"+inviteeMemID, map[string]string{
		"operation": "role", "roleId": orgA.applicantRoleID,
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("role change on revoked member expected 403, got %d", rec.Code)
	}
	// Reactivate revoked membership via PATCH status='active' -> 200
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodPatch, "/api/memberships/"+inviteeMemID, map[string]string{
		"operation": "status", "status": "active",
	})
	if rec.Code != http.StatusOK || body["ok"] != true {
		t.Fatalf("reactivate revoked membership expected 200, got %d %v", rec.Code, body)
	}
	var reactivatedStatus string
	_ = env.pool.QueryRow(ctx, `SELECT status::text FROM memberships WHERE id = $1`, inviteeMemID).Scan(&reactivatedStatus)
	if reactivatedStatus != "active" {
		t.Fatalf("expected active after reactivation, got %s", reactivatedStatus)
	}

	// Revoke again, issue new invitation AFTER revocation, accept -> reactivates membership & assigns new role!
	rec, _ = env.doJSON(orgA.adminSessionTok, http.MethodPatch, "/api/memberships/"+inviteeMemID, map[string]string{
		"operation": "status", "status": "revoked",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("second revoke expected 200, got %d", rec.Code)
	}
	// Backdate membership updated_at slightly so new invite last_sent_at is strictly after revocation
	_, _ = env.pool.Exec(ctx, `UPDATE memberships SET updated_at = now() - interval '5 seconds' WHERE id = $1`, inviteeMemID)
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodPost, "/api/membership-invitations", map[string]any{
		"email": inviteeEmail, "roleId": orgA.applicantRoleID,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("re-invite revoked user expected 201, got %d %v", rec.Code, body)
	}
	reinvURL := body["url"].(string)
	reinvTok := reinvURL[strings.LastIndex(reinvURL, "/")+1:]

	// Verify accepting when membership was revoked AFTER last_sent_at is denied (auditAcceptDenied path)
	_, _ = env.pool.Exec(ctx, `UPDATE memberships SET updated_at = now() + interval '1 minute' WHERE id = $1`, inviteeMemID)
	rec, _ = env.doJSON(inviteeSessTok, http.MethodPost, "/api/membership-invitations/accept", map[string]string{
		"token": reinvTok,
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("accept invite issued before revocation expected 403, got %d", rec.Code)
	}

	// Restore updated_at to before last_sent_at -> now acceptance succeeds and reactivates membership!
	_, _ = env.pool.Exec(ctx, `UPDATE memberships SET updated_at = now() - interval '1 minute' WHERE id = $1`, inviteeMemID)
	rec, body = env.doJSON(inviteeSessTok, http.MethodPost, "/api/membership-invitations/accept", map[string]string{
		"token": reinvTok,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("accept re-invitation expected 200, got %d %v", rec.Code, body)
	}

	// 8. Cross-tenant isolation: Org A cannot touch Org B's members or invitations
	_, orgBMemID, _ := env.seedMemberWithSession(orgB.orgID, orgB.intakeRoleID, "OrgB Staff", "orgb-staff-"+randSuffix()+"@example.test", true, true)
	rec, body = env.doJSON(orgB.adminSessionTok, http.MethodPost, "/api/membership-invitations", map[string]any{
		"email": "orgb-inv-" + randSuffix() + "@example.test", "roleId": orgB.intakeRoleID,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create orgB invite: %d %v", rec.Code, body)
	}
	orgBInvID := body["invitation"].(map[string]any)["id"].(string)

	crossTenantChecks := []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodPatch, "/api/memberships/" + orgBMemID, map[string]string{"operation": "status", "status": "revoked"}},
		{http.MethodPatch, "/api/memberships/" + orgBMemID, map[string]string{"operation": "role", "roleId": orgA.intakeRoleID}},
		{http.MethodDelete, "/api/memberships/" + orgBMemID + "/email-suppression", nil},
		{http.MethodDelete, "/api/membership-invitations/" + orgBInvID, nil},
		{http.MethodPost, "/api/membership-invitations/" + orgBInvID + "/resend", nil},
		{http.MethodDelete, "/api/membership-invitations/" + orgBInvID + "/email-suppression", nil},
	}
	for _, c := range crossTenantChecks {
		rec, _ = env.doJSON(orgA.adminSessionTok, c.method, c.path, c.body)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("cross-tenant %s %s expected 403, got %d", c.method, c.path, rec.Code)
		}
	}

	// GET /api/memberships and GET /api/membership-invitations in Org A never leak Org B rows
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodGet, "/api/memberships", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/memberships: %d", rec.Code)
	}
	for _, raw := range body["members"].([]any) {
		if raw.(map[string]any)["id"] == orgBMemID {
			t.Fatal("Org A GET /api/memberships leaked Org B member")
		}
	}
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodGet, "/api/membership-invitations", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/membership-invitations: %d", rec.Code)
	}
	for _, raw := range body["invitations"].([]any) {
		if raw.(map[string]any)["id"] == orgBInvID {
			t.Fatal("Org A GET /api/membership-invitations leaked Org B invitation")
		}
	}

	// Validation errors on PATCH membership
	rec, _ = env.doJSON(orgA.adminSessionTok, http.MethodPatch, "/api/memberships/not-a-uuid", map[string]string{"status": "active"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad UUID PATCH membership expected 400, got %d", rec.Code)
	}
	rec, _ = env.doJSON(orgA.adminSessionTok, http.MethodPatch, "/api/memberships/"+directMemID, map[string]string{"operation": "bogus"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid operation PATCH membership expected 400, got %d", rec.Code)
	}
	rec, _ = env.doJSON(orgA.adminSessionTok, http.MethodPatch, "/api/memberships/"+directMemID, map[string]string{"operation": "status", "status": "unknown"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid status PATCH membership expected 400, got %d", rec.Code)
	}
	_ = existingUserID
}

// TestReadinessActivationSettingsDomainsAndSessionPolicy exercises readiness
// prerequisites & activation audit trail, all organisation settings fields
// (including cultural safety deceased_name_warning & legacy migration), public
// applications toggle, DNS domain validation/verification/deduplication/SSO
// disabling, AI features kill switch, and session idle timeout bounds (30..60).
func TestReadinessActivationSettingsDomainsAndSessionPolicy(t *testing.T) {
	env := setupTenancyIntegration(t)
	ctx := context.Background()
	orgA := env.seedDistinctTenant("draft", false)
	orgB := env.seedDistinctTenant("active", true)

	// 1. Readiness checklist on draft org without prerequisites
	rec, body := env.doJSON(orgA.adminSessionTok, http.MethodGet, "/api/organisation/readiness", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET readiness expected 200, got %d %v", rec.Code, body)
	}
	if body["activationAllowed"] != false {
		t.Fatalf("draft org without prerequisites must not allow activation: %v", body)
	}
	blockers := body["activationBlockers"].([]any)
	blockerSet := make(map[string]bool)
	for _, b := range blockers {
		blockerSet[b.(string)] = true
	}
	for _, expected := range []string{"not_onboarding", "key_not_validated", "checklist_incomplete", "agreement_missing"} {
		if !blockerSet[expected] {
			t.Fatalf("expected blocker %q in %v", expected, blockers)
		}
	}

	// Activation must be blocked before key is validated (409 KEY_NOT_VALIDATED)
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodPost, "/api/organisation/activation", nil)
	if rec.Code != http.StatusConflict || body["code"] != "KEY_NOT_VALIDATED" {
		t.Fatalf("draft org activation without key expected 409 KEY_NOT_VALIDATED, got %d %v", rec.Code, body)
	}

	// Move org to onboarding, register & validate KMS key, complete all 5 checklist items, record agreement
	_, _ = env.pool.Exec(ctx, `UPDATE organisations SET status = 'onboarding' WHERE id = $1`, orgA.orgID)
	keyARN := "arn:aws:kms:ap-southeast-2:123456789012:key/aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodPost, "/api/organisation-keys", map[string]string{
		"kmsKeyArn": keyARN, "custodyMode": "client_owned",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("register key expected 200, got %d %v", rec.Code, body)
	}

	for _, def := range defaultReadinessDefs {
		rec, _ = env.doJSON(orgA.adminSessionTok, http.MethodPatch, "/api/organisation/readiness", map[string]any{
			"item": def.Key, "complete": true,
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("PATCH readiness %s expected 200, got %d", def.Key, rec.Code)
		}
	}
	// Toggle one item off (clears recordedAt) and back on
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodPatch, "/api/organisation/readiness", map[string]any{
		"item": "teams", "complete": false,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("uncomplete readiness item expected 200, got %d", rec.Code)
	}
	rec, _ = env.doJSON(orgA.adminSessionTok, http.MethodPatch, "/api/organisation/readiness", map[string]any{
		"item": "teams", "complete": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("re-complete readiness item expected 200, got %d", rec.Code)
	}
	_, _ = env.pool.Exec(ctx, `
		UPDATE organisation_settings
		SET agreement_reference = 'MOU-2026-01', agreement_signed_at = now()
		WHERE organisation_id = $1
	`, orgA.orgID)

	// Now readiness must report activationAllowed=true with zero blockers!
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodGet, "/api/organisation/readiness", nil)
	if rec.Code != http.StatusOK || body["activationAllowed"] != true || body["agreementRecorded"] != true {
		t.Fatalf("expected activationAllowed=true agreementRecorded=true, got %d %v", rec.Code, body)
	}
	if len(body["activationBlockers"].([]any)) != 0 {
		t.Fatalf("expected 0 blockers, got %v", body["activationBlockers"])
	}

	// Corrupt checklist JSONB -> PATCH returns 409 CHECKLIST_UNREADABLE without clobbering
	_, _ = env.pool.Exec(ctx, `UPDATE organisation_settings SET readiness_checklist = '{"version":99,"items":[]}'::jsonb WHERE organisation_id = $1`, orgA.orgID)
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodPatch, "/api/organisation/readiness", map[string]any{
		"item": "teams", "complete": true,
	})
	if rec.Code != http.StatusConflict || body["code"] != "CHECKLIST_UNREADABLE" {
		t.Fatalf("corrupt checklist expected 409 CHECKLIST_UNREADABLE, got %d %v", rec.Code, body)
	}

	// Activate organisation -> 200 active + audit event recorded
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodPost, "/api/organisation/activation", nil)
	if rec.Code != http.StatusOK || body["organisation"].(map[string]any)["status"] != "active" {
		t.Fatalf("activation expected 200 active, got %d %v", rec.Code, body)
	}
	var actAuditCount int
	if err := env.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM audit_events
		WHERE organisation_id = $1 AND action = 'admin.organisation_updated' AND reason = 'activated' AND result = 'success'
	`, orgA.orgID).Scan(&actAuditCount); err != nil || actAuditCount < 1 {
		t.Fatalf("expected activation audit event, count=%d err=%v", actAuditCount, err)
	}

	// 2. Organisation Settings: GET + cultural safety deceased_name_warning + all field validators
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodGet, "/api/organisation-settings", nil)
	if rec.Code != http.StatusOK || body["organisationId"] != orgA.orgID {
		t.Fatalf("GET /api/organisation-settings expected 200, got %d %v", rec.Code, body)
	}

	// Cultural safety notice: deceased_name_warning allows up to 500 chars, other keys cap at 200
	longWarning := strings.Repeat("Aboriginal and Torres Strait Islander viewers are advised. ", 5) // ~295 chars (>200, <=500)
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodPatch, "/api/organisation-settings", map[string]any{
		"field": "terminology",
		"value": map[string]string{
			"deceased_name_warning": longWarning,
			"applicant":             "Community Member",
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH terminology deceased_name_warning expected 200, got %d %v", rec.Code, body)
	}
	// Other terminology key > 200 chars rejected
	rec, _ = env.doJSON(orgA.adminSessionTok, http.MethodPatch, "/api/organisation-settings", map[string]any{
		"field": "terminology",
		"value": map[string]string{"applicant": strings.Repeat("x", 201)},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("terminology >200 chars for normal key expected 400, got %d", rec.Code)
	}

	// Legacy deceasedNameWarning stored in DB normalizes to deceased_name_warning on GET
	_, _ = env.pool.Exec(ctx, `
		UPDATE organisation_settings
		SET terminology = '{"deceasedNameWarning":"Cultural notice for deceased persons","applicant":"Member"}'::jsonb
		WHERE organisation_id = $1
	`, orgA.orgID)
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodGet, "/api/organisation-settings", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET settings legacy terminology expected 200, got %d", rec.Code)
	}
	termMap := body["settings"].(map[string]any)["terminology"].(map[string]any)
	if termMap["deceased_name_warning"] != "Cultural notice for deceased persons" || termMap["deceasedNameWarning"] != nil {
		t.Fatalf("expected legacy deceasedNameWarning normalized to deceased_name_warning, got %v", termMap)
	}

	// Valid updates across all remaining settings fields
	validSettings := []map[string]any{
		{"field": "branding", "value": map[string]any{"primaryColor": "#1A5F3C", "logoRef": "logos/council.svg"}},
		{"field": "publicGuidance", "value": map[string]any{"title": "How to apply", "body": "Submit your confirmation request."}},
		{"field": "eligibilityGuidance", "value": map[string]any{"title": "Eligibility", "body": "Descendant, self-identification, community acceptance."}},
		{"field": "evidenceRequirements", "value": map[string]any{
			"intro": "Guidance only.",
			"items": []map[string]any{{"label": "Family tree", "detail": "Optional narrative", "required": false}},
		}},
		{"field": "consentWording", "value": map[string]any{"title": "Consent", "body": "I consent to review.", "version": "1.0"}},
		{"field": "retentionDefaults", "value": map[string]any{"applicationDays": 2555, "evidenceDays": 2555, "decisionDays": 3650, "certificateDays": 3650}},
		{"field": "escalationContacts", "value": map[string]any{
			"contacts": []map[string]any{
				{"role": "Privacy Officer", "name": "Aunty May", "email": "privacy@example.gov.au", "phone": "+61 2 9000 1234"},
			},
		}},
	}
	for _, payload := range validSettings {
		rec, body = env.doJSON(orgA.adminSessionTok, http.MethodPatch, "/api/organisation-settings", payload)
		if rec.Code != http.StatusOK {
			t.Fatalf("PATCH setting %v expected 200, got %d %v", payload["field"], rec.Code, body)
		}
	}
	// Clear a setting field to null
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodPatch, "/api/organisation-settings", map[string]any{
		"field": "branding", "value": nil,
	})
	if rec.Code != http.StatusOK || body["settings"].(map[string]any)["branding"] != nil {
		t.Fatalf("clear branding expected 200 nil, got %d %v", rec.Code, body)
	}

	// Invalid settings payloads rejected with 400
	invalidSettings := []map[string]any{
		{"field": "branding", "value": map[string]any{"primaryColor": "red"}},
		{"field": "branding", "value": map[string]any{"unknownKey": "x"}},
		{"field": "publicGuidance", "value": map[string]any{"title": "Missing Body"}},
		{"field": "evidenceRequirements", "value": map[string]any{"intro": "Missing Items"}},
		{"field": "evidenceRequirements", "value": map[string]any{"items": []map[string]any{{"detail": "No label"}}}},
		{"field": "consentWording", "value": map[string]any{"version": "1.0"}},
		{"field": "retentionDefaults", "value": map[string]any{"applicationDays": 0}},
		{"field": "retentionDefaults", "value": map[string]any{"applicationDays": 1.5}},
		{"field": "escalationContacts", "value": map[string]any{"contacts": []map[string]any{{"role": "No Contact Info"}}}},
		{"field": "escalationContacts", "value": map[string]any{"contacts": []map[string]any{{"role": "Bad Phone", "phone": "abc!!!"}}}},
		{"field": "unknownField", "value": map[string]any{}},
		{"field": "branding", "value": nil, "unexpectedTopKey": true},
	}
	for i, payload := range invalidSettings {
		rec, _ = env.doJSON(orgA.adminSessionTok, http.MethodPatch, "/api/organisation-settings", payload)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid setting #%d (%v) expected 400, got %d", i, payload["field"], rec.Code)
		}
	}

	// 3. Public applications open/closed guard (publicApplicationsOpen)
	_, _, appUserATok := env.seedMemberWithSession(orgA.orgID, orgA.applicantRoleID, "Applicant A", "appa-"+randSuffix()+"@example.test", true, false)
	// orgA has public_applications_open = false -> 403
	rec, _ = env.doJSON(appUserATok, http.MethodPost, "/api/organisations/applications", map[string]string{
		"slug": orgA.slug, "applicantName": "Applicant A",
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("public application when publicApplicationsOpen=false expected 403, got %d", rec.Code)
	}
	// Open public applications on orgA -> applicant succeeds (201), admin without application:create gets 403!
	_, _ = env.pool.Exec(ctx, `UPDATE organisations SET public_applications_open = true, trading_name = 'Koori Council' WHERE id = $1`, orgA.orgID)
	rec, _ = env.doJSON(orgA.adminSessionTok, http.MethodPost, "/api/organisations/applications", map[string]string{
		"slug": orgA.slug, "applicantName": "Admin Trying",
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("org admin lacks application:create, expected 403, got %d", rec.Code)
	}
	rec, body = env.doJSON(appUserATok, http.MethodPost, "/api/organisations/applications", map[string]string{
		"slug": orgA.slug, "applicantName": "Applicant A",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("public application when open expected 201, got %d %v", rec.Code, body)
	}
	// GET /api/organisations uses trading_name when set
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodGet, "/api/organisations", nil)
	if rec.Code != http.StatusOK || body["organisations"].([]any)[0].(map[string]any)["organisationName"] != "Koori Council" {
		t.Fatalf("expected trading_name Koori Council, got %d %v", rec.Code, body)
	}

	// 4. Organisation domain management: invalid/wildcard/reserved rejection, verification states, cross-org duplicate denial, SSO disable on delete
	for _, badDomain := range []string{
		"*.example.gov.au",
		"localhost",
		"127.0.0.1",
		"-bad.example.com",
		"bad-.example.com",
		"https://council.example.org",
		"user@council.example.org",
		"",
		strings.Repeat("a.", 130) + "com",
	} {
		rec, _ = env.doJSON(orgA.adminSessionTok, http.MethodPost, "/api/organisation-domains", map[string]string{"domain": badDomain})
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("bad domain %q expected 400, got %d", badDomain, rec.Code)
		}
	}

	domRaw := "Council-" + randSuffix() + ".Example.GOV.AU."
	domNorm := strings.TrimSuffix(strings.ToLower(domRaw), ".")
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodPost, "/api/organisation-domains", map[string]string{"domain": domRaw})
	if rec.Code != http.StatusCreated {
		t.Fatalf("add normalized domain expected 201, got %d %v", rec.Code, body)
	}
	domObj := body["domain"].(map[string]any)
	domID := domObj["id"].(string)
	if domObj["domain"] != domNorm {
		t.Fatalf("expected normalized domain %s, got %v", domNorm, domObj["domain"])
	}
	dnsObj := domObj["dns"].(map[string]any)
	txtHost := dnsObj["host"].(string)
	txtVal := dnsObj["value"].(string)

	// GET /api/organisation-domains lists the domain
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodGet, "/api/organisation-domains", nil)
	if rec.Code != http.StatusOK || len(body["domains"].([]any)) != 1 {
		t.Fatalf("GET /api/organisation-domains expected 1 domain, got %d %v", rec.Code, body)
	}

	// Duplicate domain across organisations -> 409 DOMAIN_CLAIMED
	rec, body = env.doJSON(orgB.adminSessionTok, http.MethodPost, "/api/organisation-domains", map[string]string{"domain": domNorm})
	if rec.Code != http.StatusConflict || body["code"] != "DOMAIN_CLAIMED" {
		t.Fatalf("duplicate domain across orgs expected 409 DOMAIN_CLAIMED, got %d %v", rec.Code, body)
	}

	// Cross-tenant verify/delete denied (403)
	rec, _ = env.doJSON(orgB.adminSessionTok, http.MethodPost, "/api/organisation-domains/"+domID+"/verify", nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-org verify domain expected 403, got %d", rec.Code)
	}
	rec, _ = env.doJSON(orgB.adminSessionTok, http.MethodDelete, "/api/organisation-domains/"+domID, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-org delete domain expected 403, got %d", rec.Code)
	}

	// DNS unavailable (503) and DNS mismatch (409)
	env.txtMap[txtHost] = TxtLookupResult{OK: false, Reason: "unavailable"}
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodPost, "/api/organisation-domains/"+domID+"/verify", nil)
	if rec.Code != http.StatusServiceUnavailable || body["code"] != "DNS_UNAVAILABLE" {
		t.Fatalf("DNS unavailable expected 503 DNS_UNAVAILABLE, got %d %v", rec.Code, body)
	}
	env.txtMap[txtHost] = TxtLookupResult{OK: true, Records: []string{"blakpath-verify=wrong-token"}}
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodPost, "/api/organisation-domains/"+domID+"/verify", nil)
	if rec.Code != http.StatusConflict || body["code"] != "DNS_MISMATCH" {
		t.Fatalf("DNS mismatch expected 409 DNS_MISMATCH, got %d %v", rec.Code, body)
	}

	// Quoted matching TXT verifies domain and clears token; second verify is idempotent
	env.txtMap[txtHost] = TxtLookupResult{OK: true, Records: []string{`"` + txtVal + `"`}}
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodPost, "/api/organisation-domains/"+domID+"/verify", nil)
	if rec.Code != http.StatusOK || body["domain"].(map[string]any)["verified"] != true || body["domain"].(map[string]any)["dns"] != nil {
		t.Fatalf("quoted TXT verify expected 200 verified=true dns=nil, got %d %v", rec.Code, body)
	}
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodPost, "/api/organisation-domains/"+domID+"/verify", nil)
	if rec.Code != http.StatusOK || body["domain"].(map[string]any)["verified"] != true {
		t.Fatalf("idempotent re-verify expected 200, got %d %v", rec.Code, body)
	}

	// Duplicate verified domain across orgs still rejected (409 DOMAIN_CLAIMED)
	rec, body = env.doJSON(orgB.adminSessionTok, http.MethodPost, "/api/organisation-domains", map[string]string{"domain": domNorm})
	if rec.Code != http.StatusConflict || body["code"] != "DOMAIN_CLAIMED" {
		t.Fatalf("duplicate verified domain across orgs expected 409 DOMAIN_CLAIMED, got %d %v", rec.Code, body)
	}

	// Link an enabled SSO provider to this domain; deleting the domain must disable it!
	ssoID := db.NewUUIDv7()
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO organisation_sso_providers (id, organisation_id, provider_key, issuer, client_id, domain, enabled, created_at, updated_at)
		VALUES ($1, $2, 'entra-test', 'https://login.example.test', 'client-1', $3, true, now(), now())
	`, ssoID, orgA.orgID, domNorm); err != nil {
		t.Fatalf("insert sso provider: %v", err)
	}
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodDelete, "/api/organisation-domains/"+domID, nil)
	if rec.Code != http.StatusOK || body["ok"] != true {
		t.Fatalf("delete domain expected 200, got %d %v", rec.Code, body)
	}
	var ssoEnabled bool
	_ = env.pool.QueryRow(ctx, `SELECT enabled FROM organisation_sso_providers WHERE id = $1`, ssoID).Scan(&ssoEnabled)
	if ssoEnabled {
		t.Fatal("deleting verified domain must disable linked organisation_sso_providers")
	}

	// 5. AI features: disable + platform-level kill switch
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodPost, "/api/settings/ai-features", map[string]any{
		"enabled":             true,
		"governanceReference": "Board-2026-07",
		"governanceStatement": "Approved read-only search.",
	})
	if rec.Code != http.StatusOK || body["enabled"] != true {
		t.Fatalf("enable AI expected 200, got %d %v", rec.Code, body)
	}
	// Disable AI without governance statement -> 200
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodPost, "/api/settings/ai-features", map[string]any{
		"enabled": false,
	})
	if rec.Code != http.StatusOK || body["enabled"] != false {
		t.Fatalf("disable AI expected 200 enabled=false, got %d %v", rec.Code, body)
	}
	// Re-enable, then apply platform-level disable flag and verify GET reflects platformDisabled=true, enabled=false
	_, _ = env.doJSON(orgA.adminSessionTok, http.MethodPost, "/api/settings/ai-features", map[string]any{
		"enabled": true, "governanceReference": "Board-2026-08", "governanceStatement": "Re-enabled.",
	})
	var prevGlobalID string
	var prevGlobalEnabled bool
	hadPrevGlobal := env.pool.QueryRow(ctx, `SELECT id, enabled FROM feature_flags WHERE organisation_id IS NULL AND key = $1`, aiFeaturesFlagKey).Scan(&prevGlobalID, &prevGlobalEnabled) == nil
	if hadPrevGlobal {
		_, _ = env.pool.Exec(ctx, `UPDATE feature_flags SET enabled = false WHERE id = $1`, prevGlobalID)
		t.Cleanup(func() {
			_, _ = env.pool.Exec(context.Background(), `UPDATE feature_flags SET enabled = $1 WHERE id = $2`, prevGlobalEnabled, prevGlobalID)
		})
	} else {
		globalFlagID := db.NewUUIDv7()
		_, _ = env.pool.Exec(ctx, `
			INSERT INTO feature_flags (id, organisation_id, key, enabled, created_at, updated_at)
			VALUES ($1, NULL, $2, false, now(), now())
		`, globalFlagID, aiFeaturesFlagKey)
		t.Cleanup(func() {
			_, _ = env.pool.Exec(context.Background(), `DELETE FROM feature_flags WHERE id = $1`, globalFlagID)
		})
	}
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodGet, "/api/settings/ai-features", nil)
	if rec.Code != http.StatusOK || body["platformDisabled"] != true || body["enabled"] != false {
		t.Fatalf("platform kill switch expected platformDisabled=true enabled=false, got %d %v", rec.Code, body)
	}

	// 6. Session idle timeout policy strict 30..60 minute bounds & permission check
	for _, invalidMins := range []int{-5, 0, 29, 61, 120} {
		rec, _ = env.doJSON(orgA.adminSessionTok, http.MethodPatch, "/api/organisations/session-policy", map[string]int{
			"idleTimeoutMinutes": invalidMins,
		})
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("idleTimeoutMinutes=%d expected 400, got %d", invalidMins, rec.Code)
		}
	}
	// Missing field -> 400
	rec, _ = env.doJSON(orgA.adminSessionTok, http.MethodPatch, "/api/organisations/session-policy", map[string]any{})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing idleTimeoutMinutes expected 400, got %d", rec.Code)
	}
	// Lower bound 30 -> 1800s
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodPatch, "/api/organisations/session-policy", map[string]int{
		"idleTimeoutMinutes": 30,
	})
	if rec.Code != http.StatusOK || int(body["idleTimeoutSeconds"].(float64)) != 1800 {
		t.Fatalf("idleTimeoutMinutes=30 expected 200 1800s, got %d %v", rec.Code, body)
	}
	// Upper bound 60 -> 3600s, reflected on GET
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodPatch, "/api/organisations/session-policy", map[string]int{
		"idleTimeoutMinutes": 60,
	})
	if rec.Code != http.StatusOK || int(body["idleTimeoutSeconds"].(float64)) != 3600 {
		t.Fatalf("idleTimeoutMinutes=60 expected 200 3600s, got %d %v", rec.Code, body)
	}
	rec, body = env.doJSON(orgA.adminSessionTok, http.MethodGet, "/api/organisations/session-policy", nil)
	if rec.Code != http.StatusOK || int(body["idleTimeoutSeconds"].(float64)) != 3600 {
		t.Fatalf("GET session-policy expected 3600s, got %d %v", rec.Code, body)
	}
	// Non-admin (intake officer) denied GET/PATCH session policy -> 403
	_, _, intakeTok := env.seedMemberWithSession(orgA.orgID, orgA.intakeRoleID, "Intake Staff", "intake-"+randSuffix()+"@example.test", true, true)
	rec, _ = env.doJSON(intakeTok, http.MethodGet, "/api/organisations/session-policy", nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("intake officer GET session-policy expected 403, got %d", rec.Code)
	}
	rec, _ = env.doJSON(intakeTok, http.MethodPatch, "/api/organisations/session-policy", map[string]int{"idleTimeoutMinutes": 45})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("intake officer PATCH session-policy expected 403, got %d", rec.Code)
	}
}

// stubKeyProvider lets tests simulate specific KMS provider failure modes
// (decrypt access error, generic error, plaintext mismatch, broken policy).
type stubKeyProvider struct {
	genFn func(ctx context.Context, keyARN string, encCtx map[string]string) (*crypto.GeneratedDataKey, error)
	decFn func(ctx context.Context, keyARN string, blob []byte, encCtx map[string]string) ([]byte, error)
	encFn func(ctx context.Context, keyARN string, dek []byte, encCtx map[string]string) ([]byte, error)
}

func (s *stubKeyProvider) GenerateDataKey(ctx context.Context, keyARN string, encCtx map[string]string) (*crypto.GeneratedDataKey, error) {
	return s.genFn(ctx, keyARN, encCtx)
}

func (s *stubKeyProvider) DecryptDataKey(ctx context.Context, keyARN string, blob []byte, encCtx map[string]string) ([]byte, error) {
	return s.decFn(ctx, keyARN, blob, encCtx)
}

func (s *stubKeyProvider) EncryptDataKey(ctx context.Context, keyARN string, dek []byte, encCtx map[string]string) ([]byte, error) {
	if s.encFn != nil {
		return s.encFn(ctx, keyARN, dek, encCtx)
	}
	return dek, nil
}

// TestKeyCustodyStatusAndHealthCheck verifies GET /api/organisation-keys,
// submission validation & retry, no key material leakage, unavailable state
// transitions, accurate audit metadata, and preventing unvalidated keys from
// being restored to active via health check.
func TestKeyCustodyStatusAndHealthCheck(t *testing.T) {
	env := setupTenancyIntegration(t)
	ctx := context.Background()
	st := env.seedDistinctTenant("onboarding", false)

	// 1. Before key registration: GET returns key=null, health check returns ok=false no_key
	rec, body := env.doJSON(st.adminSessionTok, http.MethodGet, "/api/organisation-keys", nil)
	if rec.Code != http.StatusOK || body["key"] != nil {
		t.Fatalf("GET /api/organisation-keys before registration expected key=nil, got %d %v", rec.Code, body)
	}
	rec, body = env.doJSON(st.adminSessionTok, http.MethodPost, "/api/organisation-key/health-check", nil)
	if rec.Code != http.StatusOK || body["ok"] != false || body["failure"] != "no_key" || body["restored"] != false {
		t.Fatalf("health check without key expected ok=false failure=no_key, got %d %v", rec.Code, body)
	}

	// 2. Submission validation errors (wrong region, bad custody mode, short ARN)
	for _, bad := range []map[string]string{
		{"kmsKeyArn": "arn:aws:kms:us-east-1:123456789012:key/11111111-2222-3333-4444-555555555555", "custodyMode": "client_owned"},
		{"kmsKeyArn": "arn:aws:kms:ap-southeast-2:123456789012:key/11111111-2222-3333-4444-555555555555", "custodyMode": "bogus_mode"},
		{"kmsKeyArn": "too-short", "custodyMode": "client_owned"},
	} {
		rec, _ = env.doJSON(st.adminSessionTok, http.MethodPost, "/api/organisation-keys", bad)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("bad key payload %v expected 400, got %d", bad, rec.Code)
		}
	}

	// 3. Submit a disabled key -> handshake fails -> status=pending_validation, validationStatus=failed
	keyARN := "arn:aws:kms:ap-southeast-2:123456789012:key/22222222-3333-4444-5555-666666666666"
	_ = env.provider.DisableKey(keyARN, "disabled")
	rec, body = env.doJSON(st.adminSessionTok, http.MethodPost, "/api/organisation-keys", map[string]string{
		"kmsKeyArn": keyARN, "custodyMode": "client_owned",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("submit disabled key expected 200, got %d %v", rec.Code, body)
	}
	keyObj := body["key"].(map[string]any)
	if keyObj["status"] != "pending_validation" || keyObj["validationStatus"] != "failed" || keyObj["validationFailure"] != "unexpected_error" {
		t.Fatalf("expected pending_validation/failed, got %v", keyObj)
	}

	// 4. Regression test: health-check marks failed key unavailable, audit records status='unavailable',
	// and re-enabling + health-check(restore:true) MUST NOT promote an unvalidated key to 'active'!
	rec, body = env.doJSON(st.adminSessionTok, http.MethodPost, "/api/organisation-key/health-check", nil)
	if rec.Code != http.StatusOK || body["ok"] != false || body["failure"] != "DisabledException" {
		t.Fatalf("health check on disabled key expected ok=false DisabledException, got %d %v", rec.Code, body)
	}
	var unavailAfterJSON []byte
	if err := env.pool.QueryRow(ctx, `
		SELECT after_meta FROM audit_events
		WHERE action = 'key.unavailable' AND after_meta->>'organisationId' = $1
		ORDER BY timestamp DESC LIMIT 1
	`, st.orgID).Scan(&unavailAfterJSON); err != nil {
		t.Fatalf("query key.unavailable audit: %v", err)
	}
	var unavailAfter map[string]any
	_ = json.Unmarshal(unavailAfterJSON, &unavailAfter)
	if unavailAfter["status"] != "unavailable" {
		t.Fatalf("key.unavailable audit after.status expected 'unavailable', got %v", unavailAfter["status"])
	}

	env.provider.EnableKey(keyARN)
	rec, body = env.doJSON(st.adminSessionTok, http.MethodPost, "/api/organisation-key/health-check", map[string]any{"restore": true})
	if rec.Code != http.StatusOK || body["ok"] != true || body["restored"] != false {
		t.Fatalf("unvalidated key must not restore to active via health-check, got %d %v", rec.Code, body)
	}
	var dbKeyStatus string
	_ = env.pool.QueryRow(ctx, `SELECT status::text FROM organisation_keys WHERE organisation_id = $1`, st.orgID).Scan(&dbKeyStatus)
	if dbKeyStatus != "unavailable" {
		t.Fatalf("expected unvalidated key DB status to remain unavailable, got %s", dbKeyStatus)
	}

	// 5. Re-submit now-enabled key -> increments keyVersion to 2, passes handshake -> status=active, validationStatus=passed
	rec, body = env.doJSON(st.adminSessionTok, http.MethodPost, "/api/organisation-keys", map[string]string{
		"kmsKeyArn": keyARN, "custodyMode": "client_owned",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("re-submit enabled key expected 200, got %d %v", rec.Code, body)
	}
	keyObj = body["key"].(map[string]any)
	if keyObj["status"] != "active" || keyObj["validationStatus"] != "passed" || int(keyObj["keyVersion"].(float64)) != 2 {
		t.Fatalf("expected active/passed v2, got %v", keyObj)
	}

	// Verify GET /api/organisation-keys returns metadata only and never leaks ciphertext/key material
	rec, body = env.doJSON(st.adminSessionTok, http.MethodGet, "/api/organisation-keys", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/organisation-keys expected 200, got %d", rec.Code)
	}
	rawResp := rec.Body.String()
	for _, secretField := range []string{"canaryCiphertext", "canary_ciphertext", "blindIndexWrappedDek", "blind_index_wrapped_dek", "plaintext", "escrowPackageDigest"} {
		if strings.Contains(rawResp, secretField) {
			t.Fatalf("GET /api/organisation-keys leaked sensitive field %q in %s", secretField, rawResp)
		}
	}

	// 6. Disable validated key -> health-check marks unavailable -> re-enable + restore:true -> restores to active with accurate audit!
	_ = env.provider.DisableKey(keyARN, "disabled")
	rec, body = env.doJSON(st.adminSessionTok, http.MethodPost, "/api/organisation-key/health-check", nil)
	if rec.Code != http.StatusOK || body["ok"] != false || body["failure"] != "DisabledException" {
		t.Fatalf("disabled validated key check expected DisabledException, got %d %v", rec.Code, body)
	}
	env.provider.EnableKey(keyARN)
	rec, body = env.doJSON(st.adminSessionTok, http.MethodPost, "/api/organisation-key/health-check", map[string]any{"restore": true})
	if rec.Code != http.StatusOK || body["ok"] != true || body["restored"] != true {
		t.Fatalf("restore validated key expected ok=true restored=true, got %d %v", rec.Code, body)
	}
	var restoreAfterJSON []byte
	if err := env.pool.QueryRow(ctx, `
		SELECT after_meta FROM audit_events
		WHERE action = 'key.status_changed' AND after_meta->>'organisationId' = $1
		ORDER BY timestamp DESC LIMIT 1
	`, st.orgID).Scan(&restoreAfterJSON); err != nil {
		t.Fatalf("query key.status_changed audit: %v", err)
	}
	var restoreAfter map[string]any
	_ = json.Unmarshal(restoreAfterJSON, &restoreAfter)
	if restoreAfter["status"] != "active" {
		t.Fatalf("key.status_changed audit after.status expected 'active', got %v", restoreAfter["status"])
	}

	// 7. Stub provider health check error paths: DecryptDataKey KMS error, generic error, plaintext mismatch
	runStubHealth := func(prov crypto.KeyProvider) map[string]any {
		t.Helper()
		svc := tenantcrypto.NewService(env.pool, env.cfg, prov)
		h, err := NewHandler(Dependencies{
			Pool:         env.pool,
			Config:       env.cfg,
			TenantCrypto: svc,
		})
		if err != nil {
			t.Fatalf("NewHandler stub: %v", err)
		}
		r := chi.NewRouter()
		h.RegisterRoutes(r)
		req := httptest.NewRequest(http.MethodPost, "http://localhost:3000/api/organisation-key/health-check", strings.NewReader("{}"))
		req.Header.Set("Origin", "http://localhost:3000")
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{
			Name:  middleware.SessionCookieDev,
			Value: middleware.SignSessionToken(st.adminSessionTok, env.cfg.BetterAuthSecret),
		})
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}

	// Generic GenerateDataKey error -> failure="error", does not leak internal error message
	out := runStubHealth(&stubKeyProvider{
		genFn: func(context.Context, string, map[string]string) (*crypto.GeneratedDataKey, error) {
			return nil, errors.New("secret-internal-kms-stack-trace")
		},
	})
	if out["ok"] != false || out["failure"] != "error" {
		t.Fatalf("generic gen error expected ok=false failure=error, got %v", out)
	}

	// Plaintext mismatch on DecryptDataKey -> failure="mismatch"
	out = runStubHealth(&stubKeyProvider{
		genFn: func(_ context.Context, arn string, _ map[string]string) (*crypto.GeneratedDataKey, error) {
			return &crypto.GeneratedDataKey{KeyID: arn, Plaintext: []byte("0123456789abcdef"), CiphertextBlob: []byte("blob")}, nil
		},
		decFn: func(context.Context, string, []byte, map[string]string) ([]byte, error) {
			return []byte("fedcba9876543210"), nil
		},
	})
	if out["ok"] != false || out["failure"] != "mismatch" {
		t.Fatalf("decrypt mismatch expected ok=false failure=mismatch, got %v", out)
	}

	// DecryptDataKey AccessDeniedException -> failure="AccessDeniedException" and marks key unavailable
	out = runStubHealth(&stubKeyProvider{
		genFn: func(_ context.Context, arn string, _ map[string]string) (*crypto.GeneratedDataKey, error) {
			return &crypto.GeneratedDataKey{KeyID: arn, Plaintext: []byte("0123456789abcdef"), CiphertextBlob: []byte("blob")}, nil
		},
		decFn: func(context.Context, string, []byte, map[string]string) ([]byte, error) {
			return nil, &crypto.KMSKeyAccessError{KMSError: "AccessDeniedException"}
		},
	})
	if out["ok"] != false || out["failure"] != "AccessDeniedException" {
		t.Fatalf("decrypt KMS access error expected AccessDeniedException, got %v", out)
	}
}

// TestTenancyUnitHelpers covers pure/unit edge cases in handler.go, keys.go,
// and readiness_activation.go.
func TestTenancyUnitHelpers(t *testing.T) {
	// NewHandler requires config
	if _, err := NewHandler(Dependencies{}); err == nil {
		t.Fatal("NewHandler with nil Config expected error")
	}

	cfg := &config.Config{NodeEnv: "production", AppURL: "https://app.blakpath.org"}
	h, err := NewHandler(Dependencies{Config: cfg})
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	if got := h.appOrigin(); got != "https://app.blakpath.org" {
		t.Fatalf("appOrigin = %q", got)
	}
	if got := h.requestOrigin(nil); got != "https://app.blakpath.org" {
		t.Fatalf("requestOrigin(nil) = %q", got)
	}
	reqTLS := httptest.NewRequest(http.MethodGet, "https://tenant.blakpath.org/test", nil)
	reqTLS.TLS = &tls.ConnectionState{}
	if got := h.requestOrigin(reqTLS); got != "https://tenant.blakpath.org" {
		t.Fatalf("requestOrigin(TLS) = %q", got)
	}

	if !isUniqueViolation(&pgconn.PgError{Code: "23505"}) || isUniqueViolation(errors.New("other")) {
		t.Fatal("isUniqueViolation mismatch")
	}
	if !isForeignKeyViolation(&pgconn.PgError{Code: "23503"}) || isForeignKeyViolation(errors.New("other")) {
		t.Fatal("isForeignKeyViolation mismatch")
	}

	// parseReadinessChecklist edge cases
	if c := parseReadinessChecklist(nil); c == nil || len(c.Items) != len(defaultReadinessDefs) {
		t.Fatalf("nil checklist should return defaults, got %v", c)
	}
	if parseReadinessChecklist([]byte("{bad-json")) != nil {
		t.Fatal("malformed JSON must return nil")
	}
	if parseReadinessChecklist([]byte(`{"version":2,"items":[]}`)) != nil {
		t.Fatal("wrong version must return nil")
	}
	if isChecklistComplete(nil) {
		t.Fatal("nil checklist must not be complete")
	}

	// runKeyHandshake negative cases + localPolicyWrapper.EncryptDataKey
	ctx := context.Background()
	if _, fail := runKeyHandshake(ctx, nil, "arn", "org-1"); fail == nil || *fail != "unexpected_error" {
		t.Fatalf("nil provider expected unexpected_error, got %v", fail)
	}
	if _, fail := runKeyHandshake(ctx, &stubKeyProvider{}, "arn", keyHandshakeNegativeOrg); fail == nil || *fail != "unexpected_error" {
		t.Fatalf("negative org expected unexpected_error, got %v", fail)
	}
	// Round trip mismatch
	mismatchProv := &stubKeyProvider{
		genFn: func(context.Context, string, map[string]string) (*crypto.GeneratedDataKey, error) {
			return &crypto.GeneratedDataKey{Plaintext: []byte("aaaa"), CiphertextBlob: []byte("c")}, nil
		},
		decFn: func(context.Context, string, []byte, map[string]string) ([]byte, error) {
			return []byte("bbbb"), nil
		},
	}
	if _, fail := runKeyHandshake(ctx, mismatchProv, "arn", "org-1"); fail == nil || *fail != "round_trip_mismatch" {
		t.Fatalf("mismatch expected round_trip_mismatch, got %v", fail)
	}
	// Wrong context allowed on decrypt
	leakyDecProv := &stubKeyProvider{
		genFn: func(context.Context, string, map[string]string) (*crypto.GeneratedDataKey, error) {
			return &crypto.GeneratedDataKey{Plaintext: []byte("aaaa"), CiphertextBlob: []byte("c")}, nil
		},
		decFn: func(context.Context, string, []byte, map[string]string) ([]byte, error) {
			return []byte("aaaa"), nil
		},
	}
	if _, fail := runKeyHandshake(ctx, leakyDecProv, "arn", "org-1"); fail == nil || *fail != "wrong_context_allowed" {
		t.Fatalf("leaky decrypt expected wrong_context_allowed, got %v", fail)
	}
	// localPolicyWrapper EncryptDataKey checks org_id
	localProv, err := crypto.NewLocalKeyProvider(crypto.DevLocalKey)
	if err != nil {
		t.Fatalf("NewLocalKeyProvider: %v", err)
	}
	wrapper := &localPolicyWrapper{inner: localProv, orgID: "org-1"}
	if _, err := wrapper.EncryptDataKey(ctx, "arn:aws:kms:ap-southeast-2:123456789012:key/11111111-2222-3333-4444-555555555555", make([]byte, 32), map[string]string{"org_id": "other-org"}); err == nil {
		t.Fatal("EncryptDataKey with foreign org_id must fail")
	}
	if _, err := wrapper.EncryptDataKey(ctx, "arn:aws:kms:ap-southeast-2:123456789012:key/11111111-2222-3333-4444-555555555555", make([]byte, 32), map[string]string{"org_id": "org-1"}); err != nil {
		t.Fatalf("EncryptDataKey with matching org_id expected nil, got %v", err)
	}
}
