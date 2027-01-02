import {
  and,
  asc,
  eq,
  gt,
  gte,
  isNotNull,
  isNull,
  lt,
  lte,
  ne,
  or,
  sql,
} from 'drizzle-orm';
import { z, ZodError } from 'zod';
import {
  calendarEventAttendees,
  calendarEventReminders,
  calendarEvents,
  featureFlags,
  meetings,
  memberships,
  users,
} from '@/db/schema';
import { currentScope, scopeFor } from '@/db/tenant-db';
import { expectRow } from '@/db/expect-row';
import { auditReason } from '@/domains/audit/hash';
import { recordAudit } from '@/domains/audit/service';
import { isActiveStaff } from '@/domains/memberships/staff';
import { ConcurrencyConflictError } from '@/lib/concurrency/error';
import { logger } from '@/lib/observability/logger';
import { requireTenantContext } from '@/lib/tenancy/context';
import {
  requireAny,
  requirePermission,
  subjectFromContext,
} from '@/lib/permissions/check';
import { AuthorizationError } from '@/lib/permissions/errors';
import {
  addAttendeeSchema,
  addReminderSchema,
  createCalendarEventSchema,
  updateCalendarEventSchema,
  type AddAttendeeInput,
  type AddReminderInput,
  type CreateCalendarEventInput,
  type UpdateCalendarEventInput,
} from './schemas';
import {
  anyOverlap,
  bookedTimes,
  BOOKING_MARGIN_MS,
  expandOccurrences,
  isOverBefore,
  type Booking,
} from './recurrence';
import { datesToRemind, REMINDER_GRACE_MS, reminderKey } from './reminder-times';
import { formatEventTime } from './format';
import { CalendarConflictError } from './errors';

/**
 * Calendar service — tenant-scoped, permission-checked, audited.
 * General events (not only committee meetings). Recurrence stored as master
 * RRULE, expanded per query range. Never determines Aboriginality.
 */

export type CalendarEventRow = typeof calendarEvents.$inferSelect;
export type CalendarEventAttendeeRow = typeof calendarEventAttendees.$inferSelect;
export type CalendarEventReminderRow = typeof calendarEventReminders.$inferSelect;

export interface CalendarEventDetails {
  event: CalendarEventRow;
  attendees: CalendarEventAttendeeRow[];
  reminders: CalendarEventReminderRow[];
}

export interface CalendarStaffOption {
  userId: string;
  name: string;
  email: string;
}

/** Active staff available to invite to a calendar event. Never lists applicants. */
export async function listCalendarStaffOptions(): Promise<CalendarStaffOption[]> {
  const ctx = requireTenantContext();
  requirePermission(subjectFromContext(ctx), 'calendar:update-any');
  const scope = currentScope();
  return scope.db
    .select({
      userId: users.id,
      name: users.name,
      email: users.email,
    })
    .from(memberships)
    .innerJoin(users, eq(users.id, memberships.userId))
    .where(scope.where(memberships.organisationId, isActiveStaff()))
    .orderBy(asc(users.name), asc(users.id));
}

const CALENDAR_READ = ['calendar:read-any', 'meeting:pack-access'] as const;
const MAX_REMINDER_LEAD_MS = 7 * 24 * 3_600_000;
const MAX_ATTENDEES_PER_EVENT = 100;
const MAX_REMINDERS_PER_EVENT = 50;
const uuidSchema = z.uuid();

function isUuid(value: string): boolean {
  return uuidSchema.safeParse(value).success;
}

async function loadEvent(id: string): Promise<CalendarEventRow | null> {
  if (!isUuid(id)) return null;
  const scope = currentScope();
  const rows = await scope.db
    .select()
    .from(calendarEvents)
    .where(
      scope.where(
        calendarEvents.organisationId,
        eq(calendarEvents.id, id),
        isNull(calendarEvents.deletedAt),
      ),
    )
    .limit(1);
  return scope.assertOwned(rows[0]) ?? null;
}

