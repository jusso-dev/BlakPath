use laravel::auth::Auth;
use laravel::hash::Password;
use laravel::http::{Request, StatusCode};
use laravel::inertia::{self, Page, props};
use laravel::model::{create, update};
use laravel::prelude::*;
use laravel::str::Uuid;
use laravel::validation::ValidRequest;
use serde_json::json;

use crate::enums::{AuditResult, MembershipStatus};
use crate::models::{Membership, MembershipInvitation, MembershipRole, Organisation, Role, User};
use crate::support::audit::{AuditInput, record_audit};
use crate::support::crypto::{random_token_hex, sha256_hex};
use crate::support::tenancy::{abort_status, resolve_tenant, set_active_organisation_in_session};

pub async fn index(Authenticated(user): Authenticated<User>, request: Request) -> laravel::Result<Page> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("membership:manage") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised to manage people."));
    }

    let roles = Role::query()
        .filter(Role::organisation_id.is_null() & Role::slug.ne("platform-operator"))
        .order_by(Role::name.asc())
        .get()
        .await?;

    let memberships = Membership::query()
        .filter(Membership::organisation_id.eq(ctx.organisation.id))
        .get()
        .await?;

    let mut members_json = Vec::new();
    for m in memberships {
        let Some(u) = User::find(m.user_id).await? else {
            continue;
        };
        let m_roles = MembershipRole::query()
            .filter(MembershipRole::membership_id.eq(m.id))
            .get()
            .await?;
        let r_ids: Vec<Uuid> = m_roles.iter().map(|mr| mr.role_id).collect();
        let role_names: Vec<String> = roles
            .iter()
            .filter(|r| r_ids.contains(&r.id))
            .map(|r| r.name.clone())
            .collect();
        let role_slugs: Vec<String> = roles
            .iter()
            .filter(|r| r_ids.contains(&r.id))
            .map(|r| r.slug.clone())
            .collect();
        members_json.push(json!({
            "id": m.id.to_string(),
            "userId": u.id.to_string(),
            "name": u.name,
            "email": u.email,
            "status": format!("{:?}", m.status).to_lowercase(),
            "roles": role_names,
            "roleSlugs": role_slugs,
            "isSelf": u.id == user.id,
        }));
    }

    let invitations = MembershipInvitation::query()
        .filter(MembershipInvitation::organisation_id.eq(ctx.organisation.id))
        .order_by(MembershipInvitation::created_at.desc())
        .get()
        .await?;

    let app_url = laravel::config().app.url.trim_end_matches('/').to_owned();
    let inv_json: Vec<serde_json::Value> = invitations
        .into_iter()
        .map(|inv| {
            let role_name = roles
                .iter()
                .find(|r| r.id == inv.role_id)
                .map(|r| r.name.clone())
                .unwrap_or_default();
            let raw_tok = inv
                .token_encrypted
                .as_deref()
                .and_then(|enc| laravel::crypt::decrypt_string(enc).ok());
            json!({
                "id": inv.id.to_string(),
                "email": inv.email,
                "roleName": role_name,
                "status": inv.status,
                "joinUrl": raw_tok.map(|t| format!("{app_url}/join/{t}")),
                "expiresAt": inv.expires_at.to_string(),
            })
        })
        .collect();

    Ok(inertia::render(
        "staff/SettingsPeople",
        props! {
            members => members_json,
            invitations => inv_json,
            roles => roles.into_iter().map(|r| json!({
                "id": r.id.to_string(),
                "slug": r.slug,
                "name": r.name,
            })).collect::<Vec<_>>(),
        },
    ))
}

#[laravel::input]
#[validate(authenticated)]
pub struct InviteStaffInput {
    #[transform(lowercase)]
    #[validate(required, email)]
    pub email: String,
    #[validate(required)]
    pub role_slug: String,
}

