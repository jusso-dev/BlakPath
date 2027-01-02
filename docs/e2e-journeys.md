# E2E user journeys

Playwright, Chromium, one worker (`workers: 1`). `pnpm test:e2e` runs the
**19-spec** suite in `tests/e2e` against the compiled **Go 1.26.12 HTTP
server** (`./backend/bin/blakpath-server`, default `PLAYWRIGHT_SERVER=go`)
serving the built **Vite 6 + React 19 SPA** (`frontend/dist`) on
`http://localhost:3000`. Legacy `PLAYWRIGHT_SERVER=dev` and
`PLAYWRIGHT_SERVER=production` modes remain available as fallbacks.

Additional suites:

- `pnpm test:e2e:smoke` runs `tests/e2e-smoke/production-smoke.spec.ts` through
  `playwright.smoke.config.ts` against an already running production image (set
  `PLAYWRIGHT_BASE_URL`). The production image runs the release gate at boot
  and refuses to start without real KMS, SES, and managed S3, so point it at
  staging.
- `pnpm test:live` runs `scripts/verify-live-stack.sh` against an isolated
  Docker Compose stack (**PostgreSQL, Redis, MinIO, ClamAV, Mailpit**) plus
  the compiled `blakpath-server` and `blakpath-worker` binaries, executing
  `tests/live/full-stack.spec.ts` (and `tests/live/restored-stack.spec.ts`
  during backup-restore drills).
- `tests/live/eks-pilot.spec.ts` (`tests/live/eks.config.ts`) runs a live smoke
  journey against a deployed EKS environment.

## Optional environment variables

Some specs and steps require extra environment variables or infrastructure and
skip cleanly when absent:

| Spec / suite                                 | Required environment variables / stack                                                                                                          | Behaviour when omitted                |
| -------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------- |
| `tests/e2e/sso-sign-in.spec.ts`              | `SSO_ENTRA_CLIENT_ID`, `SSO_ENTRA_CLIENT_SECRET`, `SSO_STATE_SECRET`, `DATABASE_URL` (mock values; optional `SSO_E2E_IDP_PORT`, default `4455`) | Entire spec skips                     |
| `tests/e2e/core-staff-flow.spec.ts` (upload) | `RUN_EVIDENCE_E2E=true` plus S3/MinIO object storage (`S3_*`)                                                                                   | Evidence upload step skips            |
| `tests/live/full-stack.spec.ts`              | ClamAV + PostgreSQL + Redis + MinIO + Mailpit compose stack, `LIVE_BASE_URL`, `LIVE_MAILPIT_URL` (auto-wired by `pnpm test:live`)               | Fails if run standalone without stack |
| `tests/live/restored-stack.spec.ts`          | Restored PostgreSQL + MinIO + Go stack (`LIVE_BASE_URL`)                                                                                        | Run during restore drills             |
| `tests/live/eks-pilot.spec.ts`               | `LIVE_BASE_URL`, `PILOT_EMAIL`, `PILOT_PASSWORD`                                                                                                | Entire spec skips                     |
| `tests/e2e-smoke/production-smoke.spec.ts`   | `PLAYWRIGHT_BASE_URL`                                                                                                                           | Pointed at staging image              |

## Shared helpers (`tests/e2e/helpers/`)

- `auth.ts`: isolated client IP, `Origin` header, cookie reuse, org selection
- `accessibility.ts`: `axe-core` WCAG 2.2 AA checks and visible focus assertions
- `origin-verify.ts`: shared `ORIGIN_VERIFY_SECRET` header helper
- `page.ts`: fails a test on any Content Security Policy violation
- `page-errors.ts`: fails a test on uncaught page errors
- `roles.ts`: single-role account provisioner covering all 11 system roles

Most specs watch `pageerror`, enforce CSP via `helpers/page.ts`, and run the
`axe-core` WCAG 2.2 AA helper on primary views (`sso-sign-in.spec.ts` imports
`@playwright/test` directly because it navigates out to the loopback mock IdP).

---

## Core E2E suite (`tests/e2e/`, 19 specs)

