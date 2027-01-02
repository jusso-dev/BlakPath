CREATE INDEX CONCURRENTLY IF NOT EXISTS "application_assignments_application_id_idx" ON "application_assignments" USING btree ("application_id");--> statement-breakpoint
CREATE INDEX CONCURRENTLY IF NOT EXISTS "evidence_application_id_idx" ON "evidence" USING btree ("application_id");--> statement-breakpoint
CREATE INDEX CONCURRENTLY IF NOT EXISTS "decisions_application_id_idx" ON "decisions" USING btree ("application_id");--> statement-breakpoint
CREATE OR REPLACE FUNCTION public.blakpath_current_org_id()
RETURNS uuid
LANGUAGE sql
STABLE
AS $$
  SELECT NULLIF(current_setting('app.org_id', true), '')::uuid
$$;--> statement-breakpoint
DO $rls$
DECLARE
  rec RECORD;
  predicate TEXT;
BEGIN
  FOR rec IN
    SELECT c.table_name, c.is_nullable
    FROM information_schema.columns c
    INNER JOIN information_schema.tables t
      ON t.table_schema = c.table_schema
     AND t.table_name = c.table_name
    WHERE c.table_schema = 'public'
      AND c.column_name = 'organisation_id'
      AND t.table_type = 'BASE TABLE'
    ORDER BY c.table_name
  LOOP
    EXECUTE format('ALTER TABLE public.%I ENABLE ROW LEVEL SECURITY', rec.table_name);
    EXECUTE format('ALTER TABLE public.%I FORCE ROW LEVEL SECURITY', rec.table_name);
    EXECUTE format('DROP POLICY IF EXISTS tenant_isolation ON public.%I', rec.table_name);

    IF rec.is_nullable = 'YES' THEN
      predicate := '(organisation_id IS NULL OR organisation_id = public.blakpath_current_org_id())';
    ELSE
      predicate := '(organisation_id = public.blakpath_current_org_id())';
    END IF;

    EXECUTE format(
      'CREATE POLICY tenant_isolation ON public.%I FOR ALL USING %s WITH CHECK %s',
      rec.table_name,
      predicate,
      predicate
    );
  END LOOP;
END
$rls$;
