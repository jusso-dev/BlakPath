package permissions

import (
	"strings"
	"testing"
)

func TestPermissionCatalogCountAndIntegrity(t *testing.T) {
	if len(AllPermissions) != 50 {
		t.Fatalf("len(AllPermissions) = %d, want 50", len(AllPermissions))
	}
	if len(PermissionCatalog) != 50 {
		t.Fatalf("len(PermissionCatalog) = %d, want 50", len(PermissionCatalog))
	}

	seen := make(map[Permission]bool, len(AllPermissions))
	for _, p := range AllPermissions {
		if seen[p] {
			t.Fatalf("duplicate permission in AllPermissions: %s", p)
		}
		seen[p] = true
		if !IsPermission(string(p)) {
			t.Fatalf("IsPermission(%q) = false", p)
		}
		def, ok := GetPermission(string(p))
		if !ok || def.Key != p || def.Description == "" || def.Category == "" {
			t.Fatalf("incomplete catalog entry for %q: %+v", p, def)
		}
		// Product invariant: never any identity scoring/ranking/auto-determination permission.
		lower := strings.ToLower(string(p))
		for _, banned := range []string{"score", "rank", "predict", "auto-approve", "auto-reject", "determine"} {
			if strings.Contains(lower, banned) {
				t.Fatalf("forbidden capability name %q found in permission %q", banned, p)
			}
		}
	}

	if IsPermission("not:a-real-permission") {
		t.Fatal("IsPermission accepted unknown key")
	}
}

func TestSystemRolesCountAndBoundaries(t *testing.T) {
	if len(AllSystemRoleSlugs) != 11 {
		t.Fatalf("len(AllSystemRoleSlugs) = %d, want 11", len(AllSystemRoleSlugs))
	}
	if len(SystemRoles) != 11 {
		t.Fatalf("len(SystemRoles) = %d, want 11", len(SystemRoles))
	}

	for _, slug := range AllSystemRoleSlugs {
		if !IsSystemRoleSlug(string(slug)) {
			t.Fatalf("IsSystemRoleSlug(%q) = false", slug)
		}
		tmpl, ok := SystemRoles[slug]
		if !ok || tmpl.Slug != slug || tmpl.Name == "" || tmpl.Description == "" {
			t.Fatalf("incomplete role template for %q", slug)
		}
		for _, p := range tmpl.Permissions {
			if !IsPermission(string(p)) {
				t.Fatalf("role %q references unknown permission %q", slug, p)
			}
		}
		// Every non-platform built-in role must satisfy all 5 custom-role SoD rules!
		if slug != RolePlatformOperator {
			if violations := ValidateCustomRolePermissions(tmpl.Permissions); len(violations) > 0 {
				t.Fatalf("built-in tenant role %q violates SoD: %+v", slug, violations)
			}
		}
	}

	// Verify structural SoD boundaries on key system roles:
	orgAdmin := NewPermissionSet(PermissionsForRole(RoleOrganisationAdmin)...)
	for _, forbidden := range []Permission{
		PermEvidenceReadAssigned, PermEvidenceUploadOnBehalf, PermEvidenceDownload,
		PermDecisionPropose, PermDecisionVote, PermDecisionFinalise,
		PermCertificateGenerate, PermCertificateSign, PermCertificateRevoke,
	} {
		if HasPermission(orgAdmin, forbidden) {
			t.Fatalf("organisation-admin must NOT hold %s", forbidden)
		}
	}

	caseOfficer := NewPermissionSet(PermissionsForRole(RoleCaseOfficer)...)
	if HasAnyPermission(caseOfficer, PermDecisionFinalise, PermCertificateSign) {
		t.Fatal("case-officer must NOT hold decision:finalise or certificate:sign")
	}

	committeeMember := NewPermissionSet(PermissionsForRole(RoleCommitteeMember)...)
	if HasAnyPermission(committeeMember, PermDecisionFinalise, PermCertificateSign) {
		t.Fatal("committee-member must NOT hold decision:finalise or certificate:sign")
	}

	platformOp := PermissionsForRole(RolePlatformOperator)
	if len(platformOp) != 1 || platformOp[0] != PermBreakGlassRequest {
		t.Fatalf("platform-operator must ONLY hold break-glass:request, got %v", platformOp)
	}
}

