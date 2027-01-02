# Architecture

BlakPath is a **modular monolith** built on a **Go 1.26.12** HTTP/API server
(`chi/v5`, `pgx/v5`, `asynq`; binary `blakpath-server` in `backend/cmd/server`)
serving a **Vite 6 + React 19** single-page application (`frontend/dist`) with
per-request nonce Content Security Policy (CSP), paired with a companion **Go
Asynq background worker** process (`blakpath-worker` in `backend/cmd/worker`).
One deployable web binary holds the whole domain, split into clearly bounded Go
packages (`backend/internal/domains/*`) that call each other through typed
service functions rather than over the network. This keeps operations simple
for the size of the problem while still enforcing strong internal boundaries —
every module goes through the same tenancy, authorisation, encryption, and
audit gates.

> Reminder that shapes every module below: **BlakPath never determines
> Aboriginality.** No module scores, ranks, infers or auto-decides. Modules
> capture information and record the decisions authorised humans make.

## Why a modular monolith

- The workload is I/O-bound case management, not a fan-out of independent
  high-scale services. A monolith removes distributed-systems failure modes
  (partial writes across services, cross-service auth drift) that would be a
  liability for a system holding this kind of sensitive data.
- Strong **in-process boundaries** (a permission check, database-verified
  tenant scope, and transaction-local PostgreSQL RLS binding on every path) are
  easier to guarantee and statically test than cross-network trust.
- Work that genuinely benefits from being out-of-band — slow, retried, or
  externally side-effecting jobs (malware scanning, email delivery, Outlook
  Calendar sync, bulk legacy imports, audit integrity verification, KMS key
  rewrap/backfill, retention sweeps) — runs in `blakpath-worker`.

## Domains (modules)

All production domains run on the Go + PostgreSQL 16 + Vite React 19 stack and
share the same tenancy, authorisation, field-encryption, and hash-chained audit
foundation.

| Domain                     | Responsibility                                                                                                                                                                                                                                            | Go package                                                       |
| -------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------- |
| **Tenancy & Keys**         | Organisations, settings, verified domains, onboarding readiness/activation, memberships, 11 SoD-enforced system roles, and per-tenant KMS CMK lifecycle                                                                                                   | `backend/internal/domains/tenancy`                               |
| **Identity & Auth**        | Sessions, Argon2id credentials, TOTP/backup codes, WebAuthn passkeys, step-up re-authentication, and organisation-bound Entra ID OIDC SSO (`/api/auth/*`)                                                                                                 | `backend/internal/auth`                                          |
| **Audit & Integrity**      | Append-only hash-chained tenant and platform audit trails, monthly review records, integrity checkpoints, and break-glass access governance                                                                                                               | `backend/internal/audit`, `governance`                           |
| **Applications & Imports** | CoA application intake, status lifecycle, assignments, keyset-paginated register search, reviews, human decisions/votes, family-link genealogy with cultural-safety deceased-name warnings, evidence lifecycle, and Legacy Import v2 (dry-run/idempotent) | `backend/internal/domains/applications`                          |
| **Certificates**           | Human-recorded determination certificate generation, cryptographic signing, verifiable public lookup (`/verify/[code]`), and legacy provenance records                                                                                                    | `backend/internal/domains/certificates`                          |
| **Correspondence**         | Organisation-authored letter/email templates, case log, in-app notifications, dashboard summaries, and explicit human Send (outcome letters require a finalised decision; finalising never auto-sends)                                                    | `backend/internal/domains/correspondence`                        |
| **Meetings & Calendar**    | Committee sittings, ordered agendas (single and bulk), confidential packs, conflict declarations, attendance/quorum/minutes, recurring calendar events (`RRULE`/`EXDATE`), attendees, 7-day reminders, and `.ics` import/export                           | `backend/internal/domains/meetings`                              |
| **Outlook Calendar Sync**  | Bilateral 2-way Microsoft Outlook Calendar sync (Microsoft Graph delta queries, outbound push, signed webhook receiver, KMS-sealed OAuth tokens, confidentiality redaction)                                                                               | `backend/internal/domains/outlook`                               |
| **Forms**                  | Organisation-authored intake and supporting forms with public invitation tokens and sealed submissions                                                                                                                                                    | `backend/internal/domains/forms`                                 |
| **Governance & Records**   | Teams, clients, task board, consent ledger (immutable DB trigger), consent-backed time-boxed representative authorisations, privacy rights requests, reporting/CSV exports, feature flags, legal holds, and dual-approved disposal                        | `backend/internal/domains/governance`                            |
| **Integrations**           | Organisation SSO provider bindings (`/api/sso/providers`), SCIM provisioning, API keys, signed webhooks with SSRF guards, public v1 API, MCP endpoint, and liveness/readiness probes                                                                      | `backend/internal/domains/integrations`                          |
| **Page Data & SPA Shell**  | Aggregated authenticated and public read models (`/api/page-data/*`) and per-request nonce-injected Vite React 19 SPA shell                                                                                                                               | `backend/internal/domains/pagedata`, `backend/cmd/server/spa.go` |

