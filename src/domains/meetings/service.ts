import {
  and,
  asc,
  desc,
  eq,
  gt,
  gte,
  inArray,
  isNull,
  lte,
  ne,
  or,
  sql,
  type SQL,
} from 'drizzle-orm';
import { z } from 'zod';
import {
  applications,
  conflictDeclarations,
  decisions,
  evidence,
  meetingAgendaItems,
  meetingAttendance,
  meetings,
  memberships,
  users,
} from '@/db/schema';
import { currentScope } from '@/db/tenant-db';
import { expectRow } from '@/db/expect-row';
import { recordAudit } from '@/domains/audit/service';
import { isActiveStaff } from '@/domains/memberships/staff';
import { requireTenantContext } from '@/lib/tenancy/context';
import {
  assertDifferentActor,
  hasAny,
  hasPermission,
  requireAny,
  requirePermission,
  subjectFromContext,
} from '@/lib/permissions/check';
import { AuthorizationError } from '@/lib/permissions/errors';
import {
  applyApplicationTransition,
  recordApplicationTransitionAudit,
} from '@/domains/applications';
import { ConcurrencyConflictError } from '@/lib/concurrency/error';
import { ClientSafeError } from '@/lib/http/error-response';
import { logger } from '@/lib/observability/logger';
import { buildIcs, parseIcs, type IcsEvent } from '@/lib/calendar/ics';
import { DEFAULT_EVENT_TIMEZONE, formatEventTime } from '@/domains/calendar/format';
import { notifyMeetingChange } from '@/domains/notifications/dispatch';
import { nextRowVersion } from '@/lib/concurrency/claim';
import {
  openAttendanceRows,
  openConflictRows,
  openMeetingRows,
  sealAttendanceNote,
  sealConflictReason,
  sealMeetingText,
} from '@/lib/encryption/tenant-fields';
import { uuidv7 } from 'uuidv7';
import {
  addAgendaItemSchema,
  attestQuorumSchema,
  bulkAddAgendaItemsSchema,
  createMeetingSchema,
  declareConflictSchema,
  recordAttendanceSchema,
  recordMinutesSchema,
  type AddAgendaItemInput,
  type AttestQuorumInput,
  type BulkAddAgendaItemsInput,
  type CreateMeetingInput,
  type DeclareConflictInput,
  type RecordAttendanceInput,
  type RecordMinutesInput,
  updateMeetingSchema,
  type UpdateMeetingInput,
} from './schemas';

/**
 * Meetings service — tenant-scoped, permission-checked, audited.
 *
 * Scheduling and agenda management, the confidential meeting pack, and conflict
 * declarations. Also the calendar import/export: meetings serialise to RFC 5545
 * `.ics` and can be created from an uploaded `.ics`. None of this determines an
 * application — meetings only organise the human committee process.
 */

export type MeetingRow = typeof meetings.$inferSelect;
export type AgendaItemRow = typeof meetingAgendaItems.$inferSelect;
export type ConflictRow = typeof conflictDeclarations.$inferSelect;
export type AttendanceRow = typeof meetingAttendance.$inferSelect;

/** Agenda row plus the case reference a person needs in order to run the sitting. */
export interface AgendaEntry extends AgendaItemRow {
  reference: string;
  applicationStatus: string;
}

export interface PackDocument {
  id: string;
  fileName: string;
  status: string;
  classification: string | null;
}

export interface PackAgendaEntry extends AgendaEntry {
  documents: PackDocument[];
}

export interface BulkAgendaResult {
  readonly succeeded: readonly string[];
  readonly skipped: ReadonlyArray<{
    readonly id: string;
    readonly reason: 'already_on_agenda' | 'unavailable';
  }>;
  readonly schedulingPending: readonly string[];
}

const uuidSchema = z.uuid();

function isUuid(value: string): boolean {
  return uuidSchema.safeParse(value).success;
}

/** Capabilities that permit reading meetings/agendas. */
const MEETING_READ = [
  'meeting:pack-access',
  'meeting:create',
  'meeting:agenda-manage',
] as const;

/** Who may record quorum and minutes: the people who run the sitting. */
const MEETING_RUN = ['meeting:agenda-manage', 'meeting:create'] as const;

/** A member may attest their own attendance without running the agenda. */
const SELF_ATTENDANCE = [
  'decision:vote',
  'meeting:pack-access',
  'conflict:declare',
] as const;

/** Minutes and the quorum note are sealed under the tenant key at rest. */
async function openMeeting(organisationId: string, row: MeetingRow): Promise<MeetingRow> {
  const [opened] = await openMeetingRows(organisationId, [row]);
  return expectRow(opened, 'meeting');
}

async function loadMeeting(id: string): Promise<MeetingRow | null> {
  if (!isUuid(id)) return null;
  const scope = currentScope();
  const rows = await scope.db
    .select()
    .from(meetings)
    .where(
      scope.where(
        meetings.organisationId,
        eq(meetings.id, id),
        isNull(meetings.deletedAt),
      ),
    )
    .limit(1);
  const owned = scope.assertOwned(rows[0]);
  return owned ? openMeeting(scope.organisationId, owned) : null;
}

async function loadAgendaEntries(meetingId: string): Promise<AgendaEntry[]> {
  const scope = currentScope();
  const rows = await scope.db
    .select({
      item: meetingAgendaItems,
      reference: applications.reference,
      applicationStatus: applications.status,
    })
    .from(meetingAgendaItems)
    .innerJoin(
      applications,
      and(
        eq(applications.id, meetingAgendaItems.applicationId),
        eq(applications.organisationId, scope.organisationId),
      ),
    )
    .where(
      scope.where(
        meetingAgendaItems.organisationId,
        eq(meetingAgendaItems.meetingId, meetingId),
        isNull(applications.deletedAt),
      ),
    )
    .orderBy(asc(meetingAgendaItems.position), asc(meetingAgendaItems.createdAt));

  return rows.map((row) => ({
    ...row.item,
    reference: row.reference,
    applicationStatus: row.applicationStatus,
  }));
}

/** Schedule a committee meeting. */
export async function createMeeting(rawInput: CreateMeetingInput): Promise<MeetingRow> {
  const ctx = requireTenantContext();
  requirePermission(subjectFromContext(ctx), 'meeting:create');

  const input = createMeetingSchema.parse(rawInput);
  const scope = currentScope();
  return scope.db.transaction(async (tx) => {
    const inserted = await tx
      .insert(meetings)
      .values(
        scope.insertValues({
          title: input.title,
          scheduledStart: input.scheduledStart,
          scheduledEnd: input.scheduledEnd ?? null,
          location: input.location ?? null,
          notes: input.notes ?? null,
          createdByUserId: ctx.userId,
          status: 'scheduled',
        }),
      )
      .returning();
    const row = expectRow(inserted[0], 'meeting');

    await recordAudit(
      {
        action: 'meeting.created',
        resourceType: 'meeting',
        resourceId: row.id,
        result: 'success',
        after: { data: { title: row.title }, allow: ['title'] },
      },
      tx,
    );

    return row;
  });
}

