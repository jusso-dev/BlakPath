import { beforeEach, describe, expect, it, vi } from 'vitest';
import { ZodError } from 'zod';
import { AuthorizationError } from '@/lib/permissions/errors';
import { runWithTenantContext } from '@/lib/tenancy/context';
import { ORG_ID, USER_ID, tenantContext } from './helpers/tenant';
import { script, scriptedDatabase, trackAudit } from './helpers/scripted-db';

const dbMock = vi.hoisted(() => ({
  db: null as Record<string, unknown> | null,
}));

const auditSpy = vi.hoisted(() => vi.fn());
const emailQueueSpy = vi.hoisted(() => vi.fn());
const createNotificationSpy = vi.hoisted(() => vi.fn());

vi.mock('@/db/tenant-db', () => {
  const scope = (organisationId: string) => ({
    organisationId,
    get db() {
      return dbMock.db;
    },
    where: (_col: unknown, ...extra: unknown[]) => extra,
    insertValues: <T extends Record<string, unknown>>(values: T) => ({
      ...values,
      organisationId,
    }),
    assertOwned: <T extends { organisationId: string }>(row: T | undefined) => {
      if (row && row.organisationId !== organisationId) {
        throw new Error('cross-tenant row');
      }
      return row;
    },
  });
  return {
    currentScope: () => scope(activeOrgId),
    scopeFor: (orgId: string) => scope(orgId),
  };
});

vi.mock('@/domains/audit/service', () => ({
  recordAudit: auditSpy,
}));

vi.mock('@/lib/email/queue', () => ({
  queueTenantEmail: emailQueueSpy,
}));

vi.mock('@/domains/notifications/service', () => ({
  createNotification: createNotificationSpy,
}));

let activeOrgId = ORG_ID;

import {
  addAttendee,
  addAttendeeSchema,
  addReminder,
  calendarRangeQuerySchema,
  createCalendarEvent,
  getCalendarEventDetails,
  inviteAttendees,
  processReminderSweep,
  removeAttendee,
  removeReminder,
  respondAttendee,
  updateCalendarEvent,
  updateCalendarEventSchema,
} from '@/domains/calendar';

const OTHER_USER_ID = '00000000-0000-4000-8000-000000000020';
const EVENT_ID = '00000000-0000-4000-8000-000000000100';
const MEETING_ID = '00000000-0000-4000-8000-000000000200';
const ATTENDEE_ID = '00000000-0000-4000-8000-000000000300';
const REMINDER_ID = '00000000-0000-4000-8000-000000000400';

function makeEventRow(overrides: Record<string, unknown> = {}) {
  const now = new Date('2026-10-15T00:00:00.000Z');
  return {
    id: EVENT_ID,
    organisationId: ORG_ID,
    title: 'Intake clinic',
    description: null,
    location: 'Council chambers',
    resource: null,
    startAt: new Date('2026-10-20T00:00:00.000Z'),
    endAt: new Date('2026-10-20T01:00:00.000Z'),
    allDay: false,
    rrule: null,
    exdate: null,
    timezone: 'Australia/Sydney',
    status: 'scheduled',
    meetingId: null,
    createdByUserId: USER_ID,
    createdAt: now,
    updatedAt: now,
    deletedAt: null,
    ...overrides,
  };
}

function makeCtx(permissions: readonly Parameters<typeof tenantContext>[0][number][]) {
  return tenantContext(permissions);
}

