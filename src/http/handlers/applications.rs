use std::collections::HashMap;

use base64::Engine as _;
use laravel::http::{HeaderValue, Request, StatusCode};
use laravel::inertia::{self, Page, props};
use laravel::model::{create, update};
use laravel::prelude::*;
use laravel::storage;
use laravel::str::Uuid;
use laravel::validation::ValidRequest;
use serde_json::json;

use crate::enums::{
    ApplicationPriority, ApplicationStatus, AuditResult, ConflictStatus, DecisionOutcome, DecisionStatus,
    EvidenceStatus, FamilyLinkStatus, MembershipStatus, ReviewStatus, VoteChoice,
};
use crate::jobs::{DeliverWebhookJob, ScanEvidenceJob};
use crate::models::{
    Application, ApplicationAssignment, ApplicationNote, ApplicationStatusHistory, Certificate, Client,
    ConflictDeclaration, CorrespondenceItem, Decision, DecisionVote, Evidence, EvidenceRequest, FamilyLink,
    FormResponse, Membership, Review, ReviewComment, User, WebhookDelivery, WebhookEndpoint,
};
use crate::support::audit::{AuditInput, record_audit};
use crate::support::crypto::{blind_index, blind_index_tokens, now_ts, random_token_hex, seal_field, unseal_field};
use crate::support::tenancy::{abort_status, query_param, resolve_tenant};

pub async fn index(Authenticated(user): Authenticated<User>, request: Request) -> laravel::Result<Page> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can_any(&["application:read-any", "application:read-assigned"]) {
        return Err(abort_status(
            StatusCode::FORBIDDEN,
            "Not authorised to view applications.",
        ));
    }

    let q = query_param(&request, "q")
        .map(|s| s.trim().to_owned())
        .filter(|s| !s.is_empty());
    let status_filter = query_param(&request, "status")
        .map(|s| s.trim().to_owned())
        .filter(|s| !s.is_empty());

    let mut all_apps = Application::query()
        .filter(Application::organisation_id.eq(ctx.organisation.id) & Application::deleted_at.is_null())
        .order_by(Application::created_at.desc())
        .get()
        .await?;

    if let Some(ref query_str) = q {
        let org_str = ctx.organisation.id.to_string();
        let ref_bidx = blind_index(&org_str, "reference", query_str);
        let name_bidx = blind_index(&org_str, "applicant_name", query_str);
        let token_bidx = blind_index(&org_str, "applicant_name_token", query_str);
        let lower_q = query_str.to_lowercase();
        all_apps.retain(|a| {
            a.reference_bidx.as_deref() == Some(ref_bidx.as_str())
                || a.applicant_name_bidx.as_deref() == Some(name_bidx.as_str())
                || a.applicant_name_tokens
                    .as_deref()
                    .is_some_and(|t| t.split_whitespace().any(|tok| tok == token_bidx))
                || a.reference.to_lowercase().contains(&lower_q)
        });
    }

    if let Some(ref st) = status_filter {
        all_apps.retain(|a| a.status.as_str() == st.as_str());
    }

    let mut visible = Vec::new();
    for app_row in all_apps {
        if ctx.can_read_application(&app_row).await? {
            visible.push(app_row);
        }
    }

    let users_map = load_org_users_map(ctx.organisation.id).await?;
    let clients = Client::query()
        .filter(Client::organisation_id.eq(ctx.organisation.id) & Client::deleted_at.is_null())
        .order_by(Client::display_name.asc())
        .get()
        .await?;

    let rows: Vec<serde_json::Value> = visible
        .into_iter()
        .map(|a| {
            let assignee_name = a.current_assignee_user_id.and_then(|uid| users_map.get(&uid).cloned());
            json!({
                "id": a.id.to_string(),
                "reference": a.reference,
                "applicantName": unseal_field(&a.applicant_name),
                "status": a.status.as_str(),
                "statusLabel": a.status.label(),
                "priority": format!("{:?}", a.priority).to_lowercase(),
                "assigneeName": assignee_name,
                "createdAt": a.created_at.map(|t| t.to_string()),
            })
        })
        .collect();

    Ok(inertia::render(
        "staff/ApplicationsIndex",
        props! {
            applications => rows,
            clients => clients.into_iter().map(|c| json!({
                "id": c.id.to_string(),
                "displayName": c.display_name,
            })).collect::<Vec<_>>(),
            filters => json!({ "q": q, "status": status_filter }),
            canCreate => ctx.can("application:create"),
            canExport => ctx.can("report:export"),
        },
    ))
}

#[laravel::input]
#[validate(authenticated)]
pub struct CreateApplicationInput {
    #[validate(required, max_length(200))]
    pub applicant_name: String,
    pub priority: Option<String>,
    pub client_id: Option<String>,
    pub community_connection: Option<String>,
}

