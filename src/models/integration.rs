use laravel::model::model;
use laravel::str::Uuid;
use laravel::time::Timestamp;

use crate::enums::{AuditResult, BreakGlassStatus};

#[model]
pub struct ApiKey {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub name: String,
    #[serde(skip)]
    pub key_hash: String,
    pub prefix: String,
    pub scopes: serde_json::Value,
    pub purpose: Option<String>,
    pub destination: Option<String>,
    pub created_by_user_id: Option<Uuid>,
    pub last_used_at: Option<Timestamp>,
    pub expires_at: Option<Timestamp>,
    pub revoked_at: Option<Timestamp>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}

#[model]
pub struct WebhookEndpoint {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub url: String,
    #[serde(skip)]
    pub secret: String,
    pub events: serde_json::Value,
    #[default]
    pub active: bool,
    pub created_by_user_id: Option<Uuid>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
    pub deleted_at: Option<Timestamp>,
}

#[model]
pub struct WebhookDelivery {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub endpoint_id: Uuid,
    pub event: String,
    pub payload: serde_json::Value,
    #[default]
    pub status: String,
    #[default]
    pub attempts: i32,
    pub last_response_code: Option<i32>,
    pub last_error: Option<String>,
    pub delivered_at: Option<Timestamp>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}

#[model]
pub struct ExportRequest {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub requested_by_user_id: Option<Uuid>,
    pub export_type: String,
    pub params: Option<serde_json::Value>,
    #[default]
    pub status: String,
    pub started_at: Option<Timestamp>,
    #[default]
    pub attempts: i32,
    pub object_key: Option<String>,
    pub row_count: Option<i64>,
    pub error: Option<String>,
    pub expires_at: Option<Timestamp>,
    pub completed_at: Option<Timestamp>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}

#[model]
pub struct OrganisationSsoProvider {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub provider_key: String,
    pub issuer: String,
    pub client_id: String,
    pub domain: String,
    #[default]
    pub enabled: bool,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}

#[model]
pub struct ScimCredential {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub name: String,
    #[serde(skip)]
    pub token_hash: String,
    pub prefix: String,
    #[default]
    pub allow_organisation_admin: bool,
    pub created_by_user_id: Option<Uuid>,
    pub last_used_at: Option<Timestamp>,
    pub expires_at: Option<Timestamp>,
    pub revoked_at: Option<Timestamp>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}

#[model]
pub struct RetentionPolicy {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub resource_type: String,
    pub disposal_class: Option<String>,
    pub jurisdiction: Option<String>,
    pub retention_days: Option<i32>,
    pub action: String,
    pub disposal_authority_ref: Option<String>,
    #[default]
    pub active: bool,
    pub created_by_user_id: Option<Uuid>,
    pub approved_by_user_id: Option<Uuid>,
    pub approved_at: Option<Timestamp>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
    pub deleted_at: Option<Timestamp>,
}

#[model]
pub struct DisposalAuthoritySignoff {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub jurisdiction: String,
    pub disposal_class: String,
    pub catalogue_version: String,
    pub authority_reference: String,
    #[default]
    pub permanent: bool,
    pub minimum_retention_days: Option<i32>,
    pub notes: Option<String>,
    pub signed_off_by_user_id: Uuid,
    pub signed_off_at: Timestamp,
    pub superseded_at: Option<Timestamp>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}

#[model(table = "destruction_register")]
pub struct DestructionRegisterEntry {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub resource_type: String,
    pub resource_id: String,
    pub disposal_class: String,
    pub jurisdiction: String,
    pub authority_reference: String,
    pub policy_id: Uuid,
    pub destroyed_at: Timestamp,
    pub correlation_id: String,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}

#[model]
pub struct LegalHold {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub resource_type: String,
    pub resource_id: String,
    pub reason: String,
    pub placed_by_user_id: Option<Uuid>,
    pub released_by_user_id: Option<Uuid>,
    pub released_at: Option<Timestamp>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}

#[model]
pub struct AuditEvent {
    pub id: Uuid,
    pub organisation_id: Option<Uuid>,
    pub occurred_at: Timestamp,
    pub actor_user_id: Option<Uuid>,
    pub acting_role: Option<String>,
    pub session_id: Option<String>,
    pub action: String,
    pub resource_type: String,
    pub resource_id: Option<String>,
    pub result: AuditResult,
    pub reason: Option<String>,
    pub ip_address: Option<String>,
    pub user_agent: Option<String>,
    pub correlation_id: Option<String>,
    pub before_meta: Option<serde_json::Value>,
    pub after_meta: Option<serde_json::Value>,
    pub prev_hash: Option<String>,
    pub hash: String,
}

#[model]
pub struct AuditIntegrityCheckpoint {
    pub id: Uuid,
    pub organisation_id: Option<Uuid>,
    pub period_start: Timestamp,
    pub period_end: Timestamp,
    pub event_count: i64,
    pub start_hash: String,
    pub end_hash: String,
    pub verified_at: Option<Timestamp>,
    pub verified_by: Option<Uuid>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}

#[model]
pub struct AuditMonthlyReview {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub period_month: String,
    pub reviewed_by_user_id: Uuid,
    pub checklist: serde_json::Value,
    pub outcome: String,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}

#[model]
pub struct BreakGlassRequest {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub support_case_ref: String,
    pub requested_by_user_id: Uuid,
    pub purpose: String,
    pub scope: String,
    #[default]
    pub status: BreakGlassStatus,
    pub denial_reason: Option<String>,
    pub approved_by_user_id: Option<Uuid>,
    #[default]
    pub step_up_verified: bool,
    #[default]
    pub duration_minutes: i32,
    pub expires_at: Option<Timestamp>,
    pub activated_at: Option<Timestamp>,
    pub revoked_at: Option<Timestamp>,
    pub review_due_at: Option<Timestamp>,
    pub reviewed_at: Option<Timestamp>,
    pub reviewed_by_user_id: Option<Uuid>,
    pub review_notes: Option<String>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}
