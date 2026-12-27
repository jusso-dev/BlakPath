import { randomUUID } from 'node:crypto';
import { afterAll, afterEach, beforeAll, describe, expect, it, vi } from 'vitest';
import { ConcurrencyConflictError } from '@/lib/concurrency/error';
import type { Permission } from '@/lib/permissions/catalog';
import type { TenantContext } from '@/lib/tenancy/context';

/**
 * Database proof for the rights-request register (#46): create, transition,
 * one winner in a race, cross-tenant refusal, case-level visibility and sealed
 * columns. Skipped unless RUN_INTEGRATION=true and DATABASE_URL points at a
 * migrated database.
 */
const integration =
  process.env.RUN_INTEGRATION === 'true' ? describe.sequential : describe.skip;

const CANARY = {
  requesterName: 'Rights Canary Name',
  requesterContact: 'rights-canary@example.test',
  notes: 'rights-notes-canary',
  extensionNote: 'rights-extension-canary',
  outcomeNote: 'rights-outcome-canary',
} as const;

const OFFICE: Permission[] = [
  'correspondence:send',
  'application:create',
  'application:read-any',
  'client:read-any',
];
const CASE_WORKER: Permission[] = [
  'correspondence:send',
  'application:read-assigned',
  'client:read-assigned',
];

async function loadRuntime() {
  const [client, schema, tenancy, applications, rights, keys, backfill, verify, drizzle] =
    await Promise.all([
      import('@/db/client'),
      import('@/db/schema'),
      import('@/lib/tenancy/context'),
      import('@/domains/applications'),
      import('@/domains/rights-requests'),
      import('@/domains/organisation-keys'),
      import('@/lib/encryption/backfill'),
      import('@/lib/encryption/verify'),
      import('drizzle-orm'),
    ]);
  return {
    ...client,
    schema,
    tenancy,
    applications,
    rights,
    keys,
    backfill,
    verify,
    drizzle,
  };
}

type Runtime = Awaited<ReturnType<typeof loadRuntime>>;

interface Tenant {
  organisationId: string;
  office: TenantContext;
  caseWorker: TenantContext;
  applicationId: string;
  reference: string;
  clientId: string;
}

type ClaimHost = { __blakpathClaimBarrier?: () => Promise<void> };

/** Hold both writers after their reads, so the conditional update decides. */
async function race<T>(
  attempts: readonly (() => Promise<T>)[],
): Promise<PromiseSettledResult<T>[]> {
  let arrived = 0;
  let release: () => void = () => undefined;
  const gate = new Promise<void>((resolve) => {
    release = resolve;
  });
  (globalThis as ClaimHost).__blakpathClaimBarrier = async () => {
    arrived += 1;
    if (arrived >= attempts.length) release();
    await gate;
  };
  try {
    return await Promise.allSettled(attempts.map((attempt) => attempt()));
  } finally {
    delete (globalThis as ClaimHost).__blakpathClaimBarrier;
  }
}

