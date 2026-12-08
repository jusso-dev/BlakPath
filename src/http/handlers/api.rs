use laravel::http::{Json, Request, StatusCode};
use laravel::model::update;
use serde_json::{Value, json};

use crate::config::blakpath::BlakPathConfig;
use crate::models::{ApiKey, Application, Decision, FeatureFlag, Meeting, Organisation};
use crate::support::crypto::{sha256_hex, unseal_field};

const FORBIDDEN_MCP_FRAGMENTS: &[&str] = &[
    "score",
    "rank",
    "predict",
    "approve",
    "reject",
    "determine",
    "finalise",
    "decide",
    "create",
    "update",
    "delete",
    "sign",
    "revoke",
    "vote",
    "classif",
];

pub async fn live() -> Json<Value> {
    Json(json!({ "status": "ok", "service": "blakpath" }))
}

pub async fn ready() -> (StatusCode, Json<Value>) {
    match Organisation::query().limit(1).get().await {
        Ok(_) => (
            StatusCode::OK,
            Json(json!({
                "status": "ready",
                "database": "ok",
                "scanner": "configured",
            })),
        ),
        Err(err) => (
            StatusCode::SERVICE_UNAVAILABLE,
            Json(json!({
                "status": "degraded",
                "database": err.to_string(),
            })),
        ),
    }
}

pub async fn health() -> (StatusCode, Json<Value>) {
    ready().await
}

async fn authenticate_api_key(request: &Request) -> laravel::Result<Option<ApiKey>> {
    let Some(auth_header) = request.header("authorization") else {
        return Ok(None);
    };
    let Some(token) = auth_header.strip_prefix("Bearer ").map(str::trim) else {
        return Ok(None);
    };
    if token.is_empty() {
        return Ok(None);
    }
    let key_hash = sha256_hex(token.as_bytes());
    let Some(mut key) = ApiKey::query()
        .filter(ApiKey::key_hash.eq(&key_hash) & ApiKey::revoked_at.is_null())
        .first()
        .await?
    else {
        return Ok(None);
    };
    update!(key {
        last_used_at: Some(laravel::now())
    })
    .await?;
    Ok(Some(key))
}

fn key_has_scope(key: &ApiKey, scope: &str) -> bool {
    key.scopes
        .as_array()
        .is_some_and(|arr| arr.iter().any(|v| v.as_str() == Some(scope)))
}

pub async fn v1_applications(request: Request) -> laravel::Result<(StatusCode, Json<Value>)> {
    let Some(key) = authenticate_api_key(&request).await? else {
        return Ok((
            StatusCode::UNAUTHORIZED,
            Json(json!({ "error": "Authentication required." })),
        ));
    };
    if !key_has_scope(&key, "applications:read") {
        return Ok((
            StatusCode::FORBIDDEN,
            Json(json!({ "error": "Insufficient API key scope." })),
        ));
    }

    let apps = Application::query()
        .filter(Application::organisation_id.eq(key.organisation_id) & Application::deleted_at.is_null())
        .order_by(Application::created_at.desc())
        .limit(100)
        .get()
        .await?;

    let items: Vec<Value> = apps
        .into_iter()
        .map(|a| {
            json!({
                "id": a.id.to_string(),
                "reference": a.reference,
                "status": a.status.as_str(),
                "priority": format!("{:?}", a.priority).to_lowercase(),
                "createdAt": a.created_at.map(|t| t.to_string()),
            })
        })
        .collect();

    Ok((StatusCode::OK, Json(json!({ "data": items }))))
}

