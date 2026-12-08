use laravel::db::AnyTransaction;

pub async fn migrate(tx: &mut AnyTransaction<'_>) -> laravel::Result<()> {
    tx.schema()
        .create("meetings", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table.string("title");
            table.timestamp("scheduled_start");
            table.timestamp("scheduled_end").nullable();
            table.string("location").nullable();
            table.string("status").default("scheduled");
            table.text("notes").nullable();
            table.text("minutes").nullable();
            table
                .foreign_uuid("minutes_recorded_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.timestamp("minutes_recorded_at").nullable();
            table.boolean("quorum_present").nullable();
            table.text("quorum_note").nullable();
            table
                .foreign_uuid("quorum_attested_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.timestamp("quorum_attested_at").nullable();
            table
                .foreign_uuid("created_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.timestamps();
            table.soft_deletes();
            table.index(["organisation_id", "scheduled_start"]);
        })
        .await?;

    tx.schema()
        .create("meeting_agenda_items", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table
                .foreign_uuid("meeting_id")
                .references("meetings")
                .cascade_on_delete();
            table
                .foreign_uuid("application_id")
                .references("applications")
                .cascade_on_delete();
            table.integer("position").default(0);
            table.text("notes").nullable();
            table.timestamps();
            table.unique(["meeting_id", "application_id"]);
        })
        .await?;

    tx.schema()
        .create("meeting_attendance", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table
                .foreign_uuid("meeting_id")
                .references("meetings")
                .cascade_on_delete();
            table
                .foreign_uuid("user_id")
                .references("users")
                .cascade_on_delete();
            table.boolean("present").default(true);
            table.text("note").nullable();
            table
                .foreign_uuid("attested_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.timestamps();
            table.unique(["meeting_id", "user_id"]);
        })
        .await?;

    tx.schema()
        .create("conflict_declarations", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table
                .foreign_uuid("application_id")
                .references("applications")
                .cascade_on_delete();
            table
                .foreign_uuid("meeting_id")
                .nullable()
                .references("meetings")
                .null_on_delete();
            table
                .foreign_uuid("declared_by_user_id")
                .references("users")
                .cascade_on_delete();
            table.string("status").default("declared");
            table.text("reason").nullable();
            table
                .foreign_uuid("cleared_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.timestamp("cleared_at").nullable();
            table.timestamps();
            table.index(["organisation_id", "application_id"]);
        })
        .await?;

    tx.schema()
        .create("decisions", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table
                .foreign_uuid("application_id")
                .references("applications")
                .cascade_on_delete();
            table
                .foreign_uuid("meeting_id")
                .nullable()
                .references("meetings")
                .null_on_delete();
            table
                .foreign_uuid("proposed_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.string("proposed_outcome");
            table.text("rationale").nullable();
            table.string("status").default("proposed");
            table.string("final_outcome").nullable();
            table
                .foreign_uuid("finalised_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.timestamp("finalised_at").nullable();
            table.timestamp("reversed_at").nullable();
            table.timestamps();
            table.soft_deletes();
            table.index(["organisation_id", "application_id"]);
        })
        .await?;

    tx.schema()
        .create("decision_votes", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table
                .foreign_uuid("decision_id")
                .references("decisions")
                .cascade_on_delete();
            table
                .foreign_uuid("voter_user_id")
                .references("users")
                .cascade_on_delete();
            table.string("choice");
            table.text("note").nullable();
            table.timestamps();
            table.unique(["decision_id", "voter_user_id"]);
        })
        .await?;

    tx.schema()
        .create("calendar_events", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table.string("title");
            table.text("description").nullable();
            table.string("location").nullable();
            table.string("resource").nullable();
            table.timestamp("start_at");
            table.timestamp("end_at").nullable();
            table.boolean("all_day").default(false);
            table.string("rrule").nullable();
            table.string("timezone").default("Australia/Sydney");
            table.string("status").default("scheduled");
            table
                .foreign_uuid("meeting_id")
                .nullable()
                .references("meetings")
                .null_on_delete();
            table
                .foreign_uuid("created_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.timestamps();
            table.soft_deletes();
            table.index(["organisation_id", "start_at"]);
        })
        .await?;

    tx.schema()
        .create("calendar_event_attendees", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table
                .foreign_uuid("event_id")
                .references("calendar_events")
                .cascade_on_delete();
            table
                .foreign_uuid("user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.string("email").nullable();
            table.string("display_name").nullable();
            table.string("response_status").default("needs-action");
            table.timestamps();
            table.index(["organisation_id", "event_id"]);
        })
        .await?;

    tx.schema()
        .create("calendar_event_reminders", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table
                .foreign_uuid("event_id")
                .references("calendar_events")
                .cascade_on_delete();
            table.integer("minutes_before").default(30);
            table.string("channel").default("in-app");
            table.timestamp("sent_at").nullable();
            table.timestamps();
            table.index(["organisation_id", "event_id"]);
        })
        .await?;

    tx.schema()
        .create("certificate_templates", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table.integer("template_version");
            table.text("wording");
            table.string("signatory_name");
            table.string("signatory_role");
            table.string("content_hash");
            table
                .foreign_uuid("created_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.timestamps();
            table.unique(["organisation_id", "template_version"]);
        })
        .await?;

    tx.schema()
        .create("certificates", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table
                .foreign_uuid("application_id")
                .references("applications")
                .cascade_on_delete();
            table
                .foreign_uuid("decision_id")
                .references("decisions")
                .cascade_on_delete();
            table
                .foreign_uuid("template_id")
                .nullable()
                .references("certificate_templates")
                .null_on_delete();
            table.uuid("supersedes_certificate_id").nullable();
            table.uuid("superseded_by_certificate_id").nullable();
            table.string("reference");
            table.string("status").default("draft");
            table.string("pdf_object_key").nullable();
            table.string("sha256").nullable();
            table.string("payload_version").default("2");
            table.string("holder_binding_salt").nullable();
            table.string("holder_name_hash").nullable();
            table.string("holder_dob_hash").nullable();
            table.string("payload_hash").nullable();
            table.text("signature").nullable();
            table.string("signing_algorithm").nullable();
            table.string("signing_key_id").nullable();
            table.string("verification_code").unique();
            table
                .foreign_uuid("signed_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.timestamp("signed_at").nullable();
            table
                .foreign_uuid("revoked_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.timestamp("revoked_at").nullable();
            table.text("revoked_reason").nullable();
            table.timestamps();
            table.soft_deletes();
            table.unique(["organisation_id", "reference"]);
            table.index(["organisation_id", "application_id"]);
        })
        .await?;

    tx.schema()
        .create("signing_keys", |table| {
            table.string("key_id").primary();
            table.string("key_spec");
            table.text("public_key_spki");
            table.string("fingerprint_sha256").unique();
            table.timestamp("first_used_at");
        })
        .await
}
