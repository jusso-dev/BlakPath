package permissions

// PRODUCT INVARIANT: not one permission in this catalogue authorises the
// software to DETERMINE Aboriginality. There is no score, rank, prediction,
// auto-approve or auto-reject permission — and there never will be. Every key
// here gates a HUMAN action (propose, vote, finalise, sign) or a data action
// (read, upload, classify). Determination authority always rests with
// authorised humans in the organisation.

// Permission is a canonical permission key in BlakPath.
type Permission string

// PermissionCategory groups permissions for admin UIs and DB seeding.
type PermissionCategory string

const (
	CategoryApplication    PermissionCategory = "application"
	CategoryEvidence       PermissionCategory = "evidence"
	CategoryFamilyLink     PermissionCategory = "family-link"
	CategoryReview         PermissionCategory = "review"
	CategoryMeeting        PermissionCategory = "meeting"
	CategoryCalendar       PermissionCategory = "calendar"
	CategoryTeam           PermissionCategory = "team"
	CategoryGroup          PermissionCategory = "group"
	CategoryClient         PermissionCategory = "client"
	CategoryDecision       PermissionCategory = "decision"
	CategoryCertificate    PermissionCategory = "certificate"
	CategoryCorrespondence PermissionCategory = "correspondence"
	CategoryReporting      PermissionCategory = "reporting"
	CategoryAudit          PermissionCategory = "audit"
	CategoryRetention      PermissionCategory = "retention"
	CategoryAdministration PermissionCategory = "administration"
	CategoryMCP            PermissionCategory = "mcp"
	CategoryBreakGlass     PermissionCategory = "break-glass"
)

// AllCategories lists all 18 permission categories in stable order.
var AllCategories = []PermissionCategory{
	CategoryApplication,
	CategoryEvidence,
	CategoryFamilyLink,
	CategoryReview,
	CategoryMeeting,
	CategoryCalendar,
	CategoryTeam,
	CategoryGroup,
	CategoryClient,
	CategoryDecision,
	CategoryCertificate,
	CategoryCorrespondence,
	CategoryReporting,
	CategoryAudit,
	CategoryRetention,
	CategoryAdministration,
	CategoryMCP,
	CategoryBreakGlass,
}

// All 50 permission keys matching src/lib/permissions/catalog.ts.
const (
	PermApplicationCreate       Permission = "application:create"
	PermApplicationReadOwn      Permission = "application:read-own"
	PermApplicationReadAssigned Permission = "application:read-assigned"
	PermApplicationReadAny      Permission = "application:read-any"
	PermApplicationUpdateIntake Permission = "application:update-intake"
	PermApplicationAssign       Permission = "application:assign"

	PermEvidenceUploadOwn      Permission = "evidence:upload-own"
	PermEvidenceUploadOnBehalf Permission = "evidence:upload-on-behalf"
	PermEvidenceReadAssigned   Permission = "evidence:read-assigned"
	PermEvidenceClassify       Permission = "evidence:classify"
	PermEvidenceDownload       Permission = "evidence:download"
	PermEvidenceRequest        Permission = "evidence:request"

	PermFamilyLinkRequest Permission = "family-link:request"
	PermFamilyLinkApprove Permission = "family-link:approve"

	PermReviewCreate   Permission = "review:create"
	PermReviewFinalise Permission = "review:finalise"

	PermMeetingCreate       Permission = "meeting:create"
	PermMeetingAgendaManage Permission = "meeting:agenda-manage"
	PermMeetingPackAccess   Permission = "meeting:pack-access"
	PermConflictDeclare     Permission = "conflict:declare"

	PermDecisionPropose  Permission = "decision:propose"
	PermDecisionVote     Permission = "decision:vote"
	PermDecisionFinalise Permission = "decision:finalise"

	PermCertificateGenerate Permission = "certificate:generate"
	PermCertificateSign     Permission = "certificate:sign"
	PermCertificateRevoke   Permission = "certificate:revoke"

	PermCorrespondenceSend            Permission = "correspondence:send"
	PermCorrespondenceManageTemplates Permission = "correspondence:manage-templates"

	PermReportView   Permission = "report:view"
	PermReportExport Permission = "report:export"

	PermAuditView Permission = "audit:view"

	PermRetentionManage Permission = "retention:manage"

	PermTenantConfigure  Permission = "tenant:configure"
	PermMembershipManage Permission = "membership:manage"

	PermBreakGlassRequest Permission = "break-glass:request"
	PermBreakGlassApprove Permission = "break-glass:approve"

	PermTeamCreate Permission = "team:create"
	PermTeamManage Permission = "team:manage"

	PermGroupCreate Permission = "group:create"
	PermGroupManage Permission = "group:manage"

	PermClientCreate       Permission = "client:create"
	PermClientReadAssigned Permission = "client:read-assigned"
	PermClientReadAny      Permission = "client:read-any"
	PermClientAssignTeam   Permission = "client:assign-team"

	PermCalendarCreate    Permission = "calendar:create"
	PermCalendarReadAny   Permission = "calendar:read-any"
	PermCalendarUpdateAny Permission = "calendar:update-any"
	PermCalendarDeleteAny Permission = "calendar:delete-any"

	PermMCPRead    Permission = "mcp:read"
	PermMCPReadPII Permission = "mcp:read-pii"
)

