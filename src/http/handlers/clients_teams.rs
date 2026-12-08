use laravel::http::{Request, StatusCode};
use laravel::inertia::{self, Page, props};
use laravel::model::{create, update};
use laravel::prelude::*;
use laravel::str::Uuid;
use laravel::validation::ValidRequest;
use serde_json::json;

use crate::http::handlers::applications::load_org_users_map;
use crate::models::{Client, Group, GroupMembership, Team, TeamMembership, User};
use crate::support::tenancy::{abort_status, resolve_tenant};

pub async fn clients_index(Authenticated(user): Authenticated<User>, request: Request) -> laravel::Result<Page> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can_any(&["client:read-any", "client:read-assigned"]) {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised to view clients."));
    }

    let mut clients = Client::query()
        .filter(Client::organisation_id.eq(ctx.organisation.id) & Client::deleted_at.is_null())
        .order_by(Client::display_name.asc())
        .get()
        .await?;

    if !ctx.can("client:read-any") {
        clients.retain(|c| c.assigned_team_id.is_some_and(|tid| ctx.team_ids.contains(&tid)));
    }

    let teams = Team::query()
        .filter(Team::organisation_id.eq(ctx.organisation.id))
        .order_by(Team::name.asc())
        .get()
        .await?;

    Ok(inertia::render(
        "staff/ClientsIndex",
        props! {
            clients => clients.into_iter().map(|c| {
                let team_name = c.assigned_team_id.and_then(|tid| teams.iter().find(|t| t.id == tid).map(|t| t.name.clone()));
                json!({
                    "id": c.id.to_string(),
                    "displayName": c.display_name,
                    "contactEmail": c.contact_email,
                    "contactPhone": c.contact_phone,
                    "assignedTeamId": c.assigned_team_id.map(|u| u.to_string()),
                    "assignedTeamName": team_name,
                    "notes": c.notes,
                })
            }).collect::<Vec<_>>(),
            teams => teams.into_iter().map(|t| json!({
                "id": t.id.to_string(),
                "name": t.name,
            })).collect::<Vec<_>>(),
            canCreate => ctx.can("client:create"),
            canAssignTeam => ctx.can("client:assign-team"),
        },
    ))
}

#[laravel::input]
#[validate(authenticated)]
pub struct CreateClientInput {
    #[validate(required, max_length(200))]
    pub display_name: String,
    pub contact_email: Option<String>,
    pub contact_phone: Option<String>,
    pub assigned_team_id: Option<String>,
    pub notes: Option<String>,
}

pub async fn clients_store(
    Authenticated(user): Authenticated<User>,
    input: ValidRequest<CreateClientInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("client:create") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }
    let team_id = form
        .assigned_team_id
        .as_deref()
        .filter(|s| !s.is_empty())
        .and_then(|s| s.parse::<Uuid>().ok());

    create!(Client {
        organisation_id: ctx.organisation.id,
        display_name: form.display_name,
        contact_email: form.contact_email,
        contact_phone: form.contact_phone,
        assigned_team_id: team_id,
        notes: form.notes,
    })
    .await?;

    Ok(Redirect::to("/clients").with("status", "Client record created."))
}

#[laravel::input]
#[validate(authenticated)]
pub struct AssignClientTeamInput {
    pub assigned_team_id: Option<String>,
}

pub async fn clients_assign_team(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    input: ValidRequest<AssignClientTeamInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("client:assign-team") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }
    let Some(mut client) = Client::query()
        .filter(Client::id.eq(id) & Client::organisation_id.eq(ctx.organisation.id))
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Client not found."));
    };

    let team_id = form
        .assigned_team_id
        .as_deref()
        .filter(|s| !s.is_empty())
        .and_then(|s| s.parse::<Uuid>().ok());
    update!(client {
        assigned_team_id: team_id
    })
    .await?;
    Ok(Redirect::to("/clients").with("status", "Client team assignment updated."))
}

