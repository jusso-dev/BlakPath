use laravel::db::{AnyTransaction, Driver};

pub async fn migrate(tx: &mut AnyTransaction<'_>) -> laravel::Result<()> {
    tx.schema()
        .create("api_keys", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table.string("name");
            table.string("key_hash").unique();
            table.string("prefix");
            table.json("scopes");
            table.text("purpose").nullable();
            table.string("destination").nullable();
            table
                .foreign_uuid("created_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.timestamp("last_used_at").nullable();
            table.timestamp("expires_at").nullable();
            table.timestamp("revoked_at").nullable();
            table.timestamps();
            table.index(["organisation_id"]);
        })
        .await?;

    tx.schema()
        .create("webhook_endpoints", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table.string("url");
            table.text("secret");
            table.json("events");
            table.boolean("active").default(true);
            table
                .foreign_uuid("created_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.timestamps();
            table.soft_deletes();
            table.index(["organisation_id"]);
        })
        .await?;

    tx.schema()
        .create("webhook_deliveries", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table
                .foreign_uuid("endpoint_id")
                .references("webhook_endpoints")
                .cascade_on_delete();
            table.string("event");
            table.json("payload");
            table.string("status").default("pending");
            table.integer("attempts").default(0);
            table.integer("last_response_code").nullable();
            table.text("last_error").nullable();
            table.timestamp("delivered_at").nullable();
            table.timestamps();
            table.index(["organisation_id", "endpoint_id"]);
        })
        .await?;

    tx.schema()
        .create("export_requests", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table
                .foreign_uuid("requested_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.string("export_type");
            table.json("params").nullable();
            table.string("status").default("pending");
            table.timestamp("started_at").nullable();
            table.integer("attempts").default(0);
            table.string("object_key").nullable();
            table.big_integer("row_count").nullable();
            table.text("error").nullable();
            table.timestamp("expires_at").nullable();
            table.timestamp("completed_at").nullable();
            table.timestamps();
            table.index(["organisation_id", "status"]);
        })
        .await?;

    tx.schema()
        .create("organisation_sso_providers", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table.string("provider_key");
            table.string("issuer");
            table.string("client_id");
            table.string("domain");
            table.boolean("enabled").default(false);
            table.timestamps();
            table.unique(["organisation_id", "provider_key"]);
            table.index(["organisation_id", "domain"]);
        })
        .await?;

    tx.schema()
        .create("scim_credentials", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table.string("name");
            table.string("token_hash").unique();
            table.string("prefix");
            table.boolean("allow_organisation_admin").default(false);
            table
                .foreign_uuid("created_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.timestamp("last_used_at").nullable();
            table.timestamp("expires_at").nullable();
            table.timestamp("revoked_at").nullable();
            table.timestamps();
            table.index(["organisation_id"]);
        })
        .await?;

    tx.schema()
        .create("notifications", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table
                .foreign_uuid("user_id")
                .references("users")
                .cascade_on_delete();
            table.string("kind");
            table.string("title");
            table.text("body").nullable();
            table.string("resource_type").nullable();
            table.string("resource_id").nullable();
            table.timestamp("read_at").nullable();
            table.timestamp("emailed_at").nullable();
            table.string("dedupe_key").nullable();
            table.timestamps();
            table.index(["organisation_id", "user_id"]);
        })
        .await?;

    tx.schema()
        .create("user_dashboard_layouts", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table
                .foreign_uuid("user_id")
                .references("users")
                .cascade_on_delete();
            table.json("widget_order");
            table.timestamps();
            table.unique(["organisation_id", "user_id"]);
        })
        .await?;

    tx.schema()
        .create("retention_policies", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table.string("resource_type");
            table.string("disposal_class").nullable();
            table.string("jurisdiction").nullable();
            table.integer("retention_days").nullable();
            table.string("action");
            table.string("disposal_authority_ref").nullable();
            table.boolean("active").default(false);
            table
                .foreign_uuid("created_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table
                .foreign_uuid("approved_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.timestamp("approved_at").nullable();
            table.timestamps();
            table.soft_deletes();
            table.index(["organisation_id", "resource_type"]);
        })
        .await?;

    tx.schema()
        .create("disposal_authority_signoffs", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table.string("jurisdiction");
            table.string("disposal_class");
            table.string("catalogue_version");
            table.string("authority_reference");
            table.boolean("permanent").default(false);
            table.integer("minimum_retention_days").nullable();
            table.text("notes").nullable();
            table
                .foreign_uuid("signed_off_by_user_id")
                .references("users")
                .restrict_on_delete();
            table.timestamp("signed_off_at");
            table.timestamp("superseded_at").nullable();
            table.timestamps();
        })
        .await?;

    tx.schema()
        .create("destruction_register", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table.string("resource_type");
            table.string("resource_id");
            table.string("disposal_class");
            table.string("jurisdiction");
            table.string("authority_reference");
            table.uuid("policy_id");
            table.timestamp("destroyed_at");
            table.string("correlation_id");
            table.timestamps();
            table.index(["organisation_id", "destroyed_at"]);
        })
        .await?;

    tx.schema()
        .create("legal_holds", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table.string("resource_type");
            table.string("resource_id");
            table.text("reason");
            table
                .foreign_uuid("placed_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table
                .foreign_uuid("released_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.timestamp("released_at").nullable();
            table.timestamps();
            table.index(["organisation_id", "resource_type", "resource_id"]);
        })
        .await?;

    tx.schema()
        .create("audit_events", |table| {
            table.uuid("id").primary();
            table.uuid("organisation_id").nullable().index();
            table.timestamp("occurred_at");
            table.uuid("actor_user_id").nullable();
            table.string("acting_role").nullable();
            table.string("session_id").nullable();
            table.string("action");
            table.string("resource_type");
            table.string("resource_id").nullable();
            table.string("result");
            table.string("reason").nullable();
            table.string("ip_address").nullable();
            table.text("user_agent").nullable();
            table.string("correlation_id").nullable();
            table.json("before_meta").nullable();
            table.json("after_meta").nullable();
            table.string("prev_hash").nullable();
            table.string("hash");
            table.index(["organisation_id", "occurred_at"]);
        })
        .await?;

    tx.schema()
        .create("audit_integrity_checkpoints", |table| {
            table.uuid("id").primary();
            table.uuid("organisation_id").nullable().index();
            table.timestamp("period_start");
            table.timestamp("period_end");
            table.big_integer("event_count");
            table.string("start_hash");
            table.string("end_hash");
            table.timestamp("verified_at").nullable();
            table.uuid("verified_by").nullable();
            table.timestamps();
        })
        .await?;

    tx.schema()
        .create("audit_monthly_reviews", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table.string("period_month");
            table
                .foreign_uuid("reviewed_by_user_id")
                .references("users")
                .restrict_on_delete();
            table.json("checklist");
            table.string("outcome");
            table.timestamps();
            table.index(["organisation_id", "period_month"]);
        })
        .await?;

    tx.schema()
        .create("break_glass_requests", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table.string("support_case_ref");
            table
                .foreign_uuid("requested_by_user_id")
                .references("users")
                .restrict_on_delete();
            table.text("purpose");
            table.string("scope");
            table.string("status").default("requested");
            table.text("denial_reason").nullable();
            table
                .foreign_uuid("approved_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.boolean("step_up_verified").default(false);
            table.integer("duration_minutes").default(60);
            table.timestamp("expires_at").nullable();
            table.timestamp("activated_at").nullable();
            table.timestamp("revoked_at").nullable();
            table.timestamp("review_due_at").nullable();
            table.timestamp("reviewed_at").nullable();
            table
                .foreign_uuid("reviewed_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.text("review_notes").nullable();
            table.timestamps();
            table.index(["organisation_id", "status"]);
        })
        .await?;

    if tx.driver() == Driver::Postgres {
        tx.query(
            "CREATE OR REPLACE FUNCTION audit_append_only_guard() RETURNS trigger AS $$ \
             BEGIN \
                 RAISE EXCEPTION 'audit tables are append-only' USING ERRCODE = '42501'; \
             END; \
             $$ LANGUAGE plpgsql",
        )
        .statement()
        .await?;

        tx.query(
            "CREATE TRIGGER audit_events_append_only \
             BEFORE UPDATE OR DELETE OR TRUNCATE ON audit_events \
             FOR EACH STATEMENT EXECUTE FUNCTION audit_append_only_guard()",
        )
        .statement()
        .await?;

        tx.query(
            "CREATE TRIGGER audit_checkpoints_append_only \
             BEFORE UPDATE OR DELETE OR TRUNCATE ON audit_integrity_checkpoints \
             FOR EACH STATEMENT EXECUTE FUNCTION audit_append_only_guard()",
        )
        .statement()
        .await?;
    }

    Ok(())
}
