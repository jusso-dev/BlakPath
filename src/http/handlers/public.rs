use laravel::auth::Auth;
use laravel::http::{Json, StatusCode};
use laravel::inertia::{self, Page, props};
use laravel::model::create;
use laravel::prelude::*;
use serde_json::json;

use crate::enums::{
    ApplicationPriority, ApplicationStatus, AuditResult, CertificateStatus, MembershipStatus, OrganisationStatus,
};
use crate::models::{
    Application, ApplicationStatusHistory, Certificate, Membership, MembershipRole, Organisation, Role, User,
};
use crate::support::audit::{AuditInput, record_audit};
use crate::support::crypto::{
    blind_index, blind_index_tokens, constant_time_eq, holder_binding_hash, random_token_hex, seal_field,
    verify_certificate_payload,
};
use crate::support::tenancy::set_active_organisation_in_session;

pub async fn landing() -> Page {
    inertia::render("public/Landing", ())
}

pub async fn accessibility() -> Page {
    inertia::render("public/Accessibility", ())
}

pub async fn privacy() -> Page {
    inertia::render("public/Privacy", ())
}

pub async fn key_custody() -> Page {
    inertia::render("public/KeyCustody", ())
}

pub async fn support() -> Page {
    inertia::render("public/Support", ())
}

pub async fn organisations() -> laravel::Result<Page> {
    let mut orgs = Organisation::query()
        .filter(Organisation::status.eq(OrganisationStatus::Active) & Organisation::public_applications_open.eq(true))
        .get()
        .await?;
    orgs.sort_by_key(|a| a.legal_name.to_lowercase());

    let list: Vec<serde_json::Value> = orgs
        .into_iter()
        .map(|o| {
            json!({
                "id": o.id.to_string(),
                "legalName": o.legal_name,
                "displayName": o.display_name(),
                "slug": o.slug,
                "organisationType": o.organisation_type,
                "abn": o.abn,
            })
        })
        .collect();

    Ok(inertia::render(
        "public/Organisations",
        props! { organisations => list },
    ))
}

pub async fn apply_show(auth: Auth<User>, Params(slug): Params<String>) -> laravel::Result<Page> {
    let user = auth.user().await?;
    let org = Organisation::query()
        .filter(
            Organisation::slug.eq(&slug)
                & Organisation::status.eq(OrganisationStatus::Active)
                & Organisation::public_applications_open.eq(true),
        )
        .first()
        .await?;

    let org_payload = org.map(|o| {
        json!({
            "id": o.id.to_string(),
            "legalName": o.legal_name,
            "displayName": o.display_name(),
            "slug": o.slug,
            "abn": o.abn,
        })
    });

    Ok(inertia::render(
        "public/Apply",
        props! {
            slug,
            organisation => org_payload,
            signedIn => user.is_some(),
        },
    ))
}

#[laravel::input]
#[validate(authenticated)]
pub struct StartPublicApplication {
    #[validate(required, max_length(200))]
    pub applicant_name: String,
    pub community_connection: Option<String>,
    pub contact_phone: Option<String>,
}

pub async fn apply_store(
    Authenticated(user): Authenticated<User>,
    Params(slug): Params<String>,
    input: laravel::validation::ValidRequest<StartPublicApplication>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(org) = Organisation::query()
        .filter(
            Organisation::slug.eq(&slug)
                & Organisation::status.eq(OrganisationStatus::Active)
                & Organisation::public_applications_open.eq(true),
        )
        .first()
        .await?
    else {
        return Ok(Redirect::to(format!("/organisations/{slug}/apply"))
            .with("error", "Applications are not open for this organisation."));
    };

    // Ensure the user has an applicant membership in this organisation.
    let membership = match Membership::query()
        .filter(Membership::organisation_id.eq(org.id) & Membership::user_id.eq(user.id))
        .first()
        .await?
    {
        Some(m) => m,
        None => {
            let m = create!(Membership {
                organisation_id: org.id,
                user_id: user.id,
                status: MembershipStatus::Active,
                email_notifications: true,
            })
            .await?;
            if let Some(role) = Role::query()
                .filter(Role::organisation_id.is_null() & Role::slug.eq("applicant"))
                .first()
                .await?
            {
                let _ = create!(MembershipRole {
                    membership_id: m.id,
                    role_id: role.id,
                })
                .await;
            }
            m
        }
    };
    let _ = membership;

    let org_str = org.id.to_string();
    let reference = format!("APP-{}", random_token_hex(4).to_uppercase());
    let intake = json!({
        "communityConnection": form.community_connection.unwrap_or_default(),
        "contactPhone": form.contact_phone.unwrap_or_default(),
    });

    let app_row = create!(Application {
        organisation_id: org.id,
        reference: reference.clone(),
        reference_bidx: Some(blind_index(&org_str, "reference", &reference)),
        applicant_user_id: Some(user.id),
        applicant_name: seal_field(&form.applicant_name)?,
        applicant_name_bidx: Some(blind_index(&org_str, "applicant_name", &form.applicant_name)),
        applicant_name_tokens: Some(blind_index_tokens(
            &org_str,
            "applicant_name_token",
            &form.applicant_name,
        )),
        status: ApplicationStatus::Submitted,
        priority: ApplicationPriority::Normal,
        created_by_user_id: Some(user.id),
        intake: Some(intake),
        submitted_at: Some(laravel::now()),
    })
    .await?;

    create!(ApplicationStatusHistory {
        organisation_id: org.id,
        application_id: app_row.id,
        from_status: None::<ApplicationStatus>,
        to_status: ApplicationStatus::Submitted,
        action: "public_submit",
        actor_user_id: Some(user.id),
        created_at: laravel::now(),
    })
    .await?;

    record_audit(AuditInput {
        organisation_id: Some(org.id),
        actor_user_id: Some(user.id),
        acting_role: Some("applicant"),
        action: "application.public_submitted",
        resource_type: "application",
        resource_id: Some(app_row.id.to_string()),
        result: AuditResult::Success,
        reason: None,
        before_meta: None,
        after_meta: Some(json!({ "status": "submitted" })),
    })
    .await?;

    set_active_organisation_in_session(&request, org.id);
    Ok(Redirect::to(format!("/portal/{}", app_row.id)).with("status", "Your application has been submitted."))
}

