use laravel::auth::Auth;
use laravel::http::{HeaderValue, Next, Request, Response, middleware};
use laravel::prelude::*;

use crate::models::User;
use crate::support::tenancy::resolve_tenant;

#[middleware]
pub async fn security_headers(request: Request, next: Next) -> laravel::Result<Response> {
    let mut response = next.run(request).await;
    let headers = response.headers_mut();
    headers.insert("X-Content-Type-Options", HeaderValue::from_static("nosniff"));
    headers.insert("X-Frame-Options", HeaderValue::from_static("DENY"));
    headers.insert(
        "Referrer-Policy",
        HeaderValue::from_static("strict-origin-when-cross-origin"),
    );
    headers.insert(
        "Permissions-Policy",
        HeaderValue::from_static("camera=(), microphone=(), geolocation=()"),
    );
    headers.insert(
        "Content-Security-Policy",
        HeaderValue::from_static(
            "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'",
        ),
    );
    Ok(response)
}

#[middleware]
pub async fn require_staff_context(auth: Auth<User>, request: Request, next: Next) -> laravel::Result<Response> {
    let Some(user) = auth.user().await? else {
        let return_to = request.path();
        return Ok(Redirect::to(format!("/sign-in?returnTo={}", urlencoding_minimal(return_to))).into_response());
    };

    if user.email_verified_at.is_none() {
        return Ok(Redirect::to("/verify-email").into_response());
    }

    let Some(ctx) = resolve_tenant(&request, &user).await? else {
        return Ok(Redirect::to("/select-organisation").into_response());
    };

    if ctx.is_applicant_only {
        return Ok(Redirect::to("/portal").into_response());
    }

    if !ctx.has_second_factor {
        return Ok(Redirect::to("/mfa/enrol").into_response());
    }

    Ok(next.run(request).await)
}

#[middleware]
pub async fn require_applicant_context(auth: Auth<User>, request: Request, next: Next) -> laravel::Result<Response> {
    let Some(user) = auth.user().await? else {
        return Ok(Redirect::to("/sign-in?returnTo=%2Fportal").into_response());
    };

    if resolve_tenant(&request, &user).await?.is_none() {
        return Ok(Redirect::to("/select-organisation").into_response());
    }

    Ok(next.run(request).await)
}

#[middleware]
pub async fn require_operator_context(auth: Auth<User>, request: Request, next: Next) -> laravel::Result<Response> {
    let Some(user) = auth.user().await? else {
        return Ok(Redirect::to("/sign-in?returnTo=%2Foperator%2Fbreak-glass").into_response());
    };

    if !user.is_platform_operator {
        laravel::abort!(403);
    }

    if !user.has_second_factor().await? {
        return Ok(Redirect::to("/mfa/enrol").into_response());
    }

    Ok(next.run(request).await)
}

fn urlencoding_minimal(s: &str) -> String {
    let mut out = String::with_capacity(s.len());
    for b in s.bytes() {
        match b {
            b'A'..=b'Z' | b'a'..=b'z' | b'0'..=b'9' | b'-' | b'_' | b'.' | b'~' => {
                out.push(b as char);
            }
            _ => out.push_str(&format!("%{b:02X}")),
        }
    }
    out
}