describe('calendar schemas', () => {
  it('requires at least userId or email when adding an attendee', () => {
    expect(() => addAttendeeSchema.parse({})).toThrow(ZodError);
    expect(() => addAttendeeSchema.parse({ displayName: 'Only Name' })).toThrow(ZodError);
    expect(addAttendeeSchema.parse({ email: 'guest@example.test' })).toEqual({
      email: 'guest@example.test',
    });
    expect(addAttendeeSchema.parse({ userId: USER_ID })).toEqual({ userId: USER_ID });
  });

  it('rejects inverted startAt/endAt on update schema', () => {
    expect(() =>
      updateCalendarEventSchema.parse({
        startAt: '2026-10-20T10:00:00.000Z',
        endAt: '2026-10-20T09:00:00.000Z',
      }),
    ).toThrow(ZodError);
  });

  it('validates calendarRangeQuerySchema dates and ordering', () => {
    expect(calendarRangeQuerySchema.parse({})).toEqual({});
    const parsed = calendarRangeQuerySchema.parse({
      from: '2026-10-01T00:00:00Z',
      to: '2026-10-31T23:59:59Z',
    });
    expect(parsed.from).toBeInstanceOf(Date);
    expect(parsed.to).toBeInstanceOf(Date);

    expect(() => calendarRangeQuerySchema.parse({ from: 'not-a-date' })).toThrow(
      ZodError,
    );
    expect(() =>
      calendarRangeQuerySchema.parse({
        from: '2026-10-31T00:00:00Z',
        to: '2026-10-01T00:00:00Z',
      }),
    ).toThrow(ZodError);
  });
});

