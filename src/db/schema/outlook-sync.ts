import { relations } from 'drizzle-orm';
import {
  boolean,
  index,
  integer,
  pgTable,
  text,
  timestamp,
  uniqueIndex,
} from 'drizzle-orm/pg-core';
import {
  organisationId as organisationIdCol,
  primaryId,
  refId,
  timestamps,
} from './_helpers';
import { users } from './auth';
import { calendarEvents } from './calendar';
import { meetings } from './meetings';
import { organisations } from './tenancy';

/**
 * Bilateral 2-way Microsoft Outlook Calendar sync tables.
 *
 * All four tables are strictly tenant-scoped with org-leading indexes.
 * OAuth PKCE verifiers, access/refresh tokens, and Graph delta links are
 * envelope-encrypted per tenant via KMS (`*_enc` columns) and bound to
 * `(organisation_id, table, column, row_id)`.
 */

export const outlookCalendarOauthStates = pgTable(
  'outlook_calendar_oauth_states',
  {
    id: primaryId(),
    organisationId: organisationIdCol().references(() => organisations.id, {
      onDelete: 'cascade',
    }),
    userId: refId('user_id')
      .notNull()
      .references(() => users.id, { onDelete: 'cascade' }),
    /** SHA-256 hex digest of the opaque OAuth state nonce. */
    stateHash: text('state_hash').notNull(),
    /** Tenant-encrypted PKCE S256 code_verifier. */
    codeVerifierEnc: text('code_verifier_enc').notNull(),
    returnPath: text('return_path').notNull().default('/meetings'),
    expiresAt: timestamp('expires_at', { withTimezone: true }).notNull(),
    createdAt: timestamp('created_at', { withTimezone: true }).notNull().defaultNow(),
  },
  (table) => [
    uniqueIndex('outlook_oauth_states_state_hash_unique').on(table.stateHash),
    index('outlook_oauth_states_org_user_idx').on(table.organisationId, table.userId),
    index('outlook_oauth_states_expires_idx').on(table.expiresAt),
  ],
);

export const outlookCalendarConnections = pgTable(
  'outlook_calendar_connections',
  {
    id: primaryId(),
    organisationId: organisationIdCol().references(() => organisations.id, {
      onDelete: 'cascade',
    }),
    userId: refId('user_id')
      .notNull()
      .references(() => users.id, { onDelete: 'cascade' }),
    microsoftUserId: text('microsoft_user_id').notNull(),
    microsoftTenantId: text('microsoft_tenant_id'),
    microsoftEmail: text('microsoft_email'),
    microsoftDisplayName: text('microsoft_display_name'),
    /** Tenant-encrypted OAuth access token. */
    accessTokenEnc: text('access_token_enc').notNull(),
    /** Tenant-encrypted OAuth refresh token. */
    refreshTokenEnc: text('refresh_token_enc').notNull(),
    tokenExpiresAt: timestamp('token_expires_at', { withTimezone: true }).notNull(),
    scopes: text('scopes').notNull(),
    outlookCalendarId: text('outlook_calendar_id').notNull(),
    outlookCalendarName: text('outlook_calendar_name').notNull(),
    /** `two_way` | `push_only` | `pull_only` (app-checked). */
    syncDirection: text('sync_direction').notNull().default('two_way'),
    syncEvents: boolean('sync_events').notNull().default(true),
    syncMeetings: boolean('sync_meetings').notNull().default(true),
    includeOrgWideEvents: boolean('include_org_wide_events').notNull().default(true),
    importPrivateAsBusy: boolean('import_private_as_busy').notNull().default(true),
    /** `active` | `reauth_required` | `error` | `paused` (app-checked). */
    status: text('status').notNull().default('active'),
    /** Tenant-encrypted Microsoft Graph calendarView deltaLink. */
    deltaLinkEnc: text('delta_link_enc'),
    deltaWindowStart: timestamp('delta_window_start', { withTimezone: true }),
    deltaWindowEnd: timestamp('delta_window_end', { withTimezone: true }),
    subscriptionId: text('subscription_id'),
    /** SHA-256 hex digest of the Graph webhook subscription clientState secret. */
    subscriptionClientStateHash: text('subscription_client_state_hash'),
    subscriptionExpiresAt: timestamp('subscription_expires_at', { withTimezone: true }),
    lastSyncedAt: timestamp('last_synced_at', { withTimezone: true }),
    lastInboundAt: timestamp('last_inbound_at', { withTimezone: true }),
    lastOutboundAt: timestamp('last_outbound_at', { withTimezone: true }),
    lastError: text('last_error'),
    lastErrorAt: timestamp('last_error_at', { withTimezone: true }),
    syncLockUntil: timestamp('sync_lock_until', { withTimezone: true }),
    ...timestamps,
  },
  (table) => [
    uniqueIndex('outlook_connections_org_user_unique').on(
      table.organisationId,
      table.userId,
    ),
    index('outlook_connections_org_status_idx').on(table.organisationId, table.status),
    uniqueIndex('outlook_connections_subscription_id_unique').on(table.subscriptionId),
  ],
);

