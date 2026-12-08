use laravel::model::{create, update};
use laravel::queue::{Queueable, job};
use laravel::storage;
use laravel::str::Uuid;

use crate::enums::{AuditResult, EvidenceStatus, OrganisationStatus};
use crate::models::{
    Application, CalendarEventReminder, Certificate, Decision, DestructionRegisterEntry, Evidence, EvidenceRequest,
    ExportRequest, LegalHold, Notification, Organisation, OrganisationKey, RetentionPolicy, WebhookDelivery,
    WebhookEndpoint,
};
use crate::support::audit::{AuditInput, record_audit, verify_audit_chain};
use crate::support::crypto::{now_ts, random_token_hex, sha256_hex, sign_webhook_payload, unseal_field};
use crate::support::pdf::escape_csv_cell;
use crate::support::scanner::{ScanVerdict, scan_evidence_bytes};

/// Scans quarantined evidence and promotes clean files to evidence storage.
/// Fails secure: if the scanner is unavailable, the file stays quarantined.
#[derive(Queueable)]
pub struct ScanEvidenceJob {
    pub organisation_id: Uuid,
    pub evidence_id: Uuid,
}

#[job]
impl ScanEvidenceJob {
    pub async fn handle(self) -> laravel::Result<()> {
        let Some(mut item) = Evidence::query()
            .filter(Evidence::id.eq(self.evidence_id) & Evidence::organisation_id.eq(self.organisation_id))
            .first()
            .await?
        else {
            return Ok(());
        };

        let Some(quarantine_key) = item.quarantine_key.clone() else {
            return Ok(());
        };

        let bytes = storage::get(&quarantine_key).await?;
        let sha256 = sha256_hex(&bytes);

        match scan_evidence_bytes(&bytes, &item.file_name).await {
            ScanVerdict::Clean { detected_content_type } => {
                let clean_key = format!("evidence/{}/{}.bin", self.organisation_id, item.id);
                storage::put(&clean_key, bytes).await?;
                let _ = storage::delete(&quarantine_key).await;

                update!(item {
                    status: EvidenceStatus::Clean,
                    evidence_key: Some(clean_key),
                    detected_content_type: Some(detected_content_type),
                    sha256: Some(sha256),
                    scan_result: Some("clean".to_owned()),
                    scanned_at: Some(laravel::now()),
                })
                .await?;

                record_audit(AuditInput {
                    organisation_id: Some(self.organisation_id),
                    actor_user_id: item.uploaded_by_user_id,
                    acting_role: Some("worker"),
                    action: "evidence.scan_clean",
                    resource_type: "evidence",
                    resource_id: Some(item.id.to_string()),
                    result: AuditResult::Success,
                    reason: None,
                    before_meta: None,
                    after_meta: Some(serde_json::json!({ "status": "clean" })),
                })
                .await?;
            }
            ScanVerdict::Infected { signature } => {
                let _ = storage::delete(&quarantine_key).await;
                update!(item {
                    status: EvidenceStatus::Infected,
                    sha256: Some(sha256),
                    scan_result: Some("infected".to_owned()),
                    scan_signature: Some(signature),
                    scanned_at: Some(laravel::now()),
                })
                .await?;

                record_audit(AuditInput {
                    organisation_id: Some(self.organisation_id),
                    actor_user_id: item.uploaded_by_user_id,
                    acting_role: Some("worker"),
                    action: "evidence.scan_infected",
                    resource_type: "evidence",
                    resource_id: Some(item.id.to_string()),
                    result: AuditResult::Denied,
                    reason: Some("malware.detected"),
                    before_meta: None,
                    after_meta: Some(serde_json::json!({ "status": "infected" })),
                })
                .await?;
            }
            ScanVerdict::Rejected { reason } => {
                let _ = storage::delete(&quarantine_key).await;
                update!(item {
                    status: EvidenceStatus::Rejected,
                    sha256: Some(sha256),
                    scan_result: Some(reason.clone()),
                    scanned_at: Some(laravel::now()),
                })
                .await?;

                record_audit(AuditInput {
                    organisation_id: Some(self.organisation_id),
                    actor_user_id: item.uploaded_by_user_id,
                    acting_role: Some("worker"),
                    action: "evidence.scan_rejected",
                    resource_type: "evidence",
                    resource_id: Some(item.id.to_string()),
                    result: AuditResult::Denied,
                    reason: Some(&reason),
                    before_meta: None,
                    after_meta: None,
                })
                .await?;
            }
            ScanVerdict::ScannerUnavailable { reason } => {
                // Fail-secure: remain quarantined.
                update!(item {
                    status: EvidenceStatus::Quarantined,
                    sha256: Some(sha256),
                    scan_result: Some(reason.clone()),
                })
                .await?;

                record_audit(AuditInput {
                    organisation_id: Some(self.organisation_id),
                    actor_user_id: item.uploaded_by_user_id,
                    acting_role: Some("worker"),
                    action: "evidence.scan_failed",
                    resource_type: "evidence",
                    resource_id: Some(item.id.to_string()),
                    result: AuditResult::Failure,
                    reason: Some("scanner.unavailable"),
                    before_meta: None,
                    after_meta: None,
                })
                .await?;
            }
        }

        Ok(())
    }
}

