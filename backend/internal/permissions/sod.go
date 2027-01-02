package permissions

import "errors"

// SoDRule identifies one of the 5 Separation of Duties rules enforced on custom
// organisation roles (matching src/domains/roles/separation-of-duties.ts).
type SoDRule string

const (
	RulePlatformOnly         SoDRule = "platform-only"
	RuleAdminVsCaseAuthority SoDRule = "admin-vs-case-authority"
	RuleIntakeVsFinaliseSign SoDRule = "intake-vs-finalise-sign"
	RuleApplicantVsStaff     SoDRule = "applicant-vs-staff"
	RuleMCPPIIRequiresRead   SoDRule = "mcp-pii-requires-read"
)

// SoDViolation describes a single separation-of-duties conflict on a candidate
// custom role permission set.
type SoDViolation struct {
	Rule                   SoDRule      `json:"rule"`
	Message                string       `json:"message"`
	ConflictingPermissions []Permission `json:"conflictingPermissions"`
}

// ForbiddenCustomPermissions lists platform-only keys that may never appear on
// any organisation custom role.
var ForbiddenCustomPermissions = []Permission{
	PermBreakGlassRequest,
}

var (
	forbiddenCustomSet = map[Permission]bool{
		PermBreakGlassRequest: true,
	}

	adminGovernanceSet = map[Permission]bool{
		PermTenantConfigure:   true,
		PermMembershipManage:  true,
		PermAuditView:         true,
		PermBreakGlassApprove: true,
	}

	caseSensitiveSet = map[Permission]bool{
		PermEvidenceUploadOwn:      true,
		PermEvidenceUploadOnBehalf: true,
		PermEvidenceReadAssigned:   true,
		PermEvidenceClassify:       true,
		PermEvidenceDownload:       true,
		PermEvidenceRequest:        true,
		PermDecisionPropose:        true,
		PermDecisionVote:           true,
		PermDecisionFinalise:       true,
		PermCertificateGenerate:    true,
		PermCertificateSign:        true,
		PermCertificateRevoke:      true,
	}

	casePreparationSet = map[Permission]bool{
		PermApplicationCreate:       true,
		PermApplicationUpdateIntake: true,
		PermApplicationAssign:       true,
		PermEvidenceUploadOnBehalf:  true,
		PermEvidenceClassify:        true,
		PermReviewFinalise:          true,
	}

	finalAuthoritySet = map[Permission]bool{
		PermDecisionFinalise:  true,
		PermCertificateSign:   true,
		PermCertificateRevoke: true,
	}

	applicantSelfServiceSet = map[Permission]bool{
		PermApplicationReadOwn: true,
		PermEvidenceUploadOwn:  true,
	}

	staffWideSet = map[Permission]bool{
		PermApplicationReadAny: true,
		PermApplicationAssign:  true,
		PermDecisionFinalise:   true,
		PermCertificateSign:    true,
		PermMembershipManage:   true,
		PermTenantConfigure:    true,
		PermAuditView:          true,
	}
)

// CustomRoleAvailablePermissions returns the 49 permissions that organisations
// are permitted to consider for custom roles (excluding platform-only keys).
func CustomRoleAvailablePermissions() []Permission {
	out := make([]Permission, 0, len(AllPermissions))
	for _, p := range AllPermissions {
		if !forbiddenCustomSet[p] {
			out = append(out, p)
		}
	}
	return out
}

