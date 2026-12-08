use laravel::http::{HeaderValue, Request, StatusCode};
use laravel::inertia::{self, Page, props};
use laravel::model::{create, update};
use laravel::prelude::*;
use laravel::storage;
use laravel::str::Uuid;
use laravel::validation::ValidRequest;
use serde_json::json;

use crate::enums::{CorrespondenceChannel, CorrespondenceKind, CorrespondenceStatus};
use crate::models::{Application, Certificate, CorrespondenceItem, CorrespondenceTemplate, Organisation, User};
use crate::support::crypto::{random_token_hex, sha256_hex, unseal_field};
use crate::support::pdf::render_letter_pdf;
use crate::support::tenancy::{abort_status, resolve_tenant};

pub async fn templates_index(Authenticated(user): Authenticated<User>, request: Request) -> laravel::Result<Page> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("correspondence:manage-templates") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }
    let templates = CorrespondenceTemplate::query()
        .filter(CorrespondenceTemplate::organisation_id.eq(ctx.organisation.id))
        .order_by(CorrespondenceTemplate::name.asc())
        .get()
        .await?;

    Ok(inertia::render(
        "staff/SettingsCorrespondence",
        props! {
            templates => templates.into_iter().map(|t| json!({
                "id": t.id.to_string(),
                "name": t.name,
                "kind": format!("{:?}", t.kind).to_lowercase(),
                "subjectTemplate": t.subject_template,
                "bodyTemplate": t.body_template,
                "active": t.active,
            })).collect::<Vec<_>>(),
        },
    ))
}

#[laravel::input]
#[validate(authenticated)]
pub struct SaveCorrTemplateInput {
    #[validate(required, max_length(160))]
    pub name: String,
    #[validate(required)]
    pub kind: String,
    #[validate(required, max_length(240))]
    pub subject_template: String,
    #[validate(required, max_length(8000))]
    pub body_template: String,
}

pub async fn templates_store(
    Authenticated(user): Authenticated<User>,
    input: ValidRequest<SaveCorrTemplateInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("correspondence:manage-templates") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }

    create!(CorrespondenceTemplate {
        organisation_id: ctx.organisation.id,
        name: form.name,
        kind: parse_kind(&form.kind),
        subject_template: form.subject_template,
        body_template: form.body_template,
        active: true,
        created_by_user_id: Some(user.id),
    })
    .await?;

    Ok(Redirect::to("/settings/correspondence").with("status", "Letter template saved."))
}

#[laravel::input]
#[validate(authenticated)]
pub struct CreateCorrespondenceInput {
    #[validate(required)]
    pub kind: String,
    pub channel: Option<String>,
    #[validate(required, max_length(240))]
    pub subject: String,
    #[validate(required, max_length(8000))]
    pub body: String,
    pub recipient_email: Option<String>,
    pub certificate_id: Option<String>,
}

pub async fn store_item(
    Authenticated(user): Authenticated<User>,
    Params(app_id): Params<Uuid>,
    input: ValidRequest<CreateCorrespondenceInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("correspondence:send") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }
    let Some(app_row) = Application::query()
        .filter(Application::id.eq(app_id) & Application::organisation_id.eq(ctx.organisation.id))
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Application not found."));
    };

    let channel = if form.channel.as_deref() == Some("letter") {
        CorrespondenceChannel::Letter
    } else {
        CorrespondenceChannel::Email
    };
    let cert_id = form
        .certificate_id
        .as_deref()
        .filter(|s| !s.is_empty())
        .and_then(|s| s.parse::<Uuid>().ok());

    let applicant_name = unseal_field(&app_row.applicant_name);
    let rendered_subject = render_vars(
        &form.subject,
        &app_row.reference,
        &applicant_name,
        &ctx.organisation.legal_name,
    );
    let rendered_body = render_vars(
        &form.body,
        &app_row.reference,
        &applicant_name,
        &ctx.organisation.legal_name,
    );

    create!(CorrespondenceItem {
        organisation_id: ctx.organisation.id,
        application_id: app_row.id,
        kind: parse_kind(&form.kind),
        channel,
        status: CorrespondenceStatus::Draft,
        subject_template: form.subject,
        body_template: form.body,
        rendered_subject: Some(rendered_subject),
        rendered_body: Some(rendered_body),
        recipient_name: Some(applicant_name),
        recipient_email: form.recipient_email,
        certificate_id: cert_id,
        created_by_user_id: Some(user.id),
    })
    .await?;

    Ok(Redirect::to(format!("/applications/{app_id}")).with("status", "Correspondence draft created."))
}

