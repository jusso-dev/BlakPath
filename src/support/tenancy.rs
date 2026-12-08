use std::collections::HashSet;

use laravel::http::{Request, StatusCode};
use laravel::str::Uuid;

use crate::enums::MembershipStatus;
use crate::models::{
    Application, Client, Membership, MembershipRole, Organisation, OrganisationKey, Role, RolePermission,
    TeamMembership, User,
};
use crate::support::permissions::is_applicant_only_roles;

pub const SESSION_ACTIVE_ORG_KEY: &str = "blakpath_active_organisation_id";
pub const SESSION_STEP_UP_AT_KEY: &str = "blakpath_step_up_at";
pub const SESSION_PENDING_2FA_USER_KEY: &str = "blakpath_pending_2fa_user_id";

#[derive(Clone, Debug)]
pub struct TenantContext {
    pub user: User,
    pub organisation: Organisation,
    pub membership: Membership,
    pub role_slugs: Vec<String>,
    pub permissions: HashSet<String>,
    pub team_ids: HashSet<Uuid>,
    pub is_applicant_only: bool,
    pub has_second_factor: bool,
    pub key_locked: bool,
}

impl TenantContext {
    pub fn can(&self, permission: &str) -> bool {
        self.permissions.contains(permission)
    }

    pub fn can_any(&self, perms: &[&str]) -> bool {
        perms.iter().any(|p| self.permissions.contains(*p))
    }

    pub fn primary_role(&self) -> Option<&str> {
        self.role_slugs.first().map(String::as_str)
    }

    pub async fn can_read_application(&self, app: &Application) -> laravel::Result<bool> {
        if app.organisation_id != self.organisation.id {
            return Ok(false);
        }
        if self.can("application:read-any") {
            return Ok(true);
        }
        if self.can("application:read-assigned") {
            if app.current_assignee_user_id == Some(self.user.id) {
                return Ok(true);
            }
            if let Some(client_id) = app.client_id
                && let Some(client) = Client::query()
                    .filter(Client::id.eq(client_id) & Client::organisation_id.eq(self.organisation.id))
                    .first()
                    .await?
                && let Some(team_id) = client.assigned_team_id
                && self.team_ids.contains(&team_id)
            {
                return Ok(true);
            }
        }
        Ok(self.can("application:read-own") && app.applicant_user_id == Some(self.user.id))
    }
}

pub async fn active_organisations_for_user(
    user_id: Uuid,
) -> laravel::Result<Vec<(Organisation, Membership, Vec<String>)>> {
    let memberships = Membership::query()
        .filter(Membership::user_id.eq(user_id) & Membership::status.eq(MembershipStatus::Active))
        .get()
        .await?;

    let mut out = Vec::new();
    for membership in memberships {
        let Some(org) = Organisation::query()
            .filter(Organisation::id.eq(membership.organisation_id))
            .first()
            .await?
        else {
            continue;
        };

        let m_roles = MembershipRole::query()
            .filter(MembershipRole::membership_id.eq(membership.id))
            .get()
            .await?;
        let role_ids: Vec<Uuid> = m_roles.iter().map(|mr| mr.role_id).collect();
        let roles = if role_ids.is_empty() {
            Vec::new()
        } else {
            Role::query().filter(Role::id.is_in(role_ids)).get().await?
        };
        let slugs = roles.into_iter().map(|r| r.slug).collect();
        out.push((org, membership, slugs));
    }
    out.sort_by_key(|a| a.0.legal_name.to_lowercase());
    Ok(out)
}

/// Resolves the tenant strictly from the server-side session and verifies membership in the DB.
/// Never trusts any client-supplied `organisation_id`.
pub async fn resolve_tenant(request: &Request, user: &User) -> laravel::Result<Option<TenantContext>> {
    let session_org_id = request
        .session()
        .ok()
        .and_then(|s| s.get::<String>(SESSION_ACTIVE_ORG_KEY))
        .and_then(|raw| raw.parse::<Uuid>().ok());

    let orgs = active_organisations_for_user(user.id).await?;
    if orgs.is_empty() {
        return Ok(None);
    }

    let chosen = if let Some(target_id) = session_org_id {
        orgs.into_iter().find(|(org, _, _)| org.id == target_id)
    } else if orgs.len() == 1 {
        let single = orgs.into_iter().next();
        if let Some((ref org, _, _)) = single
            && let Ok(session) = request.session()
        {
            session.put(SESSION_ACTIVE_ORG_KEY, org.id.to_string());
        }
        single
    } else {
        None
    };

    let Some((organisation, membership, role_slugs)) = chosen else {
        return Ok(None);
    };

    if !organisation.status.is_operational() {
        return Ok(None);
    }

    let m_roles = MembershipRole::query()
        .filter(MembershipRole::membership_id.eq(membership.id))
        .get()
        .await?;
    let role_ids: Vec<Uuid> = m_roles.iter().map(|mr| mr.role_id).collect();
    let mut permissions = HashSet::new();
    if !role_ids.is_empty() {
        let grants = RolePermission::query()
            .filter(RolePermission::role_id.is_in(role_ids))
            .get()
            .await?;
        for grant in grants {
            permissions.insert(grant.permission_key);
        }
    }

    let team_rows = TeamMembership::query()
        .filter(TeamMembership::organisation_id.eq(organisation.id) & TeamMembership::user_id.eq(user.id))
        .get()
        .await?;
    let team_ids: HashSet<Uuid> = team_rows.into_iter().map(|tm| tm.team_id).collect();

    let is_applicant_only = is_applicant_only_roles(&role_slugs);
    let has_second_factor = user.has_second_factor().await?;

    let key_locked = OrganisationKey::query()
        .filter(OrganisationKey::organisation_id.eq(organisation.id))
        .first()
        .await?
        .is_some_and(|k| k.status != "active");

    Ok(Some(TenantContext {
        user: user.clone(),
        organisation,
        membership,
        role_slugs,
        permissions,
        team_ids,
        is_applicant_only,
        has_second_factor,
        key_locked,
    }))
}

pub fn set_active_organisation_in_session(request: &Request, org_id: Uuid) {
    if let Ok(session) = request.session() {
        session.put(SESSION_ACTIVE_ORG_KEY, org_id.to_string());
    }
}

pub fn record_step_up_in_session(request: &Request) {
    if let Ok(session) = request.session() {
        session.put(SESSION_STEP_UP_AT_KEY, crate::support::crypto::now_ts().as_second());
    }
}

pub fn has_recent_step_up(request: &Request, window_secs: i64) -> bool {
    let Some(at) = request
        .session()
        .ok()
        .and_then(|s| s.get::<i64>(SESSION_STEP_UP_AT_KEY))
    else {
        return false;
    };
    crate::support::crypto::now_ts().as_second() - at <= window_secs
}

pub fn query_param(request: &Request, key: &str) -> Option<String> {
    let parsed = url::Url::parse(&request.full_url()).ok()?;
    parsed
        .query_pairs()
        .find(|(k, _)| k == key)
        .map(|(_, v)| v.into_owned())
}

pub fn abort_status(status: StatusCode, message: &str) -> laravel::Error {
    laravel::abort_with(status, message.to_owned())
}
