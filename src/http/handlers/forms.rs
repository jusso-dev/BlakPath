use laravel::http::{Request, StatusCode};
use laravel::inertia::{self, Page, props};
use laravel::model::{create, update};
use laravel::prelude::*;
use laravel::str::Uuid;
use laravel::validation::ValidRequest;
use serde_json::json;

use crate::enums::{ApplicationPriority, ApplicationStatus, FormStatus};
use crate::models::{Application, ApplicationStatusHistory, Form, FormInvitation, FormResponse, User};
use crate::support::crypto::{blind_index, blind_index_tokens, random_token_hex, seal_field, sha256_hex};
use crate::support::tenancy::{abort_status, resolve_tenant};

pub async fn index(Authenticated(user): Authenticated<User>, request: Request) -> laravel::Result<Page> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    let forms = Form::query()
        .filter(Form::organisation_id.eq(ctx.organisation.id) & Form::deleted_at.is_null())
        .order_by(Form::created_at.desc())
        .get()
        .await?;

    Ok(inertia::render(
        "staff/FormsIndex",
        props! {
            forms => forms.into_iter().map(|f| json!({
                "id": f.id.to_string(),
                "title": f.title,
                "description": f.description,
                "status": format!("{:?}", f.status).to_lowercase(),
                "fieldCount": f.fields.as_array().map(|a| a.len()).unwrap_or(0),
                "createdAt": f.created_at.map(|t| t.to_string()),
            })).collect::<Vec<_>>(),
        },
    ))
}

#[laravel::input]
#[validate(authenticated)]
pub struct CreateFormInput {
    #[validate(required, max_length(200))]
    pub title: String,
    pub description: Option<String>,
}

pub async fn store(
    Authenticated(user): Authenticated<User>,
    input: ValidRequest<CreateFormInput>,
) -> laravel::Result<Redirect> {
    let (form_in, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };

    let form = create!(Form {
        organisation_id: ctx.organisation.id,
        title: form_in.title,
        description: form_in.description,
        fields: json!([
            { "id": "full_name", "label": "Full name", "type": "text", "required": true },
            { "id": "community", "label": "Community or mob connection", "type": "textarea", "required": true }
        ]),
        status: FormStatus::Draft,
        created_by_user_id: Some(user.id),
    })
    .await?;

    Ok(Redirect::to(format!("/forms/{}", form.id)).with("status", "Form created."))
}

pub async fn show(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    request: Request,
) -> laravel::Result<Page> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    let Some(form) = Form::query()
        .filter(Form::id.eq(id) & Form::organisation_id.eq(ctx.organisation.id) & Form::deleted_at.is_null())
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Form not found."));
    };

    let invitations = FormInvitation::query()
        .filter(FormInvitation::organisation_id.eq(ctx.organisation.id) & FormInvitation::form_id.eq(form.id))
        .order_by(FormInvitation::created_at.desc())
        .get()
        .await?;

    let responses = FormResponse::query()
        .filter(
            FormResponse::organisation_id.eq(ctx.organisation.id)
                & FormResponse::form_id.eq(form.id)
                & FormResponse::deleted_at.is_null(),
        )
        .order_by(FormResponse::submitted_at.desc())
        .get()
        .await?;

    let app_url = laravel::config().app.url.trim_end_matches('/').to_owned();

    Ok(inertia::render(
        "staff/FormShow",
        props! {
            form => json!({
                "id": form.id.to_string(),
                "title": form.title,
                "description": form.description,
                "fields": form.fields,
                "status": format!("{:?}", form.status).to_lowercase(),
            }),
            invitations => invitations.into_iter().map(|inv| {
                let raw_tok = inv.token_encrypted.as_deref()
                    .and_then(|enc| laravel::crypt::decrypt_string(enc).ok());
                json!({
                    "id": inv.id.to_string(),
                    "recipientName": inv.recipient_name,
                    "recipientEmail": inv.recipient_email,
                    "status": inv.status,
                    "shareUrl": raw_tok.map(|t| format!("{app_url}/form/{t}")),
                    "createdAt": inv.created_at.map(|t| t.to_string()),
                })
            }).collect::<Vec<_>>(),
            responses => responses.into_iter().map(|r| json!({
                "id": r.id.to_string(),
                "respondentName": r.respondent_name,
                "respondentEmail": r.respondent_email,
                "answers": r.answers,
                "applicationId": r.application_id.map(|u| u.to_string()),
                "submittedAt": r.submitted_at.to_string(),
            })).collect::<Vec<_>>(),
        },
    ))
}

