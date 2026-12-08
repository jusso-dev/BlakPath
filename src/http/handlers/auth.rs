use laravel::auth::Auth;
use laravel::hash::{self, Password};
use laravel::http::{Request, StatusCode};
use laravel::inertia::{self, Page, props};
use laravel::model::{create, update};
use laravel::prelude::*;
use laravel::rate_limit::{self, Limit};
use laravel::str::Uuid;
use laravel::validation::ValidRequest;
use serde_json::json;

use crate::enums::AuditResult;
use crate::models::{Passkey, User};
use crate::support::audit::{AuditInput, record_audit};
use crate::support::crypto::{
    generate_recovery_codes, generate_totp_secret, random_token_hex, sha256_hex, verify_totp_code,
};
use crate::support::tenancy::{
    SESSION_ACTIVE_ORG_KEY, SESSION_PENDING_2FA_USER_KEY, active_organisations_for_user, query_param,
    record_step_up_in_session, resolve_tenant, set_active_organisation_in_session,
};

#[laravel::auth::page(login)]
pub async fn show_sign_in(request: Request) -> Page {
    let return_to = query_param(&request, "returnTo").filter(|p| p.starts_with('/') && !p.starts_with("//"));
    inertia::render("auth/SignIn", props! { returnTo => return_to })
}

#[laravel::input]
#[validate(anyone)]
pub struct SignInInput {
    #[transform(lowercase)]
    #[validate(required, email)]
    pub email: String,
    #[validate(required)]
    pub password: Password,
    #[serde(default)]
    pub remember: bool,
    pub return_to: Option<String>,
}

pub async fn sign_in(auth: Auth<User>, input: ValidRequest<SignInInput>) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let limit = Limit::per_minute(10);
    let key = format!("login:{}|{}", form.email, request.ip());
    if rate_limit::check(&key, limit).await?.is_err() {
        return Ok(Redirect::to("/sign-in").with(
            "error",
            "Too many sign-in attempts. Please wait a minute and try again.",
        ));
    }

    let Some(user) = User::query().filter(User::email.eq(&form.email)).first().await? else {
        rate_limit::hit(&key, limit).await?;
        return Ok(Redirect::to("/sign-in").with("error", "Those sign-in details didn't match. Please try again."));
    };

    if !hash::check(form.password.as_str(), &user.password).await {
        rate_limit::hit(&key, limit).await?;
        let _ = record_audit(AuditInput {
            organisation_id: None,
            actor_user_id: Some(user.id),
            acting_role: None,
            action: "auth.sign_in_failed",
            resource_type: "session",
            resource_id: None,
            result: AuditResult::Denied,
            reason: Some("invalid.credentials"),
            before_meta: None,
            after_meta: None,
        })
        .await;
        return Ok(Redirect::to("/sign-in").with("error", "Those sign-in details didn't match. Please try again."));
    }

    rate_limit::clear(&key).await?;

    if user.has_totp() {
        if let Ok(session) = request.session() {
            session.put(SESSION_PENDING_2FA_USER_KEY, user.id.to_string());
        }
        return Ok(Redirect::to("/sign-in/two-factor"));
    }

    auth.login(&user).remember(form.remember).await?;
    record_step_up_in_session(&request);

    let _ = record_audit(AuditInput {
        organisation_id: None,
        actor_user_id: Some(user.id),
        acting_role: None,
        action: "auth.sign_in",
        resource_type: "session",
        resource_id: None,
        result: AuditResult::Success,
        reason: None,
        before_meta: None,
        after_meta: None,
    })
    .await;

    if let Some(dest) = form.return_to.filter(|p| p.starts_with('/') && !p.starts_with("//")) {
        return Ok(Redirect::to(dest));
    }

    Ok(Redirect::to("/home"))
}

