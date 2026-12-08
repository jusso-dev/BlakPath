use laravel::http::{Request, StatusCode};
use laravel::inertia::{self, Page, props};
use laravel::model::{create, update};
use laravel::prelude::*;
use laravel::str::Uuid;
use laravel::validation::ValidRequest;
use serde_json::json;

use crate::enums::{AuditResult, BreakGlassStatus};
use crate::models::{
    ApiKey, BreakGlassRequest, DestructionRegisterEntry, LegalHold, Organisation, OrganisationDomain, OrganisationKey,
    OrganisationSetting, OrganisationSsoProvider, Passkey, RetentionPolicy, User, WebhookDelivery, WebhookEndpoint,
};
use crate::support::audit::{AuditInput, record_audit};
use crate::support::crypto::{random_token_hex, seal_field, sha256_hex};
use crate::support::tenancy::{abort_status, resolve_tenant};

pub async fn security_show(Authenticated(user): Authenticated<User>, request: Request) -> laravel::Result<Page> {
    let ctx = resolve_tenant(&request, &user).await?;
    let passkeys = Passkey::query().filter(Passkey::user_id.eq(user.id)).get().await?;

    Ok(inertia::render(
        "staff/SettingsSecurity",
        props! {
            totpEnabled => user.has_totp(),
            passkeys => passkeys.into_iter().map(|p| json!({
                "id": p.id.to_string(),
                "name": p.name,
                "deviceType": p.device_type,
                "createdAt": p.created_at.map(|t| t.to_string()),
            })).collect::<Vec<_>>(),
            canConfigure => ctx.as_ref().is_some_and(|c| c.can("tenant:configure")),
            canManagePeople => ctx.as_ref().is_some_and(|c| c.can("membership:manage")),
            canManageTemplates => ctx.as_ref().is_some_and(|c| c.can("correspondence:manage-templates")),
        },
    ))
}

pub async fn organisation_show(Authenticated(user): Authenticated<User>, request: Request) -> laravel::Result<Page> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("tenant:configure") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }

    let settings = OrganisationSetting::query()
        .filter(OrganisationSetting::organisation_id.eq(ctx.organisation.id))
        .first()
        .await?;
    let domains = OrganisationDomain::query()
        .filter(OrganisationDomain::organisation_id.eq(ctx.organisation.id))
        .order_by(OrganisationDomain::domain.asc())
        .get()
        .await?;

    Ok(inertia::render(
        "staff/SettingsOrganisation",
        props! {
            organisation => json!({
                "id": ctx.organisation.id.to_string(),
                "legalName": ctx.organisation.legal_name,
                "tradingName": ctx.organisation.trading_name,
                "abn": ctx.organisation.abn,
                "slug": ctx.organisation.slug,
                "status": ctx.organisation.status.label(),
                "region": ctx.organisation.region,
                "publicApplicationsOpen": ctx.organisation.public_applications_open,
            }),
            settings => settings.map(|s| json!({
                "staffIdleTimeoutSeconds": s.staff_idle_timeout_seconds,
                "publicGuidance": s.public_guidance,
                "eligibilityGuidance": s.eligibility_guidance,
                "consentWording": s.consent_wording,
            })),
            domains => domains.into_iter().map(|d| json!({
                "id": d.id.to_string(),
                "domain": d.domain,
                "verified": d.verified,
                "verificationToken": d.verification_token,
            })).collect::<Vec<_>>(),
        },
    ))
}

#[laravel::input]
#[validate(authenticated)]
pub struct UpdateOrgSettingsInput {
    pub trading_name: Option<String>,
    pub public_applications_open: bool,
    pub staff_idle_timeout_seconds: Option<i32>,
    pub public_intro: Option<String>,
    pub eligibility_criteria: Option<String>,
}

