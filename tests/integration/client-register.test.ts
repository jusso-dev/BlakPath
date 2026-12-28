import { randomUUID } from 'node:crypto';
import { afterAll, beforeAll, describe, expect, it } from 'vitest';
import type { TenantContext } from '@/lib/tenancy/context';

/** A large people register on real Postgres. Skipped unless RUN_INTEGRATION=true. */
const integration = process.env.RUN_INTEGRATION === 'true' ? describe : describe.skip;

integration('people register', () => {
  const organisationId = randomUUID();
  const otherOrganisationId = randomUUID();
  const userId = randomUUID();
  const teamId = randomUUID();
  let close: (() => Promise<void>) | undefined;

  async function load() {
    const client = await import('@/db/client');
    close = () => client.sqlClient.end({ timeout: 5 });
    return {
      db: client.db,
      schema: await import('@/db/schema'),
      tenancy: await import('@/lib/tenancy/context'),
      teams: await import('@/domains/teams'),
      rights: await import('@/domains/rights-requests'),
    };
  }
  let runtime: Awaited<ReturnType<typeof load>>;

  const as = <T>(permissions: string[], work: () => Promise<T>) =>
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
  const everyone = <T>(work: () => Promise<T>) => as(['client:read-any'], work);
  const names = (rows: { displayName: string }[]) => rows.map((row) => row.displayName);

  beforeAll(async () => {
    runtime = await load();
    const { db, schema } = runtime;
    const { ensureOrganisationKey } = await import('@/domains/organisation-keys');
    await db.insert(schema.users).values({
      id: userId,
      name: 'Register Officer',
      email: `register-${userId.slice(0, 8)}@example.test`,
      emailVerified: true,
    });
    for (const id of [organisationId, otherOrganisationId]) {
      await db.insert(schema.organisations).values({
        id,
        legalName: 'Register Organisation',
        slug: `register-${id.slice(0, 8)}`,
        status: 'active',
      });
      await ensureOrganisationKey(id);
    }
    await db
      .insert(schema.teams)
      .values({ id: teamId, organisationId, name: 'Outreach', slug: 'outreach' });
    await db.insert(schema.teamMemberships).values({ organisationId, teamId, userId });
    await db.insert(schema.clients).values([
      ...Array.from({ length: 620 }, (_, index) => ({
        organisationId,
        displayName: `Person ${String(index).padStart(3, '0')}`,
      })),
      { organisationId, displayName: 'Zara Yunupiŋu', assignedTeamId: teamId },
      { organisationId, displayName: 'Zed 100%_sure' },
      { organisationId, displayName: 'Zoe Deleted', deletedAt: new Date() },
      { organisationId: otherOrganisationId, displayName: 'Zara Elsewhere' },
    ]);
  }, 60_000);
  afterAll(async () => close?.());

  it('offers everyone when linking a case or a privacy request', async () => {
    const options = names(await everyone(() => runtime.teams.listClientOptions()));
    expect(options).toHaveLength(622);
    expect(options.slice(-2)).toEqual(['Zara Yunupiŋu', 'Zed 100%_sure']);
    const forRequests = await as(
      ['client:read-any', 'report:export', 'application:read-any'],
      () => runtime.rights.listRightsRequestClients(),
    );
    expect(names(forRequests)).toEqual(options);
  });

  it('reaches everyone page by page', async () => {
    const { listClients } = runtime.teams;
    const first = await everyone(() => listClients());
    expect(first).toMatchObject({ total: 622, page: 1, pages: 7 });
    const seen = [...first.clients];
    for (let page = 2; page <= first.pages; page += 1) {
      seen.push(...(await everyone(() => listClients({ page }))).clients);
    }
    expect(new Set(seen.map((client) => client.id)).size).toBe(622);
    // An old link to a page that no longer exists, or one typed wrongly.
    expect(await everyone(() => listClients({ page: 99 }))).toMatchObject({ page: 7 });
    expect(await everyone(() => listClients({ page: 'x' }))).toMatchObject({ page: 1 });
  });

  it('finds people by part of a name, taking the search literally', async () => {
    const find = async (q: string) =>
      names((await everyone(() => runtime.teams.listClients({ q }))).clients);
    expect(await find('yunupiŋu')).toEqual(['Zara Yunupiŋu']);
    expect(await find('100%_')).toEqual(['Zed 100%_sure']);
    expect(await find('%')).toEqual(['Zed 100%_sure']);
    expect(await find('\\')).toEqual([]);
    expect(await find('Deleted')).toEqual([]);
    expect(await find('Elsewhere')).toEqual([]);
  });

  it('shows someone limited to their teams only those people', async () => {
    const assigned = <T>(work: () => Promise<T>) => as(['client:read-assigned'], work);
    expect(names(await assigned(() => runtime.teams.listClientOptions()))).toEqual([
      'Zara Yunupiŋu',
    ]);
    const page = await assigned(() => runtime.teams.listClients({ q: 'Z' }));
    expect(page).toMatchObject({ total: 1, pages: 1 });
    await expect(
      as(['meeting:create'], () => runtime.teams.listClientOptions()),
    ).rejects.toMatchObject({ name: 'AuthorizationError' });
  });
});
