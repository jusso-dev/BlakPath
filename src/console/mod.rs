use laravel::console::{Console, command};
use laravel::model::create;
use laravel::schedule::{self, Schedule};

use crate::enums::OrganisationStatus;
use crate::jobs::{CheckKeyHealthJob, CheckRemindersJob, RunRetentionSweepJob, VerifyAuditChainJob};
use crate::models::Organisation;
use crate::seeders::{E2eSeedConfig, ensure_organisation_defaults, seed_e2e_fixtures};
use crate::support::audit::verify_audit_chain;

#[schedule::tasks]
fn schedule(schedule: &mut Schedule) {
    schedule
        .job(VerifyAuditChainJob { organisation_id: None })
        .daily_at("02:00");
    schedule
        .job(RunRetentionSweepJob { organisation_id: None })
        .daily_at("03:00");
    schedule.job(CheckRemindersJob).every_fifteen_minutes();
    schedule.job(CheckKeyHealthJob).every_five_minutes();
}

/// Seed E2E test organisations, accounts, and fixtures using environment passwords.
#[command("blakpath:seed-e2e")]
pub async fn seed_e2e(#[arg(long)] force: bool, console: &mut Console) -> laravel::Result<u8> {
    let env_name = std::env::var("APP_ENV").unwrap_or_else(|_| "local".into());
    let allow_seed = std::env::var("BLAKPATH_ALLOW_DEV_SEED")
        .is_ok_and(|v| matches!(v.to_lowercase().as_str(), "1" | "true" | "yes"));

    if env_name == "production" && !force && !allow_seed {
        console.error("Refusing to seed E2E fixtures in production without --force.");
        return Ok(1);
    }

    let defaults = E2eSeedConfig::default();
    let cfg = E2eSeedConfig {
        admin_email: std::env::var("BLAKPATH_E2E_ADMIN_EMAIL").unwrap_or(defaults.admin_email),
        admin_password: std::env::var("BLAKPATH_E2E_ADMIN_PASSWORD").unwrap_or(defaults.admin_password),
        staff_email: std::env::var("BLAKPATH_E2E_STAFF_EMAIL").unwrap_or(defaults.staff_email),
        staff_password: std::env::var("BLAKPATH_E2E_STAFF_PASSWORD").unwrap_or(defaults.staff_password),
        case_officer_email: std::env::var("BLAKPATH_E2E_CASE_OFFICER_EMAIL").unwrap_or(defaults.case_officer_email),
        case_officer_password: std::env::var("BLAKPATH_E2E_CASE_OFFICER_PASSWORD")
            .unwrap_or(defaults.case_officer_password),
        unassigned_email: std::env::var("BLAKPATH_E2E_UNASSIGNED_EMAIL").unwrap_or(defaults.unassigned_email),
        unassigned_password: std::env::var("BLAKPATH_E2E_UNASSIGNED_PASSWORD").unwrap_or(defaults.unassigned_password),
        mfa_pending_email: std::env::var("BLAKPATH_E2E_MFA_PENDING_EMAIL").unwrap_or(defaults.mfa_pending_email),
        mfa_pending_password: std::env::var("BLAKPATH_E2E_MFA_PENDING_PASSWORD")
            .unwrap_or(defaults.mfa_pending_password),
        applicant_email: std::env::var("BLAKPATH_E2E_APPLICANT_EMAIL").unwrap_or(defaults.applicant_email),
        applicant_password: std::env::var("BLAKPATH_E2E_APPLICANT_PASSWORD").unwrap_or(defaults.applicant_password),
        admin_b_email: std::env::var("BLAKPATH_E2E_ADMIN_B_EMAIL").unwrap_or(defaults.admin_b_email),
        admin_b_password: std::env::var("BLAKPATH_E2E_ADMIN_B_PASSWORD").unwrap_or(defaults.admin_b_password),
        operator_email: std::env::var("BLAKPATH_E2E_OPERATOR_EMAIL").unwrap_or(defaults.operator_email),
        operator_password: std::env::var("BLAKPATH_E2E_OPERATOR_PASSWORD").unwrap_or(defaults.operator_password),
    };

    seed_e2e_fixtures(&cfg).await?;
    console.success("BlakPath E2E organisations, roles, permissions, and accounts seeded.");
    Ok(0)
}

/// Provision a new community organisation with default settings, key custody, and templates.
#[command("blakpath:provision-org")]
pub async fn provision_org(
    slug: String,
    legal_name: String,
    #[arg(long)] abn: Option<String>,
    #[arg(long)] open_public: bool,
    console: &mut Console,
) -> laravel::Result<()> {
    let org = create!(Organisation {
        legal_name: legal_name.clone(),
        slug: slug.clone(),
        abn,
        status: OrganisationStatus::Active,
        region: "ap-southeast-2",
        public_applications_open: open_public,
    })
    .await?;

    ensure_organisation_defaults(org.id, "Chairperson").await?;
    console.success(format!("Provisioned organisation {} ({})", org.legal_name, org.id));
    Ok(())
}

/// Verify all tenant and platform hash-chained audit logs.
#[command("blakpath:verify-audit")]
pub async fn verify_audit(console: &mut Console) -> laravel::Result<u8> {
    let platform = verify_audit_chain(None, true).await?;
    if !platform.valid {
        console.error("Platform audit chain integrity failure detected.");
        return Ok(1);
    }

    let orgs = Organisation::all().await?;
    for org in orgs {
        let res = verify_audit_chain(Some(org.id), true).await?;
        if !res.valid {
            console.error(format!("Audit chain integrity failure in organisation {}", org.slug));
            return Ok(1);
        }
    }

    console.success("All audit chains verified intact.");
    Ok(0)
}