#[laravel::input]
#[validate(authenticated)]
pub struct UpdateFormInput {
    pub title: Option<String>,
    pub description: Option<String>,
    pub fields: Option<serde_json::Value>,
    pub status: Option<String>,
}

pub async fn update_form(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    input: ValidRequest<UpdateFormInput>,
) -> laravel::Result<Redirect> {
    let (form_in, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    let Some(mut form) = Form::query()
        .filter(Form::id.eq(id) & Form::organisation_id.eq(ctx.organisation.id))
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Form not found."));
    };

    let status = match form_in.status.as_deref() {
        Some("published") => FormStatus::Published,
        Some("closed") => FormStatus::Closed,
        Some("draft") => FormStatus::Draft,
        _ => form.status,
    };

    update!(form {
        title: form_in.title.unwrap_or_else(|| form.title.clone()),
        description: form_in.description.or_else(|| form.description.clone()),
        fields: form_in.fields.unwrap_or_else(|| form.fields.clone()),
        status,
    })
    .await?;

    Ok(Redirect::to(format!("/forms/{id}")).with("status", "Form updated."))
}

#[laravel::input]
#[validate(authenticated)]
pub struct CreateInvitationInput {
    pub recipient_name: Option<String>,
    pub recipient_email: Option<String>,
}

pub async fn create_invitation(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    input: ValidRequest<CreateInvitationInput>,
) -> laravel::Result<Redirect> {
    let (form_in, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    let Some(form) = Form::query()
        .filter(Form::id.eq(id) & Form::organisation_id.eq(ctx.organisation.id))
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Form not found."));
    };

    let raw_token = random_token_hex(24);
    let token_hash = sha256_hex(raw_token.as_bytes());
    let token_encrypted = laravel::crypt::encrypt_string(&raw_token)?;

    create!(FormInvitation {
        organisation_id: ctx.organisation.id,
        form_id: form.id,
        token_hash,
        token_encrypted: Some(token_encrypted),
        recipient_name: form_in.recipient_name,
        recipient_email: form_in.recipient_email,
        status: "pending",
        sent_by_user_id: Some(user.id),
    })
    .await?;

    Ok(Redirect::to(format!("/forms/{id}")).with("status", "Invitation link created."))
}

pub async fn revoke_invitation(
    Authenticated(user): Authenticated<User>,
    Params(inv_id): Params<Uuid>,
    request: Request,
) -> laravel::Result<Redirect> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    let Some(mut inv) = FormInvitation::query()
        .filter(FormInvitation::id.eq(inv_id) & FormInvitation::organisation_id.eq(ctx.organisation.id))
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Invitation not found."));
    };
    update!(inv { status: "revoked" }).await?;
    Ok(Redirect::back().with("status", "Invitation link revoked."))
}

pub async fn convert_response_to_case(
    Authenticated(user): Authenticated<User>,
    Params((form_id, response_id)): Params<(Uuid, Uuid)>,
    request: Request,
) -> laravel::Result<Redirect> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    let Some(mut resp) = FormResponse::query()
        .filter(
            FormResponse::id.eq(response_id)
                & FormResponse::form_id.eq(form_id)
                & FormResponse::organisation_id.eq(ctx.organisation.id),
        )
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Form response not found."));
    };

    let name = resp
        .respondent_name
        .clone()
        .or_else(|| {
            resp.answers
                .get("full_name")
                .and_then(|v| v.as_str())
                .map(str::to_owned)
        })
        .unwrap_or_else(|| "Form Respondent".to_owned());

    let org_str = ctx.organisation.id.to_string();
    let reference = format!("APP-{}", random_token_hex(4).to_uppercase());
    let app_row = create!(Application {
        organisation_id: ctx.organisation.id,
        reference: reference.clone(),
        reference_bidx: Some(blind_index(&org_str, "reference", &reference)),
        applicant_name: seal_field(&name)?,
        applicant_name_bidx: Some(blind_index(&org_str, "applicant_name", &name)),
        applicant_name_tokens: Some(blind_index_tokens(&org_str, "applicant_name_token", &name)),
        status: ApplicationStatus::Submitted,
        priority: ApplicationPriority::Normal,
        created_by_user_id: Some(user.id),
        intake: Some(resp.answers.clone()),
        submitted_at: Some(laravel::now()),
    })
    .await?;

    create!(ApplicationStatusHistory {
        organisation_id: ctx.organisation.id,
        application_id: app_row.id,
        from_status: None::<ApplicationStatus>,
        to_status: ApplicationStatus::Submitted,
        action: "created_from_form_response",
        actor_user_id: Some(user.id),
        created_at: laravel::now(),
    })
    .await?;

    update!(resp {
        application_id: Some(app_row.id)
    })
    .await?;
    Ok(Redirect::to(format!("/applications/{}", app_row.id)).with(
        "status",
        format!("Case {} created from form response.", app_row.reference),
    ))
}