Every tenant-owned table carries a non-null `organisation_id`, enforces
PostgreSQL Row-Level Security, and is reached through `db.TenantScope` — new
domains inherit isolation rather than reinventing it.

## System context

```mermaid
flowchart TB
  applicant["Applicant / representative<br/>(public web)"]
  staff["Authorised organisation staff<br/>(caseworkers, reviewers, admins)"]
  operator["BlakPath platform operator<br/>(support; no standing tenant access)"]

  subgraph blakpath["BlakPath platform (ap-southeast-2)"]
    web["blakpath-server (Go 1.26.12)<br/>chi API + nonce-CSP Vite 6 / React 19 SPA"]
    worker["blakpath-worker (Go 1.26.12)<br/>Asynq queues + periodic scheduler"]
  end

  pg[("PostgreSQL 16<br/>67 FORCE RLS tables + 16 composite FKs")]
  redis[("Redis<br/>Asynq queues + rate limits + heartbeat")]
  s3[("Amazon S3 (SSE-KMS)<br/>quarantine, evidence, audit anchors")]
  kms["AWS KMS<br/>per-tenant CMK envelope encryption"]
  clamav["ClamAV<br/>quarantine-first malware scanning"]
  smtp["Email<br/>AWS SES API (Mailpit locally)"]
  graph["Microsoft Graph / Entra ID<br/>OIDC SSO + 2-way Outlook sync"]
  obs["Observability<br/>OTLP/HTTP JSON traces + CloudWatch EMF + /api/metrics"]

  applicant --> web
  staff --> web
  operator -. "audited break-glass only" .-> web

  web --> pg
  web --> redis
  web --> s3
  web --> kms
  web --> smtp
  web --> graph
  web --> obs

  worker --> pg
  worker --> redis
  worker --> s3
  worker --> kms
  worker --> clamav
  worker --> smtp
  worker --> graph
  worker --> obs
```

Platform operators do **not** get standing access to tenant data. Any
cross-tenant support access is obtained only through the audited, time-boxed,
read-only break-glass flow (`break_glass_requests` in
`backend/internal/domains/governance/break_glass.go`).

## Containers

```mermaid
flowchart LR
  subgraph app["blakpath-server (backend/cmd/server)"]
    routes["chi HTTP router &<br/>per-request nonce SPA"]
    mw["Security middleware<br/>(CSP, origin/CSRF, rate limit, OTel)"]
    tctx["Tenant context boundary<br/>(RequireTenant middleware)"]
    authz["Authorisation<br/>(permission & SoD checks)"]
    domain["Domain packages<br/>(backend/internal/domains/*)"]
    crypto["Tenant field crypto<br/>(backend/internal/tenantcrypto)"]
    tdb["Auto-RLS DB access<br/>(db.TenantScope)"]
    audit["Hash-chained audit writer<br/>(backend/internal/audit)"]
  end

  subgraph wproc["blakpath-worker (backend/cmd/worker)"]
    queues["Asynq consumers<br/>(15 queues, IDs-only payloads)"]
    jobs["Processors: malware-scan, email, import,<br/>outlook-sync, audit-verify, retention, keys"]
  end

  db[("PostgreSQL 16<br/>pgx/v5 + FORCE RLS")]

  routes --> mw --> tctx --> authz --> domain
  domain --> crypto
  domain --> tdb --> db
  domain --> audit --> db
  domain -->|enqueue| queues
  queues --> jobs
  jobs --> crypto
  jobs --> tdb
  jobs --> audit
```