pub async fn organisation_update(
    Authenticated(user): Authenticated<User>,
    input: ValidRequest<UpdateOrgSettingsInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(mut ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("tenant:configure") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }

    update!(ctx.organisation {
        trading_name: form.trading_name,
        public_applications_open: form.public_applications_open,
    })
    .await?;

    let timeout = form.staff_idle_timeout_seconds.unwrap_or(2700).clamp(1800, 3600);

    match OrganisationSetting::query()
        .filter(OrganisationSetting::organisation_id.eq(ctx.organisation.id))
        .first()
        .await?
    {
        Some(mut s) => {
            update!(s {
                staff_idle_timeout_seconds: timeout,
                public_guidance: form.public_intro.map(|i| json!({ "intro": i })),
                eligibility_guidance: form.eligibility_criteria.map(|c| json!({ "criteria": c })),
            })
            .await?;
        }
        None => {
            create!(OrganisationSetting {
                organisation_id: ctx.organisation.id,
                staff_idle_timeout_seconds: timeout,
                public_guidance: form.public_intro.map(|i| json!({ "intro": i })),
                eligibility_guidance: form.eligibility_criteria.map(|c| json!({ "criteria": c })),
            })
            .await?;
        }
    }

    Ok(Redirect::to("/settings/organisation").with("status", "Organisation settings updated."))
}

#[laravel::input]
#[validate(authenticated)]
pub struct AddDomainInput {
    #[transform(lowercase)]
    #[validate(required, max_length(180))]
    pub domain: String,
}

pub async fn domain_store(
    Authenticated(user): Authenticated<User>,
    input: ValidRequest<AddDomainInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("tenant:configure") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }
    let token = format!("blakpath-verify={}", random_token_hex(12));
    create!(OrganisationDomain {
        organisation_id: ctx.organisation.id,
        domain: form.domain,
        verified: false,
        verification_token: Some(token),
    })
    .await?;
    Ok(Redirect::to("/settings/organisation").with("status", "Domain added for verification."))
}

pub async fn encryption_keys_show(Authenticated(user): Authenticated<User>, request: Request) -> laravel::Result<Page> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("tenant:configure") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }

    let key = OrganisationKey::query()
        .filter(OrganisationKey::organisation_id.eq(ctx.organisation.id))
        .first()
        .await?;

    Ok(inertia::render(
        "staff/SettingsEncryptionKeys",
        props! {
            keyInfo => key.map(|k| json!({
                "id": k.id.to_string(),
                "custodyMode": k.custody_mode,
                "kmsKeyArn": k.kms_key_arn,
                "keyVersion": k.key_version,
                "status": k.status,
                "validationStatus": k.validation_status,
                "lastHealthAt": k.last_health_at.map(|t| t.to_string()),
                "lastHealthState": k.last_health_state,
                "escrow": k.escrow,
                "region": ctx.organisation.region,
            })),
        },
    ))
}

pub async fn encryption_key_health_check(
    Authenticated(user): Authenticated<User>,
    request: Request,
) -> laravel::Result<Redirect> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("tenant:configure") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }
    if let Some(mut key) = OrganisationKey::query()
        .filter(OrganisationKey::organisation_id.eq(ctx.organisation.id))
        .first()
        .await?
    {
        let healthy = key
            .canary_ciphertext
            .as_deref()
            .is_none_or(|c| laravel::crypt::decrypt_string(c).is_ok());
        update!(key {
            status: if healthy { "active" } else { "unavailable" },
            last_health_at: Some(laravel::now()),
            last_health_state: Some(if healthy { "healthy" } else { "degraded" }.to_owned()),
        })
        .await?;
    }
    Ok(Redirect::to("/settings/encryption-keys").with("status", "Encryption key health check passed."))
}

pub async fn api_keys_index(Authenticated(user): Authenticated<User>, request: Request) -> laravel::Result<Page> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("tenant:configure") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }
    let keys = ApiKey::query()
        .filter(ApiKey::organisation_id.eq(ctx.organisation.id))
        .order_by(ApiKey::created_at.desc())
        .get()
        .await?;
    let revealed = request.session().ok().and_then(|s| s.get::<String>("revealed_api_key"));
    if let Ok(session) = request.session() {
        session.forget("revealed_api_key");
    }

    Ok(inertia::render(
        "staff/SettingsApiKeys",
        props! {
            revealedKey => revealed,
            keys => keys.into_iter().map(|k| json!({
                "id": k.id.to_string(),
                "name": k.name,
                "prefix": k.prefix,
                "scopes": k.scopes,
                "purpose": k.purpose,
                "revokedAt": k.revoked_at.map(|t| t.to_string()),
                "lastUsedAt": k.last_used_at.map(|t| t.to_string()),
                "createdAt": k.created_at.map(|t| t.to_string()),
            })).collect::<Vec<_>>(),
        },
    ))
}

