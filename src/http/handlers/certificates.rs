use laravel::http::{HeaderValue, Request, StatusCode};
use laravel::inertia::{self, Page, props};
use laravel::model::{create, update};
use laravel::prelude::*;
use laravel::storage;
use laravel::str::Uuid;
use laravel::validation::ValidRequest;
use serde_json::json;

use crate::enums::{AuditResult, CertificateStatus, DecisionOutcome, DecisionStatus};
use crate::http::handlers::applications::emit_org_webhook;
use crate::models::{Application, Certificate, CertificateTemplate, Decision, SigningKey, User};
use crate::seeders::DEFAULT_CERTIFICATE_WORDING;
use crate::support::audit::{AuditInput, record_audit};
use crate::support::crypto::{
    holder_binding_hash, random_token_hex, random_verification_code, sha256_hex, sign_certificate_payload, unseal_field,
};
use crate::support::pdf::{CertificatePdfData, render_certificate_pdf};
use crate::support::tenancy::{abort_status, resolve_tenant};

#[laravel::input]
#[validate(authenticated)]
pub struct GenerateCertificateInput {
    #[validate(required)]
    pub application_id: String,
    #[validate(required)]
    pub decision_id: String,
}

pub async fn generate(
    Authenticated(user): Authenticated<User>,
    input: ValidRequest<GenerateCertificateInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("certificate:generate") {
        return Err(abort_status(
            StatusCode::FORBIDDEN,
            "Not authorised to generate certificates.",
        ));
    }

    let app_id = form
        .application_id
        .parse::<Uuid>()
        .map_err(|_| abort_status(StatusCode::BAD_REQUEST, "Invalid application ID."))?;
    let decision_id = form
        .decision_id
        .parse::<Uuid>()
        .map_err(|_| abort_status(StatusCode::BAD_REQUEST, "Invalid decision ID."))?;

    let Some(app_row) = Application::query()
        .filter(Application::id.eq(app_id) & Application::organisation_id.eq(ctx.organisation.id))
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Application not found."));
    };

    let Some(decision) = Decision::query()
        .filter(
            Decision::id.eq(decision_id)
                & Decision::organisation_id.eq(ctx.organisation.id)
                & Decision::application_id.eq(app_row.id)
                & Decision::status.eq(DecisionStatus::Finalised)
                & Decision::final_outcome.eq(Some(DecisionOutcome::Confirmed)),
        )
        .first()
        .await?
    else {
        return Ok(Redirect::back().with(
            "error",
            "A finalised confirmed human decision is required before generating a certificate.",
        ));
    };

    let template = CertificateTemplate::query()
        .filter(CertificateTemplate::organisation_id.eq(ctx.organisation.id))
        .order_by(CertificateTemplate::template_version.desc())
        .first()
        .await?;

    let cert_ref = format!("COA-{}", random_token_hex(4).to_uppercase());
    let code = random_verification_code();

    let cert = create!(Certificate {
        organisation_id: ctx.organisation.id,
        application_id: app_row.id,
        decision_id: decision.id,
        template_id: template.map(|t| t.id),
        reference: cert_ref.clone(),
        status: CertificateStatus::Draft,
        payload_version: "2",
        verification_code: code,
    })
    .await?;

    record_audit(AuditInput {
        organisation_id: Some(ctx.organisation.id),
        actor_user_id: Some(user.id),
        acting_role: ctx.primary_role(),
        action: "certificate.draft_generated",
        resource_type: "certificate",
        resource_id: Some(cert.id.to_string()),
        result: AuditResult::Success,
        reason: None,
        before_meta: None,
        after_meta: Some(json!({ "status": "draft" })),
    })
    .await?;

    Ok(Redirect::to(format!("/applications/{}", app_row.id))
        .with("status", format!("Draft certificate {} created.", cert.reference)))
}