export async function getCalendarEventDetails(
  eventId: string,
): Promise<CalendarEventDetails> {
  const ctx = requireTenantContext();
  requireAny(subjectFromContext(ctx), CALENDAR_READ);
  const event = await loadEvent(eventId);
  if (!event) throw new AuthorizationError('POLICY_DENIED');
  const scope = currentScope();
  const [attendees, reminders] = await Promise.all([
    scope.db
      .select()
      .from(calendarEventAttendees)
      .where(
        scope.where(
          calendarEventAttendees.organisationId,
          eq(calendarEventAttendees.eventId, eventId),
        ),
      )
      .orderBy(asc(calendarEventAttendees.createdAt))
      .limit(MAX_ATTENDEES_PER_EVENT),
    scope.db
      .select()
      .from(calendarEventReminders)
      .where(
        scope.where(
          calendarEventReminders.organisationId,
          eq(calendarEventReminders.eventId, eventId),
        ),
      )
      .orderBy(
        asc(calendarEventReminders.minutesBefore),
        asc(calendarEventReminders.createdAt),
      )
      .limit(MAX_REMINDERS_PER_EVENT),
  ]);
  for (const attendee of attendees) scope.assertOwned(attendee);
  for (const reminder of reminders) scope.assertOwned(reminder);
  return { event, attendees, reminders };
}

type Tx = Parameters<
  Parameters<ReturnType<typeof currentScope>['db']['transaction']>[0]
>[0];

/** What `resourceConflicts` needs to know about the event being saved. */
type ResourceBooking = Booking & { resource: string | null; status: string };

function holdsResource(
  booking: ResourceBooking,
): booking is ResourceBooking & { resource: string } {
  return Boolean(booking.resource) && booking.status === 'scheduled';
}

/**
 * Take before checking a booking and keep until it is saved. Otherwise two
 * people booking the same room at once would each find it free.
 */
async function lockResource(tx: Tx, booking: ResourceBooking): Promise<void> {
  if (!holdsResource(booking)) return;
  const name = `calendar-resource:${currentScope().organisationId}:${booking.resource}`;
  await tx.execute(sql`select pg_advisory_xact_lock(hashtextextended(${name}, 0))`);
}

const MAX_CONFLICTS_REPORTED = 50;

/** Other scheduled events holding the same resource on any of the same dates. */
async function resourceConflicts(
  tx: Tx,
  booking: ResourceBooking,
  ignoreId?: string,
): Promise<CalendarEventRow[]> {
  if (!holdsResource(booking)) return [];
  const times = bookedTimes(booking);
  const first = times[0];
  const last = times.at(-1);
  if (!first || !last) return [];
  const scope = currentScope();
  const rows = await tx
    .select()
    .from(calendarEvents)
    .where(
      scope.where(
        calendarEvents.organisationId,
        eq(calendarEvents.resource, booking.resource),
        eq(calendarEvents.status, 'scheduled'),
        isNull(calendarEvents.deletedAt),
        ignoreId ? ne(calendarEvents.id, ignoreId) : undefined,
        lt(calendarEvents.startAt, new Date(last.end + BOOKING_MARGIN_MS)),
        // A repeating event may have started long before.
        or(
          isNotNull(calendarEvents.rrule),
          gt(
            sql`coalesce(${calendarEvents.endAt}, ${calendarEvents.startAt})`,
            sql`${new Date(first.start - BOOKING_MARGIN_MS).toISOString()}::timestamptz`,
          ),
        ),
      ),
    )
    .orderBy(asc(calendarEvents.startAt));
  return rows
    .filter(
      (row) =>
        !isOverBefore(row, first.start) && anyOverlap(times, bookedTimes(row, last.end)),
    )
    .slice(0, MAX_CONFLICTS_REPORTED);
}

/**
 * Whether this tenant hard-blocks resource double-booking. Tenant override
 * wins; platform default row (null organisation) next; absent = warn-only.
 * The read is limited to this organisation and the platform default.
 */
export async function resourceHardBlock(): Promise<boolean> {
  const scope = currentScope();
  const rows = await scope.db
    .select()
    .from(featureFlags)
    .where(
      and(
        eq(featureFlags.key, 'calendar-resource-hard-block'),
        or(
          eq(featureFlags.organisationId, scope.organisationId),
          isNull(featureFlags.organisationId),
        ),
      ),
    );
  const orgRow = rows.find((r) => r.organisationId === scope.organisationId);
  if (orgRow) return orgRow.enabled;
  const platform = rows.find((r) => r.organisationId === null);
  return platform?.enabled ?? false;
}

function throwIfBlocked(conflicts: CalendarEventRow[], hardBlock: boolean): void {
  if (conflicts.length > 0 && hardBlock) {
    throw new CalendarConflictError(conflicts);
  }
}

