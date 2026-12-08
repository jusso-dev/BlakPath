use laravel::model::model;
use laravel::str::Uuid;
use laravel::time::Timestamp;

use crate::enums::{CertificateStatus, CorrespondenceChannel, CorrespondenceKind, CorrespondenceStatus};

#[model]
pub struct CertificateTemplate {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub template_version: i32,
    pub wording: String,
    pub signatory_name: String,
    pub signatory_role: String,
    pub content_hash: String,
    pub created_by_user_id: Option<Uuid>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}

#[model]
pub struct Certificate {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub application_id: Uuid,
    pub decision_id: Uuid,
    pub template_id: Option<Uuid>,
    pub supersedes_certificate_id: Option<Uuid>,
    pub superseded_by_certificate_id: Option<Uuid>,
    pub reference: String,
    #[default]
    pub status: CertificateStatus,
    pub pdf_object_key: Option<String>,
    pub sha256: Option<String>,
    #[default]
    pub payload_version: String,
    #[serde(skip)]
    pub holder_binding_salt: Option<String>,
    #[serde(skip)]
    pub holder_name_hash: Option<String>,
    #[serde(skip)]
    pub holder_dob_hash: Option<String>,
    pub payload_hash: Option<String>,
    pub signature: Option<String>,
    pub signing_algorithm: Option<String>,
    pub signing_key_id: Option<String>,
    pub verification_code: String,
    pub signed_by_user_id: Option<Uuid>,
    pub signed_at: Option<Timestamp>,
    pub revoked_by_user_id: Option<Uuid>,
    pub revoked_at: Option<Timestamp>,
    pub revoked_reason: Option<String>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
    pub deleted_at: Option<Timestamp>,
}

#[model]
pub struct SigningKey {
    #[key]
    pub key_id: String,
    pub key_spec: String,
    pub public_key_spki: String,
    pub fingerprint_sha256: String,
    pub first_used_at: Timestamp,
}

#[model]
pub struct CorrespondenceTemplate {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub name: String,
    pub kind: CorrespondenceKind,
    pub subject_template: String,
    pub body_template: String,
    #[default]
    pub active: bool,
    pub created_by_user_id: Option<Uuid>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}

#[model]
pub struct CorrespondenceItem {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub application_id: Uuid,
    pub template_id: Option<Uuid>,
    pub kind: CorrespondenceKind,
    #[default]
    pub channel: CorrespondenceChannel,
    #[default]
    pub status: CorrespondenceStatus,
    pub subject_template: String,
    pub body_template: String,
    pub rendered_subject: Option<String>,
    pub rendered_body: Option<String>,
    pub recipient_name: Option<String>,
    pub recipient_email: Option<String>,
    pub decision_id: Option<Uuid>,
    pub evidence_request_id: Option<Uuid>,
    pub certificate_id: Option<Uuid>,
    pub due_at: Option<Timestamp>,
    #[serde(skip)]
    pub portal_token_hash: Option<String>,
    pub portal_expires_at: Option<Timestamp>,
    pub sent_by_user_id: Option<Uuid>,
    pub sent_at: Option<Timestamp>,
    pub created_by_user_id: Option<Uuid>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}