/// Generates a formula-safe CSV export stored on private disk.
#[derive(Queueable)]
pub struct GenerateExportJob {
    pub organisation_id: Uuid,
    pub export_id: Uuid,
}

#[job]
impl GenerateExportJob {
    pub async fn handle(self) -> laravel::Result<()> {
        let Some(mut exp) = ExportRequest::query()
            .filter(ExportRequest::id.eq(self.export_id) & ExportRequest::organisation_id.eq(self.organisation_id))
            .first()
            .await?
        else {
            return Ok(());
        };

        update!(exp {
            status: "processing",
            started_at: Some(laravel::now()),
            attempts: exp.attempts + 1,
        })
        .await?;

        let mut writer = csv::Writer::from_writer(Vec::new());
        let row_count: i64;

        match exp.export_type.as_str() {
            "decisions" => {
                writer
                    .write_record([
                        "decision_id",
                        "application_id",
                        "status",
                        "proposed_outcome",
                        "final_outcome",
                    ])
                    .ok();
                let rows = Decision::query()
                    .filter(Decision::organisation_id.eq(self.organisation_id))
                    .get()
                    .await?;
                row_count = rows.len() as i64;
                for d in rows {
                    writer
                        .write_record([
                            escape_csv_cell(&d.id.to_string()),
                            escape_csv_cell(&d.application_id.to_string()),
                            escape_csv_cell(&format!("{:?}", d.status).to_lowercase()),
                            escape_csv_cell(d.proposed_outcome.as_str()),
                            escape_csv_cell(d.final_outcome.map(|o| o.as_str()).unwrap_or("")),
                        ])
                        .ok();
                }
            }
            "certificates" => {
                writer
                    .write_record([
                        "certificate_id",
                        "reference",
                        "status",
                        "verification_code",
                        "signed_at",
                    ])
                    .ok();
                let rows = Certificate::query()
                    .filter(Certificate::organisation_id.eq(self.organisation_id))
                    .get()
                    .await?;
                row_count = rows.len() as i64;
                for c in rows {
                    writer
                        .write_record([
                            escape_csv_cell(&c.id.to_string()),
                            escape_csv_cell(&c.reference),
                            escape_csv_cell(&format!("{:?}", c.status).to_lowercase()),
                            escape_csv_cell(&c.verification_code),
                            escape_csv_cell(&c.signed_at.map(|t| t.to_string()).unwrap_or_default()),
                        ])
                        .ok();
                }
            }
            _ => {
                writer
                    .write_record([
                        "application_id",
                        "reference",
                        "applicant_name",
                        "status",
                        "priority",
                        "created_at",
                    ])
                    .ok();
                let rows = Application::query()
                    .filter(Application::organisation_id.eq(self.organisation_id) & Application::deleted_at.is_null())
                    .get()
                    .await?;
                row_count = rows.len() as i64;
                for a in rows {
                    writer
                        .write_record([
                            escape_csv_cell(&a.id.to_string()),
                            escape_csv_cell(&a.reference),
                            escape_csv_cell(&unseal_field(&a.applicant_name)),
                            escape_csv_cell(a.status.as_str()),
                            escape_csv_cell(&format!("{:?}", a.priority).to_lowercase()),
                            escape_csv_cell(&a.created_at.map(|t| t.to_string()).unwrap_or_default()),
                        ])
                        .ok();
                }
            }
        }

        let csv_bytes = writer.into_inner().unwrap_or_default();
        let object_key = format!("exports/{}/{}.csv", self.organisation_id, exp.id);
        storage::put(&object_key, csv_bytes).await?;

        update!(exp {
            status: "ready",
            object_key: Some(object_key),
            row_count: Some(row_count),
            completed_at: Some(laravel::now()),
        })
        .await?;

        Ok(())
    }
}

