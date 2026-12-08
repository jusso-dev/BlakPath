use laravel::http::{Request, StatusCode};
use laravel::inertia::{self, Page, props};
use laravel::model::{create, update};
use laravel::prelude::*;
use laravel::storage;
use laravel::str::Uuid;
use laravel::validation::ValidRequest;
use serde_json::json;

use crate::enums::{ApplicationStatus, AuditResult, EvidenceStatus};
use crate::jobs::ScanEvidenceJob;
use crate::models::{
    Application, ApplicationNote, ApplicationStatusHistory, Decision, Evidence, EvidenceRequest, User,
};
use crate::support::audit::{AuditInput, record_audit};
use crate::support::crypto::unseal_field;
use crate::support::tenancy::{abort_status, resolve_tenant};

pub async fn index(Authenticated(user): Authenticated<User>, request: Request) -> laravel::Result<Page> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };

    let apps = Application::query()
        .filter(
            Application::organisation_id.eq(ctx.organisation.id)
                & Application::applicant_user_id.eq(Some(user.id))
                & Application::deleted_at.is_null(),
        )
        .order_by(Application::created_at.desc())
        .get()
        .await?;

    let items: Vec<serde_json::Value> = apps
        .into_iter()
        .map(|a| {
            json!({
                "id": a.id.to_string(),
                "reference": a.reference,
                "applicantName": unseal_field(&a.applicant_name),
                "status": a.status.as_str(),
                "statusLabel": a.status.label(),
                "submittedAt": a.submitted_at.map(|t| t.to_string()),
                "createdAt": a.created_at.map(|t| t.to_string()),
            })
        })
        .collect();

    Ok(inertia::render(
        "applicant/PortalIndex",
        props! { applications => items },
    ))
}

pub async fn show(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    request: Request,
) -> laravel::Result<Page> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };

    let Some(app_row) = Application::query()
        .filter(
            Application::id.eq(id)
                & Application::organisation_id.eq(ctx.organisation.id)
                & Application::applicant_user_id.eq(Some(user.id))
                & Application::deleted_at.is_null(),
        )
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Application not found."));
    };

    let history = ApplicationStatusHistory::query()
        .filter(
            ApplicationStatusHistory::organisation_id.eq(ctx.organisation.id)
                & ApplicationStatusHistory::application_id.eq(app_row.id),
        )
        .order_by(ApplicationStatusHistory::created_at.asc())
        .get()
        .await?;

    // Strict visibility barrier: applicants ONLY see notes marked `visibility = "shared"`.
    let shared_notes = ApplicationNote::query()
        .filter(
            ApplicationNote::organisation_id.eq(ctx.organisation.id)
                & ApplicationNote::application_id.eq(app_row.id)
                & ApplicationNote::visibility.eq("shared")
                & ApplicationNote::deleted_at.is_null(),
        )
        .order_by(ApplicationNote::created_at.asc())
        .get()
        .await?;

    let requests = EvidenceRequest::query()
        .filter(
            EvidenceRequest::organisation_id.eq(ctx.organisation.id) & EvidenceRequest::application_id.eq(app_row.id),
        )
        .order_by(EvidenceRequest::created_at.desc())
        .get()
        .await?;

    let uploads = Evidence::query()
        .filter(
            Evidence::organisation_id.eq(ctx.organisation.id)
                & Evidence::application_id.eq(Some(app_row.id))
                & Evidence::deleted_at.is_null(),
        )
        .order_by(Evidence::created_at.desc())
        .get()
        .await?;

    let outcome = Decision::query()
        .filter(
            Decision::organisation_id.eq(ctx.organisation.id)
                & Decision::application_id.eq(app_row.id)
                & Decision::final_outcome.is_not_null(),
        )
        .order_by(Decision::finalised_at.desc())
        .first()
        .await?;

    Ok(inertia::render(
        "applicant/PortalShow",
        props! {
            application => json!({
                "id": app_row.id.to_string(),
                "reference": app_row.reference,
                "applicantName": unseal_field(&app_row.applicant_name),
                "status": app_row.status.as_str(),
                "statusLabel": app_row.status.label(),
                "submittedAt": app_row.submitted_at.map(|t| t.to_string()),
                "withdrawnAt": app_row.withdrawn_at.map(|t| t.to_string()),
                "canWithdraw": !matches!(app_row.status, ApplicationStatus::Withdrawn | ApplicationStatus::Closed | ApplicationStatus::Decided),
            }),
            history => history.into_iter().map(|h| json!({
                "id": h.id.to_string(),
                "toStatus": h.to_status.as_str(),
                "toStatusLabel": h.to_status.label(),
                "action": h.action,
                "createdAt": h.created_at.to_string(),
            })).collect::<Vec<_>>(),
            sharedNotes => shared_notes.into_iter().map(|n| json!({
                "id": n.id.to_string(),
                "body": unseal_field(&n.body),
                "createdAt": n.created_at.map(|t| t.to_string()),
            })).collect::<Vec<_>>(),
            evidenceRequests => requests.into_iter().map(|r| json!({
                "id": r.id.to_string(),
                "description": r.description,
                "status": r.status,
                "dueAt": r.due_at.map(|t| t.to_string()),
            })).collect::<Vec<_>>(),
            uploads => uploads.into_iter().map(|e| json!({
                "id": e.id.to_string(),
                "fileName": e.file_name,
                "sizeBytes": e.size_bytes,
                "status": format!("{:?}", e.status).to_lowercase(),
                "createdAt": e.created_at.map(|t| t.to_string()),
            })).collect::<Vec<_>>(),
            recordedOutcome => outcome.and_then(|d| d.final_outcome.map(|o| json!({
                "outcome": o.as_str(),
                "label": o.label(),
                "finalisedAt": d.finalised_at.map(|t| t.to_string()),
            }))),
        },
    ))
}

