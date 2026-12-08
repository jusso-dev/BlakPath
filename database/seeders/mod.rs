use laravel::db::seeder;
use laravel::model::{create, update};
use laravel::str::Uuid;

use crate::enums::{
    ApplicationPriority, ApplicationStatus, CorrespondenceChannel, CorrespondenceKind, CorrespondenceStatus,
    MembershipStatus, OrganisationStatus,
};
use crate::models::{
    Application, ApplicationNote, ApplicationStatusHistory, CertificateTemplate, Client, CorrespondenceItem,
    CorrespondenceTemplate, EvidenceRequest, Membership, MembershipRole, Organisation, OrganisationKey,
    OrganisationSetting, Passkey, Permission, Role, RolePermission, Team, TeamMembership, User,
};
use crate::support::crypto::{blind_index, blind_index_tokens, seal_field, sha256_hex};
use crate::support::permissions::{PERMISSION_CATALOG, SYSTEM_ROLES};

pub const DEFAULT_CERTIFICATE_WORDING: &str = "Following consideration by authorised representatives of the organisation, this certificate records confirmation of Aboriginality in accordance with community governance processes.";

#[seeder(default, without_events)]
pub async fn database() -> laravel::Result<()> {
    roles_and_permissions().await?;
    Ok(())
}

#[seeder(without_events)]
pub async fn roles_and_permissions() -> laravel::Result<()> {
    for def in PERMISSION_CATALOG {
        if Permission::query()
            .filter(Permission::key.eq(def.key))
            .first()
            .await?
            .is_none()
        {
            create!(Permission {
                key: def.key,
                category: def.category,
                description: def.description,
            })
            .await?;
        }
    }

    for rdef in SYSTEM_ROLES {
        let role = match Role::query()
            .filter(Role::organisation_id.is_null() & Role::slug.eq(rdef.slug))
            .first()
            .await?
        {
            Some(existing) => existing,
            None => {
                create!(Role {
                    organisation_id: None::<Uuid>,
                    slug: rdef.slug,
                    name: rdef.name,
                    description: Some(rdef.description.to_owned()),
                    is_system: true,
                })
                .await?
            }
        };

        for perm_key in rdef.permissions {
            if RolePermission::query()
                .filter(RolePermission::role_id.eq(role.id) & RolePermission::permission_key.eq(*perm_key))
                .first()
                .await?
                .is_none()
            {
                create!(RolePermission {
                    role_id: role.id,
                    permission_key: *perm_key,
                })
                .await?;
            }
        }
    }

    Ok(())
}

pub async fn ensure_organisation_defaults(org_id: Uuid, signatory_name: &str) -> laravel::Result<()> {
    if OrganisationSetting::query()
        .filter(OrganisationSetting::organisation_id.eq(org_id))
        .first()
        .await?
        .is_none()
    {
        create!(OrganisationSetting {
            organisation_id: org_id,
            public_guidance: Some(serde_json::json!({
                "intro": "Apply with our community organisation for Confirmation of Aboriginality.",
                "processingNote": "Applications are considered by authorised community representatives."
            })),
            eligibility_guidance: Some(serde_json::json!({
                "criteria": "Applications are considered in line with community recognition and descent criteria."
            })),
            staff_idle_timeout_seconds: 2700,
        })
        .await?;
    }

    if OrganisationKey::query()
        .filter(OrganisationKey::organisation_id.eq(org_id))
        .first()
        .await?
        .is_none()
    {
        let key_arn = format!("arn:aws:kms:ap-southeast-2:000000000000:key/blakpath-{org_id}");
        let canary = seal_field(&format!("canary:{org_id}"))?;
        create!(OrganisationKey {
            organisation_id: org_id,
            custody_mode: "blakpath_managed",
            kms_key_arn: key_arn,
            key_version: 1,
            status: "active",
            validation_status: "passed",
            validated_at: Some(laravel::now()),
            canary_ciphertext: Some(canary),
            last_health_at: Some(laravel::now()),
            last_health_state: Some("healthy".to_owned()),
        })
        .await?;
    }

    if CertificateTemplate::query()
        .filter(CertificateTemplate::organisation_id.eq(org_id))
        .first()
        .await?
        .is_none()
    {
        create!(CertificateTemplate {
            organisation_id: org_id,
            template_version: 1,
            wording: DEFAULT_CERTIFICATE_WORDING,
            signatory_name,
            signatory_role: "Chairperson",
            content_hash: sha256_hex(DEFAULT_CERTIFICATE_WORDING.as_bytes()),
        })
        .await?;
    }

    if CorrespondenceTemplate::query()
        .filter(CorrespondenceTemplate::organisation_id.eq(org_id))
        .first()
        .await?
        .is_none()
    {
        create!(CorrespondenceTemplate {
            organisation_id: org_id,
            name: "Evidence request letter",
            kind: CorrespondenceKind::EvidenceRequest,
            subject_template: "Additional supporting information for {{reference}}",
            body_template: "Dear {{applicant_name}},\n\nThank you for your Confirmation of Aboriginality application ({{reference}}). To assist our community committee, please provide the requested supporting information when you are able.\n\nWarm regards,\n{{organisation_name}}",
            active: true,
        })
        .await?;

        create!(CorrespondenceTemplate {
            organisation_id: org_id,
            name: "Outcome notification letter",
            kind: CorrespondenceKind::Outcome,
            subject_template: "Update on your application {{reference}}",
            body_template: "Dear {{applicant_name}},\n\nThe authorised committee of {{organisation_name}} has recorded its outcome for application {{reference}}.\n\nWarm regards,\n{{organisation_name}}",
            active: true,
        })
        .await?;
    }

    Ok(())
}