// PermissionDefinition describes a single permission in the catalogue.
type PermissionDefinition struct {
	Key         Permission
	Category    PermissionCategory
	Description string
}

// AllPermissions contains all 50 permission keys in the exact stable order of
// src/lib/permissions/catalog.ts.
var AllPermissions = []Permission{
	PermApplicationCreate,
	PermApplicationReadOwn,
	PermApplicationReadAssigned,
	PermApplicationReadAny,
	PermApplicationUpdateIntake,
	PermApplicationAssign,
	PermEvidenceUploadOwn,
	PermEvidenceUploadOnBehalf,
	PermEvidenceReadAssigned,
	PermEvidenceClassify,
	PermEvidenceDownload,
	PermEvidenceRequest,
	PermFamilyLinkRequest,
	PermFamilyLinkApprove,
	PermReviewCreate,
	PermReviewFinalise,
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
	PermCorrespondenceManageTemplates,
	PermReportView,
	PermReportExport,
	PermAuditView,
	PermRetentionManage,
	PermTenantConfigure,
	PermMembershipManage,
	PermBreakGlassRequest,
	PermBreakGlassApprove,
	PermTeamCreate,
	PermTeamManage,
	PermGroupCreate,
	PermGroupManage,
	PermClientCreate,
	PermClientReadAssigned,
	PermClientReadAny,
	PermClientAssignTeam,
	PermCalendarCreate,
	PermCalendarReadAny,
	PermCalendarUpdateAny,
	PermCalendarDeleteAny,
	PermMCPRead,
	PermMCPReadPII,
}