export async function createCalendarEvent(
  raw: CreateCalendarEventInput,
): Promise<{ event: CalendarEventRow; conflicts: CalendarEventRow[] }> {
  const ctx = requireTenantContext();
  requirePermission(subjectFromContext(ctx), 'calendar:create');
  const input = createCalendarEventSchema.parse(raw);
  const scope = currentScope();
  if (input.meetingId) {
    const meetingRows = await scope.db
      .select({ id: meetings.id, organisationId: meetings.organisationId })
      .from(meetings)
      .where(
        scope.where(
          meetings.organisationId,
          eq(meetings.id, input.meetingId),
          isNull(meetings.deletedAt),
        ),
      )
      .limit(1);
    if (!scope.assertOwned(meetingRows[0])) {
      throw new AuthorizationError('POLICY_DENIED');
    }
  }
  const booking = {
    resource: input.resource ?? null,
    startAt: input.startAt,
    endAt: input.endAt ?? null,
    allDay: input.allDay ?? false,
    rrule: input.rrule ?? null,
    exdate: input.exdate ?? null,
    timezone: input.timezone ?? 'Australia/Sydney',
    status: 'scheduled',
  };
  const hardBlock = await resourceHardBlock();
  return scope.db.transaction(async (tx) => {
    await lockResource(tx, booking);
    const conflicts = await resourceConflicts(tx, booking);
    throwIfBlocked(conflicts, hardBlock);
    const inserted = await tx
      .insert(calendarEvents)
      .values(
        scope.insertValues({
          ...booking,
          title: input.title,
          description: input.description ?? null,
          location: input.location ?? null,
          meetingId: input.meetingId ?? null,
          createdByUserId: ctx.userId,
        }),
      )
      .returning();
    const created = expectRow(inserted[0], 'calendar event');
    await recordAudit(
      {
        action: 'calendar.created',
        resourceType: 'calendar_event',
        resourceId: created.id,
        result: 'success',
        after: { data: { title: created.title }, allow: ['title'] },
      },
      tx,
    );
    return { event: created, conflicts };
  });
}

/**
 * Every event, oldest first. Never cut short: a missing event looks like a free
 * day, and the newest would be the ones to go.
 */
export async function listCalendarEvents(range?: {
  from?: Date;
  to?: Date;
}): Promise<CalendarEventRow[]> {
  const ctx = requireTenantContext();
  requireAny(subjectFromContext(ctx), CALENDAR_READ);
  const scope = currentScope();
  const from = range?.from;
  const to = range?.to;
  const conditions = [isNull(calendarEvents.deletedAt)];
  if (from) conditions.push(gte(calendarEvents.startAt, from));
  if (to) conditions.push(lte(calendarEvents.startAt, to));
  return scope.db
    .select()
    .from(calendarEvents)
    .where(scope.where(calendarEvents.organisationId, ...conditions))
    .orderBy(asc(calendarEvents.startAt), asc(calendarEvents.id));
}

/** Expand recurring masters into occurrences for agenda/week views. */
export async function listOccurrences(range: {
  from: Date;
  to: Date;
}): Promise<{ event: CalendarEventRow; start: Date; end: Date | null }[]> {
  const events = await listCalendarEvents();
  return events.flatMap((event) =>
    expandOccurrences({
      start: event.startAt,
      end: event.endAt,
      rrule: event.rrule,
      exdate: event.exdate,
      timezone: event.timezone,
      from: range.from,
      to: range.to,
    }).map((o) => ({ event, start: o.start, end: o.end })),
  );
}

/** Whether the event still holds every value the person saw. */
function stillAsSeen(
  event: CalendarEventRow,
  expected: z.output<typeof updateCalendarEventSchema>['expected'] = {},
): boolean {
  const comparable = (value: unknown) =>
    value instanceof Date ? value.getTime() : value;
  return (Object.keys(expected) as (keyof typeof expected)[]).every(
    (field) =>
      expected[field] === undefined ||
      comparable(expected[field]) === comparable(event[field]),
  );
}

function sameBooking(a: ResourceBooking, b: ResourceBooking): boolean {
  const key = (x: ResourceBooking) =>
    JSON.stringify([
      x.resource,
      x.startAt,
      x.endAt,
      x.allDay,
      x.rrule,
      x.exdate,
      x.timezone,
      x.status,
    ]);
  return key(a) === key(b);
}

