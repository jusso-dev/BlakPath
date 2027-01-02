-- Minimal read-only SECURITY DEFINER routing helpers for pre-tenant lookup paths.
-- Under FORCE ROW LEVEL SECURITY + a NOBYPASSRLS application role (blakpath_app),
-- unauthenticated or pre-org-selection callers do not yet have an app.org_id GUC.
-- Each helper returns ONLY routing identifiers (never sensitive PII) so the Go
-- backend can immediately establish a transaction-local TenantScope (db.ScopeFor)
-- for all subsequent tenant reads and writes.
CREATE OR REPLACE FUNCTION public.blakpath_list_user_memberships(p_user_id uuid)
RETURNS TABLE(organisation_id uuid, membership_id uuid, membership_status text)
LANGUAGE sql
STABLE
SECURITY DEFINER
SET search_path = public, pg_temp
AS $$
  SELECT m.organisation_id, m.id AS membership_id, m.status::text AS membership_status
  FROM public.memberships m
  WHERE m.user_id = p_user_id
$$;--> statement-breakpoint
CREATE OR REPLACE FUNCTION public.blakpath_lookup_api_key_org(p_key_hash text)
RETURNS uuid
LANGUAGE sql
STABLE
SECURITY DEFINER
SET search_path = public, pg_temp
AS $$
  SELECT k.organisation_id
  FROM public.api_keys k
  WHERE k.key_hash = p_key_hash
  LIMIT 1
$$;--> statement-breakpoint
CREATE OR REPLACE FUNCTION public.blakpath_lookup_form_invitation_org(p_token_hash text)
RETURNS uuid
LANGUAGE sql
STABLE
SECURITY DEFINER
SET search_path = public, pg_temp
AS $$
  SELECT fi.organisation_id
  FROM public.form_invitations fi
  WHERE fi.token_hash = p_token_hash
  LIMIT 1
$$;--> statement-breakpoint
CREATE OR REPLACE FUNCTION public.blakpath_lookup_correspondence_token_org(p_token_hash text)
RETURNS uuid
LANGUAGE sql
STABLE
SECURITY DEFINER
SET search_path = public, pg_temp
AS $$
  SELECT ci.organisation_id
  FROM public.correspondence_items ci
  WHERE ci.portal_token_hash = p_token_hash
  LIMIT 1
$$;--> statement-breakpoint
CREATE OR REPLACE FUNCTION public.blakpath_lookup_outlook_subscription_org(p_subscription_id text)
RETURNS uuid
LANGUAGE sql
STABLE
SECURITY DEFINER
SET search_path = public, pg_temp
AS $$
  SELECT occ.organisation_id
  FROM public.outlook_calendar_connections occ
  WHERE occ.subscription_id = p_subscription_id
  LIMIT 1
$$;--> statement-breakpoint
CREATE OR REPLACE FUNCTION public.blakpath_lookup_certificate_verify_org(p_verification_code text)
RETURNS uuid
LANGUAGE sql
STABLE
SECURITY DEFINER
SET search_path = public, pg_temp
AS $$
  SELECT c.organisation_id
  FROM public.certificates c
  WHERE c.verification_code = p_verification_code
    AND c.deleted_at IS NULL
  LIMIT 1
$$;--> statement-breakpoint
REVOKE ALL ON FUNCTION public.blakpath_list_user_memberships(uuid) FROM PUBLIC;--> statement-breakpoint
REVOKE ALL ON FUNCTION public.blakpath_lookup_api_key_org(text) FROM PUBLIC;--> statement-breakpoint
REVOKE ALL ON FUNCTION public.blakpath_lookup_form_invitation_org(text) FROM PUBLIC;--> statement-breakpoint
REVOKE ALL ON FUNCTION public.blakpath_lookup_correspondence_token_org(text) FROM PUBLIC;--> statement-breakpoint
REVOKE ALL ON FUNCTION public.blakpath_lookup_outlook_subscription_org(text) FROM PUBLIC;--> statement-breakpoint
REVOKE ALL ON FUNCTION public.blakpath_lookup_certificate_verify_org(text) FROM PUBLIC;--> statement-breakpoint
DO $grants$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'blakpath_app') THEN
    GRANT EXECUTE ON FUNCTION public.blakpath_list_user_memberships(uuid) TO blakpath_app;
    GRANT EXECUTE ON FUNCTION public.blakpath_lookup_api_key_org(text) TO blakpath_app;
    GRANT EXECUTE ON FUNCTION public.blakpath_lookup_form_invitation_org(text) TO blakpath_app;
    GRANT EXECUTE ON FUNCTION public.blakpath_lookup_correspondence_token_org(text) TO blakpath_app;
    GRANT EXECUTE ON FUNCTION public.blakpath_lookup_outlook_subscription_org(text) TO blakpath_app;
    GRANT EXECUTE ON FUNCTION public.blakpath_lookup_certificate_verify_org(text) TO blakpath_app;
  END IF;
END
$grants$;
