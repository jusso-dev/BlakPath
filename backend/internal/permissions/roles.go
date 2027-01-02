package permissions

// SystemRoleSlug identifies one of the 11 built-in BlakPath system role templates.
type SystemRoleSlug string

const (
	RoleApplicant               SystemRoleSlug = "applicant"
	RoleApplicantRepresentative SystemRoleSlug = "applicant-representative"
	RoleIntakeOfficer           SystemRoleSlug = "intake-officer"
	RoleCaseOfficer             SystemRoleSlug = "case-officer"
	RoleGenealogyOfficer        SystemRoleSlug = "genealogy-officer"
	RoleElderCulturalAuthority  SystemRoleSlug = "elder-cultural-authority"
	RoleCommitteeMember         SystemRoleSlug = "committee-member"
	RoleCommitteeChair          SystemRoleSlug = "committee-chair"
	RoleRecordsOfficer          SystemRoleSlug = "records-officer"
	RoleOrganisationAdmin       SystemRoleSlug = "organisation-admin"
	RolePlatformOperator        SystemRoleSlug = "platform-operator"
)

// AllSystemRoleSlugs lists all 11 built-in system roles in stable order.
var AllSystemRoleSlugs = []SystemRoleSlug{
	RoleApplicant,
	RoleApplicantRepresentative,
	RoleIntakeOfficer,
	RoleCaseOfficer,
	RoleGenealogyOfficer,
	RoleElderCulturalAuthority,
	RoleCommitteeMember,
	RoleCommitteeChair,
	RoleRecordsOfficer,
	RoleOrganisationAdmin,
	RolePlatformOperator,
}

// SystemRoleTemplate defines a built-in role template and its explicit
// allow-list of permissions.
type SystemRoleTemplate struct {
	Slug        SystemRoleSlug
	Name        string
	Description string
	Permissions []Permission
}

// SystemRoles maps each of the 11 system role slugs to its exact template,
// matching src/lib/permissions/roles.ts verbatim.
var SystemRoles = map[SystemRoleSlug]SystemRoleTemplate{
	RoleApplicant: {
		Slug:        RoleApplicant,
		Name:        "Applicant",
		Description: "A person applying for confirmation. Can start and view their own application and upload their own evidence.",
		Permissions: []Permission{
			PermApplicationCreate,
			PermApplicationReadOwn,
			PermEvidenceUploadOwn,
			PermFamilyLinkRequest,
		},
	},

	RoleApplicantRepresentative: {
		Slug:        RoleApplicantRepresentative,
		Name:        "Applicant Representative",
		Description: "A person authorised to act for an applicant (e.g. a parent or advocate). Access is always time-boxed and consent-backed.",
		Permissions: []Permission{
			PermApplicationCreate,
			PermApplicationReadOwn,
			PermEvidenceUploadOwn,
			PermFamilyLinkRequest,
		},
	},

	RoleIntakeOfficer: {
		Slug:        RoleIntakeOfficer,
		Name:        "Intake Officer",
		Description: "Receives applications, records intake details and assigns work. Does not review or decide.",
		Permissions: []Permission{
			PermApplicationCreate,
			PermApplicationReadAny,
			PermApplicationUpdateIntake,
			PermApplicationAssign,
			PermEvidenceReadAssigned,
			PermEvidenceUploadOnBehalf,
			PermEvidenceRequest,
			PermCorrespondenceSend,
			PermClientCreate,
			PermClientReadAny,
			PermClientAssignTeam,
			PermCalendarCreate,
			PermCalendarReadAny,
		},
	},

	RoleCaseOfficer: {
		Slug:        RoleCaseOfficer,
		Name:        "Case Officer",
		Description: "Prepares and reviews assigned applications for the committee. Cannot finalise decisions or sign certificates.",
		Permissions: []Permission{
			PermApplicationReadAssigned,
			PermApplicationUpdateIntake,
			PermEvidenceReadAssigned,
			PermEvidenceUploadOnBehalf,
			PermEvidenceClassify,
			PermEvidenceDownload,
			PermEvidenceRequest,
			PermFamilyLinkRequest,
			PermReviewCreate,
			PermReviewFinalise,
			PermCorrespondenceSend,
			PermClientReadAssigned,
			PermCalendarCreate,
			PermCalendarReadAny,
		},
	},

	RoleGenealogyOfficer: {
		Slug:        RoleGenealogyOfficer,
		Name:        "Genealogy Officer",
		Description: "Carries out family-connection and records research to support (never determine) an application.",
		Permissions: []Permission{
			PermApplicationReadAssigned,
			PermEvidenceReadAssigned,
			PermEvidenceClassify,
			PermEvidenceDownload,
			PermFamilyLinkRequest,
			PermFamilyLinkApprove,
			PermReviewCreate,
		},
	},

	RoleElderCulturalAuthority: {
		Slug:        RoleElderCulturalAuthority,
		Name:        "Elder / Cultural Authority",
		Description: "Provides cultural authority input to the committee. May access meeting packs, declare conflicts and vote.",
		Permissions: []Permission{
			PermApplicationReadAssigned,
			PermEvidenceReadAssigned,
			PermFamilyLinkApprove,
			PermReviewCreate,
			PermMeetingPackAccess,
			PermConflictDeclare,
			PermDecisionVote,
		},
	},

	RoleCommitteeMember: {
		Slug:        RoleCommitteeMember,
		Name:        "Committee Member",
		Description: "Sits on the confirmation committee. Accesses the meeting pack, declares conflicts and votes. Cannot finalise or sign.",
		Permissions: []Permission{
			PermApplicationReadAny,
			PermMeetingPackAccess,
			PermConflictDeclare,
			PermDecisionPropose,
			PermDecisionVote,
			PermCalendarReadAny,
		},
	},

	RoleCommitteeChair: {
		Slug:        RoleCommitteeChair,
		Name:        "Committee Chair",
		Description: "Chairs the committee. Manages meetings and agendas, finalises decisions and signs certificates, subject to conflict guards.",
		Permissions: []Permission{
			PermApplicationReadAny,
			PermMeetingCreate,
			PermMeetingAgendaManage,
			PermMeetingPackAccess,
			PermConflictDeclare,
			PermDecisionPropose,
			PermDecisionVote,
			PermDecisionFinalise,
			PermCertificateGenerate,
			PermCertificateSign,
			PermCertificateRevoke,
			PermCorrespondenceSend,
			PermCalendarCreate,
			PermCalendarReadAny,
			PermCalendarUpdateAny,
		},
	},

	RoleRecordsOfficer: {
		Slug:        RoleRecordsOfficer,
		Name:        "Records Officer",
		Description: "Custodian of records. Generates certificates from finalised decisions and manages retention. Does not vote or sign.",
		Permissions: []Permission{
			PermApplicationReadAny,
			PermEvidenceReadAssigned,
			PermEvidenceClassify,
			PermEvidenceDownload,
			PermCertificateGenerate,
			PermCorrespondenceSend,
			PermCorrespondenceManageTemplates,
			PermReportView,
			PermReportExport,
			PermRetentionManage,
			PermClientReadAny,
			PermCalendarReadAny,
		},
	},

	RoleOrganisationAdmin: {
		Slug:        RoleOrganisationAdmin,
		Name:        "Organisation Administrator",
		Description: "Administers people and configuration. Deliberately holds NO evidence, decision or certificate permissions (separation of duties).",
		Permissions: []Permission{
			PermTenantConfigure,
			PermMembershipManage,
			PermCorrespondenceManageTemplates,
			PermMCPRead,
			PermMCPReadPII,
			PermReportView,
			PermAuditView,
			PermBreakGlassApprove,
			PermTeamCreate,
			PermTeamManage,
			PermGroupCreate,
			PermGroupManage,
			PermClientReadAny,
			PermCalendarReadAny,
		},
	},

	RolePlatformOperator: {
		Slug:        RolePlatformOperator,
		Name:        "Platform Operator",
		Description: "Anthropic-side / provider support role. Holds NO tenant data permissions; may only request break-glass access, which a tenant must approve.",
		Permissions: []Permission{
			PermBreakGlassRequest,
		},
	},
}

