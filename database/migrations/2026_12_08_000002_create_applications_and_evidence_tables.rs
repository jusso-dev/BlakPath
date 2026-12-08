use laravel::db::AnyTransaction;

pub async fn migrate(tx: &mut AnyTransaction<'_>) -> laravel::Result<()> {
    tx.schema()
        .create("applications", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table.string("reference");
            table.string("reference_bidx").nullable();
            table
                .foreign_uuid("applicant_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.text("applicant_name");
            table.string("applicant_name_bidx").nullable();
            table.text("applicant_name_tokens").nullable();
            table.string("status").default("draft");
            table.string("priority").default("normal");
            table
                .foreign_uuid("current_assignee_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table
                .foreign_uuid("client_id")
                .nullable()
                .references("clients")
                .null_on_delete();
            table
                .foreign_uuid("created_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.json("intake").nullable();
            table.timestamp("submitted_at").nullable();
            table.timestamp("decided_at").nullable();
            table.timestamp("withdrawn_at").nullable();
            table.text("withdrawn_reason").nullable();
            table.timestamp("closed_at").nullable();
            table.timestamp("anonymised_at").nullable();
            table.timestamps();
            table.soft_deletes();
            table.unique(["organisation_id", "reference"]);
            table.index(["organisation_id", "status"]);
            table.index(["organisation_id", "applicant_user_id"]);
            table.index(["organisation_id", "current_assignee_user_id"]);
            table.index(["organisation_id", "applicant_name_bidx"]);
        })
        .await?;

    tx.schema()
        .create("application_assignments", |table| {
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
                .foreign_uuid("assignee_user_id")
                .references("users")
                .restrict_on_delete();
            table
                .foreign_uuid("assigned_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.string("role_context").nullable();
            table.string("status").default("active");
            table.timestamp("assigned_at");
            table.timestamp("released_at").nullable();
            table.timestamps();
            table.index(["organisation_id", "application_id"]);
            table.index(["organisation_id", "assignee_user_id", "status"]);
        })
        .await?;

    tx.schema()
        .create("application_status_history", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table
                .foreign_uuid("application_id")
                .references("applications")
                .cascade_on_delete();
            table.string("from_status").nullable();
            table.string("to_status");
            table.string("action");
            table
                .foreign_uuid("actor_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.text("note").nullable();
            table.timestamp("created_at");
            table.index(["organisation_id", "application_id"]);
        })
        .await?;

    tx.schema()
        .create("application_notes", |table| {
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
                .foreign_uuid("author_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.text("body");
            table.string("visibility").default("staff");
            table.timestamps();
            table.soft_deletes();
            table.index(["organisation_id", "application_id"]);
        })
        .await?;

    tx.schema()
        .create("evidence_requests", |table| {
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
                .foreign_uuid("requested_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.text("description");
            table.string("status").default("open");
            table.timestamp("due_at").nullable();
            table.timestamp("fulfilled_at").nullable();
            table.timestamp("cancelled_at").nullable();
            table.timestamp("overdue_notified_at").nullable();
            table.timestamps();
            table.index(["organisation_id", "application_id"]);
            table.index(["organisation_id", "status"]);
        })
        .await?;

    tx.schema()
        .create("evidence", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table
                .foreign_uuid("application_id")
                .nullable()
                .references("applications")
                .cascade_on_delete();
            table.uuid("form_invitation_id").nullable().index();
            table
                .foreign_uuid("uploaded_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.string("receipt_channel").nullable();
            table.string("received_on").nullable();
            table
                .foreign_uuid("fulfils_request_id")
                .nullable()
                .references("evidence_requests")
                .null_on_delete();
            table.string("file_name");
            table.string("declared_content_type");
            table.string("detected_content_type").nullable();
            table.big_integer("size_bytes");
            table.string("status").default("pending");
            table.string("quarantine_key").nullable();
            table.string("evidence_key").nullable();
            table.string("sha256").nullable();
            table.string("scan_result").nullable();
            table.string("scan_signature").nullable();
            table.timestamp("scanned_at").nullable();
            table.string("classification").nullable();
            table
                .foreign_uuid("classified_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.timestamp("classified_at").nullable();
            table.timestamp("anonymised_at").nullable();
            table.timestamps();
            table.soft_deletes();
            table.index(["organisation_id", "application_id"]);
            table.index(["organisation_id", "status"]);
        })
        .await?;

    tx.schema()
        .create("reviews", |table| {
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
                .foreign_uuid("reviewer_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.string("status").default("draft");
            table.text("content");
            table.timestamp("finalised_at").nullable();
            table
                .foreign_uuid("finalised_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.timestamp("reopened_at").nullable();
            table.timestamps();
            table.soft_deletes();
            table.index(["organisation_id", "application_id"]);
        })
        .await?;

    tx.schema()
        .create("review_comments", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table
                .foreign_uuid("review_id")
                .references("reviews")
                .cascade_on_delete();
            table
                .foreign_uuid("author_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.text("body");
            table.timestamps();
            table.soft_deletes();
            table.index(["organisation_id", "review_id"]);
        })
        .await?;

    tx.schema()
        .create("family_links", |table| {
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
                .foreign_uuid("requested_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.string("relationship");
            table.text("relative_name");
            table.text("community").nullable();
            table.text("notes").nullable();
            table.boolean("relative_deceased").default(false);
            table.string("status").default("requested");
            table
                .foreign_uuid("decided_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.timestamp("decided_at").nullable();
            table.text("decision_note").nullable();
            table.timestamps();
            table.soft_deletes();
            table.index(["organisation_id", "application_id"]);
        })
        .await
}