pub async fn store(
    Authenticated(user): Authenticated<User>,
    input: ValidRequest<CreateApplicationInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("application:create") {
        return Err(abort_status(
            StatusCode::FORBIDDEN,
            "Not authorised to create applications.",
        ));
    }

    let priority = match form.priority.as_deref() {
        Some("low") => ApplicationPriority::Low,
        Some("high") => ApplicationPriority::High,
        _ => ApplicationPriority::Normal,
    };

    let client_id = form
        .client_id
        .as_deref()
        .filter(|s| !s.is_empty())
        .and_then(|s| s.parse::<Uuid>().ok());

    let org_str = ctx.organisation.id.to_string();
    let reference = format!("APP-{}", random_token_hex(4).to_uppercase());
    let intake = form.community_connection.as_deref().map(|cc| {
        json!({
            "communityConnection": cc,
        })
    });

    let app_row = create!(Application {
        organisation_id: ctx.organisation.id,
        reference: reference.clone(),
        reference_bidx: Some(blind_index(&org_str, "reference", &reference)),
        applicant_name: seal_field(&form.applicant_name)?,
        applicant_name_bidx: Some(blind_index(&org_str, "applicant_name", &form.applicant_name)),
        applicant_name_tokens: Some(blind_index_tokens(
            &org_str,
            "applicant_name_token",
            &form.applicant_name,
        )),
        status: ApplicationStatus::Draft,
        priority,
        client_id,
        created_by_user_id: Some(user.id),
        intake,
    })
    .await?;

    create!(ApplicationStatusHistory {
        organisation_id: ctx.organisation.id,
        application_id: app_row.id,
        from_status: None::<ApplicationStatus>,
        to_status: ApplicationStatus::Draft,
        action: "create",
        actor_user_id: Some(user.id),
        created_at: laravel::now(),
    })
    .await?;

    record_audit(AuditInput {
        organisation_id: Some(ctx.organisation.id),
        actor_user_id: Some(user.id),
        acting_role: ctx.primary_role(),
        action: "application.created",
        resource_type: "application",
        resource_id: Some(app_row.id.to_string()),
        result: AuditResult::Success,
        reason: None,
        before_meta: None,
        after_meta: Some(json!({ "status": "draft" })),
    })
    .await?;

    Ok(Redirect::to(format!("/applications/{}", app_row.id))
        .with("status", format!("Draft application {} created.", app_row.reference)))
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
                & Application::deleted_at.is_null(),
        )
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Application not found."));
    };

    if !ctx.can_read_application(&app_row).await? {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised to view this case."));
    }

    let users_map = load_org_users_map(ctx.organisation.id).await?;
    let staff_options: Vec<serde_json::Value> = users_map
        .iter()
        .map(|(uid, name)| json!({ "id": uid.to_string(), "name": name }))
        .collect();

    let history = ApplicationStatusHistory::query()
        .filter(
            ApplicationStatusHistory::organisation_id.eq(ctx.organisation.id)
                & ApplicationStatusHistory::application_id.eq(app_row.id),
        )
        .order_by(ApplicationStatusHistory::created_at.desc())
        .get()
        .await?;

    let notes = ApplicationNote::query()
        .filter(
            ApplicationNote::organisation_id.eq(ctx.organisation.id)
                & ApplicationNote::application_id.eq(app_row.id)
                & ApplicationNote::deleted_at.is_null(),
        )
        .order_by(ApplicationNote::created_at.desc())
        .get()
        .await?;

    let evidence_items = Evidence::query()
        .filter(
            Evidence::organisation_id.eq(ctx.organisation.id)
                & Evidence::application_id.eq(Some(app_row.id))
                & Evidence::deleted_at.is_null(),
        )
        .order_by(Evidence::created_at.desc())
        .get()
        .await?;

    let evidence_requests = EvidenceRequest::query()
        .filter(
            EvidenceRequest::organisation_id.eq(ctx.organisation.id) & EvidenceRequest::application_id.eq(app_row.id),
        )
        .order_by(EvidenceRequest::created_at.desc())
        .get()
        .await?;

    let family_links = FamilyLink::query()
        .filter(
            FamilyLink::organisation_id.eq(ctx.organisation.id)
                & FamilyLink::application_id.eq(app_row.id)
                & FamilyLink::deleted_at.is_null(),
        )
        .order_by(FamilyLink::created_at.desc())
        .get()
        .await?;

    let reviews = Review::query()
        .filter(
            Review::organisation_id.eq(ctx.organisation.id)
                & Review::application_id.eq(app_row.id)
                & Review::deleted_at.is_null(),
        )
        .order_by(Review::created_at.desc())
        .get()
        .await?;

    let mut reviews_json = Vec::new();
    for rev in reviews {
        let comments = ReviewComment::query()
            .filter(
                ReviewComment::organisation_id.eq(ctx.organisation.id)
                    & ReviewComment::review_id.eq(rev.id)
                    & ReviewComment::deleted_at.is_null(),
            )
            .order_by(ReviewComment::created_at.asc())
            .get()
            .await?;
        reviews_json.push(json!({
            "id": rev.id.to_string(),
            "status": format!("{:?}", rev.status).to_lowercase(),
            "content": rev.content,
            "reviewerName": rev.reviewer_user_id.and_then(|u| users_map.get(&u).cloned()),
            "finalisedAt": rev.finalised_at.map(|t| t.to_string()),
            "createdAt": rev.created_at.map(|t| t.to_string()),
            "comments": comments.into_iter().map(|c| json!({
                "id": c.id.to_string(),
                "body": c.body,
                "authorName": c.author_user_id.and_then(|u| users_map.get(&u).cloned()),
                "createdAt": c.created_at.map(|t| t.to_string()),
            })).collect::<Vec<_>>(),
        }));
    }

    let decisions = Decision::query()
        .filter(
            Decision::organisation_id.eq(ctx.organisation.id)
                & Decision::application_id.eq(app_row.id)
                & Decision::deleted_at.is_null(),
        )
        .order_by(Decision::created_at.desc())
        .get()
        .await?;

    let mut decisions_json = Vec::new();
    for dec in decisions {
        let votes = DecisionVote::query()
            .filter(DecisionVote::organisation_id.eq(ctx.organisation.id) & DecisionVote::decision_id.eq(dec.id))
            .get()
            .await?;
        let for_count = votes.iter().filter(|v| v.choice == VoteChoice::For).count();
        let against_count = votes.iter().filter(|v| v.choice == VoteChoice::Against).count();
        let abstain_count = votes.iter().filter(|v| v.choice == VoteChoice::Abstain).count();
        let my_vote = votes
            .iter()
            .find(|v| v.voter_user_id == user.id)
            .map(|v| format!("{:?}", v.choice).to_lowercase());
        decisions_json.push(json!({
            "id": dec.id.to_string(),
            "status": format!("{:?}", dec.status).to_lowercase(),
            "proposedOutcome": dec.proposed_outcome.as_str(),
            "proposedOutcomeLabel": dec.proposed_outcome.label(),
            "finalOutcome": dec.final_outcome.map(|o| o.as_str()),
            "finalOutcomeLabel": dec.final_outcome.map(|o| o.label()),
            "rationale": dec.rationale,
            "finalisedAt": dec.finalised_at.map(|t| t.to_string()),
            "tally": { "for": for_count, "against": against_count, "abstain": abstain_count },
            "myVote": my_vote,
        }));
    }

    let certificates = Certificate::query()
        .filter(
            Certificate::organisation_id.eq(ctx.organisation.id)
                & Certificate::application_id.eq(app_row.id)
                & Certificate::deleted_at.is_null(),
        )
        .order_by(Certificate::created_at.desc())
        .get()
        .await?;

    let correspondence = CorrespondenceItem::query()
        .filter(
            CorrespondenceItem::organisation_id.eq(ctx.organisation.id)
                & CorrespondenceItem::application_id.eq(app_row.id),
        )
        .order_by(CorrespondenceItem::created_at.desc())
        .get()
        .await?;

    let form_responses = FormResponse::query()
        .filter(
            FormResponse::organisation_id.eq(ctx.organisation.id)
                & FormResponse::application_id.eq(Some(app_row.id))
                & FormResponse::deleted_at.is_null(),
        )
        .get()
        .await?;

    let next_actions: Vec<serde_json::Value> = app_row
        .status
        .next_actions()
        .iter()
        .map(|(code, label, _)| json!({ "action": code, "label": label }))
        .collect();

    Ok(inertia::render(
        "staff/ApplicationShow",
        props! {
            application => json!({
                "id": app_row.id.to_string(),
                "reference": app_row.reference,
                "applicantName": unseal_field(&app_row.applicant_name),
                "status": app_row.status.as_str(),
                "statusLabel": app_row.status.label(),
                "priority": format!("{:?}", app_row.priority).to_lowercase(),
                "currentAssigneeUserId": app_row.current_assignee_user_id.map(|u| u.to_string()),
                "currentAssigneeName": app_row.current_assignee_user_id.and_then(|u| users_map.get(&u).cloned()),
                "intake": app_row.intake,
                "submittedAt": app_row.submitted_at.map(|t| t.to_string()),
                "decidedAt": app_row.decided_at.map(|t| t.to_string()),
                "nextActions": next_actions,
            }),
            staffOptions => staff_options,
            history => history.into_iter().map(|h| json!({
                "id": h.id.to_string(),
                "fromStatus": h.from_status.map(|s| s.label()),
                "toStatus": h.to_status.label(),
                "action": h.action,
                "actorName": h.actor_user_id.and_then(|u| users_map.get(&u).cloned()),
                "note": h.note,
                "createdAt": h.created_at.to_string(),
            })).collect::<Vec<_>>(),
            notes => notes.into_iter().map(|n| json!({
                "id": n.id.to_string(),
                "body": unseal_field(&n.body),
                "visibility": n.visibility,
                "authorName": n.author_user_id.and_then(|u| users_map.get(&u).cloned()),
                "createdAt": n.created_at.map(|t| t.to_string()),
            })).collect::<Vec<_>>(),
            evidence => evidence_items.into_iter().map(|e| json!({
                "id": e.id.to_string(),
                "fileName": e.file_name,
                "sizeBytes": e.size_bytes,
                "status": format!("{:?}", e.status).to_lowercase(),
                "classification": e.classification,
                "receiptChannel": e.receipt_channel,
                "receivedOn": e.received_on,
                "scanResult": e.scan_result,
                "createdAt": e.created_at.map(|t| t.to_string()),
            })).collect::<Vec<_>>(),
            evidenceRequests => evidence_requests.into_iter().map(|r| json!({
                "id": r.id.to_string(),
                "description": r.description,
                "status": r.status,
                "dueAt": r.due_at.map(|t| t.to_string()),
                "createdAt": r.created_at.map(|t| t.to_string()),
            })).collect::<Vec<_>>(),
            familyLinks => family_links.into_iter().map(|f| json!({
                "id": f.id.to_string(),
                "relationship": f.relationship,
                "relativeName": unseal_field(&f.relative_name),
                "community": f.community.as_deref().map(unseal_field),
                "notes": f.notes.as_deref().map(unseal_field),
                "relativeDeceased": f.relative_deceased,
                "status": format!("{:?}", f.status).to_lowercase(),
            })).collect::<Vec<_>>(),
            reviews => reviews_json,
            decisions => decisions_json,
            certificates => certificates.into_iter().map(|c| json!({
                "id": c.id.to_string(),
                "reference": c.reference,
                "status": format!("{:?}", c.status).to_lowercase(),
                "verificationCode": c.verification_code,
                "signedAt": c.signed_at.map(|t| t.to_string()),
                "revokedAt": c.revoked_at.map(|t| t.to_string()),
                "revokedReason": c.revoked_reason,
            })).collect::<Vec<_>>(),
            correspondence => correspondence.into_iter().map(|c| json!({
                "id": c.id.to_string(),
                "kind": format!("{:?}", c.kind).to_lowercase(),
                "channel": format!("{:?}", c.channel).to_lowercase(),
                "status": format!("{:?}", c.status).to_lowercase(),
                "subject": c.rendered_subject.unwrap_or(c.subject_template),
                "body": c.rendered_body.unwrap_or(c.body_template),
                "recipientEmail": c.recipient_email,
                "sentAt": c.sent_at.map(|t| t.to_string()),
            })).collect::<Vec<_>>(),
            formResponses => form_responses.into_iter().map(|r| json!({
                "id": r.id.to_string(),
                "answers": r.answers,
                "respondentName": r.respondent_name,
                "submittedAt": r.submitted_at.to_string(),
            })).collect::<Vec<_>>(),
        },
    ))
}