export async function updateCalendarEvent(
  id: string,
  raw: UpdateCalendarEventInput,
): Promise<{ event: CalendarEventRow; conflicts: CalendarEventRow[] }> {
  const ctx = requireTenantContext();
  requirePermission(subjectFromContext(ctx), 'calendar:update-any');
  const input = updateCalendarEventSchema.parse(raw);
  if (!isUuid(id)) throw new AuthorizationError('POLICY_DENIED');
  const scope = currentScope();
  const hardBlock = await resourceHardBlock();
  return scope.db.transaction(async (tx) => {
    const [existing] = await tx
      .select()
      .from(calendarEvents)
      .where(
        scope.where(
          calendarEvents.organisationId,
          eq(calendarEvents.id, id),
          isNull(calendarEvents.deletedAt),
        ),
      )
      .for('update');
    if (!existing) throw new AuthorizationError('POLICY_DENIED');
    if (!stillAsSeen(existing, input.expected)) {
      throw new ConcurrencyConflictError(
        'Someone else changed this event after you opened it.',
      );
    }
    const booking = {
      resource: input.resource !== undefined ? input.resource : existing.resource,
      startAt: input.startAt ?? existing.startAt,
      endAt: input.endAt !== undefined ? input.endAt : existing.endAt,
      allDay: input.allDay ?? existing.allDay,
      rrule: input.rrule !== undefined ? input.rrule : existing.rrule,
      exdate: input.exdate !== undefined ? input.exdate : existing.exdate,
      timezone: existing.timezone,
      status: input.status ?? existing.status,
    };
    if (booking.endAt !== null && booking.endAt <= booking.startAt) {
      throw new ZodError([
        {
          code: 'custom',
          path: ['endAt'],
          message: 'Event must end after it starts.',
        },
      ]);
    }
    await lockResource(tx, booking);
    const conflicts = await resourceConflicts(tx, booking, id);
    // A clash that was already there does not stop someone fixing the title.
    if (!sameBooking(booking, existing)) {
      throwIfBlocked(conflicts, hardBlock);
    }
    const updated = await tx
      .update(calendarEvents)
      .set({
        ...(input.title !== undefined ? { title: input.title } : {}),
        ...(input.description !== undefined ? { description: input.description } : {}),
        ...(input.location !== undefined ? { location: input.location } : {}),
        ...(input.resource !== undefined ? { resource: input.resource } : {}),
        ...(input.startAt !== undefined ? { startAt: input.startAt } : {}),
        ...(input.endAt !== undefined ? { endAt: input.endAt } : {}),
        ...(input.allDay !== undefined ? { allDay: input.allDay } : {}),
        ...(input.rrule !== undefined ? { rrule: input.rrule } : {}),
        ...(input.exdate !== undefined ? { exdate: input.exdate } : {}),
        ...(input.status !== undefined ? { status: input.status } : {}),
      })
      .where(scope.where(calendarEvents.organisationId, eq(calendarEvents.id, id)))
      .returning();
    const saved = expectRow(updated[0], 'calendar event');
    if (
      booking.startAt.getTime() !== existing.startAt.getTime() ||
      booking.rrule !== existing.rrule ||
      booking.exdate !== existing.exdate
    ) {
      // People reminded of the old time need the new one. The notice's key stops
      // a date that has not changed from being sent twice.
      await tx
        .update(calendarEventReminders)
        .set({ sentAt: null })
        .where(
          scope.where(
            calendarEventReminders.organisationId,
            eq(calendarEventReminders.eventId, id),
          ),
        );
    }
    await recordAudit(
      {
        action: 'calendar.updated',
        resourceType: 'calendar_event',
        resourceId: id,
        result: 'success',
      },
      tx,
    );
    return { event: saved, conflicts };
  });
}

export async function deleteCalendarEvent(id: string): Promise<void> {
  const ctx = requireTenantContext();
  requirePermission(subjectFromContext(ctx), 'calendar:delete-any');
  const existing = await loadEvent(id);
  if (!existing) throw new AuthorizationError('POLICY_DENIED');
  const scope = currentScope();
  await scope.db.transaction(async (tx) => {
    await tx
      .update(calendarEvents)
      .set({ deletedAt: new Date() })
      .where(scope.where(calendarEvents.organisationId, eq(calendarEvents.id, id)));
    await recordAudit(
      {
        action: 'calendar.deleted',
        resourceType: 'calendar_event',
        resourceId: id,
        result: 'success',
      },
      tx,
    );
  });
}

