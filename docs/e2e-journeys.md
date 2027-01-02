# E2E user journeys

Playwright, Chromium, one worker (`workers: 1`). `pnpm test:e2e` runs the
18-spec suite in `tests/e2e` against the compiled **Go HTTP server**
(`./backend/bin/blakpath-server`, default `PLAYWRIGHT_SERVER=go`) serving the
built **Vite React SPA** (`frontend/dist`) on `http://localhost:3000`. Legacy
`PLAYWRIGHT_SERVER=dev` and `PLAYWRIGHT_SERVER=production` modes remain
available as fallbacks. `pnpm test:e2e:smoke` runs `tests/e2e-smoke` through
`playwright.smoke.config.ts` against an already running production `runner`
image (set `PLAYWRIGHT_BASE_URL`). The production image runs the release gate
at boot and refuses to start without real KMS, SES, and managed S3, so point it
at staging.

Helpers in `tests/e2e/helpers/`:

- `auth.ts`: isolated client IP, `Origin` header, cookie reuse, org selection
- `accessibility.ts`: `axe-core` WCAG 2.2 AA checks and visible focus assertions
- `origin-verify.ts`: shared `ORIGIN_VERIFY_SECRET` header helper
- `page.ts`: fails a test on any Content Security Policy violation
- `page-errors.ts`: fails a test on uncaught page errors
- `roles.ts`: single-role account provisioner covering all 11 system roles

Each spec watches `pageerror`, enforces CSP via `helpers/page.ts`, and runs the
axe WCAG 2.2 AA helper on primary views.

Evidence upload needs object storage. Set `RUN_EVIDENCE_E2E=true` and point S3
at MinIO or staging buckets. Without that flag the evidence step skips.

## accessibility.spec.ts

- public and authentication routes meet automated WCAG 2.2 AA checks
- organisation selection, core staff routes, and visible keyboard focus checks
- staff tools including `/representatives`, `/consents`, and settings screens

## api-boundaries.spec.ts

- sensitive GET and mutation endpoints consistently reject anonymous requests
  with `401 Unauthorized`
- public operational endpoints (`/api/live`, `/api/ready`) expose only intended
  status and enforce edge readiness protections

## applicant-portal.spec.ts

- public directory lists opted-in organisations and blocks a closed start
- applicant sees only their own case and never the staff shell

## audit-log.spec.ts

- administrator reads the audit trail and records the monthly review

## auth-onboarding.spec.ts

- anonymous sign-in gate keeps the destination (`returnTo`)
- branded 404
- sign-up stays invite-only
- verify-email gate
- sign-in and org picker
- sign-out session end

## calendar-journeys.spec.ts

- month navigation
- create event
- week view
- day view
- agenda view
- reschedule persists across reload
- ICS import and export
- recurring RRULE round-trip
- attendee invite and response
- reminder set
- resource conflict warning

## coa-lifecycle.spec.ts

- dashboard loads with attention items
- board task persists across reload
- applications list is tenant-scoped
- meetings calendar renders
- no auto-determination UI

## coa-sealed-lifecycle.spec.ts

- application intake
- review create and finalise
- decision propose, vote, and finalise
- human outcome is an explicit recorded act
- certificate generate, sign, and download
- public verify

## content-security.spec.ts

- HTML responses carry a fresh content security policy
- cookie API mutations reject a foreign origin and a non-JSON body

## core-staff-flow.spec.ts

- wrong-password generic error
- evidence upload quarantine

## membership-lifecycle.spec.ts

- invite accept

## multi-role-journeys.spec.ts

- 7-role separation-of-duties CoA lifecycle through the UI: intake, genealogy
  deceased family link with cultural-warning reveal, elder approval, case
  review, committee meeting workspace (`/meetings/[id]`), pack, voting,
  finalisation, correspondence (`/c/[token]`), certificate signing, and public
  `/verify/[code]`
- platform-operator and organisation-admin break-glass emergency access request,
  approval, read-only activation, revocation, and post-use review
- `/settings/certificate`, `/settings/encryption-keys`, `/join/[token]`, and
  `/reset-password` UI flows

## product-workflows.spec.ts

- bootstrap passkey listed
- MFA fail-safe

## role-page-matrix.spec.ts

- access, navigation, UI, and WCAG 2.2 AA boundary matrix across all 11 system
  roles (`applicant`, `applicant-representative`, `intake-officer`,
  `case-officer`, `genealogy-officer`, `elder-cultural-authority`,
  `committee-member`, `committee-chair`, `records-officer`, pure
  `organisation-admin`, and `platform-operator`)

## sso-consent.spec.ts

- SSO bindings gating
- consent gate on representative access
- SCIM-off denial without enumeration

## sso-sign-in.spec.ts

Federated sign-in against an in-test mock Entra-style IdP (PKCE + nonce
enforced). Needs `SSO_ENTRA_CLIENT_ID`, `SSO_ENTRA_CLIENT_SECRET`, and
`SSO_STATE_SECRET` (mock values) or it skips.

- disabled binding denied with a generic error and audited
- sign-in lands in the bound tenant with permissions unchanged
- forged nonce denied and audited
- callback without the browser-bound flow cookie refused

## staff-mfa.spec.ts

- staff without a verified factor is sent to enrolment

## team-isolation.spec.ts

- anonymous tenant APIs deny
- council A cannot read council B
- team-assigned read vs unassigned deny
- group list stays inside the tenant
- invitation email-mismatch deny

## production-smoke.spec.ts (`tests/e2e-smoke`)

- production image health and liveness
- production image serves sign-in

---

Seed creates a second council (`dev-org-b`) and an org A team fixture. Isolation
steps use those rows. Outcomes stay recorded human acts. Nothing in these
journeys scores, ranks, or decides identity.

Day view renders an all-day banner plus hourly slots; recurring calendar events
(`RRULE` + `EXDATE`) expand across Month, Week, Day, and Agenda views.
Committee meeting agendas are managed through `/api/meetings/{id}/agenda` and
`/api/meetings/{id}/agenda/bulk`, meetings and events export/import via `.ics`,
and 2-way Microsoft Outlook Calendar sync is available through
`/api/calendar/outlook/*`. The invitation email-mismatch step asserts the 403
denial the service records. Reschedule uses the week-view Move control, which
calls the same `moveEvent` handler as dragging a single event. Resource overlap
warns (`201` plus a `conflicts` list) unless `calendar-resource-hard-block` is
enabled.