/**
 * Cancel a meeting. The record and its agenda are kept, and its cases go back to
 * waiting for a sitting. A meeting that has been held cannot be cancelled.
 * Cancelling again changes nothing, but finishes returning any cases left behind.
 */
export async function cancelMeeting(
  meetingId: string,
): Promise<{ meeting: MeetingRow; casesNotReturned: number }> {
  const ctx = requireTenantContext();
  requirePermission(subjectFromContext(ctx), 'meeting:create');
  if (!isUuid(meetingId)) throw new AuthorizationError('POLICY_DENIED');

  const scope = currentScope();
  const { cancelled, applicationIds, newlyCancelled } = await scope.db.transaction(
    async (tx) => {
      const [existing] = await tx
        .select()
        .from(meetings)
        .where(
          scope.where(
            meetings.organisationId,
            eq(meetings.id, meetingId),
            isNull(meetings.deletedAt),
          ),
        )
        .for('update');
      if (!existing) throw new AuthorizationError('POLICY_DENIED');
      const agenda = await tx
        .select({ applicationId: meetingAgendaItems.applicationId })
        .from(meetingAgendaItems)
        .where(
          scope.where(
            meetingAgendaItems.organisationId,
            eq(meetingAgendaItems.meetingId, meetingId),
          ),
        );
      const applicationIds = agenda.map((item) => item.applicationId);
      if (existing.status === 'cancelled') {
        return { cancelled: existing, applicationIds, newlyCancelled: false };
      }

      await refuseIfHeld(tx, existing, 'cancelled');

      const updated = await tx
        .update(meetings)
        .set({ status: 'cancelled' })
        .where(scope.where(meetings.organisationId, eq(meetings.id, meetingId)))
        .returning();
      const row = expectRow(updated[0], 'meeting');

      await recordAudit(
        {
          action: 'meeting.cancelled',
          resourceType: 'meeting',
          resourceId: meetingId,
          result: 'success',
        },
        tx,
      );

      return { cancelled: row, applicationIds, newlyCancelled: true };
    },
  );
  const casesNotReturned = await returnCasesWithoutASitting(applicationIds);
  if (newlyCancelled) await tellCommittee('cancelled', cancelled);
  const meeting = await openMeeting(scope.organisationId, cancelled);
  return { meeting, casesNotReturned };
}

/** A meeting with minutes or an outcome is a record of something that happened. */
async function refuseIfHeld(
  tx: Tx,
  meeting: MeetingRow,
  change: 'cancelled' | 'changed',
): Promise<void> {
  const outcomes = await tx.$count(
    decisions,
    currentScope().where(
      decisions.organisationId,
      eq(decisions.meetingId, meeting.id),
      eq(decisions.status, 'finalised'),
      isNull(decisions.deletedAt),
    ),
  );
  if (meeting.minutesRecordedAt || outcomes > 0) {
    throw new ClientSafeError(
      409,
      'MEETING_HELD',
      `This meeting has minutes or a recorded outcome, so it cannot be ${change}.`,
    );
  }
}

/** Let the committee know, unless the meeting is already in the past. */
async function tellCommittee(
  kind: 'cancelled' | 'changed',
  meeting: MeetingRow,
): Promise<void> {
  if (meeting.scheduledStart.getTime() < Date.now()) return;
  const ctx = requireTenantContext();
  await notifyMeetingChange({
    organisationId: ctx.organisationId,
    correlationId: ctx.correlationId,
    change: {
      kind,
      meetingId: meeting.id,
      actorUserId: ctx.userId,
      when: formatEventTime(meeting.scheduledStart, DEFAULT_EVENT_TIMEZONE),
      location: meeting.location,
    },
  });
}

/**
 * Change a meeting's title, time or place. Refused if it has been cancelled or
 * held, or if someone else changed the same thing since the person opened it. The
 * committee is told when the time or place changes, but not for a new title.
 */
export async function updateMeeting(
  meetingId: string,
  rawInput: UpdateMeetingInput,
): Promise<MeetingRow> {
  const ctx = requireTenantContext();
  requirePermission(subjectFromContext(ctx), 'meeting:create');
  if (!isUuid(meetingId)) throw new AuthorizationError('POLICY_DENIED');
  const { expected = {}, ...input } = updateMeetingSchema.parse(rawInput);

  const scope = currentScope();
  const { saved, moved } = await scope.db.transaction(async (tx) => {
    const [existing] = await tx
      .select()
      .from(meetings)
      .where(
        scope.where(
          meetings.organisationId,
          eq(meetings.id, meetingId),
          isNull(meetings.deletedAt),
          ne(meetings.status, 'cancelled'),
        ),
      )
      .for('update');
    if (!existing) throw new AuthorizationError('POLICY_DENIED');
    await refuseIfHeld(tx, existing, 'changed');

    const fields = ['title', 'scheduledStart', 'scheduledEnd', 'location'] as const;
    const same = (a: unknown, b: unknown) =>
      a instanceof Date && b instanceof Date ? a.getTime() === b.getTime() : a === b;
    if (
      fields.some(
        (field) =>
          expected[field] !== undefined && !same(expected[field], existing[field]),
      )
    ) {
      throw new ConcurrencyConflictError(
        'Someone else changed this meeting after you opened it.',
      );
    }

    const next = {
      title: input.title ?? existing.title,
      scheduledStart: input.scheduledStart ?? existing.scheduledStart,
      scheduledEnd:
        input.scheduledEnd !== undefined ? input.scheduledEnd : existing.scheduledEnd,
      location: input.location !== undefined ? input.location || null : existing.location,
    };
    if (next.scheduledEnd && next.scheduledEnd <= next.scheduledStart) {
      throw new z.ZodError([
        {
          code: 'custom',
          path: ['scheduledEnd'],
          message: 'The meeting must end after it starts.',
        },
      ]);
    }
    const changed = fields.filter((field) => !same(next[field], existing[field]));
    if (changed.length === 0) return { saved: existing, moved: false };

    const updated = await tx
      .update(meetings)
      .set(next)
      .where(scope.where(meetings.organisationId, eq(meetings.id, meetingId)))
      .returning();
    const row = expectRow(updated[0], 'meeting');
    await recordAudit(
      {
        action: 'meeting.updated',
        resourceType: 'meeting',
        resourceId: meetingId,
        result: 'success',
        after: { data: { changed }, allow: ['changed'] },
      },
      tx,
    );
    return { saved: row, moved: changed.some((field) => field !== 'title') };
  });
  if (moved) await tellCommittee('changed', saved);
  return openMeeting(scope.organisationId, saved);
}