#[laravel::input]
#[validate(authenticated)]
pub struct ApplicantUploadInput {
    #[validate(required, max_length(240))]
    pub file_name: String,
    #[validate(required)]
    pub content_base64: String,
    pub declared_content_type: Option<String>,
    pub fulfils_request_id: Option<String>,
}

pub async fn upload_evidence(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    input: ValidRequest<ApplicantUploadInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };

    let Some(app_row) = Application::query()
        .filter(
            Application::id.eq(id)
                & Application::organisation_id.eq(ctx.organisation.id)
                & Application::applicant_user_id.eq(Some(user.id)),
        )
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Application not found."));
    };

    use base64::Engine as _;
    let bytes = base64::engine::general_purpose::STANDARD
        .decode(form.content_base64.trim())
        .map_err(|_| abort_status(StatusCode::BAD_REQUEST, "Invalid file payload."))?;

    let fulfils_id = form.fulfils_request_id.as_deref().and_then(|s| s.parse::<Uuid>().ok());

    let declared = form
        .declared_content_type
        .unwrap_or_else(|| "application/pdf".to_owned());

    let mut ev = create!(Evidence {
        organisation_id: ctx.organisation.id,
        application_id: Some(app_row.id),
        uploaded_by_user_id: Some(user.id),
        fulfils_request_id: fulfils_id,
        file_name: form.file_name,
        declared_content_type: declared,
        size_bytes: bytes.len() as i64,
        status: EvidenceStatus::Quarantined,
    })
    .await?;

    let q_key = format!("quarantine/{}/{}.bin", ctx.organisation.id, ev.id);
    storage::put(&q_key, bytes).await?;
    update!(ev {
        quarantine_key: Some(q_key)
    })
    .await?;

    // Dispatch scan job asynchronously (fail-secure: quarantined until verified clean).
    ScanEvidenceJob {
        organisation_id: ctx.organisation.id,
        evidence_id: ev.id,
    }
    .dispatch()
    .await?;

    record_audit(AuditInput {
        organisation_id: Some(ctx.organisation.id),
        actor_user_id: Some(user.id),
        acting_role: Some("applicant"),
        action: "evidence.uploaded_to_quarantine",
        resource_type: "evidence",
        resource_id: Some(ev.id.to_string()),
        result: AuditResult::Success,
        reason: None,
        before_meta: None,
        after_meta: Some(json!({ "status": "quarantined" })),
    })
    .await?;

    Ok(Redirect::to(format!("/portal/{}", app_row.id)).with(
        "status",
        "Document received. It will be checked for safety before the organisation can open it.",
    ))
}

#[laravel::input]
#[validate(authenticated)]
pub struct WithdrawInput {
    pub confirm_withdraw: bool,
    pub reason: Option<String>,
}

pub async fn withdraw(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    input: ValidRequest<WithdrawInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    if !form.confirm_withdraw {
        return Ok(Redirect::back().with("error", "Please confirm that you wish to withdraw."));
    }
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };

    let Some(mut app_row) = Application::query()
        .filter(
            Application::id.eq(id)
                & Application::organisation_id.eq(ctx.organisation.id)
                & Application::applicant_user_id.eq(Some(user.id)),
        )
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Application not found."));
    };

    let prev = app_row.status;
    update!(app_row {
        status: ApplicationStatus::Withdrawn,
        withdrawn_at: Some(laravel::now()),
        withdrawn_reason: form.reason,
    })
    .await?;

    create!(ApplicationStatusHistory {
        organisation_id: ctx.organisation.id,
        application_id: app_row.id,
        from_status: Some(prev),
        to_status: ApplicationStatus::Withdrawn,
        action: "applicant_withdraw",
        actor_user_id: Some(user.id),
        created_at: laravel::now(),
    })
    .await?;

    Ok(Redirect::to(format!("/portal/{}", app_row.id)).with("status", "Your application has been withdrawn."))
}
