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
      OR NEW.guardian_relationship IS DISTINCT FROM OLD.guardian_relationship
      OR NEW.granted_at IS DISTINCT FROM OLD.granted_at
      OR NEW.wording_version IS DISTINCT FROM OLD.wording_version
      OR NEW.wording_sha256 IS DISTINCT FROM OLD.wording_sha256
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

    IF NEW.wording_snapshot IS DISTINCT FROM OLD.wording_snapshot THEN
      IF OLD.wording_snapshot IS NULL
        OR NEW.wording_snapshot IS NULL
        OR NOT (NEW.wording_snapshot ~ '^enc:' OR NEW.wording_snapshot ~ '^\{"v":[0-9]+,')
      THEN
        RAISE EXCEPTION 'append-only consent ledger rejects non-rewrap modification of wording_snapshot on %', TG_TABLE_NAME
          USING ERRCODE = '42501';
      END IF;
    END IF;

    IF NEW.witness_name IS DISTINCT FROM OLD.witness_name THEN
      IF OLD.witness_name IS NULL
        OR NEW.witness_name IS NULL
        OR NOT (NEW.witness_name ~ '^enc:' OR NEW.witness_name ~ '^\{"v":[0-9]+,')
      THEN
        RAISE EXCEPTION 'append-only consent ledger rejects non-rewrap modification of witness_name on %', TG_TABLE_NAME
          USING ERRCODE = '42501';
      END IF;
    END IF;

    IF NEW.guardian_name IS DISTINCT FROM OLD.guardian_name THEN
      IF OLD.guardian_name IS NULL
        OR NEW.guardian_name IS NULL
        OR NOT (NEW.guardian_name ~ '^enc:' OR NEW.guardian_name ~ '^\{"v":[0-9]+,')
      THEN
        RAISE EXCEPTION 'append-only consent ledger rejects non-rewrap modification of guardian_name on %', TG_TABLE_NAME
          USING ERRCODE = '42501';
      END IF;
    END IF;

    RETURN NEW;
  END IF;

  RETURN NULL;
END;
$consent_guard$;
