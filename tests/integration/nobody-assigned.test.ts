import { randomUUID } from 'node:crypto';
import { eq } from 'drizzle-orm';
import { afterAll, beforeAll, describe, expect, it } from 'vitest';
import type { TenantContext } from '@/lib/tenancy/context';

/** Cases left behind when someone leaves. Skipped unless RUN_INTEGRATION=true. */
const integration = process.env.RUN_INTEGRATION === 'true' ? describe : describe.skip;

integration('cases nobody is looking after', () => {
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
      memberships: await import('@/domains/memberships'),
      dashboard: await import('@/domains/dashboard'),
    };
  }
  let runtime: Awaited<ReturnType<typeof load>>;

  async function organisation() {
    const id = randomUUID();
    await runtime.db.insert(runtime.schema.organisations).values({
      id,
      legalName: 'Handover Organisation',
      slug: `handover-${id.slice(0, 8)}`,
      status: 'active',
    });
    await runtime.keys.ensureOrganisationKey(id);
    return id;
  }
  async function member(organisationId: string, userId: string = randomUUID()) {
    const membershipId = randomUUID();
    await runtime.db
      .insert(runtime.schema.users)
      .values({
        id: userId,
        name: 'Case Worker',
        email: `handover-${userId}@example.test`,
        emailVerified: true,
      })
      .onConflictDoNothing();
    await runtime.db
      .insert(runtime.schema.memberships)
      .values({ id: membershipId, organisationId, userId, status: 'active' });
    return { userId, membershipId };
  }
  const as = <T>(
    organisationId: string,
    who: { userId: string; membershipId: string },
    work: () => Promise<T>,
    permissions = [
      'application:assign',
      'application:create',
      'application:read-any',
      'membership:manage',
    ],
  ) =>
    runtime.tenancy.runWithTenantContext(
      {
        organisationId,
        ...who,
        permissions: new Set(permissions),
        roles: ['integration-tester'],
        sessionId: randomUUID(),
        correlationId: randomUUID(),
        requestId: randomUUID(),
      } as unknown as TenantContext,
      work,
    );

  beforeAll(async () => {
    runtime = await load();
  });
  afterAll(async () => close?.());

  it('lists and counts them when a worker leaves, and not once someone takes over', async () => {
    const { db, schema } = runtime;
    const { applications, clients, teamMemberships, teams } = schema;
    const organisationId = await organisation();
    const manager = await member(organisationId);
    const leaver = await member(organisationId);
    const colleague = await member(organisationId);
    // Still a member somewhere else, which does not help this organisation.
    await member(await organisation(), leaver.userId);

    const run = <T>(work: () => Promise<T>, permissions?: string[]) =>
      as(organisationId, manager, work, permissions);
    async function open(
      applicantName: string,
      status: 'draft' | 'in_review' | 'decided',
      more: { currentAssigneeUserId?: string; clientId?: string } = {},
    ) {
      const { id } = await run(() =>
        runtime.applications.createApplication({ applicantName }),
      );
      await db
        .update(applications)
        .set({ status, ...more })
        .where(eq(applications.id, id));
      return id;
    }
    const teamId = randomUUID();
    await db
      .insert(teams)
      .values({ id: teamId, organisationId, name: 'Outreach', slug: 'outreach' });
    await db
      .insert(teamMemberships)
      .values({ organisationId, teamId, userId: colleague.userId });
    const clientId = randomUUID();
    await db.insert(clients).values({
      id: clientId,
      organisationId,
      displayName: 'Team person',
      assignedTeamId: teamId,
    });

    const theirs = await open('Theirs', 'in_review', {
      currentAssigneeUserId: leaver.userId,
    });
    const never = await open('Never assigned', 'in_review');
    const team = await open('With a team', 'in_review', { clientId });
    await open('Draft', 'draft');
    await open('Decided', 'decided', { currentAssigneeUserId: leaver.userId });

    const listed = async () => {
      const { items } = await run(() =>
        runtime.applications.listApplications({ assigneeUserId: 'none' }),
      );
      const { counts } = await run(() => runtime.dashboard.getOrganisationStats());
      expect(counts.applicationsNobodyAssigned).toBe(items.length);
      return items.map((item) => item.id).sort();
    };
    expect(await listed()).toEqual([never]);

    const change = (id: string, status: 'suspended' | 'active' | 'revoked') =>
      run(() => runtime.memberships.changeMemberStatus(id, status));
    await change(leaver.membershipId, 'suspended');
    expect(await listed()).toEqual([never, theirs].sort());
    await change(leaver.membershipId, 'active');
    expect(await listed()).toEqual([never]);
    await change(leaver.membershipId, 'revoked');
    // The team's only active member goes too.
    await change(colleague.membershipId, 'suspended');
    expect(await listed()).toEqual([never, team, theirs].sort());

    await change(colleague.membershipId, 'active');
    await db
      .update(applications)
      .set({ currentAssigneeUserId: colleague.userId })
      .where(eq(applications.id, theirs));
    expect(await listed()).toEqual([never]);

    // Someone who cannot see every case is not given a number they cannot check.
    const { counts } = await run(
      () => runtime.dashboard.getOrganisationStats(),
      ['report:view'],
    );
    expect(counts.applicationsNobodyAssigned).toBe(0);
  }, 30_000);
});