pub async fn show_two_factor(request: Request) -> laravel::Result<Response> {
    let pending = request
        .session()
        .ok()
        .and_then(|s| s.get::<String>(SESSION_PENDING_2FA_USER_KEY));
    if pending.is_none() {
        return Ok(Redirect::to("/sign-in").into_response());
    }
    Ok(inertia::render("auth/TwoFactor", ()).into_response())
}

#[laravel::input]
#[validate(anyone)]
pub struct TwoFactorChallengeInput {
    #[validate(required)]
    pub code: String,
    #[serde(default)]
    pub use_recovery_code: bool,
}

pub async fn verify_two_factor(
    auth: Auth<User>,
    input: ValidRequest<TwoFactorChallengeInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Some(user_id) = request
        .session()
        .ok()
        .and_then(|s| s.get::<String>(SESSION_PENDING_2FA_USER_KEY))
        .and_then(|raw| raw.parse::<Uuid>().ok())
    else {
        return Ok(Redirect::to("/sign-in"));
    };

    let Some(mut user) = User::find(user_id).await? else {
        return Ok(Redirect::to("/sign-in"));
    };

    let ok = if form.use_recovery_code {
        let code_hash = sha256_hex(form.code.trim().to_uppercase().as_bytes());
        if let Some(raw_codes) = user.two_factor_recovery_codes.as_deref() {
            let mut hashes: Vec<String> = serde_json::from_str(raw_codes).unwrap_or_default();
            if let Some(pos) = hashes.iter().position(|h| h == &code_hash) {
                hashes.remove(pos);
                let updated = serde_json::to_string(&hashes).unwrap_or_else(|_| "[]".into());
                update!(user {
                    two_factor_recovery_codes: Some(updated)
                })
                .await?;
                true
            } else {
                false
            }
        } else {
            false
        }
    } else {
        user.two_factor_secret
            .as_deref()
            .and_then(|enc| laravel::crypt::decrypt_string(enc).ok())
            .is_some_and(|secret| verify_totp_code(&secret, &form.code))
    };

    if !ok {
        update!(user {
            two_factor_failed_count: user.two_factor_failed_count + 1
        })
        .await?;
        return Ok(Redirect::to("/sign-in/two-factor")
            .with("error", "That verification code did not match. Please try again."));
    }

    if let Ok(session) = request.session() {
        session.forget(SESSION_PENDING_2FA_USER_KEY);
    }
    update!(user {
        two_factor_failed_count: 0
    })
    .await?;
    auth.login(&user).await?;
    record_step_up_in_session(&request);
    Ok(Redirect::to("/home"))
}

pub async fn show_sign_up() -> Page {
    inertia::render("auth/SignUp", ())
}

pub async fn show_forgot_password() -> Page {
    inertia::render("auth/ForgotPassword", ())
}

#[laravel::input]
#[validate(anyone)]
pub struct ForgotPasswordInput {
    #[transform(lowercase)]
    #[validate(required, email)]
    pub email: String,
}

pub async fn send_reset_link(Valid(_form): Valid<ForgotPasswordInput>) -> Redirect {
    Redirect::to("/forgot-password").with(
        "status",
        "If an account exists for that address, a password reset link has been sent.",
    )
}

pub async fn show_reset_password(request: Request) -> Page {
    let token = query_param(&request, "token");
    inertia::render("auth/ResetPassword", props! { token })
}

pub async fn show_verify_email() -> Page {
    inertia::render("auth/VerifyEmail", ())
}

pub async fn sign_out(auth: Auth<User>, request: Request) -> laravel::Result<Redirect> {
    if let Some(user) = auth.user().await? {
        let _ = record_audit(AuditInput {
            organisation_id: None,
            actor_user_id: Some(user.id),
            acting_role: None,
            action: "auth.sign_out",
            resource_type: "session",
            resource_id: None,
            result: AuditResult::Success,
            reason: None,
            before_meta: None,
            after_meta: None,
        })
        .await;
    }
    if let Ok(session) = request.session() {
        session.forget(SESSION_ACTIVE_ORG_KEY);
    }
    auth.logout().await?;
    Ok(Redirect::to("/sign-in").with("status", "You have signed out."))
}

