import { beforeEach, describe, expect, it, vi } from 'vitest';
import { ORG_ID, USER_ID, tenantContext } from './helpers/tenant';
import { expectAuditedInTransaction, script, trackAudit } from './helpers/scripted-db';

const audit = vi.hoisted(() => ({
  recordAudit: vi.fn(async (_input: unknown, _tx?: unknown) => undefined),
}));

vi.mock('@/db/tenant-db', async () => {
  const { scriptedTenantModule } = await import('./helpers/scripted-db');
  const { ORG_ID: orgId } = await import('./helpers/tenant');
  return scriptedTenantModule(orgId);
});

vi.mock('@/domains/audit/service', () => ({
  recordAudit: audit.recordAudit,
}));

// Field sealing is covered by tenant-fields tests. Here it is a visible
// passthrough so the service's own writes can be asserted.
const sealing = vi.hoisted(() => ({
  sealWordingSnapshot: vi.fn(
    async (organisationId: string, _rowId: string, wording: unknown) =>
      wording === null ? null : `sealed:${organisationId}:${JSON.stringify(wording)}`,
  ),
  sealConsentText: vi.fn(
    async (
      organisationId: string,
      _rowId: string,
      names: {
        witnessName?: string | null;
        guardianName?: string | null;
        notes?: string | null;
      },
    ) => ({
      witnessName: names.witnessName
        ? `sealed:${organisationId}:witness:${names.witnessName}`
        : null,
      guardianName: names.guardianName
        ? `sealed:${organisationId}:guardian:${names.guardianName}`
        : null,
      notes: names.notes ? `sealed:${organisationId}:notes:${names.notes}` : null,
    }),
  ),
  openConsentRows: vi.fn(async (_organisationId: string, rows: readonly unknown[]) => [
    ...rows,
  ]),
}));

vi.mock('@/lib/encryption/tenant-fields', () => sealing);

const {
  recordConsent,
  withdrawConsent,
  listConsents,
  listConsentsForClient,
  hasLiveConsent,
} = await import('@/domains/consent');
const { consentRecords } = await import('@/db/schema');
const { AuthorizationError } = await import('@/lib/permissions/errors');
const { TenantContextError, runWithTenantContext } =
  await import('@/lib/tenancy/context');

const SUBJECT = '00000000-0000-4000-8000-000000000001';
const OTHER = '00000000-0000-4000-8000-0000000000ee';
const asApplicant = <T>(fn: () => Promise<T>) =>
  runWithTenantContext(
    { ...tenantContext(['application:create']), roles: ['applicant'] },
    fn,
  );

beforeEach(() => {
  script.reset();
  audit.recordAudit.mockClear();
  trackAudit(audit.recordAudit);
  sealing.sealWordingSnapshot.mockClear();
  sealing.sealConsentText.mockClear();
  sealing.openConsentRows.mockClear();
});

