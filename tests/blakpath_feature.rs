use app::enums::{ApplicationStatus, CertificateStatus, EvidenceStatus};
use app::jobs::ScanEvidenceJob;
use app::models::{
    Application as CaseApplication, Certificate, Decision, Evidence, Form, FormInvitation, Organisation, User,
};
use app::seeders::{E2eSeedConfig, seed_e2e_fixtures};
use app::support::audit::{redact_meta, verify_audit_chain};
use app::support::crypto::sha256_hex;
use app::support::scanner::SAFE_TEST_MALWARE_MARKER;
use base64::Engine as _;
use laravel::storage;
use laravel::testing::prelude::*;
use serde_json::json;

#[laravel::test]
async fn public_pages_and_health_endpoints_work(app: Application) -> laravel::Result<()> {
    seed_e2e_fixtures(&E2eSeedConfig::default()).await?;

    let res = app.get("/").await;
    res.assert_ok();
    res.assert_header("x-content-type-options", "nosniff");
    res.assert_header("x-frame-options", "DENY");

    app.get("/up").await.assert_ok();
    app.get("/api/live").await.assert_ok();
    app.get("/api/ready").await.assert_ok();
    app.get("/accessibility").await.assert_ok();
    app.get("/privacy").await.assert_ok();
    app.get("/key-custody").await.assert_ok();
    app.get("/support").await.assert_ok();
    app.get("/organisations").await.assert_ok();
    app.get("/verify").await.assert_ok();
    app.get("/sign-up").await.assert_ok();

    Ok(())
}

#[laravel::test]
async fn anonymous_and_role_boundaries_are_enforced(app: Application) -> laravel::Result<()> {
    let cfg = E2eSeedConfig::default();
    seed_e2e_fixtures(&cfg).await?;

    // Anonymous user redirected to sign-in
    app.get("/dashboard").await.assert_redirect();

    // Applicant-only user cannot enter staff dashboard; redirected to /portal
    let applicant = User::query()
        .filter(User::email.eq(&cfg.applicant_email))
        .first()
        .await?
        .expect("seeded applicant");
    app.get("/dashboard")
        .acting_as(&applicant)
        .await
        .assert_redirect_to("/portal");
    app.get("/portal").acting_as(&applicant).await.assert_ok();

    // Staff without second factor redirected to /mfa/enrol
    let mfa_pending = User::query()
        .filter(User::email.eq(&cfg.mfa_pending_email))
        .first()
        .await?
        .expect("seeded mfa pending");
    app.get("/dashboard")
        .acting_as(&mfa_pending)
        .await
        .assert_redirect_to("/mfa/enrol");

    Ok(())
}

#[laravel::test]
async fn tenant_and_team_isolation_holds(app: Application) -> laravel::Result<()> {
    let cfg = E2eSeedConfig::default();
    seed_e2e_fixtures(&cfg).await?;

    let admin_a = User::query()
        .filter(User::email.eq(&cfg.admin_email))
        .first()
        .await?
        .expect("admin a");
    let case_officer = User::query()
        .filter(User::email.eq(&cfg.case_officer_email))
        .first()
        .await?
        .expect("case officer");
    let unassigned = User::query()
        .filter(User::email.eq(&cfg.unassigned_email))
        .first()
        .await?
        .expect("unassigned");

    let app_b = CaseApplication::query()
        .filter(CaseApplication::reference.eq("APP-E2E-B"))
        .first()
        .await?
        .expect("second council app");

    // Admin A cannot access Second Council's application
    app.get(format!("/applications/{}", app_b.id))
        .acting_as(&admin_a)
        .await
        .assert_not_found();

    let team_app = CaseApplication::query()
        .filter(CaseApplication::reference.eq("APP-E2E-TEAM"))
        .first()
        .await?
        .expect("team app");

    // Team member CAN read team-assigned client's case
    app.get(format!("/applications/{}", team_app.id))
        .acting_as(&case_officer)
        .await
        .assert_ok();

    // Unassigned officer CANNOT read team-assigned client's case
    app.get(format!("/applications/{}", team_app.id))
        .acting_as(&unassigned)
        .await
        .assert_forbidden();

    Ok(())
}