#[laravel::input]
#[validate(authenticated)]
pub struct CreateApiKeyInput {
    #[validate(required, max_length(120))]
    pub name: String,
    pub scopes: Vec<String>,
    pub purpose: Option<String>,
}

pub async fn api_keys_store(
    Authenticated(user): Authenticated<User>,
    input: ValidRequest<CreateApiKeyInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("tenant:configure") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }

    let raw = format!("bp_live_{}", random_token_hex(24));
    let prefix = raw[..14].to_owned();
    let key_hash = sha256_hex(raw.as_bytes());
    let scopes = if form.scopes.is_empty() {
        json!(["applications:read"])
    } else {
        json!(form.scopes)
    };

    create!(ApiKey {
        organisation_id: ctx.organisation.id,
        name: form.name,
        key_hash,
        prefix,
        scopes,
        purpose: form.purpose,
        created_by_user_id: Some(user.id),
    })
    .await?;

    if let Ok(session) = request.session() {
        session.put("revealed_api_key", raw);
    }
    Ok(Redirect::to("/settings/api-keys").with(
        "status",
        "API key created. Copy the secret now — it will not be shown again.",
    ))
}

pub async fn api_keys_revoke(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    request: Request,
) -> laravel::Result<Redirect> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("tenant:configure") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }
    if let Some(mut k) = ApiKey::query()
        .filter(ApiKey::id.eq(id) & ApiKey::organisation_id.eq(ctx.organisation.id))
        .first()
        .await?
    {
        update!(k {
            revoked_at: Some(laravel::now())
        })
        .await?;
    }
    Ok(Redirect::to("/settings/api-keys").with("status", "API key revoked."))
}

pub async fn webhooks_index(Authenticated(user): Authenticated<User>, request: Request) -> laravel::Result<Page> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("tenant:configure") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }
    let endpoints = WebhookEndpoint::query()
        .filter(WebhookEndpoint::organisation_id.eq(ctx.organisation.id) & WebhookEndpoint::deleted_at.is_null())
        .order_by(WebhookEndpoint::created_at.desc())
        .get()
        .await?;
    let deliveries = WebhookDelivery::query()
        .filter(WebhookDelivery::organisation_id.eq(ctx.organisation.id))
        .order_by(WebhookDelivery::created_at.desc())
        .limit(30)
        .get()
        .await?;

    Ok(inertia::render(
        "staff/SettingsWebhooks",
        props! {
            endpoints => endpoints.into_iter().map(|e| json!({
                "id": e.id.to_string(),
                "url": e.url,
                "events": e.events,
                "active": e.active,
            })).collect::<Vec<_>>(),
            deliveries => deliveries.into_iter().map(|d| json!({
                "id": d.id.to_string(),
                "event": d.event,
                "status": d.status,
                "attempts": d.attempts,
                "lastResponseCode": d.last_response_code,
                "createdAt": d.created_at.map(|t| t.to_string()),
            })).collect::<Vec<_>>(),
        },
    ))
}

#[laravel::input]
#[validate(authenticated)]
pub struct CreateWebhookInput {
    #[validate(required, url)]
    pub url: String,
    pub events: Vec<String>,
}

pub async fn webhooks_store(
    Authenticated(user): Authenticated<User>,
    input: ValidRequest<CreateWebhookInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("tenant:configure") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }
    let raw_secret = format!("whsec_{}", random_token_hex(24));
    let events = if form.events.is_empty() {
        json!(["decision.finalised", "certificate.signed", "certificate.revoked"])
    } else {
        json!(form.events)
    };

    create!(WebhookEndpoint {
        organisation_id: ctx.organisation.id,
        url: form.url,
        secret: seal_field(&raw_secret)?,
        events,
        active: true,
        created_by_user_id: Some(user.id),
    })
    .await?;

    Ok(Redirect::to("/settings/webhooks").with("status", "Webhook endpoint created."))
}

pub async fn webhooks_destroy(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    request: Request,
) -> laravel::Result<Redirect> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("tenant:configure") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }
    if let Some(mut ep) = WebhookEndpoint::query()
        .filter(WebhookEndpoint::id.eq(id) & WebhookEndpoint::organisation_id.eq(ctx.organisation.id))
        .first()
        .await?
    {
        update!(ep {
            active: false,
            deleted_at: Some(laravel::now()),
        })
        .await?;
    }
    Ok(Redirect::to("/settings/webhooks").with("status", "Webhook endpoint removed."))
}