// PermissionCatalog maps every valid Permission key to its category and plain
// Australian English description.
var PermissionCatalog = map[Permission]PermissionDefinition{
	PermApplicationCreate: {
		Key:         PermApplicationCreate,
		Category:    CategoryApplication,
		Description: "Start a new Confirmation of Aboriginality application on behalf of an applicant.",
	},
	PermApplicationReadOwn: {
		Key:         PermApplicationReadOwn,
		Category:    CategoryApplication,
		Description: "View applications that the person themselves submitted or is represented on.",
	},
	PermApplicationReadAssigned: {
		Key:         PermApplicationReadAssigned,
		Category:    CategoryApplication,
		Description: "View applications assigned to the worker for handling.",
	},
	PermApplicationReadAny: {
		Key:         PermApplicationReadAny,
		Category:    CategoryApplication,
		Description: "View any application within the organisation, regardless of assignment.",
	},
	PermApplicationUpdateIntake: {
		Key:         PermApplicationUpdateIntake,
		Category:    CategoryApplication,
		Description: "Update intake details on an application (contact, demographic and administrative fields).",
	},
	PermApplicationAssign: {
		Key:         PermApplicationAssign,
		Category:    CategoryApplication,
		Description: "Assign or reassign an application to a worker.",
	},
	PermEvidenceUploadOwn: {
		Key:         PermEvidenceUploadOwn,
		Category:    CategoryEvidence,
		Description: "Upload supporting evidence to one’s own application.",
	},
	PermEvidenceUploadOnBehalf: {
		Key:         PermEvidenceUploadOnBehalf,
		Category:    CategoryEvidence,
		Description: "Record evidence received on behalf of an applicant (post, email, in person or other), on an application the actor can read.",
	},
	PermEvidenceReadAssigned: {
		Key:         PermEvidenceReadAssigned,
		Category:    CategoryEvidence,
		Description: "View evidence attached to an assigned application.",
	},
	PermEvidenceClassify: {
		Key:         PermEvidenceClassify,
		Category:    CategoryEvidence,
		Description: "Record the type and handling classification of a piece of evidence.",
	},
	PermEvidenceDownload: {
		Key:         PermEvidenceDownload,
		Category:    CategoryEvidence,
		Description: "Download the original file of a piece of evidence.",
	},
	PermEvidenceRequest: {
		Key:         PermEvidenceRequest,
		Category:    CategoryEvidence,
		Description: "Request further evidence from an applicant.",
	},
	PermFamilyLinkRequest: {
		Key:         PermFamilyLinkRequest,
		Category:    CategoryFamilyLink,
		Description: "Request that a family connection be recorded or verified for an application.",
	},
	PermFamilyLinkApprove: {
		Key:         PermFamilyLinkApprove,
		Category:    CategoryFamilyLink,
		Description: "Approve a requested family connection after appropriate cultural and records checks.",
	},
	PermReviewCreate: {
		Key:         PermReviewCreate,
		Category:    CategoryReview,
		Description: "Create a review of an application, recording observations for the committee.",
	},
	PermReviewFinalise: {
		Key:         PermReviewFinalise,
		Category:    CategoryReview,
		Description: "Finalise a review so it becomes part of the record put before the committee.",
	},
	PermMeetingCreate: {
		Key:         PermMeetingCreate,
		Category:    CategoryMeeting,
		Description: "Schedule a committee meeting.",
	},
	PermMeetingAgendaManage: {
		Key:         PermMeetingAgendaManage,
		Category:    CategoryMeeting,
		Description: "Add, remove and order applications on a meeting agenda.",
	},
	PermMeetingPackAccess: {
		Key:         PermMeetingPackAccess,
		Category:    CategoryMeeting,
		Description: "Access the confidential meeting pack of applications and supporting material.",
	},
	PermConflictDeclare: {
		Key:         PermConflictDeclare,
		Category:    CategoryMeeting,
		Description: "Declare a conflict of interest for a specific application or meeting item.",
	},
	PermDecisionPropose: {
		Key:         PermDecisionPropose,
		Category:    CategoryDecision,
		Description: "Propose a decision on an application for the committee to consider.",
	},
	PermDecisionVote: {
		Key:         PermDecisionVote,
		Category:    CategoryDecision,
		Description: "Cast a vote on a proposed decision as a committee member.",
	},
	PermDecisionFinalise: {
		Key:         PermDecisionFinalise,
		Category:    CategoryDecision,
		Description: "Finalise and record the committee’s decision on an application.",
	},
	PermCertificateGenerate: {
		Key:         PermCertificateGenerate,
		Category:    CategoryCertificate,
		Description: "Generate a draft Confirmation of Aboriginality certificate from a finalised decision.",
	},
	PermCertificateSign: {
		Key:         PermCertificateSign,
		Category:    CategoryCertificate,
		Description: "Sign a certificate, giving it authority on behalf of the organisation.",
	},
	PermCertificateRevoke: {
		Key:         PermCertificateRevoke,
		Category:    CategoryCertificate,
		Description: "Revoke a previously issued certificate.",
	},
	PermCorrespondenceSend: {
		Key:         PermCorrespondenceSend,
		Category:    CategoryCorrespondence,
		Description: "Prepare and send a letter or email to an applicant. Sending is a separate human action. The software never sends an outcome by itself.",
	},
	PermCorrespondenceManageTemplates: {
		Key:         PermCorrespondenceManageTemplates,
		Category:    CategoryCorrespondence,
		Description: "Create and edit the organisation’s letter templates.",
	},
	PermReportView: {
		Key:         PermReportView,
		Category:    CategoryReporting,
		Description: "View operational and administrative reports for the organisation.",
	},
	PermReportExport: {
		Key:         PermReportExport,
		Category:    CategoryReporting,
		Description: "Export report data (a sensitive action that is always audit-logged).",
	},
	PermAuditView: {
		Key:         PermAuditView,
		Category:    CategoryAudit,
		Description: "View the tamper-evident audit trail for the organisation.",
	},
	PermRetentionManage: {
		Key:         PermRetentionManage,
		Category:    CategoryRetention,
		Description: "Manage data-retention settings and act on retention schedules.",
	},
	PermTenantConfigure: {
		Key:         PermTenantConfigure,
		Category:    CategoryAdministration,
		Description: "Configure the organisation’s settings, terminology, guidance and branding.",
	},
	PermMembershipManage: {
		Key:         PermMembershipManage,
		Category:    CategoryAdministration,
		Description: "Invite, suspend and assign roles to people in the organisation.",
	},
	PermBreakGlassRequest: {
		Key:         PermBreakGlassRequest,
		Category:    CategoryBreakGlass,
		Description: "Request emergency (break-glass) access for a specific, time-boxed support purpose.",
	},
	PermBreakGlassApprove: {
		Key:         PermBreakGlassApprove,
		Category:    CategoryBreakGlass,
		Description: "Approve a break-glass request (must be a different person from the requester).",
	},
	PermTeamCreate: {
		Key:         PermTeamCreate,
		Category:    CategoryTeam,
		Description: "Create a team inside the organisation.",
	},
	PermTeamManage: {
		Key:         PermTeamManage,
		Category:    CategoryTeam,
		Description: "Manage teams and assign staff to teams.",
	},
	PermGroupCreate: {
		Key:         PermGroupCreate,
		Category:    CategoryGroup,
		Description: "Create a group inside the organisation.",
	},
	PermGroupManage: {
		Key:         PermGroupManage,
		Category:    CategoryGroup,
		Description: "Manage groups and assign staff to groups.",
	},
	PermClientCreate: {
		Key:         PermClientCreate,
		Category:    CategoryClient,
		Description: "Register a new client person record for the organisation.",
	},
	PermClientReadAssigned: {
		Key:         PermClientReadAssigned,
		Category:    CategoryClient,
		Description: "View clients assigned to your team or group.",
	},
	PermClientReadAny: {
		Key:         PermClientReadAny,
		Category:    CategoryClient,
		Description: "View any client in the organisation, regardless of assignment.",
	},
	PermClientAssignTeam: {
		Key:         PermClientAssignTeam,
		Category:    CategoryClient,
		Description: "Assign or reassign a client to a team.",
	},
	PermCalendarCreate: {
		Key:         PermCalendarCreate,
		Category:    CategoryCalendar,
		Description: "Create a calendar event.",
	},
	PermCalendarReadAny: {
		Key:         PermCalendarReadAny,
		Category:    CategoryCalendar,
		Description: "View any calendar event in the organisation.",
	},
	PermCalendarUpdateAny: {
		Key:         PermCalendarUpdateAny,
		Category:    CategoryCalendar,
		Description: "Reschedule or edit any calendar event.",
	},
	PermCalendarDeleteAny: {
		Key:         PermCalendarDeleteAny,
		Category:    CategoryCalendar,
		Description: "Delete a calendar event.",
	},
	PermMCPRead: {
		Key:         PermMCPRead,
		Category:    CategoryMCP,
		Description: "Call read-only external tool access for this organisation. Responses omit applicant names and other direct identifiers.",
	},
	PermMCPReadPII: {
		Key:         PermMCPReadPII,
		Category:    CategoryMCP,
		Description: "Include applicant names and recorded decision outcomes in external tool responses. Grant only for an approved, declared destination.",
	},
}

// IsPermission reports whether value is one of the 50 known permission keys.
func IsPermission(value string) bool {
	_, ok := PermissionCatalog[Permission(value)]
	return ok
}

// GetPermission looks up a PermissionDefinition by raw string key.
func GetPermission(value string) (PermissionDefinition, bool) {
	def, ok := PermissionCatalog[Permission(value)]
	return def, ok
}