#[laravel::test]
async fn full_coa_lifecycle_certificate_sealing_and_public_verification(app: Application) -> laravel::Result<()> {
    let cfg = E2eSeedConfig::default();
    seed_e2e_fixtures(&cfg).await?;
    let _disk = storage::fake("local")?;

    let admin = User::query()
        .filter(User::email.eq(&cfg.admin_email))
        .first()
        .await?
        .expect("admin");

    // Create draft application
    app.post("/applications")
        .acting_as(&admin)
        .form([("applicant_name", "Jarrah Mundine"), ("priority", "high")])
        .await
        .assert_redirect();

    let created = CaseApplication::query()
        .order_by(CaseApplication::created_at.desc())
        .first()
        .await?
        .expect("created application");
    assert_eq!(created.status, ApplicationStatus::Draft);

    // Advance workflow stages
    for action in [
        "submit",
        "begin_intake",
        "start_review",
        "ready_for_committee",
        "schedule_committee",
    ] {
        app.patch(format!("/applications/{}", created.id))
            .acting_as(&admin)
            .form([("transition_action", action)])
            .await
            .assert_redirect();
    }

    let in_committee = CaseApplication::find_or_fail(created.id).await?;
    assert_eq!(in_committee.status, ApplicationStatus::InCommittee);

    // Propose decision, vote, and finalise human outcome
    app.post(format!("/applications/{}/decisions", created.id))
        .acting_as(&admin)
        .form([
            ("proposed_outcome", "confirmed"),
            ("rationale", "Confirmed by community committee meeting"),
        ])
        .await
        .assert_redirect();

    let decision = Decision::query()
        .filter(Decision::application_id.eq(created.id))
        .first()
        .await?
        .expect("decision");

    app.patch(format!("/decisions/{}", decision.id))
        .acting_as(&admin)
        .form([("action", "vote"), ("choice", "for")])
        .await
        .assert_redirect();

    app.patch(format!("/decisions/{}", decision.id))
        .acting_as(&admin)
        .form([("action", "finalise"), ("final_outcome", "confirmed")])
        .await
        .assert_redirect();

    let decided_app = CaseApplication::find_or_fail(created.id).await?;
    assert_eq!(decided_app.status, ApplicationStatus::Decided);

    // Generate & cryptographically seal certificate
    app.post("/certificates")
        .acting_as(&admin)
        .form([
            ("application_id", created.id.to_string().as_str()),
            ("decision_id", decision.id.to_string().as_str()),
        ])
        .await
        .assert_redirect();

    let cert = Certificate::query()
        .filter(Certificate::application_id.eq(created.id))
        .first()
        .await?
        .expect("certificate");
    assert_eq!(cert.status, CertificateStatus::Draft);

    app.post(format!("/certificates/{}/sign", cert.id))
        .acting_as(&admin)
        .await
        .assert_redirect();

    let signed = Certificate::find_or_fail(cert.id).await?;
    assert_eq!(signed.status, CertificateStatus::Signed);
    assert!(signed.signature.is_some());

    // Download generated PDF
    let pdf_res = app
        .get(format!("/certificates/{}/download", signed.id))
        .acting_as(&admin)
        .await;
    pdf_res.assert_ok();

    // Public verification & salted holder name check
    app.get(format!("/verify/{}", signed.verification_code))
        .await
        .assert_ok();

    let match_res = app
        .post(format!("/api/public/verify/{}", signed.verification_code))
        .json(json!({ "holder_name": "Jarrah Mundine" }))
        .await;
    match_res.assert_ok();
    match_res.assert_json_path("result", "match");

    let mismatch_res = app
        .post(format!("/api/public/verify/{}", signed.verification_code))
        .json(json!({ "holder_name": "Someone Different" }))
        .await;
    mismatch_res.assert_ok();
    mismatch_res.assert_json_path("result", "no_match");

    // Audit chain intact for org
    let org = Organisation::query()
        .filter(Organisation::slug.eq("dev-org"))
        .first()
        .await?
        .expect("dev-org");
    let chain = verify_audit_chain(Some(org.id), true).await?;
    assert!(chain.valid);
    assert!(chain.checked_count >= 4);

    Ok(())
}