pub async fn store_invitation(
    Authenticated(user): Authenticated<User>,
    input: ValidRequest<InviteStaffInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("membership:manage") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }
    if form.role_slug == "platform-operator" {
        return Err(abort_status(
            StatusCode::FORBIDDEN,
            "Cannot assign platform-operator role.",
        ));
    }
    let Some(role) = Role::query()
        .filter(Role::organisation_id.is_null() & Role::slug.eq(&form.role_slug))
        .first()
        .await?
    else {
        return Ok(Redirect::back().with("error", "Unknown role selected."));
    };

    let raw_token = random_token_hex(24);
    let token_hash = sha256_hex(raw_token.as_bytes());
    let token_encrypted = laravel::crypt::encrypt_string(&raw_token)?;
    let expires_at = laravel::now() + 7.days();

    let inv = create!(MembershipInvitation {
        organisation_id: ctx.organisation.id,
        email: form.email,
        role_id: role.id,
        token_hash,
        token_encrypted: Some(token_encrypted),
        status: "pending",
        invited_by_user_id: Some(user.id),
        expires_at,
        last_sent_at: Some(laravel::now()),
    })
    .await?;

    record_audit(AuditInput {
        organisation_id: Some(ctx.organisation.id),
        actor_user_id: Some(user.id),
        acting_role: ctx.primary_role(),
        action: "membership.invited",
        resource_type: "membership_invitation",
        resource_id: Some(inv.id.to_string()),
        result: AuditResult::Success,
        reason: None,
        before_meta: None,
        after_meta: Some(json!({ "role": form.role_slug })),
    })
    .await?;

    Ok(Redirect::to("/settings/people").with("status", "Invitation created."))
}

pub async fn revoke_invitation(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    request: Request,
) -> laravel::Result<Redirect> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("membership:manage") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }
    if let Some(mut inv) = MembershipInvitation::query()
        .filter(MembershipInvitation::id.eq(id) & MembershipInvitation::organisation_id.eq(ctx.organisation.id))
        .first()
        .await?
    {
        update!(inv {
            status: "revoked",
            revoked_at: Some(laravel::now()),
        })
        .await?;
    }
    Ok(Redirect::to("/settings/people").with("status", "Invitation revoked."))
}

#[laravel::input]
#[validate(authenticated)]
pub struct UpdateMembershipInput {
    pub status: Option<String>,
    pub role_slug: Option<String>,
}

pub async fn update_membership(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    input: ValidRequest<UpdateMembershipInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("membership:manage") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }
    let Some(mut membership) = Membership::query()
        .filter(Membership::id.eq(id) & Membership::organisation_id.eq(ctx.organisation.id))
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Membership not found."));
    };

    // Self-protection: administrators cannot suspend or demote themselves.
    if membership.user_id == user.id {
        return Ok(Redirect::to("/settings/people")
            .with("error", "You cannot suspend or change your own administrator access."));
    }

    if let Some(ref st) = form.status {
        let next = match st.as_str() {
            "suspended" => MembershipStatus::Suspended,
            "revoked" => MembershipStatus::Revoked,
            _ => MembershipStatus::Active,
        };
        update!(membership { status: next }).await?;
    }

    if let Some(ref slug) = form.role_slug {
        if slug == "platform-operator" {
            return Err(abort_status(StatusCode::FORBIDDEN, "Invalid role."));
        }
        if let Some(role) = Role::query()
            .filter(Role::organisation_id.is_null() & Role::slug.eq(slug))
            .first()
            .await?
        {
            let existing = MembershipRole::query()
                .filter(MembershipRole::membership_id.eq(membership.id))
                .get()
                .await?;
            for mr in existing {
                mr.delete().await?;
            }
            create!(MembershipRole {
                membership_id: membership.id,
                role_id: role.id,
            })
            .await?;
        }
    }

    Ok(Redirect::to("/settings/people").with("status", "Member access updated."))
}

