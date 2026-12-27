import { relations, sql } from 'drizzle-orm';
import { check, index, pgTable, text, timestamp } from 'drizzle-orm/pg-core';
import {
  organisationId as organisationIdCol,
  primaryId,
  refId,
  timestamps,
} from './_helpers';
import { users } from './auth';
import { organisations } from './tenancy';
import { clients } from './teams';

/**
 * Consent records — explicit, versioned, withdrawable consent ledger (#41, #50).
 *
 * A consent record captures a person's agreement (or withdrawal) for a stated
 * purpose: representative access, evidence handling, communications, or
 * inter-organisation sharing. Records may attach to a portal account
 * (`subjectUserId`) OR directly to a non-account person record (`clientId`).
 * Time-boxed via `expiresAt`, revocable via `revokedAt` (which cascades to
 * revoke linked `representative_authorisations`). Nothing is inferred; every
 * grant is an explicit recorded act with method, wording version/digest,
 * permission checks, and tamper-evident auditing.
 */
export const consentRecords = pgTable(
  'consent_records',
  {
    id: primaryId(),
    organisationId: organisationIdCol().references(() => organisations.id, {
      onDelete: 'cascade',
    }),
    /** Portal account of the person the consent is about (nullable for non-account clients). */
    subjectUserId: refId('subject_user_id').references(() => users.id, {
      // The ledger outlives the account; remove consent only through retention.
      onDelete: 'restrict',
    }),
    /** Client person record when consent is recorded without a portal user account. */
    clientId: refId('client_id').references(() => clients.id, {
      onDelete: 'cascade',
    }),
    /** Who recorded it (staff intake or the subject themselves). */
    recordedByUserId: refId('recorded_by_user_id').references(() => users.id, {
      onDelete: 'set null',
    }),
    /** Purpose key, e.g. 'representative-access', 'evidence-handling'. */
    purpose: text('purpose').notNull(),
    /** How consent was obtained: signed_form | verbal_witnessed | online_portal | guardian_representative | staff_recorded. */
    method: text('method').notNull().default('staff_recorded'),
    /** Sealed under tenant key when verbal or witnessed consent is recorded. */
    witnessName: text('witness_name'),
    /** Sealed under tenant key when a parent/guardian/representative grants consent (#50). */
    guardianName: text('guardian_name'),
    /** Closed relationship code when guardian/representative consent is recorded. */
    guardianRelationship: text('guardian_relationship'),
    /** granted | withdrawn (app-checked). */
    status: text('status').notNull().default('granted'),
    grantedAt: timestamp('granted_at', { withTimezone: true }).notNull().defaultNow(),
    expiresAt: timestamp('expires_at', { withTimezone: true }),
    revokedAt: timestamp('revoked_at', { withTimezone: true }),
    /** Sealed under the tenant key: free text that can name people. */
    notes: text('notes'),
    /** Version identifier of the organisation consent wording in force at grant time. */
    wordingVersion: text('wording_version'),
    /** SHA-256 hex digest of the canonical wording in force at grant time. */
    wordingSha256: text('wording_sha256'),
    /**
     * Organisation consent wording copied at grant time and sealed under the
     * tenant key. Null when the organisation had no wording to snapshot.
     */
    wordingSnapshot: text('wording_snapshot'),
    ...timestamps,
  },
  (table) => [
    index('consent_org_subject_idx').on(table.organisationId, table.subjectUserId),
    index('consent_org_client_idx').on(table.organisationId, table.clientId),
    index('consent_org_purpose_idx').on(table.organisationId, table.purpose),
    check(
      'consent_subject_or_client_chk',
      sql`${table.subjectUserId} is not null or ${table.clientId} is not null`,
    ),
  ],
);

export const consentRecordsRelations = relations(consentRecords, ({ one }) => ({
  organisation: one(organisations, {
    fields: [consentRecords.organisationId],
    references: [organisations.id],
  }),
  subject: one(users, {
    fields: [consentRecords.subjectUserId],
    references: [users.id],
  }),
  client: one(clients, {
    fields: [consentRecords.clientId],
    references: [clients.id],
  }),
  recordedBy: one(users, {
    fields: [consentRecords.recordedByUserId],
    references: [users.id],
  }),
}));
