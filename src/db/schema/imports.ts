import { relations } from 'drizzle-orm';
import { index, integer, jsonb, pgTable, text, timestamp } from 'drizzle-orm/pg-core';
import {
  organisationId as organisationIdCol,
  primaryId,
  refId,
  timestamps,
} from './_helpers';
import { importJobStatus } from './enums';
import { users } from './auth';
import { organisations } from './tenancy';

/**
 * Legacy application import jobs (bulk council/organisation migrations).
 *
 * Holds encrypted staged row payloads (`sealed_payload`, sealed under the
 * tenant's key and cleared once the job settles) and non-PII progress counters
 * so the Asynq `import` queue only ever carries IDs-only payloads in Redis.
 *
 * PRODUCT INVARIANT: imported historical records record prior human decisions
 * with explicit legacy provenance ("Imported legacy human record (issued before
 * BlakPath)"). Nothing here computes, scores, or determines Aboriginality.
 */
export const importJobs = pgTable(
  'import_jobs',
  {
    id: primaryId(),
    organisationId: organisationIdCol().references(() => organisations.id, {
      onDelete: 'cascade',
    }),
    createdByUserId: refId('created_by_user_id').references(() => users.id, {
      onDelete: 'set null',
    }),
    status: importJobStatus('status').notNull().default('queued'),
    totalRows: integer('total_rows').notNull().default(0),
    processedRows: integer('processed_rows').notNull().default(0),
    createdCount: integer('created_count').notNull().default(0),
    skippedCount: integer('skipped_count').notNull().default(0),
    failedCount: integer('failed_count').notNull().default(0),
    /** Client-safe per-row failure summary (`[{ index, error }]`), zero PII. */
    errorSummaryJson: jsonb('error_summary_json'),
    /** Tenant-encrypted staged rows envelope; cleared to NULL once settled. */
    sealedPayload: text('sealed_payload'),
    /** Short client-safe operational error message if the job fails. */
    lastError: text('last_error'),
    startedAt: timestamp('started_at', { withTimezone: true }),
    completedAt: timestamp('completed_at', { withTimezone: true }),
    ...timestamps,
  },
  (table) => [
    index('import_jobs_org_status_idx').on(table.organisationId, table.status),
    index('import_jobs_org_created_idx').on(table.organisationId, table.createdAt.desc()),
  ],
);

export const importJobsRelations = relations(importJobs, ({ one }) => ({
  organisation: one(organisations, {
    fields: [importJobs.organisationId],
    references: [organisations.id],
  }),
  createdBy: one(users, {
    fields: [importJobs.createdByUserId],
    references: [users.id],
  }),
}));
