# Tenant isolation

BlakPath is multi-tenant: many authorised organisations share one deployment,
and **their data must never leak across the tenant boundary.** This is the
single most important security property in the system after "the software never
determines Aboriginality".

The model is **defence in depth**: no one control is trusted on its own.
Application-layer tenant scoping (`TenantScope` + `scope_guard_test.go` static
enforcement) is backed by PostgreSQL Row-Level Security (`ENABLE` + `FORCE ROW
LEVEL SECURITY` on every table carrying `organisation_id`, see section 7) and
verified by live cross-tenant HTTP and database test suites.

## Non-negotiables

- Every tenant-owned row carries a non-null `organisation_id`
  (`organisationId()` helper in `src/db/schema/_helpers.ts`).
- The organisation id is **never** trusted from the browser, a URL, a form field
  or a queue message. It is **derived from the authenticated session and
  DB-verified against the user's membership** before any tenant work begins.
- The `organisations` table is the tenant boundary itself, so it carries **no**
  `organisation_id` (see `src/db/schema/tenancy.ts`).

## The layers

```mermaid
flowchart TD
  input["Untrusted input<br/>(browser request / queue message)"]

  subgraph trust["Trusted boundary"]
    session["1 Resolve session (Better Auth)"]
    verify["2 Verify membership and organisation status<br/>(active membership; org not suspended or closed)"]
    ctx["3 Build verified TenantContext<br/>(runWithTenantContext, AsyncLocalStorage)"]
  end

  subgraph enforce["Enforcement (defence in depth)"]
    scope["4 Tenant-scoped data access<br/>scopeFor / currentScope → where(org_id = ...)"]
    assert["5 assertOwned / assertTenant re-check on fetched rows"]
    idx["6 DB: organisation_id NOT NULL + FK + tenant-leading composite indexes"]
    rls["7 DB: Row-Level Security<br/>(ENABLE + FORCE RLS, tenant_isolation policies,<br/>blakpath_current_org_id() via app.org_id)"]
    obj["8 Object storage: per-tenant key namespace"]
    queue["9 Queue payloads: Zod-validated, org id re-verified"]
    cache["10 Cache/rate-limit keys: per-tenant prefix"]
    auditbind["11 Audit events bound to organisation_id + actor"]
  end

  input --> session --> verify --> ctx
  ctx --> scope --> assert
  scope --> idx --> rls
  ctx --> obj
  input -. via worker .-> queue --> verify
  ctx --> cache
  ctx --> auditbind
```

### 1–3. Verified TenantContext at a trusted boundary

`src/lib/tenancy/context.ts` defines `TenantContext` and carries it through the
call tree with `AsyncLocalStorage`:

- `runWithTenantContext(ctx, fn)` establishes the context at a trusted boundary
  (route handler, server action, or job runner) **after** membership has been
  confirmed against the database.
- `requireTenantContext()` returns it inside tenant-scoped code, or throws
  `TenantContextError` if none is active — so tenant-touching code cannot run
  "context-less".
- The context holds the verified `organisationId`, `userId`, `membershipId`,
  resolved `permissions`, `roles`, `sessionId`, and correlation/request ids used
  for audit attribution.

The context is only ever constructed from DB-verified values. There is no code
path that builds it from a browser-supplied tenant id.

`resolveTenantContext` also refuses a suspended or closed organisation, even
when the membership is active. Staff see a generic unavailable message and
APIs return 403. The same refusal covers public form tokens, API keys and
background jobs. A platform operator changes that status through
`POST /api/admin/organisations/{id}/status`; the change is appended to the
platform audit chain (`organisation.status_changed`), not the tenant chain.

### 4–5. Tenant-scoped data access

All tenant data goes through `src/db/tenant-db.ts` so the `organisation_id`
predicate is applied **centrally** and cannot be forgotten at a call site:

- `currentScope()` derives a `TenantScope` from the active context;
  `scopeFor(orgId)` builds one explicitly (used by jobs/tests).
- `scope.where(orgColumn, ...extra)` always AND-s
  `eq(organisation_id, scope.organisationId)` in front of caller predicates.
- `scope.insertValues(values)` spreads the tenant id into every insert so it is
  always set.
- `scope.assertOwned(row)` throws `TenantIsolationError` if a fetched row's tenant
  differs from the scope — a safety net for any query accidentally written
  without the predicate. `assertTenant(expected, actual)` is the same guard for
  hot paths and tests.

