use laravel::http::{HeaderValue, Request, StatusCode};
use laravel::inertia::{self, Page, props};
use laravel::model::{create, update};
use laravel::prelude::*;
use laravel::storage;
use laravel::str::Uuid;
use laravel::validation::ValidRequest;
use serde_json::json;

use crate::enums::{ApplicationPriority, ApplicationStatus, AuditResult};
use crate::http::handlers::applications::load_org_users_map;
use crate::jobs::GenerateExportJob;
use crate::models::{
    Application, ApplicationStatusHistory, AuditEvent, AuditMonthlyReview, ConsentRecord, ExportRequest, Notification,
    RepresentativeAuthorisation, User,
};
use crate::support::audit::{AuditInput, record_audit, verify_audit_chain};
use crate::support::crypto::{blind_index, blind_index_tokens, random_token_hex, seal_field};
use crate::support::pdf::escape_csv_cell;
use crate::support::tenancy::{abort_status, query_param, resolve_tenant};

pub async fn consents_index(Authenticated(user): Authenticated<User>, request: Request) -> laravel::Result<Page> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    let records = ConsentRecord::query()
        .filter(ConsentRecord::organisation_id.eq(ctx.organisation.id))
        .order_by(ConsentRecord::granted_at.desc())
        .get()
        .await?;
    let users_map = load_org_users_map(ctx.organisation.id).await?;

    Ok(inertia::render(
        "staff/Consents",
        props! {
            consents => records.into_iter().map(|c| json!({
                "id": c.id.to_string(),
                "subjectUserId": c.subject_user_id.to_string(),
                "subjectName": users_map.get(&c.subject_user_id).cloned().unwrap_or_default(),
                "purpose": c.purpose,
                "status": c.status,
                "grantedAt": c.granted_at.to_string(),
                "revokedAt": c.revoked_at.map(|t| t.to_string()),
                "notes": c.notes,
            })).collect::<Vec<_>>(),
            members => users_map.into_iter().map(|(id, name)| json!({
                "id": id.to_string(),
                "name": name,
            })).collect::<Vec<_>>(),
        },
    ))
}

#[laravel::input]
#[validate(authenticated)]
pub struct CreateConsentInput {
    #[validate(required)]
    pub subject_user_id: String,
    #[validate(required, max_length(200))]
    pub purpose: String,
    pub notes: Option<String>,
}

pub async fn consents_store(
    Authenticated(user): Authenticated<User>,
    input: ValidRequest<CreateConsentInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    let subject_id = form
        .subject_user_id
        .parse::<Uuid>()
        .map_err(|_| abort_status(StatusCode::BAD_REQUEST, "Invalid user ID."))?;

    create!(ConsentRecord {
        organisation_id: ctx.organisation.id,
        subject_user_id: subject_id,
        recorded_by_user_id: Some(user.id),
        purpose: form.purpose,
        status: "granted",
        granted_at: laravel::now(),
        notes: form.notes,
    })
    .await?;

    Ok(Redirect::to("/consents").with("status", "Consent grant recorded."))
}

pub async fn consents_withdraw(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    request: Request,
) -> laravel::Result<Redirect> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if let Some(mut rec) = ConsentRecord::query()
        .filter(ConsentRecord::id.eq(id) & ConsentRecord::organisation_id.eq(ctx.organisation.id))
        .first()
        .await?
    {
        update!(rec {
            status: "withdrawn",
            revoked_at: Some(laravel::now()),
        })
        .await?;
    }
    Ok(Redirect::to("/consents").with("status", "Consent withdrawn."))
}

pub async fn representatives_index(
    Authenticated(user): Authenticated<User>,
    request: Request,
) -> laravel::Result<Page> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    let auths = RepresentativeAuthorisation::query()
        .filter(RepresentativeAuthorisation::organisation_id.eq(ctx.organisation.id))
        .order_by(RepresentativeAuthorisation::created_at.desc())
        .get()
        .await?;
    let users_map = load_org_users_map(ctx.organisation.id).await?;

    Ok(inertia::render(
        "staff/Representatives",
        props! {
            authorisations => auths.into_iter().map(|a| json!({
                "id": a.id.to_string(),
                "subjectName": users_map.get(&a.subject_user_id).cloned().unwrap_or_default(),
                "representativeName": users_map.get(&a.representative_user_id).cloned().unwrap_or_default(),
                "purpose": a.purpose,
                "status": a.status,
                "grantedAt": a.granted_at.map(|t| t.to_string()),
            })).collect::<Vec<_>>(),
            members => users_map.into_iter().map(|(id, name)| json!({
                "id": id.to_string(),
                "name": name,
            })).collect::<Vec<_>>(),
        },
    ))
}