export async function addAttendee(eventId: string, raw: AddAttendeeInput) {
  const ctx = requireTenantContext();
  requirePermission(subjectFromContext(ctx), 'calendar:update-any');
  const input = addAttendeeSchema.parse(raw);
  const event = await loadEvent(eventId);
  if (!event) throw new AuthorizationError('POLICY_DENIED');
  const scope = currentScope();
  if (input.userId) {
    const memberRows = await scope.db
      .select({ id: memberships.id, organisationId: memberships.organisationId })
      .from(memberships)
      .where(
        scope.where(
          memberships.organisationId,
          eq(memberships.userId, input.userId),
          eq(memberships.status, 'active'),
        ),
      )
      .limit(1);
    if (!scope.assertOwned(memberRows[0])) {
      throw new AuthorizationError('POLICY_DENIED');
    }
  }
  return scope.db.transaction(async (tx) => {
    const locked = await tx
      .select({ id: calendarEvents.id })
      .from(calendarEvents)
      .where(
        scope.where(
          calendarEvents.organisationId,
          eq(calendarEvents.id, eventId),
          isNull(calendarEvents.deletedAt),
        ),
      )
      .for('update');
    if (!locked[0]) throw new AuthorizationError('POLICY_DENIED');
    const existingRows = await tx
      .select({ id: calendarEventAttendees.id })
      .from(calendarEventAttendees)
      .where(
        scope.where(
          calendarEventAttendees.organisationId,
          eq(calendarEventAttendees.eventId, eventId),
        ),
      )
      .limit(MAX_ATTENDEES_PER_EVENT);
    if (existingRows.length >= MAX_ATTENDEES_PER_EVENT) {
      throw new ZodError([
        {
          code: 'custom',
          path: ['eventId'],
          message: `An event can have at most ${MAX_ATTENDEES_PER_EVENT} attendees.`,
        },
      ]);
    }
    const inserted = await tx
      .insert(calendarEventAttendees)
      .values(
        scope.insertValues({
          eventId,
          userId: input.userId ?? null,
          email: input.email ?? null,
          displayName: input.displayName ?? null,
          responseStatus: 'needs-action',
        }),
      )
      .returning();
    const row = expectRow(inserted[0], 'attendee');
    await recordAudit(
      {
        action: 'calendar.updated',
        resourceType: 'calendar_event',
        resourceId: eventId,
        result: 'success',
        reason: 'calendar.attendee_added',
      },
      tx,
    );
    return row;
  });
}

export async function removeAttendee(attendeeId: string): Promise<void> {
  const ctx = requireTenantContext();
  requirePermission(subjectFromContext(ctx), 'calendar:update-any');
  if (!isUuid(attendeeId)) throw new AuthorizationError('POLICY_DENIED');
  const scope = currentScope();
  const rows = await scope.db
    .select({
      id: calendarEventAttendees.id,
      organisationId: calendarEventAttendees.organisationId,
      eventId: calendarEventAttendees.eventId,
    })
    .from(calendarEventAttendees)
    .innerJoin(
      calendarEvents,
      and(
        eq(calendarEvents.id, calendarEventAttendees.eventId),
        eq(calendarEvents.organisationId, scope.organisationId),
        isNull(calendarEvents.deletedAt),
      ),
    )
    .where(
      scope.where(
        calendarEventAttendees.organisationId,
        eq(calendarEventAttendees.id, attendeeId),
      ),
    )
    .limit(1);
  const row = scope.assertOwned(rows[0]);
  if (!row) throw new AuthorizationError('POLICY_DENIED');
  await scope.db.transaction(async (tx) => {
    await tx
      .delete(calendarEventAttendees)
      .where(
        scope.where(
          calendarEventAttendees.organisationId,
          eq(calendarEventAttendees.id, attendeeId),
        ),
      );
    await recordAudit(
      {
        action: 'calendar.updated',
        resourceType: 'calendar_event',
        resourceId: row.eventId,
        result: 'success',
        reason: 'calendar.attendee_removed',
      },
      tx,
    );
  });
}

