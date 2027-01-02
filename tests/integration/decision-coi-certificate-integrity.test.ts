import { generateKeyPairSync, randomUUID } from 'node:crypto';
import { and, eq } from 'drizzle-orm';
import { afterAll, beforeAll, describe, expect, it, vi } from 'vitest';
import type * as ObjectStorage from '@/lib/storage/s3';
import type { TenantContext } from '@/lib/tenancy/context';
import { AuthorizationError } from '@/lib/permissions/errors';
import { errorResponse } from '@/lib/http/error-response';

/**
 * End-to-end Postgres checks for conflict-of-interest separation of duties,
 * direct `record_decision` transition blocking, and certificate state-machine
 * integrity against conflicted actors, reopened cases, superseded decisions,
 * and soft-deleted records. Skipped unless RUN_INTEGRATION=true.
 */
const integration = process.env.RUN_INTEGRATION === 'true' ? describe : describe.skip;

vi.mock('@/lib/storage/s3', async (importOriginal) => ({
  ...(await importOriginal<typeof ObjectStorage>()),
  putObjectBytes: vi.fn(async () => undefined),
}));

async function loadRuntime() {
  const [
    client,
    schema,
    tenancy,
    applications,
    meetings,
    decisions,
    certificates,
    keys,
    env,
  ] = await Promise.all([
    import('@/db/client'),
    import('@/db/schema'),
    import('@/lib/tenancy/context'),
    import('@/domains/applications'),
    import('@/domains/meetings'),
    import('@/domains/decisions'),
    import('@/domains/certificates'),
    import('@/domains/organisation-keys'),
    import('@/lib/env'),
  ]);
  return {
    ...client,
    schema,
    tenancy,
    applications,
    meetings,
    decisions,
    certificates,
    keys,
    env,
  };
}

type Runtime = Awaited<ReturnType<typeof loadRuntime>>;

