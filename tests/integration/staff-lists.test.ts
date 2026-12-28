import { randomUUID } from 'node:crypto';
import { eq } from 'drizzle-orm';
import { afterAll, beforeAll, describe, expect, it } from 'vitest';
import type { TenantContext } from '@/lib/tenancy/context';

/** Who staff lists name. Skipped unless RUN_INTEGRATION=true. */
const integration = process.env.RUN_INTEGRATION === 'true' ? describe : describe.skip;

integration('lists of staff', () => {
  const organisationId = randomUUID();
  let worker: string;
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
      calendar: await import('@/domains/calendar'),
      meetings: await import('@/domains/meetings'),
      teams: await import('@/domains/teams'),
    };
  }
  let runtime: Awaited<ReturnType<typeof load>>;
  const run = <T>(work: () => Promise<T>) =>
    runtime.tenancy.runWithTenantContext(
      {
        organisationId,
        userId: worker,
        membershipId: randomUUID(),
        permissions: new Set([
          'application:read-any',
          'calendar:update-any',
          'meeting:create',
          'team:manage',
        ]),
        roles: ['integration-tester'],
        sessionId: randomUUID(),
        correlationId: randomUUID(),
        requestId: randomUUID(),
      } as unknown as TenantContext,
      work,
    );
  async function member(name: string, slug: string) {
    const { db, schema } = runtime;
    const [id, membershipId, roleId] = [randomUUID(), randomUUID(), randomUUID()];
    await db.insert(schema.users).values({
      id,
      name,
      email: `lists-${id.slice(0, 8)}@example.test`,
      emailVerified: true,
    });
    await db
      .insert(schema.memberships)
      .values({ id: membershipId, organisationId, userId: id, status: 'active' });
    await db.insert(schema.roles).values({ id: roleId, organisationId, slug, name });
    await db.insert(schema.membershipRoles).values({ membershipId, roleId });
    return id;
  }
  const names = (rows: ReadonlyArray<{ name: string }>) => rows.map(({ name }) => name);

  beforeAll(async () => {
    runtime = await load();
    await runtime.db.insert(runtime.schema.organisations).values({
      id: organisationId,
      legalName: 'Staff Lists Organisation',
      slug: `lists-${organisationId.slice(0, 8)}`,
      status: 'active',
    });
    await runtime.keys.ensureOrganisationKey(organisationId);
  });
  afterAll(async () => close?.());

  it('never names applicants, and keeps a leaver on a meeting they were at', async () => {
    const { applications, calendar, db, meetings, schema, teams } = runtime;
    await member('Applicant', 'applicant');
    await member('Representative', 'applicant-representative');
    const attended = await member('Attended then left', 'committee-member');
    const left = await member('Left', 'case-officer');
    worker = await member('Worker', 'our-own-role');

    const { id } = await run(() =>
      meetings.createMeeting({ title: 'Sitting', scheduledStart: new Date() }),
    );
    await run(() => meetings.recordAttendance(id, { userId: attended, present: true }));
    for (const userId of [attended, left]) {
      await db
        .update(schema.memberships)
        .set({ status: 'revoked' })
        .where(eq(schema.memberships.userId, userId));
    }

    const other = await run(() =>
      meetings.createMeeting({ title: 'Next', scheduledStart: new Date() }),
    );
    expect(names(await run(() => meetings.listMeetingRoster(id)))).toEqual([
      'Attended then left',
      'Worker',
    ]);
    for (const list of [
      () => meetings.listMeetingRoster(other.id),
      () => calendar.listCalendarStaffOptions(),
      () => teams.listActiveStaff(),
      () => applications.listRegisterAssignees(),
    ]) {
      expect(names(await run(list as () => Promise<Array<{ name: string }>>))).toEqual([
        'Worker',
      ]);
    }
  });
});
