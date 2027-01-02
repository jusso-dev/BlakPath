import { afterAll, describe, expect, it, vi } from 'vitest';

/**
 * Crash mid-reminder sweep → no duplicate notifications (and so no duplicate
 * emails) on retry. Real Postgres exercises the unique (organisation_id,
 * dedupe_key) index; the queue is faked with BullMQ's stable-job-id semantics
 * and made to fail once, part-way through the attendee loop.
 */

const queue = vi.hoisted(() => ({
  jobIds: new Set<string>(),
  offers: 0,
  failOnOffer: 2 as number | null,
}));

vi.mock('@/lib/queues', () => ({
  QueueName: { Notification: 'notification' },
  addJob: async (_q: string, _n: string, _p: unknown, options: { jobId: string }) => {
    queue.offers += 1;
    if (queue.failOnOffer === queue.offers) {
      queue.failOnOffer = null;
      throw new Error('simulated worker crash mid-sweep');
    }
    queue.jobIds.add(options.jobId);
    return options.jobId;
  },
}));

const integration = process.env.RUN_INTEGRATION === 'true' ? describe : describe.skip;

integration('reminder sweep idempotency', () => {
  let cleanup: (() => Promise<void>) | undefined;
  let close: (() => Promise<void>) | undefined;

  afterAll(async () => {
    await cleanup?.();
    await close?.();
  });

  it('re-runs a crashed sweep without duplicating per-user notifications', async () => {
    const [{ db, sqlClient }, schema, calendar, { uuidv7 }, drizzle] = await Promise.all([
      import('@/db/client'),
      import('@/db/schema'),
      import('@/domains/calendar/service'),
      import('uuidv7'),
      import('drizzle-orm'),
    ]);
    const orgId = uuidv7();
    const userIds = [uuidv7(), uuidv7(), uuidv7()];
    const eventId = uuidv7();
    const reminderId = uuidv7();
    cleanup = async () => {
      await db
        .delete(schema.organisations)
        .where(drizzle.eq(schema.organisations.id, orgId));
      await db.delete(schema.users).where(drizzle.inArray(schema.users.id, userIds));
    };
    close = () => sqlClient.end({ timeout: 5 });

    await db.insert(schema.organisations).values({
      id: orgId,
      legalName: 'Reminder Sweep Test Organisation',
      slug: `reminder-sweep-${orgId}`,
      status: 'active',
    });
    await db.insert(schema.users).values(
      userIds.map((id, i) => ({
        id,
        name: `Reminder Tester ${i}`,
        email: `reminder-${id}@example.test`,
      })),
    );
    // Active members who want email copies, so each notice offers a delivery job.
    await db.insert(schema.memberships).values(
      userIds.map((userId) => ({
        organisationId: orgId,
        userId,
        status: 'active' as const,
        emailNotifications: true,
      })),
    );
    const now = new Date('2026-10-14T22:00:00Z');
    await db.insert(schema.calendarEvents).values({
      id: eventId,
      organisationId: orgId,
      title: 'Case conference',
      startAt: new Date(now.getTime() + 15 * 60_000),
      timezone: 'Australia/Sydney',
    });
    await db
      .insert(schema.calendarEventAttendees)
      .values(userIds.map((userId) => ({ organisationId: orgId, eventId, userId })));
    await db.insert(schema.calendarEventReminders).values({
      id: reminderId,
      organisationId: orgId,
      eventId,
      minutesBefore: 30,
    });

    const input = { organisationId: orgId, correlationId: 'reminder-sweep-test', now };
    await expect(calendar.processReminderSweep(input)).rejects.toThrow(
      'simulated worker crash',
    );
    const [afterCrash] = await db
      .select({ sentAt: schema.calendarEventReminders.sentAt })
      .from(schema.calendarEventReminders)
      .where(drizzle.eq(schema.calendarEventReminders.id, reminderId));
    expect(afterCrash?.sentAt).toBeNull();

    // BullMQ retries the sweep job.
    await calendar.processReminderSweep(input);

    const rows = await db
      .select({
        id: schema.notifications.id,
        userId: schema.notifications.userId,
        body: schema.notifications.body,
      })
      .from(schema.notifications)
      .where(drizzle.eq(schema.notifications.organisationId, orgId));
    expect(rows).toHaveLength(userIds.length);
    expect(new Set(rows.map((r) => r.userId))).toEqual(new Set(userIds));
    // One delivery job per notification, whatever the number of offers.
    expect(queue.jobIds).toEqual(new Set(rows.map((r) => r.id)));
    // Local time, not raw UTC.
    expect(rows[0]?.body).toContain('9:15 am AEDT');
    expect(rows[0]?.body).not.toContain('T22:15');

    // A third run is a no-op: the reminder is marked sent.
    await expect(calendar.processReminderSweep(input)).resolves.toEqual({ sent: 0 });
  }, 30_000);

  it('reminds people of every date, and again when the time changes', async () => {
    const { db } = await import('@/db/client');
    const schema = await import('@/db/schema');
    const calendar = await import('@/domains/calendar');
    const { runWithTenantContext } = await import('@/lib/tenancy/context');
    const { eq } = await import('drizzle-orm');
    const { randomUUID } = await import('node:crypto');
    const organisationId = randomUUID();
    const userId = randomUUID();
    await db.insert(schema.organisations).values({
      id: organisationId,
      legalName: 'Repeating Reminder Organisation',
      slug: `reminders-${organisationId.slice(0, 8)}`,
      status: 'active',
    });
    const suspendedUserId = randomUUID();
    await db.insert(schema.users).values([
      {
        id: userId,
        name: 'Repeat Tester',
        email: `repeat-${userId.slice(0, 8)}@example.test`,
      },
      {
        id: suspendedUserId,
        name: 'Suspended Attendee',
        email: `suspended-${suspendedUserId.slice(0, 8)}@example.test`,
      },
    ]);
    await db.insert(schema.memberships).values([
      {
        organisationId,
        userId,
        status: 'active',
        emailNotifications: false,
      },
      {
        organisationId,
        userId: suspendedUserId,
        status: 'suspended',
        emailNotifications: true,
      },
    ]);
    const context = {
      organisationId,
      userId,
      membershipId: randomUUID(),
      permissions: new Set(['calendar:create', 'calendar:update-any']),
      roles: ['integration-tester'],
      sessionId: randomUUID(),
      correlationId: randomUUID(),
      requestId: randomUUID(),
    } as Parameters<typeof runWithTenantContext>[0];
    const run = <T>(work: () => Promise<T>) => runWithTenantContext(context, work);
    async function add(title: string, startAt: string, rrule?: string) {
      const { event } = await run(() =>
        calendar.createCalendarEvent({
          title,
          startAt: new Date(startAt),
          ...(rrule ? { rrule } : {}),
        }),
      );
      await db.insert(schema.calendarEventAttendees).values([
        { organisationId, eventId: event.id, userId },
        { organisationId, eventId: event.id, userId: suspendedUserId },
      ]);
      await run(() => calendar.addReminder(event.id, { minutesBefore: 60 }));
      return event.id;
    }
    const sweep = async (now: string) => {
      const input = { organisationId, correlationId: 'repeat', now: new Date(now) };
      const { sent } = await calendar.processReminderSweep(input);
      expect(await calendar.processReminderSweep(input)).toEqual({ sent: 0 });
      return sent;
    };
    const bodies = async () =>
      (
        await db
          .select({ body: schema.notifications.body })
          .from(schema.notifications)
          .where(eq(schema.notifications.organisationId, organisationId))
          .orderBy(schema.notifications.createdAt)
      ).map((row) => row.body);

    await add('Circle', '2027-02-01T00:00:00.000Z', 'FREQ=WEEKLY;COUNT=3');
    expect(await sweep('2027-01-31T23:05:00.000Z')).toBe(1);
    expect(await sweep('2027-02-04T00:00:00.000Z')).toBe(0);
    expect(await sweep('2027-02-07T23:05:00.000Z')).toBe(1);
    expect(await sweep('2027-02-14T23:05:00.000Z')).toBe(1);
    expect(await sweep('2027-02-21T23:05:00.000Z')).toBe(0);
    const weekly = await bodies();
    expect(weekly.map((body) => /\d+ February/.exec(body ?? '')?.[0])).toEqual([
      '1 February',
      '8 February',
      '15 February',
    ]);

    // Suspended attendees receive no calendar reminders.
    const suspendedNotices = await db
      .select({ id: schema.notifications.id })
      .from(schema.notifications)
      .where(eq(schema.notifications.userId, suspendedUserId));
    expect(suspendedNotices).toHaveLength(0);

    // Someone who declines hears nothing more, unless they change their mind.
    const declined = await add(
      'Workshop',
      '2027-02-24T00:00:00.000Z',
      'FREQ=DAILY;COUNT=3',
    );
    const answer = (responseStatus: string) =>
      db
        .update(schema.calendarEventAttendees)
        .set({ responseStatus })
        .where(eq(schema.calendarEventAttendees.eventId, declined));
    expect(await sweep('2027-02-23T23:05:00.000Z')).toBe(1);
    await answer('declined');
    expect(await sweep('2027-02-24T23:05:00.000Z')).toBe(0);
    await answer('tentative');
    expect(await sweep('2027-02-25T23:05:00.000Z')).toBe(1);

    // Reminded of 11 am, then it moves to 11.30 am.
    const moved = await add('Sitting', '2027-03-01T00:00:00.000Z');
    expect(await sweep('2027-02-28T23:05:00.000Z')).toBe(1);
    const update = (input: Parameters<typeof calendar.updateCalendarEvent>[1]) =>
      run(() => calendar.updateCalendarEvent(moved, input));
    await update({ title: 'Renamed' });
    expect(await sweep('2027-02-28T23:10:00.000Z')).toBe(0);
    await update({ startAt: new Date('2027-03-01T00:30:00.000Z') });
    expect(await sweep('2027-02-28T23:35:00.000Z')).toBe(1);
    expect((await bodies()).at(-1)).toContain('11:30 am');
  }, 30_000);
});
