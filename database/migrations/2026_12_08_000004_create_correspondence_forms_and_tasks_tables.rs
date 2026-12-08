use laravel::db::AnyTransaction;

pub async fn migrate(tx: &mut AnyTransaction<'_>) -> laravel::Result<()> {
    tx.schema()
        .create("correspondence_templates", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table.string("name");
            table.string("kind");
            table.text("subject_template");
            table.text("body_template");
            table.boolean("active").default(true);
            table
                .foreign_uuid("created_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.timestamps();
            table.unique(["organisation_id", "name"]);
            table.index(["organisation_id", "kind"]);
        })
        .await?;

    tx.schema()
        .create("correspondence_items", |table| {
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
                .foreign_uuid("template_id")
                .nullable()
                .references("correspondence_templates")
                .null_on_delete();
            table.string("kind");
            table.string("channel").default("email");
            table.string("status").default("draft");
            table.text("subject_template");
            table.text("body_template");
            table.text("rendered_subject").nullable();
            table.text("rendered_body").nullable();
            table.string("recipient_name").nullable();
            table.string("recipient_email").nullable();
            table
                .foreign_uuid("decision_id")
                .nullable()
                .references("decisions")
                .null_on_delete();
            table
                .foreign_uuid("evidence_request_id")
                .nullable()
                .references("evidence_requests")
                .null_on_delete();
            table
                .foreign_uuid("certificate_id")
                .nullable()
                .references("certificates")
                .null_on_delete();
            table.timestamp("due_at").nullable();
            table.string("portal_token_hash").nullable().unique();
            table.timestamp("portal_expires_at").nullable();
            table
                .foreign_uuid("sent_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.timestamp("sent_at").nullable();
            table
                .foreign_uuid("created_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.timestamps();
            table.index(["organisation_id", "application_id"]);
        })
        .await?;

    tx.schema()
        .create("tasks", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table.string("title");
            table.text("description").nullable();
            table.string("status").default("todo");
            table.string("priority").default("normal");
            table.double("position").default(0.0);
            table
                .foreign_uuid("assignee_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table
                .foreign_uuid("created_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table
                .foreign_uuid("application_id")
                .nullable()
                .references("applications")
                .null_on_delete();
            table.timestamp("due_at").nullable();
            table.timestamps();
            table.soft_deletes();
            table.index(["organisation_id", "status"]);
        })
        .await?;

    tx.schema()
        .create("forms", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table.string("title");
            table.text("description").nullable();
            table.json("fields");
            table.string("status").default("draft");
            table
                .foreign_uuid("application_id")
                .nullable()
                .references("applications")
                .null_on_delete();
            table
                .foreign_uuid("created_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.timestamps();
            table.soft_deletes();
            table.index(["organisation_id", "status"]);
        })
        .await?;

    tx.schema()
        .create("form_invitations", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table
                .foreign_uuid("form_id")
                .references("forms")
                .cascade_on_delete();
            table.string("token_hash").unique();
            table.text("token_encrypted").nullable();
            table.string("recipient_name").nullable();
            table.string("recipient_email").nullable();
            table.string("status").default("pending");
            table.timestamp("expires_at").nullable();
            table
                .foreign_uuid("sent_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.timestamp("opened_at").nullable();
            table.timestamp("completed_at").nullable();
            table.json("draft_answers").nullable();
            table.timestamp("draft_saved_at").nullable();
            table.timestamps();
            table.index(["organisation_id", "form_id"]);
        })
        .await?;

    tx.schema()
        .create("form_responses", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table
                .foreign_uuid("form_id")
                .references("forms")
                .cascade_on_delete();
            table
                .foreign_uuid("invitation_id")
                .nullable()
                .references("form_invitations")
                .null_on_delete();
            table.json("answers");
            table
                .foreign_uuid("application_id")
                .nullable()
                .references("applications")
                .null_on_delete();
            table.string("respondent_name").nullable();
            table.string("respondent_email").nullable();
            table.timestamp("submitted_at");
            table.string("ip_address").nullable();
            table.timestamp("anonymised_at").nullable();
            table.timestamps();
            table.soft_deletes();
            table.index(["organisation_id", "form_id"]);
        })
        .await
}