pub async fn send_item(
    Authenticated(user): Authenticated<User>,
    Params((app_id, item_id)): Params<(Uuid, Uuid)>,
    request: Request,
) -> laravel::Result<Redirect> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("correspondence:send") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }
    let Some(mut item) = CorrespondenceItem::query()
        .filter(
            CorrespondenceItem::id.eq(item_id)
                & CorrespondenceItem::application_id.eq(app_id)
                & CorrespondenceItem::organisation_id.eq(ctx.organisation.id),
        )
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Correspondence item not found."));
    };

    let raw_token = random_token_hex(20);
    let token_hash = sha256_hex(raw_token.as_bytes());
    let app_url = laravel::config().app.url.trim_end_matches('/').to_owned();

    update!(item {
        status: CorrespondenceStatus::Sent,
        portal_token_hash: Some(token_hash),
        sent_by_user_id: Some(user.id),
        sent_at: Some(laravel::now()),
    })
    .await?;

    Ok(Redirect::to(format!("/applications/{app_id}")).with(
        "status",
        format!("Correspondence marked sent. Public viewing link: {app_url}/c/{raw_token}"),
    ))
}

pub async fn letter_pdf(
    Authenticated(user): Authenticated<User>,
    Params(item_id): Params<Uuid>,
    request: Request,
) -> laravel::Result<Response> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    let Some(item) = CorrespondenceItem::query()
        .filter(CorrespondenceItem::id.eq(item_id) & CorrespondenceItem::organisation_id.eq(ctx.organisation.id))
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Correspondence item not found."));
    };

    let subject = item.rendered_subject.as_deref().unwrap_or(&item.subject_template);
    let body = item.rendered_body.as_deref().unwrap_or(&item.body_template);
    let date_str = item
        .sent_at
        .unwrap_or_else(crate::support::crypto::now_ts)
        .strftime("%Y-%m-%d")
        .to_string();

    let pdf = render_letter_pdf(&ctx.organisation.legal_name, subject, body, &date_str);
    let mut resp = pdf.into_response();
    resp.headers_mut()
        .insert("Content-Type", HeaderValue::from_static("application/pdf"));
    Ok(resp)
}

pub async fn public_correspondence_show(Params(token): Params<String>) -> laravel::Result<Page> {
    let token_hash = sha256_hex(token.trim().as_bytes());
    let item = CorrespondenceItem::query()
        .filter(CorrespondenceItem::portal_token_hash.eq(Some(token_hash)))
        .first()
        .await?;

    let payload = if let Some(c) = item {
        let org = Organisation::query()
            .filter(Organisation::id.eq(c.organisation_id))
            .first()
            .await?;
        Some(json!({
            "organisationName": org.map(|o| o.legal_name).unwrap_or_else(|| "Community Organisation".into()),
            "subject": c.rendered_subject.unwrap_or(c.subject_template),
            "body": c.rendered_body.unwrap_or(c.body_template),
            "sentAt": c.sent_at.map(|t| t.to_string()),
            "hasCertificate": c.certificate_id.is_some(),
        }))
    } else {
        None
    };

    Ok(inertia::render(
        "public/PublicCorrespondence",
        props! {
            token,
            letter => payload,
        },
    ))
}

pub async fn public_correspondence_certificate(Params(token): Params<String>) -> laravel::Result<Response> {
    let token_hash = sha256_hex(token.trim().as_bytes());
    let Some(item) = CorrespondenceItem::query()
        .filter(CorrespondenceItem::portal_token_hash.eq(Some(token_hash)))
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Letter not found."));
    };
    let Some(cert_id) = item.certificate_id else {
        return Err(abort_status(StatusCode::NOT_FOUND, "No certificate attached."));
    };
    let Some(cert) = Certificate::query()
        .filter(Certificate::id.eq(cert_id) & Certificate::organisation_id.eq(item.organisation_id))
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Certificate not found."));
    };
    let Some(pdf_key) = cert.pdf_object_key.as_deref() else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Certificate PDF unavailable."));
    };
    let bytes = storage::get(pdf_key).await?;
    let mut resp = bytes.into_response();
    resp.headers_mut()
        .insert("Content-Type", HeaderValue::from_static("application/pdf"));
    Ok(resp)
}

fn parse_kind(raw: &str) -> CorrespondenceKind {
    match raw {
        "outcome" => CorrespondenceKind::Outcome,
        "evidence_request" => CorrespondenceKind::EvidenceRequest,
        "revocation" => CorrespondenceKind::Revocation,
        "certificate" => CorrespondenceKind::Certificate,
        _ => CorrespondenceKind::General,
    }
}

fn render_vars(tpl: &str, reference: &str, applicant_name: &str, org_name: &str) -> String {
    tpl.replace("{{reference}}", reference)
        .replace("{{applicant_name}}", applicant_name)
        .replace("{{organisation_name}}", org_name)
}
