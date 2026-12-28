import { randomUUID } from 'node:crypto';
import { and, eq } from 'drizzle-orm';
import { beforeAll, beforeEach, describe, expect, it } from 'vitest';
import type { TenantContext } from '@/lib/tenancy/context';

/**
 * Once a person has settled something, a later or simultaneous request must not
 * replace their answer or move its date. Skipped unless RUN_INTEGRATION=true.
 */
const integration =
  process.env.RUN_INTEGRATION === 'true' ? describe.sequential : describe.skip;

const CHANGED = { status: 'rejected', reason: { code: 'CONCURRENCY_CONFLICT' } };

async function loadRuntime() {
  const client = await import('@/db/client');
  const schema = await import('@/db/schema');
  const tenancy = await import('@/lib/tenancy/context');
  const keys = await import('@/domains/organisation-keys');
  const applications = await import('@/domains/applications');
  const breakGlass = await import('@/domains/break-glass');
  const consent = await import('@/domains/consent');
  const familyLinks = await import('@/domains/family-links');
  const meetings = await import('@/domains/meetings');
  const representatives = await import('@/domains/representatives');
  return {
    ...client,
    schema,
    tenancy,
    keys,
    applications,
    breakGlass,
    consent,
    familyLinks,
    meetings,
    representatives,
  };
}

type Runtime = Awaited<ReturnType<typeof loadRuntime>>;
type Writer = Pick<Runtime['db'], 'update'>;

