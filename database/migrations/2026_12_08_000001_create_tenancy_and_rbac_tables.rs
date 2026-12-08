use laravel::db::AnyTransaction;

pub async fn migrate(tx: &mut AnyTransaction<'_>) -> laravel::Result<()> {
    tx.schema()
        .create("organisations", |table| {
            table.uuid("id").primary();
            table.string("legal_name");
            table.string("trading_name").nullable();
            table.string("organisation_type").nullable();
            table.string("abn").nullable();
            table.string("slug").unique();
            table.string("status").default("draft").index();
            table.text("status_reason").nullable();
            table.string("region").default("ap-southeast-2");
            table.boolean("public_applications_open").default(false);
            table.timestamps();
        })
        .await?;

    tx.schema()
        .create("organisation_settings", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .unique()
                .references("organisations")
                .cascade_on_delete();
            table.json("terminology").nullable();
            table.json("branding").nullable();
            table.json("public_guidance").nullable();
            table.json("eligibility_guidance").nullable();
            table.json("evidence_requirements").nullable();
            table.json("consent_wording").nullable();
            table.json("retention_defaults").nullable();
            table.json("escalation_contacts").nullable();
            table.json("readiness_checklist").nullable();
            table.integer("staff_idle_timeout_seconds").default(2700);
            table.string("agreement_reference").nullable();
            table.timestamp("agreement_signed_at").nullable();
            table.timestamps();
        })
        .await?;

    tx.schema()
        .create("organisation_domains", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .index()
                .references("organisations")
                .cascade_on_delete();
            table.string("domain").unique();
            table.boolean("verified").default(false);
            table.string("verification_token").nullable();
            table.timestamps();
        })
        .await?;

    tx.schema()
        .create("feature_flags", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .nullable()
                .references("organisations")
                .cascade_on_delete();
            table.string("key");
            table.boolean("enabled").default(false);
            table.timestamps();
            table.unique(["organisation_id", "key"]);
        })
        .await?;

    tx.schema()
        .create("organisation_keys", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .unique()
                .references("organisations")
                .cascade_on_delete();
            table.string("custody_mode").default("blakpath_managed");
            table.string("kms_key_arn");
            table.integer("key_version").default(1);
            table.string("previous_kms_key_arn").nullable();
            table.integer("previous_key_version").nullable();
            table.string("status").default("active");
            table.string("validation_status").default("passed");
            table.timestamp("validated_at").nullable();
            table.text("validation_failure").nullable();
            table.text("canary_ciphertext").nullable();
            table.timestamp("last_health_at").nullable();
            table.string("last_health_state").nullable();
            table.boolean("escrow").default(false);
            table.string("escrow_consent_reference").nullable();
            table.timestamp("escrow_consented_at").nullable();
            table.string("escrow_package_digest").nullable();
            table.timestamp("rotated_at").nullable();
            table.timestamps();
        })
        .await?;

    tx.schema()
        .create("destruction_certificates", |table| {
            table.uuid("id").primary();
            table.uuid("organisation_id").index();
            table.string("kms_key_arn");
            table.integer("key_version");
            table.json("certificate");
            table.timestamps();
        })
        .await?;

    tx.schema()
        .create("permissions", |table| {
            table.string("key").primary();
            table.text("description");
            table.string("category").index();
            table.timestamps();
        })
        .await?;

    tx.schema()
        .create("roles", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .nullable()
                .references("organisations")
                .cascade_on_delete();
            table.string("slug");
            table.string("name");
            table.text("description").nullable();
            table.boolean("is_system").default(false);
            table.timestamps();
            table.unique(["organisation_id", "slug"]);
        })
        .await?;

    tx.schema()
        .create("role_permissions", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("role_id")
                .references("roles")
                .cascade_on_delete();
            table.string("permission_key").index();
            table.timestamps();
            table.unique(["role_id", "permission_key"]);
        })
        .await?;

    tx.schema()
        .create("teams", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table.string("slug");
            table.string("name");
            table.text("description").nullable();
            table.timestamps();
            table.unique(["organisation_id", "slug"]);
            table.index(["organisation_id", "name"]);
        })
        .await?;

    tx.schema()
        .create("team_memberships", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table
                .foreign_uuid("team_id")
                .references("teams")
                .cascade_on_delete();
            table
                .foreign_uuid("user_id")
                .references("users")
                .cascade_on_delete();
            table.string("role").default("member");
            table.timestamps();
            table.unique(["team_id", "user_id"]);
            table.index(["organisation_id", "user_id"]);
        })
        .await?;

    tx.schema()
        .create("groups", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table
                .foreign_uuid("team_id")
                .nullable()
                .references("teams")
                .null_on_delete();
            table.string("slug");
            table.string("name");
            table.text("description").nullable();
            table.timestamps();
            table.unique(["organisation_id", "slug"]);
        })
        .await?;

    tx.schema()
        .create("group_memberships", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table
                .foreign_uuid("group_id")
                .references("groups")
                .cascade_on_delete();
            table
                .foreign_uuid("user_id")
                .references("users")
                .cascade_on_delete();
            table.timestamps();
            table.unique(["group_id", "user_id"]);
        })
        .await?;

    tx.schema()
        .create("memberships", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table
                .foreign_uuid("user_id")
                .references("users")
                .cascade_on_delete();
            table.string("status").default("invited");
            table
                .foreign_uuid("invited_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.boolean("email_notifications").default(true);
            table.timestamps();
            table.unique(["organisation_id", "user_id"]);
            table.index(["organisation_id", "status"]);
        })
        .await?;

    tx.schema()
        .create("membership_roles", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("membership_id")
                .references("memberships")
                .cascade_on_delete();
            table
                .foreign_uuid("role_id")
                .references("roles")
                .cascade_on_delete();
            table.timestamps();
            table.unique(["membership_id", "role_id"]);
        })
        .await?;

    tx.schema()
        .create("membership_invitations", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table.string("email");
            table
                .foreign_uuid("role_id")
                .references("roles")
                .restrict_on_delete();
            table
                .foreign_uuid("team_id")
                .nullable()
                .references("teams")
                .null_on_delete();
            table.string("token_hash").unique();
            table.text("token_encrypted").nullable();
            table.string("status").default("pending");
            table
                .foreign_uuid("invited_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table
                .foreign_uuid("accepted_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.timestamp("expires_at");
            table.timestamp("last_sent_at").nullable();
            table.timestamp("accepted_at").nullable();
            table.timestamp("revoked_at").nullable();
            table.timestamps();
            table.index(["organisation_id", "status"]);
            table.index(["organisation_id", "email"]);
        })
        .await?;

    tx.schema()
        .create("clients", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table.string("display_name");
            table.string("contact_email").nullable();
            table.string("contact_phone").nullable();
            table
                .foreign_uuid("linked_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table
                .foreign_uuid("assigned_team_id")
                .nullable()
                .references("teams")
                .null_on_delete();
            table.text("notes").nullable();
            table.timestamps();
            table.soft_deletes();
            table.index(["organisation_id", "assigned_team_id"]);
            table.index(["organisation_id", "display_name"]);
        })
        .await?;

    tx.schema()
        .create("consent_records", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table
                .foreign_uuid("subject_user_id")
                .references("users")
                .cascade_on_delete();
            table
                .foreign_uuid("recorded_by_user_id")
                .nullable()
                .references("users")
                .null_on_delete();
            table.string("purpose");
            table.string("status").default("granted");
            table.timestamp("granted_at");
            table.timestamp("expires_at").nullable();
            table.timestamp("revoked_at").nullable();
            table.text("notes").nullable();
            table.text("wording_snapshot").nullable();
            table.timestamps();
            table.index(["organisation_id", "subject_user_id"]);
        })
        .await?;

    tx.schema()
        .create("representative_authorisations", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("organisation_id")
                .references("organisations")
                .cascade_on_delete();
            table
                .foreign_uuid("subject_user_id")
                .references("users")
                .cascade_on_delete();
            table
                .foreign_uuid("representative_user_id")
                .references("users")
                .cascade_on_delete();
            table.string("purpose");
            table.string("status").default("pending");
            table.timestamp("granted_at").nullable();
            table.timestamp("expires_at").nullable();
            table.timestamp("revoked_at").nullable();
            table
                .foreign_uuid("consent_record_id")
                .nullable()
                .references("consent_records")
                .null_on_delete();
            table.timestamps();
            table.index(["organisation_id", "subject_user_id"]);
            table.index(["organisation_id", "representative_user_id"]);
        })
        .await
}
