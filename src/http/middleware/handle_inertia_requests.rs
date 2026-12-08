use laravel::inertia::{self, Props, props};
use laravel::prelude::*;
use serde::Serialize;

use crate::models::{Notification, User};
use crate::support::tenancy::{active_organisations_for_user, resolve_tenant};

#[derive(Clone, Debug, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct SharedUser {
    pub id: String,
    pub name: String,
    pub email: String,
    pub email_verified: bool,
    pub is_platform_operator: bool,
    pub two_factor_enabled: bool,
    pub has_second_factor: bool,
}

#[derive(Clone, Debug, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct SharedOrgOption {
    pub id: String,
    pub legal_name: String,
    pub display_name: String,
    pub slug: String,
    pub status: String,
    pub roles: Vec<String>,
}

#[derive(Clone, Debug, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct SharedTenant {
    pub id: String,
    pub legal_name: String,
    pub display_name: String,
    pub slug: String,
    pub status: String,
    pub role_slugs: Vec<String>,
    pub permissions: Vec<String>,
    pub is_applicant_only: bool,
    pub key_locked: bool,
}

pub struct HandleInertiaRequests;

impl inertia::Middleware for HandleInertiaRequests {
    async fn share(&self, request: &Request) -> laravel::Result<Props> {
        let cfg = laravel::config();
        let app_name = cfg.app.name.clone();
        let app_url = cfg.app.url.trim_end_matches('/').to_owned();

        let status = request.session().ok().and_then(|s| s.get::<String>("status"));
        let error = request.session().ok().and_then(|s| s.get::<String>("error"));

        let user: Option<User> = request.user().await.ok().flatten();

        let (shared_user, shared_tenant, org_options, unread_count) = if let Some(ref u) = user {
            let has_second_factor = u.has_second_factor().await.unwrap_or(false);
            let su = SharedUser {
                id: u.id.to_string(),
                name: u.name.clone(),
                email: u.email.clone(),
                email_verified: u.email_verified_at.is_some(),
                is_platform_operator: u.is_platform_operator,
                two_factor_enabled: u.has_totp(),
                has_second_factor,
            };

            let all_orgs = active_organisations_for_user(u.id).await.unwrap_or_default();
            let options: Vec<SharedOrgOption> = all_orgs
                .into_iter()
                .map(|(org, _, roles)| SharedOrgOption {
                    id: org.id.to_string(),
                    display_name: org.display_name().to_owned(),
                    legal_name: org.legal_name,
                    slug: org.slug,
                    status: org.status.label().to_owned(),
                    roles,
                })
                .collect();

            let ctx = resolve_tenant(request, u).await.ok().flatten();
            let (st, unread) = if let Some(c) = ctx {
                let mut perms: Vec<String> = c.permissions.iter().cloned().collect();
                perms.sort();
                let count = Notification::query()
                    .filter(
                        Notification::organisation_id.eq(c.organisation.id)
                            & Notification::user_id.eq(u.id)
                            & Notification::read_at.is_null(),
                    )
                    .count()
                    .await
                    .unwrap_or(0);
                (
                    Some(SharedTenant {
                        id: c.organisation.id.to_string(),
                        display_name: c.organisation.display_name().to_owned(),
                        legal_name: c.organisation.legal_name,
                        slug: c.organisation.slug,
                        status: c.organisation.status.label().to_owned(),
                        role_slugs: c.role_slugs,
                        permissions: perms,
                        is_applicant_only: c.is_applicant_only,
                        key_locked: c.key_locked,
                    }),
                    count,
                )
            } else {
                (None, 0)
            };

            (Some(su), st, options, unread)
        } else {
            (None, None, Vec::new(), 0)
        };

        Ok(props! {
            name => app_name,
            appUrl => app_url,
            status => status,
            error => error,
            auth => serde_json::json!({
                "user": shared_user,
            }),
            tenant => shared_tenant,
            organisations => org_options,
            unreadNotifications => unread_count,
        })
    }

    fn error_page(&self) -> Option<&str> {
        Some("Error")
    }
}
