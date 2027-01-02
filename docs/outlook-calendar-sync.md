# Microsoft Outlook Calendar Sync (Bilateral 2-Way)

BlakPath supports optional, per-user bilateral (two-way) synchronisation between BlakPath's calendar (`calendar_events` and committee `meetings`) and Microsoft Outlook / Microsoft 365 calendars via Microsoft Graph v1.0.

## Architecture Overview

- **Database Schema (`src/db/schema/outlook-sync.ts`, migration `0059_outlook_calendar_sync.sql`)**
  Four strictly tenant-scoped tables with UUIDv7 primary keys, cascading `organisation_id` foreign keys, and org-leading indexes:
  1. `outlook_calendar_oauth_states` — short-lived, single-use OAuth 2.0 + PKCE (`S256`) state nonces (SHA-256 hashed) and tenant KMS-sealed `code_verifier_enc`.
  2. `outlook_calendar_connections` — one connection per `(organisation_id, user_id)` storing KMS-sealed `access_token_enc`, `refresh_token_enc`, and `delta_link_enc`, sync preferences (`sync_direction`, `sync_events`, `sync_meetings`, `include_org_wide_events`, `import_private_as_busy`), Graph webhook subscription metadata (`subscription_id`, SHA-256 `subscription_client_state_hash`, `subscription_expires_at`), and per-connection `sync_lock_until`.
  3. `outlook_calendar_sync_items` — per-connection mapping between Outlook events (`outlook_event_id`, `outlook_ical_uid`, `outlook_change_key`) and BlakPath entities (`calendar_event` or `meeting`), tracking `origin`, `last_synced_hash`, timestamps, and `sync_state`.
  4. `outlook_calendar_sync_runs` — audit/diagnostics history of each sync run (trigger, status, pushed/pulled/skipped/conflict counts).

- **Go Backend (`backend/internal/domains/outlook/`)**
  - `config.go` — environment resolution and feature availability checks.
  - `graph.go` — SSRF-protected Microsoft Graph & OAuth HTTP client (`integrations.SafeDialContext`, redirects disabled via `http.ErrUseLastResponse`, strict host allowlists `login.microsoftonline.com` and `graph.microsoft.com` enforced on all calls including `@odata.nextLink` and decrypted `deltaLink`, bounded retries on HTTP 429/503/504).
  - `oauth.go` — PKCE S256 OAuth flow and `SELECT ... FOR UPDATE` serialized token refresh (5-minute buffer, automatic transition to `reauth_required` on `invalid_grant` / HTTP 401).
  - `mapper.go` — MAPI PublicStrings extended property tagging (`BlakPathEntity`, `BlakPathOrgId`), HTML-to-plain-text normalisation, SHA-256 canonical hash for loop prevention, private-item redaction (`Busy (Outlook)`), and strict non-confidential projection for committee meetings.
  - `sync.go` — locked bilateral delta-pull (`calendarView/delta`, `-30d..+365d`, 14-day window drift reset, 410/`syncStateInvalid` recovery, max 50 pages, `seriesMaster` skip) and outbound push with Last-Write-Wins conflict resolution (ties favour BlakPath).
  - `handler.go` — HTTP API endpoints and unauthenticated Graph webhook receiver.

- **Asynq Background Worker (`backend/internal/worker/`)**
  - Queue: `outlook-sync` (`QueueOutlookSync`).
  - Tasks: `outlook-sync:sweep` (10-minute periodic schedule per active organisation), `outlook-sync:connection` (webhook/initial/scheduled single-connection sync), `outlook-sync:push` (real-time outbound push triggered after local calendar event / meeting mutations).
  - All Redis job payloads are strictly IDs-only (`organisationId`, `correlationId`, `connectionId` or `entityId`, plus tightly allowlisted `syncMode` / `entityType`).

## Security, Privacy & Governance Invariants