// ValidateCustomRolePermissions evaluates all 5 Separation of Duties rules on a
// candidate permission list for a tenant custom role. Returns an empty slice
// when every rule is satisfied.
func ValidateCustomRolePermissions(perms []Permission) []SoDViolation {
	unique := make([]Permission, 0, len(perms))
	held := make(map[Permission]bool, len(perms))
	for _, p := range perms {
		if !held[p] {
			held[p] = true
			unique = append(unique, p)
		}
	}

	violations := make([]SoDViolation, 0)

	// Rule 1: platform-only
	var forbidden []Permission
	for _, p := range unique {
		if forbiddenCustomSet[p] {
			forbidden = append(forbidden, p)
		}
	}
	if len(forbidden) > 0 {
		violations = append(violations, SoDViolation{
			Rule:                   RulePlatformOnly,
			Message:                "Platform-operator capabilities (such as break-glass:request) cannot be granted to an organisation role.",
			ConflictingPermissions: forbidden,
		})
	}

	// Rule 2: admin-vs-case-authority
	var adminHeld, caseSensitiveHeld []Permission
	for _, p := range unique {
		if adminGovernanceSet[p] {
			adminHeld = append(adminHeld, p)
		}
		if caseSensitiveSet[p] {
			caseSensitiveHeld = append(caseSensitiveHeld, p)
		}
	}
	if len(adminHeld) > 0 && len(caseSensitiveHeld) > 0 {
		conflicting := make([]Permission, 0, len(adminHeld)+len(caseSensitiveHeld))
		conflicting = append(conflicting, adminHeld...)
		conflicting = append(conflicting, caseSensitiveHeld...)
		violations = append(violations, SoDViolation{
			Rule:                   RuleAdminVsCaseAuthority,
			Message:                "Organisation administration and audit permissions cannot be combined with applicant evidence, committee decisions, or certificate authority.",
			ConflictingPermissions: conflicting,
		})
	}

	// Rule 3: intake-vs-finalise-sign
	var prepHeld, finalHeld []Permission
	for _, p := range unique {
		if casePreparationSet[p] {
			prepHeld = append(prepHeld, p)
		}
		if finalAuthoritySet[p] {
			finalHeld = append(finalHeld, p)
		}
	}
	if len(prepHeld) > 0 && len(finalHeld) > 0 {
		conflicting := make([]Permission, 0, len(prepHeld)+len(finalHeld))
		conflicting = append(conflicting, prepHeld...)
		conflicting = append(conflicting, finalHeld...)
		violations = append(violations, SoDViolation{
			Rule:                   RuleIntakeVsFinaliseSign,
			Message:                "Intake and case-preparation permissions cannot be combined with finalising committee decisions or signing/revoking certificates.",
			ConflictingPermissions: conflicting,
		})
	}

	// Rule 4: applicant-vs-staff
	var applicantHeld, staffWideHeld []Permission
	for _, p := range unique {
		if applicantSelfServiceSet[p] {
			applicantHeld = append(applicantHeld, p)
		}
		if staffWideSet[p] {
			staffWideHeld = append(staffWideHeld, p)
		}
	}
	if len(applicantHeld) > 0 && len(staffWideHeld) > 0 {
		conflicting := make([]Permission, 0, len(applicantHeld)+len(staffWideHeld))
		conflicting = append(conflicting, applicantHeld...)
		conflicting = append(conflicting, staffWideHeld...)
		violations = append(violations, SoDViolation{
			Rule:                   RuleApplicantVsStaff,
			Message:                "Applicant self-service permissions (application:read-own, evidence:upload-own) cannot be combined with organisation-wide staff or administrative access.",
			ConflictingPermissions: conflicting,
		})
	}

	// Rule 5: mcp-pii-requires-read
	if held[PermMCPReadPII] && !held[PermMCPRead] {
		violations = append(violations, SoDViolation{
			Rule:                   RuleMCPPIIRequiresRead,
			Message:                "mcp:read-pii requires mcp:read on the same role.",
			ConflictingPermissions: []Permission{PermMCPReadPII},
		})
	}

	return violations
}

// AuthErrorCode is a stable machine-readable code for authorisation refusals.
type AuthErrorCode string

const (
	ErrCodePermissionDenied   AuthErrorCode = "PERMISSION_DENIED"
	ErrCodeSeparationOfDuties AuthErrorCode = "SEPARATION_OF_DUTIES"
	ErrCodeConflictOfInterest AuthErrorCode = "CONFLICT_OF_INTEREST"
	ErrCodePolicyDenied       AuthErrorCode = "POLICY_DENIED"
)

const defaultAuthErrorMessage = "You do not have permission to perform this action."

// AuthorizationError represents a fail-closed authorisation denial whose Message
// is safe to surface verbatim without leaking resource existence.
type AuthorizationError struct {
	Code    AuthErrorCode
	Message string
}

func (e *AuthorizationError) Error() string {
	return e.Message
}