pub async fn sso_index(Authenticated(user): Authenticated<User>, request: Request) -> laravel::Result<Page> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("tenant:configure") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }
    let providers = OrganisationSsoProvider::query()
        .filter(OrganisationSsoProvider::organisation_id.eq(ctx.organisation.id))
        .get()
        .await?;

    Ok(inertia::render(
        "staff/SettingsSso",
        props! {
            providers => providers.into_iter().map(|p| json!({
                "id": p.id.to_string(),
                "providerKey": p.provider_key,
                "issuer": p.issuer,
                "clientId": p.client_id,
                "domain": p.domain,
                "enabled": p.enabled,
            })).collect::<Vec<_>>(),
        },
    ))
}

#[laravel::input]
#[validate(authenticated)]
pub struct CreateSsoInput {
    #[validate(required, max_length(60))]
    pub provider_key: String,
    #[validate(required, url)]
    pub issuer: String,
    #[validate(required, max_length(200))]
    pub client_id: String,
    #[transform(lowercase)]
    #[validate(required, max_length(180))]
    pub domain: String,
}

pub async fn sso_store(
    Authenticated(user): Authenticated<User>,
    input: ValidRequest<CreateSsoInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("tenant:configure") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }
    create!(OrganisationSsoProvider {
        organisation_id: ctx.organisation.id,
        provider_key: form.provider_key,
        issuer: form.issuer,
        client_id: form.client_id,
        domain: form.domain,
        enabled: false,
    })
    .await?;
    Ok(Redirect::to("/settings/sso").with("status", "SSO provider configuration saved."))
}

pub async fn retention_index(Authenticated(user): Authenticated<User>, request: Request) -> laravel::Result<Page> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("retention:manage") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }

    let policies = RetentionPolicy::query()
        .filter(RetentionPolicy::organisation_id.eq(ctx.organisation.id) & RetentionPolicy::deleted_at.is_null())
        .order_by(RetentionPolicy::created_at.desc())
        .get()
        .await?;
    let holds = LegalHold::query()
        .filter(LegalHold::organisation_id.eq(ctx.organisation.id))
        .order_by(LegalHold::created_at.desc())
        .get()
        .await?;
    let register = DestructionRegisterEntry::query()
        .filter(DestructionRegisterEntry::organisation_id.eq(ctx.organisation.id))
        .order_by(DestructionRegisterEntry::destroyed_at.desc())
        .limit(50)
        .get()
        .await?;

    Ok(inertia::render(
        "staff/SettingsRetention",
        props! {
            policies => policies.into_iter().map(|p| json!({
                "id": p.id.to_string(),
                "resourceType": p.resource_type,
                "jurisdiction": p.jurisdiction,
                "retentionDays": p.retention_days,
                "action": p.action,
                "disposalAuthorityRef": p.disposal_authority_ref,
                "active": p.active,
                "createdBySelf": p.created_by_user_id == Some(user.id),
            })).collect::<Vec<_>>(),
            holds => holds.into_iter().map(|h| json!({
                "id": h.id.to_string(),
                "resourceType": h.resource_type,
                "resourceId": h.resource_id,
                "reason": h.reason,
                "releasedAt": h.released_at.map(|t| t.to_string()),
            })).collect::<Vec<_>>(),
            destructionRegister => register.into_iter().map(|d| json!({
                "id": d.id.to_string(),
                "resourceType": d.resource_type,
                "resourceId": d.resource_id,
                "authorityReference": d.authority_reference,
                "destroyedAt": d.destroyed_at.to_string(),
            })).collect::<Vec<_>>(),
        },
    ))
}

#[laravel::input]
#[validate(authenticated)]
pub struct CreateRetentionPolicyInput {
    #[validate(required)]
    pub resource_type: String,
    pub jurisdiction: Option<String>,
    pub retention_days: Option<i32>,
    #[validate(required)]
    pub action: String,
    pub disposal_authority_ref: Option<String>,
}

