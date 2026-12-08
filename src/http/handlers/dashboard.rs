use laravel::http::{Json, Request, StatusCode};
use laravel::inertia::{self, Page, props};
use laravel::model::{create, update};
use laravel::prelude::*;
use laravel::validation::ValidRequest;
use serde_json::json;

use crate::enums::{ApplicationStatus, BoardTaskStatus, EvidenceStatus, MeetingStatus};
use crate::models::{Application, Decision, Evidence, Meeting, Review, Task, User, UserDashboardLayout};
use crate::support::tenancy::{abort_status, resolve_tenant};

const DEFAULT_WIDGET_ORDER: &[&str] = &["attention", "pipeline", "evidence", "governance", "meetings", "tasks"];

async fn compute_stats(org_id: laravel::str::Uuid) -> laravel::Result<serde_json::Value> {
    let apps = Application::query()
        .filter(Application::organisation_id.eq(org_id) & Application::deleted_at.is_null())
        .get()
        .await?;

    let mut by_status = serde_json::Map::new();
    for status in [
        ApplicationStatus::Draft,
        ApplicationStatus::Submitted,
        ApplicationStatus::IntakeReview,
        ApplicationStatus::AwaitingEvidence,
        ApplicationStatus::InReview,
        ApplicationStatus::ReadyForCommittee,
        ApplicationStatus::InCommittee,
        ApplicationStatus::Decided,
        ApplicationStatus::Withdrawn,
        ApplicationStatus::Closed,
    ] {
        let count = apps.iter().filter(|a| a.status == status).count();
        by_status.insert(status.as_str().to_owned(), json!(count));
    }

    let needs_attention = apps
        .iter()
        .filter(|a| {
            matches!(
                a.status,
                ApplicationStatus::Submitted
                    | ApplicationStatus::IntakeReview
                    | ApplicationStatus::AwaitingEvidence
                    | ApplicationStatus::ReadyForCommittee
            )
        })
        .count();

    let now = crate::support::crypto::now_ts();
    let meetings = Meeting::query()
        .filter(Meeting::organisation_id.eq(org_id) & Meeting::deleted_at.is_null())
        .get()
        .await?;
    let upcoming_meetings = meetings
        .iter()
        .filter(|m| m.status == MeetingStatus::Scheduled && m.scheduled_start >= now)
        .count();

    let tasks = Task::query()
        .filter(Task::organisation_id.eq(org_id) & Task::deleted_at.is_null())
        .get()
        .await?;
    let mut tasks_by_col = serde_json::Map::new();
    for col in [
        BoardTaskStatus::Todo,
        BoardTaskStatus::InProgress,
        BoardTaskStatus::Blocked,
        BoardTaskStatus::Done,
    ] {
        let count = tasks.iter().filter(|t| t.status == col).count();
        tasks_by_col.insert(col.as_str().to_owned(), json!(count));
    }
    let overdue_tasks = tasks
        .iter()
        .filter(|t| t.status != BoardTaskStatus::Done && t.due_at.is_some_and(|d| d < now))
        .count();

    let evidence = Evidence::query()
        .filter(Evidence::organisation_id.eq(org_id) & Evidence::deleted_at.is_null())
        .get()
        .await?;
    let quarantined_evidence = evidence
        .iter()
        .filter(|e| e.status == EvidenceStatus::Quarantined || e.status == EvidenceStatus::Pending)
        .count();
    let clean_evidence = evidence.iter().filter(|e| e.status == EvidenceStatus::Clean).count();

    let reviews_count = Review::query()
        .filter(Review::organisation_id.eq(org_id) & Review::deleted_at.is_null())
        .count()
        .await?;
    let decisions_count = Decision::query()
        .filter(Decision::organisation_id.eq(org_id) & Decision::deleted_at.is_null())
        .count()
        .await?;

    Ok(json!({
        "totalApplications": apps.len(),
        "needsAttention": needs_attention,
        "upcomingMeetings": upcoming_meetings,
        "overdueTasks": overdue_tasks,
        "pipeline": by_status,
        "tasksByColumn": tasks_by_col,
        "evidenceQueue": {
            "quarantined": quarantined_evidence,
            "clean": clean_evidence,
            "total": evidence.len(),
        },
        "governance": {
            "reviews": reviews_count,
            "decisions": decisions_count,
        },
    }))
}

pub async fn show(Authenticated(user): Authenticated<User>, request: Request) -> laravel::Result<Page> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };

    let stats = compute_stats(ctx.organisation.id).await?;
    let layout = UserDashboardLayout::query()
        .filter(UserDashboardLayout::organisation_id.eq(ctx.organisation.id) & UserDashboardLayout::user_id.eq(user.id))
        .first()
        .await?;

    let widget_order: Vec<String> = layout
        .and_then(|l| serde_json::from_value(l.widget_order).ok())
        .unwrap_or_else(|| DEFAULT_WIDGET_ORDER.iter().map(|s| (*s).to_owned()).collect());

    Ok(inertia::render(
        "staff/Dashboard",
        props! {
            stats,
            widgetOrder => widget_order,
        },
    ))
}

pub async fn api_stats(
    Authenticated(user): Authenticated<User>,
    request: Request,
) -> laravel::Result<Json<serde_json::Value>> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    Ok(Json(compute_stats(ctx.organisation.id).await?))
}

#[laravel::input]
#[validate(authenticated)]
pub struct UpdateLayoutInput {
    pub widget_order: Vec<String>,
}

pub async fn update_layout(
    Authenticated(user): Authenticated<User>,
    input: ValidRequest<UpdateLayoutInput>,
) -> laravel::Result<Json<serde_json::Value>> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };

    let order_json = json!(form.widget_order);
    match UserDashboardLayout::query()
        .filter(UserDashboardLayout::organisation_id.eq(ctx.organisation.id) & UserDashboardLayout::user_id.eq(user.id))
        .first()
        .await?
    {
        Some(mut existing) => {
            update!(existing {
                widget_order: order_json
            })
            .await?;
        }
        None => {
            create!(UserDashboardLayout {
                organisation_id: ctx.organisation.id,
                user_id: user.id,
                widget_order: order_json,
            })
            .await?;
        }
    }

    Ok(Json(json!({ "ok": true })))
}
