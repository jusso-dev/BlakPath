import { randomUUID } from 'node:crypto';
import { beforeAll, describe, expect, it } from 'vitest';

/**
 * Keyset paging over the application register. Rows that share a millisecond
 * (but not a microsecond) must each appear exactly once, in order, and only
 * for the caller's organisation. Skipped unless RUN_INTEGRATION=true.
 */
const integration =
  process.env.RUN_INTEGRATION === 'true' ? describe.sequential : describe.skip;

async function loadRuntime() {
  const [client, schema, tenancy, applications, organisationKeys] = await Promise.all([
    import('@/db/client'),
    import('@/db/schema'),
    import('@/lib/tenancy/context'),
    import('@/domains/applications'),
    import('@/domains/organisation-keys'),
  ]);
  return { ...client, schema, tenancy, applications, organisationKeys };
}

type Runtime = Awaited<ReturnType<typeof loadRuntime>>;

integration('application register keyset paging', () => {
  let runtime: Runtime;

  async function tenant(label: string) {
    const organisationId = randomUUID();
    const userId = randomUUID();
    const membershipId = randomUUID();
    const suffix = randomUUID().slice(0, 8);
    await runtime.db.insert(runtime.schema.users).values({
      id: userId,
      name: `Paging ${label}`,
      email: `paging-${label}-${suffix}@example.test`,
      emailVerified: true,
    });
    await runtime.db.insert(runtime.schema.organisations).values({
      id: organisationId,
      legalName: `Paging ${label}`,
      slug: `paging-${label}-${suffix}`,
      status: 'active',
    });
    await runtime.db.insert(runtime.schema.memberships).values({
      id: membershipId,
      organisationId,
      userId,
      status: 'active',
    });
    await runtime.organisationKeys.ensureOrganisationKey(organisationId);
    return {
      userId,
      organisationId,
      membershipId,
      permissions: new Set(['application:create', 'application:read-any']),
      roles: ['integration-tester'],
      sessionId: randomUUID(),
      correlationId: randomUUID(),
      requestId: randomUUID(),
    };
  }

  beforeAll(async () => {
    runtime = await loadRuntime();
  });

  it('walks every row once across a shared millisecond, scoped to the tenant', async () => {
    const mine = await tenant('mine');
    const theirs = await tenant('theirs');

    const created: string[] = [];
    for (let index = 0; index < 5; index += 1) {
      const row = await runtime.tenancy.runWithTenantContext(mine, () =>
        runtime.applications.createApplication({
          applicantName: `Paging Person ${index}`,
        }),
      );
      created.push(row.id);
    }
    const other = await runtime.tenancy.runWithTenantContext(theirs, () =>
      runtime.applications.createApplication({ applicantName: 'Other Tenant Person' }),
    );

    // Same millisecond, different microseconds: a millisecond cursor would
    // skip or repeat rows here.
    for (const [index, id] of created.entries()) {
      const at = `2026-01-01T00:00:00.123${String(100 + index * 10).padStart(3, '0')}Z`;
      await runtime.sqlClient`
        update applications set created_at = ${at}::timestamptz where id = ${id}
      `;
    }
    await runtime.sqlClient`
      update applications set created_at = '2026-01-01T00:00:00.123120Z'::timestamptz
      where id = ${other.id}
    `;

    const seen: string[] = [];
    let cursor: string | undefined;
    for (let page = 0; page < 10; page += 1) {
      const result = await runtime.tenancy.runWithTenantContext(mine, () =>
        runtime.applications.listApplications({
          limit: 2,
          ...(cursor ? { cursor } : {}),
        }),
      );
      seen.push(...result.items.map((item) => item.id));
      if (!result.nextCursor) break;
      cursor = result.nextCursor;
    }

    expect(seen).toEqual([...created].reverse());
    expect(seen).not.toContain(other.id);
  });

  it('offers every open case for an agenda, the longest waiting first', async () => {
    const { applications, clients } = runtime.schema;
    const mine = await tenant('agenda');
    const theirs = await tenant('agenda-other');
    const chair = {
      ...mine,
      permissions: new Set(['application:read-any', 'meeting:agenda-manage']),
    };
    type Status = (typeof applications.$inferInsert)['status'];
    // Plain rows are enough here: only the reference and status are read.
    const row = (
      organisationId: string,
      reference: string,
      status: Status,
      day: number,
      more: Partial<typeof applications.$inferInsert> = {},
    ) => ({
      organisationId,
      reference: `${reference}-${organisationId.slice(0, 8)}`,
      applicantName: 'sealed',
      status,
      createdAt: new Date(Date.UTC(2026, 0, 1 + day)),
      ...more,
    });
    const own = mine.organisationId;
    const clientId = randomUUID();
    await runtime.db
      .insert(clients)
      .values({ id: clientId, organisationId: own, displayName: 'No team' });
    await runtime.db
      .insert(applications)
      .values([
        row(own, 'OLDEST', 'ready_for_committee', 0),
        row(own, 'SITTING', 'in_committee', 1),
        ...Array.from({ length: 150 }, (_, index) =>
          row(own, `CASE${index}`, 'in_review', 10 + index),
        ),
        row(own, 'ASSIGNED', 'submitted', 200, { currentAssigneeUserId: mine.userId }),
        row(own, 'DRAFT', 'draft', 300),
        row(own, 'DECIDED', 'decided', 300),
        row(own, 'CLOSED', 'closed', 300),
        row(own, 'DELETED', 'in_review', 300, { deletedAt: new Date() }),
        row(theirs.organisationId, 'FOREIGN', 'ready_for_committee', 0),
      ]);
    const offered = async (context: typeof chair) =>
      (
        await runtime.tenancy.runWithTenantContext(
          context as Parameters<typeof runtime.tenancy.runWithTenantContext>[0],
          () => runtime.applications.listAgendaCases(),
        )
      ).map((item) => item.reference.split('-')[0]);

    const all = await offered(chair);
    expect(all).toHaveLength(153);
    expect(all.slice(0, 3)).toEqual(['OLDEST', 'SITTING', 'CASE0']);
    expect(all.at(-1)).toBe('ASSIGNED');
    // Someone who cannot read every case is offered only their own.
    const limited = new Set(['application:read-assigned', 'meeting:agenda-manage']);
    expect(await offered({ ...mine, permissions: limited })).toEqual(['ASSIGNED']);
    await expect(offered({ ...mine, permissions: new Set() })).rejects.toMatchObject({
      name: 'AuthorizationError',
    });
  });
});