pub async fn sign(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    request: Request,
) -> laravel::Result<Redirect> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("certificate:sign") {
        return Err(abort_status(
            StatusCode::FORBIDDEN,
            "Not authorised to sign certificates.",
        ));
    }

    let Some(mut cert) = Certificate::query()
        .filter(
            Certificate::id.eq(id)
                & Certificate::organisation_id.eq(ctx.organisation.id)
                & Certificate::deleted_at.is_null(),
        )
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Certificate not found."));
    };

    if cert.status != CertificateStatus::Draft {
        return Ok(Redirect::back().with("error", "Only draft certificates can be signed."));
    }

    let Some(app_row) = Application::query()
        .filter(Application::id.eq(cert.application_id) & Application::organisation_id.eq(ctx.organisation.id))
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Application not found."));
    };

    let template = if let Some(tid) = cert.template_id {
        CertificateTemplate::query()
            .filter(CertificateTemplate::id.eq(tid))
            .first()
            .await?
    } else {
        CertificateTemplate::query()
            .filter(CertificateTemplate::organisation_id.eq(ctx.organisation.id))
            .order_by(CertificateTemplate::template_version.desc())
            .first()
            .await?
    };

    let wording = template
        .as_ref()
        .map(|t| t.wording.as_str())
        .unwrap_or(DEFAULT_CERTIFICATE_WORDING);
    let signatory_name = template
        .as_ref()
        .map(|t| t.signatory_name.as_str())
        .unwrap_or(&user.name);
    let signatory_role = template
        .as_ref()
        .map(|t| t.signatory_role.as_str())
        .unwrap_or("Authorised Signatory");

    let applicant_name = unseal_field(&app_row.applicant_name);
    let signed_at = crate::support::crypto::now_ts();
    let app_url = laravel::config().app.url.trim_end_matches('/').to_owned();
    let verify_url = format!("{app_url}/verify/{}", cert.verification_code);

    let pdf_bytes = render_certificate_pdf(&CertificatePdfData {
        organisation_name: &ctx.organisation.legal_name,
        abn: ctx.organisation.abn.as_deref(),
        reference: &cert.reference,
        applicant_name: &applicant_name,
        wording,
        signatory_name,
        signatory_role,
        signed_on: &signed_at.strftime("%Y-%m-%d").to_string(),
        verification_code: &cert.verification_code,
        verify_url: &verify_url,
    });

    let pdf_sha256 = sha256_hex(&pdf_bytes);
    let pdf_key = format!("certificates/{}/{}.pdf", ctx.organisation.id, cert.id);
    storage::put(&pdf_key, pdf_bytes).await?;

    let salt = random_token_hex(16);
    let holder_name_hash = holder_binding_hash(&salt, &applicant_name);

    let canonical = json!({
        "v": 2,
        "certificateId": cert.id.to_string(),
        "organisationId": cert.organisation_id.to_string(),
        "reference": cert.reference,
        "applicationId": cert.application_id.to_string(),
        "decisionId": cert.decision_id.to_string(),
        "outcome": "confirmed",
        "verificationCode": cert.verification_code,
        "signedAt": signed_at.as_second(),
        "holderNameHash": holder_name_hash,
        "pdfSha256": pdf_sha256,
    })
    .to_string();

    let (payload_hash, signature, key_id) = sign_certificate_payload(&canonical);

    if SigningKey::query()
        .filter(SigningKey::key_id.eq(&key_id))
        .first()
        .await?
        .is_none()
    {
        let fp = sha256_hex(key_id.as_bytes());
        let _ = create!(SigningKey {
            key_id: key_id.clone(),
            key_spec: "HMAC_SHA_256_SEAL_V2",
            public_key_spki: key_id.clone(),
            fingerprint_sha256: fp,
            first_used_at: signed_at,
        })
        .await;
    }

    update!(cert {
        status: CertificateStatus::Signed,
        pdf_object_key: Some(pdf_key),
        sha256: Some(pdf_sha256),
        holder_binding_salt: Some(salt),
        holder_name_hash: Some(holder_name_hash),
        payload_hash: Some(payload_hash),
        signature: Some(signature),
        signing_algorithm: Some("HMAC_SHA_256_SEAL_V2".to_owned()),
        signing_key_id: Some(key_id),
        signed_by_user_id: Some(user.id),
        signed_at: Some(signed_at),
    })
    .await?;

    record_audit(AuditInput {
        organisation_id: Some(ctx.organisation.id),
        actor_user_id: Some(user.id),
        acting_role: ctx.primary_role(),
        action: "certificate.signed",
        resource_type: "certificate",
        resource_id: Some(cert.id.to_string()),
        result: AuditResult::Success,
        reason: None,
        before_meta: Some(json!({ "status": "draft" })),
        after_meta: Some(json!({ "status": "signed" })),
    })
    .await?;

    emit_org_webhook(
        ctx.organisation.id,
        "certificate.signed",
        json!({
            "event": "certificate.signed",
            "certificateId": cert.id.to_string(),
            "reference": cert.reference,
            "verificationCode": cert.verification_code,
        }),
    )
    .await?;

    Ok(Redirect::to(format!("/applications/{}", cert.application_id)).with(
        "status",
        format!("Certificate {} cryptographically sealed.", cert.reference),
    ))
}