pub async fn verify_index() -> Page {
    inertia::render("public/Verify", ())
}

pub async fn verify_show(Params(code): Params<String>) -> laravel::Result<Page> {
    let trimmed = code.trim().to_uppercase();
    let cert = Certificate::query()
        .filter(Certificate::verification_code.eq(&trimmed) & Certificate::deleted_at.is_null())
        .first()
        .await?;

    let result = match cert {
        None => json!({
            "state": "not_found",
            "code": trimmed,
        }),
        Some(c) => {
            let org = Organisation::query()
                .filter(Organisation::id.eq(c.organisation_id))
                .first()
                .await?;
            let org_name = org
                .as_ref()
                .map(|o| o.legal_name.clone())
                .unwrap_or_else(|| "Community Organisation".to_owned());

            let seal_valid = if let (Some(sig), Some(signed_at)) = (&c.signature, c.signed_at) {
                let canonical = json!({
                    "v": 2,
                    "certificateId": c.id.to_string(),
                    "organisationId": c.organisation_id.to_string(),
                    "reference": c.reference,
                    "applicationId": c.application_id.to_string(),
                    "decisionId": c.decision_id.to_string(),
                    "outcome": "confirmed",
                    "verificationCode": c.verification_code,
                    "signedAt": signed_at.to_string(),
                    "holderNameHash": c.holder_name_hash,
                    "pdfSha256": c.sha256,
                })
                .to_string();
                verify_certificate_payload(&canonical, sig)
            } else {
                false
            };

            let state = match c.status {
                CertificateStatus::Signed if seal_valid => "valid",
                CertificateStatus::Revoked if c.superseded_by_certificate_id.is_some() => "superseded",
                CertificateStatus::Revoked => "revoked",
                _ => "not_valid",
            };

            json!({
                "state": state,
                "code": c.verification_code,
                "reference": c.reference,
                "organisationName": org_name,
                "status": format!("{:?}", c.status).to_lowercase(),
                "signedAt": c.signed_at.map(|t| t.to_string()),
                "revokedAt": c.revoked_at.map(|t| t.to_string()),
                "sealValid": seal_valid,
                "signingKeyId": c.signing_key_id,
                "hasHolderBinding": c.holder_name_hash.is_some(),
            })
        }
    };

    Ok(inertia::render(
        "public/VerifyResult",
        props! { verification => result },
    ))
}

#[laravel::input]
#[validate(anyone)]
pub struct HolderCheckInput {
    #[validate(required, max_length(200))]
    pub holder_name: String,
}

pub async fn verify_holder_check(
    Params(code): Params<String>,
    Valid(input): Valid<HolderCheckInput>,
) -> laravel::Result<(StatusCode, Json<serde_json::Value>)> {
    let trimmed = code.trim().to_uppercase();
    let Some(cert) = Certificate::query()
        .filter(Certificate::verification_code.eq(&trimmed) & Certificate::deleted_at.is_null())
        .first()
        .await?
    else {
        return Ok((StatusCode::NOT_FOUND, Json(json!({ "result": "not_found" }))));
    };

    let (Some(salt), Some(expected_hash)) = (cert.holder_binding_salt.as_deref(), cert.holder_name_hash.as_deref())
    else {
        return Ok((StatusCode::OK, Json(json!({ "result": "unbound" }))));
    };

    let candidate = holder_binding_hash(salt, &input.holder_name);
    let matched = constant_time_eq(candidate.as_bytes(), expected_hash.as_bytes());
    Ok((
        StatusCode::OK,
        Json(json!({ "result": if matched { "match" } else { "no_match" } })),
    ))
}