integration('rights requests', () => {
  let rt: Runtime;
  let home: Tenant;
  let away: Tenant;
  const userIds: string[] = [];
  const extraTenants: Tenant[] = [];

  async function makeTenant(label: string): Promise<Tenant> {
    const organisationId = randomUUID();
    const suffix = organisationId.slice(0, 8);
    await rt.db.insert(rt.schema.organisations).values({
      id: organisationId,
      legalName: `Rights Request ${label}`,
      slug: `rights-${label}-${suffix}`,
      status: 'active',
    });
    await rt.keys.ensureOrganisationKey(organisationId);

    async function member(role: string, permissions: Permission[]) {
      const userId = randomUUID();
      const membershipId = randomUUID();
      userIds.push(userId);
      await rt.db.insert(rt.schema.users).values({
        id: userId,
        name: `Rights ${role}`,
        email: `rights-${role}-${suffix}@example.test`,
        emailVerified: true,
      });
      await rt.db
        .insert(rt.schema.memberships)
        .values({ id: membershipId, organisationId, userId, status: 'active' });
      return {
        organisationId,
        userId,
        membershipId,
        permissions: new Set<string>(permissions),
        roles: ['integration-tester'],
        sessionId: randomUUID(),
        correlationId: randomUUID(),
        requestId: randomUUID(),
      } satisfies TenantContext;
    }

    const office = await member('office', OFFICE);
    const caseWorker = await member('worker', CASE_WORKER);
    const application = await rt.tenancy.runWithTenantContext(office, () =>
      rt.applications.createApplication({ applicantName: `Fixture ${label}` }),
    );
    const clientId = randomUUID();
    await rt.db.insert(rt.schema.clients).values({
      id: clientId,
      organisationId,
      displayName: `Fixture client ${label}`,
    });
    return {
      organisationId,
      office,
      caseWorker,
      applicationId: application.id,
      reference: application.reference,
      clientId,
    };
  }

  const as = <T>(context: TenantContext, fn: () => Promise<T>) =>
    rt.tenancy.runWithTenantContext(context, fn);
  const create = (context: TenantContext, input: Record<string, unknown>) =>
    as(context, () =>
      rt.rights.createRightsRequest({
        requestType: 'access',
        receivedOn: '2026-09-20',
        ...input,
      }),
    );
  const listed = async (context: TenantContext) =>
    (await as(context, () => rt.rights.listRightsRequests())).items.map(({ id }) => id);

  beforeAll(async () => {
    rt = await loadRuntime();
    home = await makeTenant('home');
    away = await makeTenant('away');
  });

  afterAll(async () => {
    if (!rt) return;
    const { eq, inArray } = rt.drizzle;
    for (const tenant of [home, away, ...extraTenants]) {
      if (!tenant) continue;
      await rt.db
        .delete(rt.schema.organisations)
        .where(eq(rt.schema.organisations.id, tenant.organisationId));
    }
    if (userIds.length > 0) {
      await rt.db.delete(rt.schema.users).where(inArray(rt.schema.users.id, userIds));
    }
    await rt.sqlClient.end({ timeout: 5 });
  });

  afterEach(() => {
    vi.useRealTimers();
  });

  it('logs, extends and completes a request, sealing every free-text column', async () => {
    const created = await create(home.office, {
      requesterName: CANARY.requesterName,
      requesterContact: CANARY.requesterContact,
      notes: CANARY.notes,
    });
    // Thirty days on, across the start of daylight saving on 4 October.
    expect(created).toMatchObject({
      status: 'received',
      dueOn: '2026-10-20',
      requesterName: CANARY.requesterName,
    });
    const extended = await as(home.office, () =>
      rt.rights.extendRightsRequest(created.id, {
        version: created.version,
        dueOn: '2099-01-10',
        reason: 'other',
        note: CANARY.extensionNote,
      }),
    );
    expect(extended).toMatchObject({ dueOn: '2099-01-10', originalDueOn: '2026-10-20' });
    const started = await as(home.office, () =>
      rt.rights.transitionRightsRequest(created.id, {
        version: extended.version,
        to: 'in_progress',
      }),
    );
    const refused = await as(home.office, () =>
      rt.rights.transitionRightsRequest(created.id, {
        version: started.version,
        to: 'refused',
        refusalReason: 'privacy_of_others',
        note: CANARY.outcomeNote,
      }),
    );
    expect(refused).toMatchObject({
      status: 'refused',
      due: { kind: 'closed' },
      nextStatuses: [],
      extensionNote: CANARY.extensionNote,
      outcomeNote: CANARY.outcomeNote,
    });
    await expect(
      as(home.office, () =>
        rt.rights.transitionRightsRequest(created.id, {
          version: refused.version,
          to: 'in_progress',
        }),
      ),
    ).rejects.toBeInstanceOf(rt.rights.RightsRequestWorkflowError);

    const [raw] = await rt.sqlClient<Record<string, string | null>[]>`
      select requester_name, requester_contact, notes, extension_note, outcome_note
      from rights_requests where id = ${created.id}
    `;
    const sealed = Object.values(raw ?? {});
    expect(sealed).toHaveLength(5);
    for (const value of sealed) expect(value?.startsWith('{"v":2')).toBe(true);

    const events = await rt.sqlClient<{ action: string; row: string }[]>`
      select action, row_to_json(audit_events)::text as row from audit_events
      where organisation_id = ${home.organisationId} and resource_id = ${created.id}
      order by timestamp, id
    `;
    expect(events.map(({ action }) => action)).toEqual([
      'rights_request.recorded',
      'rights_request.extended',
      'rights_request.status_changed',
      'rights_request.status_changed',
    ]);
    const text = [...sealed, ...events.map(({ row }) => row)].join('\n');
    for (const canary of Object.values(CANARY)) expect(text).not.toContain(canary);
  });

  it('lets one of two concurrent updates win, and audits only that one', async () => {
    const created = await create(home.office, { applicationId: home.applicationId });
    const started = await as(home.office, () =>
      rt.rights.transitionRightsRequest(created.id, {
        version: created.version,
        to: 'in_progress',
      }),
    );
    const { version } = started;
    const attempts = [
      () => rt.rights.transitionRightsRequest(created.id, { version, to: 'completed' }),
      () => rt.rights.transitionRightsRequest(created.id, { version, to: 'withdrawn' }),
      // Leaves the status alone, so only the row version can catch it.
      () =>
        rt.rights.extendRightsRequest(created.id, {
          version,
          dueOn: '2099-01-10',
          reason: 'large_search',
        }),
    ];
    const results = await race(attempts.map((attempt) => () => as(home.office, attempt)));
    expect(results.filter(({ status }) => status === 'fulfilled')).toHaveLength(1);
    for (const result of results) {
      if (result.status === 'rejected') {
        expect(result.reason).toBeInstanceOf(ConcurrencyConflictError);
      }
    }
    const [audited] = await rt.sqlClient<{ count: number }[]>`
      select count(*)::int as count from audit_events
      where organisation_id = ${home.organisationId} and resource_id = ${created.id}
    `;
    // Recorded, started, and the one winner.
    expect(audited?.count).toBe(3);

    // A page left open since before the race is refused too.
    await expect(
      as(home.office, () =>
        rt.rights.transitionRightsRequest(created.id, { version, to: 'completed' }),
      ),
    ).rejects.toBeInstanceOf(ConcurrencyConflictError);
  });

  it('never links to, shows or changes another organisation’s records', async () => {
    const theirs = await create(away.office, { applicationId: away.applicationId });
    for (const link of [
      { applicationId: away.applicationId },
      { applicationReference: away.reference },
      { clientId: away.clientId },
      { applicationId: home.applicationId, clientId: away.clientId },
    ]) {
      await expect(create(home.office, link)).rejects.toMatchObject({
        code: 'POLICY_DENIED',
      });
    }
    for (const call of [
      () => rt.rights.getRightsRequest(theirs.id),
      () =>
        rt.rights.transitionRightsRequest(theirs.id, {
          version: theirs.version,
          to: 'in_progress',
        }),
      () =>
        rt.rights.extendRightsRequest(theirs.id, {
          version: theirs.version,
          dueOn: '2099-01-10',
          reason: 'large_search',
        }),
    ]) {
      await expect(as(home.office, call)).rejects.toMatchObject({
        code: 'POLICY_DENIED',
      });
    }
    expect(await listed(home.office)).not.toContain(theirs.id);
    expect(
      (await as(home.office, () => rt.rights.listRightsRequestClients())).map(
        ({ id }) => id,
      ),
    ).toEqual([home.clientId]);
    await expect(
      as(away.office, () => rt.rights.getRightsRequest(theirs.id)),
    ).resolves.toMatchObject({ status: 'received', version: theirs.version });
  });

  it('shows a case worker only requests about records they can read', async () => {
    const aboutCase = await create(home.office, {
      applicationReference: home.reference.toLowerCase(),
    });
    expect(aboutCase.applicationId).toBe(home.applicationId);
    const aboutClient = await create(home.office, { clientId: home.clientId });
    const unlinked = await create(home.office, { requesterName: 'Fixture Person' });
    const own = await create(home.caseWorker, { requesterName: 'Fixture Person' });

    // Not assigned to the case, and not in the client's team.
    expect(await listed(home.caseWorker)).toEqual([own.id]);
    for (const { id } of [aboutCase, aboutClient, unlinked]) {
      await expect(
        as(home.caseWorker, () => rt.rights.getRightsRequest(id)),
      ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
    }
    await expect(
      create(home.caseWorker, { applicationId: home.applicationId }),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });

    await rt.db.insert(rt.schema.applicationAssignments).values({
      organisationId: home.organisationId,
      applicationId: home.applicationId,
      assigneeUserId: home.caseWorker.userId,
      status: 'active',
    });
    const teamId = randomUUID();
    await rt.db.insert(rt.schema.teams).values({
      id: teamId,
      organisationId: home.organisationId,
      slug: 'rights-team',
      name: 'Rights team',
    });
    await rt.db.insert(rt.schema.teamMemberships).values({
      organisationId: home.organisationId,
      teamId,
      userId: home.caseWorker.userId,
    });
    await rt.db
      .update(rt.schema.clients)
      .set({ assignedTeamId: teamId })
      .where(rt.drizzle.eq(rt.schema.clients.id, home.clientId));

    const visible = await listed(home.caseWorker);
    expect(visible).toEqual(
      expect.arrayContaining([aboutCase.id, aboutClient.id, own.id]),
    );
    expect(visible).not.toContain(unlinked.id);
    expect(await listed(home.office)).toEqual(
      expect.arrayContaining([aboutCase.id, aboutClient.id, unlinked.id, own.id]),
    );
  });

  it('filters by type, open status and overdue', async () => {
    const overdue = await create(away.office, {
      requestType: 'complaint',
      requesterName: 'Fixture Person',
    });
    const ids = async (filters: Parameters<typeof rt.rights.listRightsRequests>[0]) =>
      (await as(away.office, () => rt.rights.listRightsRequests(filters))).items.map(
        ({ id }) => id,
      );
    expect(await ids({ type: 'complaint' })).toEqual([overdue.id]);
    expect(await ids({ type: 'complaint', status: 'open', due: 'overdue' })).toEqual([
      overdue.id,
    ]);
    expect(await ids({ type: 'complaint', due: 'due_soon' })).toEqual([]);
    expect(await ids({ type: 'complaint', status: 'completed' })).toEqual([]);
  });

  it('counts for the dashboard exactly what the register shows each person', async () => {
    // Due dates move at midnight, so every read here must see the same day.
    vi.useFakeTimers({ toFake: ['Date'], now: Date.now() });
    const tenant = await makeTenant('due');
    extraTenants.push(tenant);
    const { addCalendarDays, todayCalendarDate } =
      await import('@/domains/rights-requests/due-date');
    const today = todayCalendarDate();
    // Due 30 days after receipt: overdue, due today, due in a week, due later.
    for (const [received, link] of [
      [-31, { applicationId: tenant.applicationId }],
      [-31, { clientId: tenant.clientId }],
      [-30, { applicationId: tenant.applicationId }],
      [-23, { requesterName: 'Fixture Person' }],
      [-22, { requesterName: 'Fixture Person' }],
    ] as const) {
      await create(tenant.office, {
        receivedOn: addCalendarDays(today, received),
        ...link,
      });
    }
    // Another organisation with both kinds, which must not be counted here.
    for (const received of [-31, -30]) {
      await create(away.office, {
        receivedOn: addCalendarDays(today, received),
        applicationId: away.applicationId,
      });
    }

    const counts = (context: TenantContext) =>
      as(context, () => rt.rights.countRightsRequestsDue());
    const shown = async (context: TenantContext, due: 'overdue' | 'due_soon') =>
      (await as(context, () => rt.rights.listRightsRequests({ due }))).items.length;

    const elsewhere = await counts(away.office);
    expect(elsewhere.overdue).toBeGreaterThan(0);
    expect(elsewhere.dueSoon).toBeGreaterThan(0);
    expect(await counts(tenant.office)).toEqual({ overdue: 2, dueSoon: 2 });
    for (const context of [tenant.office, tenant.caseWorker]) {
      expect(await counts(context)).toEqual({
        overdue: await shown(context, 'overdue'),
        dueSoon: await shown(context, 'due_soon'),
      });
    }
    // The case worker is not on this case, so nothing hints that it exists.
    expect(await counts(tenant.caseWorker)).toEqual({ overdue: 0, dueSoon: 0 });

    const reader = { ...tenant.office, permissions: new Set(['application:read-any']) };
    expect(await counts(reader)).toEqual({ overdue: 0, dueSoon: 0 });
  });

  it('keeps the request when a staff account is deleted', async () => {
    const userId = randomUUID();
    await rt.db.insert(rt.schema.users).values({
      id: userId,
      name: 'Rights leaver',
      email: `rights-leaver-${userId.slice(0, 8)}@example.test`,
      emailVerified: true,
    });
    const created = await create({ ...away.office, userId }, { clientId: away.clientId });
    await rt.db.delete(rt.schema.users).where(rt.drizzle.eq(rt.schema.users.id, userId));
    await expect(
      as(away.office, () => rt.rights.getRightsRequest(created.id)),
    ).resolves.toMatchObject({ id: created.id, status: 'received' });
  });

  it('backfill seals plaintext left in the table', async () => {
    const id = randomUUID();
    await rt.db.insert(rt.schema.rightsRequests).values({
      id,
      organisationId: away.organisationId,
      requestType: 'correction',
      receivedOn: '2026-12-01',
      dueOn: '2026-12-31',
      originalDueOn: '2026-12-31',
      ...CANARY,
    });
    const residue = async () => {
      const rows = await rt.sqlClient.unsafe<{ column_name: string; residue: number }[]>(
        rt.verify.plaintextResidueSql(away.organisationId),
      );
      return rows
        .filter((row) => row.column_name.startsWith('rights_requests.'))
        .map((row) => Number(row.residue));
    };
    expect(await residue()).toEqual([1, 1, 1, 1, 1]);
    await rt.backfill.runBackfillUntilDone({
      organisationId: away.organisationId,
      correlationId: randomUUID(),
    });
    expect(await residue()).toEqual([0, 0, 0, 0, 0]);
    await expect(
      as(away.office, () => rt.rights.getRightsRequest(id)),
    ).resolves.toMatchObject(CANARY);
  });
});