#[laravel::input]
#[validate(authenticated)]
pub struct CreateRepInput {
    #[validate(required)]
    pub subject_user_id: String,
    #[validate(required)]
    pub representative_user_id: String,
    #[validate(required, max_length(200))]
    pub purpose: String,
}

pub async fn representatives_store(
    Authenticated(user): Authenticated<User>,
    input: ValidRequest<CreateRepInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    let subject_id = form
        .subject_user_id
        .parse::<Uuid>()
        .map_err(|_| abort_status(StatusCode::BAD_REQUEST, "Invalid subject ID."))?;
    let rep_id = form
        .representative_user_id
        .parse::<Uuid>()
        .map_err(|_| abort_status(StatusCode::BAD_REQUEST, "Invalid representative ID."))?;

    create!(RepresentativeAuthorisation {
        organisation_id: ctx.organisation.id,
        subject_user_id: subject_id,
        representative_user_id: rep_id,
        purpose: form.purpose,
        status: "pending",
    })
    .await?;

    Ok(Redirect::to("/representatives").with("status", "Representative authorisation requested."))
}

#[laravel::input]
#[validate(authenticated)]
pub struct UpdateRepInput {
    #[validate(required)]
    pub action: String,
}

pub async fn representatives_update(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    input: ValidRequest<UpdateRepInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    let Some(mut rep) = RepresentativeAuthorisation::query()
        .filter(
            RepresentativeAuthorisation::id.eq(id)
                & RepresentativeAuthorisation::organisation_id.eq(ctx.organisation.id),
        )
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Authorisation not found."));
    };

    if form.action == "activate" {
        // Strict consent invariant: representative activation requires a live consent grant.
        let consent = ConsentRecord::query()
            .filter(
                ConsentRecord::organisation_id.eq(ctx.organisation.id)
                    & ConsentRecord::subject_user_id.eq(rep.subject_user_id)
                    & ConsentRecord::status.eq("granted"),
            )
            .first()
            .await?;
        let Some(consent_row) = consent else {
            return Ok(Redirect::to("/representatives").with(
                "error",
                "Cannot activate representative access without an active recorded consent grant for the subject.",
            ));
        };
        update!(rep {
            status: "active",
            granted_at: Some(laravel::now()),
            consent_record_id: Some(consent_row.id),
        })
        .await?;
        return Ok(Redirect::to("/representatives").with("status", "Representative activated."));
    }

    update!(rep {
        status: "revoked",
        revoked_at: Some(laravel::now()),
    })
    .await?;
    Ok(Redirect::to("/representatives").with("status", "Representative revoked."))
}

pub async fn audit_index(Authenticated(user): Authenticated<User>, request: Request) -> laravel::Result<Page> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("audit:view") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised to view audit log."));
    }

    let action_filter = query_param(&request, "action")
        .map(|s| s.trim().to_owned())
        .filter(|s| !s.is_empty());
    let denials_only = query_param(&request, "denials").as_deref() == Some("1");

    let mut events = AuditEvent::query()
        .filter(AuditEvent::organisation_id.eq(Some(ctx.organisation.id)))
        .order_by(AuditEvent::occurred_at.desc())
        .limit(100)
        .get()
        .await?;

    if let Some(ref af) = action_filter {
        events.retain(|e| e.action.contains(af));
    }
    if denials_only {
        events.retain(|e| e.result == AuditResult::Denied);
    }

    let chain_check = verify_audit_chain(Some(ctx.organisation.id), false).await?;

    Ok(inertia::render(
        "staff/AuditLog",
        props! {
            events => events.into_iter().map(|e| json!({
                "id": e.id.to_string(),
                "occurredAt": e.occurred_at.to_string(),
                "action": e.action,
                "resourceType": e.resource_type,
                "resourceId": e.resource_id,
                "result": format!("{:?}", e.result).to_lowercase(),
                "reason": e.reason,
                "actingRole": e.acting_role,
                "hashPrefix": &e.hash[..e.hash.len().min(12)],
            })).collect::<Vec<_>>(),
            chainIntegrity => json!({
                "valid": chain_check.valid,
                "checkedCount": chain_check.checked_count,
                "headHash": chain_check.head_hash,
            }),
            filters => json!({
                "action": action_filter,
                "denials": denials_only,
            }),
        },
    ))
}