/**
 * Email invitations to attendees holding an email address (no app account).
 * Queued through the Email queue (SES in prod) — plain text, no bearer links,
 * reply by signing in. Every call sends the event as it is now, so staff can tell
 * guests about a change. If the queue is unavailable the rest are left, and
 * counted in `notQueued` so the caller can say so.
 */
export async function inviteAttendees(
  eventId: string,
): Promise<{ invited: number; notQueued: number }> {
  const ctx = requireTenantContext();
  requirePermission(subjectFromContext(ctx), 'calendar:update-any');
  const event = await loadEvent(eventId);
  if (!event) throw new AuthorizationError('POLICY_DENIED');
  const scope = currentScope();
  const attendees = await scope.db
    .select()
    .from(calendarEventAttendees)
    .where(
      scope.where(
        calendarEventAttendees.organisationId,
        eq(calendarEventAttendees.eventId, eventId),
      ),
    )
    .limit(100);
  const { queueTenantEmail } = await import('@/lib/email/queue');
  const guests = attendees.flatMap((a) => (a.email && !a.userId ? [a.email] : []));
  const when = formatEventTime(event.startAt, event.timezone);
  let invited = 0;
  try {
    for (const to of guests) {
      await queueTenantEmail({
        organisationId: scope.organisationId,
        correlationId: ctx.correlationId,
        to,
        subject: `Invitation: ${event.title}`,
        text: [
          `You are invited: ${event.title}.`,
          `When: ${when}${event.location ? ` at ${event.location}` : ''}.`,
          'Sign in to BlakPath to respond.',
        ].join('\n'),
      });
      invited += 1;
    }
  } catch (err) {
    logger.error(
      { err, organisationId: scope.organisationId, eventId, invited },
      'calendar invitations not queued',
    );
  }
  await recordAudit({
    action: 'calendar.updated',
    resourceType: 'calendar_event',
    resourceId: eventId,
    result: 'success',
    reason: 'calendar.attendees_invited',
    after: { data: { invited }, allow: ['invited'] },
  });
  return { invited, notQueued: guests.length - invited };
}

export async function addReminder(eventId: string, raw: AddReminderInput) {
  const ctx = requireTenantContext();
  requirePermission(subjectFromContext(ctx), 'calendar:update-any');
  const input = addReminderSchema.parse(raw);
  const event = await loadEvent(eventId);
  if (!event) throw new AuthorizationError('POLICY_DENIED');
  const scope = currentScope();
  return scope.db.transaction(async (tx) => {
    const locked = await tx
      .select({ id: calendarEvents.id })
      .from(calendarEvents)
      .where(
        scope.where(
          calendarEvents.organisationId,
          eq(calendarEvents.id, eventId),
          isNull(calendarEvents.deletedAt),
        ),
      )
      .for('update');
    if (!locked[0]) throw new AuthorizationError('POLICY_DENIED');
    const existingRows = await tx
      .select({ id: calendarEventReminders.id })
      .from(calendarEventReminders)
      .where(
        scope.where(
          calendarEventReminders.organisationId,
          eq(calendarEventReminders.eventId, eventId),
        ),
      )
      .limit(MAX_REMINDERS_PER_EVENT);
    if (existingRows.length >= MAX_REMINDERS_PER_EVENT) {
      throw new ZodError([
        {
          code: 'custom',
          path: ['eventId'],
          message: `An event can have at most ${MAX_REMINDERS_PER_EVENT} reminders.`,
        },
      ]);
    }
    const inserted = await tx
      .insert(calendarEventReminders)
      .values(
        scope.insertValues({
          eventId,
          minutesBefore: input.minutesBefore,
          channel: input.channel ?? 'in-app',
        }),
      )
      .returning();
    const row = expectRow(inserted[0], 'reminder');
    await recordAudit(
      {
        action: 'calendar.updated',
        resourceType: 'calendar_event',
        resourceId: eventId,
        result: 'success',
        reason: 'calendar.reminder_added',
      },
      tx,
    );
    return row;
  });
}