/** A sitting that began longer ago than this will not hear a case now. */
const SITTING_OVER_AFTER_MS = 24 * 3_600_000;

type Tx = Parameters<
  Parameters<ReturnType<typeof currentScope>['db']['transaction']>[0]
>[0];

/**
 * Whether a meeting can still take cases. Holds it until the transaction ends, so
 * it cannot be cancelled between this check and the change that relies on it.
 */
async function holdOpenMeeting(tx: Tx, meetingId: string): Promise<boolean> {
  const scope = currentScope();
  const [meeting] = await tx
    .select({ status: meetings.status })
    .from(meetings)
    .where(
      scope.where(
        meetings.organisationId,
        eq(meetings.id, meetingId),
        isNull(meetings.deletedAt),
      ),
    )
    .for('share');
  return meeting !== undefined && meeting.status !== 'cancelled';
}

/** Holds a case and says where it is up to. */
async function holdCase(tx: Tx, applicationId: string): Promise<string | undefined> {
  const scope = currentScope();
  const [row] = await tx
    .select({ status: applications.status })
    .from(applications)
    .where(
      scope.where(
        applications.organisationId,
        eq(applications.id, applicationId),
        isNull(applications.deletedAt),
      ),
    )
    .for('update');
  return row?.status;
}

/**
 * Move a case that has just gone on an agenda into the committee stage. Only from
 * `ready_for_committee`, and only while the meeting is still going ahead. In any
 * other state the agenda item stays and the case is left as it is.
 */
async function scheduleForSitting(
  meetingId: string,
  applicationId: string,
): Promise<void> {
  await currentScope().db.transaction(async (tx) => {
    if (!(await holdOpenMeeting(tx, meetingId))) return;
    if ((await holdCase(tx, applicationId)) !== 'ready_for_committee') {
      logger.debug(
        { applicationId, meetingId },
        'agenda add: application not in a schedulable state — leaving status unchanged',
      );
      return;
    }
    const applied = await applyApplicationTransition(
      tx,
      applicationId,
      'schedule_committee',
    );
    await recordApplicationTransitionAudit('schedule_committee', applied, tx);
  });
}

/**
 * Cases reach the committee stage by going on an agenda. When one has no sitting
 * left to be heard at, it goes back to being ready for the committee, so it is
 * seen and rescheduled. One with a vote open stays where it is.
 *
 * Runs after the change it follows. A failure is logged and counted, not thrown:
 * the meeting or agenda has already changed, and the case can still go on another
 * agenda. Returns how many failed.
 */
async function returnCasesWithoutASitting(
  applicationIds: readonly string[],
): Promise<number> {
  let failed = 0;
  for (const applicationId of applicationIds) {
    try {
      await returnCaseWithoutASitting(applicationId);
    } catch (error) {
      failed += 1;
      logger.error({ applicationId, err: error }, 'case not returned from committee');
    }
  }
  return failed;
}

async function returnCaseWithoutASitting(applicationId: string): Promise<void> {
  const scope = currentScope();
  const stillSitting = new Date(Date.now() - SITTING_OVER_AFTER_MS);
  await scope.db.transaction(async (tx) => {
    // Held first. A case going on another agenda now either has its item seen
    // below, or waits here and is scheduled again afterwards.
    if ((await holdCase(tx, applicationId)) !== 'in_committee') return;
    const [sitting] = await tx
      .select({ id: meetingAgendaItems.id })
      .from(meetingAgendaItems)
      .innerJoin(meetings, eq(meetings.id, meetingAgendaItems.meetingId))
      .where(
        scope.where(
          meetingAgendaItems.organisationId,
          eq(meetingAgendaItems.applicationId, applicationId),
          ne(meetings.status, 'cancelled'),
          isNull(meetings.deletedAt),
          gt(meetings.scheduledStart, stillSitting),
        ),
      )
      .limit(1);
    if (sitting) return;
    const [vote] = await tx
      .select({ id: decisions.id })
      .from(decisions)
      .where(
        scope.where(
          decisions.organisationId,
          eq(decisions.applicationId, applicationId),
          eq(decisions.status, 'proposed'),
          isNull(decisions.deletedAt),
        ),
      )
      .limit(1);
    if (vote) return;
    const applied = await applyApplicationTransition(
      tx,
      applicationId,
      'unschedule_committee',
    );
    await recordApplicationTransitionAudit('unschedule_committee', applied, tx);
  });
}

/** One meeting the actor may read. Missing and out-of-tenant look the same. */
export async function getMeeting(meetingId: string): Promise<MeetingRow> {
  const ctx = requireTenantContext();
  requireAny(subjectFromContext(ctx), MEETING_READ);
  const meeting = await loadMeeting(meetingId);
  if (!meeting) throw new AuthorizationError('POLICY_DENIED');
  return meeting;
}

/** List meetings in the tenant (for the calendar view). */
export async function listMeetings(): Promise<MeetingRow[]> {
  const ctx = requireTenantContext();
  requireAny(subjectFromContext(ctx), MEETING_READ);

  const scope = currentScope();
  const rows = await scope.db
    .select()
    .from(meetings)
    .where(scope.where(meetings.organisationId, isNull(meetings.deletedAt)))
    .orderBy(asc(meetings.scheduledStart));
  return openMeetingRows(scope.organisationId, rows);
}