#[laravel::input]
#[validate(authenticated)]
pub struct UpdateApplicationInput {
    pub applicant_name: Option<String>,
    pub priority: Option<String>,
    pub community_connection: Option<String>,
    pub contact_phone: Option<String>,
    pub assignee_user_id: Option<String>,
    pub transition_action: Option<String>,
    pub transition_note: Option<String>,
}

pub async fn update_case(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    input: ValidRequest<UpdateApplicationInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };

    let Some(mut app_row) = Application::query()
        .filter(
            Application::id.eq(id)
                & Application::organisation_id.eq(ctx.organisation.id)
                & Application::deleted_at.is_null(),
        )
        .first()
        .await?
    else {
        return Err(abort_status(
            StatusCode::FORBIDDEN,
            "Application not found or inaccessible.",
        ));
    };

    if !ctx.can_read_application(&app_row).await? {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised for this case."));
    }

    if let Some(ref action) = form.transition_action {
        if !ctx.can_any(&["application:update-intake", "application:assign"]) {
            return Err(abort_status(
                StatusCode::FORBIDDEN,
                "Not authorised to progress case stage.",
            ));
        }
        let Some(next) = app_row.status.transition(action) else {
            return Ok(Redirect::back().with("error", "That stage change is not available from the current state."));
        };
        let prev = app_row.status;
        let submitted_at = if next == ApplicationStatus::Submitted && app_row.submitted_at.is_none() {
            Some(now_ts())
        } else {
            app_row.submitted_at
        };
        let closed_at = if next == ApplicationStatus::Closed {
            Some(now_ts())
        } else {
            app_row.closed_at
        };
        let withdrawn_at = if next == ApplicationStatus::Withdrawn {
            Some(now_ts())
        } else {
            app_row.withdrawn_at
        };
        update!(app_row {
            status: next,
            submitted_at,
            closed_at,
            withdrawn_at,
        })
        .await?;

        create!(ApplicationStatusHistory {
            organisation_id: ctx.organisation.id,
            application_id: app_row.id,
            from_status: Some(prev),
            to_status: next,
            action: action.clone(),
            actor_user_id: Some(user.id),
            note: form.transition_note.clone(),
            created_at: laravel::now(),
        })
        .await?;

        record_audit(AuditInput {
            organisation_id: Some(ctx.organisation.id),
            actor_user_id: Some(user.id),
            acting_role: ctx.primary_role(),
            action: "application.stage_changed",
            resource_type: "application",
            resource_id: Some(app_row.id.to_string()),
            result: AuditResult::Success,
            reason: None,
            before_meta: Some(json!({ "status": prev.as_str() })),
            after_meta: Some(json!({ "status": next.as_str() })),
        })
        .await?;
        return Ok(Redirect::to(format!("/applications/{}", app_row.id))
            .with("status", format!("Case stage updated to {}.", next.label())));
    }

    if let Some(ref assignee_raw) = form.assignee_user_id {
        if !ctx.can("application:assign") && assignee_raw != &user.id.to_string() {
            return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised to assign cases."));
        }
        let target_uid = if assignee_raw.is_empty() {
            None
        } else {
            assignee_raw.parse::<Uuid>().ok()
        };
        update!(app_row {
            current_assignee_user_id: target_uid
        })
        .await?;
        if let Some(uid) = target_uid {
            let _ = create!(ApplicationAssignment {
                organisation_id: ctx.organisation.id,
                application_id: app_row.id,
                assignee_user_id: uid,
                assigned_by_user_id: Some(user.id),
                status: "active",
                assigned_at: laravel::now(),
            })
            .await;
        }
        return Ok(Redirect::to(format!("/applications/{}", app_row.id)).with("status", "Case assignment updated."));
    }

    if !ctx.can("application:update-intake") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised to edit intake."));
    }

    let org_str = ctx.organisation.id.to_string();
    let mut intake = app_row.intake.clone().unwrap_or_else(|| json!({}));
    if let Some(cc) = form.community_connection {
        intake["communityConnection"] = json!(cc);
    }
    if let Some(phone) = form.contact_phone {
        intake["contactPhone"] = json!(phone);
    }

    let new_priority = match form.priority.as_deref() {
        Some("low") => ApplicationPriority::Low,
        Some("high") => ApplicationPriority::High,
        Some("normal") => ApplicationPriority::Normal,
        _ => app_row.priority,
    };

    if let Some(name) = form.applicant_name.filter(|s| !s.trim().is_empty()) {
        update!(app_row {
            applicant_name: seal_field(&name)?,
            applicant_name_bidx: Some(blind_index(&org_str, "applicant_name", &name)),
            applicant_name_tokens: Some(blind_index_tokens(&org_str, "applicant_name_token", &name)),
            priority: new_priority,
            intake: Some(intake),
        })
        .await?;
    } else {
        update!(app_row {
            priority: new_priority,
            intake: Some(intake),
        })
        .await?;
    }

    Ok(Redirect::to(format!("/applications/{}", app_row.id)).with("status", "Intake details saved."))
}