describe('consent', () => {
  it('refuses to record a grant with no tenant context or no intake permission', async () => {
    await expect(
      recordConsent({ subjectUserId: SUBJECT, purpose: 'representative-access' }),
    ).rejects.toBeInstanceOf(TenantContextError);

    await expect(
      runWithTenantContext(tenantContext([]), () =>
        recordConsent({ subjectUserId: SUBJECT, purpose: 'representative-access' }),
      ),
    ).rejects.toMatchObject({ code: 'PERMISSION_DENIED' });
    expect(script.ops).toEqual([]);
    expect(audit.recordAudit).not.toHaveBeenCalled();
  });

  it('records an explicit grant and nothing that decides identity', async () => {
    script.results.push(
      [{ id: SUBJECT }], // assertKnownAccount
      [], // no tenant consent wording configured
      [{ id: 'consent-1', status: 'granted', wordingSnapshot: null }],
    );

    const row = await runWithTenantContext(tenantContext(['application:create']), () =>
      recordConsent({
        subjectUserId: SUBJECT,
        purpose: '  representative-access  ',
        notes: 'Spoken consent at intake',
      }),
    );

    expect(row).toMatchObject({ id: 'consent-1', status: 'granted' });
    expect(script.ops).toEqual(['select', 'select', 'insert']);
    expect(script.writes[0]?.payload).toMatchObject({
      organisationId: ORG_ID,
      subjectUserId: SUBJECT,
      recordedByUserId: USER_ID,
      purpose: 'representative-access',
      status: 'granted',
      notes: `sealed:${ORG_ID}:notes:Spoken consent at intake`,
      wordingSnapshot: null,
    });
    expect(script.writes[0]?.payload).not.toHaveProperty('score');
    expect(audit.recordAudit).toHaveBeenCalledWith(
      expect.objectContaining({ action: 'consent.recorded', result: 'success' }),
      expect.anything(),
    );
    expectAuditedInTransaction('consent.recorded');
    expect(script.wheres).toEqual([]);
  });

  it('snapshots the tenant consent wording sealed to the new row', async () => {
    const wording = { version: 2, text: 'I agree to share my records.' };
    script.results.push(
      [{ id: SUBJECT }], // assertKnownAccount
      [{ consentWording: wording }],
      [{ id: 'consent-2', status: 'granted', wordingSnapshot: 'sealed' }],
    );

    await runWithTenantContext(tenantContext(['application:create']), () =>
      recordConsent({ subjectUserId: SUBJECT, purpose: 'representative-access' }),
    );

    const payload = script.writes[0]?.payload as { id: string; wordingSnapshot: unknown };
    expect(sealing.sealWordingSnapshot).toHaveBeenCalledWith(ORG_ID, payload.id, wording);
    expect(payload.wordingSnapshot).toBe(`sealed:${ORG_ID}:${JSON.stringify(wording)}`);
    expect(sealing.openConsentRows).toHaveBeenCalledWith(ORG_ID, [
      expect.objectContaining({ id: 'consent-2' }),
    ]);
  });

  it('refuses an account this organisation does not know', async () => {
    script.results.push([]);
    await expect(
      runWithTenantContext(tenantContext(['application:create']), () =>
        recordConsent({ subjectUserId: OTHER, purpose: 'evidence-handling' }),
      ),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
    expect(script.ops).toEqual(['select']);
    expect(script.writes).toEqual([]);
  });

  it('rejects a blank purpose before writing', async () => {
    await expect(
      runWithTenantContext(tenantContext(['application:update-intake']), () =>
        recordConsent({ subjectUserId: SUBJECT, purpose: '   ' }),
      ),
    ).rejects.toThrow();
    expect(script.ops).toEqual([]);
  });

  it('withdraws a grant and hides a missing row as a generic refusal', async () => {
    script.results.push([]);
    await expect(
      runWithTenantContext(tenantContext(['application:assign']), () =>
        withdrawConsent('missing'),
      ),
    ).rejects.toBeInstanceOf(AuthorizationError);
    await expect(
      runWithTenantContext(tenantContext(['application:assign']), () =>
        withdrawConsent('missing'),
      ),
    ).rejects.toThrow(/permission/i);

    script.results.push([{ id: 'consent-1', status: 'withdrawn' }], []);
    await expect(
      runWithTenantContext(tenantContext(['application:assign']), () =>
        withdrawConsent('consent-1'),
      ),
    ).resolves.toMatchObject({ status: 'withdrawn' });
    expect(script.writes[0]?.payload).toMatchObject({ status: 'withdrawn' });
    expect(script.wheres[0]).toBe(consentRecords.organisationId);
  });

  it('cascades consent withdrawal to revoke linked representative authorisations in the same transaction', async () => {
    script.results.push(
      [{ id: 'consent-rep', status: 'withdrawn' }],
      [{ id: 'rep-auth-1' }, { id: 'rep-auth-2' }],
    );

    await expect(
      runWithTenantContext(tenantContext(['application:assign']), () =>
        withdrawConsent('consent-rep'),
      ),
    ).resolves.toMatchObject({ id: 'consent-rep', status: 'withdrawn' });

    expect(script.writes).toHaveLength(2);
    expect(script.writes[1]?.payload).toMatchObject({ status: 'revoked' });
    expect(audit.recordAudit).toHaveBeenCalledWith(
      expect.objectContaining({
        action: 'consent.withdrawn',
        resourceId: 'consent-rep',
        after: {
          data: { revokedRepresentativeCount: 2 },
          allow: ['revokedRepresentativeCount'],
        },
      }),
      expect.anything(),
    );
    expect(audit.recordAudit).toHaveBeenCalledWith(
      expect.objectContaining({
        action: 'representative.revoked',
        resourceId: 'rep-auth-1',
        reason: 'consent.withdrawn',
      }),
      expect.anything(),
    );
    expect(audit.recordAudit).toHaveBeenCalledWith(
      expect.objectContaining({
        action: 'representative.revoked',
        resourceId: 'rep-auth-2',
        reason: 'consent.withdrawn',
      }),
      expect.anything(),
    );
    expectAuditedInTransaction('representative.revoked');
  });

  it('records versioned consent for non-account clients, verbal witnesses, and guardians with encrypted names', async () => {
    const CLIENT_ID = '00000000-0000-4000-8000-0000000000cc';

    // Requires either subjectUserId or clientId
    await expect(
      runWithTenantContext(tenantContext(['application:create']), () =>
        recordConsent({ purpose: 'evidence-handling' }),
      ),
    ).rejects.toThrow();

    // Verbal consent requires witnessName
    await expect(
      runWithTenantContext(tenantContext(['application:create']), () =>
        recordConsent({
          clientId: CLIENT_ID,
          purpose: 'evidence-handling',
          method: 'verbal_witnessed',
        }),
      ),
    ).rejects.toThrow();

    // Guardian consent requires guardianName and guardianRelationship
    await expect(
      runWithTenantContext(tenantContext(['application:create']), () =>
        recordConsent({
          clientId: CLIENT_ID,
          purpose: 'evidence-handling',
          method: 'guardian_representative',
          guardianName: 'Aunty May',
        }),
      ),
    ).rejects.toThrow();

    // Record guardian consent for a non-account client with APP 5 wording version + SHA-256
    script.results.push(
      [{ id: CLIENT_ID }], // assertTenantClient
      [{ consentWording: { title: 'Notice', version: '2026-12', body: 'Privacy text' } }],
      [
        {
          id: 'consent-client-1',
          clientId: CLIENT_ID,
          subjectUserId: null,
          method: 'guardian_representative',
          wordingVersion: '2026-12',
          status: 'granted',
          wordingSnapshot: 'sealed',
        },
      ],
    );

    const created = await runWithTenantContext(
      tenantContext(['application:create']),
      () =>
        recordConsent({
          clientId: CLIENT_ID,
          purpose: 'inter-organisation-sharing',
          method: 'guardian_representative',
          guardianName: 'Aunty May',
          guardianRelationship: 'legal_guardian',
        }),
    );
    expect(created).toMatchObject({ id: 'consent-client-1', clientId: CLIENT_ID });
    const insertPayload = script.writes[0]?.payload as Record<string, unknown>;
    expect(insertPayload.subjectUserId).toBeNull();
    expect(insertPayload.clientId).toBe(CLIENT_ID);
    expect(insertPayload.wordingVersion).toBe('2026-12');
    expect(insertPayload.wordingSha256).toMatch(/^[0-9a-f]{64}$/);
    expect(insertPayload.guardianName).toBe(`sealed:${ORG_ID}:guardian:Aunty May`);
    // Audit metadata never includes encrypted guardian/witness names.
    expect(JSON.stringify(audit.recordAudit.mock.calls)).not.toContain('Aunty May');

    // Staff can list consents for a non-account client; applicants are refused.
    script.results.push([{ id: CLIENT_ID }], [{ id: 'consent-client-1' }]);
    await expect(
      runWithTenantContext(tenantContext(['application:read-any']), () =>
        listConsentsForClient(CLIENT_ID),
      ),
    ).resolves.toEqual([{ id: 'consent-client-1' }]);
    await expect(
      asApplicant(() => listConsentsForClient(CLIENT_ID)),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
  });

  it('lists grants and reports whether a live grant is on file', async () => {
    script.results.push([{ id: 'consent-1', purpose: 'representative-access' }]);
    await expect(
      runWithTenantContext(tenantContext(['application:read-assigned']), () =>
        listConsents(SUBJECT),
      ),
    ).resolves.toEqual([{ id: 'consent-1', purpose: 'representative-access' }]);

    script.results.push([]);
    await expect(
      runWithTenantContext(tenantContext(['application:read-any']), () =>
        hasLiveConsent(SUBJECT, 'representative-access'),
      ),
    ).resolves.toBe(false);

    script.results.push([{ id: 'consent-1' }]);
    await expect(
      runWithTenantContext(tenantContext(['application:read-any']), () =>
        hasLiveConsent(SUBJECT, 'representative-access'),
      ),
    ).resolves.toBe(true);
  });
});

describe('applicant-only callers', () => {
  it('refuses to record consent in another person name before any query', async () => {
    await expect(
      asApplicant(() =>
        recordConsent({ subjectUserId: OTHER, purpose: 'representative-access' }),
      ),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
    expect(script.ops).toEqual([]);
    expect(audit.recordAudit).toHaveBeenCalledWith(
      expect.objectContaining({
        action: 'consent.recorded',
        result: 'denied',
        reason: 'consent.subject_not_self',
      }),
    );
  });

  it('records consent about themselves', async () => {
    script.results.push(
      [],
      [{ id: 'consent-9', status: 'granted', wordingSnapshot: null }],
    );
    await expect(
      asApplicant(() =>
        recordConsent({ subjectUserId: USER_ID, purpose: 'representative-access' }),
      ),
    ).resolves.toMatchObject({ id: 'consent-9', status: 'granted' });
    expect(script.ops).toEqual(['select', 'insert']);
    expect(script.writes[0]?.payload).toMatchObject({
      subjectUserId: USER_ID,
      recordedByUserId: USER_ID,
    });
  });

  it('refuses to list another person consent', async () => {
    await expect(asApplicant(() => listConsents(OTHER))).rejects.toMatchObject({
      code: 'POLICY_DENIED',
    });
    expect(script.ops).toEqual([]);
  });

  it('lists their own consent', async () => {
    script.results.push([{ id: 'consent-1', subjectUserId: USER_ID }]);
    await expect(asApplicant(() => listConsents(USER_ID))).resolves.toEqual([
      { id: 'consent-1', subjectUserId: USER_ID },
    ]);
  });

  it('refuses to withdraw another person consent without updating', async () => {
    script.results.push([{ subjectUserId: OTHER }]);
    await expect(asApplicant(() => withdrawConsent('consent-1'))).rejects.toMatchObject({
      code: 'POLICY_DENIED',
    });
    expect(script.ops).toEqual(['select']);
  });

  it('refuses a missing record the same way as a foreign one', async () => {
    script.results.push([]);
    await expect(asApplicant(() => withdrawConsent('missing'))).rejects.toMatchObject({
      code: 'POLICY_DENIED',
    });
    expect(script.ops).toEqual(['select']);
  });

  it('withdraws their own consent', async () => {
    script.results.push(
      [{ subjectUserId: USER_ID }],
      [{ id: 'consent-1', status: 'withdrawn' }],
      [],
    );
    await expect(asApplicant(() => withdrawConsent('consent-1'))).resolves.toMatchObject({
      status: 'withdrawn',
    });
    expect(script.ops).toEqual(['select', 'update', 'update']);
  });

  it('leaves staff able to read consent for any person', async () => {
    script.results.push([{ id: 'consent-1', subjectUserId: OTHER }]);
    await expect(
      runWithTenantContext(tenantContext(['application:update-intake']), () =>
        listConsents(OTHER),
      ),
    ).resolves.toEqual([{ id: 'consent-1', subjectUserId: OTHER }]);
  });
});