/** Add an application to a meeting's agenda. */
export async function addAgendaItem(
  meetingId: string,
  rawInput: AddAgendaItemInput,
): Promise<AgendaItemRow> {
  const ctx = requireTenantContext();
  requirePermission(subjectFromContext(ctx), 'meeting:agenda-manage');

  const input = addAgendaItemSchema.parse(rawInput);
  const meeting = await loadMeeting(meetingId);
  // A case put on a cancelled meeting would wait for a sitting that never comes.
  if (!meeting || meeting.status === 'cancelled') {
    throw new AuthorizationError('POLICY_DENIED');
  }

  const scope = currentScope();
  const ownedApp = await scope.db
    .select({ id: applications.id, organisationId: applications.organisationId })
    .from(applications)
    .where(
      scope.where(
        applications.organisationId,
        eq(applications.id, input.applicationId),
        isNull(applications.deletedAt),
      ),
    )
    .limit(1);
  if (!scope.assertOwned(ownedApp[0])) {
    throw new AuthorizationError('POLICY_DENIED');
  }

  const existing = await scope.db
    .select({ id: meetingAgendaItems.id })
    .from(meetingAgendaItems)
    .where(
      scope.where(
        meetingAgendaItems.organisationId,
        eq(meetingAgendaItems.meetingId, meetingId),
        eq(meetingAgendaItems.applicationId, input.applicationId),
      ),
    )
    .limit(1);
  if (existing[0]) {
    throw new AuthorizationError('POLICY_DENIED', 'That case is already on the agenda.');
  }

  let position = input.position;
  if (position === undefined) {
    const last = await scope.db
      .select({ position: meetingAgendaItems.position })
      .from(meetingAgendaItems)
      .where(
        scope.where(
          meetingAgendaItems.organisationId,
          eq(meetingAgendaItems.meetingId, meetingId),
        ),
      )
      .orderBy(desc(meetingAgendaItems.position))
      .limit(1);
    position = last[0] ? last[0].position + 1 : 0;
  }

  const row = await scope.db.transaction(async (tx) => {
    if (!(await holdOpenMeeting(tx, meetingId))) {
      throw new AuthorizationError('POLICY_DENIED');
    }
    const inserted = await tx
      .insert(meetingAgendaItems)
      .values(
        scope.insertValues({
          meetingId,
          applicationId: input.applicationId,
          position,
          notes: input.notes ?? null,
        }),
      )
      .returning();
    const insertedRow = expectRow(inserted[0], 'agenda item');

    await recordAudit(
      {
        action: 'meeting.agenda_changed',
        resourceType: 'agenda_item',
        resourceId: insertedRow.id,
        result: 'success',
        after: {
          data: { meetingId, applicationId: input.applicationId },
          allow: ['meetingId', 'applicationId'],
        },
      },
      tx,
    );
    return insertedRow;
  });

  // Placing a matter on the agenda advances it into the committee stage. A lost
  // race means another request already moved it. The agenda item stays.
  try {
    await scheduleForSitting(meetingId, input.applicationId);
  } catch (error) {
    if (!(error instanceof ConcurrencyConflictError)) throw error;
  }

  return row;
}

/**
 * Bulk-add up to 50 live tenant applications to a committee meeting agenda.
 * Administrative scheduling helper only — never decides or evaluates cases.
 */
export async function bulkAddAgendaItems(
  meetingId: string,
  rawInput: BulkAddAgendaItemsInput,
): Promise<BulkAgendaResult> {
  const ctx = requireTenantContext();
  requirePermission(subjectFromContext(ctx), 'meeting:agenda-manage');

  const input = bulkAddAgendaItemsSchema.parse(rawInput);
  const meeting = await loadMeeting(meetingId);
  if (!meeting || meeting.status === 'cancelled') {
    throw new AuthorizationError('POLICY_DENIED');
  }

  const uniqueIds = [...new Set(input.applicationIds)];
  const scope = currentScope();
  const ownedApps = await scope.db
    .select({
      id: applications.id,
      organisationId: applications.organisationId,
      status: applications.status,
    })
    .from(applications)
    .where(
      scope.where(
        applications.organisationId,
        inArray(applications.id, uniqueIds),
        isNull(applications.deletedAt),
      ),
    );
  const foundSet = new Set<string>();
  const statusById = new Map<string, string>();
  for (const app of ownedApps) {
    const owned = scope.assertOwned(app);
    if (owned) {
      foundSet.add(owned.id);
      statusById.set(owned.id, owned.status);
    }
  }

  const foundIds = uniqueIds.filter((id) => foundSet.has(id));
  const skipped: Array<{ id: string; reason: 'already_on_agenda' | 'unavailable' }> =
    uniqueIds
      .filter((id) => !foundSet.has(id))
      .map((id) => ({ id, reason: 'unavailable' }));

  if (foundIds.length === 0) {
    return { succeeded: [], skipped, schedulingPending: [] };
  }

  const existingRows = await scope.db
    .select({ applicationId: meetingAgendaItems.applicationId })
    .from(meetingAgendaItems)
    .where(
      scope.where(
        meetingAgendaItems.organisationId,
        eq(meetingAgendaItems.meetingId, meetingId),
        inArray(meetingAgendaItems.applicationId, foundIds),
      ),
    );

  const existingSet = new Set(existingRows.map((row) => row.applicationId));
  const toAdd: string[] = [];
  for (const id of foundIds) {
    if (existingSet.has(id)) {
      skipped.push({ id, reason: 'already_on_agenda' });
    } else {
      toAdd.push(id);
    }
  }

  const succeeded: string[] = [];
  if (toAdd.length > 0) {
    const insertedRows = await scope.db.transaction(async (tx) => {
      if (!(await holdOpenMeeting(tx, meetingId))) {
        throw new AuthorizationError('POLICY_DENIED');
      }
      const lastRows = await tx
        .select({ position: meetingAgendaItems.position })
        .from(meetingAgendaItems)
        .where(
          scope.where(
            meetingAgendaItems.organisationId,
            eq(meetingAgendaItems.meetingId, meetingId),
          ),
        )
        .orderBy(desc(meetingAgendaItems.position))
        .limit(1);
      const startPosition = lastRows[0] ? lastRows[0].position + 1 : 0;
      const inserted = await tx
        .insert(meetingAgendaItems)
        .values(
          toAdd.map((applicationId, index) =>
            scope.insertValues({
              meetingId,
              applicationId,
              position: startPosition + index,
              notes: input.notes ?? null,
            }),
          ),
        )
        .onConflictDoNothing({
          target: [meetingAgendaItems.meetingId, meetingAgendaItems.applicationId],
        })
        .returning();

      for (const insertedRow of inserted) {
        await recordAudit(
          {
            action: 'meeting.agenda_changed',
            resourceType: 'agenda_item',
            resourceId: insertedRow.id,
            result: 'success',
            after: {
              data: { meetingId, applicationId: insertedRow.applicationId },
              allow: ['meetingId', 'applicationId'],
            },
          },
          tx,
        );
      }
      return inserted;
    });

    const insertedSet = new Set(insertedRows.map((row) => row.applicationId));
    for (const id of toAdd) {
      if (insertedSet.has(id)) {
        succeeded.push(id);
      } else {
        skipped.push({ id, reason: 'already_on_agenda' });
      }
    }
  }

  // Advance newly added items — plus any already-on-agenda items still waiting
  // in `ready_for_committee` (e.g. a retry after a transient DB error) — into
  // committee review. Never abort remaining items or hide committed additions
  // if one transition fails unexpectedly.
  const toSchedule = [
    ...succeeded,
    ...skipped
      .filter(
        (item) =>
          item.reason === 'already_on_agenda' &&
          statusById.get(item.id) === 'ready_for_committee',
      )
      .map((item) => item.id),
  ];
  const schedulingPending: string[] = [];

  for (const applicationId of toSchedule) {
    try {
      await scheduleForSitting(meetingId, applicationId);
    } catch (error) {
      // Another request has just moved it on.
      if (error instanceof ConcurrencyConflictError) continue;
      schedulingPending.push(applicationId);
      logger.warn(
        { applicationId, meetingId, err: error },
        'bulk agenda add: scheduling transition failed after agenda item committed',
      );
    }
  }

  return { succeeded, skipped, schedulingPending };
}