#[laravel::input]
#[validate(authenticated)]
pub struct AddNoteInput {
    #[validate(required, max_length(4000))]
    pub body: String,
    pub visibility: Option<String>,
}

pub async fn add_note(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    input: ValidRequest<AddNoteInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    let Some(app_row) = Application::query()
        .filter(Application::id.eq(id) & Application::organisation_id.eq(ctx.organisation.id))
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Application not found."));
    };
    if !ctx.can_read_application(&app_row).await? {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }

    let visibility = if form.visibility.as_deref() == Some("shared") {
        "shared"
    } else {
        "staff"
    };

    create!(ApplicationNote {
        organisation_id: ctx.organisation.id,
        application_id: app_row.id,
        author_user_id: Some(user.id),
        body: seal_field(&form.body)?,
        visibility,
    })
    .await?;

    Ok(Redirect::to(format!("/applications/{}", app_row.id)).with("status", "Case note recorded."))
}

#[laravel::input]
#[validate(authenticated)]
pub struct CreateEvidenceRequestInput {
    #[validate(required, max_length(2000))]
    pub description: String,
}

pub async fn create_evidence_request(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    input: ValidRequest<CreateEvidenceRequestInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("evidence:request") {
        return Err(abort_status(
            StatusCode::FORBIDDEN,
            "Not authorised to request evidence.",
        ));
    }
    let Some(app_row) = Application::query()
        .filter(Application::id.eq(id) & Application::organisation_id.eq(ctx.organisation.id))
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Application not found."));
    };

    let req = create!(EvidenceRequest {
        organisation_id: ctx.organisation.id,
        application_id: app_row.id,
        requested_by_user_id: Some(user.id),
        description: form.description.clone(),
        status: "open",
    })
    .await?;

    let _ = create!(CorrespondenceItem {
        organisation_id: ctx.organisation.id,
        application_id: app_row.id,
        kind: crate::enums::CorrespondenceKind::EvidenceRequest,
        channel: crate::enums::CorrespondenceChannel::Email,
        status: crate::enums::CorrespondenceStatus::Draft,
        subject_template: format!("Supporting information request for {}", app_row.reference),
        body_template: form.description,
        evidence_request_id: Some(req.id),
        created_by_user_id: Some(user.id),
    })
    .await;

    Ok(Redirect::to(format!("/applications/{}", app_row.id)).with("status", "Evidence request recorded."))
}

