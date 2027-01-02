# BlakPath

> **Public code. Open for audit.** This repository is public under
> [`jusso-dev`](https://github.com/jusso-dev) so any community member, council,
> auditor or researcher can read, review and verify exactly what the software
> does. No hidden logic. No hidden determination. The source is licensed under
> the GNU Affero General Public License, version 3 only
> ([`LICENSE`](LICENSE)). See
> [`docs/threat-model.md`](docs/threat-model.md),
> [`docs/privacy-architecture.md`](docs/privacy-architecture.md) and
> [`docs/audit-log-design.md`](docs/audit-log-design.md) to verify.

BlakPath is a trusted, community-controlled platform for **Confirmation of
Aboriginality (CoA)**. It serves **authorised Aboriginal and Torres Strait
Islander organisations** today, and is built to be reused by **any local
council or community organisation** that needs a trauma-aware, accessible,
auditable CoA workspace.

It gives authorised staff a trauma-aware, accessible, auditable workspace to
receive applications, hold sensitive supporting evidence, manage genealogy and
correspondence, and record the decisions their organisation makes — all under
strict tenant isolation and Australian data residency.

## Interface preview

All README images are in the gallery below, which is collapsed by default so
the README stays easy to scan. The gallery is exhaustive: it contains every
image currently stored in `docs/screenshots`, captured directly from the Go
HTTP/SPA server and Vite React 19 interface.

<details>
<summary>Open all 11 screenshots, including the analytics dashboard, meetings, rights requests, and legacy imports</summary>

### Screenshot index

1. Public landing page
2. Staff sign-in page
3. Organisation picker
4. Staff dashboard
5. Applications register
6. Work board
7. Forms
8. Committee meetings
9. Individual rights requests
10. Legacy imports
11. Account security

### Public entry

![BlakPath landing page](docs/screenshots/landing-page.png)

### Staff workflow

![BlakPath sign in page](docs/screenshots/sign-in.png)

![BlakPath organisation picker](docs/screenshots/organisation-picker.png)

![BlakPath dashboard](docs/screenshots/dashboard.png)

![BlakPath applications register](docs/screenshots/applications.png)

![BlakPath work board](docs/screenshots/work-board.png)

![BlakPath forms](docs/screenshots/forms.png)

![BlakPath committee meetings](docs/screenshots/meetings.png)

![BlakPath individual rights requests](docs/screenshots/rights-requests.png)

![BlakPath legacy imports](docs/screenshots/imports.png)

![BlakPath account security](docs/screenshots/account-security.png)

</details>

## A straightforward staff workspace

The staff workspace is designed for people who should not need to understand
the platform's underlying systems to use it.

- The top navigation takes staff directly to the dashboard, applications, work
  board, meetings, forms and account settings.
- Organisation tools (reports, imports, consents, rights requests,
  representatives, API keys, webhooks, single sign-on and retention) appear
  only when the person's role includes that task.
- The dashboard starts with clear counts and visual workload charts, then
  highlights items that need attention.
- The work board has an **Add task** action and accepts drops into every column,
  including an empty one.
- Empty pages explain what the page is for and offer the next useful action,
  such as creating the first form.
- Calendar files use plain-language actions (**Add calendar file** and
  **Download calendar file**), alongside optional **two-way Microsoft Outlook
  calendar sync** with per-tenant KMS token encryption and strict exclusion of
  confidential committee minutes and packs.

## The one rule everything else serves

> **BlakPath never determines Aboriginality.**
>
> The software does not score, rank, predict, infer, auto-approve or
> auto-reject. There is no algorithm that judges a person's identity. That
> authority rests **entirely with authorised humans inside the relevant
> Aboriginal or Torres Strait Islander organisation.** BlakPath's job is to be a
> respectful, secure, well-audited tool that supports those people — never to
> replace their judgement.

Everything in this codebase — the schema, the tenancy layer, the audit trail,
the AI boundaries — exists to keep that promise. If a proposed feature could be
read as the software making an identity determination, it does not ship.

## Core principles

- **No automated determination.** See above. AI features are **off by default**
  and may never decide, score, rank or infer identity (`AI_FEATURES_ENABLED`
  defaults to `false`; see `docs/privacy-architecture.md`).
- **Strict tenant isolation.** Every tenant-owned row carries an
  `organisation_id`. The tenant id is **never** trusted from the browser — it is
  derived and DB-verified in the tenancy layer, reinforced by PostgreSQL
  `FORCE ROW LEVEL SECURITY` across all 67 tenant tables (verified across Go
  server and worker paths under a `NOBYPASSRLS` application role) and 16
  same-tenant composite foreign keys (`docs/tenant-isolation.md`).
- **Permission-checked, audit-logged.** Every sensitive action is authorised
  against a permission key and written to an append-only, hash-chained audit
  trail (`docs/authorization-matrix.md`, `docs/audit-log-design.md`).
- **Trauma-aware, respectful, accessible.** Plain respectful Australian English;
  WCAG 2.2 AA.
- **Australian data sovereignty.** Data is hosted in `ap-southeast-2`
  (`docs/privacy-architecture.md`).
- **Fail secure.** Uploaded evidence is quarantined and malware-scanned before
  it can be served; if the scanner is unavailable, the file stays quarantined
  (`docs/evidence-scanning-design.md`, `docs/threat-model.md`).

## Tech stack

- **Backend API, SPA Server & Worker:** **Go 1.26** (`chi/v5`, `pgx/v5` with
  RDS-Proxy-safe `SimpleProtocol`, `hibiken/asynq` over Redis, `go-webauthn`,
  `aws-sdk-go-v2`, `gopdf`, `slog` JSON logging, stdlib OTLP/HTTP JSON tracing,
  and CloudWatch EMF metrics)
- **Frontend SPA:** **Vite 6** + **React 19** + **React Router v7** +
  **TypeScript** (strict) + **Tailwind CSS v4** (`@tailwindcss/vite`) + Radix UI
  - Zod v4 (`jitless: true` for strict nonce CSP)
- **Database & Migrations:** **PostgreSQL 16** (74-table schema managed via
  Drizzle SQL migrations in `src/db/migrations/` and seeds in `src/db/seeds/`,
  with `FORCE RLS` across 67 tenant tables, 16 same-tenant composite foreign
  keys, and audited retention/tenant offboarding purge)
- **Authentication & Crypto:** Argon2id PHC password hashing, WebAuthn passkeys,
  TOTP & recovery codes, step-up re-authentication, per-org Entra ID OIDC SSO,
  SCIM 2.0, AES-256-GCM per-tenant KMS envelope encryption (`blakpath-aad-v2`),
  and offline-verifiable signed CoA certificates
- **Storage & Scanning:** S3-compatible object storage (MinIO/Silo locally, AWS
  S3 `ap-southeast-2` in production) + **ClamAV** (`zINSTREAM` malware scanning)
- **Delivery & Testing:** OIDC-to-AWS continuous delivery with build provenance
  attestation and digest-pinned Kubernetes overlays (`.github/workflows/deploy.yml`),
  Go `go test -race`, Vitest (frontend & repo invariant suites), and Playwright
  E2E + WCAG 2.2 AA axe checks across all 11 system roles

## Quickstart

Prerequisites: **Go 1.26** (`backend/go.mod`), **Node 24.24.0** (`.nvmrc`),
**pnpm 9** (`9.12.0`), Docker + Docker Compose. Full detail in
[`docs/local-development.md`](docs/local-development.md).

```bash
# 1. Install Node dependencies (root tooling/migrations + Vite SPA)
pnpm install
pnpm --dir frontend install

# 2. Create your local environment file
cp .env.example .env
#    Generate secrets:
#      openssl rand -base64 48   # BETTER_AUTH_SECRET
#    Dev envelope encryption uses the local provider. No master key required.

# 3. Start local infrastructure (Postgres, Redis, MinIO, ClamAV, Mailpit)
docker compose up -d postgres redis minio minio-init mailpit clamav

# 4. Apply database migrations & seed baseline data
#    Developer accounts need ALLOW_DEV_SEED=1 and a loopback DATABASE_URL.
pnpm db:migrate
pnpm db:seed

# 5. Build the Vite SPA and Go server / worker binaries
pnpm --dir frontend build
(cd backend && go build -o bin/blakpath-server ./cmd/server && go build -o bin/blakpath-worker ./cmd/worker)

# 6. Run the Go server (serves API + SPA) and Go background worker
./backend/bin/blakpath-server
./backend/bin/blakpath-worker
```

The app runs at <http://localhost:3000>. For hot-reload frontend development,
run `pnpm --dir frontend dev` alongside `./backend/bin/blakpath-server`.

## Common commands

| Command                                                        | Purpose                                                    |
| -------------------------------------------------------------- | ---------------------------------------------------------- |
| `(cd backend && go test -race -count=1 ./...)`                 | Run all Go backend and worker tests with the race detector |
| `(cd backend && go vet ./...)`                                 | Static analysis across Go packages                         |
| `(cd backend && go build -o bin/blakpath-server ./cmd/server)` | Build the Go HTTP/SPA server binary                        |
| `(cd backend && go build -o bin/blakpath-worker ./cmd/worker)` | Build the Go Asynq background worker binary                |
| `pnpm --dir frontend dev`                                      | Run the Vite React 19 dev server                           |
| `pnpm --dir frontend build`                                    | Typecheck and build the production SPA (`frontend/dist/`)  |
| `pnpm --dir frontend test`                                     | Run frontend Vitest unit tests                             |
| `PLAYWRIGHT_SERVER=go pnpm test:e2e`                           | Run end-to-end + WCAG 2.2 AA tests against the Go server   |
| `pnpm typecheck`                                               | Root TypeScript checks (`tsc --noEmit`)                    |
| `pnpm lint`                                                    | ESLint; any warning fails                                  |
| `pnpm test`                                                    | Root unit + integration tests (Vitest)                     |
| `pnpm release:check`                                           | Validate production configuration and roles                |
| `pnpm screenshot`                                              | Refresh the README screenshot gallery from the Go server   |
| `pnpm db:generate`                                             | Generate a SQL migration from schema changes               |
| `pnpm db:migrate`                                              | Apply database migrations                                  |
| `pnpm db:drift`                                                | Verify migration journal matches the Drizzle schema        |
| `pnpm db:seed`                                                 | Seed permission catalogue, system roles, and dev fixtures  |
| `pnpm org:provision`                                           | Provision an organisation (operator command)               |

Accessibility acceptance coverage and the required assisted-review record are
documented in [`docs/accessibility-acceptance.md`](docs/accessibility-acceptance.md).

## Repository layout

```text
BlakPath/
├── .github/                      CI, Security (Trivy/SBOM/Gitleaks), and Deploy workflows
├── backend/                      Go 1.26 HTTP/SPA server & Asynq background worker
│   ├── cmd/
│   │   ├── server/               HTTP API + nonce-injected Vite SPA server
│   │   └── worker/               Asynq worker, scheduler, and Redis heartbeat liveness
│   └── internal/
│       ├── audit/                Advisory-locked SHA-256 hash-chained audit log & verifier
│       ├── auth/                 Sessions, Argon2id, passkeys, TOTP, step-up, Entra SSO
│       ├── config/               Centralised environment validation
│       ├── crypto/               AES-256-GCM envelope v1/v2, KMS, blind indexes, CoA signing
│       ├── db/                   pgx pool (SimpleProtocol), auto-RLS TenantScope, break-glass guard
│       ├── domains/              applications, certificates, correspondence, forms,
│       │                         governance, integrations, meetings, outlook, pagedata, tenancy
│       ├── email/                SMTP/SES sender + SNS bounce/complaint verifier
│       ├── ics/                  Calendar ICS import/export
│       ├── middleware/           CSP nonces, Origin/CSRF/JSON guard, Redis rate limiting
│       ├── observability/        Stdlib Go OTLP/HTTP JSON tracing, CloudWatch EMF metrics, /api/metrics
│       ├── pdf/                  Certificates, letters, and APP 12 subject bundles
│       ├── permissions/          50 permissions, 11 system roles, separation of duties
│       ├── storage/              S3/MinIO client + ClamAV zINSTREAM scanner
│       ├── tenantcrypto/         Per-tenant field encryption service
│       └── worker/               15 Asynq queues, active-org/key gates, scheduler, heartbeat
├── frontend/                     Vite 6 + React 19 + React Router v7 + Tailwind v4 SPA
│   ├── src/
│   │   ├── components/           UI primitives and domain workspaces
│   │   ├── layouts/              Public, auth, portal, staff, and operator shells
│   │   ├── lib/                  authClient, page-data hooks, formatting, shims
│   │   └── pages/                56 routes across public, portal, staff, and operator areas
│   └── tests/                    Frontend Vitest suite
├── certs/                        RDS CA bundle for verify-full Postgres TLS
├── docker/                       Local service config (MinIO init, OpenTelemetry)
├── docs/                         Architecture, security, compliance, and operations docs
├── infra/                        AWS and Kubernetes manifests (humans apply these)
├── scripts/                      Operational, migration, screenshot, and verification scripts
├── src/db/                       PostgreSQL Drizzle schema, SQL migrations, and seeds
├── tests/                        Repo unit, integration, and Playwright E2E suites
├── Dockerfile                    Multi-stage production build (Go runner + Go worker)
├── LICENSE                       Source licence, AGPL-3.0-only
├── SECURITY.md                   Private vulnerability reporting
└── README.md                     This file
```

## Documentation

| Document                                                                     | Contents                                                                                     |
| ---------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------- |
| [`docs/architecture.md`](docs/architecture.md)                               | Go modular monolith, Vite SPA, domains, system diagrams, request lifecycle, worker role      |
| [`docs/tenant-isolation.md`](docs/tenant-isolation.md)                       | The isolation model end-to-end and the isolation tests that must pass                        |
| [`docs/authentication.md`](docs/authentication.md)                           | Sessions, MFA/passkeys/TOTP, step-up, Entra ID SSO, per-org SCIM                             |
| [`docs/rate-limits.md`](docs/rate-limits.md)                                 | Shared request limits for auth, public pages, and bearer endpoints                           |
| [`docs/authorization-matrix.md`](docs/authorization-matrix.md)               | Roles × permission keys, separation of duties, contextual policies                           |
| [`docs/audit-log-design.md`](docs/audit-log-design.md)                       | Event schema, SHA-256 hash chaining, checkpoints, redaction, viewer                          |
| [`docs/audit-monthly-review.md`](docs/audit-monthly-review.md)               | Monthly tenant audit-log review checklist                                                    |
| [`docs/threat-model.md`](docs/threat-model.md)                               | Assets, trust boundaries, STRIDE analysis, mitigations, fail-secure                          |
| [`docs/privacy-architecture.md`](docs/privacy-architecture.md)               | Data minimisation, sovereignty, envelope encryption, AI boundaries                           |
| [`docs/privacy-impact-assessment.md`](docs/privacy-impact-assessment.md)     | Privacy Impact Assessment (APP 1–13 / OAIC) & Indigenous Data Sovereignty governance charter |
| [`docs/incident-response.md`](docs/incident-response.md)                     | Incident response, Commonwealth NDB & state MNDB assessment, community notification protocol |
| [`docs/privileged-access-policy.md`](docs/privileged-access-policy.md)       | Zero standing access, JIT AWS/EKS/RDS elevation, break-glass & quarterly access-review SOP   |
| [`docs/privacy-roles-and-training.md`](docs/privacy-roles-and-training.md)   | Named privacy/security roles, onboarding contacts, and privacy & cultural-safety training    |
| [`docs/security-assurance-roadmap.md`](docs/security-assurance-roadmap.md)   | Independent pentest scope, ASD Essential Eight self-assessment, and ISO/SOC 2/IRAP roadmap   |
| [`docs/subprocessors.md`](docs/subprocessors.md)                             | Public sub-processor register and Australian data residency commitments                      |
| [`docs/offboarding.md`](docs/offboarding.md)                                 | Audited tenant offboarding purge, erasure, and locked backup expiry windows                  |
| [`docs/customer-held-keys.md`](docs/customer-held-keys.md)                   | Client trust pack: key custody modes, revocation, crypto-shredding, auditor checks           |
| [`docs/adr/0001-customer-held-keys.md`](docs/adr/0001-customer-held-keys.md) | ADR: key custody modes, trust boundaries, escrow; what is implemented and what is deferred   |
| [`docs/production-readiness-status.md`](docs/production-readiness-status.md) | Production-readiness scorecard mapping shipped milestones and open issues (`#18`–`#124`)     |
| [`docs/product-backlog-triage.md`](docs/product-backlog-triage.md)           | Issue `#115` UX and product backlog triage against the Go + Vite stack                       |
| [`docs/production-readiness.md`](docs/production-readiness.md)               | Production release gate, monitoring, backups and restore drills                              |
| [`docs/operations-runbook.md`](docs/operations-runbook.md)                   | Alert signals and incident response actions                                                  |
| [`docs/key-escrow-runbook.md`](docs/key-escrow-runbook.md)                   | Optional key escrow: offline ceremony CLI, escrow vault, dual-control release, drills        |
| [`docs/evidence-scanning-design.md`](docs/evidence-scanning-design.md)       | Secure upload → quarantine → ClamAV → promote/serve lifecycle                                |
| [`docs/local-development.md`](docs/local-development.md)                     | Setup, services, Go/Vite commands, testing, troubleshooting                                  |
| [`docs/council-trust-model.md`](docs/council-trust-model.md)                 | Councils as tenants, clients, teams/groups, identity boundary, onboarding                    |
| [`docs/calendar-vision.md`](docs/calendar-vision.md)                         | Calendar views, recurrence, attendees, reminders, ICS import/export                          |
| [`docs/outlook-calendar-sync.md`](docs/outlook-calendar-sync.md)             | Bilateral 2-way Microsoft Outlook Calendar sync (OAuth/PKCE, delta pull, webhook, privacy)   |
| [`docs/e2e-journeys.md`](docs/e2e-journeys.md)                               | Full user-journey e2e matrix across auth, CoA, teams, calendar                               |
| [`docs/eks-runbook.md`](docs/eks-runbook.md)                                 | EKS deploy, secret sync, origin edge, restore drill, alarms                                  |
| [`docs/adr/0001-dedicated-cluster.md`](docs/adr/0001-dedicated-cluster.md)   | Dedicated EKS cluster for BlakPath; shared-cluster rules until cutover                       |
| [`docs/council-onboarding.md`](docs/council-onboarding.md)                   | New council tenant: teams, identity/SSO, go-live gate, legacy import                         |
| [`docs/branch-protection.md`](docs/branch-protection.md)                     | `main` ruleset, merge queue, required checks and code owners                                 |
| [`SECURITY.md`](SECURITY.md)                                                 | Private vulnerability reporting, response targets and safe harbour                           |
| [`CONTRIBUTING.md`](CONTRIBUTING.md)                                         | Contribution rules, including the ban on software determining identity                       |

## Licence & governance — open code, community authority

BlakPath source code is licensed under the GNU Affero General Public License,
version 3 only ([`LICENSE`](LICENSE), SPDX `AGPL-3.0-only`). That licence is the
legal grant behind "public code, open for audit": you may run, study, modify and
share the program, including when a modified version is offered as a network
service, and corresponding source stays available to its users.

Version 3 only. Later versions of the GNU licence do not apply unless the
copyright holder adds that permission. This README is not legal advice; the
`LICENSE` text controls.

The licence covers source code in this repository. It does not cover, and
does not give anyone the right to collect, publish or reuse:

- Confirmation of Aboriginality records, or any other personal information
- genealogy, evidence, correspondence or audit contents
- cultural knowledge, or a community's authority over its own decisions

Data governance and cultural authority stay with the relevant Aboriginal and
Torres Strait Islander organisations, councils and communities. The software
is a custodial tool, not a decision-maker. It must not score, rank, predict,
infer, auto-approve or auto-reject Aboriginality. See
[`CONTRIBUTING.md`](CONTRIBUTING.md).

- **Use by any local council:** any council or authorised community
  organisation can deploy its own isolated tenant, configure its own roles,
  teams and groups, and administer CoA without sharing data with other
  tenants. Tenant isolation is enforced per `organisation_id`
  (`docs/tenant-isolation.md`).
- **Audit it:** all sensitive actions are permission-checked and written to an
  append-only, hash-chained audit trail (`docs/audit-log-design.md`).
  Report product issues via GitHub Issues. Report security vulnerabilities
  privately, as described in [`SECURITY.md`](SECURITY.md).