pub async fn audit_export(Authenticated(user): Authenticated<User>, request: Request) -> laravel::Result<Response> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("audit:view") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }

    let events = AuditEvent::query()
        .filter(AuditEvent::organisation_id.eq(Some(ctx.organisation.id)))
        .order_by(AuditEvent::occurred_at.desc())
        .limit(5000)
        .get()
        .await?;

    let mut wtr = csv::Writer::from_writer(Vec::new());
    wtr.write_record([
        "occurred_at",
        "action",
        "resource_type",
        "resource_id",
        "result",
        "reason",
        "hash",
    ])
    .ok();
    for e in events {
        wtr.write_record([
            escape_csv_cell(&e.occurred_at.to_string()),
            escape_csv_cell(&e.action),
            escape_csv_cell(&e.resource_type),
            escape_csv_cell(e.resource_id.as_deref().unwrap_or("")),
            escape_csv_cell(&format!("{:?}", e.result).to_lowercase()),
            escape_csv_cell(e.reason.as_deref().unwrap_or("")),
            escape_csv_cell(&e.hash),
        ])
        .ok();
    }

    let bytes = wtr.into_inner().unwrap_or_default();
    let mut resp = bytes.into_response();
    resp.headers_mut()
        .insert("Content-Type", HeaderValue::from_static("text/csv; charset=utf-8"));
    resp.headers_mut().insert(
        "Content-Disposition",
        HeaderValue::from_static("attachment; filename=\"blakpath-audit.csv\""),
    );
    Ok(resp)
}

pub async fn audit_review_index(Authenticated(user): Authenticated<User>, request: Request) -> laravel::Result<Page> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("audit:view") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }
    let reviews = AuditMonthlyReview::query()
        .filter(AuditMonthlyReview::organisation_id.eq(ctx.organisation.id))
        .order_by(AuditMonthlyReview::created_at.desc())
        .get()
        .await?;

    Ok(inertia::render(
        "staff/AuditReview",
        props! {
            reviews => reviews.into_iter().map(|r| json!({
                "id": r.id.to_string(),
                "periodMonth": r.period_month,
                "outcome": r.outcome,
                "checklist": r.checklist,
                "createdAt": r.created_at.map(|t| t.to_string()),
            })).collect::<Vec<_>>(),
        },
    ))
}

#[laravel::input]
#[validate(authenticated)]
pub struct AuditReviewInput {
    #[validate(required)]
    pub period_month: String,
    #[validate(required)]
    pub outcome: String,
    pub checklist: serde_json::Value,
}

pub async fn audit_review_store(
    Authenticated(user): Authenticated<User>,
    input: ValidRequest<AuditReviewInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("audit:view") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }

    create!(AuditMonthlyReview {
        organisation_id: ctx.organisation.id,
        period_month: form.period_month.clone(),
        reviewed_by_user_id: user.id,
        checklist: form.checklist,
        outcome: form.outcome.clone(),
    })
    .await?;

    record_audit(AuditInput {
        organisation_id: Some(ctx.organisation.id),
        actor_user_id: Some(user.id),
        acting_role: ctx.primary_role(),
        action: "audit.monthly_review_recorded",
        resource_type: "audit_monthly_review",
        resource_id: Some(form.period_month),
        result: AuditResult::Success,
        reason: None,
        before_meta: None,
        after_meta: Some(json!({ "outcome": form.outcome })),
    })
    .await?;

    Ok(Redirect::to("/audit/review").with("status", "Monthly audit review recorded."))
}

pub async fn reports_index(Authenticated(user): Authenticated<User>, request: Request) -> laravel::Result<Page> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can_any(&["report:view", "report:export"]) {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }
    let exports = ExportRequest::query()
        .filter(ExportRequest::organisation_id.eq(ctx.organisation.id))
        .order_by(ExportRequest::created_at.desc())
        .get()
        .await?;

    Ok(inertia::render(
        "staff/Reports",
        props! {
            exports => exports.into_iter().map(|e| json!({
                "id": e.id.to_string(),
                "exportType": e.export_type,
                "status": e.status,
                "rowCount": e.row_count,
                "createdAt": e.created_at.map(|t| t.to_string()),
                "completedAt": e.completed_at.map(|t| t.to_string()),
            })).collect::<Vec<_>>(),
            canExport => ctx.can("report:export"),
        },
    ))
}

#[laravel::input]
#[validate(authenticated)]
pub struct RequestExportInput {
    #[validate(required)]
    pub export_type: String,
}

pub async fn reports_store(
    Authenticated(user): Authenticated<User>,
    input: ValidRequest<RequestExportInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("report:export") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }
    let exp = create!(ExportRequest {
        organisation_id: ctx.organisation.id,
        requested_by_user_id: Some(user.id),
        export_type: form.export_type,
        status: "pending",
    })
    .await?;

    GenerateExportJob {
        organisation_id: ctx.organisation.id,
        export_id: exp.id,
    }
    .dispatch()
    .await?;

    Ok(Redirect::to("/reports").with("status", "Spreadsheet export requested."))
}