#[laravel::input]
#[validate(authenticated)]
pub struct StaffUploadEvidenceInput {
    #[validate(required, max_length(240))]
    pub file_name: String,
    #[validate(required)]
    pub content_base64: String,
    pub declared_content_type: Option<String>,
    pub receipt_channel: Option<String>,
    pub received_on: Option<String>,
}

pub async fn upload_evidence_on_behalf(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    input: ValidRequest<StaffUploadEvidenceInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("evidence:upload-on-behalf") {
        return Err(abort_status(
            StatusCode::FORBIDDEN,
            "Not authorised to upload evidence.",
        ));
    }
    let Some(app_row) = Application::query()
        .filter(Application::id.eq(id) & Application::organisation_id.eq(ctx.organisation.id))
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Application not found."));
    };

    let bytes = base64::engine::general_purpose::STANDARD
        .decode(form.content_base64.trim())
        .map_err(|_| abort_status(StatusCode::BAD_REQUEST, "Invalid file payload."))?;

    let mut ev = create!(Evidence {
        organisation_id: ctx.organisation.id,
        application_id: Some(app_row.id),
        uploaded_by_user_id: Some(user.id),
        receipt_channel: form.receipt_channel.or_else(|| Some("in_person".to_owned())),
        received_on: form.received_on,
        file_name: form.file_name,
        declared_content_type: form
            .declared_content_type
            .unwrap_or_else(|| "application/pdf".to_owned()),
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

    ScanEvidenceJob {
        organisation_id: ctx.organisation.id,
        evidence_id: ev.id,
    }
    .dispatch()
    .await?;

    Ok(Redirect::to(format!("/applications/{}", app_row.id))
        .with("status", "Supporting evidence received and queued for safety scanning."))
}

pub async fn download_evidence(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    request: Request,
) -> laravel::Result<Response> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("evidence:download") {
        return Err(abort_status(
            StatusCode::FORBIDDEN,
            "Not authorised to download evidence.",
        ));
    }
    let Some(item) = Evidence::query()
        .filter(
            Evidence::id.eq(id) & Evidence::organisation_id.eq(ctx.organisation.id) & Evidence::deleted_at.is_null(),
        )
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Evidence not found."));
    };

    // Fail-secure quarantine invariant: only malware-scanned clean objects may be served.
    if item.status != EvidenceStatus::Clean {
        return Err(abort_status(
            StatusCode::FORBIDDEN,
            "Evidence is quarantined and cannot be downloaded until verified clean.",
        ));
    }
    let Some(clean_key) = item.evidence_key.as_deref() else {
        return Err(abort_status(StatusCode::FORBIDDEN, "Evidence object unavailable."));
    };
    let bytes = storage::get(clean_key).await?;
    let content_type = item.detected_content_type.unwrap_or(item.declared_content_type);

    record_audit(AuditInput {
        organisation_id: Some(ctx.organisation.id),
        actor_user_id: Some(user.id),
        acting_role: ctx.primary_role(),
        action: "evidence.downloaded",
        resource_type: "evidence",
        resource_id: Some(item.id.to_string()),
        result: AuditResult::Success,
        reason: None,
        before_meta: None,
        after_meta: None,
    })
    .await?;

    let mut resp = bytes.into_response();
    resp.headers_mut().insert(
        "Content-Type",
        HeaderValue::from_str(&content_type).unwrap_or_else(|_| HeaderValue::from_static("application/octet-stream")),
    );
    resp.headers_mut().insert(
        "Content-Disposition",
        HeaderValue::from_str(&format!(
            "attachment; filename=\"{}\"",
            item.file_name.replace('"', "_")
        ))
        .unwrap_or_else(|_| HeaderValue::from_static("attachment")),
    );
    Ok(resp)
}

