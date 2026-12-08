use laravel::prelude::*;

use crate::http::handlers::{
    applications, auth, board, certificates, clients_teams, compliance, correspondence, dashboard, forms, meetings,
    people, portal, public, settings,
};
use crate::http::middleware::{require_applicant_context, require_operator_context, require_staff_context};

pub fn routes(route: &mut Router) {
    // Public pages & verification
    route.get("/", public::landing);
    route.get("/accessibility", public::accessibility);
    route.get("/privacy", public::privacy);
    route.get("/key-custody", public::key_custody);
    route.get("/support", public::support);
    route.get("/organisations", public::organisations);
    route.get("/organisations/{slug}/apply", public::apply_show);
    route.post("/organisations/{slug}/apply", public::apply_store);
    route.get("/verify", public::verify_index);
    route.get("/verify/{code}", public::verify_show);

    // Tokenised public forms & correspondence
    route.get("/form/{token}", forms::public_form_show);
    route.post("/form/{token}", forms::public_form_submit);
    route.get("/c/{token}", correspondence::public_correspondence_show);
    route.get(
        "/c/{token}/certificate",
        correspondence::public_correspondence_certificate,
    );
    route.get("/join/{token}", people::join_show);
    route.post("/join/{token}", people::join_accept);

    // Authentication & onboarding
    route.get("/sign-in", auth::show_sign_in);
    route.post("/sign-in", auth::sign_in);
    route.get("/sign-in/two-factor", auth::show_two_factor);
    route.post("/sign-in/two-factor", auth::verify_two_factor);
    route.get("/sign-up", auth::show_sign_up);
    route.get("/forgot-password", auth::show_forgot_password);
    route.post("/forgot-password", auth::send_reset_link);
    route.get("/reset-password", auth::show_reset_password);
    route.get("/verify-email", auth::show_verify_email);
    route.post("/logout", auth::sign_out);
    route.get("/home", auth::home_router);
    route.get("/select-organisation", auth::select_organisation_show);
    route.post("/select-organisation", auth::select_organisation_store);

    // Pre-staff MFA enrolment & security
    route.middleware(laravel::auth::Authenticate).group(|route| {
        route.get("/mfa/enrol", auth::show_mfa_enrol);
        route.get("/account/security", auth::show_mfa_enrol);
        route.post("/account/security/totp/setup", auth::setup_totp);
        route.post("/account/security/totp/confirm", auth::confirm_totp);
        route.post("/account/security/totp/disable", auth::disable_totp);
        route.post("/account/security/passkeys", auth::add_passkey);
        route.delete("/account/security/passkeys/{id}", auth::remove_passkey);
    });

    // Applicant portal
    route.middleware(require_applicant_context).group(|route| {
        route.get("/portal", portal::index);
        route.get("/portal/{id}", portal::show);
        route.post("/portal/{id}/evidence", portal::upload_evidence);
        route.post("/portal/{id}/withdraw", portal::withdraw);
    });

    // Platform operator break-glass
    route.middleware(require_operator_context).group(|route| {
        route.get("/operator/break-glass", settings::operator_break_glass_index);
        route.post("/operator/break-glass", settings::operator_break_glass_store);
    });

    // Staff workspace (DB-verified tenant + MFA enforced)
    route.middleware(require_staff_context).group(|route| {
        route.get("/dashboard", dashboard::show);
        route.get("/dashboard/stats", dashboard::api_stats);
        route.put("/dashboard/layout", dashboard::update_layout);

        // Applications & case governance
        route.get("/applications", applications::index);
        route.post("/applications", applications::store);
        route.get("/applications/{id}", applications::show);
        route.patch("/applications/{id}", applications::update_case);
        route.post("/applications/{id}/notes", applications::add_note);
        route.post(
            "/applications/{id}/evidence-requests",
            applications::create_evidence_request,
        );
        route.post("/applications/{id}/evidence", applications::upload_evidence_on_behalf);
        route.get("/evidence/{id}/download", applications::download_evidence);
        route.post("/evidence/{id}/classify", applications::classify_evidence);
        route.post("/applications/{id}/family-links", applications::store_family_link);
        route.patch(
            "/applications/{app_id}/family-links/{link_id}",
            applications::update_family_link,
        );
        route.post("/applications/{id}/reviews", applications::store_review);
        route.patch("/reviews/{id}", applications::update_review);
        route.post("/applications/{id}/decisions", applications::propose_decision);
        route.patch("/decisions/{id}", applications::update_decision);

        // Certificates
        route.post("/certificates", certificates::generate);
        route.post("/certificates/{id}/sign", certificates::sign);
        route.get("/certificates/{id}/download", certificates::download);
        route.post("/certificates/{id}/revoke", certificates::revoke);

        // Correspondence
        route.post("/applications/{app_id}/correspondence", correspondence::store_item);
        route.post(
            "/applications/{app_id}/correspondence/{item_id}/send",
            correspondence::send_item,
        );
        route.get("/correspondence/{item_id}/letter", correspondence::letter_pdf);

        // Board
        route.get("/board", board::index);
        route.post("/board/tasks", board::store);
        route.post("/board/tasks/{id}/move", board::move_task);
        route.delete("/board/tasks/{id}", board::destroy);

        // Meetings & calendar
        route.get("/meetings", meetings::index);
        route.post("/meetings", meetings::store_meeting);
        route.get("/meetings/{id}", meetings::show_meeting);
        route.post("/meetings/{id}/agenda", meetings::add_agenda_item);
        route.post("/meetings/{id}/quorum", meetings::record_quorum);
        route.post("/meetings/{id}/minutes", meetings::record_minutes);
        route.post("/meetings/{id}/conflicts", meetings::declare_conflict);
        route.post("/calendar/events", meetings::store_calendar_event);
        route.post("/calendar/import", meetings::import_ics);
        route.get("/calendar/meetings.ics", meetings::export_ics);

        // Forms
        route.get("/forms", forms::index);
        route.post("/forms", forms::store);
        route.get("/forms/{id}", forms::show);
        route.patch("/forms/{id}", forms::update_form);
        route.post("/forms/{id}/invitations", forms::create_invitation);
        route.delete("/forms/invitations/{inv_id}", forms::revoke_invitation);
        route.post(
            "/forms/{form_id}/responses/{response_id}/case",
            forms::convert_response_to_case,
        );

        // Clients & teams
        route.get("/clients", clients_teams::clients_index);
        route.post("/clients", clients_teams::clients_store);
        route.patch("/clients/{id}", clients_teams::clients_assign_team);
        route.get("/settings/teams", clients_teams::teams_index);
        route.post("/settings/teams", clients_teams::teams_store);
        route.post("/settings/teams/{team_id}/members", clients_teams::team_members_store);
        route.delete(
            "/settings/teams/{team_id}/members/{member_uid}",
            clients_teams::team_members_destroy,
        );
        route.post("/settings/groups", clients_teams::groups_store);

        // People & memberships
        route.get("/settings/people", people::index);
        route.post("/settings/people/invitations", people::store_invitation);
        route.delete("/settings/people/invitations/{id}", people::revoke_invitation);
        route.patch("/settings/people/memberships/{id}", people::update_membership);

        // Compliance, reporting, imports, notifications
        route.get("/consents", compliance::consents_index);
        route.post("/consents", compliance::consents_store);
        route.delete("/consents/{id}", compliance::consents_withdraw);
        route.get("/representatives", compliance::representatives_index);
        route.post("/representatives", compliance::representatives_store);
        route.patch("/representatives/{id}", compliance::representatives_update);
        route.get("/audit", compliance::audit_index);
        route.get("/audit/export", compliance::audit_export);
        route.get("/audit/review", compliance::audit_review_index);
        route.post("/audit/review", compliance::audit_review_store);
        route.get("/reports", compliance::reports_index);
        route.post("/reports", compliance::reports_store);
        route.get("/reports/{id}/download", compliance::reports_download);
        route.get("/imports", compliance::imports_index);
        route.post("/imports", compliance::imports_store);
        route.get("/notifications", compliance::notifications_index);
        route.post("/notifications/read-all", compliance::notifications_mark_read);
        route.patch("/notifications/email", compliance::notifications_toggle_email);

        // Settings
        route.get("/settings/security", settings::security_show);
        route.get("/settings/organisation", settings::organisation_show);
        route.patch("/settings/organisation", settings::organisation_update);
        route.post("/settings/organisation/domains", settings::domain_store);
        route.get("/settings/encryption-keys", settings::encryption_keys_show);
        route.post(
            "/settings/encryption-keys/health-check",
            settings::encryption_key_health_check,
        );
        route.get("/settings/certificate", certificates::template_show);
        route.post("/settings/certificate", certificates::template_store);
        route.get("/settings/correspondence", correspondence::templates_index);
        route.post("/settings/correspondence", correspondence::templates_store);
        route.get("/settings/api-keys", settings::api_keys_index);
        route.post("/settings/api-keys", settings::api_keys_store);
        route.delete("/settings/api-keys/{id}", settings::api_keys_revoke);
        route.get("/settings/webhooks", settings::webhooks_index);
        route.post("/settings/webhooks", settings::webhooks_store);
        route.delete("/settings/webhooks/{id}", settings::webhooks_destroy);
        route.get("/settings/sso", settings::sso_index);
        route.post("/settings/sso", settings::sso_store);
        route.get("/settings/retention", settings::retention_index);
        route.post("/settings/retention/policies", settings::retention_policy_store);
        route.post(
            "/settings/retention/policies/{id}/activate",
            settings::retention_policy_activate,
        );
        route.post("/settings/retention/holds", settings::legal_hold_store);
        route.delete("/settings/retention/holds/{id}", settings::legal_hold_release);
        route.get("/settings/break-glass", settings::break_glass_tenant_index);
        route.post("/settings/break-glass/{id}", settings::break_glass_tenant_action);
    });
}
