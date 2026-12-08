use laravel::model::model;
use laravel::str::Uuid;
use laravel::time::Timestamp;

use crate::enums::MembershipStatus;

#[model(table = "permissions")]
pub struct Permission {
    #[key]
    pub key: String,
    pub description: String,
    pub category: String,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}

#[model]
pub struct Role {
    pub id: Uuid,
    pub organisation_id: Option<Uuid>,
    pub slug: String,
    pub name: String,
    pub description: Option<String>,
    #[default]
    pub is_system: bool,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}

#[model]
pub struct RolePermission {
    pub id: Uuid,
    pub role_id: Uuid,
    pub permission_key: String,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}

#[model]
pub struct Membership {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub user_id: Uuid,
    #[default]
    pub status: MembershipStatus,
    pub invited_by_user_id: Option<Uuid>,
    #[default]
    pub email_notifications: bool,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}

#[model]
pub struct MembershipRole {
    pub id: Uuid,
    pub membership_id: Uuid,
    pub role_id: Uuid,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}

#[model]
pub struct MembershipInvitation {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub email: String,
    pub role_id: Uuid,
    pub team_id: Option<Uuid>,
    #[serde(skip)]
    pub token_hash: String,
    #[serde(skip)]
    pub token_encrypted: Option<String>,
    #[default]
    pub status: String,
    pub invited_by_user_id: Option<Uuid>,
    pub accepted_by_user_id: Option<Uuid>,
    pub expires_at: Timestamp,
    pub last_sent_at: Option<Timestamp>,
    pub accepted_at: Option<Timestamp>,
    pub revoked_at: Option<Timestamp>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}

#[model]
pub struct ConsentRecord {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub subject_user_id: Uuid,
    pub recorded_by_user_id: Option<Uuid>,
    pub purpose: String,
    #[default]
    pub status: String,
    pub granted_at: Timestamp,
    pub expires_at: Option<Timestamp>,
    pub revoked_at: Option<Timestamp>,
    pub notes: Option<String>,
    pub wording_snapshot: Option<String>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}

#[model]
pub struct RepresentativeAuthorisation {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub subject_user_id: Uuid,
    pub representative_user_id: Uuid,
    pub purpose: String,
    #[default]
    pub status: String,
    pub granted_at: Option<Timestamp>,
    pub expires_at: Option<Timestamp>,
    pub revoked_at: Option<Timestamp>,
    pub consent_record_id: Option<Uuid>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}