The raw `db` client (`src/db/client.ts`) is reserved for auth, platform-level
tables, migrations and infrastructure — **not** for tenant-owned data. ESLint
refuses a new file in `src/domains/**` that imports it. The files that may are
listed with a reason in `RAW_DB_CLIENT_ALLOWLIST` (`eslint.config.mjs`), and
`tests/unit/raw-db-client-lint.test.ts` fails when an entry is no longer needed.
Some of those files still query tenant-owned tables with a hand-written
`organisation_id` predicate. The rule does not check those predicates.

### 6. Database constraints & indexes

- `organisation_id` is `NOT NULL` on tenant tables and carries a foreign key to
  `organisations.id` with `ON DELETE CASCADE`, so deleting a tenant removes its
  data. Tables that also hold platform rows (such as `roles`, `feature_flags` and
  `audit_events`) allow a null. `audit_events`, `audit_integrity_checkpoints` and
  `destruction_certificates` have no foreign key: that evidence outlives the
  tenant.
- Uniqueness that must be per-tenant is expressed as a **composite** unique index
  leading with `organisation_id` (e.g. `memberships_org_user_unique`,
  `organisation_settings_org_unique`, `roles_org_slug_unique`).
- Listing/lookup indexes lead with `organisation_id`
  (e.g. `memberships_org_status_idx`,
  `representative_authorisations_org_subject_idx`,
  `audit_events_org_timestamp_idx`) so scoped queries are both correct and fast.

### 7. Row-Level Security (Postgres `ENABLE + FORCE RLS`)

Migration `0062_fk_indexes_and_tenant_rls.sql` enables and forces PostgreSQL
Row-Level Security across **every** base table in `public` carrying an
`organisation_id` column (67 tables):

- **`public.blakpath_current_org_id()`** reads the transaction-local GUC via
  `NULLIF(current_setting('app.org_id', true), '')::uuid`. When `app.org_id` is
  unset or empty, it returns `NULL` so policy evaluation fails closed.
- **Strict tenant tables (`organisation_id NOT NULL`, 63 tables)** carry the
  `tenant_isolation` policy:
  `USING (organisation_id = public.blakpath_current_org_id()) WITH CHECK (organisation_id = public.blakpath_current_org_id())`.
  Any predicate-less `SELECT` with `app.org_id` unset returns zero rows, and any
  cross-tenant `INSERT` or `UPDATE` fails with SQLSTATE `42501`.
- **Nullable-org tables (`audit_events`, `audit_integrity_checkpoints`,
  `feature_flags`, `roles`)** carry:
  `USING (organisation_id IS NULL OR organisation_id = public.blakpath_current_org_id()) WITH CHECK (organisation_id IS NULL OR organisation_id = public.blakpath_current_org_id())`,
  so platform rows (`organisation_id IS NULL`) remain readable while tenant rows
  stay strictly partitioned.
- **Go transaction binding (`backend/internal/db/context.go`)**:
  `TenantScope.Exec`, `TenantScope.Query`, `TenantScope.QueryRow`,
  `TenantScope.Begin`, `TenantScope.BeginTx`, and `TenantScope.WithTx` all
  automatically execute `SELECT set_config('app.org_id', $1, true)` inside a
  transaction. Because `is_local = true`, the GUC is strictly transaction-scoped
  (RDS-Proxy-safe) and cannot leak across pooled connections. Under a
  break-glass read-only scope, `Query` and `QueryRow` open a PostgreSQL
  `READ ONLY` transaction while `Exec`, `Begin`, `WithTx`, and read-write
  `BeginTx` fail closed with `ErrBreakGlassReadOnly`.
- **Pre-tenant routing helpers (`0064_rls_pretenant_lookup_functions.sql`)**:
  For the 6 paths where `app.org_id` cannot yet be set before resolving the
  target organisation (org switcher memberships, API key bearer auth, public
  form invitation tokens, public correspondence portal tokens, Microsoft Graph
  Outlook webhook subscriptions, and public `/verify/{code}` certificate
  lookups), migration `0064` installs minimal, strictly read-only
  `SECURITY DEFINER SET search_path = public, pg_temp` functions that return
  ONLY routing identifiers (never PII), revoked from `PUBLIC` and granted
  explicitly to `blakpath_app` (`infra/postgres/audit-roles.sql`):
  - `public.blakpath_list_user_memberships(uuid)`
  - `public.blakpath_lookup_api_key_org(text)`
  - `public.blakpath_lookup_form_invitation_org(text)`
  - `public.blakpath_lookup_correspondence_token_org(text)`
  - `public.blakpath_lookup_outlook_subscription_org(text)`
  - `public.blakpath_lookup_certificate_verify_org(text)`
    Every caller immediately switches to `db.ScopeFor(pool, orgID)` for all
    subsequent tenant reads and writes.
