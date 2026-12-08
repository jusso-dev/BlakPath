use laravel::model::model;
use laravel::str::Uuid;
use laravel::time::Timestamp;

use crate::enums::OrganisationStatus;

#[model]
pub struct Organisation {
    pub id: Uuid,
    pub legal_name: String,
    pub trading_name: Option<String>,
    pub organisation_type: Option<String>,
    pub abn: Option<String>,
    pub slug: String,
    #[default]
    pub status: OrganisationStatus,
    pub status_reason: Option<String>,
    #[default]
    pub region: String,
    #[default]
    pub public_applications_open: bool,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}

impl Organisation {
    pub fn display_name(&self) -> &str {
        self.trading_name
            .as_deref()
            .filter(|s| !s.trim().is_empty())
            .unwrap_or(&self.legal_name)
    }
}

#[model(table = "organisation_settings")]
pub struct OrganisationSetting {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub terminology: Option<serde_json::Value>,
    pub branding: Option<serde_json::Value>,
    pub public_guidance: Option<serde_json::Value>,
    pub eligibility_guidance: Option<serde_json::Value>,
    pub evidence_requirements: Option<serde_json::Value>,
    pub consent_wording: Option<serde_json::Value>,
    pub retention_defaults: Option<serde_json::Value>,
    pub escalation_contacts: Option<serde_json::Value>,
    pub readiness_checklist: Option<serde_json::Value>,
    #[default]
    pub staff_idle_timeout_seconds: i32,
    pub agreement_reference: Option<String>,
    pub agreement_signed_at: Option<Timestamp>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}

#[model]
pub struct OrganisationDomain {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub domain: String,
    #[default]
    pub verified: bool,
    pub verification_token: Option<String>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}

#[model]
pub struct FeatureFlag {
    pub id: Uuid,
    pub organisation_id: Option<Uuid>,
    pub key: String,
    #[default]
    pub enabled: bool,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}

#[model]
pub struct OrganisationKey {
    pub id: Uuid,
    pub organisation_id: Uuid,
    #[default]
    pub custody_mode: String,
    pub kms_key_arn: String,
    #[default]
    pub key_version: i32,
    pub previous_kms_key_arn: Option<String>,
    pub previous_key_version: Option<i32>,
    #[default]
    pub status: String,
    #[default]
    pub validation_status: String,
    pub validated_at: Option<Timestamp>,
    pub validation_failure: Option<String>,
    #[serde(skip)]
    pub canary_ciphertext: Option<String>,
    pub last_health_at: Option<Timestamp>,
    pub last_health_state: Option<String>,
    #[default]
    pub escrow: bool,
    pub escrow_consent_reference: Option<String>,
    pub escrow_consented_at: Option<Timestamp>,
    pub escrow_package_digest: Option<String>,
    pub rotated_at: Option<Timestamp>,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}

#[model]
pub struct DestructionCertificate {
    pub id: Uuid,
    pub organisation_id: Uuid,
    pub kms_key_arn: String,
    pub key_version: i32,
    pub certificate: serde_json::Value,
    pub created_at: Option<Timestamp>,
    pub updated_at: Option<Timestamp>,
}