pub async fn download(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    request: Request,
) -> laravel::Result<Response> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    let Some(cert) = Certificate::query()
        .filter(
            Certificate::id.eq(id)
                & Certificate::organisation_id.eq(ctx.organisation.id)
                & Certificate::deleted_at.is_null(),
        )
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Certificate not found."));
    };
    let Some(pdf_key) = cert.pdf_object_key.as_deref() else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Certificate PDF not yet sealed."));
    };
    let bytes = storage::get(pdf_key).await?;
    let mut resp = bytes.into_response();
    resp.headers_mut()
        .insert("Content-Type", HeaderValue::from_static("application/pdf"));
    resp.headers_mut().insert(
        "Content-Disposition",
        HeaderValue::from_str(&format!("attachment; filename=\"{}.pdf\"", cert.reference))
            .unwrap_or_else(|_| HeaderValue::from_static("attachment")),
    );
    Ok(resp)
}

#[laravel::input]
#[validate(authenticated)]
pub struct RevokeCertificateInput {
    #[validate(required, max_length(500))]
    pub reason: String,
}

pub async fn revoke(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    input: ValidRequest<RevokeCertificateInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("certificate:revoke") {
        return Err(abort_status(
            StatusCode::FORBIDDEN,
            "Not authorised to revoke certificates.",
        ));
    }
    let Some(mut cert) = Certificate::query()
        .filter(Certificate::id.eq(id) & Certificate::organisation_id.eq(ctx.organisation.id))
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Certificate not found."));
    };

    update!(cert {
        status: CertificateStatus::Revoked,
        revoked_by_user_id: Some(user.id),
        revoked_at: Some(laravel::now()),
        revoked_reason: Some(form.reason),
    })
    .await?;

    record_audit(AuditInput {
        organisation_id: Some(ctx.organisation.id),
        actor_user_id: Some(user.id),
        acting_role: ctx.primary_role(),
        action: "certificate.revoked",
        resource_type: "certificate",
        resource_id: Some(cert.id.to_string()),
        result: AuditResult::Success,
        reason: Some("certificate.revoked"),
        before_meta: None,
        after_meta: Some(json!({ "status": "revoked" })),
    })
    .await?;

    emit_org_webhook(
        ctx.organisation.id,
        "certificate.revoked",
        json!({
            "event": "certificate.revoked",
            "certificateId": cert.id.to_string(),
            "reference": cert.reference,
        }),
    )
    .await?;

    Ok(Redirect::back().with("status", "Certificate revoked."))
}

pub async fn template_show(Authenticated(user): Authenticated<User>, request: Request) -> laravel::Result<Page> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("tenant:configure") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }

    let templates = CertificateTemplate::query()
        .filter(CertificateTemplate::organisation_id.eq(ctx.organisation.id))
        .order_by(CertificateTemplate::template_version.desc())
        .get()
        .await?;

    Ok(inertia::render(
        "staff/SettingsCertificate",
        props! {
            templates => templates.into_iter().map(|t| json!({
                "id": t.id.to_string(),
                "version": t.template_version,
                "wording": t.wording,
                "signatoryName": t.signatory_name,
                "signatoryRole": t.signatory_role,
                "createdAt": t.created_at.map(|ts| ts.to_string()),
            })).collect::<Vec<_>>(),
        },
    ))
}

#[laravel::input]
#[validate(authenticated)]
pub struct SaveTemplateInput {
    #[validate(required, max_length(4000))]
    pub wording: String,
    #[validate(required, max_length(200))]
    pub signatory_name: String,
    #[validate(required, max_length(200))]
    pub signatory_role: String,
}

pub async fn template_store(
    Authenticated(user): Authenticated<User>,
    input: ValidRequest<SaveTemplateInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("tenant:configure") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }

    let latest_ver = CertificateTemplate::query()
        .filter(CertificateTemplate::organisation_id.eq(ctx.organisation.id))
        .order_by(CertificateTemplate::template_version.desc())
        .first()
        .await?
        .map(|t| t.template_version)
        .unwrap_or(0);

    create!(CertificateTemplate {
        organisation_id: ctx.organisation.id,
        template_version: latest_ver + 1,
        wording: form.wording.clone(),
        signatory_name: form.signatory_name,
        signatory_role: form.signatory_role,
        content_hash: sha256_hex(form.wording.as_bytes()),
        created_by_user_id: Some(user.id),
    })
    .await?;

    Ok(
        Redirect::to("/settings/certificate")
            .with("status", format!("Certificate template v{} saved.", latest_ver + 1)),
    )
}