#[laravel::input]
#[validate(authenticated)]
pub struct ClassifyEvidenceInput {
    #[validate(required, max_length(120))]
    pub classification: String,
}

pub async fn classify_evidence(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    input: ValidRequest<ClassifyEvidenceInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("evidence:classify") {
        return Err(abort_status(
            StatusCode::FORBIDDEN,
            "Not authorised to classify evidence.",
        ));
    }
    let Some(mut item) = Evidence::query()
        .filter(Evidence::id.eq(id) & Evidence::organisation_id.eq(ctx.organisation.id))
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Evidence not found."));
    };

    update!(item {
        classification: Some(form.classification),
        classified_by_user_id: Some(user.id),
        classified_at: Some(laravel::now()),
    })
    .await?;

    Ok(Redirect::back().with("status", "Evidence classification saved."))
}

#[laravel::input]
#[validate(authenticated)]
pub struct FamilyLinkInput {
    #[validate(required, max_length(120))]
    pub relationship: String,
    #[validate(required, max_length(200))]
    pub relative_name: String,
    pub community: Option<String>,
    pub notes: Option<String>,
    #[serde(default)]
    pub relative_deceased: bool,
}

pub async fn store_family_link(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    input: ValidRequest<FamilyLinkInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can_any(&["family-link:request", "family-link:approve"]) {
        return Err(abort_status(
            StatusCode::FORBIDDEN,
            "Not authorised to record family links.",
        ));
    }
    let Some(app_row) = Application::query()
        .filter(Application::id.eq(id) & Application::organisation_id.eq(ctx.organisation.id))
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Application not found."));
    };

    create!(FamilyLink {
        organisation_id: ctx.organisation.id,
        application_id: app_row.id,
        requested_by_user_id: Some(user.id),
        relationship: form.relationship,
        relative_name: seal_field(&form.relative_name)?,
        community: form.community.as_deref().map(seal_field).transpose()?,
        notes: form.notes.as_deref().map(seal_field).transpose()?,
        relative_deceased: form.relative_deceased,
        status: FamilyLinkStatus::Requested,
    })
    .await?;

    Ok(Redirect::to(format!("/applications/{}", app_row.id)).with("status", "Family link recorded."))
}

#[laravel::input]
#[validate(authenticated)]
pub struct DecideFamilyLinkInput {
    #[validate(required)]
    pub status: String,
    pub decision_note: Option<String>,
}