func TestApplicantOnlyAndStaffMFAPolicy(t *testing.T) {
	if !IsApplicantOnlyRole([]string{"applicant"}) {
		t.Fatal("applicant should be applicant-only")
	}
	if !IsApplicantOnlyRole([]string{"applicant", "applicant-representative"}) {
		t.Fatal("applicant + applicant-representative should be applicant-only")
	}
	if IsApplicantOnlyRole(nil) || IsApplicantOnlyRole([]string{}) {
		t.Fatal("empty role list must NOT be applicant-only")
	}
	if IsApplicantOnlyRole([]string{"applicant", "case-officer"}) {
		t.Fatal("mixed applicant + staff must NOT be applicant-only")
	}

	// Staff MFA policy: fail closed on empty, false only for applicant-only
	if !RequiresStaffMFA(nil) || !RequiresStaffMFA([]string{}) {
		t.Fatal("empty role list must require staff MFA (fail closed)")
	}
	if RequiresStaffMFA([]string{"applicant"}) {
		t.Fatal("applicant-only should not require staff MFA")
	}
	if RequiresStaffMFA([]string{"applicant-representative"}) {
		t.Fatal("applicant-representative-only should not require staff MFA")
	}
	if !RequiresStaffMFA([]string{"applicant", "intake-officer"}) {
		t.Fatal("mixed applicant + staff must require staff MFA")
	}
	if !RequiresStaffMFA([]string{"organisation-admin"}) {
		t.Fatal("organisation-admin must require staff MFA")
	}

	// Role assignability
	orgA := "org-a"
	orgB := "org-b"
	if IsRoleAssignableToOrganisation(nil, true, string(RolePlatformOperator), orgA) {
		t.Fatal("platform-operator must never be assignable to an org")
	}
	if !IsRoleAssignableToOrganisation(nil, true, string(RoleCaseOfficer), orgA) {
		t.Fatal("system role should be assignable")
	}
	if !IsRoleAssignableToOrganisation(&orgA, false, "custom-role", orgA) {
		t.Fatal("org's own custom role should be assignable")
	}
	if IsRoleAssignableToOrganisation(&orgB, false, "custom-role", orgA) {
		t.Fatal("another org's custom role must not be assignable")
	}
}

func TestValidateCustomRolePermissionsAll5Rules(t *testing.T) {
	if avail := CustomRoleAvailablePermissions(); len(avail) != 49 {
		t.Fatalf("len(CustomRoleAvailablePermissions) = %d, want 49", len(avail))
	}

	// Rule 1: platform-only
	v1 := ValidateCustomRolePermissions([]Permission{PermBreakGlassRequest})
	if len(v1) != 1 || v1[0].Rule != RulePlatformOnly {
		t.Fatalf("Rule 1 failed: %+v", v1)
	}

	// Rule 2: admin-vs-case-authority
	v2 := ValidateCustomRolePermissions([]Permission{PermTenantConfigure, PermEvidenceDownload})
	if len(v2) != 1 || v2[0].Rule != RuleAdminVsCaseAuthority {
		t.Fatalf("Rule 2 failed: %+v", v2)
	}

	// Rule 3: intake-vs-finalise-sign
	v3 := ValidateCustomRolePermissions([]Permission{PermApplicationCreate, PermDecisionFinalise})
	if len(v3) != 1 || v3[0].Rule != RuleIntakeVsFinaliseSign {
		t.Fatalf("Rule 3 failed: %+v", v3)
	}

	// Rule 4: applicant-vs-staff
	v4 := ValidateCustomRolePermissions([]Permission{PermApplicationReadOwn, PermApplicationReadAny})
	if len(v4) != 1 || v4[0].Rule != RuleApplicantVsStaff {
		t.Fatalf("Rule 4 failed: %+v", v4)
	}

	// Rule 5: mcp-pii-requires-read
	v5 := ValidateCustomRolePermissions([]Permission{PermMCPReadPII})
	if len(v5) != 1 || v5[0].Rule != RuleMCPPIIRequiresRead {
		t.Fatalf("Rule 5 failed: %+v", v5)
	}
	// Combining mcp:read + mcp:read-pii is valid
	if ok := ValidateCustomRolePermissions([]Permission{PermMCPRead, PermMCPReadPII}); len(ok) != 0 {
		t.Fatalf("mcp:read + mcp:read-pii should be valid, got %+v", ok)
	}

	// Multiple simultaneous violations all reported
	multi := ValidateCustomRolePermissions([]Permission{
		PermBreakGlassRequest,
		PermTenantConfigure,
		PermApplicationCreate,
		PermDecisionFinalise,
		PermApplicationReadOwn,
		PermMCPReadPII,
	})
	if len(multi) != 5 {
		t.Fatalf("expected all 5 rules triggered, got %d: %+v", len(multi), multi)
	}
}