Key rule: **domain logic never lives in React components or HTTP transport
wrappers.** React views in `frontend/src/` render state fetched from
`/api/page-data/*` and submit mutations to `/api/*`; Go handlers establish
verified tenant context and delegate to typed domain service functions that own
business rules, KMS sealing, tenant-scoped queries, and immutable audit writes.

## Request lifecycle

A typical authenticated, tenant-scoped mutation:

```mermaid
sequenceDiagram
  participant U as User (browser)
  participant R as chi Router & Middleware
  participant A as Go Auth (session cookie)
  participant M as RequireTenant (DB membership)
  participant P as Permission & SoD check
  participant S as Domain service
  participant K as TenantCrypto (KMS CMK)
  participant D as db.TenantScope (pgx/v5)
  participant L as Audit writer

  U->>R: Request (Origin + session cookie + JSON body)
  R->>A: Validate session token & idle/step-up rules
  A-->>R: userId, sessionId, activeOrgId
  R->>M: Verify active membership & org status in Postgres
  M-->>R: TenantContext attached to request context.Context
  R->>P: RequirePermission("application:update")
  alt permission missing or SoD conflict
    P-->>L: audit(result = denied)
    P-->>U: 403 Forbidden (no data leaked)
  else permitted
    P->>S: Invoke domain service
    S->>K: Seal/open sensitive fields with tenant DEK
    S->>D: Begin/Query/Exec (sets local app.org_id for FORCE RLS)
    D-->>S: Rows constrained by organisation_id & RLS policy
    S->>L: Append hash-chained audit_events row
    S-->>U: JSON response
  end
```

Notes:

- The **organisation id is never taken from request input.** It is derived from
  the authenticated session and **verified against the active membership and
  organisation status in PostgreSQL** before `TenantContext` is attached to
  `r.Context()`. See `backend/internal/middleware/auth.go` and
  `docs/tenant-isolation.md`.
- Both **denied** and **failed** attempts are audited, not just successes.

## Data isolation, encryption, and malware scanning

- **PostgreSQL 16 Row-Level Security**: migration
  `0062_fk_indexes_and_tenant_rls.sql` enables `ENABLE + FORCE ROW LEVEL
SECURITY` across all **67** tenant tables carrying `organisation_id` (63
  strict `NOT NULL` tables plus 4 nullable-org tables holding shared platform
  rows). `db.TenantScope` (`backend/internal/db/context.go`) automatically runs
  `SELECT set_config('app.org_id', $1, true)` inside every scoped transaction
  (RDS-Proxy-safe transaction-local GUC), and `scope_guard_test.go` statically
  enforces scoped DB usage across Go packages. Under a break-glass read-only
  scope, write methods fail closed with `ErrBreakGlassReadOnly` and reads run
  in PostgreSQL `READ ONLY` transactions.
- **Same-tenant composite foreign keys**: migration
  `0063_same_tenant_composite_fks.sql` enforces **16** composite foreign keys
  pairing `(organisation_id, <entity_id>)` across core case, meeting, decision,
  and certificate tables so cross-tenant references are impossible even at the
  relational constraint layer.
- **Per-tenant KMS CMK field encryption**: `backend/internal/tenantcrypto`
  seals sensitive applicant, family-link, correspondence, form, and OAuth
  columns with per-tenant AWS KMS Customer Managed Keys using envelope
  encryption (`DEK` cached in memory with key-health monitoring, resumable
  backfill, and CMK re-wrap jobs). When a tenant key is disabled or revoked,
  protected endpoints fail closed with `423 TENANT_KEY_UNAVAILABLE`.