export async function removeReminder(eventId: string, reminderId: string): Promise<void> {
  const ctx = requireTenantContext();
  requirePermission(subjectFromContext(ctx), 'calendar:update-any');
  if (!isUuid(reminderId)) throw new AuthorizationError('POLICY_DENIED');
  const event = await loadEvent(eventId);
  if (!event) throw new AuthorizationError('POLICY_DENIED');
  const scope = currentScope();
  const rows = await scope.db
    .select()
    .from(calendarEventReminders)
    .where(
      scope.where(
        calendarEventReminders.organisationId,
        eq(calendarEventReminders.eventId, eventId),
        eq(calendarEventReminders.id, reminderId),
      ),
    )
    .limit(1);
  const row = scope.assertOwned(rows[0]);
  if (!row) throw new AuthorizationError('POLICY_DENIED');
  await scope.db.transaction(async (tx) => {
    await tx
      .delete(calendarEventReminders)
      .where(
        scope.where(
          calendarEventReminders.organisationId,
          eq(calendarEventReminders.eventId, eventId),
          eq(calendarEventReminders.id, reminderId),
        ),
      );
    await recordAudit(
      {
        action: 'calendar.updated',
        resourceType: 'calendar_event',
        resourceId: eventId,
        result: 'success',
        reason: 'calendar.reminder_removed',
      },
      tx,
    );
  });
}

export async function countUpcoming(): Promise<number> {
  const rows = await listCalendarEvents({ from: new Date() });
  return rows.length;
}

/** RSVP to an event as attendee. Member updates own row; editors update any. */
export async function respondAttendee(
  attendeeId: string,
  responseStatus: 'accepted' | 'declined' | 'tentative' | 'needs-action',
) {
  const ctx = requireTenantContext();
  if (!isUuid(attendeeId)) throw new AuthorizationError('POLICY_DENIED');
  const scope = currentScope();
  const rows = await scope.db
    .select({
      id: calendarEventAttendees.id,
      organisationId: calendarEventAttendees.organisationId,
      eventId: calendarEventAttendees.eventId,
      userId: calendarEventAttendees.userId,
    })
    .from(calendarEventAttendees)
    .innerJoin(
      calendarEvents,
      and(
        eq(calendarEvents.id, calendarEventAttendees.eventId),
        eq(calendarEvents.organisationId, scope.organisationId),
        isNull(calendarEvents.deletedAt),
      ),
    )
    .where(
      scope.where(
        calendarEventAttendees.organisationId,
        eq(calendarEventAttendees.id, attendeeId),
      ),
    )
    .limit(1);
  const row = scope.assertOwned(rows[0]);
  if (!row) throw new AuthorizationError('POLICY_DENIED');
  const subject = subjectFromContext(ctx);
  const canEditAny = (() => {
    try {
      requirePermission(subject, 'calendar:update-any');
      return true;
    } catch {
      return false;
    }
  })();
  if (!canEditAny) {
    requireAny(subject, CALENDAR_READ);
    if (row.userId !== ctx.userId) throw new AuthorizationError('POLICY_DENIED');
  }
  return scope.db.transaction(async (tx) => {
    const updated = await tx
      .update(calendarEventAttendees)
      .set({ responseStatus })
      .where(
        scope.where(
          calendarEventAttendees.organisationId,
          eq(calendarEventAttendees.id, attendeeId),
        ),
      )
      .returning();
    const updatedRow = expectRow(updated[0], 'attendee');
    await recordAudit(
      {
        action: 'calendar.updated',
        resourceType: 'calendar_event',
        resourceId: row.eventId,
        result: 'success',
        reason: auditReason('calendar.rsvp', responseStatus),
      },
      tx,
    );
    return updatedRow;
  });
}

/**
 * Dispatch due reminders for one tenant. Runs in the worker (explicit scope,
 * no ambient context). A reminder is due when its event starts within
 * [now − 2h, now + 7d] (matching the 10,080-minute max lead) and the notify
 * time (start − minutesBefore) has passed. A repeating event is due for each of
 * its dates in turn.
 * Each due reminder notifies every active member attendee who has not
 * declined, via the notification system (which also queues the email copy), then
 * marks the reminder sent so it fires once for that date.
 *
 * Idempotent per (reminder, user, date): each notification carries the dedupe
 * key from `reminderKey`, so a sweep that crashes after
 * notifying some attendees but before marking the reminder sent re-runs
 * without creating — or emailing — a second notification. Times are shown in
 * the event's own zone, never as raw UTC.
 */