pub async fn update_family_link(
    Authenticated(user): Authenticated<User>,
    Params((_app_id, link_id)): Params<(Uuid, Uuid)>,
    input: ValidRequest<DecideFamilyLinkInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("family-link:approve") {
        return Err(abort_status(
            StatusCode::FORBIDDEN,
            "Not authorised to approve family links.",
        ));
    }
    let Some(mut link) = FamilyLink::query()
        .filter(FamilyLink::id.eq(link_id) & FamilyLink::organisation_id.eq(ctx.organisation.id))
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Family link not found."));
    };

    let status = match form.status.as_str() {
        "approved" => FamilyLinkStatus::Approved,
        "disputed" => FamilyLinkStatus::Disputed,
        "withdrawn" => FamilyLinkStatus::Withdrawn,
        _ => FamilyLinkStatus::Requested,
    };

    update!(link {
        status,
        decided_by_user_id: Some(user.id),
        decided_at: Some(laravel::now()),
        decision_note: form.decision_note.as_deref().map(seal_field).transpose()?,
    })
    .await?;

    Ok(Redirect::back().with("status", "Family link status updated."))
}

#[laravel::input]
#[validate(authenticated)]
pub struct CreateReviewInput {
    #[validate(required, max_length(8000))]
    pub content: String,
}

pub async fn store_review(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    input: ValidRequest<CreateReviewInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("review:create") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised to record reviews."));
    }
    let Some(app_row) = Application::query()
        .filter(Application::id.eq(id) & Application::organisation_id.eq(ctx.organisation.id))
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Application not found."));
    };

    create!(Review {
        organisation_id: ctx.organisation.id,
        application_id: app_row.id,
        reviewer_user_id: Some(user.id),
        status: ReviewStatus::Draft,
        content: form.content,
    })
    .await?;

    Ok(Redirect::to(format!("/applications/{}", app_row.id)).with("status", "Draft review saved."))
}

#[laravel::input]
#[validate(authenticated)]
pub struct UpdateReviewInput {
    pub action: String,
    pub content: Option<String>,
}

pub async fn update_review(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    input: ValidRequest<UpdateReviewInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    let Some(mut rev) = Review::query()
        .filter(Review::id.eq(id) & Review::organisation_id.eq(ctx.organisation.id))
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Review not found."));
    };

    match form.action.as_str() {
        "finalise" => {
            if !ctx.can("review:finalise") {
                return Err(abort_status(
                    StatusCode::FORBIDDEN,
                    "Not authorised to finalise reviews.",
                ));
            }
            update!(rev {
                status: ReviewStatus::Finalised,
                finalised_at: Some(laravel::now()),
                finalised_by_user_id: Some(user.id),
            })
            .await?;
        }
        "reopen" => {
            if !ctx.can("review:finalise") {
                return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised to reopen reviews."));
            }
            update!(rev {
                status: ReviewStatus::Draft,
                reopened_at: Some(laravel::now()),
            })
            .await?;
        }
        _ => {
            if let Some(content) = form.content {
                update!(rev { content }).await?;
            }
        }
    }

    Ok(Redirect::back().with("status", "Review updated."))
}

#[laravel::input]
#[validate(authenticated)]
pub struct ProposeDecisionInput {
    #[validate(required)]
    pub proposed_outcome: String,
    pub rationale: Option<String>,
    pub meeting_id: Option<String>,
}

pub async fn propose_decision(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    input: ValidRequest<ProposeDecisionInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("decision:propose") {
        return Err(abort_status(
            StatusCode::FORBIDDEN,
            "Not authorised to propose decisions.",
        ));
    }
    let Some(app_row) = Application::query()
        .filter(Application::id.eq(id) & Application::organisation_id.eq(ctx.organisation.id))
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Application not found."));
    };

    let outcome = parse_outcome(&form.proposed_outcome)
        .ok_or_else(|| abort_status(StatusCode::BAD_REQUEST, "Invalid decision outcome."))?;
    let meeting_id = form
        .meeting_id
        .as_deref()
        .filter(|s| !s.is_empty())
        .and_then(|s| s.parse::<Uuid>().ok());

    create!(Decision {
        organisation_id: ctx.organisation.id,
        application_id: app_row.id,
        meeting_id,
        proposed_by_user_id: Some(user.id),
        proposed_outcome: outcome,
        rationale: form.rationale,
        status: DecisionStatus::Proposed,
    })
    .await?;

    Ok(Redirect::back().with("status", "Committee decision proposed."))
}

#[laravel::input]
#[validate(authenticated)]
pub struct UpdateDecisionInput {
    #[validate(required)]
    pub action: String,
    pub choice: Option<String>,
    pub final_outcome: Option<String>,
    pub note: Option<String>,
}

