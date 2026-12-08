use std::collections::HashSet;

pub struct PermissionDef {
    pub key: &'static str,
    pub category: &'static str,
    pub description: &'static str,
}

pub struct RoleDef {
    pub slug: &'static str,
    pub name: &'static str,
    pub description: &'static str,
    pub permissions: &'static [&'static str],
}

pub const APPLICANT_PORTAL_ROLE_SLUGS: &[&str] = &["applicant", "applicant-representative"];

pub const PERMISSION_CATALOG: &[PermissionDef] = &[
    PermissionDef {
        key: "application:create",
        category: "application",
        description: "Create a draft application",
    },
    PermissionDef {
        key: "application:read-own",
        category: "application",
        description: "Read own linked applications",
    },
    PermissionDef {
        key: "application:read-assigned",
        category: "application",
        description: "Read assigned or team-scoped applications",
    },
    PermissionDef {
        key: "application:read-any",
        category: "application",
        description: "Read any application in the organisation",
    },
    PermissionDef {
        key: "application:update-intake",
        category: "application",
        description: "Update intake details and status",
    },
    PermissionDef {
        key: "application:assign",
        category: "application",
        description: "Assign applications to staff",
    },
    PermissionDef {
        key: "evidence:upload-own",
        category: "evidence",
        description: "Upload supporting evidence on own application",
    },
    PermissionDef {
        key: "evidence:upload-on-behalf",
        category: "evidence",
        description: "Record evidence received on behalf of an applicant",
    },
    PermissionDef {
        key: "evidence:read-assigned",
        category: "evidence",
        description: "View evidence metadata on accessible cases",
    },
    PermissionDef {
        key: "evidence:classify",
        category: "evidence",
        description: "Classify verified supporting evidence",
    },
    PermissionDef {
        key: "evidence:download",
        category: "evidence",
        description: "Download malware-scanned clean evidence",
    },
    PermissionDef {
        key: "evidence:request",
        category: "evidence",
        description: "Request additional information from applicants",
    },
    PermissionDef {
        key: "family-link:request",
        category: "family-link",
        description: "Record a requested family link",
    },
    PermissionDef {
        key: "family-link:approve",
        category: "family-link",
        description: "Approve or dispute recorded family links",
    },
    PermissionDef {
        key: "review:create",
        category: "review",
        description: "Create and comment on case reviews",
    },
    PermissionDef {
        key: "review:finalise",
        category: "review",
        description: "Finalise or reopen case reviews",
    },
    PermissionDef {
        key: "meeting:create",
        category: "meeting",
        description: "Schedule committee meetings",
    },
    PermissionDef {
        key: "meeting:agenda-manage",
        category: "meeting",
        description: "Manage committee meeting agendas, attendance, and minutes",
    },
    PermissionDef {
        key: "meeting:pack-access",
        category: "meeting",
        description: "Access confidential committee meeting packs",
    },
    PermissionDef {
        key: "conflict:declare",
        category: "meeting",
        description: "Declare or clear conflicts of interest",
    },
    PermissionDef {
        key: "calendar:create",
        category: "calendar",
        description: "Create organisation calendar events",
    },
    PermissionDef {
        key: "calendar:read-any",
        category: "calendar",
        description: "View organisation calendar events",
    },
    PermissionDef {
        key: "calendar:update-any",
        category: "calendar",
        description: "Reschedule or edit organisation calendar events",
    },
    PermissionDef {
        key: "calendar:delete-any",
        category: "calendar",
        description: "Delete organisation calendar events",
    },
    PermissionDef {
        key: "team:create",
        category: "team",
        description: "Create organisation teams",
    },
    PermissionDef {
        key: "team:manage",
        category: "team",
        description: "Manage team memberships",
    },
    PermissionDef {
        key: "group:create",
        category: "group",
        description: "Create staff groups",
    },
    PermissionDef {
        key: "group:manage",
        category: "group",
        description: "Manage staff group memberships",
    },
    PermissionDef {
        key: "client:create",
        category: "client",
        description: "Create client records",
    },
    PermissionDef {
        key: "client:read-assigned",
        category: "client",
        description: "Read clients assigned to own team",
    },
    PermissionDef {
        key: "client:read-any",
        category: "client",
        description: "Read all organisation clients",
    },
    PermissionDef {
        key: "client:assign-team",
        category: "client",
        description: "Assign clients to teams",
    },
    PermissionDef {
        key: "decision:propose",
        category: "decision",
        description: "Propose a committee decision",
    },
    PermissionDef {
        key: "decision:vote",
        category: "decision",
        description: "Cast a committee vote",
    },
    PermissionDef {
        key: "decision:finalise",
        category: "decision",
        description: "Record explicit final committee outcome",
    },
    PermissionDef {
        key: "certificate:generate",
        category: "certificate",
        description: "Generate draft confirmation certificates",
    },
    PermissionDef {
        key: "certificate:sign",
        category: "certificate",
        description: "Cryptographically sign and seal certificates",
    },
    PermissionDef {
        key: "certificate:revoke",
        category: "certificate",
        description: "Revoke or reissue signed certificates",
    },
    PermissionDef {
        key: "correspondence:send",
        category: "correspondence",
        description: "Draft and send applicant correspondence",
    },
    PermissionDef {
        key: "correspondence:manage-templates",
        category: "correspondence",
        description: "Manage organisation letter templates",
    },
    PermissionDef {
        key: "report:view",
        category: "reporting",
        description: "View reporting dashboard and export status",
    },
    PermissionDef {
        key: "report:export",
        category: "reporting",
        description: "Request and download CSV exports",
    },
    PermissionDef {
        key: "audit:view",
        category: "audit",
        description: "Inspect audit trail and record monthly reviews",
    },
    PermissionDef {
        key: "retention:manage",
        category: "retention",
        description: "Manage retention policies, disposal authorities, and legal holds",
    },
    PermissionDef {
        key: "tenant:configure",
        category: "administration",
        description: "Configure organisation settings, domains, keys, API keys, webhooks, SSO",
    },
    PermissionDef {
        key: "membership:manage",
        category: "administration",
        description: "Invite, suspend, and manage organisation staff roles",
    },
    PermissionDef {
        key: "mcp:read",
        category: "mcp",
        description: "Read-only non-PII MCP tool access",
    },
    PermissionDef {
        key: "mcp:read-pii",
        category: "mcp",
        description: "Read-only PII-inclusive MCP tool access",
    },
    PermissionDef {
        key: "break-glass:request",
        category: "break-glass",
        description: "Request emergency read-only support access",
    },
    PermissionDef {
        key: "break-glass:approve",
        category: "break-glass",
        description: "Approve, deny, revoke, or review break-glass requests",
    },
];