pub struct E2eSeedConfig {
    pub admin_email: String,
    pub admin_password: String,
    pub staff_email: String,
    pub staff_password: String,
    pub case_officer_email: String,
    pub case_officer_password: String,
    pub unassigned_email: String,
    pub unassigned_password: String,
    pub mfa_pending_email: String,
    pub mfa_pending_password: String,
    pub applicant_email: String,
    pub applicant_password: String,
    pub admin_b_email: String,
    pub admin_b_password: String,
    pub operator_email: String,
    pub operator_password: String,
}

impl Default for E2eSeedConfig {
    fn default() -> Self {
        Self {
            admin_email: "admin@blakpath.local".into(),
            admin_password: "blakpath-dev-admin-2026".into(),
            staff_email: "staff@blakpath.local".into(),
            staff_password: "blakpath-dev-staff-2026".into(),
            case_officer_email: "case-officer@blakpath.local".into(),
            case_officer_password: "blakpath-dev-case-officer-2026".into(),
            unassigned_email: "unassigned-officer@blakpath.local".into(),
            unassigned_password: "blakpath-dev-unassigned-2026".into(),
            mfa_pending_email: "mfa-pending@blakpath.local".into(),
            mfa_pending_password: "blakpath-dev-mfa-2026".into(),
            applicant_email: "applicant@blakpath.local".into(),
            applicant_password: "blakpath-dev-applicant-2026".into(),
            admin_b_email: "admin-b@blakpath.local".into(),
            admin_b_password: "blakpath-dev-admin-b-2026".into(),
            operator_email: "operator@blakpath.local".into(),
            operator_password: "blakpath-dev-operator-2026".into(),
        }
    }
}

async fn upsert_user(
    name: &str,
    email: &str,
    password: &str,
    with_passkey: bool,
    is_operator: bool,
) -> laravel::Result<User> {
    let email_lc = email.trim().to_lowercase();
    let user = match User::query().filter(User::email.eq(&email_lc)).first().await? {
        Some(mut existing) => {
            update!(existing {
                name: name,
                password: password,
                email_verified_at: Some(laravel::now()),
                is_platform_operator: is_operator,
            })
            .await?;
            existing
        }
        None => {
            create!(User {
                name: name,
                email: email_lc.clone(),
                email_verified_at: Some(laravel::now()),
                password: password,
                is_platform_operator: is_operator,
            })
            .await?
        }
    };

    if with_passkey {
        let cred_id = format!("e2e-passkey-{}", user.id);
        if Passkey::query()
            .filter(Passkey::credential_id.eq(&cred_id))
            .first()
            .await?
            .is_none()
        {
            create!(Passkey {
                user_id: user.id,
                name: "Workstation Security Key",
                credential_id: cred_id,
                public_key: "e2e-bootstrap-public-key",
                device_type: Some("platform".to_owned()),
                backed_up: true,
            })
            .await?;
        }
    }

    Ok(user)
}