pub async fn teams_index(Authenticated(user): Authenticated<User>, request: Request) -> laravel::Result<Page> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    let users_map = load_org_users_map(ctx.organisation.id).await?;

    let teams = Team::query()
        .filter(Team::organisation_id.eq(ctx.organisation.id))
        .order_by(Team::name.asc())
        .get()
        .await?;
    let team_members = TeamMembership::query()
        .filter(TeamMembership::organisation_id.eq(ctx.organisation.id))
        .get()
        .await?;

    let groups = Group::query()
        .filter(Group::organisation_id.eq(ctx.organisation.id))
        .order_by(Group::name.asc())
        .get()
        .await?;
    let group_members = GroupMembership::query()
        .filter(GroupMembership::organisation_id.eq(ctx.organisation.id))
        .get()
        .await?;

    Ok(inertia::render(
        "staff/SettingsTeams",
        props! {
            teams => teams.into_iter().map(|t| {
                let members: Vec<serde_json::Value> = team_members
                    .iter()
                    .filter(|tm| tm.team_id == t.id)
                    .map(|tm| json!({
                        "userId": tm.user_id.to_string(),
                        "name": users_map.get(&tm.user_id).cloned().unwrap_or_default(),
                        "role": tm.role,
                    }))
                    .collect();
                json!({
                    "id": t.id.to_string(),
                    "name": t.name,
                    "slug": t.slug,
                    "description": t.description,
                    "members": members,
                })
            }).collect::<Vec<_>>(),
            groups => groups.into_iter().map(|g| {
                let members: Vec<serde_json::Value> = group_members
                    .iter()
                    .filter(|gm| gm.group_id == g.id)
                    .map(|gm| json!({
                        "userId": gm.user_id.to_string(),
                        "name": users_map.get(&gm.user_id).cloned().unwrap_or_default(),
                    }))
                    .collect();
                json!({
                    "id": g.id.to_string(),
                    "name": g.name,
                    "slug": g.slug,
                    "description": g.description,
                    "members": members,
                })
            }).collect::<Vec<_>>(),
            staffMembers => users_map.into_iter().map(|(uid, name)| json!({
                "id": uid.to_string(),
                "name": name,
            })).collect::<Vec<_>>(),
            canManage => ctx.can("team:manage"),
        },
    ))
}

#[laravel::input]
#[validate(authenticated)]
pub struct CreateTeamInput {
    #[validate(required, max_length(120))]
    pub name: String,
    pub description: Option<String>,
}

pub async fn teams_store(
    Authenticated(user): Authenticated<User>,
    input: ValidRequest<CreateTeamInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("team:create") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }
    let slug = slugify(&form.name);
    create!(Team {
        organisation_id: ctx.organisation.id,
        slug,
        name: form.name,
        description: form.description,
    })
    .await?;
    Ok(Redirect::to("/settings/teams").with("status", "Team created."))
}

#[laravel::input]
#[validate(authenticated)]
pub struct AddTeamMemberInput {
    #[validate(required)]
    pub user_id: String,
    pub role: Option<String>,
}

pub async fn team_members_store(
    Authenticated(user): Authenticated<User>,
    Params(team_id): Params<Uuid>,
    input: ValidRequest<AddTeamMemberInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("team:manage") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }
    let uid = form
        .user_id
        .parse::<Uuid>()
        .map_err(|_| abort_status(StatusCode::BAD_REQUEST, "Invalid user ID."))?;
    let _ = create!(TeamMembership {
        organisation_id: ctx.organisation.id,
        team_id,
        user_id: uid,
        role: form.role.unwrap_or_else(|| "member".to_owned()),
    })
    .await;
    Ok(Redirect::to("/settings/teams").with("status", "Team member added."))
}

pub async fn team_members_destroy(
    Authenticated(user): Authenticated<User>,
    Params((team_id, member_uid)): Params<(Uuid, Uuid)>,
    request: Request,
) -> laravel::Result<Redirect> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("team:manage") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }
    if let Some(tm) = TeamMembership::query()
        .filter(
            TeamMembership::organisation_id.eq(ctx.organisation.id)
                & TeamMembership::team_id.eq(team_id)
                & TeamMembership::user_id.eq(member_uid),
        )
        .first()
        .await?
    {
        tm.delete().await?;
    }
    Ok(Redirect::to("/settings/teams").with("status", "Team member removed."))
}

pub async fn groups_store(
    Authenticated(user): Authenticated<User>,
    input: ValidRequest<CreateTeamInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("group:create") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }
    create!(Group {
        organisation_id: ctx.organisation.id,
        slug: slugify(&form.name),
        name: form.name,
        description: form.description,
    })
    .await?;
    Ok(Redirect::to("/settings/teams").with("status", "Group created."))
}

fn slugify(input: &str) -> String {
    let base: String = input
        .to_lowercase()
        .chars()
        .map(|c| if c.is_ascii_alphanumeric() { c } else { '-' })
        .collect();
    let trimmed = base.trim_matches('-').to_owned();
    if trimmed.is_empty() {
        format!("team-{}", crate::support::crypto::random_token_hex(3))
    } else {
        trimmed
    }
}