// NewAuthorizationError constructs an AuthorizationError with a default generic
// message when msg is empty.
func NewAuthorizationError(code AuthErrorCode, msg ...string) *AuthorizationError {
	text := defaultAuthErrorMessage
	if len(msg) > 0 && msg[0] != "" {
		text = msg[0]
	}
	return &AuthorizationError{
		Code:    code,
		Message: text,
	}
}

// IsAuthorizationError unwraps err into an *AuthorizationError if present.
func IsAuthorizationError(err error) (*AuthorizationError, bool) {
	var authErr *AuthorizationError
	if errors.As(err, &authErr) {
		return authErr, true
	}
	return nil, false
}

// AssertDifferentActor enforces a two-person control: actorA and actorB must
// both be non-empty and distinct, otherwise it fails closed with
// SEPARATION_OF_DUTIES.
func AssertDifferentActor(actorA, actorB string) error {
	if actorA == "" || actorB == "" || actorA == actorB {
		return NewAuthorizationError(
			ErrCodeSeparationOfDuties,
			"This action must be carried out by a different person.",
		)
	}
	return nil
}

// AssertNotConflicted fails closed with CONFLICT_OF_INTEREST if actorID appears
// in conflictedIDs (or if actorID is empty).
func AssertNotConflicted(actorID string, conflictedIDs []string) error {
	if actorID == "" {
		return NewAuthorizationError(
			ErrCodeConflictOfInterest,
			"You have a declared conflict of interest on this item.",
		)
	}
	for _, id := range conflictedIDs {
		if id == actorID {
			return NewAuthorizationError(
				ErrCodeConflictOfInterest,
				"You have a declared conflict of interest on this item.",
			)
		}
	}
	return nil
}

// PermissionSet is a fast lookup set of held permissions. A nil PermissionSet
// holds no permissions (fails closed).
type PermissionSet map[Permission]bool

// NewPermissionSet builds a PermissionSet from typed Permission values.
func NewPermissionSet(perms ...Permission) PermissionSet {
	set := make(PermissionSet, len(perms))
	for _, p := range perms {
		set[p] = true
	}
	return set
}

// PermissionSetFromStrings builds a PermissionSet from raw string keys,
// ignoring any unknown permission strings so unknown keys never confer access.
func PermissionSetFromStrings(raw []string) PermissionSet {
	set := make(PermissionSet, len(raw))
	for _, s := range raw {
		if IsPermission(s) {
			set[Permission(s)] = true
		}
	}
	return set
}

// HasPermission reports whether perms includes key.
func HasPermission(perms PermissionSet, key Permission) bool {
	return perms[key]
}

// HasAnyPermission reports whether perms includes at least one of keys.
func HasAnyPermission(perms PermissionSet, keys ...Permission) bool {
	for _, k := range keys {
		if perms[k] {
			return true
		}
	}
	return false
}

// HasAllPermissions reports whether perms includes every key in keys.
func HasAllPermissions(perms PermissionSet, keys ...Permission) bool {
	for _, k := range keys {
		if !perms[k] {
			return false
		}
	}
	return true
}

// RequirePermission returns nil if perms includes key, or an
// AuthorizationError(PERMISSION_DENIED) otherwise.
func RequirePermission(perms PermissionSet, key Permission) error {
	if !HasPermission(perms, key) {
		return NewAuthorizationError(ErrCodePermissionDenied)
	}
	return nil
}

// RequireAnyPermission returns nil if perms includes at least one of keys, or
// an AuthorizationError(PERMISSION_DENIED) otherwise.
func RequireAnyPermission(perms PermissionSet, keys ...Permission) error {
	if !HasAnyPermission(perms, keys...) {
		return NewAuthorizationError(ErrCodePermissionDenied)
	}
	return nil
}

// RequireAllPermissions returns nil if perms includes every key in keys, or an
// AuthorizationError(PERMISSION_DENIED) otherwise.
func RequireAllPermissions(perms PermissionSet, keys ...Permission) error {
	if !HasAllPermissions(perms, keys...) {
		return NewAuthorizationError(ErrCodePermissionDenied)
	}
	return nil
}