integration('decision, COI, and certificate state-machine integrity', () => {
  let runtime: Runtime;
  let chairA: TenantContext;
  let chairB: TenantContext;
  let organisationId: string;

  const run = <T>(ctx: TenantContext, work: () => Promise<T>): Promise<T> =>
    runtime.tenancy.runWithTenantContext(ctx, work);

  beforeAll(async () => {
    const { privateKey } = generateKeyPairSync('rsa', { modulusLength: 2048 });
    vi.stubEnv(
      'COA_SIGNING_LOCAL_KEY_PEM',
      privateKey.export({ type: 'pkcs8', format: 'pem' }).toString(),
    );

    runtime = await loadRuntime();
    runtime.env.__resetEnvCache();
    organisationId = randomUUID();
    const chairAUserId = randomUUID();
    const chairBUserId = randomUUID();
    const chairAMembershipId = randomUUID();
    const chairBMembershipId = randomUUID();
    const suffix = randomUUID().slice(0, 8);

    await runtime.db.insert(runtime.schema.users).values([
      {
        id: chairAUserId,
        name: 'Integrity Chair A',
        email: `coi-chair-a-${suffix}@example.test`,
        emailVerified: true,
      },
      {
        id: chairBUserId,
        name: 'Integrity Chair B',
        email: `coi-chair-b-${suffix}@example.test`,
        emailVerified: true,
      },
    ]);
    await runtime.db.insert(runtime.schema.organisations).values({
      id: organisationId,
      legalName: 'CoA Integrity Council',
      slug: `coa-integrity-${suffix}`,
      status: 'active',
    });
    await runtime.keys.ensureOrganisationKey(organisationId);
    await runtime.db.insert(runtime.schema.memberships).values([
      {
        id: chairAMembershipId,
        organisationId,
        userId: chairAUserId,
        status: 'active',
      },
      {
        id: chairBMembershipId,
        organisationId,
        userId: chairBUserId,
        status: 'active',
      },
    ]);

    const permissions = new Set([
      'application:create',
      'application:read-any',
      'application:update-intake',
      'review:finalise',
      'meeting:create',
      'meeting:agenda-manage',
      'conflict:declare',
      'decision:propose',
      'decision:vote',
      'decision:finalise',
      'certificate:generate',
      'certificate:sign',
      'certificate:revoke',
      'tenant:configure',
    ]);

    chairA = {
      organisationId,
      userId: chairAUserId,
      membershipId: chairAMembershipId,
      permissions,
      roles: ['committee-chair'],
      sessionId: randomUUID(),
      correlationId: randomUUID(),
      requestId: randomUUID(),
    };
    chairB = {
      organisationId,
      userId: chairBUserId,
      membershipId: chairBMembershipId,
      permissions,
      roles: ['committee-chair'],
      sessionId: randomUUID(),
      correlationId: randomUUID(),
      requestId: randomUUID(),
    };

    await run(chairA, () =>
      runtime.certificates.publishCertificateTemplate({
        wording: 'Confirmed by authorised members of this organisation.',
        signatoryName: 'Chair A',
        signatoryRole: 'Committee Chair',
      }),
    );
  });

  afterAll(async () => {
    vi.unstubAllEnvs();
    await runtime?.sqlClient.end({ timeout: 5 });
  });

  async function createInCommitteeCase(name = 'Integrity Subject') {
    const app = await run(chairA, () =>
      runtime.applications.createApplication({ applicantName: name }),
    );
    await run(chairA, async () => {
      await runtime.applications.transitionApplication(app.id, 'submit');
      await runtime.applications.transitionApplication(app.id, 'begin_intake');
      await runtime.applications.transitionApplication(app.id, 'start_review');
      await runtime.applications.transitionApplication(app.id, 'ready_for_committee');
      await runtime.applications.transitionApplication(app.id, 'schedule_committee');
    });
    return app;
  }

  async function createDecidedConfirmedCase(
    actor: TenantContext = chairA,
    name = 'Confirmed Subject',
  ) {
    const app = await createInCommitteeCase(name);
    const decision = await run(actor, () =>
      runtime.decisions.proposeDecision(app.id, { outcome: 'confirmed' }),
    );
    await run(actor, () =>
      runtime.decisions.finaliseDecision(decision.id, { outcome: 'confirmed' }),
    );
    return { app, decision };
  }

  it('prevents self-clearing a declared conflict and audits the denial', async () => {
    const app = await createInCommitteeCase('Self-Clear Guard');
    const conflict = await run(chairA, () =>
      runtime.meetings.declareConflict({
        applicationId: app.id,
        reason: 'Family connection',
      }),
    );

    await expect(
      run(chairA, () => runtime.meetings.clearConflict(conflict.id)),
    ).rejects.toMatchObject({ code: 'SEPARATION_OF_DUTIES' });

    const deniedAudits = await runtime.db
      .select()
      .from(runtime.schema.auditEvents)
      .where(
        and(
          eq(runtime.schema.auditEvents.organisationId, organisationId),
          eq(runtime.schema.auditEvents.resourceId, conflict.id),
          eq(runtime.schema.auditEvents.action, 'conflict.cleared'),
          eq(runtime.schema.auditEvents.result, 'denied'),
        ),
      );
    expect(deniedAudits).toHaveLength(1);
    expect(deniedAudits[0]?.reason).toBe('conflict.separation_of_duties');

    const cleared = await run(chairB, () => runtime.meetings.clearConflict(conflict.id));
    expect(cleared.status).toBe('cleared');
    expect(cleared.clearedByUserId).toBe(chairB.userId);
  });

  it('blocks direct record_decision transitions outside finaliseDecision', async () => {
    const app = await createInCommitteeCase('Direct Decision Guard');

    await expect(
      run(chairA, () =>
        runtime.applications.transitionApplication(app.id, 'record_decision'),
      ),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });

    const [row] = await runtime.db
      .select({ status: runtime.schema.applications.status })
      .from(runtime.schema.applications)
      .where(eq(runtime.schema.applications.id, app.id));
    expect(row?.status).toBe('in_committee');
  });

  it('enforces conflict-of-interest checks on generate, sign, reissue, and revoke', async () => {
    const { app, decision } = await createDecidedConfirmedCase(chairB, 'COI Cert Guard');

    // Chair A declares a conflict on the application.
    const conflict = await run(chairA, () =>
      runtime.meetings.declareConflict({
        applicationId: app.id,
        reason: 'Related to applicant',
      }),
    );

    // 1. Conflicted Chair A cannot generate.
    await expect(
      run(chairA, () =>
        runtime.certificates.generateCertificate({ decisionId: decision.id }),
      ),
    ).rejects.toMatchObject({ code: 'CONFLICT_OF_INTEREST' });

    // Non-conflicted Chair B generates a draft.
    const draft = await run(chairB, () =>
      runtime.certificates.generateCertificate({ decisionId: decision.id }),
    );

    // 2. Conflicted Chair A cannot sign the draft.
    await expect(
      run(chairA, () => runtime.certificates.signCertificate(draft.id)),
    ).rejects.toMatchObject({ code: 'CONFLICT_OF_INTEREST' });

    // Non-conflicted Chair B signs the draft.
    await run(chairB, () => runtime.certificates.signCertificate(draft.id));

    // 3. Conflicted Chair A cannot reissue or revoke the signed certificate.
    await expect(
      run(chairA, () => runtime.certificates.reissueCertificate(draft.id)),
    ).rejects.toMatchObject({ code: 'CONFLICT_OF_INTEREST' });
    await expect(
      run(chairA, () =>
        runtime.certificates.revokeCertificate(draft.id, { reason: 'Conflicted revoke' }),
      ),
    ).rejects.toMatchObject({ code: 'CONFLICT_OF_INTEREST' });

    const deniedCertAudits = await runtime.db
      .select({ action: runtime.schema.auditEvents.action })
      .from(runtime.schema.auditEvents)
      .where(
        and(
          eq(runtime.schema.auditEvents.organisationId, organisationId),
          eq(runtime.schema.auditEvents.result, 'denied'),
          eq(runtime.schema.auditEvents.reason, 'certificate.conflict_of_interest'),
        ),
      );
    expect(deniedCertAudits.map((a) => a.action).sort()).toEqual([
      'certificate.generated',
      'certificate.reissued',
      'certificate.revoked',
      'certificate.signed',
    ]);

    // Once Chair B clears Chair A's conflict, Chair A can act cleanly.
    await run(chairB, () => runtime.meetings.clearConflict(conflict.id));
    const reissued = await run(chairA, () =>
      runtime.certificates.reissueCertificate(draft.id),
    );
    expect(reissued.status).toBe('draft');
  });

  it('refuses generate, sign, and reissue after a case is reopened or superseded by a newer decision', async () => {
    // Scenario A: Draft generated, then case is reopened -> sign & generate refused.
    const caseA = await createDecidedConfirmedCase(chairA, 'Reopened Draft Subject');
    const draftA = await run(chairA, () =>
      runtime.certificates.generateCertificate({ decisionId: caseA.decision.id }),
    );
    await run(chairA, () =>
      runtime.applications.transitionApplication(caseA.app.id, 'reopen'),
    );
    await expect(
      run(chairA, () => runtime.certificates.signCertificate(draftA.id)),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });

    // Scenario B: Signed cert, then case is reopened -> reissue refused.
    const caseB = await createDecidedConfirmedCase(chairA, 'Reopened Signed Subject');
    const draftB = await run(chairA, () =>
      runtime.certificates.generateCertificate({ decisionId: caseB.decision.id }),
    );
    await run(chairA, () => runtime.certificates.signCertificate(draftB.id));
    await run(chairA, () =>
      runtime.applications.transitionApplication(caseB.app.id, 'reopen'),
    );
    await expect(
      run(chairA, () => runtime.certificates.reissueCertificate(draftB.id)),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });

    // Scenario C: Reopened case returns to committee and receives a newer `not_confirmed` decision.
    // The case is `decided` again, yet the older `confirmed` decision is superseded ->
    // generate, sign (for caseA draft), and reissue (for caseB signed cert) must all fail!
    for (const entry of [
      { appId: caseA.app.id, oldDecisionId: caseA.decision.id },
      { appId: caseB.app.id, oldDecisionId: caseB.decision.id },
    ]) {
      await run(chairA, async () => {
        await runtime.applications.transitionApplication(entry.appId, 'start_review');
        await runtime.applications.transitionApplication(
          entry.appId,
          'ready_for_committee',
        );
        await runtime.applications.transitionApplication(
          entry.appId,
          'schedule_committee',
        );
        const newer = await runtime.decisions.proposeDecision(entry.appId, {
          outcome: 'not_confirmed',
        });
        await runtime.decisions.finaliseDecision(newer.id, {
          outcome: 'not_confirmed',
        });
      });
    }

    await expect(
      run(chairA, () => runtime.certificates.signCertificate(draftA.id)),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
    await expect(
      run(chairA, () => runtime.certificates.reissueCertificate(draftB.id)),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });

    // Also revoke draftA's live slot? Even on a fresh case with no live cert, generating from
    // the superseded confirmed decision is refused.
    const caseC = await createDecidedConfirmedCase(chairA, 'Superseded Gen Subject');
    await run(chairA, async () => {
      await runtime.applications.transitionApplication(caseC.app.id, 'reopen');
      await runtime.applications.transitionApplication(caseC.app.id, 'start_review');
      await runtime.applications.transitionApplication(
        caseC.app.id,
        'ready_for_committee',
      );
      await runtime.applications.transitionApplication(
        caseC.app.id,
        'schedule_committee',
      );
      const newer = await runtime.decisions.proposeDecision(caseC.app.id, {
        outcome: 'not_confirmed',
      });
      await runtime.decisions.finaliseDecision(newer.id, { outcome: 'not_confirmed' });
    });
    await expect(
      run(chairA, () =>
        runtime.certificates.generateCertificate({ decisionId: caseC.decision.id }),
      ),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
  });

  it('refuses certificate generation and signing when the application or decision is soft-deleted', async () => {
    const caseDelApp = await createDecidedConfirmedCase(chairA, 'Deleted App Subject');
    await runtime.db
      .update(runtime.schema.applications)
      .set({ deletedAt: new Date() })
      .where(eq(runtime.schema.applications.id, caseDelApp.app.id));
    await expect(
      run(chairA, () =>
        runtime.certificates.generateCertificate({ decisionId: caseDelApp.decision.id }),
      ),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });

    const caseDelDec = await createDecidedConfirmedCase(chairA, 'Deleted Dec Subject');
    const draft = await run(chairA, () =>
      runtime.certificates.generateCertificate({ decisionId: caseDelDec.decision.id }),
    );
    await runtime.db
      .update(runtime.schema.decisions)
      .set({ deletedAt: new Date() })
      .where(eq(runtime.schema.decisions.id, caseDelDec.decision.id));
    await expect(
      run(chairA, () => runtime.certificates.signCertificate(draft.id)),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
  });

  it('rejects malformed non-UUID identifiers cleanly with HTTP 403', async () => {
    for (const call of [
      () => run(chairA, () => runtime.certificates.signCertificate('not-a-uuid')),
      () => run(chairA, () => runtime.certificates.reissueCertificate('not-a-uuid')),
      () =>
        run(chairA, () =>
          runtime.certificates.revokeCertificate('not-a-uuid', { reason: 'Bad id' }),
        ),
      () => run(chairA, () => runtime.decisions.getDecisionWithVotes('not-a-uuid')),
      () =>
        run(chairA, () =>
          runtime.decisions.finaliseDecision('not-a-uuid', { outcome: 'confirmed' }),
        ),
      () => run(chairA, () => runtime.meetings.clearConflict('not-a-uuid')),
    ]) {
      let caught: unknown;
      try {
        await call();
      } catch (error) {
        caught = error;
      }
      expect(caught).toBeInstanceOf(AuthorizationError);
      expect(errorResponse(caught).status).toBe(403);
    }
    expect(
      await run(chairA, () => runtime.decisions.actorConflictedOnApplication('bad-id')),
    ).toBe(false);
    const { findDecisionOutcome } = await import('@/domains/certificates/service');
    expect(await findDecisionOutcome('bad-org', 'bad-decision')).toBeNull();
  });
});