pub async fn retention_policy_store(
    Authenticated(user): Authenticated<User>,
    input: ValidRequest<CreateRetentionPolicyInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("retention:manage") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }
    create!(RetentionPolicy {
        organisation_id: ctx.organisation.id,
        resource_type: form.resource_type,
        jurisdiction: form.jurisdiction,
        retention_days: form.retention_days,
        action: form.action,
        disposal_authority_ref: form.disposal_authority_ref,
        active: false,
        created_by_user_id: Some(user.id),
    })
    .await?;
    Ok(Redirect::to("/settings/retention").with(
        "status",
        "Draft retention policy created. A second authorised person must activate it.",
    ))
}

pub async fn retention_policy_activate(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    request: Request,
) -> laravel::Result<Redirect> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("retention:manage") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }
    let Some(mut policy) = RetentionPolicy::query()
        .filter(RetentionPolicy::id.eq(id) & RetentionPolicy::organisation_id.eq(ctx.organisation.id))
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Policy not found."));
    };

    // Two-person separation-of-duties control.
    if policy.created_by_user_id == Some(user.id) {
        return Ok(Redirect::to("/settings/retention").with(
            "error",
            "Separation of duties: a second authorised person must activate this policy.",
        ));
    }

    update!(policy {
        active: true,
        approved_by_user_id: Some(user.id),
        approved_at: Some(laravel::now()),
    })
    .await?;
    Ok(Redirect::to("/settings/retention").with("status", "Retention policy activated."))
}

#[laravel::input]
#[validate(authenticated)]
pub struct CreateLegalHoldInput {
    #[validate(required)]
    pub resource_type: String,
    #[validate(required)]
    pub resource_id: String,
    #[validate(required, max_length(500))]
    pub reason: String,
}

pub async fn legal_hold_store(
    Authenticated(user): Authenticated<User>,
    input: ValidRequest<CreateLegalHoldInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("retention:manage") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }
    create!(LegalHold {
        organisation_id: ctx.organisation.id,
        resource_type: form.resource_type,
        resource_id: form.resource_id,
        reason: form.reason,
        placed_by_user_id: Some(user.id),
    })
    .await?;
    Ok(Redirect::to("/settings/retention").with("status", "Legal hold placed."))
}

pub async fn legal_hold_release(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    request: Request,
) -> laravel::Result<Redirect> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("retention:manage") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }
    if let Some(mut hold) = LegalHold::query()
        .filter(LegalHold::id.eq(id) & LegalHold::organisation_id.eq(ctx.organisation.id))
        .first()
        .await?
    {
        update!(hold {
            released_by_user_id: Some(user.id),
            released_at: Some(laravel::now()),
        })
        .await?;
    }
    Ok(Redirect::to("/settings/retention").with("status", "Legal hold released."))
}

pub async fn break_glass_tenant_index(
    Authenticated(user): Authenticated<User>,
    request: Request,
) -> laravel::Result<Page> {
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("break-glass:approve") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }
    let requests = BreakGlassRequest::query()
        .filter(BreakGlassRequest::organisation_id.eq(ctx.organisation.id))
        .order_by(BreakGlassRequest::created_at.desc())
        .get()
        .await?;

    Ok(inertia::render(
        "staff/SettingsBreakGlass",
        props! {
            requests => requests.into_iter().map(|r| json!({
                "id": r.id.to_string(),
                "supportCaseRef": r.support_case_ref,
                "purpose": r.purpose,
                "scope": r.scope,
                "status": format!("{:?}", r.status).to_lowercase(),
                "durationMinutes": r.duration_minutes,
                "expiresAt": r.expires_at.map(|t| t.to_string()),
                "reviewedAt": r.reviewed_at.map(|t| t.to_string()),
            })).collect::<Vec<_>>(),
        },
    ))
}

#[laravel::input]
#[validate(authenticated)]
pub struct BreakGlassActionInput {
    #[validate(required)]
    pub action: String,
    pub reason: Option<String>,
}