/**
 * Remove an application from a meeting's agenda. If it has no other sitting, it
 * goes back to being ready for the committee.
 */
export async function removeAgendaItem(
  itemId: string,
): Promise<{ casesNotReturned: number }> {
  const ctx = requireTenantContext();
  requirePermission(subjectFromContext(ctx), 'meeting:agenda-manage');
  if (!isUuid(itemId)) throw new AuthorizationError('POLICY_DENIED');

  const scope = currentScope();
  const applicationId = await scope.db.transaction(async (tx) => {
    const [item] = await tx
      .select({ meetingId: meetingAgendaItems.meetingId })
      .from(meetingAgendaItems)
      .where(
        scope.where(meetingAgendaItems.organisationId, eq(meetingAgendaItems.id, itemId)),
      );
    // The agenda of a cancelled meeting is kept as a record.
    if (!item || !(await holdOpenMeeting(tx, item.meetingId))) {
      throw new AuthorizationError('POLICY_DENIED');
    }
    const deleted = await tx
      .delete(meetingAgendaItems)
      .where(
        scope.where(meetingAgendaItems.organisationId, eq(meetingAgendaItems.id, itemId)),
      )
      .returning({ applicationId: meetingAgendaItems.applicationId });
    const [removed] = deleted;
    if (!removed) throw new AuthorizationError('POLICY_DENIED');

    await recordAudit(
      {
        action: 'meeting.agenda_changed',
        resourceType: 'agenda_item',
        resourceId: itemId,
        result: 'success',
      },
      tx,
    );
    return removed.applicationId;
  });
  return { casesNotReturned: await returnCasesWithoutASitting([applicationId]) };
}

/**
 * The confidential meeting pack: the sitting, its ordered agenda, case
 * references, and document names. Evidence bytes stay behind the download
 * permission. Viewing and refusal are both audited.
 */
export async function getMeetingPack(
  meetingId: string,
): Promise<{ meeting: MeetingRow; agenda: PackAgendaEntry[] }> {
  const ctx = requireTenantContext();
  const subject = subjectFromContext(ctx);
  if (!hasPermission(subject, 'meeting:pack-access')) {
    await recordAudit({
      action: 'meeting_pack.viewed',
      resourceType: 'meeting_pack',
      resourceId: meetingId,
      result: 'denied',
    });
    throw new AuthorizationError('PERMISSION_DENIED');
  }

  const meeting = await loadMeeting(meetingId);
  if (!meeting) throw new AuthorizationError('POLICY_DENIED');

  const agenda = await loadAgendaEntries(meetingId);
  const applicationIds = agenda.map((item) => item.applicationId);
  const scope = currentScope();
  const documents =
    applicationIds.length === 0
      ? []
      : await scope.db
          .select({
            id: evidence.id,
            applicationId: evidence.applicationId,
            fileName: evidence.fileName,
            status: evidence.status,
            classification: evidence.classification,
          })
          .from(evidence)
          .where(
            scope.where(
              evidence.organisationId,
              inArray(evidence.applicationId, applicationIds),
              isNull(evidence.deletedAt),
            ),
          )
          .orderBy(asc(evidence.createdAt));

  const byApplication = new Map<string, PackDocument[]>();
  for (const document of documents) {
    if (!document.applicationId) continue;
    const list = byApplication.get(document.applicationId) ?? [];
    list.push({
      id: document.id,
      fileName: document.fileName,
      status: document.status,
      classification: document.classification,
    });
    byApplication.set(document.applicationId, list);
  }

  await recordAudit({
    action: 'meeting_pack.viewed',
    resourceType: 'meeting_pack',
    resourceId: meetingId,
    result: 'success',
  });

  return {
    meeting,
    agenda: agenda.map((item) => ({
      ...item,
      documents: byApplication.get(item.applicationId) ?? [],
    })),
  };
}

/** Declare a conflict of interest on an application (optionally a meeting). */
export async function declareConflict(
  rawInput: DeclareConflictInput,
): Promise<ConflictRow> {
  const ctx = requireTenantContext();
  requirePermission(subjectFromContext(ctx), 'conflict:declare');

  const input = declareConflictSchema.parse(rawInput);
  const scope = currentScope();
  const [ownedApp] = await scope.db
    .select({ id: applications.id, organisationId: applications.organisationId })
    .from(applications)
    .where(
      scope.where(
        applications.organisationId,
        eq(applications.id, input.applicationId),
        isNull(applications.deletedAt),
      ),
    )
    .limit(1);
  if (!scope.assertOwned(ownedApp)) {
    throw new AuthorizationError('POLICY_DENIED');
  }
  if (input.meetingId) {
    const meeting = await loadMeeting(input.meetingId);
    if (!meeting) throw new AuthorizationError('POLICY_DENIED');
  }
  const id = uuidv7();
  const reason = await sealConflictReason(scope.organisationId, id, input.reason ?? null);
  const declared = await scope.db.transaction(async (tx) => {
    const inserted = await tx
      .insert(conflictDeclarations)
      .values(
        scope.insertValues({
          id,
          applicationId: input.applicationId,
          meetingId: input.meetingId ?? null,
          declaredByUserId: ctx.userId,
          reason,
          status: 'declared',
        }),
      )
      .returning();
    const row = expectRow(inserted[0], 'conflict declaration');

    await recordAudit(
      {
        action: 'conflict.declared',
        resourceType: 'conflict',
        resourceId: row.id,
        result: 'success',
        after: { data: { applicationId: input.applicationId }, allow: ['applicationId'] },
      },
      tx,
    );

    return row;
  });
  const [opened] = await openConflictRows(scope.organisationId, [declared]);
  return expectRow(opened, 'conflict declaration');
}

