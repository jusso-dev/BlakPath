import { randomUUID } from 'node:crypto';
import { afterAll, beforeAll, describe, expect, it } from 'vitest';

/**
 * "Your keys" against a migrated PostgreSQL database, one organisation per
 * custody mode. Key calls use the local provider (no KMS in CI). Gated like the
 * other integration suites.
 */
const integration = process.env.RUN_INTEGRATION === 'true' ? describe : describe.skip;

async function loadRuntime() {
  const [client, schema, tenancy, keys, keyService, keyOnboarding] = await Promise.all([
    import('@/db/client'),
    import('@/db/schema'),
    import('@/lib/tenancy/context'),
    import('@/domains/organisation-keys'),
    import('@/domains/organisation-keys/service'),
    import('@/domains/organisation-keys/onboarding'),
  ]);
  return { ...client, schema, tenancy, keys, keyService, keyOnboarding };
}

type Runtime = Awaited<ReturnType<typeof loadRuntime>>;
type TenantContext = Parameters<Runtime['tenancy']['runWithTenantContext']>[0];

const MODES = ['blakpath_managed', 'client_owned', 'client_owned_escrow'] as const;

const ARN_FOR: Record<(typeof MODES)[number], string> = {
  blakpath_managed:
    'arn:aws:kms:ap-southeast-2:111111111111:key/aaaaaaaa-0000-4000-8000-000000000001',
  client_owned:
    'arn:aws:kms:ap-southeast-2:222222222222:key/bbbbbbbb-0000-4000-8000-000000000002',
  client_owned_escrow:
    'arn:aws:kms:ap-southeast-2:333333333333:key/cccccccc-0000-4000-8000-000000000003',
};

