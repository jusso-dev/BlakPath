CREATE INDEX CONCURRENTLY IF NOT EXISTS "accounts_user_id_idx" ON "accounts" USING btree ("user_id");--> statement-breakpoint
CREATE INDEX CONCURRENTLY IF NOT EXISTS "passkeys_user_id_idx" ON "passkeys" USING btree ("user_id");--> statement-breakpoint
CREATE INDEX CONCURRENTLY IF NOT EXISTS "sessions_user_id_idx" ON "sessions" USING btree ("user_id");--> statement-breakpoint
CREATE INDEX CONCURRENTLY IF NOT EXISTS "sessions_expires_at_idx" ON "sessions" USING btree ("expires_at");--> statement-breakpoint
CREATE INDEX CONCURRENTLY IF NOT EXISTS "two_factors_user_id_idx" ON "two_factors" USING btree ("user_id");--> statement-breakpoint
CREATE INDEX CONCURRENTLY IF NOT EXISTS "verifications_identifier_idx" ON "verifications" USING btree ("identifier");--> statement-breakpoint
CREATE INDEX CONCURRENTLY IF NOT EXISTS "verifications_expires_at_idx" ON "verifications" USING btree ("expires_at");--> statement-breakpoint
-- Reconcile any duplicate platform-wide feature flag rows before enforcing uniqueness.
DELETE FROM "feature_flags"
WHERE "id" IN (
  SELECT "id"
  FROM (
    SELECT "id",
           ROW_NUMBER() OVER (
             PARTITION BY "key"
             ORDER BY "updated_at" DESC, "created_at" DESC, "id" DESC
           ) AS "rn"
    FROM "feature_flags"
    WHERE "organisation_id" IS NULL
  ) AS "dups"
  WHERE "dups"."rn" > 1
);--> statement-breakpoint
CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS "feature_flags_platform_key_unique" ON "feature_flags" USING btree ("key") WHERE "feature_flags"."organisation_id" is null;--> statement-breakpoint
CREATE INDEX CONCURRENTLY IF NOT EXISTS "organisation_domains_org_idx" ON "organisation_domains" USING btree ("organisation_id");--> statement-breakpoint
CREATE INDEX CONCURRENTLY IF NOT EXISTS "membership_invitations_org_role_idx" ON "membership_invitations" USING btree ("organisation_id","role_id");--> statement-breakpoint
CREATE INDEX CONCURRENTLY IF NOT EXISTS "membership_roles_role_idx" ON "membership_roles" USING btree ("role_id");--> statement-breakpoint
-- Reconcile any duplicate platform roles (organisation_id IS NULL) created by
-- concurrent first-run seeds, preserving role_permissions, membership_roles,
-- and membership_invitations references before enforcing uniqueness.
DO $$
BEGIN
  WITH ranked AS (
    SELECT "id",
           "slug",
           FIRST_VALUE("id") OVER (
             PARTITION BY "slug"
             ORDER BY "created_at" ASC, "id" ASC
           ) AS "keep_id"
    FROM "roles"
    WHERE "organisation_id" IS NULL
  ),
  dups AS (
    SELECT "id" AS "dup_id", "keep_id"
    FROM ranked
    WHERE "id" <> "keep_id"
  )
  INSERT INTO "role_permissions" ("id", "role_id", "permission_key", "created_at", "updated_at")
  SELECT gen_random_uuid(), d."keep_id", rp."permission_key", rp."created_at", rp."updated_at"
  FROM "role_permissions" rp
  INNER JOIN dups d ON rp."role_id" = d."dup_id"
  ON CONFLICT ("role_id", "permission_key") DO NOTHING;

  WITH ranked AS (
    SELECT "id",
           "slug",
           FIRST_VALUE("id") OVER (
             PARTITION BY "slug"
             ORDER BY "created_at" ASC, "id" ASC
           ) AS "keep_id"
    FROM "roles"
    WHERE "organisation_id" IS NULL
  ),
  dups AS (
    SELECT "id" AS "dup_id", "keep_id"
    FROM ranked
    WHERE "id" <> "keep_id"
  )
  INSERT INTO "membership_roles" ("id", "membership_id", "role_id", "created_at", "updated_at")
  SELECT gen_random_uuid(), mr."membership_id", d."keep_id", mr."created_at", mr."updated_at"
  FROM "membership_roles" mr
  INNER JOIN dups d ON mr."role_id" = d."dup_id"
  ON CONFLICT ("membership_id", "role_id") DO NOTHING;

  WITH ranked AS (
    SELECT "id",
           "slug",
           FIRST_VALUE("id") OVER (
             PARTITION BY "slug"
             ORDER BY "created_at" ASC, "id" ASC
           ) AS "keep_id"
    FROM "roles"
    WHERE "organisation_id" IS NULL
  ),
  dups AS (
    SELECT "id" AS "dup_id", "keep_id"
    FROM ranked
    WHERE "id" <> "keep_id"
  )
  UPDATE "membership_invitations" mi
  SET "role_id" = d."keep_id"
  FROM dups d
  WHERE mi."role_id" = d."dup_id";

  DELETE FROM "roles"
  WHERE "id" IN (
    SELECT "id"
    FROM (
      SELECT "id",
             ROW_NUMBER() OVER (
               PARTITION BY "slug"
               ORDER BY "created_at" ASC, "id" ASC
             ) AS "rn"
      FROM "roles"
      WHERE "organisation_id" IS NULL
    ) AS "ranked_roles"
    WHERE "ranked_roles"."rn" > 1
  );
END $$;--> statement-breakpoint
CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS "roles_platform_slug_unique" ON "roles" USING btree ("slug") WHERE "roles"."organisation_id" is null;--> statement-breakpoint
CREATE INDEX CONCURRENTLY IF NOT EXISTS "certificates_decision_idx" ON "certificates" USING btree ("decision_id");