/** Clear a previously declared conflict (agenda managers, different actor). */
export async function clearConflict(conflictId: string): Promise<ConflictRow> {
  const ctx = requireTenantContext();
  requirePermission(subjectFromContext(ctx), 'meeting:agenda-manage');
  if (!isUuid(conflictId)) throw new AuthorizationError('POLICY_DENIED');

  const scope = currentScope();
  const existingRows = await scope.db
    .select()
    .from(conflictDeclarations)
    .where(
      scope.where(
        conflictDeclarations.organisationId,
        eq(conflictDeclarations.id, conflictId),
      ),
    )
    .limit(1);
  const existing = scope.assertOwned(existingRows[0]);
  if (!existing) throw new AuthorizationError('POLICY_DENIED');

  // Already cleared: keep who cleared it, and when, without writing again.
  if (existing.status === 'cleared') {
    const [opened] = await openConflictRows(scope.organisationId, [existing]);
    return expectRow(opened, 'conflict declaration');
  }

  // Separation of duties: an actor cannot clear their own declared conflict.
  try {
    assertDifferentActor(ctx.userId, existing.declaredByUserId);
  } catch (error) {
    if (error instanceof AuthorizationError && error.code === 'SEPARATION_OF_DUTIES') {
      await recordAudit({
        action: 'conflict.cleared',
        resourceType: 'conflict',
        resourceId: conflictId,
        result: 'denied',
        reason: 'conflict.separation_of_duties',
      });
    }
    throw error;
  }

  const cleared = await scope.db.transaction(async (tx) => {
    const updated = await tx
      .update(conflictDeclarations)
      .set({ status: 'cleared', clearedByUserId: ctx.userId, clearedAt: new Date() })
      .where(
        scope.where(
          conflictDeclarations.organisationId,
          eq(conflictDeclarations.id, conflictId),
          ne(conflictDeclarations.status, 'cleared'),
        ),
      )
      .returning();
    const row = updated[0];
    if (!row) {
      // Concurrently cleared by another actor: keep who first cleared it.
      const [earlier] = await tx
        .select()
        .from(conflictDeclarations)
        .where(
          scope.where(
            conflictDeclarations.organisationId,
            eq(conflictDeclarations.id, conflictId),
          ),
        )
        .limit(1);
      if (!earlier) throw new AuthorizationError('POLICY_DENIED');
      return earlier;
    }

    await recordAudit(
      {
        action: 'conflict.cleared',
        resourceType: 'conflict',
        resourceId: conflictId,
        result: 'success',
      },
      tx,
    );

    return row;
  });
  const [opened] = await openConflictRows(scope.organisationId, [cleared]);
  return expectRow(opened, 'conflict declaration');
}

/* ---------------------------------------------------------------------------
 * Calendar import / export (RFC 5545 .ics)
 * ------------------------------------------------------------------------- */

/** Marks a calendar event as one of our own meetings, by id. */
const EXPORTED_UID_SUFFIX = '@blakpath';

/** Map a meeting row to a calendar event. */
function meetingToIcsEvent(meeting: MeetingRow): IcsEvent {
  return {
    uid: `${meeting.id}${EXPORTED_UID_SUFFIX}`,
    start: meeting.scheduledStart,
    ...(meeting.scheduledEnd ? { end: meeting.scheduledEnd } : {}),
    summary: meeting.title,
    description: meeting.notes,
    location: meeting.location,
    status: meeting.status === 'cancelled' ? 'CANCELLED' : 'CONFIRMED',
    categories: ['Committee meeting'],
  };
}

/** Export the tenant's meetings as an RFC 5545 `.ics` document. */
export async function exportMeetingsIcs(now: Date): Promise<string> {
  const rows = await listMeetings(); // enforces read permission
  return buildIcs({
    events: rows.map(meetingToIcsEvent),
    calendarName: 'BlakPath Committee Meetings',
    now,
  });
}

export interface MeetingImportResult {
  created: number;
  /** Left out because the meeting is already here, or is in the file twice. */
  alreadyHere: number;
  /** Left out because the file marks them cancelled. */
  cancelled: number;
  /** Left out because the start time or its time zone could not be read. */
  unreadable: number;
  /** Of those created, how many repeat. Only the first date is imported. */
  repeating: number;
}

/**
 * Create meetings from an uploaded `.ics`. Each VEVENT that is going ahead and has
 * a readable start becomes a scheduled meeting. Everything left out is counted, so
 * the person importing can check it. All or nothing: a failure saves none.
 *
 * Importing a file again adds only what is new. A meeting is already here if it
 * was exported from here, or has the same title, start and location. One that was
 * cancelled here counts too, so an import does not bring it back.
 * Requires `meeting:create`.
 */
export async function importMeetingsFromIcs(
  icsText: string,
): Promise<MeetingImportResult> {
  const ctx = requireTenantContext();
  requirePermission(subjectFromContext(ctx), 'meeting:create');

  const { events, unreadable } = parseIcs(icsText, {
    defaultTimeZone: DEFAULT_EVENT_TIMEZONE,
  });
  const going = events.filter((event) => event.status !== 'CANCELLED');

  const scope = currentScope();
  const added = await scope.db.transaction(async (tx) => {
    // One import at a time, so pressing the button twice does not add both.
    const lockName = `meeting-import:${scope.organisationId}`;
    await tx.execute(sql`select pg_advisory_xact_lock(hashtextextended(${lockName}, 0))`);
    const fresh = await leaveOutKnownMeetings(tx, going);

    for (const event of fresh) {
      const inserted = await tx
        .insert(meetings)
        .values(
          scope.insertValues({
            title: importedTitle(event),
            scheduledStart: event.start,
            scheduledEnd: event.end ?? null,
            location: event.location ?? null,
            notes: event.description ?? null,
            createdByUserId: ctx.userId,
            status: 'scheduled',
          }),
        )
        .returning();
      const row = expectRow(inserted[0], 'meeting');
      await recordAudit(
        {
          action: 'meeting.created',
          resourceType: 'meeting',
          resourceId: row.id,
          result: 'success',
          reason: 'meeting.imported',
          after: { data: { title: row.title }, allow: ['title'] },
        },
        tx,
      );
    }
    return fresh;
  });

  return {
    created: added.length,
    alreadyHere: going.length - added.length,
    cancelled: events.length - going.length,
    unreadable,
    repeating: added.filter((event) => event.rrule).length,
  };
}

type ParsedEvent = ReturnType<typeof parseIcs>['events'][number];

function importedTitle(event: ParsedEvent): string {
  return event.summary || 'Imported meeting';
}