export async function processReminderSweep(input: {
  organisationId: string;
  correlationId: string;
  now?: Date;
}): Promise<{ sent: number }> {
  const { organisationId, correlationId, now: nowRaw } = input;
  const now = nowRaw ?? new Date();
  const horizon = new Date(now.getTime() + MAX_REMINDER_LEAD_MS);
  const scope = scopeFor(organisationId);

  const notifyAtExpr = sql`${calendarEvents.startAt} - make_interval(mins => ${calendarEventReminders.minutesBefore})`;
  const columns = {
    reminderId: calendarEventReminders.id,
    minutesBefore: calendarEventReminders.minutesBefore,
    sentAt: calendarEventReminders.sentAt,
    eventId: calendarEvents.id,
    title: calendarEvents.title,
    startAt: calendarEvents.startAt,
    endAt: calendarEvents.endAt,
    allDay: calendarEvents.allDay,
    rrule: calendarEvents.rrule,
    exdate: calendarEvents.exdate,
    timezone: calendarEvents.timezone,
    location: calendarEvents.location,
  };
  const live = and(
    eq(calendarEventReminders.organisationId, organisationId),
    eq(calendarEvents.organisationId, organisationId),
    eq(calendarEvents.status, 'scheduled'),
    isNull(calendarEvents.deletedAt),
  );
  const single = await scope.db
    .select(columns)
    .from(calendarEventReminders)
    .innerJoin(calendarEvents, eq(calendarEventReminders.eventId, calendarEvents.id))
    .where(
      and(
        live,
        isNull(calendarEvents.rrule),
        isNull(calendarEventReminders.sentAt),
        gte(calendarEvents.startAt, new Date(now.getTime() - REMINDER_GRACE_MS)),
        lte(calendarEvents.startAt, horizon),
        sql`${notifyAtExpr} <= ${now.toISOString()}::timestamptz`,
      ),
    )
    .orderBy(asc(notifyAtExpr))
    .limit(200);
  // Which date is next cannot be worked out in SQL, so read each series that has
  // started, or starts within the longest notice.
  const repeating = await scope.db
    .select(columns)
    .from(calendarEventReminders)
    .innerJoin(calendarEvents, eq(calendarEventReminders.eventId, calendarEvents.id))
    .where(
      and(live, isNotNull(calendarEvents.rrule), lte(calendarEvents.startAt, horizon)),
    );
  const pending = [
    ...single,
    ...repeating.filter((item) => !isOverBefore(item, now.getTime() - REMINDER_GRACE_MS)),
  ];

  const { createNotification } = await import('@/domains/notifications/service');
  let sent = 0;
  for (const item of pending) {
    const dates = datesToRemind({
      event: item,
      minutesBefore: item.minutesBefore,
      sentAt: item.sentAt,
      now,
    });
    if (dates.length === 0) continue;
    const attendees = await scope.db
      .select({ userId: calendarEventAttendees.userId })
      .from(calendarEventAttendees)
      .innerJoin(
        memberships,
        and(
          eq(memberships.organisationId, organisationId),
          eq(memberships.userId, calendarEventAttendees.userId),
          eq(memberships.status, 'active'),
        ),
      )
      .where(
        and(
          eq(calendarEventAttendees.organisationId, organisationId),
          eq(calendarEventAttendees.eventId, item.eventId),
          ne(calendarEventAttendees.responseStatus, 'declined'),
        ),
      )
      .limit(100);
    const userIds = [
      ...new Set(attendees.map((a) => a.userId).filter((u): u is string => !!u)),
    ];
    for (const start of dates) {
      for (const userId of userIds) {
        await createNotification(
          {
            organisationId,
            userId,
            type: 'calendar-reminder',
            title: `Reminder: ${item.title}`,
            body: `Starts ${formatEventTime(start, item.timezone)}${item.location ? ` at ${item.location}` : ''}.`,
            resourceType: 'calendar_event',
            resourceId: item.eventId,
            dedupeKey: reminderKey(item.reminderId, userId, start),
          },
          correlationId,
        );
        sent += 1;
      }
    }
    await scope.db
      .update(calendarEventReminders)
      .set({ sentAt: now })
      .where(
        and(
          eq(calendarEventReminders.organisationId, organisationId),
          eq(calendarEventReminders.id, item.reminderId),
          item.sentAt === null
            ? isNull(calendarEventReminders.sentAt)
            : eq(calendarEventReminders.sentAt, item.sentAt),
        ),
      );
  }
  return { sent };
}