- **S3 SSE-KMS & ClamAV quarantine-first pipeline**: uploads land in the
  quarantine S3 bucket (`backend/internal/storage/s3.go`) with SSE-KMS
  encryption, are scanned out-of-band by ClamAV
  (`backend/internal/storage/clamav.go`), and are promoted to the clean
  evidence bucket only on a clean scan (`docs/evidence-scanning-design.md`).
  Unscanned or infected objects can never be downloaded.

## Background worker (`blakpath-worker`)

The Go worker (`backend/cmd/worker`, `backend/internal/worker`) consumes **15**
Asynq queues on Redis (`14` operational queues plus `malware-scan-dlq`) and
runs a periodic scheduler plus Redis/file heartbeat health checks. Queue
payloads strictly obey the **IDs-only invariant** (`organisationId`,
`correlationId`, and entity IDs — never applicant PII or document bodies) and
are re-validated before execution:

- **Evidence scanning (`malware-scan`, `malware-scan-dlq`)** — scan quarantined
  uploads via ClamAV, promote clean files or reject infected ones, and sweep
  stalled uploads (`docs/evidence-scanning-design.md`).
- **Email & notifications (`auth-email`, `email`, `notification`, `reminder`)**
  — deliver password resets, sealed correspondence letters, invitations, in-app
  notification digests, and calendar/delivery reminder sweeps via the AWS SES
  API (Mailpit SMTP locally; `docs/adr/0090-production-email-sender.md`).
- **Bilateral 2-way Outlook Calendar sync (`outlook-sync`)** — periodic delta
  pulls, webhook-triggered syncs, and outbound event/meeting pushes via
  Microsoft Graph v1.0 (`backend/internal/domains/outlook`,
  `docs/outlook-calendar-sync.md`). Confidential packs and applicant-sensitive
  case details are never pushed to Outlook.
- **Legacy Import v2 (`import`)** — idempotent background processing of
  historical application and legacy-certificate CSV/JSON imports with dry-run
  validation and provenance tracking (`backend/internal/domains/applications/imports.go`).
- **Audit integrity verification (`audit-verify`)** — stream and verify tenant
  and platform hash chains against signed S3 external anchors, checkpointing or
  raising SEV1 alerts on divergence (`docs/audit-log-design.md`).
- **Retention, exports, webhooks & KMS lifecycle (`retention`, `export`,
  `webhook`, `encryption-backfill`, `key-health`, `key-rewrap`)** — enforce
  legal holds and dual-approved disposal (`docs/records-disposal.md`), generate
  audited CSV exports, deliver signed SSRF-guarded webhooks, monitor tenant KMS
  key health, and execute resumable encryption backfill/rewrap jobs.

Jobs run under the **same isolation guarantees as web requests**: every
tenant-scoped processor verifies organisation status, establishes a
`db.TenantScope` (binding `app.org_id` for `FORCE RLS`), and writes immutable
audit events.

## Observability

Implemented in `backend/internal/observability/` with zero external telemetry
SDK dependencies and strict zero-PII guarantees:

- **OTLP/HTTP JSON distributed tracing (`otel.go`)** — W3C `traceparent`
  propagation across `blakpath-server` and `blakpath-worker`, batched async
  OTLP/HTTP JSON span export, and automatic scrubbing of sensitive attributes.
- **CloudWatch EMF structured metrics (`metrics.go`)** — structured JSON logs
  formatted for AWS CloudWatch Embedded Metric Format (EMF) and metric filters
  (`ap-southeast-2`), recording HTTP RED metrics, worker job outcomes/latency,
  and operational alert signals without PII.
- **Prometheus scrape endpoint (`/api/metrics`)** — exposes in-process HTTP and
  worker metrics with `Cache-Control: no-store`, restricted to internal
  scrape traffic (refused for external/edge-proxied requests).