pub async fn join_show(auth: Auth<User>, Params(token): Params<String>) -> laravel::Result<Page> {
    let user = auth.user().await?;
    let token_hash = sha256_hex(token.trim().as_bytes());
    let inv = MembershipInvitation::query()
        .filter(MembershipInvitation::token_hash.eq(&token_hash) & MembershipInvitation::status.eq("pending"))
        .first()
        .await?;

    let payload = if let Some(i) = inv {
        if i.expires_at < crate::support::crypto::now_ts() {
            None
        } else {
            let org = Organisation::find(i.organisation_id).await?;
            let role = Role::find(i.role_id).await?;
            Some(json!({
                "email": i.email,
                "organisationName": org.map(|o| o.legal_name).unwrap_or_default(),
                "roleName": role.map(|r| r.name).unwrap_or_default(),
                "emailMatchesSignedIn": user.as_ref().is_some_and(|u| u.email.eq_ignore_ascii_case(&i.email)),
            }))
        }
    } else {
        None
    };

    Ok(inertia::render(
        "public/JoinInvitation",
        props! {
            token,
            invitation => payload,
            signedIn => user.is_some(),
        },
    ))
}

#[laravel::input]
#[validate(anyone)]
pub struct AcceptJoinInput {
    pub name: Option<String>,
    pub password: Option<Password>,
}

pub async fn join_accept(
    auth: Auth<User>,
    Params(token): Params<String>,
    input: ValidRequest<AcceptJoinInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let token_hash = sha256_hex(token.trim().as_bytes());
    let Some(mut inv) = MembershipInvitation::query()
        .filter(MembershipInvitation::token_hash.eq(&token_hash) & MembershipInvitation::status.eq("pending"))
        .first()
        .await?
    else {
        return Ok(Redirect::to(format!("/join/{token}")).with("error", "This invitation is invalid or has expired."));
    };

    let signed_in = auth.user().await?;
    let actor = if let Some(u) = signed_in {
        if !u.email.eq_ignore_ascii_case(&inv.email) {
            return Err(abort_status(
                StatusCode::FORBIDDEN,
                "This invitation was issued to a different email address.",
            ));
        }
        u
    } else {
        let existing = User::query().filter(User::email.eq(&inv.email)).first().await?;
        if existing.is_some() {
            return Ok(Redirect::to(format!("/sign-in?returnTo=%2Fjoin%2F{token}")).with(
                "status",
                "Please sign in with your existing account to accept this invitation.",
            ));
        }
        let Some(name) = form.name.filter(|s| !s.trim().is_empty()) else {
            return Ok(Redirect::back().with("error", "Please enter your full name."));
        };
        let Some(password) = form.password else {
            return Ok(Redirect::back().with("error", "Please choose a password (12+ characters)."));
        };
        if password.as_str().len() < 12 {
            return Ok(Redirect::back().with("error", "Password must be at least 12 characters."));
        }
        let u = create!(User {
            name,
            email: inv.email.clone(),
            email_verified_at: Some(laravel::now()),
            password: &password,
        })
        .await?;
        auth.login(&u).await?;
        u
    };

    let membership = match Membership::query()
        .filter(Membership::organisation_id.eq(inv.organisation_id) & Membership::user_id.eq(actor.id))
        .first()
        .await?
    {
        Some(mut m) => {
            update!(m {
                status: MembershipStatus::Active
            })
            .await?;
            m
        }
        None => {
            create!(Membership {
                organisation_id: inv.organisation_id,
                user_id: actor.id,
                status: MembershipStatus::Active,
                invited_by_user_id: inv.invited_by_user_id,
                email_notifications: true,
            })
            .await?
        }
    };

    if MembershipRole::query()
        .filter(MembershipRole::membership_id.eq(membership.id) & MembershipRole::role_id.eq(inv.role_id))
        .first()
        .await?
        .is_none()
    {
        create!(MembershipRole {
            membership_id: membership.id,
            role_id: inv.role_id,
        })
        .await?;
    }

    update!(inv {
        status: "accepted",
        accepted_by_user_id: Some(actor.id),
        accepted_at: Some(laravel::now()),
    })
    .await?;

    set_active_organisation_in_session(&request, inv.organisation_id);
    Ok(Redirect::to("/home").with("status", "Welcome — your organisation membership is active."))
}