pub async fn update_decision(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    input: ValidRequest<UpdateDecisionInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    let Some(mut dec) = Decision::query()
        .filter(Decision::id.eq(id) & Decision::organisation_id.eq(ctx.organisation.id))
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Decision not found."));
    };

    // Enforce conflict-of-interest recusal guard.
    let active_conflict = ConflictDeclaration::query()
        .filter(
            ConflictDeclaration::organisation_id.eq(ctx.organisation.id)
                & ConflictDeclaration::application_id.eq(dec.application_id)
                & ConflictDeclaration::declared_by_user_id.eq(user.id)
                & ConflictDeclaration::status.ne(ConflictStatus::Cleared),
        )
        .first()
        .await?
        .is_some();
    if active_conflict {
        return Ok(Redirect::back().with(
            "error",
            "You have an uncleared conflict of interest on this case and cannot vote or finalise.",
        ));
    }

    match form.action.as_str() {
        "vote" => {
            if !ctx.can("decision:vote") {
                return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised to vote."));
            }
            if dec.status != DecisionStatus::Proposed {
                return Ok(Redirect::back().with("error", "Voting is closed on finalised decisions."));
            }
            let choice = match form.choice.as_deref() {
                Some("for") => VoteChoice::For,
                Some("against") => VoteChoice::Against,
                Some("abstain") => VoteChoice::Abstain,
                _ => return Ok(Redirect::back().with("error", "Choose for, against, or abstain.")),
            };
            match DecisionVote::query()
                .filter(DecisionVote::decision_id.eq(dec.id) & DecisionVote::voter_user_id.eq(user.id))
                .first()
                .await?
            {
                Some(mut existing) => {
                    update!(existing {
                        choice,
                        note: form.note
                    })
                    .await?;
                }
                None => {
                    create!(DecisionVote {
                        organisation_id: ctx.organisation.id,
                        decision_id: dec.id,
                        voter_user_id: user.id,
                        choice,
                        note: form.note,
                    })
                    .await?;
                }
            }
            Ok(Redirect::back().with("status", "Committee vote recorded."))
        }
        "finalise" => {
            if !ctx.can("decision:finalise") {
                return Err(abort_status(
                    StatusCode::FORBIDDEN,
                    "Not authorised to finalise decisions.",
                ));
            }
            let outcome = form
                .final_outcome
                .as_deref()
                .and_then(parse_outcome)
                .unwrap_or(dec.proposed_outcome);

            update!(dec {
                status: DecisionStatus::Finalised,
                final_outcome: Some(outcome),
                finalised_by_user_id: Some(user.id),
                finalised_at: Some(laravel::now()),
            })
            .await?;

            if let Some(mut app_row) = Application::query()
                .filter(Application::id.eq(dec.application_id) & Application::organisation_id.eq(ctx.organisation.id))
                .first()
                .await?
            {
                let prev = app_row.status;
                update!(app_row {
                    status: ApplicationStatus::Decided,
                    decided_at: Some(laravel::now()),
                })
                .await?;
                create!(ApplicationStatusHistory {
                    organisation_id: ctx.organisation.id,
                    application_id: app_row.id,
                    from_status: Some(prev),
                    to_status: ApplicationStatus::Decided,
                    action: "decision_finalised",
                    actor_user_id: Some(user.id),
                    created_at: laravel::now(),
                })
                .await?;
            }

            record_audit(AuditInput {
                organisation_id: Some(ctx.organisation.id),
                actor_user_id: Some(user.id),
                acting_role: ctx.primary_role(),
                action: "decision.finalised",
                resource_type: "decision",
                resource_id: Some(dec.id.to_string()),
                result: AuditResult::Success,
                reason: None,
                before_meta: None,
                after_meta: Some(json!({ "outcome": outcome.as_str() })),
            })
            .await?;

            // Emit outbound webhook deliveries for active subscribers.
            emit_org_webhook(
                ctx.organisation.id,
                "decision.finalised",
                json!({
                    "event": "decision.finalised",
                    "decisionId": dec.id.to_string(),
                    "applicationId": dec.application_id.to_string(),
                    "outcome": outcome.as_str(),
                }),
            )
            .await?;

            Ok(Redirect::back().with("status", "Human committee decision finalised."))
        }
        _ => Ok(Redirect::back().with("error", "Unknown decision action.")),
    }
}

pub async fn emit_org_webhook(org_id: Uuid, event_name: &str, payload: serde_json::Value) -> laravel::Result<()> {
    let endpoints = WebhookEndpoint::query()
        .filter(
            WebhookEndpoint::organisation_id.eq(org_id)
                & WebhookEndpoint::active.eq(true)
                & WebhookEndpoint::deleted_at.is_null(),
        )
        .get()
        .await?;
    for ep in endpoints {
        let subscribed = ep.events.as_array().is_some_and(|arr| {
            arr.iter()
                .any(|v| v.as_str() == Some(event_name) || v.as_str() == Some("*"))
        });
        if subscribed {
            let delivery = create!(WebhookDelivery {
                organisation_id: org_id,
                endpoint_id: ep.id,
                event: event_name,
                payload: payload.clone(),
                status: "pending",
            })
            .await?;
            let _ = DeliverWebhookJob {
                organisation_id: org_id,
                delivery_id: delivery.id,
            }
            .dispatch()
            .await;
        }
    }
    Ok(())
}

fn parse_outcome(s: &str) -> Option<DecisionOutcome> {
    match s {
        "confirmed" => Some(DecisionOutcome::Confirmed),
        "not_confirmed" => Some(DecisionOutcome::NotConfirmed),
        "deferred" => Some(DecisionOutcome::Deferred),
        _ => None,
    }
}

pub async fn load_org_users_map(org_id: Uuid) -> laravel::Result<HashMap<Uuid, String>> {
    let memberships = Membership::query()
        .filter(Membership::organisation_id.eq(org_id) & Membership::status.eq(MembershipStatus::Active))
        .get()
        .await?;
    let user_ids: Vec<Uuid> = memberships.into_iter().map(|m| m.user_id).collect();
    if user_ids.is_empty() {
        return Ok(HashMap::new());
    }
    let users = User::query().filter(User::id.is_in(user_ids)).get().await?;
    Ok(users.into_iter().map(|u| (u.id, u.name)).collect())
}
