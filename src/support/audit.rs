use laravel::model::create;
use laravel::str::Uuid;
use serde_json::{Map, Value};

use crate::enums::AuditResult;
use crate::models::{AuditEvent, AuditIntegrityCheckpoint};
use crate::support::crypto::sha256_hex;

const FORBIDDEN_KEY_FRAGMENTS: &[&str] = &[
    "password",
    "secret",
    "token",
    "totp",
    "recovery",
    "email",
    "phone",
    "address",
    "applicant_name",
    "relative_name",
    "body",
    "note",
    "notes",
    "answers",
    "file_name",
    "filename",
    "rationale",
    "minutes",
];

pub fn redact_meta(input: Option<Value>) -> Option<Value> {
    let val = input?;
    match val {
        Value::Object(map) => {
            let mut clean = Map::new();
            for (k, v) in map {
                let lower = k.to_lowercase();
                if FORBIDDEN_KEY_FRAGMENTS.iter().any(|frag| lower.contains(frag)) {
                    continue;
                }
                match v {
                    Value::String(s) => {
                        let truncated: String = s.chars().take(120).collect();
                        clean.insert(k, Value::String(truncated));
                    }
                    Value::Bool(_) | Value::Number(_) | Value::Null => {
                        clean.insert(k, v);
                    }
                    Value::Array(arr) => {
                        clean.insert(k, Value::Number(arr.len().into()));
                    }
                    Value::Object(_) => {}
                }
            }
            if clean.is_empty() {
                None
            } else {
                Some(Value::Object(clean))
            }
        }
        _ => None,
    }
}

fn sanitize_reason(reason: Option<&str>) -> Option<String> {
    let raw = reason?.trim();
    if raw.is_empty() {
        return None;
    }
    let coded: String = raw
        .chars()
        .map(|c| {
            if c.is_ascii_alphanumeric() || c == '.' || c == '_' || c == '-' {
                c.to_ascii_lowercase()
            } else {
                '_'
            }
        })
        .take(80)
        .collect();
    Some(coded)
}

#[allow(clippy::too_many_arguments)]
fn compute_event_hash(
    org_id: Option<Uuid>,
    occurred_epoch_secs: i64,
    actor_user_id: Option<Uuid>,
    action: &str,
    resource_type: &str,
    resource_id: Option<&str>,
    result: AuditResult,
    reason: Option<&str>,
    prev_hash: Option<&str>,
) -> String {
    let payload = serde_json::json!({
        "action": action,
        "actor_user_id": actor_user_id.map(|u| u.to_string()),
        "occurred_at": occurred_epoch_secs,
        "organisation_id": org_id.map(|u| u.to_string()),
        "prev_hash": prev_hash,
        "reason": reason,
        "resource_id": resource_id,
        "resource_type": resource_type,
        "result": result,
    });
    sha256_hex(payload.to_string().as_bytes())
}

pub struct AuditInput<'a> {
    pub organisation_id: Option<Uuid>,
    pub actor_user_id: Option<Uuid>,
    pub acting_role: Option<&'a str>,
    pub action: &'a str,
    pub resource_type: &'a str,
    pub resource_id: Option<String>,
    pub result: AuditResult,
    pub reason: Option<&'a str>,
    pub before_meta: Option<Value>,
    pub after_meta: Option<Value>,
}

pub async fn record_audit(input: AuditInput<'_>) -> laravel::Result<AuditEvent> {
    let tip = match input.organisation_id {
        Some(org_id) => {
            AuditEvent::query()
                .filter(AuditEvent::organisation_id.eq(Some(org_id)))
                .order_by(AuditEvent::occurred_at.desc())
                .order_by(AuditEvent::id.desc())
                .first()
                .await?
        }
        None => {
            AuditEvent::query()
                .filter(AuditEvent::organisation_id.is_null())
                .order_by(AuditEvent::occurred_at.desc())
                .order_by(AuditEvent::id.desc())
                .first()
                .await?
        }
    };

    let prev_hash = tip.map(|e| e.hash);
    let occurred_at = crate::support::crypto::now_ts();
    let clean_reason = sanitize_reason(input.reason);
    let hash = compute_event_hash(
        input.organisation_id,
        occurred_at.as_second(),
        input.actor_user_id,
        input.action,
        input.resource_type,
        input.resource_id.as_deref(),
        input.result,
        clean_reason.as_deref(),
        prev_hash.as_deref(),
    );

    create!(AuditEvent {
        organisation_id: input.organisation_id,
        occurred_at,
        actor_user_id: input.actor_user_id,
        acting_role: input.acting_role.map(str::to_owned),
        action: input.action,
        resource_type: input.resource_type,
        resource_id: input.resource_id,
        result: input.result,
        reason: clean_reason,
        before_meta: redact_meta(input.before_meta),
        after_meta: redact_meta(input.after_meta),
        prev_hash,
        hash,
    })
    .await
}

pub struct ChainVerificationResult {
    pub valid: bool,
    pub checked_count: usize,
    pub head_hash: Option<String>,
    pub broken_event_id: Option<Uuid>,
}

pub async fn verify_audit_chain(
    organisation_id: Option<Uuid>,
    save_checkpoint: bool,
) -> laravel::Result<ChainVerificationResult> {
    let events = match organisation_id {
        Some(org_id) => {
            AuditEvent::query()
                .filter(AuditEvent::organisation_id.eq(Some(org_id)))
                .order_by(AuditEvent::occurred_at.asc())
                .order_by(AuditEvent::id.asc())
                .get()
                .await?
        }
        None => {
            AuditEvent::query()
                .filter(AuditEvent::organisation_id.is_null())
                .order_by(AuditEvent::occurred_at.asc())
                .order_by(AuditEvent::id.asc())
                .get()
                .await?
        }
    };

    let mut expected_prev: Option<String> = None;
    for ev in &events {
        if ev.prev_hash != expected_prev {
            return Ok(ChainVerificationResult {
                valid: false,
                checked_count: events.len(),
                head_hash: expected_prev,
                broken_event_id: Some(ev.id),
            });
        }
        let recomputed = compute_event_hash(
            ev.organisation_id,
            ev.occurred_at.as_second(),
            ev.actor_user_id,
            &ev.action,
            &ev.resource_type,
            ev.resource_id.as_deref(),
            ev.result,
            ev.reason.as_deref(),
            ev.prev_hash.as_deref(),
        );
        if recomputed != ev.hash {
            return Ok(ChainVerificationResult {
                valid: false,
                checked_count: events.len(),
                head_hash: expected_prev,
                broken_event_id: Some(ev.id),
            });
        }
        expected_prev = Some(ev.hash.clone());
    }

    if save_checkpoint && !events.is_empty() {
        let first = &events[0];
        let last = &events[events.len() - 1];
        let _ = create!(AuditIntegrityCheckpoint {
            organisation_id,
            period_start: first.occurred_at,
            period_end: last.occurred_at,
            event_count: events.len() as i64,
            start_hash: first.hash.clone(),
            end_hash: last.hash.clone(),
            verified_at: Some(laravel::now()),
        })
        .await;
    }

    Ok(ChainVerificationResult {
        valid: true,
        checked_count: events.len(),
        head_hash: expected_prev,
        broken_event_id: None,
    })
}
