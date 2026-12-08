use laravel::http::{Request, StatusCode};
use laravel::inertia::{self, Page, props};
use laravel::model::{create, update};
use laravel::prelude::*;
use laravel::str::Uuid;
use laravel::validation::ValidRequest;
use serde_json::json;

use crate::enums::{BoardTaskPriority, BoardTaskStatus};
use crate::http::handlers::applications::load_org_users_map;
use crate::models::{Task, User};
use crate::support::tenancy::{abort_status, resolve_tenant};

pub async fn index(Authenticated(user): Authenticated<User>, request: Request) -> laravel::Result<Page> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };

    let tasks = Task::query()
        .filter(Task::organisation_id.eq(ctx.organisation.id) & Task::deleted_at.is_null())
        .order_by(Task::position.asc())
        .order_by(Task::created_at.desc())
        .get()
        .await?;
    let users_map = load_org_users_map(ctx.organisation.id).await?;

    Ok(inertia::render(
        "staff/Board",
        props! {
            tasks => tasks.into_iter().map(|t| json!({
                "id": t.id.to_string(),
                "title": t.title,
                "description": t.description,
                "status": t.status.as_str(),
                "priority": format!("{:?}", t.priority).to_lowercase(),
                "position": t.position,
                "assigneeName": t.assignee_user_id.and_then(|u| users_map.get(&u).cloned()),
                "dueAt": t.due_at.map(|d| d.to_string()),
            })).collect::<Vec<_>>(),
        },
    ))
}

#[laravel::input]
#[validate(authenticated)]
pub struct CreateTaskInput {
    #[validate(required, max_length(200))]
    pub title: String,
    pub description: Option<String>,
    pub priority: Option<String>,
    pub status: Option<String>,
}

pub async fn store(
    Authenticated(user): Authenticated<User>,
    input: ValidRequest<CreateTaskInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };

    let status = parse_task_status(form.status.as_deref()).unwrap_or(BoardTaskStatus::Todo);
    let priority = match form.priority.as_deref() {
        Some("low") => BoardTaskPriority::Low,
        Some("high") => BoardTaskPriority::High,
        Some("urgent") => BoardTaskPriority::Urgent,
        _ => BoardTaskPriority::Normal,
    };

    create!(Task {
        organisation_id: ctx.organisation.id,
        title: form.title,
        description: form.description,
        status,
        priority,
        created_by_user_id: Some(user.id),
    })
    .await?;

    Ok(Redirect::to("/board").with("status", "Task added to board."))
}

#[laravel::input]
#[validate(authenticated)]
pub struct MoveTaskInput {
    #[validate(required)]
    pub status: String,
}

pub async fn move_task(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    input: ValidRequest<MoveTaskInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    let Some(mut task) = Task::query()
        .filter(Task::id.eq(id) & Task::organisation_id.eq(ctx.organisation.id))
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Task not found."));
    };
    let Some(next_status) = parse_task_status(Some(&form.status)) else {
        return Ok(Redirect::back().with("error", "Invalid task column."));
    };
    update!(task { status: next_status }).await?;
    Ok(Redirect::to("/board").with("status", "Task moved."))
}

pub async fn destroy(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    request: Request,
) -> laravel::Result<Redirect> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if let Some(mut task) = Task::query()
        .filter(Task::id.eq(id) & Task::organisation_id.eq(ctx.organisation.id))
        .first()
        .await?
    {
        update!(task {
            deleted_at: Some(laravel::now())
        })
        .await?;
    }
    Ok(Redirect::to("/board").with("status", "Task removed."))
}

fn parse_task_status(raw: Option<&str>) -> Option<BoardTaskStatus> {
    match raw? {
        "todo" => Some(BoardTaskStatus::Todo),
        "in_progress" => Some(BoardTaskStatus::InProgress),
        "blocked" => Some(BoardTaskStatus::Blocked),
        "done" => Some(BoardTaskStatus::Done),
        _ => None,
    }
}