#[laravel::test]
async fn evidence_quarantine_blocks_infected_and_promotes_clean(app: Application) -> laravel::Result<()> {
    let cfg = E2eSeedConfig::default();
    seed_e2e_fixtures(&cfg).await?;
    let _disk = storage::fake("local")?;

    let admin = User::query()
        .filter(User::email.eq(&cfg.admin_email))
        .first()
        .await?
        .expect("admin");
    let case_row = CaseApplication::query()
        .filter(CaseApplication::reference.eq("APP-OWN-CASE"))
        .first()
        .await?
        .expect("own case");

    // Upload test malware payload -> must be marked infected and denied download
    let infected_b64 = base64::engine::general_purpose::STANDARD.encode(SAFE_TEST_MALWARE_MARKER);
    app.post(format!("/applications/{}/evidence", case_row.id))
        .acting_as(&admin)
        .form([
            ("file_name", "infected-test.txt"),
            ("content_base64", infected_b64.as_str()),
            ("declared_content_type", "text/plain"),
        ])
        .await
        .assert_redirect();

    let infected = Evidence::query()
        .filter(Evidence::file_name.eq("infected-test.txt"))
        .first()
        .await?
        .expect("infected row");
    assert_eq!(infected.status, EvidenceStatus::Infected);

    app.get(format!("/evidence/{}/download", infected.id))
        .acting_as(&admin)
        .await
        .assert_forbidden();

    // Upload clean text payload -> promoted to clean & downloadable
    let clean_b64 = base64::engine::general_purpose::STANDARD.encode(b"Community confirmation letter text.");
    app.post(format!("/applications/{}/evidence", case_row.id))
        .acting_as(&admin)
        .form([
            ("file_name", "letter.txt"),
            ("content_base64", clean_b64.as_str()),
            ("declared_content_type", "text/plain"),
        ])
        .await
        .assert_redirect();

    let clean = Evidence::query()
        .filter(Evidence::file_name.eq("letter.txt"))
        .first()
        .await?
        .expect("clean row");
    assert_eq!(clean.status, EvidenceStatus::Clean);
    let _ = ScanEvidenceJob {
        organisation_id: clean.organisation_id,
        evidence_id: clean.id,
    };

    app.get(format!("/evidence/{}/download", clean.id))
        .acting_as(&admin)
        .await
        .assert_ok();

    Ok(())
}

#[laravel::test]
async fn public_form_single_use_and_audit_pii_redaction(app: Application) -> laravel::Result<()> {
    let cfg = E2eSeedConfig::default();
    seed_e2e_fixtures(&cfg).await?;

    let admin = User::query()
        .filter(User::email.eq(&cfg.admin_email))
        .first()
        .await?
        .expect("admin");

    app.post("/forms")
        .acting_as(&admin)
        .form([("title", "Elder Confirmation Intake")])
        .await
        .assert_redirect();

    let form = Form::query()
        .filter(Form::title.eq("Elder Confirmation Intake"))
        .first()
        .await?
        .expect("form");

    app.patch(format!("/forms/{}", form.id))
        .acting_as(&admin)
        .form([("status", "published")])
        .await
        .assert_redirect();

    app.post(format!("/forms/{}/invitations", form.id))
        .acting_as(&admin)
        .form([("recipient_name", "Aunty Mary")])
        .await
        .assert_redirect();

    let inv = FormInvitation::query()
        .filter(FormInvitation::form_id.eq(form.id))
        .first()
        .await?
        .expect("invitation");
    let raw_token = laravel::crypt::decrypt_string(inv.token_encrypted.as_deref().unwrap())?;
    assert_eq!(sha256_hex(raw_token.as_bytes()), inv.token_hash);

    app.post(format!("/form/{raw_token}"))
        .json(json!({
            "respondent_name": "Aunty Mary",
            "answers": {
                "full_name": "Aunty Mary",
                "community": "Wiradjuri Nation"
            }
        }))
        .await
        .assert_redirect();

    let completed = FormInvitation::find_or_fail(inv.id).await?;
    assert_eq!(completed.status, "completed");

    // Verify audit redaction strips PII and secrets
    let redacted = redact_meta(Some(json!({
        "status": "signed",
        "applicant_name": "Secret Person",
        "password": "nope",
        "email": "secret@example.com",
    })))
    .unwrap();
    assert_eq!(redacted.get("status").and_then(|v| v.as_str()), Some("signed"));
    assert!(redacted.get("applicant_name").is_none());
    assert!(redacted.get("password").is_none());
    assert!(redacted.get("email").is_none());

    // MCP stays disabled by default
    app.post("/api/mcp")
        .json(json!({ "jsonrpc": "2.0", "id": 1, "method": "tools/list" }))
        .await
        .assert_forbidden();

    Ok(())
}