pub async fn public_form_show(Params(token): Params<String>) -> laravel::Result<Page> {
    let token_hash = sha256_hex(token.trim().as_bytes());
    let inv = FormInvitation::query()
        .filter(FormInvitation::token_hash.eq(&token_hash))
        .first()
        .await?;

    let payload = match inv {
        Some(i) if i.status == "pending" || i.status == "opened" => {
            if let Some(form) = Form::query()
                .filter(Form::id.eq(i.form_id) & Form::status.eq(FormStatus::Published) & Form::deleted_at.is_null())
                .first()
                .await?
            {
                Some(json!({
                    "title": form.title,
                    "description": form.description,
                    "fields": form.fields,
                    "recipientName": i.recipient_name,
                    "draftAnswers": i.draft_answers,
                }))
            } else {
                None
            }
        }
        _ => None,
    };

    Ok(inertia::render(
        "public/PublicForm",
        props! {
            token,
            form => payload,
        },
    ))
}

#[laravel::input]
#[validate(anyone)]
pub struct PublicFormSubmitInput {
    pub respondent_name: Option<String>,
    pub respondent_email: Option<String>,
    pub answers: serde_json::Value,
}

pub async fn public_form_submit(
    Params(token): Params<String>,
    input: ValidRequest<PublicFormSubmitInput>,
) -> laravel::Result<Redirect> {
    let (form_in, request) = input.into_parts();
    let token_hash = sha256_hex(token.trim().as_bytes());
    let Some(mut inv) = FormInvitation::query()
        .filter(FormInvitation::token_hash.eq(&token_hash))
        .first()
        .await?
    else {
        return Ok(Redirect::to(format!("/form/{token}")).with("error", "This form link is no longer valid."));
    };

    if inv.status != "pending" && inv.status != "opened" {
        return Ok(
            Redirect::to(format!("/form/{token}")).with("error", "This form link has already been used or revoked.")
        );
    }

    let Some(form) = Form::query()
        .filter(Form::id.eq(inv.form_id) & Form::status.eq(FormStatus::Published))
        .first()
        .await?
    else {
        return Ok(Redirect::to(format!("/form/{token}")).with("error", "This form is closed."));
    };

    // Validate required fields defined in form schema.
    if let Some(fields) = form.fields.as_array() {
        for field in fields {
            let required = field.get("required").and_then(|v| v.as_bool()).unwrap_or(false);
            if required {
                let fid = field.get("id").and_then(|v| v.as_str()).unwrap_or("");
                let val = form_in.answers.get(fid).and_then(|v| v.as_str()).unwrap_or("").trim();
                if val.is_empty() {
                    let label = field.get("label").and_then(|v| v.as_str()).unwrap_or(fid);
                    return Ok(Redirect::to(format!("/form/{token}"))
                        .with("error", format!("Please complete the required field: {label}.")));
                }
            }
        }
    }

    create!(FormResponse {
        organisation_id: inv.organisation_id,
        form_id: form.id,
        invitation_id: Some(inv.id),
        answers: form_in.answers,
        respondent_name: form_in.respondent_name.or_else(|| inv.recipient_name.clone()),
        respondent_email: form_in.respondent_email.or_else(|| inv.recipient_email.clone()),
        submitted_at: laravel::now(),
        ip_address: Some(request.ip().to_string()),
    })
    .await?;

    // Single-use invalidation: immediately mark invitation completed.
    update!(inv {
        status: "completed",
        completed_at: Some(laravel::now()),
    })
    .await?;

    Ok(Redirect::to(format!("/form/{token}?submitted=1"))
        .with("status", "Thank you — your response has been submitted."))
}