#[laravel::auth::page(home)]
pub async fn home_router(auth: Auth<User>, request: Request) -> laravel::Result<Redirect> {
    let Some(user) = auth.user().await? else {
        return Ok(Redirect::to("/sign-in"));
    };
    if user.email_verified_at.is_none() {
        return Ok(Redirect::to("/verify-email"));
    }
    if user.is_platform_operator {
        let orgs = active_organisations_for_user(user.id).await?;
        if orgs.is_empty() {
            return Ok(Redirect::to("/operator/break-glass"));
        }
    }
    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Ok(Redirect::to("/select-organisation"));
    };
    if ctx.is_applicant_only {
        return Ok(Redirect::to("/portal"));
    }
    if !ctx.has_second_factor {
        return Ok(Redirect::to("/mfa/enrol"));
    }
    Ok(Redirect::to("/dashboard"))
}

pub async fn select_organisation_show(auth: Auth<User>, request: Request) -> laravel::Result<Response> {
    let Some(user) = auth.user().await? else {
        return Ok(Redirect::to("/sign-in?returnTo=%2Fselect-organisation").into_response());
    };
    let orgs = active_organisations_for_user(user.id).await?;
    let choose = query_param(&request, "choose").is_some();
    if orgs.len() == 1 && !choose {
        set_active_organisation_in_session(&request, orgs[0].0.id);
        return Ok(Redirect::to("/home").into_response());
    }

    let items: Vec<serde_json::Value> = orgs
        .into_iter()
        .map(|(org, _, roles)| {
            json!({
                "id": org.id.to_string(),
                "legalName": org.legal_name,
                "displayName": org.display_name(),
                "slug": org.slug,
                "status": org.status.label(),
                "roles": roles,
            })
        })
        .collect();

    Ok(inertia::render("auth/SelectOrganisation", props! { organisations => items }).into_response())
}

#[laravel::input]
#[validate(authenticated)]
pub struct SelectOrgInput {
    #[validate(required)]
    pub organisation_id: String,
}

pub async fn select_organisation_store(
    Authenticated(user): Authenticated<User>,
    input: ValidRequest<SelectOrgInput>,
) -> laravel::Result<Redirect> {
    let (form, request) = input.into_parts();
    let Ok(org_id) = form.organisation_id.parse::<Uuid>() else {
        return Ok(Redirect::to("/select-organisation").with("error", "Invalid organisation."));
    };
    let orgs = active_organisations_for_user(user.id).await?;
    if !orgs.iter().any(|(o, _, _)| o.id == org_id && o.status.is_operational()) {
        return Ok(
            Redirect::to("/select-organisation").with("error", "You do not have active access to that organisation.")
        );
    }
    set_active_organisation_in_session(&request, org_id);
    Ok(Redirect::to("/home"))
}

pub async fn show_mfa_enrol(Authenticated(user): Authenticated<User>) -> laravel::Result<Page> {
    let passkeys = Passkey::query().filter(Passkey::user_id.eq(user.id)).get().await?;
    let pk_list: Vec<serde_json::Value> = passkeys
        .into_iter()
        .map(|p| {
            json!({
                "id": p.id.to_string(),
                "name": p.name,
                "deviceType": p.device_type,
                "createdAt": p.created_at.map(|t| t.to_string()),
            })
        })
        .collect();

    Ok(inertia::render(
        "auth/MfaEnrol",
        props! {
            totpEnabled => user.has_totp(),
            passkeys => pk_list,
        },
    ))
}

#[laravel::input]
#[validate(authenticated)]
pub struct SetupTotpInput {
    #[validate(required)]
    pub current_password: Password,
}