pub const SYSTEM_ROLES: &[RoleDef] = &[
    RoleDef {
        slug: "applicant",
        name: "Applicant",
        description: "Applicant accessing their own Confirmation of Aboriginality application.",
        permissions: &[
            "application:create",
            "application:read-own",
            "evidence:upload-own",
            "family-link:request",
        ],
    },
    RoleDef {
        slug: "applicant-representative",
        name: "Applicant Representative",
        description: "Authorised representative assisting an applicant with consent.",
        permissions: &[
            "application:create",
            "application:read-own",
            "evidence:upload-own",
            "family-link:request",
        ],
    },
    RoleDef {
        slug: "intake-officer",
        name: "Intake Officer",
        description: "Receives applications, verifies completeness, and assigns cases.",
        permissions: &[
            "application:create",
            "application:read-any",
            "application:update-intake",
            "application:assign",
            "evidence:read-assigned",
            "evidence:upload-on-behalf",
            "evidence:request",
            "correspondence:send",
            "client:create",
            "client:read-any",
            "client:assign-team",
            "calendar:create",
            "calendar:read-any",
        ],
    },
    RoleDef {
        slug: "case-officer",
        name: "Case Officer",
        description: "Works assigned and team-scoped cases through review.",
        permissions: &[
            "application:read-assigned",
            "application:update-intake",
            "evidence:read-assigned",
            "evidence:upload-on-behalf",
            "evidence:classify",
            "evidence:download",
            "evidence:request",
            "family-link:request",
            "review:create",
            "review:finalise",
            "correspondence:send",
            "client:read-assigned",
            "calendar:create",
            "calendar:read-any",
        ],
    },
    RoleDef {
        slug: "genealogy-officer",
        name: "Genealogy Officer",
        description: "Reviews family links and genealogical records.",
        permissions: &[
            "application:read-assigned",
            "evidence:read-assigned",
            "evidence:classify",
            "evidence:download",
            "family-link:request",
            "family-link:approve",
            "review:create",
        ],
    },
    RoleDef {
        slug: "elder-cultural-authority",
        name: "Elder / Cultural Authority",
        description: "Provides cultural authority review and committee voting.",
        permissions: &[
            "application:read-assigned",
            "evidence:read-assigned",
            "family-link:approve",
            "review:create",
            "meeting:pack-access",
            "conflict:declare",
            "decision:vote",
        ],
    },
    RoleDef {
        slug: "committee-member",
        name: "Committee Member",
        description: "Participates in committee sittings and votes on decisions.",
        permissions: &[
            "application:read-any",
            "meeting:pack-access",
            "conflict:declare",
            "decision:propose",
            "decision:vote",
            "calendar:read-any",
        ],
    },
    RoleDef {
        slug: "committee-chair",
        name: "Committee Chair",
        description: "Chairs committee meetings, finalises recorded decisions, and seals certificates.",
        permissions: &[
            "application:read-any",
            "meeting:create",
            "meeting:agenda-manage",
            "meeting:pack-access",
            "conflict:declare",
            "decision:propose",
            "decision:vote",
            "decision:finalise",
            "certificate:generate",
            "certificate:sign",
            "certificate:revoke",
            "correspondence:send",
            "calendar:create",
            "calendar:read-any",
            "calendar:update-any",
        ],
    },
    RoleDef {
        slug: "records-officer",
        name: "Records Officer",
        description: "Manages evidence, certificates, correspondence, reporting, and disposal authorities.",
        permissions: &[
            "application:read-any",
            "evidence:read-assigned",
            "evidence:classify",
            "evidence:download",
            "certificate:generate",
            "correspondence:send",
            "correspondence:manage-templates",
            "report:view",
            "report:export",
            "retention:manage",
            "client:read-any",
            "calendar:read-any",
        ],
    },
    RoleDef {
        slug: "organisation-admin",
        name: "Organisation Administrator",
        description: "Administers organisation settings, memberships, teams, audit, and break-glass approvals.",
        permissions: &[
            "tenant:configure",
            "membership:manage",
            "correspondence:manage-templates",
            "mcp:read",
            "mcp:read-pii",
            "report:view",
            "audit:view",
            "break-glass:approve",
            "team:create",
            "team:manage",
            "group:create",
            "group:manage",
            "client:read-any",
            "calendar:read-any",
        ],
    },
    RoleDef {
        slug: "platform-operator",
        name: "Platform Operator",
        description: "Platform operator permitted only to request break-glass emergency access.",
        permissions: &["break-glass:request"],
    },
];

pub fn is_applicant_only_roles(role_slugs: &[String]) -> bool {
    !role_slugs.is_empty()
        && role_slugs
            .iter()
            .all(|slug| APPLICANT_PORTAL_ROLE_SLUGS.contains(&slug.as_str()))
}

pub fn has_any_permission(granted: &HashSet<String>, required: &[&str]) -> bool {
    required.iter().any(|perm| granted.contains(*perm))
}