/// Delivers a signed outbound webhook event.
#[derive(Queueable)]
pub struct DeliverWebhookJob {
    pub organisation_id: Uuid,
    pub delivery_id: Uuid,
}

#[job]
impl DeliverWebhookJob {
    pub async fn handle(self) -> laravel::Result<()> {
        let Some(mut delivery) = WebhookDelivery::query()
            .filter(
                WebhookDelivery::id.eq(self.delivery_id) & WebhookDelivery::organisation_id.eq(self.organisation_id),
            )
            .first()
            .await?
        else {
            return Ok(());
        };

        let Some(endpoint) = WebhookEndpoint::query()
            .filter(
                WebhookEndpoint::id.eq(delivery.endpoint_id)
                    & WebhookEndpoint::organisation_id.eq(self.organisation_id)
                    & WebhookEndpoint::active.eq(true),
            )
            .first()
            .await?
        else {
            return Ok(());
        };

        let secret = unseal_field(&endpoint.secret);
        let body = delivery.payload.to_string();
        let ts = now_ts().as_second();
        let sig = sign_webhook_payload(&secret, ts, &body);

        let resp = laravel::http::client::post(&endpoint.url)
            .header("X-BlakPath-Event", &delivery.event)
            .header("X-BlakPath-Timestamp", ts.to_string())
            .header("X-BlakPath-Signature", format!("sha256={sig}"))
            .body(body, "application/json")
            .await;

        match resp {
            Ok(r) if r.successful() => {
                update!(delivery {
                    status: "delivered",
                    attempts: delivery.attempts + 1,
                    last_response_code: Some(r.status().as_u16() as i32),
                    delivered_at: Some(laravel::now()),
                })
                .await?;
            }
            Ok(r) => {
                update!(delivery {
                    status: "failed",
                    attempts: delivery.attempts + 1,
                    last_response_code: Some(r.status().as_u16() as i32),
                    last_error: Some(format!("HTTP {}", r.status().as_u16())),
                })
                .await?;
            }
            Err(err) => {
                update!(delivery {
                    status: "failed",
                    attempts: delivery.attempts + 1,
                    last_error: Some(err.to_string()),
                })
                .await?;
            }
        }

        Ok(())
    }
}

/// Verifies audit chains and records integrity checkpoints.
#[derive(Queueable)]
pub struct VerifyAuditChainJob {
    pub organisation_id: Option<Uuid>,
}

#[job]
impl VerifyAuditChainJob {
    pub async fn handle(self) -> laravel::Result<()> {
        if let Some(org_id) = self.organisation_id {
            let _ = verify_audit_chain(Some(org_id), true).await?;
            return Ok(());
        }

        let _ = verify_audit_chain(None, true).await?;
        let orgs = Organisation::query()
            .filter(Organisation::status.eq(OrganisationStatus::Active))
            .get()
            .await?;
        for org in orgs {
            let _ = verify_audit_chain(Some(org.id), true).await?;
        }
        Ok(())
    }
}

/// Enforces active retention policies while strictly honouring legal holds.
#[derive(Queueable)]
pub struct RunRetentionSweepJob {
    pub organisation_id: Option<Uuid>,
}