// IsSystemRoleSlug reports whether value is one of the 11 known system role slugs.
func IsSystemRoleSlug(value string) bool {
	_, ok := SystemRoles[SystemRoleSlug(value)]
	return ok
}

// PermissionsForRole returns a copy of the permissions granted to a system role.
func PermissionsForRole(slug SystemRoleSlug) []Permission {
	tmpl, ok := SystemRoles[slug]
	if !ok {
		return nil
	}
	out := make([]Permission, len(tmpl.Permissions))
	copy(out, tmpl.Permissions)
	return out
}

func isApplicantSlug(slug string) bool {
	return slug == string(RoleApplicant) || slug == string(RoleApplicantRepresentative)
}

// IsApplicantOnlyRole returns true when roleSlugs is non-empty and every role
// is an applicant-facing portal role (`applicant` or `applicant-representative`).
// A membership satisfying this must never be shown the staff shell.
func IsApplicantOnlyRole(roleSlugs []string) bool {
	if len(roleSlugs) == 0 {
		return false
	}
	for _, slug := range roleSlugs {
		if !isApplicantSlug(slug) {
			return false
		}
	}
	return true
}

// RequiresStaffMFA returns true when a membership holding roleSlugs must have a
// verified second factor (passkey or TOTP). Applicant-only memberships are the
// sole exception; empty role sets fail closed (return true).
func RequiresStaffMFA(roleSlugs []string) bool {
	if len(roleSlugs) == 0 {
		return true
	}
	for _, slug := range roleSlugs {
		if !isApplicantSlug(slug) {
			return true
		}
	}
	return false
}

// IsRoleAssignableToOrganisation reports whether a role record may be assigned
// to a membership in organisationID. `platform-operator` is never assignable.
func IsRoleAssignableToOrganisation(roleOrgID *string, isSystem bool, slug, organisationID string) bool {
	if slug == string(RolePlatformOperator) {
		return false
	}
	if roleOrgID != nil && *roleOrgID == organisationID {
		return true
	}
	return roleOrgID == nil && isSystem
}