- **Static & live verification**:
  - `backend/internal/db/scope_guard_test.go` statically inspects every Go query
    under `backend/internal/domains/**` touching any of the 67 tenant tables and
    fails CI if a query omits `organisation_id` scoping outside the vetted
    allowlist.
  - `backend/cmd/server/cross_tenant_test.go` runs a 61-probe live HTTP
    cross-tenant isolation matrix across 23 domains against Postgres.
  - `backend/internal/db/rls_test.go` verifies `relrowsecurity = true`,
    `relforcerowsecurity = true`, and `tenant_isolation` policies on every
    `organisation_id` table, then exercises live `NOBYPASSRLS` non-superuser
    roles to prove predicate-less `SELECT` isolation, fail-closed unset
    `app.org_id`, `42501` rejection on cross-tenant `INSERT`, and automatic
    `TenantScope.Exec`, `Query`, `QueryRow`, and `WithTx` enforcement on a
    dedicated `LOGIN NOBYPASSRLS` pool.
  - `backend/cmd/server/rls_app_role_test.go` boots the full HTTP server
    (`buildRouter`) strictly against an ephemeral
    `LOGIN NOSUPERUSER NOBYPASSRLS` role (`blakpath_app_http_itest`) with
    append-only `audit_events` grants and proves both authenticated tenant
    domains and all 6 pre-tenant lookup paths (org switcher, API key v1,
    public forms, public `/verify/{code}`, Outlook webhooks, and public
    correspondence) succeed cleanly with zero cross-tenant leakage.

**Operational rollout note:** superuser / `BYPASSRLS` connections (including
the local dev `blakpath` role and the `blakpath_migrator` schema owner role)
bypass RLS by design in PostgreSQL. All application HTTP paths (authenticated
tenant endpoints + all 6 pre-tenant lookup helpers) and worker paths are now
proven under a genuine `LOGIN NOSUPERUSER NOBYPASSRLS` role; production RDS
deployment applies `infra/postgres/audit-roles.sql` and points runtime
`DATABASE_URL` at `blakpath_app` while keeping `DATABASE_MIGRATION_URL` on
`blakpath_migrator`.

### 8. Object-storage namespace

Evidence objects are keyed under a per-tenant namespace
(`{organisation_id}/...`) across the evidence and quarantine buckets. Presigned
URLs are minted only for keys inside the caller's tenant namespace, so one
tenant can never address another tenant's objects
(`docs/evidence-scanning-design.md`).

### 9. Queue payload validation

BullMQ job payloads are **untrusted input**. Every payload is validated with Zod
(`tenantJobSchema`) at enqueue and parsed again when the worker consumes it.
The worker then loads the organisation and drops the job when that row is
missing, suspended or closed, auditing the drop, before a processor opens a
tenant scope. Draft and onboarding organisations are processed so a tenant can
be set up. A forged, malformed, or stale message cannot widen access.

### 10. Cache & rate-limit key prefixing

Any Redis-backed cache, lock or rate-limit key that holds tenant-derived data is
prefixed with the organisation id, so cached values cannot bleed between tenants
and per-tenant limits stay independent.

### 11. Audit binding

Every tenant event in `audit_events` is written with its `organisation_id` and
actor, and indexed tenant-first. A null `organisation_id` denotes a
platform-level event only. This means the audit trail is itself tenant-scoped and
cannot be read across the boundary (`docs/audit-log-design.md`).

## Isolation gates and the tests that prove them

Any change that would let one of these tests fail must not merge. A gate marked
**no test** or **partly** is a known gap, not a passing gate. The integration
tests need a migrated Postgres and run only with `RUN_INTEGRATION=true`.

| #   | Gate                                         | Status |
| --- | -------------------------------------------- | ------ |
| 1   | Row insert stamps the tenant                 | Tested |
| 2   | Cross-tenant access returns nothing          | Tested |
| 3   | `assertOwned` rejects foreign rows           | Tested |
| 4   | `assertTenant` mismatch throws               | Tested |
| 5   | Missing context throws                       | Tested |
| 6   | Browser-supplied organisation id is verified | Tested |
| 7   | RLS stops a query with no predicate          | Tested |
| 8   | Object-key namespace enforced                | Tested |
| 9   | Queue payload with a bad organisation        | Tested |
| 10  | Cache keys are tenant-prefixed               | Tested |
| 11  | Audit reads are tenant-scoped                | Tested |
| 12  | Closing a tenant removes its rows            | Tested |