pub async fn reports_download(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    request: Request,
) -> laravel::Result<Response> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("report:export") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }
    let Some(exp) = ExportRequest::query()
        .filter(ExportRequest::id.eq(id) & ExportRequest::organisation_id.eq(ctx.organisation.id))
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Export not found."));
    };
    let Some(key) = exp.object_key.as_deref() else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Export file not yet ready."));
    };
    let bytes = storage::get(key).await?;
    let mut resp = bytes.into_response();
    resp.headers_mut()
        .insert("Content-Type", HeaderValue::from_static("text/csv; charset=utf-8"));
    resp.headers_mut().insert(
        "Content-Disposition",
        HeaderValue::from_str(&format!("attachment; filename=\"{}.csv\"", exp.export_type))
            .unwrap_or_else(|_| HeaderValue::from_static("attachment")),
    );
    Ok(resp)
}

pub async fn imports_index(Authenticated(user): Authenticated<User>, request: Request) -> laravel::Result<Page> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("application:create") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }
    Ok(inertia::render("staff/Imports", ()))
}

#[laravel::input]
#[validate(authenticated)]
pub struct BulkImportInput {
    #[validate(required)]
    pub csv_text: String,
}

pub async fn imports_store(
    Authenticated(user): Authenticated<User>,
    input: ValidRequest<BulkImportInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("application:create") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }

    let org_str = ctx.organisation.id.to_string();
    let mut imported = 0usize;
    let mut rdr = csv::ReaderBuilder::new()
        .has_headers(false)
        .from_reader(form.csv_text.as_bytes());
    for record in rdr.records().flatten() {
        let name = record.get(0).unwrap_or("").trim();
        if name.is_empty() || name.eq_ignore_ascii_case("applicant_name") {
            continue;
        }
        let reference = record
            .get(1)
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .map(str::to_owned)
            .unwrap_or_else(|| format!("IMP-{}", random_token_hex(4).to_uppercase()));
        let app_row = create!(Application {
            organisation_id: ctx.organisation.id,
            reference: reference.clone(),
            reference_bidx: Some(blind_index(&org_str, "reference", &reference)),
            applicant_name: seal_field(name)?,
            applicant_name_bidx: Some(blind_index(&org_str, "applicant_name", name)),
            applicant_name_tokens: Some(blind_index_tokens(&org_str, "applicant_name_token", name)),
            status: ApplicationStatus::Draft,
            priority: ApplicationPriority::Normal,
            created_by_user_id: Some(user.id),
        })
        .await?;
        let _ = create!(ApplicationStatusHistory {
            organisation_id: ctx.organisation.id,
            application_id: app_row.id,
            from_status: None::<ApplicationStatus>,
            to_status: ApplicationStatus::Draft,
            action: "bulk_import",
            actor_user_id: Some(user.id),
            created_at: laravel::now(),
        })
        .await;
        imported += 1;
    }

    Ok(Redirect::to("/applications").with("status", format!("Imported {imported} draft application(s).")))
}

pub async fn notifications_index(Authenticated(user): Authenticated<User>, request: Request) -> laravel::Result<Page> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    let items = Notification::query()
        .filter(Notification::organisation_id.eq(ctx.organisation.id) & Notification::user_id.eq(user.id))
        .order_by(Notification::created_at.desc())
        .limit(50)
        .get()
        .await?;

    Ok(inertia::render(
        "staff/Notifications",
        props! {
            emailNotifications => ctx.membership.email_notifications,
            notifications => items.into_iter().map(|n| json!({
                "id": n.id.to_string(),
                "kind": n.kind,
                "title": n.title,
                "body": n.body,
                "readAt": n.read_at.map(|t| t.to_string()),
                "createdAt": n.created_at.map(|t| t.to_string()),
            })).collect::<Vec<_>>(),
        },
    ))
}

pub async fn notifications_mark_read(
    Authenticated(user): Authenticated<User>,
    request: Request,
) -> laravel::Result<Redirect> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    let unread = Notification::query()
        .filter(
            Notification::organisation_id.eq(ctx.organisation.id)
                & Notification::user_id.eq(user.id)
                & Notification::read_at.is_null(),
        )
        .get()
        .await?;
    for mut n in unread {
        update!(n {
            read_at: Some(laravel::now())
        })
        .await?;
    }
    Ok(Redirect::to("/notifications").with("status", "Notifications marked as read."))
}

#[laravel::input]
#[validate(authenticated)]
pub struct ToggleEmailPrefInput {
    pub email_notifications: bool,
}

pub async fn notifications_toggle_email(
    Authenticated(user): Authenticated<User>,
    input: ValidRequest<ToggleEmailPrefInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(mut ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    update!(ctx.membership { email_notifications: form.email_notifications }).await?;
    Ok(Redirect::to("/notifications").with("status", "Email copy preference saved."))
}