/// Triple-gated read-only JSON-RPC 2.0 MCP server.
/// BlakPath never exposes determination, scoring, or mutation tools.
pub async fn mcp(request: Request) -> laravel::Result<(StatusCode, Json<Value>)> {
    let cfg = BlakPathConfig::from_env();
    if !cfg.ai_features_enabled {
        return Ok((
            StatusCode::FORBIDDEN,
            Json(json!({ "error": "AI features are disabled by platform configuration." })),
        ));
    }

    let Some(key) = authenticate_api_key(&request).await? else {
        return Ok((
            StatusCode::UNAUTHORIZED,
            Json(json!({ "error": "Valid API key required." })),
        ));
    };

    let tenant_enabled = FeatureFlag::query()
        .filter(
            FeatureFlag::organisation_id.eq(Some(key.organisation_id))
                & FeatureFlag::key.eq("ai_features")
                & FeatureFlag::enabled.eq(true),
        )
        .first()
        .await?
        .is_some();
    if !tenant_enabled {
        return Ok((
            StatusCode::FORBIDDEN,
            Json(json!({ "error": "Organisation has not opted in to AI/MCP read-only tools." })),
        ));
    }

    let has_pii = key_has_scope(&key, "mcp:read-pii");
    if !has_pii && !key_has_scope(&key, "mcp:read") {
        return Ok((
            StatusCode::FORBIDDEN,
            Json(json!({ "error": "Missing mcp:read scope." })),
        ));
    }

    let body: Value = request.json().unwrap_or_else(|_| json!({}));
    let id = body.get("id").cloned().unwrap_or(Value::Null);
    let method = body.get("method").and_then(|v| v.as_str()).unwrap_or("");

    let tools = [
        "list_applications",
        "list_decisions",
        "list_meetings",
        "organisation_stats",
    ];
    for t in tools {
        debug_assert!(
            !FORBIDDEN_MCP_FRAGMENTS.iter().any(|f| t.contains(f)),
            "Forbidden MCP tool detected: {t}"
        );
    }

    match method {
        "tools/list" => Ok((
            StatusCode::OK,
            Json(json!({
                "jsonrpc": "2.0",
                "id": id,
                "result": {
                    "tools": tools.iter().map(|name| json!({ "name": name, "readOnly": true })).collect::<Vec<_>>()
                }
            })),
        )),
        "tools/call" => {
            let name = body.pointer("/params/name").and_then(|v| v.as_str()).unwrap_or("");
            if FORBIDDEN_MCP_FRAGMENTS.iter().any(|f| name.to_lowercase().contains(f)) {
                return Ok((
                    StatusCode::FORBIDDEN,
                    Json(json!({
                        "jsonrpc": "2.0",
                        "id": id,
                        "error": { "code": -32601, "message": "Forbidden tool name." }
                    })),
                ));
            }
            let result = match name {
                "list_applications" => {
                    let apps = Application::query()
                        .filter(
                            Application::organisation_id.eq(key.organisation_id) & Application::deleted_at.is_null(),
                        )
                        .limit(50)
                        .get()
                        .await?;
                    json!(
                        apps.into_iter()
                            .map(|a| {
                                if has_pii {
                                    json!({
                                        "id": a.id.to_string(),
                                        "reference": a.reference,
                                        "applicantName": unseal_field(&a.applicant_name),
                                        "status": a.status.as_str(),
                                    })
                                } else {
                                    json!({
                                        "id": a.id.to_string(),
                                        "reference": a.reference,
                                        "status": a.status.as_str(),
                                    })
                                }
                            })
                            .collect::<Vec<_>>()
                    )
                }
                "list_decisions" => {
                    let decs = Decision::query()
                        .filter(Decision::organisation_id.eq(key.organisation_id))
                        .limit(50)
                        .get()
                        .await?;
                    json!(
                        decs.into_iter()
                            .map(|d| json!({
                                "id": d.id.to_string(),
                                "status": format!("{:?}", d.status).to_lowercase(),
                                "finalOutcome": d.final_outcome.map(|o| o.as_str()),
                            }))
                            .collect::<Vec<_>>()
                    )
                }
                "list_meetings" => {
                    let ms = Meeting::query()
                        .filter(Meeting::organisation_id.eq(key.organisation_id))
                        .limit(50)
                        .get()
                        .await?;
                    json!(
                        ms.into_iter()
                            .map(|m| json!({
                                "id": m.id.to_string(),
                                "title": m.title,
                                "scheduledStart": m.scheduled_start.to_string(),
                            }))
                            .collect::<Vec<_>>()
                    )
                }
                "organisation_stats" => {
                    let count = Application::query()
                        .filter(
                            Application::organisation_id.eq(key.organisation_id) & Application::deleted_at.is_null(),
                        )
                        .count()
                        .await?;
                    json!({ "totalApplications": count })
                }
                _ => {
                    return Ok((
                        StatusCode::NOT_FOUND,
                        Json(json!({
                            "jsonrpc": "2.0",
                            "id": id,
                            "error": { "code": -32601, "message": "Unknown read-only tool." }
                        })),
                    ));
                }
            };
            Ok((
                StatusCode::OK,
                Json(json!({ "jsonrpc": "2.0", "id": id, "result": result })),
            ))
        }
        _ => Ok((
            StatusCode::BAD_REQUEST,
            Json(json!({
                "jsonrpc": "2.0",
                "id": id,
                "error": { "code": -32601, "message": "Unsupported JSON-RPC method." }
            })),
        )),
    }
}