func TestRuntimeAssertionsAndPermissionChecks(t *testing.T) {
	// AssertDifferentActor
	if err := AssertDifferentActor("user-1", "user-2"); err != nil {
		t.Fatalf("expected distinct actors to pass, got %v", err)
	}
	for _, pair := range [][2]string{{"user-1", "user-1"}, {"user-1", ""}, {"", "user-2"}, {"", ""}} {
		err := AssertDifferentActor(pair[0], pair[1])
		authErr, ok := IsAuthorizationError(err)
		if !ok || authErr.Code != ErrCodeSeparationOfDuties {
			t.Fatalf("AssertDifferentActor(%q, %q) = %v, want SEPARATION_OF_DUTIES", pair[0], pair[1], err)
		}
	}

	// AssertNotConflicted
	if err := AssertNotConflicted("user-1", []string{"user-2", "user-3"}); err != nil {
		t.Fatalf("expected non-conflicted actor to pass, got %v", err)
	}
	if err := AssertNotConflicted("user-2", []string{"user-2", "user-3"}); err == nil {
		t.Fatal("expected conflicted actor to fail")
	} else if authErr, ok := IsAuthorizationError(err); !ok || authErr.Code != ErrCodeConflictOfInterest {
		t.Fatalf("expected CONFLICT_OF_INTEREST, got %v", err)
	}
	if err := AssertNotConflicted("", []string{"user-2"}); err == nil {
		t.Fatal("expected empty actorID to fail closed")
	}

	// PermissionSet + Has/Require helpers
	perms := PermissionSetFromStrings([]string{"application:read-any", "bogus:key", "decision:vote"})
	if !HasPermission(perms, PermApplicationReadAny) || HasPermission(perms, Permission("bogus:key")) {
		t.Fatal("PermissionSetFromStrings failed to filter unknown keys")
	}
	if !HasAnyPermission(perms, PermCertificateSign, PermDecisionVote) {
		t.Fatal("HasAnyPermission should return true")
	}
	if HasAllPermissions(perms, PermApplicationReadAny, PermCertificateSign) {
		t.Fatal("HasAllPermissions should return false")
	}
	if err := RequirePermission(perms, PermApplicationReadAny); err != nil {
		t.Fatalf("RequirePermission failed for held key: %v", err)
	}
	if err := RequirePermission(perms, PermCertificateSign); err == nil {
		t.Fatal("RequirePermission should fail for unheld key")
	} else if authErr, ok := IsAuthorizationError(err); !ok || authErr.Code != ErrCodePermissionDenied {
		t.Fatalf("expected PERMISSION_DENIED, got %v", err)
	}
	if err := RequireAnyPermission(perms, PermCertificateSign, PermCertificateRevoke); err == nil {
		t.Fatal("RequireAnyPermission should fail when none held")
	}
	if err := RequireAnyPermission(perms, PermCertificateSign, PermDecisionVote); err != nil {
		t.Fatalf("RequireAnyPermission failed when one held: %v", err)
	}
	if err := RequireAllPermissions(perms, PermApplicationReadAny, PermDecisionVote); err != nil {
		t.Fatalf("RequireAllPermissions failed when all held: %v", err)
	}
	// Nil PermissionSet fails closed
	if HasPermission(nil, PermApplicationReadAny) {
		t.Fatal("nil PermissionSet must fail closed")
	}
}