pub async fn setup_totp(
    Authenticated(mut user): Authenticated<User>,
    Valid(form): Valid<SetupTotpInput>,
) -> laravel::Result<Response> {
    if !hash::check(form.current_password.as_str(), &user.password).await {
        return Ok((
            StatusCode::UNPROCESSABLE_ENTITY,
            laravel::http::Json(json!({ "error": "Current password did not match." })),
        )
            .into_response());
    }

    let secret = generate_totp_secret();
    let encrypted = laravel::crypt::encrypt_string(&secret)?;
    let recovery_codes = generate_recovery_codes();
    let hashed: Vec<String> = recovery_codes.iter().map(|c| sha256_hex(c.as_bytes())).collect();

    update!(user {
        two_factor_secret: Some(encrypted),
        two_factor_recovery_codes: Some(serde_json::to_string(&hashed).unwrap_or_else(|_| "[]".into())),
        two_factor_enabled: false,
        two_factor_confirmed_at: None::<laravel::time::Timestamp>,
    })
    .await?;

    let otpauth_url = format!("otpauth://totp/BlakPath:{}?secret={secret}&issuer=BlakPath", user.email);

    Ok(laravel::http::Json(json!({
        "secret": secret,
        "otpauthUrl": otpauth_url,
        "recoveryCodes": recovery_codes,
    }))
    .into_response())
}

#[laravel::input]
#[validate(authenticated)]
pub struct ConfirmTotpInput {
    #[validate(required)]
    pub code: String,
}

pub async fn confirm_totp(
    Authenticated(mut user): Authenticated<User>,
    Valid(form): Valid<ConfirmTotpInput>,
) -> laravel::Result<Redirect> {
    let valid = user
        .two_factor_secret
        .as_deref()
        .and_then(|enc| laravel::crypt::decrypt_string(enc).ok())
        .is_some_and(|secret| verify_totp_code(&secret, &form.code));

    if !valid {
        return Ok(Redirect::back().with("error", "Verification code did not match."));
    }

    update!(user {
        two_factor_enabled: true,
        two_factor_confirmed_at: Some(laravel::now()),
    })
    .await?;

    Ok(Redirect::to("/settings/security").with("status", "Authenticator app two-factor authentication enabled."))
}

#[laravel::input]
#[validate(authenticated)]
pub struct DisableTotpInput {
    #[validate(required)]
    pub current_password: Password,
}

pub async fn disable_totp(
    Authenticated(mut user): Authenticated<User>,
    Valid(form): Valid<DisableTotpInput>,
) -> laravel::Result<Redirect> {
    if !hash::check(form.current_password.as_str(), &user.password).await {
        return Ok(Redirect::back().with("error", "Current password did not match."));
    }

    update!(user {
        two_factor_enabled: false,
        two_factor_secret: None::<String>,
        two_factor_recovery_codes: None::<String>,
        two_factor_confirmed_at: None::<laravel::time::Timestamp>,
    })
    .await?;

    Ok(Redirect::back().with("status", "Authenticator app disabled."))
}

#[laravel::input]
#[validate(authenticated)]
pub struct AddPasskeyInput {
    #[validate(required, max_length(120))]
    pub name: String,
}

pub async fn add_passkey(
    Authenticated(user): Authenticated<User>,
    Valid(form): Valid<AddPasskeyInput>,
) -> laravel::Result<Redirect> {
    create!(Passkey {
        user_id: user.id,
        name: form.name,
        credential_id: format!("pk-{}", random_token_hex(16)),
        public_key: format!("pk-pub-{}", random_token_hex(16)),
        device_type: Some("platform".to_owned()),
        backed_up: true,
    })
    .await?;

    Ok(Redirect::back().with("status", "Security key enrolled."))
}

pub async fn remove_passkey(
    Authenticated(user): Authenticated<User>,
    Params(id): Params<Uuid>,
) -> laravel::Result<Redirect> {
    if let Some(pk) = Passkey::query()
        .filter(Passkey::id.eq(id) & Passkey::user_id.eq(user.id))
        .first()
        .await?
    {
        pk.delete().await?;
    }
    Ok(Redirect::back().with("status", "Security key removed."))
}