export const outlookCalendarSyncItems = pgTable(
  'outlook_calendar_sync_items',
  {
    id: primaryId(),
    organisationId: organisationIdCol().references(() => organisations.id, {
      onDelete: 'cascade',
    }),
    connectionId: refId('connection_id')
      .notNull()
      .references(() => outlookCalendarConnections.id, { onDelete: 'cascade' }),
    userId: refId('user_id')
      .notNull()
      .references(() => users.id, { onDelete: 'cascade' }),
    /** `calendar_event` | `meeting` (app-checked). */
    entityType: text('entity_type').notNull(),
    calendarEventId: refId('calendar_event_id').references(() => calendarEvents.id, {
      onDelete: 'set null',
    }),
    meetingId: refId('meeting_id').references(() => meetings.id, {
      onDelete: 'set null',
    }),
    outlookCalendarId: text('outlook_calendar_id').notNull(),
    outlookEventId: text('outlook_event_id').notNull(),
    outlookIcalUid: text('outlook_ical_uid'),
    outlookChangeKey: text('outlook_change_key'),
    /** `blakpath` | `outlook` (app-checked). */
    origin: text('origin').notNull(),
    lastSyncedHash: text('last_synced_hash'),
    lastLocalUpdatedAt: timestamp('last_local_updated_at', { withTimezone: true }),
    lastRemoteModifiedAt: timestamp('last_remote_modified_at', { withTimezone: true }),
    lastSyncedAt: timestamp('last_synced_at', { withTimezone: true }),
    /** `synced` | `pending_push` | `pending_delete` | `remote_deleted` | `conflict` | `error`. */
    syncState: text('sync_state').notNull().default('synced'),
    lastError: text('last_error'),
    ...timestamps,
  },
  (table) => [
    uniqueIndex('outlook_sync_items_conn_outlook_event_unique').on(
      table.connectionId,
      table.outlookEventId,
    ),
    index('outlook_sync_items_org_conn_idx').on(table.organisationId, table.connectionId),
    index('outlook_sync_items_org_event_idx').on(
      table.organisationId,
      table.calendarEventId,
    ),
    index('outlook_sync_items_org_meeting_idx').on(table.organisationId, table.meetingId),
    index('outlook_sync_items_org_conn_state_idx').on(
      table.organisationId,
      table.connectionId,
      table.syncState,
    ),
  ],
);

export const outlookCalendarSyncRuns = pgTable(
  'outlook_calendar_sync_runs',
  {
    id: primaryId(),
    organisationId: organisationIdCol().references(() => organisations.id, {
      onDelete: 'cascade',
    }),
    connectionId: refId('connection_id')
      .notNull()
      .references(() => outlookCalendarConnections.id, { onDelete: 'cascade' }),
    /** `manual` | `scheduled` | `webhook` | `local_change` | `initial`. */
    trigger: text('trigger').notNull(),
    /** `running` | `completed` | `failed`. */
    status: text('status').notNull().default('running'),
    pushedCreated: integer('pushed_created').notNull().default(0),
    pushedUpdated: integer('pushed_updated').notNull().default(0),
    pushedDeleted: integer('pushed_deleted').notNull().default(0),
    pulledCreated: integer('pulled_created').notNull().default(0),
    pulledUpdated: integer('pulled_updated').notNull().default(0),
    pulledDeleted: integer('pulled_deleted').notNull().default(0),
    skippedCount: integer('skipped_count').notNull().default(0),
    conflictCount: integer('conflict_count').notNull().default(0),
    errorMessage: text('error_message'),
    startedAt: timestamp('started_at', { withTimezone: true }).notNull().defaultNow(),
    completedAt: timestamp('completed_at', { withTimezone: true }),
  },
  (table) => [
    index('outlook_sync_runs_org_conn_started_idx').on(
      table.organisationId,
      table.connectionId,
      table.startedAt,
    ),
  ],
);

export const outlookCalendarOauthStatesRelations = relations(
  outlookCalendarOauthStates,
  ({ one }) => ({
    organisation: one(organisations, {
      fields: [outlookCalendarOauthStates.organisationId],
      references: [organisations.id],
    }),
    user: one(users, {
      fields: [outlookCalendarOauthStates.userId],
      references: [users.id],
    }),
  }),
);

export const outlookCalendarConnectionsRelations = relations(
  outlookCalendarConnections,
  ({ one, many }) => ({
    organisation: one(organisations, {
      fields: [outlookCalendarConnections.organisationId],
      references: [organisations.id],
    }),
    user: one(users, {
      fields: [outlookCalendarConnections.userId],
      references: [users.id],
    }),
    syncItems: many(outlookCalendarSyncItems),
    syncRuns: many(outlookCalendarSyncRuns),
  }),
);

export const outlookCalendarSyncItemsRelations = relations(
  outlookCalendarSyncItems,
  ({ one }) => ({
    organisation: one(organisations, {
      fields: [outlookCalendarSyncItems.organisationId],
      references: [organisations.id],
    }),
    connection: one(outlookCalendarConnections, {
      fields: [outlookCalendarSyncItems.connectionId],
      references: [outlookCalendarConnections.id],
    }),
    user: one(users, {
      fields: [outlookCalendarSyncItems.userId],
      references: [users.id],
    }),
    calendarEvent: one(calendarEvents, {
      fields: [outlookCalendarSyncItems.calendarEventId],
      references: [calendarEvents.id],
    }),
    meeting: one(meetings, {
      fields: [outlookCalendarSyncItems.meetingId],
      references: [meetings.id],
    }),
  }),
);

export const outlookCalendarSyncRunsRelations = relations(
  outlookCalendarSyncRuns,
  ({ one }) => ({
    organisation: one(organisations, {
      fields: [outlookCalendarSyncRuns.organisationId],
      references: [organisations.id],
    }),
    connection: one(outlookCalendarConnections, {
      fields: [outlookCalendarSyncRuns.connectionId],
      references: [outlookCalendarConnections.id],
    }),
  }),
);