integration('settled records stay settled', () => {
  let runtime: Runtime;
  let organisationId: string;
  let requester: TenantContext;
  let approver: TenantContext;
  let applicationId: string;

  const as = <T>(context: TenantContext, work: () => Promise<T>): Promise<T> =>
    runtime.tenancy.runWithTenantContext(context, work);

  beforeAll(async () => {
    runtime = await loadRuntime();
  });

  async function staff(label: string): Promise<TenantContext> {
    const userId = randomUUID();
    const membershipId = randomUUID();
    await runtime.db.insert(runtime.schema.users).values({
      id: userId,
      name: label,
      email: `settled-${userId.slice(0, 8)}@example.test`,
      emailVerified: true,
    });
    await runtime.db
      .insert(runtime.schema.memberships)
      .values({ id: membershipId, organisationId, userId, status: 'active' });
    return {
      organisationId,
      userId,
      membershipId,
      permissions: new Set([
        'application:create',
        'application:read-any',
        'application:assign',
        'family-link:request',
        'family-link:approve',
        'break-glass:approve',
        'conflict:declare',
        'meeting:agenda-manage',
      ]),
      roles: ['integration-tester'],
      sessionId: randomUUID(),
      correlationId: randomUUID(),
      requestId: randomUUID(),
    } as TenantContext;
  }

  beforeEach(async () => {
    organisationId = randomUUID();
    await runtime.db.insert(runtime.schema.organisations).values({
      id: organisationId,
      legalName: 'Settled Records Organisation',
      slug: `settled-${organisationId.slice(0, 8)}`,
      status: 'active',
    });
    await runtime.keys.ensureOrganisationKey(organisationId);
    requester = await staff('Requester');
    approver = await staff('Approver');
    const application = await as(requester, () =>
      runtime.applications.createApplication({
        applicantName: 'Name supplied for settled records',
        priority: 'normal',
      }),
    );
    applicationId = application.id;
  });

  /** Run `second` while `first` has been written but not yet committed. */
  async function whileCommitting(
    first: (tx: Writer) => Promise<unknown>,
    second: () => Promise<unknown>,
  ): Promise<PromiseSettledResult<unknown>> {
    let attempt: Promise<PromiseSettledResult<unknown>[]> | undefined;
    await runtime.db.transaction(async (tx) => {
      await first(tx);
      attempt = Promise.allSettled([as(approver, second)]);
      // The second request waits for this commit, so do not wait for it here.
      await Promise.race([attempt, new Promise((resolve) => setTimeout(resolve, 500))]);
    });
    const [result] = (await attempt) ?? [];
    if (!result) throw new Error('Expected an attempt.');
    return result;
  }

  async function audited(action: string): Promise<number> {
    const { auditEvents } = runtime.schema;
    const rows = await runtime.db
      .select({ id: auditEvents.id })
      .from(auditEvents)
      .where(
        and(
          eq(auditEvents.organisationId, organisationId),
          eq(auditEvents.action, action),
        ),
      );
    return rows.length;
  }

  describe('emergency access', () => {
    async function request(status: 'requested' | 'approved'): Promise<string> {
      const id = randomUUID();
      await runtime.db.insert(runtime.schema.breakGlassRequests).values({
        id,
        organisationId,
        supportCaseRef: 'SUP-SETTLED',
        requestedByUserId: requester.userId,
        purpose: 'Check a stuck upload',
        scope: 'Read application status',
        status,
        stepUpVerified: true,
        expiresAt: new Date(Date.now() + 3_600_000),
      });
      return id;
    }
    const settle =
      (id: string, status: 'approved' | 'denied' | 'expired') => (tx: Writer) =>
        tx
          .update(runtime.schema.breakGlassRequests)
          .set({ status })
          .where(eq(runtime.schema.breakGlassRequests.id, id));
    const statusOf = async (id: string) =>
      (
        await runtime.db
          .select({ status: runtime.schema.breakGlassRequests.status })
          .from(runtime.schema.breakGlassRequests)
          .where(eq(runtime.schema.breakGlassRequests.id, id))
      )[0]?.status;

    it('does not approve a request that was just denied', async () => {
      const id = await request('requested');
      expect(
        await whileCommitting(settle(id, 'denied'), () =>
          runtime.breakGlass.approveBreakGlass(id),
        ),
      ).toMatchObject(CHANGED);
      expect(await statusOf(id)).toBe('denied');
      expect(await audited('break_glass.approved')).toBe(0);
    });

    it('does not record a denial of a request that was just approved', async () => {
      const id = await request('requested');
      expect(
        await whileCommitting(settle(id, 'approved'), () =>
          runtime.breakGlass.denyBreakGlass(id, { reason: 'Not needed.' }),
        ),
      ).toMatchObject(CHANGED);
      expect(await statusOf(id)).toBe('approved');
    });

    it('still revokes a grant that was activated at the same moment', async () => {
      const id = await request('approved');
      const result = await whileCommitting(
        (tx) =>
          tx
            .update(runtime.schema.breakGlassRequests)
            .set({ status: 'active', activatedAt: new Date() })
            .where(eq(runtime.schema.breakGlassRequests.id, id)),
        () => runtime.breakGlass.revokeBreakGlass(id),
      );
      expect(result.status).toBe('fulfilled');
      expect(await statusOf(id)).toBe('revoked');
    });
  });

  describe('family links', () => {
    const requestLink = async () =>
      (
        await as(requester, () =>
          runtime.familyLinks.requestFamilyLink(applicationId, {
            relationship: 'parent',
            relativeName: 'Relative named for testing',
          }),
        )
      ).id;
    const settle =
      (id: string, status: 'approved' | 'disputed' | 'withdrawn') => (tx: Writer) =>
        tx
          .update(runtime.schema.familyLinks)
          .set({ status })
          .where(eq(runtime.schema.familyLinks.id, id));
    const statusOf = async (id: string) =>
      (
        await runtime.db
          .select({ status: runtime.schema.familyLinks.status })
          .from(runtime.schema.familyLinks)
          .where(eq(runtime.schema.familyLinks.id, id))
      )[0]?.status;

    it.each(['disputed', 'withdrawn'] as const)(
      'does not approve a link that was just %s',
      async (status) => {
        const id = await requestLink();
        expect(
          await whileCommitting(settle(id, status), () =>
            runtime.familyLinks.approveFamilyLink(applicationId, id),
          ),
        ).toMatchObject(CHANGED);
        expect(await statusOf(id)).toBe(status);
        expect(await audited('family_link.confirmed')).toBe(0);
      },
    );

    it('does not withdraw a link that was just approved', async () => {
      const id = await requestLink();
      expect(
        await whileCommitting(settle(id, 'approved'), () =>
          as(requester, () => runtime.familyLinks.withdrawFamilyLink(applicationId, id)),
        ),
      ).toMatchObject(CHANGED);
      expect(await statusOf(id)).toBe('approved');
    });
  });

  it('keeps the first consent withdrawal date', async () => {
    const consent = await as(requester, () =>
      runtime.consent.recordConsent({
        subjectUserId: approver.userId,
        purpose: 'representative-access',
      }),
    );
    const access = await as(requester, () =>
      runtime.representatives.requestRepresentativeAccess({
        subjectUserId: approver.userId,
        representativeUserId: requester.userId,
        purpose: 'Acting as an advocate',
        consentRecordId: consent.id,
      }),
    );
    const first = await as(requester, () => runtime.consent.withdrawConsent(consent.id));
    const second = await as(approver, () => runtime.consent.withdrawConsent(consent.id));
    expect(first.revokedAt).toBeInstanceOf(Date);
    expect(second).toMatchObject({ status: 'withdrawn', revokedAt: first.revokedAt });
    expect(await audited('consent.withdrawn')).toBe(1);

    // The withdrawal ended this access, and revoking it again changes nothing.
    const again = await as(approver, () =>
      runtime.representatives.revokeRepresentativeAccess(access.id),
    );
    expect(again).toMatchObject({ status: 'revoked', revokedAt: first.revokedAt });
    expect(await audited('representative.revoked')).toBe(1);
  });

  it('refuses a representative this organisation does not know', async () => {
    const { users, representativeAuthorisations } = runtime.schema;
    const outsider = randomUUID();
    await runtime.db.insert(users).values({
      id: outsider,
      name: 'Another organisation’s person',
      email: `settled-${outsider.slice(0, 8)}@example.test`,
      emailVerified: true,
    });
    const consent = await as(requester, () =>
      runtime.consent.recordConsent({
        subjectUserId: approver.userId,
        purpose: 'representative-access',
      }),
    );
    const request = (representativeUserId: string) =>
      as(requester, () =>
        runtime.representatives.requestRepresentativeAccess({
          subjectUserId: approver.userId,
          representativeUserId,
          purpose: 'Acting as an advocate',
          consentRecordId: consent.id,
        }),
      );
    // The same answer either way, so it does not show which accounts exist.
    const refused = { name: 'AuthorizationError', code: 'POLICY_DENIED' };
    await expect(request(outsider)).rejects.toMatchObject(refused);
    await expect(request(randomUUID())).rejects.toMatchObject(refused);
    expect(await audited('representative.requested')).toBe(2);

    // A request stored before this was checked cannot be activated.
    const { id } = await request(requester.userId);
    await runtime.db
      .update(representativeAuthorisations)
      .set({ representativeUserId: outsider })
      .where(eq(representativeAuthorisations.id, id));
    const activate = () =>
      as(requester, () => runtime.representatives.activateRepresentativeAccess(id));
    await expect(activate()).rejects.toMatchObject(refused);
    await runtime.db
      .update(representativeAuthorisations)
      .set({ representativeUserId: requester.userId })
      .where(eq(representativeAuthorisations.id, id));
    expect(await activate()).toMatchObject({ status: 'active' });
  });

  it('keeps who first cleared a conflict', async () => {
    const conflict = await as(requester, () =>
      runtime.meetings.declareConflict({ applicationId, reason: 'Related.' }),
    );
    const first = await as(approver, () => runtime.meetings.clearConflict(conflict.id));
    const second = await as(requester, () => runtime.meetings.clearConflict(conflict.id));
    expect(second).toMatchObject({
      status: 'cleared',
      clearedByUserId: approver.userId,
      clearedAt: first.clearedAt,
      reason: 'Related.',
    });
    expect(await audited('conflict.cleared')).toBe(1);
  });
});