/** The events that are not meetings here yet. Call with the import lock held. */
async function leaveOutKnownMeetings(
  tx: Parameters<Parameters<ReturnType<typeof currentScope>['db']['transaction']>[0]>[0],
  events: readonly ParsedEvent[],
): Promise<ParsedEvent[]> {
  if (events.length === 0) return [];
  const exportedId = (event: ParsedEvent): string | null => {
    if (!event.uid?.endsWith(EXPORTED_UID_SUFFIX)) return null;
    const id = event.uid.slice(0, -EXPORTED_UID_SUFFIX.length);
    return isUuid(id) ? id.toLowerCase() : null;
  };
  const sameMeeting = (title: string, start: Date, location: string | null | undefined) =>
    JSON.stringify([title, start.getTime(), location ?? null]);

  const ids = events.map(exportedId).filter((id) => id !== null);
  const starts = events.map((event) => event.start.getTime());
  const earliest = starts.reduce((a, b) => Math.min(a, b));
  const latest = starts.reduce((a, b) => Math.max(a, b));
  const scope = currentScope();
  const known = await tx
    .select({
      id: meetings.id,
      title: meetings.title,
      start: meetings.scheduledStart,
      location: meetings.location,
    })
    .from(meetings)
    .where(
      scope.where(
        meetings.organisationId,
        isNull(meetings.deletedAt),
        or(
          and(
            gte(meetings.scheduledStart, new Date(earliest)),
            lte(meetings.scheduledStart, new Date(latest)),
          ),
          ids.length > 0 ? inArray(meetings.id, ids) : undefined,
        ),
      ),
    );

  const knownIds = new Set(known.map((row) => row.id));
  const seen = new Set(
    known.map((row) => sameMeeting(row.title, row.start, row.location)),
  );
  return events.filter((event) => {
    const id = exportedId(event);
    if (id && knownIds.has(id)) return false;
    const key = sameMeeting(importedTitle(event), event.start, event.location);
    if (seen.has(key)) return false;
    seen.add(key);
    return true;
  });
}

/** List a meeting's agenda in sitting order, with case references. */
export async function listAgenda(meetingId: string): Promise<AgendaEntry[]> {
  const ctx = requireTenantContext();
  requireAny(subjectFromContext(ctx), MEETING_READ);
  const meeting = await loadMeeting(meetingId);
  if (!meeting) throw new AuthorizationError('POLICY_DENIED');
  return loadAgendaEntries(meetingId);
}

/** Meetings still on the books whose agenda contains this case. */
export async function listMeetingsForApplication(
  applicationId: string,
): Promise<Array<{ id: string; title: string; scheduledStart: Date }>> {
  const ctx = requireTenantContext();
  requireAny(subjectFromContext(ctx), [
    ...MEETING_READ,
    'decision:propose',
    'decision:vote',
    'decision:finalise',
  ]);
  const scope = currentScope();
  return scope.db
    .select({
      id: meetings.id,
      title: meetings.title,
      scheduledStart: meetings.scheduledStart,
    })
    .from(meetingAgendaItems)
    .innerJoin(meetings, eq(meetings.id, meetingAgendaItems.meetingId))
    .where(
      scope.where(
        meetingAgendaItems.organisationId,
        eq(meetingAgendaItems.applicationId, applicationId),
        isNull(meetings.deletedAt),
        ne(meetings.status, 'cancelled'),
      ),
    )
    .orderBy(asc(meetings.scheduledStart));
}

/** Conflicts that keep someone out of a case on this sitting. */
export async function listMeetingConflicts(meetingId: string): Promise<ConflictRow[]> {
  const ctx = requireTenantContext();
  requireAny(subjectFromContext(ctx), MEETING_READ);
  const meeting = await loadMeeting(meetingId);
  if (!meeting) throw new AuthorizationError('POLICY_DENIED');

  const agenda = await loadAgendaEntries(meetingId);
  const applicationIds = agenda.map((item) => item.applicationId);
  const scope = currentScope();
  const rows = await scope.db
    .select()
    .from(conflictDeclarations)
    .where(
      scope.where(
        conflictDeclarations.organisationId,
        applicationIds.length > 0
          ? inArray(conflictDeclarations.applicationId, applicationIds)
          : eq(conflictDeclarations.meetingId, meetingId),
      ),
    )
    .orderBy(desc(conflictDeclarations.createdAt));
  return openConflictRows(scope.organisationId, rows);
}

/**
 * Staff who may have been in the room, and anyone already recorded for this
 * meeting even if they have since left. Applicants are never listed.
 */
export async function listMeetingRoster(
  meetingId: string,
): Promise<Array<{ userId: string; name: string }>> {
  const ctx = requireTenantContext();
  requireAny(subjectFromContext(ctx), MEETING_READ);
  if (!(await loadMeeting(meetingId))) throw new AuthorizationError('POLICY_DENIED');
  const scope = currentScope();
  return scope.db
    .select({ userId: users.id, name: users.name })
    .from(memberships)
    .innerJoin(users, eq(users.id, memberships.userId))
    .where(
      scope.where(
        memberships.organisationId,
        or(
          isActiveStaff(),
          inArray(
            memberships.userId,
            scope.db
              .select({ userId: meetingAttendance.userId })
              .from(meetingAttendance)
              .where(
                scope.where(
                  meetingAttendance.organisationId,
                  eq(meetingAttendance.meetingId, meetingId),
                ),
              ),
          ),
        ),
      ),
    )
    .orderBy(asc(users.name));
}

/** Attendance already attested for this meeting. */
export async function listAttendance(meetingId: string): Promise<AttendanceRow[]> {
  const ctx = requireTenantContext();
  requireAny(subjectFromContext(ctx), MEETING_READ);
  const meeting = await loadMeeting(meetingId);
  if (!meeting) throw new AuthorizationError('POLICY_DENIED');
  const scope = currentScope();
  const rows = await scope.db
    .select()
    .from(meetingAttendance)
    .where(
      scope.where(
        meetingAttendance.organisationId,
        eq(meetingAttendance.meetingId, meetingId),
      ),
    )
    .orderBy(asc(meetingAttendance.createdAt));
  return openAttendanceRows(scope.organisationId, rows);
}

/**
 * Record that a member was present or absent. Agenda managers may record
 * anyone; a member may attest only themselves. Nothing here is counted into
 * quorum. The note is sealed under the tenant key.
 */