async fn assign_membership_roles(org_id: Uuid, user_id: Uuid, role_slugs: &[&str]) -> laravel::Result<Membership> {
    let membership = match Membership::query()
        .filter(Membership::organisation_id.eq(org_id) & Membership::user_id.eq(user_id))
        .first()
        .await?
    {
        Some(mut existing) => {
            if existing.status != MembershipStatus::Active {
                update!(existing {
                    status: MembershipStatus::Active
                })
                .await?;
            }
            existing
        }
        None => {
            create!(Membership {
                organisation_id: org_id,
                user_id,
                status: MembershipStatus::Active,
                email_notifications: true,
            })
            .await?
        }
    };

    for slug in role_slugs {
        if let Some(role) = Role::query()
            .filter(Role::organisation_id.is_null() & Role::slug.eq(*slug))
            .first()
            .await?
            && MembershipRole::query()
                .filter(MembershipRole::membership_id.eq(membership.id) & MembershipRole::role_id.eq(role.id))
                .first()
                .await?
                .is_none()
        {
            create!(MembershipRole {
                membership_id: membership.id,
                role_id: role.id,
            })
            .await?;
        }
    }

    Ok(membership)
}

pub async fn seed_e2e_fixtures(cfg: &E2eSeedConfig) -> laravel::Result<()> {
    roles_and_permissions().await?;

    // 1. Primary org (dev-org)
    let dev_org = match Organisation::query()
        .filter(Organisation::slug.eq("dev-org"))
        .first()
        .await?
    {
        Some(org) => org,
        None => {
            create!(Organisation {
                legal_name: "BlakPath Development Organisation",
                trading_name: Some("BlakPath Community Council".to_owned()),
                organisation_type: Some("Aboriginal Corporation (ORIC)".to_owned()),
                abn: Some("51824753556".to_owned()),
                slug: "dev-org",
                status: OrganisationStatus::Active,
                region: "ap-southeast-2",
                public_applications_open: true,
            })
            .await?
        }
    };
    ensure_organisation_defaults(dev_org.id, "Dev Admin").await?;

    // 2. Closed directory org
    if Organisation::query()
        .filter(Organisation::slug.eq("closed-org"))
        .first()
        .await?
        .is_none()
    {
        create!(Organisation {
            legal_name: "Closed Directory Organisation",
            slug: "closed-org",
            status: OrganisationStatus::Active,
            region: "ap-southeast-2",
            public_applications_open: false,
        })
        .await?;
    }

    // 3. Second council org (tenant isolation E2E)
    let org_b = match Organisation::query()
        .filter(Organisation::slug.eq("dev-org-b"))
        .first()
        .await?
    {
        Some(org) => org,
        None => {
            create!(Organisation {
                legal_name: "BlakPath Second Council",
                trading_name: Some("Second Community Council".to_owned()),
                abn: Some("91000000002".to_owned()),
                slug: "dev-org-b",
                status: OrganisationStatus::Active,
                region: "ap-southeast-2",
                public_applications_open: false,
            })
            .await?
        }
    };
    ensure_organisation_defaults(org_b.id, "Second Council Admin").await?;

    let full_staff_roles = &[
        "organisation-admin",
        "intake-officer",
        "case-officer",
        "genealogy-officer",
        "committee-chair",
        "records-officer",
    ];

    let admin = upsert_user("Dev Admin", &cfg.admin_email, &cfg.admin_password, true, false).await?;
    assign_membership_roles(dev_org.id, admin.id, full_staff_roles).await?;

    let _staff = upsert_user("Dev Staff Member", &cfg.staff_email, &cfg.staff_password, true, false).await?;

    let mfa_pending = upsert_user(
        "Dev Staff Pending MFA",
        &cfg.mfa_pending_email,
        &cfg.mfa_pending_password,
        false,
        false,
    )
    .await?;
    assign_membership_roles(dev_org.id, mfa_pending.id, &["intake-officer"]).await?;

    let applicant = upsert_user(
        "Dev Applicant",
        &cfg.applicant_email,
        &cfg.applicant_password,
        false,
        false,
    )
    .await?;
    assign_membership_roles(dev_org.id, applicant.id, &["applicant"]).await?;

    let case_officer = upsert_user(
        "E2E Case Officer",
        &cfg.case_officer_email,
        &cfg.case_officer_password,
        true,
        false,
    )
    .await?;
    assign_membership_roles(dev_org.id, case_officer.id, &["case-officer"]).await?;

    let unassigned = upsert_user(
        "E2E Unassigned Officer",
        &cfg.unassigned_email,
        &cfg.unassigned_password,
        true,
        false,
    )
    .await?;
    assign_membership_roles(dev_org.id, unassigned.id, &["case-officer"]).await?;

    let admin_b = upsert_user(
        "Second Council Admin",
        &cfg.admin_b_email,
        &cfg.admin_b_password,
        true,
        false,
    )
    .await?;
    assign_membership_roles(org_b.id, admin_b.id, full_staff_roles).await?;

    let _operator = upsert_user(
        "Platform Operator",
        &cfg.operator_email,
        &cfg.operator_password,
        true,
        true,
    )
    .await?;

    // Team & client isolation fixture in dev-org
    let team = match Team::query()
        .filter(Team::organisation_id.eq(dev_org.id) & Team::slug.eq("e2e-intake"))
        .first()
        .await?
    {
        Some(t) => t,
        None => {
            create!(Team {
                organisation_id: dev_org.id,
                slug: "e2e-intake",
                name: "E2E Intake",
                description: Some("Team-scoped case access fixture".to_owned()),
            })
            .await?
        }
    };

    if TeamMembership::query()
        .filter(TeamMembership::team_id.eq(team.id) & TeamMembership::user_id.eq(case_officer.id))
        .first()
        .await?
        .is_none()
    {
        create!(TeamMembership {
            organisation_id: dev_org.id,
            team_id: team.id,
            user_id: case_officer.id,
            role: "member",
        })
        .await?;
    }

    let client = match Client::query()
        .filter(Client::organisation_id.eq(dev_org.id) & Client::display_name.eq("E2E assigned client"))
        .first()
        .await?
    {
        Some(c) => c,
        None => {
            create!(Client {
                organisation_id: dev_org.id,
                display_name: "E2E assigned client",
                contact_email: Some("client@blakpath.test".to_owned()),
                assigned_team_id: Some(team.id),
            })
            .await?
        }
    };

    // Portal own case fixture
    let org_str = dev_org.id.to_string();
    if Application::query()
        .filter(Application::organisation_id.eq(dev_org.id) & Application::reference.eq("APP-OWN-CASE"))
        .first()
        .await?
        .is_none()
    {
        let own_app = create!(Application {
            organisation_id: dev_org.id,
            reference: "APP-OWN-CASE",
            reference_bidx: Some(blind_index(&org_str, "reference", "APP-OWN-CASE")),
            applicant_user_id: Some(applicant.id),
            applicant_name: seal_field("Dev Applicant")?,
            applicant_name_bidx: Some(blind_index(&org_str, "applicant_name", "Dev Applicant")),
            applicant_name_tokens: Some(blind_index_tokens(&org_str, "applicant_name_token", "Dev Applicant",)),
            status: ApplicationStatus::AwaitingEvidence,
            priority: ApplicationPriority::Normal,
            created_by_user_id: Some(applicant.id),
            submitted_at: Some(laravel::now()),
        })
        .await?;

        create!(ApplicationStatusHistory {
            organisation_id: dev_org.id,
            application_id: own_app.id,
            from_status: None::<ApplicationStatus>,
            to_status: ApplicationStatus::Draft,
            action: "create",
            actor_user_id: Some(applicant.id),
            created_at: laravel::now(),
        })
        .await?;

        create!(ApplicationStatusHistory {
            organisation_id: dev_org.id,
            application_id: own_app.id,
            from_status: Some(ApplicationStatus::Draft),
            to_status: ApplicationStatus::AwaitingEvidence,
            action: "request_evidence",
            actor_user_id: Some(admin.id),
            note: Some("Requested family connection statement".to_owned()),
            created_at: laravel::now(),
        })
        .await?;

        create!(ApplicationNote {
            organisation_id: dev_org.id,
            application_id: own_app.id,
            author_user_id: Some(admin.id),
            body: seal_field("Thank you for starting your application. Please upload supporting papers when ready.")?,
            visibility: "shared",
        })
        .await?;

        create!(ApplicationNote {
            organisation_id: dev_org.id,
            application_id: own_app.id,
            author_user_id: Some(admin.id),
            body: seal_field("Internal staff note: never shown on the applicant portal.")?,
            visibility: "staff",
        })
        .await?;

        create!(EvidenceRequest {
            organisation_id: dev_org.id,
            application_id: own_app.id,
            requested_by_user_id: Some(admin.id),
            description: "Please provide a letter of community recognition or family tree note.",
            status: "open",
        })
        .await?;

        create!(CorrespondenceItem {
            organisation_id: dev_org.id,
            application_id: own_app.id,
            kind: CorrespondenceKind::EvidenceRequest,
            channel: CorrespondenceChannel::Email,
            status: CorrespondenceStatus::Sent,
            subject_template: "Supporting information request for APP-OWN-CASE",
            body_template: "Please share your community recognition letter when convenient.",
            rendered_subject: Some("Supporting information request for APP-OWN-CASE".to_owned()),
            rendered_body: Some("Please share your community recognition letter when convenient.".to_owned(),),
            recipient_name: Some("Dev Applicant".to_owned()),
            recipient_email: Some(cfg.applicant_email.clone()),
            sent_by_user_id: Some(admin.id),
            sent_at: Some(laravel::now()),
            created_by_user_id: Some(admin.id),
        })
        .await?;
    }

    if Application::query()
        .filter(Application::organisation_id.eq(dev_org.id) & Application::reference.eq("APP-OTHER-CASE"))
        .first()
        .await?
        .is_none()
    {
        create!(Application {
            organisation_id: dev_org.id,
            reference: "APP-OTHER-CASE",
            reference_bidx: Some(blind_index(&org_str, "reference", "APP-OTHER-CASE")),
            applicant_user_id: Some(admin.id),
            applicant_name: seal_field("Someone Else")?,
            applicant_name_bidx: Some(blind_index(&org_str, "applicant_name", "Someone Else")),
            applicant_name_tokens: Some(blind_index_tokens(&org_str, "applicant_name_token", "Someone Else",)),
            status: ApplicationStatus::Submitted,
            priority: ApplicationPriority::Normal,
            created_by_user_id: Some(admin.id),
            submitted_at: Some(laravel::now()),
        })
        .await?;
    }

    if Application::query()
        .filter(Application::organisation_id.eq(dev_org.id) & Application::reference.eq("APP-E2E-TEAM"))
        .first()
        .await?
        .is_none()
    {
        create!(Application {
            organisation_id: dev_org.id,
            reference: "APP-E2E-TEAM",
            reference_bidx: Some(blind_index(&org_str, "reference", "APP-E2E-TEAM")),
            applicant_name: seal_field("E2E team-scoped applicant")?,
            applicant_name_bidx: Some(blind_index(&org_str, "applicant_name", "E2E team-scoped applicant",)),
            applicant_name_tokens: Some(blind_index_tokens(
                &org_str,
                "applicant_name_token",
                "E2E team-scoped applicant",
            )),
            status: ApplicationStatus::Draft,
            priority: ApplicationPriority::Normal,
            client_id: Some(client.id),
            created_by_user_id: Some(admin.id),
        })
        .await?;
    }

    // Second council isolated application
    let org_b_str = org_b.id.to_string();
    if Application::query()
        .filter(Application::organisation_id.eq(org_b.id) & Application::reference.eq("APP-E2E-B"))
        .first()
        .await?
        .is_none()
    {
        create!(Application {
            organisation_id: org_b.id,
            reference: "APP-E2E-B",
            reference_bidx: Some(blind_index(&org_b_str, "reference", "APP-E2E-B")),
            applicant_name: seal_field("E2E second council applicant")?,
            applicant_name_bidx: Some(blind_index(
                &org_b_str,
                "applicant_name",
                "E2E second council applicant",
            )),
            applicant_name_tokens: Some(blind_index_tokens(
                &org_b_str,
                "applicant_name_token",
                "E2E second council applicant",
            )),
            status: ApplicationStatus::Draft,
            priority: ApplicationPriority::Normal,
            created_by_user_id: Some(admin_b.id),
        })
        .await?;
    }

    Ok(())
}