integration('key custody settings per custody mode', () => {
  let runtime: Runtime;
  let userId: string;
  const orgFor = new Map<(typeof MODES)[number], string>();

  function adminContext(organisationId: string): TenantContext {
    return {
      organisationId,
      userId,
      membershipId: randomUUID(),
      permissions: new Set(['tenant:configure']),
      roles: ['organisation-admin'],
      sessionId: randomUUID(),
      correlationId: randomUUID(),
      requestId: randomUUID(),
    };
  }

  beforeAll(async () => {
    runtime = await loadRuntime();
    userId = randomUUID();
    const suffix = randomUUID().slice(0, 8);
    await runtime.db.insert(runtime.schema.users).values({
      id: userId,
      name: 'Key Custody Administrator',
      email: `key-admin-${suffix}@example.test`,
      emailVerified: true,
    });
    for (const mode of MODES) {
      const id = randomUUID();
      orgFor.set(mode, id);
      await runtime.db.insert(runtime.schema.organisations).values({
        id,
        legalName: `Key custody ${mode}`,
        slug: `key-custody-${mode.replace(/_/g, '-')}-${suffix}`,
        status: 'active',
      });
      await runtime.keys.registerOrganisationKey({
        organisationId: id,
        custodyMode: mode,
        kmsKeyArn: ARN_FOR[mode],
      });
      await runtime.keys.validateOrganisationKey(id, ARN_FOR[mode]);
    }
  });

  afterAll(async () => {
    await runtime?.sqlClient.end({ timeout: 5 });
  });

  it.each(MODES)('shows live status for a %s key and audits the view', async (mode) => {
    const organisationId = orgFor.get(mode) as string;
    const ctx = adminContext(organisationId);

    const outcome = await runtime.tenancy.runWithTenantContext(ctx, () =>
      runtime.keys.runKeyHealthCheck(),
    );
    expect(outcome).toMatchObject({ ok: true, restored: false });

    const overview = await runtime.tenancy.runWithTenantContext(ctx, () =>
      runtime.keys.getKeyCustodyOverview(),
    );
    expect(overview).toMatchObject({
      organisationId,
      custodyMode: mode,
      kmsKeyArn: ARN_FOR[mode],
      status: 'active',
      escrow: { enrolled: mode === 'client_owned_escrow' },
      cloudTrail: { clientCanQuery: mode !== 'blakpath_managed' },
      lastHealthCheck: { ok: true },
    });
    expect(overview?.history.map((entry) => entry.summary)).toEqual([
      'Health check passed',
      'Key validated',
      'Key registered',
    ]);
    expect(overview?.history[0]?.actor).toBe('Key Custody Administrator');

    const { auditEvents } = runtime.schema;
    const { and, eq } = await import('drizzle-orm');
    const views = await runtime.db
      .select({ actor: auditEvents.actorUserId, result: auditEvents.result })
      .from(auditEvents)
      .where(
        and(
          eq(auditEvents.organisationId, organisationId),
          eq(auditEvents.action, 'key.viewed'),
        ),
      );
    expect(views).toEqual([{ actor: userId, result: 'success' }]);
  });

  it('restores an unavailable key after a passing check, with every step audited', async () => {
    const organisationId = orgFor.get('client_owned') as string;
    const ctx = adminContext(organisationId);
    await runtime.keys.markOrganisationKeyUnavailable(
      organisationId,
      'DisabledException',
    );

    const locked = await runtime.tenancy.runWithTenantContext(ctx, () =>
      runtime.keys.getKeyCustodyOverview(),
    );
    expect(locked?.status).toBe('unavailable');

    const outcome = await runtime.tenancy.runWithTenantContext(ctx, () =>
      runtime.keys.runKeyHealthCheck({ restore: true }),
    );
    expect(outcome).toMatchObject({ ok: true, restored: true });

    const after = await runtime.tenancy.runWithTenantContext(ctx, () =>
      runtime.keys.getKeyCustodyOverview(),
    );
    expect(after?.status).toBe('active');
    expect(after?.history.slice(0, 3).map((entry) => entry.summary)).toEqual([
      'Status changed to active',
      'Health check passed',
      'KMS refused the key',
    ]);
  });

  it('keeps each administrator on their own organisation key', async () => {
    const managed = orgFor.get('blakpath_managed') as string;
    const overview = await runtime.tenancy.runWithTenantContext(
      adminContext(managed),
      () => runtime.keys.getKeyCustodyOverview(),
    );
    expect(overview?.kmsKeyArn).toBe(ARN_FOR.blakpath_managed);
    expect(overview?.history.every((entry) => entry.keyVersion === 1)).toBe(true);
  });

  it('allows retrying an unvalidated onboarding key but refuses overwriting validated or custody-locked keys', async () => {
    const suffix = randomUUID().slice(0, 8);
    const onboardingOrgId = randomUUID();
    await runtime.db.insert(runtime.schema.organisations).values({
      id: onboardingOrgId,
      legalName: `Key onboarding guard ${suffix}`,
      slug: `key-onboarding-guard-${suffix}`,
      status: 'active',
    });

    const firstArn =
      'arn:aws:kms:ap-southeast-2:444444444444:key/dddddddd-0000-4000-8000-000000000004';
    const retryArn =
      'arn:aws:kms:ap-southeast-2:555555555555:key/eeeeeeee-0000-4000-8000-000000000005';
    const replacementArn =
      'arn:aws:kms:ap-southeast-2:666666666666:key/ffffffff-0000-4000-8000-000000000006';

    // Initial registration fails validation and stays pending_validation.
    await runtime.keys.registerOrganisationKey({
      organisationId: onboardingOrgId,
      custodyMode: 'client_owned',
      kmsKeyArn: firstArn,
    });
    await runtime.keyService.completeOrganisationKeyValidation({
      organisationId: onboardingOrgId,
      failureCode: 'wrong_context_allowed',
      canaryCiphertext: null,
    });
    // Simulate a legacy pre-fix failed onboarding row left in unavailable status.
    await runtime.keys.setOrganisationKeyStatus(onboardingOrgId, 'unavailable');

    // Retrying onboarding with a corrected ARN repairs it and activates the key.
    const ctx = adminContext(onboardingOrgId);
    const activated = await runtime.tenancy.runWithTenantContext(ctx, () =>
      runtime.keyOnboarding.submitOrganisationKey({
        custodyMode: 'client_owned',
        kmsKeyArn: retryArn,
      }),
    );
    expect(activated).toMatchObject({
      kmsKeyArn: retryArn,
      keyVersion: 2,
      status: 'active',
      validationStatus: 'passed',
    });

    // Once active, unavailable, disabled, or pending_deletion, onboarding POST must refuse.
    for (const status of [
      'active',
      'unavailable',
      'disabled',
      'pending_deletion',
    ] as const) {
      await runtime.keys.setOrganisationKeyStatus(onboardingOrgId, status);
      await expect(
        runtime.tenancy.runWithTenantContext(ctx, () =>
          runtime.keyOnboarding.submitOrganisationKey({
            custodyMode: 'client_owned',
            kmsKeyArn: replacementArn,
          }),
        ),
      ).rejects.toBeInstanceOf(runtime.keys.OrganisationKeyAlreadyActiveError);

      const unchanged = await runtime.keys.getOrganisationKey(onboardingOrgId);
      expect(unchanged?.kmsKeyArn).toBe(retryArn);
      expect(unchanged?.keyVersion).toBe(2);
      expect(unchanged?.status).toBe(status);
    }
  });

  it('preserves human custody states across unavailable marks, health observations, and restores', async () => {
    const suffix = randomUUID().slice(0, 8);
    const custodyOrgId = randomUUID();
    await runtime.db.insert(runtime.schema.organisations).values({
      id: custodyOrgId,
      legalName: `Key custody preservation ${suffix}`,
      slug: `key-custody-preserve-${suffix}`,
      status: 'active',
    });
    const arn =
      'arn:aws:kms:ap-southeast-2:777777777777:key/12345678-0000-4000-8000-000000000007';
    await runtime.keys.registerOrganisationKey({
      organisationId: custodyOrgId,
      custodyMode: 'client_owned',
      kmsKeyArn: arn,
    });
    await runtime.keys.validateOrganisationKey(custodyOrgId, arn);

    // Custodian disables the key.
    await runtime.keys.setOrganisationKeyStatus(custodyOrgId, 'disabled');

    // Runtime KMS failure does not downgrade disabled -> unavailable.
    await runtime.keys.markOrganisationKeyUnavailable(
      custodyOrgId,
      'AccessDeniedException',
    );
    expect((await runtime.keys.getOrganisationKey(custodyOrgId))?.status).toBe(
      'disabled',
    );

    // Automatic restore refuses a human-disabled key.
    await expect(
      runtime.keys.restoreUnavailableOrganisationKey(custodyOrgId),
    ).resolves.toBe(false);
    expect((await runtime.keys.getOrganisationKey(custodyOrgId))?.status).toBe(
      'disabled',
    );

    // Healthy or unavailable health observations do not lift or downgrade disabled.
    const keyRow = await runtime.keys.getOrganisationKey(custodyOrgId);
    expect(keyRow).not.toBeNull();
    const { auditEvents } = runtime.schema;
    const { eq } = await import('drizzle-orm');
    const beforeAuditCount = (
      await runtime.db
        .select({ id: auditEvents.id })
        .from(auditEvents)
        .where(eq(auditEvents.resourceId, keyRow!.id))
    ).length;

    await runtime.keyService.saveKeyHealthObservation({
      organisationId: custodyOrgId,
      status: 'active',
      healthState: 'Enabled',
      previousStatus: 'active',
    });
    await runtime.keyService.saveKeyHealthObservation({
      organisationId: custodyOrgId,
      status: 'unavailable',
      healthState: 'AccessDeniedException',
      previousStatus: 'disabled',
    });

    expect((await runtime.keys.getOrganisationKey(custodyOrgId))?.status).toBe(
      'disabled',
    );
    const afterNoOpAuditCount = (
      await runtime.db
        .select({ id: auditEvents.id })
        .from(auditEvents)
        .where(eq(auditEvents.resourceId, keyRow!.id))
    ).length;
    expect(afterNoOpAuditCount).toBe(beforeAuditCount);

    // Escalation from disabled -> pending_deletion is recorded, and pending_deletion stays sticky.
    await runtime.keyService.saveKeyHealthObservation({
      organisationId: custodyOrgId,
      status: 'pending_deletion',
      healthState: 'PendingDeletion',
      previousStatus: 'disabled',
    });
    expect((await runtime.keys.getOrganisationKey(custodyOrgId))?.status).toBe(
      'pending_deletion',
    );

    await runtime.keys.markOrganisationKeyUnavailable(
      custodyOrgId,
      'KMSInvalidStateException',
    );
    await runtime.keyService.saveKeyHealthObservation({
      organisationId: custodyOrgId,
      status: 'active',
      healthState: 'Enabled',
      previousStatus: 'pending_deletion',
    });
    await runtime.keyService.saveKeyHealthObservation({
      organisationId: custodyOrgId,
      status: 'disabled',
      healthState: 'Disabled',
      previousStatus: 'pending_deletion',
    });
    await expect(
      runtime.keys.restoreUnavailableOrganisationKey(custodyOrgId),
    ).resolves.toBe(false);
    expect((await runtime.keys.getOrganisationKey(custodyOrgId))?.status).toBe(
      'pending_deletion',
    );

    // Meanwhile an ordinary active -> unavailable -> active round-trip still works,
    // and an in-flight healthy observation with stale previousStatus 'disabled' does
    // not undo a concurrent operator re-enable.
    await runtime.keys.setOrganisationKeyStatus(custodyOrgId, 'active');
    await runtime.keyService.saveKeyHealthObservation({
      organisationId: custodyOrgId,
      status: 'active',
      healthState: 'Enabled',
      previousStatus: 'disabled',
    });
    expect((await runtime.keys.getOrganisationKey(custodyOrgId))?.status).toBe('active');
    await runtime.keys.markOrganisationKeyUnavailable(
      custodyOrgId,
      'AccessDeniedException',
    );
    expect((await runtime.keys.getOrganisationKey(custodyOrgId))?.status).toBe(
      'unavailable',
    );
    await expect(
      runtime.keys.restoreUnavailableOrganisationKey(custodyOrgId),
    ).resolves.toBe(true);
    expect((await runtime.keys.getOrganisationKey(custodyOrgId))?.status).toBe('active');
  });
});