describe('calendar service hardening', () => {
  beforeEach(() => {
    activeOrgId = ORG_ID;
    script.reset();
    dbMock.db = scriptedDatabase();
    auditSpy.mockReset();
    trackAudit(auditSpy);
    emailQueueSpy.mockReset();
    emailQueueSpy.mockResolvedValue('job-1');
    createNotificationSpy.mockReset();
    createNotificationSpy.mockResolvedValue({ id: 'notif-1' });
  });

  it('refuses creating an event linked to a meeting outside the tenant', async () => {
    // Meeting lookup returns empty (not owned by this organisation).
    script.results.push([]);

    await expect(
      runWithTenantContext(makeCtx(['calendar:create']), () =>
        createCalendarEvent({
          title: 'Linked clinic',
          startAt: new Date('2026-10-20T00:00:00.000Z'),
          meetingId: MEETING_ID,
        }),
      ),
    ).rejects.toBeInstanceOf(AuthorizationError);
    expect(script.ops).toEqual(['select']);
  });

  it('rejects updateCalendarEvent when effective endAt is before existing startAt', async () => {
    script.results.push([], [makeEventRow()]); // blocking setting, then the event

    await expect(
      runWithTenantContext(makeCtx(['calendar:update-any']), () =>
        updateCalendarEvent(EVENT_ID, {
          endAt: new Date('2026-10-19T23:00:00.000Z'),
        }),
      ),
    ).rejects.toBeInstanceOf(ZodError);
    expect(script.ops).toEqual(['select', 'select']);
  });

  it('rejects malformed non-UUID event ids without hitting the database', async () => {
    await expect(
      runWithTenantContext(makeCtx(['calendar:read-any']), () =>
        getCalendarEventDetails('not-a-uuid'),
      ),
    ).rejects.toBeInstanceOf(AuthorizationError);
    expect(script.ops).toEqual([]);
  });

  it('returns event, attendees, and reminders from getCalendarEventDetails', async () => {
    const event = makeEventRow();
    const attendee = {
      id: ATTENDEE_ID,
      organisationId: ORG_ID,
      eventId: EVENT_ID,
      userId: USER_ID,
      email: null,
      displayName: 'Committee Chair',
      responseStatus: 'accepted',
      createdAt: event.createdAt,
      updatedAt: event.updatedAt,
    };
    const reminder = {
      id: REMINDER_ID,
      organisationId: ORG_ID,
      eventId: EVENT_ID,
      minutesBefore: 30,
      channel: 'in-app',
      sentAt: null,
      createdAt: event.createdAt,
      updatedAt: event.updatedAt,
    };
    script.results.push([event], [attendee], [reminder]);

    const details = await runWithTenantContext(makeCtx(['calendar:read-any']), () =>
      getCalendarEventDetails(EVENT_ID),
    );
    expect(details.event.id).toBe(EVENT_ID);
    expect(details.attendees).toEqual([attendee]);
    expect(details.reminders).toEqual([reminder]);
  });

  it('refuses adding a userId who is not an active member of the tenant', async () => {
    // 1. loadEvent -> found, 2. active membership check -> empty
    script.results.push([makeEventRow()], []);

    await expect(
      runWithTenantContext(makeCtx(['calendar:update-any']), () =>
        addAttendee(EVENT_ID, { userId: OTHER_USER_ID }),
      ),
    ).rejects.toBeInstanceOf(AuthorizationError);
    expect(script.ops).toEqual(['select', 'select']);
    expect(script.audits).toHaveLength(0);
  });

  it('adds an active tenant member as attendee and writes a transactional audit', async () => {
    const attendeeRow = {
      id: ATTENDEE_ID,
      organisationId: ORG_ID,
      eventId: EVENT_ID,
      userId: OTHER_USER_ID,
      email: null,
      displayName: 'Case Officer',
      responseStatus: 'needs-action',
      createdAt: new Date(),
      updatedAt: new Date(),
    };
    script.results.push(
      [makeEventRow()],
      [{ id: 'mem-1', organisationId: ORG_ID }],
      [{ id: EVENT_ID }],
      [],
      [attendeeRow],
    );

    const created = await runWithTenantContext(makeCtx(['calendar:update-any']), () =>
      addAttendee(EVENT_ID, { userId: OTHER_USER_ID, displayName: 'Case Officer' }),
    );
    expect(created.id).toBe(ATTENDEE_ID);
    expect(script.audits).toHaveLength(1);
    expect(script.audits[0]?.action).toBe('calendar.updated');
    expect(script.audits[0]?.inTransaction).toBe(true);
  });

  it('rejects adding an attendee when the event already holds the maximum count', async () => {
    const fullAttendees = Array.from({ length: 100 }, (_, i) => ({ id: `att-${i}` }));
    script.results.push([makeEventRow()], [{ id: EVENT_ID }], fullAttendees);

    await expect(
      runWithTenantContext(makeCtx(['calendar:update-any']), () =>
        addAttendee(EVENT_ID, { email: 'extra@example.test' }),
      ),
    ).rejects.toBeInstanceOf(ZodError);
    expect(script.audits).toHaveLength(0);
  });

  it('removes an attendee and audits in transaction', async () => {
    script.results.push(
      [
        {
          id: ATTENDEE_ID,
          organisationId: ORG_ID,
          eventId: EVENT_ID,
          userId: null,
          email: 'guest@example.test',
        },
      ],
      [],
    );

    await runWithTenantContext(makeCtx(['calendar:update-any']), () =>
      removeAttendee(ATTENDEE_ID),
    );
    expect(script.ops).toEqual(['select', 'delete']);
    expect(script.audits).toHaveLength(1);
    expect(script.audits[0]?.inTransaction).toBe(true);
  });

  it('adds and removes reminders with transactional audit logging', async () => {
    const reminderRow = {
      id: REMINDER_ID,
      organisationId: ORG_ID,
      eventId: EVENT_ID,
      minutesBefore: 60,
      channel: 'email',
      sentAt: null,
      createdAt: new Date(),
      updatedAt: new Date(),
    };
    script.results.push([makeEventRow()], [{ id: EVENT_ID }], [], [reminderRow]);

    const added = await runWithTenantContext(makeCtx(['calendar:update-any']), () =>
      addReminder(EVENT_ID, { minutesBefore: 60, channel: 'email' }),
    );
    expect(added.id).toBe(REMINDER_ID);
    expect(script.audits).toHaveLength(1);
    expect(script.audits[0]?.inTransaction).toBe(true);

    script.reset();
    script.results.push([makeEventRow()], [reminderRow], []);
    await runWithTenantContext(makeCtx(['calendar:update-any']), () =>
      removeReminder(EVENT_ID, REMINDER_ID),
    );
    expect(script.ops).toEqual(['select', 'select', 'delete']);
    expect(script.audits).toHaveLength(1);
    expect(script.audits[0]?.inTransaction).toBe(true);
  });

  it('rejects adding a reminder when the event already holds the maximum count', async () => {
    const fullReminders = Array.from({ length: 50 }, (_, i) => ({ id: `rem-${i}` }));
    script.results.push([makeEventRow()], [{ id: EVENT_ID }], fullReminders);

    await expect(
      runWithTenantContext(makeCtx(['calendar:update-any']), () =>
        addReminder(EVENT_ID, { minutesBefore: 30, channel: 'in-app' }),
      ),
    ).rejects.toBeInstanceOf(ZodError);
    expect(script.audits).toHaveLength(0);
  });

  it('formats invite email timestamp in the event timezone instead of raw UTC ISO', async () => {
    const event = makeEventRow({
      startAt: new Date('2026-10-14T22:15:00.000Z'),
      timezone: 'Australia/Sydney',
    });
    script.results.push(
      [event],
      [
        {
          id: ATTENDEE_ID,
          organisationId: ORG_ID,
          eventId: EVENT_ID,
          userId: null,
          email: 'elder@example.test',
        },
      ],
    );

    const res = await runWithTenantContext(makeCtx(['calendar:update-any']), () =>
      inviteAttendees(EVENT_ID),
    );
    expect(res).toEqual({ invited: 1, notQueued: 0 });
    expect(emailQueueSpy).toHaveBeenCalledTimes(1);
    const call = emailQueueSpy.mock.calls[0]?.[0] as { text: string };
    expect(call.text).toContain('9:15 am AEDT');
    expect(call.text).not.toContain('2026-10-14T22:15');
  });

  it('dispatches reminders configured more than 24 hours before the event', async () => {
    const now = new Date('2026-10-15T00:00:00.000Z');
    // Event is 3 days away; reminder is 72 hours (4320 minutes) before -> due now!
    const eventStart = new Date(now.getTime() + 3 * 24 * 3_600_000);
    script.results.push(
      [
        {
          reminderId: REMINDER_ID,
          minutesBefore: 4320,
          eventId: EVENT_ID,
          title: 'Committee sitting',
          startAt: eventStart,
          timezone: 'Australia/Sydney',
          location: 'Hall',
          rrule: null,
          exdate: null,
          sentAt: null,
        },
      ],
      [], // repeating events
      [{ id: ATTENDEE_ID, organisationId: ORG_ID, eventId: EVENT_ID, userId: USER_ID }],
      [],
    );

    const result = await processReminderSweep({
      organisationId: ORG_ID,
      correlationId: 'corr-1',
      now,
    });
    expect(result).toEqual({ sent: 1 });
    expect(createNotificationSpy).toHaveBeenCalledTimes(1);
  });

  it('allows an attendee with calendar:read-any to RSVP for themselves, not for others', async () => {
    const otherAttendee = {
      id: ATTENDEE_ID,
      organisationId: ORG_ID,
      eventId: EVENT_ID,
      userId: OTHER_USER_ID,
      email: null,
      responseStatus: 'needs-action',
    };
    script.results.push([otherAttendee]);

    await expect(
      runWithTenantContext(makeCtx(['calendar:read-any']), () =>
        respondAttendee(ATTENDEE_ID, 'accepted'),
      ),
    ).rejects.toBeInstanceOf(AuthorizationError);

    script.reset();
    const ownAttendee = { ...otherAttendee, userId: USER_ID };
    script.results.push([ownAttendee], [{ ...ownAttendee, responseStatus: 'accepted' }]);
    const updated = await runWithTenantContext(makeCtx(['calendar:read-any']), () =>
      respondAttendee(ATTENDEE_ID, 'accepted'),
    );
    expect(updated.responseStatus).toBe('accepted');
  });

  it('refuses force: true when calendar-resource-hard-block is enabled', async () => {
    const existing = makeEventRow({ resource: 'Hall' });
    script.results.push(
      [{ organisationId: ORG_ID, enabled: true }], // hard-block flag enabled
      [existing], // conflicting booking in resourceConflicts
    );

    await expect(
      runWithTenantContext(makeCtx(['calendar:create']), () =>
        createCalendarEvent({
          title: 'Clashing clinic',
          resource: 'Hall',
          startAt: new Date('2026-10-20T00:15:00.000Z'),
          force: true,
        }),
      ),
    ).rejects.toMatchObject({
      name: 'CalendarConflictError',
      code: 'RESOURCE_CONFLICT',
    });
    expect(script.audits).toHaveLength(0);
  });
});