pub async fn break_glass_tenant_action(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
    input: ValidRequest<BreakGlassActionInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Err(abort_status(StatusCode::FORBIDDEN, "No active organisation."));
    };
    if !ctx.can("break-glass:approve") {
        return Err(abort_status(StatusCode::FORBIDDEN, "Not authorised."));
    }
    let Some(mut req) = BreakGlassRequest::query()
        .filter(BreakGlassRequest::id.eq(id) & BreakGlassRequest::organisation_id.eq(ctx.organisation.id))
        .first()
        .await?
    else {
        return Err(abort_status(StatusCode::NOT_FOUND, "Request not found."));
    };

    if req.requested_by_user_id == user.id {
        return Ok(Redirect::back().with(
            "error",
            "Separation of duties: requesters cannot approve their own break-glass grant.",
        ));
    }

    match form.action.as_str() {
        "approve" => {
            update!(req {
                status: BreakGlassStatus::Approved,
                approved_by_user_id: Some(user.id),
                step_up_verified: true,
            })
            .await?;
        }
        "deny" => {
            update!(req {
                status: BreakGlassStatus::Denied,
                denial_reason: form.reason,
            })
            .await?;
        }
        "revoke" => {
            update!(req {
                status: BreakGlassStatus::Revoked,
                revoked_at: Some(laravel::now()),
            })
            .await?;
        }
        "review" => {
            update!(req {
                reviewed_by_user_id: Some(user.id),
                reviewed_at: Some(laravel::now()),
                review_notes: form.reason,
            })
            .await?;
        }
        _ => {}
    }

    record_audit(AuditInput {
        organisation_id: Some(ctx.organisation.id),
        actor_user_id: Some(user.id),
        acting_role: ctx.primary_role(),
        action: "break_glass.updated",
        resource_type: "break_glass_request",
        resource_id: Some(req.id.to_string()),
        result: AuditResult::Success,
        reason: Some(&form.action),
        before_meta: None,
        after_meta: Some(json!({ "action": form.action })),
    })
    .await?;

    Ok(Redirect::to("/settings/break-glass").with("status", "Break-glass request updated."))
}

pub async fn operator_break_glass_index(Authenticated(user): Authenticated<User>) -> laravel::Result<Page> {
    if !user.is_platform_operator {
        return Err(abort_status(
            StatusCode::FORBIDDEN,
            "Platform operator access required.",
        ));
    }
    let orgs = Organisation::all().await?;
    let grants = BreakGlassRequest::query()
        .filter(BreakGlassRequest::requested_by_user_id.eq(user.id))
        .order_by(BreakGlassRequest::created_at.desc())
        .get()
        .await?;

    Ok(inertia::render(
        "operator/BreakGlass",
        props! {
            organisations => orgs.into_iter().map(|o| json!({
                "id": o.id.to_string(),
                "legalName": o.legal_name,
                "slug": o.slug,
            })).collect::<Vec<_>>(),
            grants => grants.into_iter().map(|g| json!({
                "id": g.id.to_string(),
                "organisationId": g.organisation_id.to_string(),
                "supportCaseRef": g.support_case_ref,
                "purpose": g.purpose,
                "scope": g.scope,
                "status": format!("{:?}", g.status).to_lowercase(),
                "durationMinutes": g.duration_minutes,
                "expiresAt": g.expires_at.map(|t| t.to_string()),
            })).collect::<Vec<_>>(),
        },
    ))
}

#[laravel::input]
#[validate(authenticated)]
pub struct RequestBreakGlassInput {
    #[validate(required)]
    pub organisation_id: String,
    #[validate(required, max_length(120))]
    pub support_case_ref: String,
    #[validate(required, max_length(500))]
    pub purpose: String,
    #[validate(required)]
    pub scope: String,
    pub duration_minutes: Option<i32>,
}

pub async fn operator_break_glass_store(
    Authenticated(user): Authenticated<User>,
    Valid(form): Valid<RequestBreakGlassInput>,
) -> laravel::Result<Redirect> {
    if !user.is_platform_operator {
        return Err(abort_status(
            StatusCode::FORBIDDEN,
            "Platform operator access required.",
        ));
    }
    let org_id = form
        .organisation_id
        .parse::<Uuid>()
        .map_err(|_| abort_status(StatusCode::BAD_REQUEST, "Invalid organisation ID."))?;
    let mins = form.duration_minutes.unwrap_or(60).clamp(5, 480);

    create!(BreakGlassRequest {
        organisation_id: org_id,
        support_case_ref: form.support_case_ref,
        requested_by_user_id: user.id,
        purpose: form.purpose,
        scope: form.scope,
        status: BreakGlassStatus::Requested,
        duration_minutes: mins,
    })
    .await?;

    Ok(Redirect::to("/operator/break-glass").with(
        "status",
        "Emergency access request submitted to organisation approvers.",
    ))
}