1. **Row insert stamps the tenant.** `scope.insertValues` sets `organisation_id`
   and overrides one supplied by the caller. The database refuses a row with no
   organisation, but not one stamped with the wrong organisation.
   _Proved by_ `tests/integration/security-boundaries.test.ts`.
2. **Cross-tenant access returns nothing.** A domain function or HTTP endpoint
   called in tenant A's context with tenant B's ids is refused or comes back
   empty, and B's rows are unchanged. _Proved by_
   `backend/cmd/server/cross_tenant_test.go` (61 live HTTP probes across 23
   domains), `backend/internal/db/scope_guard_test.go` (static SQL tenant-scope
   enforcement), `backend/internal/db/tenant_isolation_test.go`, and the
   Drizzle integration tests `tests/integration/cross-tenant-domains.test.ts`,
   `security-boundaries.test.ts`, and `tenant-scope.test.ts`.
3. **`assertOwned` rejects foreign rows.** Handing a tenant-B row to tenant A's
   scope throws `TenantIsolationError`. _Proved by_
   `tests/unit/tenant-isolation-gates.test.ts`.
4. **`assertTenant` mismatch throws.** _Proved by_
   `tests/unit/tenant-isolation-gates.test.ts`. No code calls it yet.
5. **Missing context throws.** `requireTenantContext()` with no active context
   throws `TenantContextError`. `currentScope()` starts with that call.
   _Proved by_ `tests/unit/tenancy-context.test.ts`.
6. **Browser-supplied organisation id is verified.** Naming a tenant the user is
   not an active member of is refused; the context is built only from the
   DB-verified membership. _Proved by_ `tests/unit/tenancy-resolve.test.ts` and
   `tests/unit/tenancy-selection.test.ts`.
7. **RLS stops a query with no predicate.** Migration
   `0062_fk_indexes_and_tenant_rls.sql` enables and forces RLS
   (`tenant_isolation` policy via `public.blakpath_current_org_id()`) on all 67
   `organisation_id` tables; migration `0064_rls_pretenant_lookup_functions.sql`
   provides minimal read-only `SECURITY DEFINER` routing helpers for all 6
   pre-tenant lookup paths (org switcher, API keys, public forms, public
   correspondence, Outlook webhooks, and public `/verify/{code}`); and
   `TenantScope.Exec`, `Query`, `QueryRow`, `Begin`, `BeginTx`, and `WithTx`
   all bind transaction-local `app.org_id` automatically (RDS-Proxy-safe).
   _Proved by_ `backend/internal/db/rls_test.go`,
   `backend/internal/db/tenant_isolation_test.go`
   (`TestTenantScopeTransactionLocalOrgID`), and
   `backend/cmd/server/rls_app_role_test.go`
   (`TestHTTPServerUnderNoBypassRLSRole` exercising the full HTTP router and
   all 6 pre-tenant lookup paths strictly against a `LOGIN NOSUPERUSER NOBYPASSRLS`
   role).
8. **Object-key namespace enforced.** Presigning an upload or a download, or
   moving a file out of quarantine, is refused for a key outside the caller's
   `{organisation_id}/` prefix. _Proved by_ `tests/unit/s3-presign.test.ts` and
   `tests/unit/tenant-isolation-gates.test.ts`.
9. **Queue payload with a bad organisation is rejected.** A job whose
   organisation id fails Zod validation, or names a missing, suspended or closed
   organisation, is dropped and audited. The worker has no user, so it does not
   check a membership. _Proved by_ `tests/unit/tenant-job.test.ts`,
   `tests/unit/worker-processors.test.ts` and
   `tests/integration/tenant-scope.test.ts`.
10. **Cache keys are tenant-prefixed.** `tenantKey()` in `src/lib/redis.ts` puts
    the organisation id in the key and refuses to build one without it. _Proved
    by_ `tests/unit/tenant-isolation-gates.test.ts`. Nothing stops code from
    writing a key by hand.
11. **Audit reads are tenant-scoped.** Tenant A cannot read tenant B's audit
    events, and platform-level (null-organisation) events are not shown to
    tenants. _Proved by_ `tests/integration/audit-log-viewer.test.ts`.
12. **Closing a tenant removes its rows.** Deleting an organisation cascades to
    its tenant-owned rows. _Proved by_ the last case in
    `tests/integration/cross-tenant-domains.test.ts`. The audit trail, its integrity
    checkpoints and key destruction certificates are exceptions: they have no
    foreign key to `organisations`, so they stay.