1. **Per-Tenant KMS Envelope Encryption**: `code_verifier_enc`, `access_token_enc`, `refresh_token_enc`, and `delta_link_enc` are sealed with `tenantcrypto.Service.SealField` bound to `(organisationId, table, column, rowId)`. Plaintext tokens are never persisted or logged.
2. **Confidential Committee Meetings**: Outbound sync for `meetings` exports **only** `title`, `scheduled_start`, `scheduled_end`, `location`, `status`, and the static body `"Committee sitting scheduled in BlakPath"`. Confidential fields (`minutes`, `notes`, `quorum_note`, agenda items, and meeting packs) are never queried by the sync engine or exported to Outlook.
3. **Committee Meeting Deletion Protection**: An inbound Outlook deletion (`@removed`) on a linked committee meeting **never** deletes or cancels the BlakPath `meetings` row — it only transitions the sync item to `remote_deleted`. Held meetings (those with recorded minutes or finalised decisions) are never modified by inbound Outlook updates.
4. **Private Outlook Event Redaction**: When `importPrivateAsBusy` is enabled (the default), Outlook events marked `private` or `confidential` are imported as `"Busy (Outlook)"` with empty description and location, and are never pushed back over Outlook's real title.
5. **CSRF & Webhook Hardening**: Only `POST /api/calendar/outlook/webhook` is exempted in `middleware.MutationOriginExemptPrefixes`. All management routes (`/api/calendar/outlook/*`) require staff authentication, MFA, active tenant membership, and same-origin `Origin` + `application/json` headers. Webhook notifications verify `SHA-256(clientState)` in constant time before enqueuing an IDs-only worker job.
6. **Zero-PII Audit Trail**: Coded audit events (`calendar.outlook_oauth_started`, `calendar.outlook_connected`, `calendar.outlook_settings_updated`, `calendar.outlook_calendar_created`, `calendar.outlook_synced`, `calendar.outlook_disconnected`) are recorded without PII or secret metadata.

## Environment Configuration

Configure these variables (see `.env.example`):

| Variable                        | Required        | Default                                    | Description                                                                                 |
| ------------------------------- | --------------- | ------------------------------------------ | ------------------------------------------------------------------------------------------- |
| `MICROSOFT_OAUTH_CLIENT_ID`     | Yes (to enable) | —                                          | Microsoft Entra app registration client ID                                                  |
| `MICROSOFT_OAUTH_CLIENT_SECRET` | Yes (to enable) | —                                          | Microsoft Entra app registration client secret                                              |
| `MICROSOFT_OAUTH_TENANT_ID`     | No              | `common`                                   | Entra tenant ID, `common`, or `organizations`                                               |
| `MICROSOFT_OAUTH_REDIRECT_URI`  | No              | `${APP_URL}/api/calendar/outlook/callback` | Registered OAuth redirect URI                                                               |
| `MICROSOFT_GRAPH_WEBHOOK_URL`   | No              | —                                          | Public HTTPS URL for Graph change notifications (`${APP_URL}/api/calendar/outlook/webhook`) |

Required Microsoft Graph delegated permissions: `openid profile email offline_access User.Read Calendars.ReadWrite`.

## HTTP API Endpoints

| Method & Path                          | Auth                                                | Description                                                                                                   |
| -------------------------------------- | --------------------------------------------------- | ------------------------------------------------------------------------------------------------------------- |
| `GET /api/calendar/outlook`            | Tenant + Staff MFA                                  | Status, connection view, recent sync runs, and optional `?includeCalendars=true` calendar list                |
| `POST /api/calendar/outlook/connect`   | Tenant + Staff MFA                                  | Mint PKCE S256 state and return `{ authorizeUrl }`                                                            |
| `GET /api/calendar/outlook/callback`   | Tenant + Staff MFA                                  | Complete OAuth code exchange and 302 redirect to `/meetings?outlook=connected` or `?outlook=error&reason=...` |
| `PATCH /api/calendar/outlook`          | Tenant + Staff MFA                                  | Update target calendar or sync settings                                                                       |
| `DELETE /api/calendar/outlook`         | Tenant + Staff MFA                                  | Delete Graph webhook subscription (best-effort) and remove connection                                         |
| `POST /api/calendar/outlook/calendars` | Tenant + Staff MFA                                  | Create a dedicated Outlook calendar (default `"BlakPath"`) and switch connection to it                        |
| `POST /api/calendar/outlook/sync`      | Tenant + Staff MFA                                  | Trigger immediate sync (`{ fullResync?: boolean }`); returns `409` if already running                         |
| `POST /api/calendar/outlook/webhook`   | Unauthenticated (`validationToken` / `clientState`) | Graph subscription handshake (`200 text/plain`) and change notification intake (`202 Accepted`)               |