export async function recordAttendance(
  meetingId: string,
  rawInput: RecordAttendanceInput,
): Promise<AttendanceRow> {
  const ctx = requireTenantContext();
  const subject = subjectFromContext(ctx);
  requireAny(subject, [...MEETING_RUN, ...SELF_ATTENDANCE]);
  const input = recordAttendanceSchema.parse(rawInput);
  const managing = hasAny(subject, MEETING_RUN);
  const self = input.userId === ctx.userId && hasAny(subject, SELF_ATTENDANCE);
  if (!managing && !self) {
    throw new AuthorizationError('PERMISSION_DENIED');
  }

  const meeting = await loadMeeting(meetingId);
  if (!meeting) throw new AuthorizationError('POLICY_DENIED');

  const scope = currentScope();
  const member = await scope.db
    .select({ userId: memberships.userId })
    .from(memberships)
    .where(
      and(
        eq(memberships.organisationId, scope.organisationId),
        eq(memberships.userId, input.userId),
        eq(memberships.status, 'active'),
      ),
    )
    .limit(1);
  if (!member[0]) throw new AuthorizationError('POLICY_DENIED');

  const note = input.note ?? null;
  const candidateId = uuidv7();
  const candidateNote = await sealAttendanceNote(scope.organisationId, candidateId, note);
  const saved = await scope.db.transaction(async (tx) => {
    // The note is bound to its row id, so an existing row is updated in place
    // and re-sealed under its own id rather than overwritten by an upsert.
    const inserted = await tx
      .insert(meetingAttendance)
      .values(
        scope.insertValues({
          id: candidateId,
          meetingId,
          userId: input.userId,
          present: input.present,
          note: candidateNote,
          attestedByUserId: ctx.userId,
        }),
      )
      .onConflictDoNothing({
        target: [meetingAttendance.meetingId, meetingAttendance.userId],
      })
      .returning();
    let row = inserted[0];
    if (!row) {
      const existing = await tx
        .select({ id: meetingAttendance.id })
        .from(meetingAttendance)
        .where(
          scope.where(
            meetingAttendance.organisationId,
            eq(meetingAttendance.meetingId, meetingId),
            eq(meetingAttendance.userId, input.userId),
          ),
        )
        .limit(1);
      const existingId = expectRow(existing[0], 'attendance').id;
      const updated = await tx
        .update(meetingAttendance)
        .set({
          present: input.present,
          note: await sealAttendanceNote(scope.organisationId, existingId, note),
          attestedByUserId: ctx.userId,
          updatedAt: new Date(),
        })
        .where(
          scope.where(
            meetingAttendance.organisationId,
            eq(meetingAttendance.id, existingId),
          ),
        )
        .returning();
      row = expectRow(updated[0], 'attendance');
    }

    await recordAudit(
      {
        action: 'meeting.attendance_recorded',
        resourceType: 'meeting',
        resourceId: meetingId,
        result: 'success',
        after: {
          data: { userId: input.userId, present: input.present },
          allow: ['userId', 'present'],
        },
      },
      tx,
    );
    return row;
  });

  const [opened] = await openAttendanceRows(scope.organisationId, [saved]);
  return expectRow(opened, 'attendance');
}

/** Matches only while `column` still holds what the person saw. */
function stillAsSeen(
  column: typeof meetings.minutesRecordedAt | typeof meetings.quorumAttestedAt,
  seen: Date | null | undefined,
): SQL | undefined {
  if (seen === undefined) return undefined;
  return seen === null ? isNull(column) : eq(column, seen);
}

/** A person attests whether quorum was present. Not computed from attendance. */
export async function attestQuorum(
  meetingId: string,
  rawInput: AttestQuorumInput,
): Promise<MeetingRow> {
  const ctx = requireTenantContext();
  requireAny(subjectFromContext(ctx), MEETING_RUN);
  const input = attestQuorumSchema.parse(rawInput);
  const meeting = await loadMeeting(meetingId);
  // Nothing was held, so there is nothing to record.
  if (!meeting || meeting.status === 'cancelled') {
    throw new AuthorizationError('POLICY_DENIED');
  }

  const scope = currentScope();
  const quorumNote = await sealMeetingText(
    scope.organisationId,
    meetingId,
    'quorum_note',
    input.note ?? null,
  );
  const row = await scope.db.transaction(async (tx) => {
    const updated = await tx
      .update(meetings)
      .set({
        quorumPresent: input.present,
        quorumNote,
        quorumAttestedByUserId: ctx.userId,
        quorumAttestedAt: new Date(),
        version: nextRowVersion(),
      })
      .where(
        scope.where(
          meetings.organisationId,
          eq(meetings.id, meetingId),
          isNull(meetings.deletedAt),
          ne(meetings.status, 'cancelled'),
          stillAsSeen(meetings.quorumAttestedAt, input.seenRecordedAt),
        ),
      )
      .returning();
    const saved = updated[0];
    if (!saved)
      throw new ConcurrencyConflictError(
        'Someone else recorded quorum after you opened this meeting.',
      );

    await recordAudit(
      {
        action: 'meeting.quorum_attested',
        resourceType: 'meeting',
        resourceId: meetingId,
        result: 'success',
        after: { data: { present: input.present }, allow: ['present'] },
      },
      tx,
    );
    return saved;
  });

  return openMeeting(scope.organisationId, row);
}

/** Store minutes written by a person, sealed at rest. Does not close the meeting. */
export async function recordMinutes(
  meetingId: string,
  rawInput: RecordMinutesInput,
): Promise<MeetingRow> {
  const ctx = requireTenantContext();
  requireAny(subjectFromContext(ctx), MEETING_RUN);
  const input = recordMinutesSchema.parse(rawInput);
  const meeting = await loadMeeting(meetingId);
  // Nothing was held, so there is nothing to record.
  if (!meeting || meeting.status === 'cancelled') {
    throw new AuthorizationError('POLICY_DENIED');
  }

  const scope = currentScope();
  const minutes = await sealMeetingText(
    scope.organisationId,
    meetingId,
    'minutes',
    input.minutes,
  );
  const row = await scope.db.transaction(async (tx) => {
    const updated = await tx
      .update(meetings)
      .set({
        minutes,
        minutesRecordedByUserId: ctx.userId,
        minutesRecordedAt: new Date(),
        version: nextRowVersion(),
      })
      .where(
        scope.where(
          meetings.organisationId,
          eq(meetings.id, meetingId),
          isNull(meetings.deletedAt),
          ne(meetings.status, 'cancelled'),
          stillAsSeen(meetings.minutesRecordedAt, input.seenRecordedAt),
        ),
      )
      .returning();
    const saved = updated[0];
    if (!saved)
      throw new ConcurrencyConflictError(
        'Someone else saved minutes after you opened this meeting.',
      );

    await recordAudit(
      {
        action: 'meeting.minutes_recorded',
        resourceType: 'meeting',
        resourceId: meetingId,
        result: 'success',
      },
      tx,
    );
    return saved;
  });

  return openMeeting(scope.organisationId, row);
}
