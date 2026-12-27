import { relations, sql } from 'drizzle-orm';
import { check, date, index, pgTable, text, timestamp } from 'drizzle-orm/pg-core';
import {
  organisationId as organisationIdCol,
  primaryId,
  refId,
  rowVersion,
  timestamps,
} from './_helpers';
import { applications } from './applications';
import { users } from './auth';
import { clients } from './teams';
import { organisations } from './tenancy';

/**
 * Rights requests — a person's privacy request, tracked to a due date (#46).
 *
 * Staff log an access request (APP 12), a correction request (APP 13), a
 * complaint or a withdrawal of consent. A request is about a case, a person
 * record, or a named person with neither. Status moves only when a person moves
 * it; nothing here answers or decides a request.
 *
 * `received_on` and `due_on` are civil dates, so daylight saving cannot shift
 * them. Names, contact details and notes are sealed under the tenant key.
 */
export const rightsRequests = pgTable(
  'rights_requests',
  {
    id: primaryId(),
    organisationId: organisationIdCol().references(() => organisations.id, {
      onDelete: 'cascade',
    }),
    /** access | correction | complaint | consent_withdrawal (app-checked). */
    requestType: text('request_type').notNull(),
    /** received | in_progress | completed | refused | withdrawn (app-checked). */
    status: text('status').notNull().default('received'),
    /** The request is about this case, and is disposed of with it. */
    applicationId: refId('application_id').references(() => applications.id, {
      onDelete: 'cascade',
    }),
    clientId: refId('client_id').references(() => clients.id, { onDelete: 'cascade' }),
    /** Sealed. Set only when neither a case nor a person record is linked. */
    requesterName: text('requester_name'),
    /** Sealed. How to reach the person about this request. */
    requesterContact: text('requester_contact'),
    /** Sealed. What the person asked for. */
    notes: text('notes'),
    receivedOn: date('received_on', { mode: 'string' }).notNull(),
    dueOn: date('due_on', { mode: 'string' }).notNull(),
    /** The due date first set, kept so an extension stays visible. */
    originalDueOn: date('original_due_on', { mode: 'string' }).notNull(),
    /** Coded reason for the latest extension. Earlier ones are in the audit trail. */
    extensionReason: text('extension_reason'),
    /** Sealed. */
    extensionNote: text('extension_note'),
    /** Coded reason, required when the request is refused. */
    refusalReason: text('refusal_reason'),
    /** Sealed. */
    outcomeNote: text('outcome_note'),
    closedAt: timestamp('closed_at', { withTimezone: true }),
    // The register outlives a staff account; the audit trail keeps the actor id.
    recordedByUserId: refId('recorded_by_user_id').references(() => users.id, {
      onDelete: 'set null',
    }),
    closedByUserId: refId('closed_by_user_id').references(() => users.id, {
      onDelete: 'set null',
    }),
    ...rowVersion,
    ...timestamps,
  },
  (table) => [
    index('rights_requests_org_status_due_idx').on(
      table.organisationId,
      table.status,
      table.dueOn,
    ),
    index('rights_requests_org_application_idx').on(
      table.organisationId,
      table.applicationId,
    ),
    index('rights_requests_org_client_idx').on(table.organisationId, table.clientId),
    check(
      'rights_requests_subject_chk',
      sql`${table.applicationId} is not null or ${table.clientId} is not null or ${table.requesterName} is not null`,
    ),
    check(
      'rights_requests_refusal_reason_chk',
      sql`${table.status} <> 'refused' or ${table.refusalReason} is not null`,
    ),
    check('rights_requests_due_on_chk', sql`${table.dueOn} >= ${table.receivedOn}`),
  ],
);

export const rightsRequestsRelations = relations(rightsRequests, ({ one }) => ({
  organisation: one(organisations, {
    fields: [rightsRequests.organisationId],
    references: [organisations.id],
  }),
  application: one(applications, {
    fields: [rightsRequests.applicationId],
    references: [applications.id],
  }),
  client: one(clients, {
    fields: [rightsRequests.clientId],
    references: [clients.id],
  }),
  recordedBy: one(users, {
    fields: [rightsRequests.recordedByUserId],
    references: [users.id],
    relationName: 'rights_request_recorded_by',
  }),
  closedBy: one(users, {
    fields: [rightsRequests.closedByUserId],
    references: [users.id],
    relationName: 'rights_request_closed_by',
  }),
}));
