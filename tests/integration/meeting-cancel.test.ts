import { randomUUID } from 'node:crypto';
import { eq } from 'drizzle-orm';
import { afterAll, beforeAll, beforeEach, describe, expect, it } from 'vitest';
import type { TenantContext } from '@/lib/tenancy/context';

/** Cases whose sitting goes away. Skipped unless RUN_INTEGRATION=true. */
const integration = process.env.RUN_INTEGRATION === 'true' ? describe : describe.skip;

integration('cancelling a meeting', () => {
  const userId = randomUUID();
  let organisationId: string;
  let close: (() => Promise<void>) | undefined;

  async function load() {
    const client = await import('@/db/client');
    close = () => client.sqlClient.end({ timeout: 5 });
    return {
      db: client.db,
      schema: await import('@/db/schema'),
      tenancy: await import('@/lib/tenancy/context'),
      keys: await import('@/domains/organisation-keys'),
      applications: await import('@/domains/applications'),
      meetings: await import('@/domains/meetings'),
    };
  }
  let runtime: Awaited<ReturnType<typeof load>>;

  const run = <T>(
    work: () => Promise<T>,
    permissions = ['application:create', 'meeting:create', 'meeting:agenda-manage'],
  ) =>
    runtime.tenancy.runWithTenantContext(
      {
        organisationId,
        userId,
        membershipId: randomUUID(),
        permissions: new Set(permissions),
        roles: ['integration-tester'],
        sessionId: randomUUID(),
        correlationId: randomUUID(),
        requestId: randomUUID(),
      } as unknown as TenantContext,
      work,
    );
  const inDays = (days: number) => new Date(Date.now() + days * 86_400_000);
  const meeting = async (days = 7) =>
    (
      await run(() =>
        runtime.meetings.createMeeting({
          title: 'Sitting',
          scheduledStart: inDays(days),
        }),
      )
    ).id;
  async function readyCase() {
    const { id } = await run(() =>
      runtime.applications.createApplication({ applicantName: 'Waiting' }),
    );
    await runtime.db
      .update(runtime.schema.applications)
      .set({ status: 'ready_for_committee' })
      .where(eq(runtime.schema.applications.id, id));
    return id;
  }
  const add = (meetingId: string, applicationId: string) =>
    run(() => runtime.meetings.addAgendaItem(meetingId, { applicationId }));
  const cancel = (meetingId: string, permissions?: string[]) =>
    run(() => runtime.meetings.cancelMeeting(meetingId), permissions);
  async function statusOf(id: string) {
    const { applications } = runtime.schema;
    const [row] = await runtime.db
      .select({ status: applications.status })
      .from(applications)
      .where(eq(applications.id, id));
    return row?.status;
  }
  const propose = (applicationId: string, meetingId: string, status = 'proposed') =>
    runtime.db.insert(runtime.schema.decisions).values({
      organisationId,
      applicationId,
      meetingId,
      proposedByUserId: userId,
      proposedOutcome: 'confirmed',
      rationale: 'Recorded by people.',
      status,
    } as typeof runtime.schema.decisions.$inferInsert);

  beforeAll(async () => {
    runtime = await load();
    await runtime.db.insert(runtime.schema.users).values({
      id: userId,
      name: 'Committee Secretary',
      email: `cancel-${userId.slice(0, 8)}@example.test`,
      emailVerified: true,
    });
  });
  beforeEach(async () => {
    organisationId = randomUUID();
    await runtime.db.insert(runtime.schema.organisations).values({
      id: organisationId,
      legalName: 'Cancelled Meeting Organisation',
      slug: `cancel-${organisationId.slice(0, 8)}`,
      status: 'active',
    });
    await runtime.keys.ensureOrganisationKey(organisationId);
  });
  afterAll(async () => close?.());

  it('returns its cases to waiting, unless they are still going to be heard', async () => {
    const [first, second, held] = [await meeting(), await meeting(14), await meeting(-7)];
    const only = await readyCase();
    const alsoLater = await readyCase();
    const alsoPast = await readyCase();
    const voting = await readyCase();
    for (const id of [only, alsoLater, alsoPast, voting]) await add(first, id);
    await add(second, alsoLater);
    await add(held, alsoPast);
    await propose(voting, first);
    expect(await statusOf(only)).toBe('in_committee');

    // Someone who may schedule meetings but not manage agendas can still cancel.
    expect((await cancel(first, ['meeting:create'])).meeting.status).toBe('cancelled');
    expect(await statusOf(only)).toBe('ready_for_committee');
    expect(await statusOf(alsoLater)).toBe('in_committee');
    // A sitting a week ago will not hear it now.
    expect(await statusOf(alsoPast)).toBe('ready_for_committee');
    expect(await statusOf(voting)).toBe('in_committee');

    // It can go straight onto another agenda, but not back onto this one.
    await expect(add(first, only)).rejects.toMatchObject({ code: 'POLICY_DENIED' });
    await add(second, only);
    expect(await statusOf(only)).toBe('in_committee');
    // Cancelling again is harmless.
    expect((await cancel(first)).meeting.status).toBe('cancelled');
    expect(await statusOf(only)).toBe('in_committee');
  }, 30_000);

  it('leaves no case stranded when it is added as the meeting is cancelled', async () => {
    for (let round = 0; round < 8; round += 1) {
      const id = await meeting();
      const [single, bulk] = [await readyCase(), await readyCase()];
      const results = await Promise.allSettled([
        add(id, single),
        run(() => runtime.meetings.bulkAddAgendaItems(id, { applicationIds: [bulk] })),
        cancel(id),
      ]);
      expect(results[2].status).toBe('fulfilled');
      expect(await statusOf(single)).toBe('ready_for_committee');
      expect(await statusOf(bulk)).toBe('ready_for_committee');
    }
  }, 60_000);

  it('keeps a case that goes on another agenda as its meeting is cancelled', async () => {
    for (let round = 0; round < 8; round += 1) {
      const [first, second] = [await meeting(), await meeting(14)];
      const applicationId = await readyCase();
      await add(first, applicationId);
      await Promise.all([cancel(first), add(second, applicationId)]);
      expect(await statusOf(applicationId)).toBe('in_committee');
    }
  }, 60_000);

  it('returns a case taken off its only agenda', async () => {
    const id = await meeting();
    const applicationId = await readyCase();
    const item = await add(id, applicationId);
    const removed = await run(
      () => runtime.meetings.removeAgendaItem(item.id),
      ['meeting:agenda-manage'],
    );
    expect(removed).toEqual({ casesNotReturned: 0 });
    expect(await statusOf(applicationId)).toBe('ready_for_committee');
  });

  it('refuses to cancel a meeting that was held', async () => {
    const heldError = { code: 'MEETING_HELD', status: 409 };
    const minuted = await meeting();
    await run(() => runtime.meetings.recordMinutes(minuted, { minutes: 'Heard.' }));
    await expect(cancel(minuted)).rejects.toMatchObject(heldError);
    const decided = await meeting();
    await propose(await readyCase(), decided, 'finalised');
    await expect(cancel(decided)).rejects.toMatchObject(heldError);
    await expect(cancel(await meeting(), ['meeting:pack-access'])).rejects.toMatchObject({
      name: 'AuthorizationError',
    });
  });

  it('keeps the agenda as a record and takes no minutes once cancelled', async () => {
    const id = await meeting();
    const item = await add(id, await readyCase());
    expect(await cancel(id)).toMatchObject({ casesNotReturned: 0 });
    const refused = { name: 'AuthorizationError', code: 'POLICY_DENIED' };
    const { meetings } = runtime;
    await expect(run(() => meetings.removeAgendaItem(item.id))).rejects.toMatchObject(
      refused,
    );
    await expect(
      run(() => meetings.recordMinutes(id, { minutes: 'Not held.' })),
    ).rejects.toMatchObject(refused);
    await expect(
      run(() => meetings.attestQuorum(id, { present: true })),
    ).rejects.toMatchObject(refused);
    expect(await run(() => meetings.listAgenda(id))).toHaveLength(1);
  });

  it('changes a meeting without undoing what a colleague changed', async () => {
    const id = await meeting();
    const { meetings } = runtime;
    const update = (input: Parameters<typeof meetings.updateMeeting>[1]) =>
      run(() => meetings.updateMeeting(id, input));
    const opened = await run(() => meetings.getMeeting(id));
    // As the page sends them: times as text.
    const seen = {
      scheduledStart: opened.scheduledStart.toISOString(),
      scheduledEnd: null,
    };
    const later = inDays(9);
    const moved = await update({
      scheduledStart: later,
      scheduledEnd: new Date(later.getTime() + 3_600_000),
      expected: seen,
    });
    expect(moved.scheduledStart).toEqual(later);
    await expect(
      update({ scheduledStart: inDays(3), expected: seen }),
    ).rejects.toMatchObject({ code: 'CONCURRENCY_CONFLICT', status: 409 });
    // A different field is not a clash, and leaves the new time alone.
    const renamed = await update({
      title: 'Special sitting',
      location: 'Hall',
      expected: { title: 'Sitting', location: null },
    });
    expect(renamed).toMatchObject({
      title: 'Special sitting',
      location: 'Hall',
      scheduledStart: later,
    });
    // The end is checked against the new start, wherever each came from.
    await expect(update({ scheduledStart: inDays(20) })).rejects.toMatchObject({
      name: 'ZodError',
    });
    await expect(
      update({ scheduledStart: null as unknown as string }),
    ).rejects.toMatchObject({ name: 'ZodError' });
    expect((await update({ scheduledEnd: null, location: '' })).location).toBeNull();

    await run(() => meetings.recordMinutes(id, { minutes: 'Heard.' }));
    await expect(update({ title: 'Too late' })).rejects.toMatchObject({
      code: 'MEETING_HELD',
    });
    const off = await meeting();
    await cancel(off);
    await expect(
      run(() => meetings.updateMeeting(off, { title: 'Back on' })),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
    await expect(
      run(() => meetings.updateMeeting(id, { title: 'No' }), ['meeting:agenda-manage']),
    ).rejects.toMatchObject({ name: 'AuthorizationError' });
  });

  it('tells the committee when a coming meeting is moved or cancelled', async () => {
    const { schema, db, meetings } = runtime;
    const member = async (permissionKey: string, status: 'active' | 'suspended') => {
      const [id, membershipId, roleId] = [randomUUID(), randomUUID(), randomUUID()];
      await db.insert(schema.users).values({
        id,
        name: 'Member',
        email: `committee-${id.slice(0, 8)}@example.test`,
        emailVerified: true,
      });
      await db
        .insert(schema.memberships)
        .values({ id: membershipId, organisationId, userId: id, status });
      await db.insert(schema.roles).values({
        id: roleId,
        organisationId,
        slug: `role-${roleId.slice(0, 8)}`,
        name: 'Role',
        isSystem: false,
      });
      await db.insert(schema.rolePermissions).values({ roleId, permissionKey });
      await db.insert(schema.membershipRoles).values({ membershipId, roleId });
      return id;
    };
    const voter = await member('decision:vote', 'active');
    await member('decision:vote', 'suspended');
    await member('application:read-own', 'active');
    const told = async () =>
      (
        await db
          .select({
            userId: schema.notifications.userId,
            type: schema.notifications.type,
            body: schema.notifications.body,
          })
          .from(schema.notifications)
          .where(eq(schema.notifications.organisationId, organisationId))
          .orderBy(schema.notifications.createdAt)
      ).map((row) => [row.userId, row.type, row.body?.includes('Hall')]);

    const id = await meeting();
    const update = (input: Parameters<typeof meetings.updateMeeting>[1]) =>
      run(() => meetings.updateMeeting(id, input));
    await update({ title: 'Renamed only' });
    await update({ title: 'Renamed only' });
    expect(await told()).toEqual([]);
    await update({ location: 'Hall' });
    await cancel(id);
    await cancel(id);
    await cancel(await meeting(-7));
    expect(await told()).toEqual([
      [voter, 'meeting.changed', true],
      [voter, 'meeting.cancelled', false],
    ]);
  });
});
