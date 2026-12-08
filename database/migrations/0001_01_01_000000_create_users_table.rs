use laravel::db::AnyTransaction;

pub async fn migrate(tx: &mut AnyTransaction<'_>) -> laravel::Result<()> {
    tx.schema()
        .create("users", |table| {
            table.uuid("id").primary();
            table.string("name");
            table.string("email").unique();
            table.timestamp("email_verified_at").nullable();
            table.string("password");
            table.boolean("is_platform_operator").default(false).index();
            table.boolean("two_factor_enabled").default(false);
            table.text("two_factor_secret").nullable();
            table.text("two_factor_recovery_codes").nullable();
            table.timestamp("two_factor_confirmed_at").nullable();
            table.integer("two_factor_failed_count").default(0);
            table.timestamp("two_factor_locked_until").nullable();
            table.remember_token();
            table.timestamps();
        })
        .await?;

    tx.schema()
        .create("passkeys", |table| {
            table.uuid("id").primary();
            table
                .foreign_uuid("user_id")
                .index()
                .references("users")
                .cascade_on_delete();
            table.string("name");
            table.string("credential_id").unique();
            table.text("public_key");
            table.integer("counter").default(0);
            table.string("device_type").nullable();
            table.boolean("backed_up").default(false);
            table.timestamp("last_used_at").nullable();
            table.timestamps();
        })
        .await?;

    tx.schema()
        .create("password_reset_tokens", |table| {
            table.string("email").primary();
            table.string("token");
            table.timestamp("created_at").nullable();
        })
        .await
}
