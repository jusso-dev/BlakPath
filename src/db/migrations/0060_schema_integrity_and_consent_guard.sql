DROP INDEX IF EXISTS "feature_flags_org_key_unique";--> statement-breakpoint
DROP INDEX IF EXISTS "feature_flags_platform_key_unique";--> statement-breakpoint
ALTER TABLE "feature_flags" ADD CONSTRAINT "feature_flags_org_key_unique" UNIQUE NULLS NOT DISTINCT("organisation_id","key");--> statement-breakpoint
DROP INDEX IF EXISTS "roles_org_slug_unique";--> statement-breakpoint
DROP INDEX IF EXISTS "roles_platform_slug_unique";--> statement-breakpoint
ALTER TABLE "roles" ADD CONSTRAINT "roles_org_slug_unique" UNIQUE NULLS NOT DISTINCT("organisation_id","slug");--> statement-breakpoint
CREATE INDEX CONCURRENTLY IF NOT EXISTS "certificates_org_decision_idx" ON "certificates" USING btree ("organisation_id","decision_id");--> statement-breakpoint
CREATE INDEX CONCURRENTLY IF NOT EXISTS "webhook_deliveries_org_endpoint_created_idx" ON "webhook_deliveries" USING btree ("organisation_id","endpoint_id","created_at");--> statement-breakpoint
CREATE INDEX CONCURRENTLY IF NOT EXISTS "audit_events_org_resource_timestamp_idx" ON "audit_events" USING btree ("organisation_id","resource_type","resource_id","timestamp");--> statement-breakpoint
CREATE OR REPLACE FUNCTION blakpath_guard_consent_records()
RETURNS trigger
LANGUAGE plpgsql
AS $consent_guard$
BEGIN
  IF TG_OP = 'TRUNCATE' THEN
    RAISE EXCEPTION 'append-only consent ledger rejects TRUNCATE on %', TG_TABLE_NAME
      USING ERRCODE = '42501';
  END IF;

  IF TG_OP = 'DELETE' THEN
    IF EXISTS (SELECT 1 FROM public.organisations WHERE id = OLD.organisation_id) THEN
      RAISE EXCEPTION 'append-only consent ledger rejects direct DELETE on %', TG_TABLE_NAME
        USING ERRCODE = '42501';
    END IF;
    RETURN OLD;
  END IF;

  IF TG_OP = 'UPDATE' THEN
    IF NEW.id IS DISTINCT FROM OLD.id
      OR NEW.organisation_id IS DISTINCT FROM OLD.organisation_id
      OR NEW.subject_user_id IS DISTINCT FROM OLD.subject_user_id
      OR NEW.client_id IS DISTINCT FROM OLD.client_id
      OR (
        NEW.recorded_by_user_id IS DISTINCT FROM OLD.recorded_by_user_id
        AND NOT (
          NEW.recorded_by_user_id IS NULL
          AND OLD.recorded_by_user_id IS NOT NULL
          AND NOT EXISTS (SELECT 1 FROM public.users WHERE id = OLD.recorded_by_user_id)
        )
      )
      OR NEW.purpose IS DISTINCT FROM OLD.purpose
      OR NEW.method IS DISTINCT FROM OLD.method
      OR NEW.witness_name IS DISTINCT FROM OLD.witness_name
      OR NEW.guardian_name IS DISTINCT FROM OLD.guardian_name
      OR NEW.guardian_relationship IS DISTINCT FROM OLD.guardian_relationship
      OR NEW.granted_at IS DISTINCT FROM OLD.granted_at
      OR NEW.wording_version IS DISTINCT FROM OLD.wording_version
      OR NEW.wording_sha256 IS DISTINCT FROM OLD.wording_sha256
      OR NEW.wording_snapshot IS DISTINCT FROM OLD.wording_snapshot
      OR NEW.created_at IS DISTINCT FROM OLD.created_at
    THEN
      RAISE EXCEPTION 'append-only consent ledger rejects modification of immutable grant fields on %', TG_TABLE_NAME
        USING ERRCODE = '42501';
    END IF;

    IF NEW.notes IS DISTINCT FROM OLD.notes THEN
      IF OLD.notes IS NULL
        OR NEW.notes IS NULL
        OR NOT (NEW.notes ~ '^enc:' OR NEW.notes ~ '^\{"v":[0-9]+,')
      THEN
        RAISE EXCEPTION 'append-only consent ledger rejects non-rewrap modification of notes on %', TG_TABLE_NAME
          USING ERRCODE = '42501';
      END IF;
    END IF;

    RETURN NEW;
  END IF;

  RETURN NULL;
END;
$consent_guard$;--> statement-breakpoint
CREATE OR REPLACE TRIGGER consent_records_guard_update
  BEFORE UPDATE ON consent_records
  FOR EACH ROW
  EXECUTE FUNCTION blakpath_guard_consent_records();--> statement-breakpoint
ALTER TABLE consent_records ENABLE ALWAYS TRIGGER consent_records_guard_update;--> statement-breakpoint
CREATE OR REPLACE TRIGGER consent_records_guard_delete
  BEFORE DELETE ON consent_records
  FOR EACH ROW
  EXECUTE FUNCTION blakpath_guard_consent_records();--> statement-breakpoint
ALTER TABLE consent_records ENABLE ALWAYS TRIGGER consent_records_guard_delete;--> statement-breakpoint
CREATE OR REPLACE TRIGGER consent_records_guard_truncate
  BEFORE TRUNCATE ON consent_records
  FOR EACH STATEMENT
  EXECUTE FUNCTION blakpath_guard_consent_records();--> statement-breakpoint
ALTER TABLE consent_records ENABLE ALWAYS TRIGGER consent_records_guard_truncate;