### `accessibility.spec.ts`

- public and authentication routes meet automated WCAG 2.2 AA checks
- organisation selection, core staff routes, and visible keyboard focus checks
- staff tools including `/representatives`, `/consents`, and settings screens

### `api-boundaries.spec.ts`

- sensitive GET and mutation endpoints consistently reject anonymous requests
  with `401 Unauthorized`
- public operational endpoints (`/api/live`, `/api/ready`) expose only intended
  status and enforce edge readiness protections

### `applicant-portal.spec.ts`

- public directory lists opted-in organisations and blocks a closed start
- applicant sees only their own case and never the staff shell

### `audit-log.spec.ts`

- administrator reads the audit trail and records the monthly review

### `auth-onboarding.spec.ts`

- anonymous sign-in gate keeps the destination (`returnTo`)
- branded 404
- sign-up stays invite-only
- verify-email gate
- sign-in and org picker
- sign-out session end

### `calendar-journeys.spec.ts`

- month navigation
- create event
- week view
- day view
- agenda view
- reschedule persists across reload
- ICS import and export
- recurring `RRULE` round-trip
- attendee invite and response
- reminder set
- resource conflict warning

### `coa-lifecycle.spec.ts`

- dashboard loads with attention items
- board task persists across reload
- applications list is tenant-scoped
- meetings calendar renders
- no auto-determination UI

### `coa-sealed-lifecycle.spec.ts`

- application intake
- review create and finalise
- decision propose, vote, and finalise
- human outcome is an explicit recorded act
- certificate generate, sign, and download
- public verify

### `content-security.spec.ts`

- HTML responses carry a fresh per-request nonce Content Security Policy
- cookie API mutations reject a foreign `Origin` and a non-JSON body

### `core-staff-flow.spec.ts`

- wrong-password generic error
- evidence upload quarantine (requires `RUN_EVIDENCE_E2E=true` and S3/MinIO)

### `membership-lifecycle.spec.ts`

- invite accept

### `multi-role-journeys.spec.ts`

- 7-role separation-of-duties CoA lifecycle through the UI: intake, genealogy
  deceased family link with cultural-warning reveal, elder approval, case
  review, committee meeting workspace (`/meetings/[id]`), pack, voting,
  finalisation, correspondence (`/c/[token]`), certificate signing, and public
  `/verify/[code]`
- platform-operator `/operator/feature-flags` access plus platform-operator and
  organisation-admin break-glass emergency access request, approval, read-only
  activation, revocation, and post-use review
- `/settings/certificate`, `/settings/encryption-keys`, `/join/[token]`, and
  `/reset-password` UI flows

### `outlook-and-import-v2.spec.ts`

- Outlook Calendar sync dialog (`Microsoft Outlook Calendar sync`),
  confidentiality walkthrough ("How it works"), and WCAG 2.2 AA check
- OAuth callback status and error banners (`/meetings?outlook=connected`,
  `/meetings?outlook=error&reason=access_denied`)
- unauthenticated Microsoft Graph webhook validation handshake
  (`POST /api/calendar/outlook/webhook?validationToken=...` returns `200 text/plain`)
- CSRF `Origin` guard blocking foreign-origin `POST /api/calendar/outlook/connect` (`403`)
- `/meetings` graceful error states for `423 TENANT_KEY_UNAVAILABLE`, `403`,
  and `500`
- Legacy Import v2 (`POST /api/imports/applications`) dry-run preview, commit,
  idempotent re-run with zero duplicates, legacy certificate provenance
  verification (`/api/certificates`, `/api/page-data/verify/[code]`), and
  `/imports` UI WCAG 2.2 AA
- `/representatives` UI authority status, consent link, and expiry badges with
  WCAG 2.2 AA check

### `product-workflows.spec.ts`

- bootstrap passkey listed
- MFA fail-safe

### `role-page-matrix.spec.ts`

