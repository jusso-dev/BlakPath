use laravel::model::model;
use laravel::str::Uuid;
use laravel::time::Timestamp;

use crate::enums::{ApplicationPriority, ApplicationStatus, EvidenceStatus, FamilyLinkStatus, ReviewStatus};

#[model]
pub struct Application {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub reference: String,
    pub reference_bidx: Option<String>,
    pub applicant_user_id: Option<Uuid>,
    pub applicant_name: String,
    pub applicant_name_bidx: Option<String>,
    pub applicant_name_tokens: Option<String>,
    #[default]
    pub status: ApplicationStatus,
    #[default]
    pub priority: ApplicationPriority,
    pub current_assignee_user_id: Option<Uuid>,
    pub client_id: Option<Uuid>,
    pub created_by_user_id: Option<Uuid>,
    pub intake: Option<serde_json::Value>,
    pub submitted_at: Option<Timestamp>,
    pub decided_at: Option<Timestamp>,
    pub withdrawn_at: Option<Timestamp>,
    pub withdrawn_reason: Option<String>,
    pub closed_at: Option<Timestamp>,
    pub anonymised_at: Option<Timestamp>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
    pub deleted_at: Option<Timestamp>,
}

#[model]
pub struct ApplicationAssignment {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub application_id: Uuid,
    pub assignee_user_id: Uuid,
    pub assigned_by_user_id: Option<Uuid>,
    pub role_context: Option<String>,
    #[default]
    pub status: String,
    pub assigned_at: Timestamp,
    pub released_at: Option<Timestamp>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}

#[model(table = "application_status_history")]
pub struct ApplicationStatusHistory {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub application_id: Uuid,
    pub from_status: Option<ApplicationStatus>,
    pub to_status: ApplicationStatus,
    pub action: String,
    pub actor_user_id: Option<Uuid>,
    pub note: Option<String>,
    pub created_at: Timestamp,
}

#[model]
pub struct ApplicationNote {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub application_id: Uuid,
    pub author_user_id: Option<Uuid>,
    pub body: String,
    #[default]
    pub visibility: String,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
    pub deleted_at: Option<Timestamp>,
}

#[model]
pub struct EvidenceRequest {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub application_id: Uuid,
    pub requested_by_user_id: Option<Uuid>,
    pub description: String,
    #[default]
    pub status: String,
    pub due_at: Option<Timestamp>,
    pub fulfilled_at: Option<Timestamp>,
    pub cancelled_at: Option<Timestamp>,
    pub overdue_notified_at: Option<Timestamp>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}

#[model(table = "evidence")]
pub struct Evidence {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub application_id: Option<Uuid>,
    pub form_invitation_id: Option<Uuid>,
    pub uploaded_by_user_id: Option<Uuid>,
    pub receipt_channel: Option<String>,
    pub received_on: Option<String>,
    pub fulfils_request_id: Option<Uuid>,
    pub file_name: String,
    pub declared_content_type: String,
    pub detected_content_type: Option<String>,
    pub size_bytes: i64,
    #[default]
    pub status: EvidenceStatus,
    pub quarantine_key: Option<String>,
    pub evidence_key: Option<String>,
    pub sha256: Option<String>,
    pub scan_result: Option<String>,
    pub scan_signature: Option<String>,
    pub scanned_at: Option<Timestamp>,
    pub classification: Option<String>,
    pub classified_by_user_id: Option<Uuid>,
    pub classified_at: Option<Timestamp>,
    pub anonymised_at: Option<Timestamp>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
    pub deleted_at: Option<Timestamp>,
}

#[model]
pub struct Review {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub application_id: Uuid,
    pub reviewer_user_id: Option<Uuid>,
    #[default]
    pub status: ReviewStatus,
    pub content: String,
    pub finalised_at: Option<Timestamp>,
    pub finalised_by_user_id: Option<Uuid>,
    pub reopened_at: Option<Timestamp>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
    pub deleted_at: Option<Timestamp>,
}

#[model]
pub struct ReviewComment {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub review_id: Uuid,
    pub author_user_id: Option<Uuid>,
    pub body: String,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
    pub deleted_at: Option<Timestamp>,
}

#[model]
pub struct FamilyLink {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub application_id: Uuid,
    pub requested_by_user_id: Option<Uuid>,
    pub relationship: String,
    pub relative_name: String,
    pub community: Option<String>,
    pub notes: Option<String>,
    #[default]
    pub relative_deceased: bool,
    #[default]
    pub status: FamilyLinkStatus,
    pub decided_by_user_id: Option<Uuid>,
    pub decided_at: Option<Timestamp>,
    pub decision_note: Option<String>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
    pub deleted_at: Option<Timestamp>,
}
