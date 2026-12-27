# Tenant isolation

BlakPath is multi-tenant: many authorised organisations share one deployment,
and **their data must never leak across the tenant boundary.** This is the
single most important security property in the system after "the software never
determines Aboriginality".

The model is **defence in depth**: no one control is trusted on its own. Today
every guard on a database query lives in the application. PostgreSQL does not
filter rows by tenant: Row-Level Security is planned under #72 and is **not in
place** (section 7).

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
    rls["7 DB: Row-Level Security<br/>(planned, #72: not in place)"]
    obj["8 Object storage: per-tenant key namespace"]
    queue["9 Queue payloads: Zod-validated, org id re-verified"]
    cache["10 Cache/rate-limit keys: per-tenant prefix"]
    auditbind["11 Audit events bound to organisation_id + actor"]
  end

  input --> session --> verify --> ctx
  ctx --> scope --> assert
  scope --> idx
  idx -. planned .-> rls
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

### 7. Row-Level Security (planned, not in place)

There are **no** RLS policies in the database. No migration creates one, no table
has row security enabled, and nothing sets a tenant session variable. A query
that omits the `organisation_id` predicate returns every tenant's rows.

RLS is planned under #72 as a second wall behind the application predicate.
Until it ships, sections 4 to 6 are the only protection for a database read or
write, and a missing predicate must be treated as a leak.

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

| #   | Gate                                         | Status     |
| --- | -------------------------------------------- | ---------- |
| 1   | Row insert stamps the tenant                 | Tested     |
| 2   | Cross-tenant access returns nothing          | Tested     |
| 3   | `assertOwned` rejects foreign rows           | Tested     |
| 4   | `assertTenant` mismatch throws               | Tested     |
| 5   | Missing context throws                       | Tested     |
| 6   | Browser-supplied organisation id is verified | Tested     |
| 7   | RLS stops a query with no predicate          | **No RLS** |
| 8   | Object-key namespace enforced                | Tested     |
| 9   | Queue payload with a bad organisation        | Tested     |
| 10  | Cache keys are tenant-prefixed               | Tested     |
| 11  | Audit reads are tenant-scoped                | Tested     |
| 12  | Closing a tenant removes its rows            | Tested     |

1. **Row insert stamps the tenant.** `scope.insertValues` sets `organisation_id`
   and overrides one supplied by the caller. The database refuses a row with no
   organisation, but not one stamped with the wrong organisation.
   _Proved by_ `tests/integration/security-boundaries.test.ts`.
2. **Cross-tenant access returns nothing.** A domain function called in tenant
   A's context with tenant B's ids is refused or comes back empty, and B's rows
   are unchanged. _Proved by_ `tests/integration/cross-tenant-domains.test.ts`,
   which also lists what it does not cover and why, and by
   `security-boundaries.test.ts` and `tenant-scope.test.ts` beside it.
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
7. **RLS stops a query with no predicate.** **Not in place.** There is no RLS to
   test (section 7). Planned under #72.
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
