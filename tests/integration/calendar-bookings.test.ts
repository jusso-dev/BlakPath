import { randomUUID } from 'node:crypto';
import { eq } from 'drizzle-orm';
import { afterAll, beforeAll, beforeEach, describe, expect, it } from 'vitest';
import type { TenantContext } from '@/lib/tenancy/context';

/** Room and resource bookings on real Postgres. Skipped unless RUN_INTEGRATION=true. */
const integration = process.env.RUN_INTEGRATION === 'true' ? describe : describe.skip;

integration('room bookings', () => {
  const userId = randomUUID();
  let organisationId: string;
  let close: (() => Promise<void>) | undefined;

  async function load() {
    const client = await import('@/db/client');
    const schema = await import('@/db/schema');
    const tenancy = await import('@/lib/tenancy/context');
    const calendar = await import('@/domains/calendar');
    close = () => client.sqlClient.end({ timeout: 5 });
    return { db: client.db, schema, tenancy, calendar };
  }
  let runtime: Awaited<ReturnType<typeof load>>;

  const run = <T>(work: () => Promise<T>) =>
    runtime.tenancy.runWithTenantContext(
      {
        organisationId,
        userId,
        membershipId: randomUUID(),
        permissions: new Set([
          'calendar:create',
          'calendar:read-any',
          'calendar:update-any',
        ]),
        roles: ['integration-tester'],
        sessionId: randomUUID(),
        correlationId: randomUUID(),
        requestId: randomUUID(),
      } as TenantContext,
      work,
    );
  type Create = Parameters<typeof runtime.calendar.createCalendarEvent>[0];
  const book = (title: string, startAt: string, more: Partial<Create> = {}) =>
    run(() =>
      runtime.calendar.createCalendarEvent({
        title,
        resource: 'Hall',
        startAt: new Date(startAt),
        ...more,
      }),
    );
  const clashes = async (...args: Parameters<typeof book>) =>
    (await book(...args)).conflicts.map((event) => event.title);
  const refused = { name: 'CalendarConflictError', code: 'RESOURCE_CONFLICT' };
  const blockDoubleBookings = () =>
    runtime.db
      .insert(runtime.schema.featureFlags)
      .values({ key: 'calendar-resource-hard-block', organisationId, enabled: true });

  beforeAll(async () => {
    runtime = await load();
    await runtime.db.insert(runtime.schema.users).values({
      id: userId,
      name: 'Bookings Officer',
      email: `bookings-${userId.slice(0, 8)}@example.test`,
      emailVerified: true,
    });
  });
  beforeEach(async () => {
    organisationId = randomUUID();
    await runtime.db.insert(runtime.schema.organisations).values({
      id: organisationId,
      legalName: 'Bookings Organisation',
      slug: `bookings-${organisationId.slice(0, 8)}`,
      status: 'active',
    });
  });
  afterAll(async () => close?.());

  it('finds a clash in a room with a long history', async () => {
    const day = 86_400_000;
    const start = Date.parse('2026-01-01T00:00:00.000Z');
    await runtime.db.insert(runtime.schema.calendarEvents).values(
      Array.from({ length: 60 }, (_, index) => ({
        organisationId,
        title: `Past ${index}`,
        resource: 'Hall',
        startAt: new Date(start + index * day),
      })),
    );
    await book('Sitting', '2027-02-01T00:00:00.000Z');
    expect(await clashes('Workshop', '2027-02-01T00:30:00.000Z')).toEqual(['Sitting']);
    expect(await clashes('Later', '2027-02-01T05:00:00.000Z')).toEqual([]);
  });

  it('lists every event, including the newest', async () => {
    const start = Date.parse('2024-01-01T00:00:00.000Z');
    await runtime.db.insert(runtime.schema.calendarEvents).values(
      Array.from({ length: 620 }, (_, index) => ({
        organisationId,
        title: `Event ${index}`,
        startAt: new Date(start + index * 86_400_000),
      })),
    );
    const { event } = await book('Just added', '2027-02-01T00:00:00.000Z');
    const events = await run(() => runtime.calendar.listCalendarEvents());
    expect(events).toHaveLength(621);
    expect(events.at(-1)?.id).toBe(event.id);
  });

  it('offers every staff member as a guest', async () => {
    const staff = Array.from({ length: 210 }, (_, index) => ({
      id: randomUUID(),
      name: `Staff ${String(index).padStart(3, '0')}`,
      email: `staff-${index}-${organisationId.slice(0, 8)}@example.test`,
      emailVerified: true,
    }));
    await runtime.db.insert(runtime.schema.users).values(staff);
    const members = await runtime.db
      .insert(runtime.schema.memberships)
      .values(
        staff.map(({ id }) => ({
          organisationId,
          userId: id,
          status: 'active' as const,
        })),
      )
      .returning({ membershipId: runtime.schema.memberships.id });
    const roleId = randomUUID();
    await runtime.db
      .insert(runtime.schema.roles)
      .values({ id: roleId, organisationId, slug: 'worker', name: 'Worker' });
    await runtime.db
      .insert(runtime.schema.membershipRoles)
      .values(members.map(({ membershipId }) => ({ membershipId, roleId })));
    const options = await run(() => runtime.calendar.listCalendarStaffOptions());
    expect(options).toHaveLength(210);
  });

  it('finds a clash with any date of a repeating booking', async () => {
    // 10 am each Monday in Sydney, which is 23:00 UTC in summer and 00:00 in winter.
    await book('Weekly circle', '2027-03-21T23:00:00.000Z', {
      rrule: 'FREQ=WEEKLY;COUNT=4',
      exdate: '20270328T230000Z',
    });
    expect(await clashes('Third week', '2027-04-05T00:15:00.000Z')).toEqual([
      'Weekly circle',
    ]);
    expect(await clashes('Skipped week', '2027-03-28T23:15:00.000Z')).toEqual([]);
    expect(await clashes('After the last', '2027-04-19T00:15:00.000Z')).toEqual([]);
    // And the other way round: a new repeating booking over a single one.
    expect(
      await clashes('Daily', '2027-04-17T00:15:00.000Z', { rrule: 'FREQ=DAILY;COUNT=5' }),
    ).toEqual(['After the last']);
  });

  it('treats an all-day event as the whole day', async () => {
    await book('Open day', '2027-02-01T22:00:00.000Z', { allDay: true });
    // 6 pm on the same Sydney day, then 8 am the next.
    expect(await clashes('Evening', '2027-02-02T07:00:00.000Z')).toEqual(['Open day']);
    expect(await clashes('Next day', '2027-02-02T21:00:00.000Z')).toEqual([]);
  });

  it('gives the room to one of two people booking at once', async () => {
    await blockDoubleBookings();
    for (let round = 1; round <= 5; round += 1) {
      const at = `2027-02-0${round}T00:00:00.000Z`;
      const results = await Promise.allSettled([book('One', at), book('Two', at)]);
      expect(results.filter((result) => result.status === 'fulfilled')).toHaveLength(1);
      expect(results.find((result) => result.status === 'rejected')).toMatchObject({
        reason: refused,
      });
    }
  });

  it('refuses a move that clashes, but not cancelling or renaming', async () => {
    const first = await book('First', '2027-02-01T00:00:00.000Z');
    const second = await book('Second', '2027-02-01T00:30:00.000Z');
    const third = await book('Third', '2027-02-01T06:00:00.000Z');
    await blockDoubleBookings();
    const update = (
      id: string,
      input: Parameters<typeof runtime.calendar.updateCalendarEvent>[1],
    ) => run(() => runtime.calendar.updateCalendarEvent(id, input));

    await expect(
      update(third.event.id, { startAt: new Date('2027-02-01T00:15:00.000Z') }),
    ).rejects.toMatchObject(refused);
    // These two clashed before double bookings were blocked.
    const renamed = await update(second.event.id, { title: 'Renamed', resource: 'Hall' });
    expect(renamed.conflicts.map((event) => event.title)).toEqual(['First']);
    const cancelled = await update(first.event.id, { status: 'cancelled' });
    expect(cancelled.conflicts).toEqual([]);
    // A cancelled event no longer holds the room, and cannot take it back.
    await expect(update(first.event.id, { status: 'scheduled' })).rejects.toMatchObject(
      refused,
    );

    const stored = await runtime.db
      .select({ title: runtime.schema.calendarEvents.title })
      .from(runtime.schema.calendarEvents)
      .where(eq(runtime.schema.calendarEvents.organisationId, organisationId));
    expect(stored).toHaveLength(3);
  });

  it('does not let an old page undo what a colleague changed', async () => {
    const { event } = await book('Sitting', '2027-02-01T00:00:00.000Z', {
      endAt: new Date('2027-02-01T01:00:00.000Z'),
    });
    const { calendar } = runtime;
    const update = (input: Parameters<typeof calendar.updateCalendarEvent>[1]) =>
      run(() => calendar.updateCalendarEvent(event.id, input));
    const time = { startAt: event.startAt, endAt: event.endAt };
    const conflict = { code: 'CONCURRENCY_CONFLICT', status: 409 };

    // As the page sends them: times and nulls as JSON.
    const seen = JSON.parse(JSON.stringify(time)) as typeof time;
    await update({ status: 'cancelled', expected: { status: 'scheduled' } });
    await expect(
      update({ status: 'completed', expected: { status: 'scheduled' } }),
    ).rejects.toMatchObject(conflict);
    // Someone changing something else is not a clash, and does not bring it back.
    const renamed = await update({ title: 'New name', expected: { title: 'Sitting' } });
    expect(renamed.event).toMatchObject({ title: 'New name', status: 'cancelled' });

    // Dragging it, from a page loaded before a colleague made it repeat.
    const once = { ...seen, allDay: false, rrule: null };
    await update({ rrule: 'FREQ=WEEKLY;COUNT=4', expected: once });
    await expect(
      update({ startAt: new Date('2027-01-31T00:00:00.000Z'), expected: once }),
    ).rejects.toMatchObject(conflict);

    const later = new Date('2027-02-01T03:00:00.000Z');
    const moves = await Promise.allSettled([
      update({ endAt: later, expected: seen }),
      update({ endAt: new Date('2027-02-01T04:00:00.000Z'), expected: seen }),
    ]);
    expect(moves.filter((move) => move.status === 'fulfilled')).toHaveLength(1);
    expect(moves.find((move) => move.status === 'rejected')).toMatchObject({
      reason: conflict,
    });
  });

  it('refuses force: true on create and update when hard-block is enabled', async () => {
    await blockDoubleBookings();
    await book('Booked', '2027-02-05T00:00:00.000Z');
    const other = await book('Other', '2027-02-05T06:00:00.000Z');

    await expect(
      book('Forced create', '2027-02-05T00:15:00.000Z', { force: true }),
    ).rejects.toMatchObject(refused);

    await expect(
      run(() =>
        runtime.calendar.updateCalendarEvent(other.event.id, {
          startAt: new Date('2027-02-05T00:15:00.000Z'),
          force: true,
        }),
      ),
    ).rejects.toMatchObject(refused);
  });

  it('rejects linking a soft-deleted meeting and mutating attendees on a soft-deleted event', async () => {
    const deletedMeetingId = randomUUID();
    await runtime.db.insert(runtime.schema.meetings).values({
      id: deletedMeetingId,
      organisationId,
      title: 'Archived sitting',
      scheduledStart: new Date('2027-02-06T00:00:00.000Z'),
      deletedAt: new Date(),
    });
    await expect(
      book('Linked to deleted meeting', '2027-02-06T00:00:00.000Z', {
        meetingId: deletedMeetingId,
      }),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });

    const { event } = await book('Short-lived event', '2027-02-07T00:00:00.000Z');
    const attendee = await run(() =>
      runtime.calendar.addAttendee(event.id, { email: 'guest@example.test' }),
    );
    await runtime.db
      .update(runtime.schema.calendarEvents)
      .set({ deletedAt: new Date() })
      .where(eq(runtime.schema.calendarEvents.id, event.id));

    await expect(
      run(() => runtime.calendar.respondAttendee(attendee.id, 'accepted')),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
    await expect(
      run(() => runtime.calendar.removeAttendee(attendee.id)),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
  });
});