- access, navigation, UI, and WCAG 2.2 AA boundary matrix across all 11 system
  roles (`applicant`, `applicant-representative`, `intake-officer`,
  `case-officer`, `genealogy-officer`, `elder-cultural-authority`,
  `committee-member`, `committee-chair`, `records-officer`, pure
  `organisation-admin`, and `platform-operator`), including operator-only
  enforcement on `/operator/feature-flags`

### `sso-consent.spec.ts`

- SSO bindings gating
- consent gate on representative access
- SCIM-off denial without enumeration

### `sso-sign-in.spec.ts`

Federated sign-in against an in-test mock Entra-style IdP (PKCE `S256`, `nonce`,
and `amr` MFA enforcement) exercising Go `/api/auth/sso/sign-in`,
`/api/auth/sso/callback`, and `/api/sso/providers`. Needs
`SSO_ENTRA_CLIENT_ID`, `SSO_ENTRA_CLIENT_SECRET`, `SSO_STATE_SECRET`, and
`DATABASE_URL` (mock values) or it skips.

- disabled binding denied with a generic error and audited (`sso.binding_disabled:entra`)
- sign-in lands in the bound tenant (`/dashboard`) with permissions unchanged,
  flow cookie cleared, and IdP tokens never persisted (`sso.sign_in:entra`)
- forged nonce denied and audited (`sso.verification_failed:entra`)
- callback without the browser-bound flow cookie refused (`/sign-in?error=sso`)

### `staff-mfa.spec.ts`

- staff without a verified factor is sent to enrolment

### `team-isolation.spec.ts`

- anonymous tenant APIs deny
- council A cannot read council B
- team-assigned read vs unassigned deny
- group list stays inside the tenant
- invitation email-mismatch deny

---

## Live & smoke suites (`tests/live/`, `tests/e2e-smoke/`)

### `tests/live/full-stack.spec.ts`

Runs via `pnpm test:live` (`scripts/verify-live-stack.sh`) against the full
local Docker Compose stack (**PostgreSQL, Redis, MinIO, ClamAV, Mailpit**) and
compiled `blakpath-server` + `blakpath-worker`:

- staff creates an application linked to a seeded applicant account
- applicant uploads evidence via `/portal/[id]`, worker scans it with real
  ClamAV, and clean download succeeds
- staff publishes a form and sends an invitation verified in Mailpit

### `tests/live/restored-stack.spec.ts`

Runs against a restored PostgreSQL + MinIO + Go stack during backup-restore
drills:

- verifies a restored tenant can sign in, open the seeded case, see `Scan clean`,
  and download clean evidence bytes

### `tests/live/eks-pilot.spec.ts`

Runs via `tests/live/eks.config.ts` against a deployed EKS environment
(`LIVE_BASE_URL`, `PILOT_EMAIL`, `PILOT_PASSWORD`; skips when credentials are
unset):

- sign-in, org selection, WCAG 2.2 AA check on `/dashboard`
- creates a client, team, and calendar event and renders `/board` and
  `/applications` with zero uncaught page errors

### `tests/e2e-smoke/production-smoke.spec.ts`

Runs via `pnpm test:e2e:smoke` (`playwright.smoke.config.ts`) against
`PLAYWRIGHT_BASE_URL`:

- production image health and liveness
- production image serves sign-in

---

## Notes & invariants

Seed creates a second council (`dev-org-b`) and an org A team fixture. Isolation
steps use those rows. Outcomes stay recorded human acts. Nothing in these
journeys scores, ranks, or decides identity.

Day view renders an all-day banner plus hourly slots; recurring calendar events
(`RRULE` + `EXDATE`) expand across Month, Week, Day, and Agenda views.
Committee meeting agendas are managed through `/api/meetings/{id}/agenda` and
`/api/meetings/{id}/agenda/bulk`, meetings and events export/import via `.ics`,
and bilateral 2-way Microsoft Outlook Calendar sync is available through
`/api/calendar/outlook/*`. The invitation email-mismatch step asserts the `403`
denial the service records. Reschedule uses the week-view Move control, which
calls the same `moveEvent` handler as dragging a single event. Resource overlap
warns (`201` plus a `conflicts` list) unless `calendar-resource-hard-block` is
enabled.
