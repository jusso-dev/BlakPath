use laravel::model::model;
use laravel::str::Uuid;
use laravel::time::Timestamp;

use crate::enums::{BoardTaskPriority, BoardTaskStatus, FormStatus};

#[model]
pub struct Task {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub title: String,
    pub description: Option<String>,
    #[default]
    pub status: BoardTaskStatus,
    #[default]
    pub priority: BoardTaskPriority,
    #[default]
    pub position: f64,
    pub assignee_user_id: Option<Uuid>,
    pub created_by_user_id: Option<Uuid>,
    pub application_id: Option<Uuid>,
    pub due_at: Option<Timestamp>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
    pub deleted_at: Option<Timestamp>,
}

#[model]
pub struct Form {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub title: String,
    pub description: Option<String>,
    pub fields: serde_json::Value,
    #[default]
    pub status: FormStatus,
    pub application_id: Option<Uuid>,
    pub created_by_user_id: Option<Uuid>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
    pub deleted_at: Option<Timestamp>,
}

#[model]
pub struct FormInvitation {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub form_id: Uuid,
    #[serde(skip)]
    pub token_hash: String,
    #[serde(skip)]
    pub token_encrypted: Option<String>,
    pub recipient_name: Option<String>,
    pub recipient_email: Option<String>,
    #[default]
    pub status: String,
    pub expires_at: Option<Timestamp>,
    pub sent_by_user_id: Option<Uuid>,
    pub opened_at: Option<Timestamp>,
    pub completed_at: Option<Timestamp>,
    pub draft_answers: Option<serde_json::Value>,
    pub draft_saved_at: Option<Timestamp>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}

#[model]
pub struct FormResponse {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub form_id: Uuid,
    pub invitation_id: Option<Uuid>,
    pub answers: serde_json::Value,
    pub application_id: Option<Uuid>,
    pub respondent_name: Option<String>,
    pub respondent_email: Option<String>,
    pub submitted_at: Timestamp,
    pub ip_address: Option<String>,
    pub anonymised_at: Option<Timestamp>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
    pub deleted_at: Option<Timestamp>,
}

#[model]
pub struct Notification {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub user_id: Uuid,
    pub kind: String,
    pub title: String,
    pub body: Option<String>,
    pub resource_type: Option<String>,
    pub resource_id: Option<String>,
    pub read_at: Option<Timestamp>,
    pub emailed_at: Option<Timestamp>,
    pub dedupe_key: Option<String>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}

#[model]
pub struct UserDashboardLayout {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub user_id: Uuid,
    pub widget_order: serde_json::Value,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}