#[job]
impl RunRetentionSweepJob {
    pub async fn handle(self) -> laravel::Result<()> {
        let policies = match self.organisation_id {
            Some(org_id) => {
                RetentionPolicy::query()
                    .filter(
                        RetentionPolicy::organisation_id.eq(org_id)
                            & RetentionPolicy::active.eq(true)
                            & RetentionPolicy::deleted_at.is_null(),
                    )
                    .get()
                    .await?
            }
            None => {
                RetentionPolicy::query()
                    .filter(RetentionPolicy::active.eq(true) & RetentionPolicy::deleted_at.is_null())
                    .get()
                    .await?
            }
        };

        for policy in policies {
            let Some(days) = policy.retention_days else {
                continue;
            };
            if days <= 0 || policy.action == "retain" {
                continue;
            }
            let cutoff_secs = now_ts().as_second() - (days as i64 * 86_400);
            if policy.resource_type == "applications" {
                let apps = Application::query()
                    .filter(
                        Application::organisation_id.eq(policy.organisation_id) & Application::anonymised_at.is_null(),
                    )
                    .get()
                    .await?;
                for mut app in apps {
                    let Some(closed_at) = app.closed_at else {
                        continue;
                    };
                    if closed_at.as_second() > cutoff_secs {
                        continue;
                    }
                    let held = LegalHold::query()
                        .filter(
                            LegalHold::organisation_id.eq(policy.organisation_id)
                                & LegalHold::resource_type.eq("application")
                                & LegalHold::resource_id.eq(app.id.to_string())
                                & LegalHold::released_at.is_null(),
                        )
                        .first()
                        .await?
                        .is_some();
                    if held {
                        continue;
                    }

                    update!(app {
                        applicant_name: "[Anonymised under retention policy]",
                        anonymised_at: Some(laravel::now()),
                    })
                    .await?;

                    let _ = create!(DestructionRegisterEntry {
                        organisation_id: policy.organisation_id,
                        resource_type: "application",
                        resource_id: app.id.to_string(),
                        disposal_class: policy.disposal_class.clone().unwrap_or_else(|| "general".to_owned()),
                        jurisdiction: policy.jurisdiction.clone().unwrap_or_else(|| "NSW".to_owned()),
                        authority_reference: policy
                            .disposal_authority_ref
                            .clone()
                            .unwrap_or_else(|| "GA28".to_owned()),
                        policy_id: policy.id,
                        destroyed_at: laravel::now(),
                        correlation_id: random_token_hex(16),
                    })
                    .await;
                }
            }
        }
        Ok(())
    }
}

/// Checks overdue evidence requests and due calendar reminders.
#[derive(Queueable)]
pub struct CheckRemindersJob;

#[job]
impl CheckRemindersJob {
    pub async fn handle(self) -> laravel::Result<()> {
        let now = now_ts();
        let open_requests = EvidenceRequest::query()
            .filter(EvidenceRequest::status.eq("open") & EvidenceRequest::overdue_notified_at.is_null())
            .get()
            .await?;

        for mut req in open_requests {
            if let Some(due) = req.due_at
                && due < now
            {
                update!(req {
                    overdue_notified_at: Some(now)
                })
                .await?;
                if let Some(user_id) = req.requested_by_user_id {
                    let _ = create!(Notification {
                        organisation_id: req.organisation_id,
                        user_id,
                        kind: "evidence.overdue",
                        title: "Evidence request past due date",
                        body: Some("An open supporting-evidence request has passed its due date.".to_owned()),
                        resource_type: Some("application".to_owned()),
                        resource_id: Some(req.application_id.to_string()),
                    })
                    .await;
                }
            }
        }

        let reminders = CalendarEventReminder::query()
            .filter(CalendarEventReminder::sent_at.is_null())
            .get()
            .await?;
        for mut r in reminders {
            update!(r { sent_at: Some(now) }).await?;
        }

        Ok(())
    }
}

/// Probes organisation encryption keys and records health status.
#[derive(Queueable)]
pub struct CheckKeyHealthJob;

#[job]
impl CheckKeyHealthJob {
    pub async fn handle(self) -> laravel::Result<()> {
        let keys = OrganisationKey::all().await?;
        let now = now_ts();
        for mut key in keys {
            let healthy = key
                .canary_ciphertext
                .as_deref()
                .is_none_or(|c| laravel::crypt::decrypt_string(c).is_ok());
            let state = if healthy { "healthy" } else { "degraded" };
            update!(key {
                last_health_at: Some(now),
                last_health_state: Some(state.to_owned()),
            })
            .await?;
        }
        Ok(())
    }
}
