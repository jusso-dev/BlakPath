# Calendar architecture and shipped capabilities

BlakPath ships a full multi-view calendar integrated with committee meetings,
RFC 5545 recurrence, attendee responses, reminders, `.ics` import/export, and
2-way Microsoft Outlook Calendar sync.

## Shipped views

Implemented in `frontend/src/components/calendar/meeting-calendar.tsx` and
`frontend/src/components/calendar/calendar-event-detail.tsx`:

- **Month**: 42-day Monday-anchored grid.
- **Week**: time-grid with rescheduling controls and drag-drop rescheduling.
- **Day**: all-day banner plus hourly schedule slots.
- **Agenda**: chronological list grouped by day.

All views are keyboard-operable, meet WCAG 2.2 AA, respect
`prefers-reduced-motion`, display times in the user's local time zone
(`Australia/Sydney` authoring default), and store timestamps in UTC.

## Data model and recurrence

Tenant-owned tables with organisation-leading indexes and soft deletes:

- `calendar_events`: `title`, `description`, `location`, `resource` (room or
  vehicle), `start_at`/`end_at` (`timestamptz`), `all_day`, `rrule`, `exdate`,
  `timezone`, `status` (`scheduled`/`cancelled`/`completed`), and optional
  `meeting_id` link.
- `calendar_event_attendees`: internal user or external email with RSVP status
  (`needs-action`/`accepted`/`declined`/`tentative`).
- `calendar_event_reminders`: `minutes_before` (up to 7 days / 10,080 minutes)
  and delivery channel (`in_app` or `email`).

Recurrence (`backend/internal/domains/meetings/recurrence.go`) stores the
master RFC 5545 `rrule` (`FREQ=DAILY` or `FREQ=WEEKLY` with `COUNT` or `UNTIL`)
and comma-separated UTC `exdate` exceptions, expanding occurrences on read
across Month, Week, Day, and Agenda views without materialising infinite
series. `.ics` imports map `VEVENT` `RRULE` and `EXDATE`, and `.ics` exports
emit both.

## API and interactions

Served by the Go domain `backend/internal/domains/meetings/`:

- **Calendar events**: `/api/calendar/events` (list, create, read, optimistic
  concurrency patch, soft delete), `/api/calendar/events/{id}/attendees`,
  `/api/calendar/attendees/{id}`, `/api/calendar/events/{id}/invite`, and
  `/api/calendar/events/{id}/reminders`.
- **Conflict checking**: overlapping resource bookings return a `201` response
  with a `conflicts` warning list by default, or hard-block when the
  `calendar-resource-hard-block` feature flag is enabled.
- **ICS import and export**: `POST /api/calendar/import` (1 MiB payload cap)
  and `GET /api/calendar/meetings`.
- **Committee meetings**: `/api/meetings` CRUD, agenda management
  (`/api/meetings/{id}/agenda`, `/api/meetings/{id}/agenda/bulk`), attendance,
  quorum attestation, minutes, conflict-of-interest declarations, and
  step-up-protected confidential meeting packs (`/api/meetings/{id}/pack`).

Permission keys (`calendar:read-any`, `calendar:create`, `calendar:update-any`,
`calendar:delete-any`, `meeting:create`, `meeting:pack-access`) gate every
endpoint and write immutable audit entries.

## 2-way Microsoft Outlook Calendar sync

Implemented in `backend/internal/domains/outlook/` with UI in
`frontend/src/components/calendar/outlook-sync-dialog.tsx` and
`frontend/src/components/calendar/outlook-sync-walkthrough.tsx`:

- **Endpoints**: `GET/PATCH/DELETE /api/calendar/outlook`,
  `POST /api/calendar/outlook/connect`, `GET /api/calendar/outlook/callback`,
  `POST /api/calendar/outlook/calendars`, `POST /api/calendar/outlook/sync`,
  and the Microsoft Graph change-notification receiver
  `POST /api/calendar/outlook/webhook`.
- **Sync modes**: `two_way`, `push_only`, or `pull_only` against a dedicated or
  existing Outlook calendar using Microsoft Graph v1.0 delta queries and
  background sync runs.
- **Security and confidentiality**: OAuth tokens are sealed with tenant KMS
  envelope encryption, outbound Graph calls enforce SSRF deny lists, webhook
  notifications verify Graph's `validationToken` handshake or constant-time
  SHA-256 `clientState`, and confidential meeting packs or applicant-sensitive
  case details are never pushed to Outlook.

## Non-goals and product invariant

No auto-scheduling by identity signal. No availability scoring by applicant.
Calendar and Outlook sync records organise human administrative and committee
work only — they never influence Confirmation of Aboriginality outcomes. Human
authority stays visible.

## Verification

- Backend unit and live Postgres integration tests:
  `backend/internal/domains/meetings/meetings_test.go` and
  `backend/internal/domains/outlook/outlook_test.go`.
- Browser E2E coverage: `tests/e2e/calendar-journeys.spec.ts`.
