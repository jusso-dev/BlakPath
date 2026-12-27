import { beforeEach, describe, expect, it, vi } from 'vitest';
import { ZodError } from 'zod';

const selected: unknown[][] = [];
const ops: string[] = [];
const insertedValues: unknown[] = [];
const updatedSets: unknown[] = [];
let onConflictCalls = 0;
let executeCalls = 0;
let deleteCount = 0;

vi.mock('@/db/client', () => {
  function makeChain(op: string, next: () => unknown): Record<string, unknown> {
    const chain: Record<string, unknown> = {};
    const passthrough = () => chain;
    for (const method of ['from', 'where', 'orderBy', 'limit']) {
      chain[method] = passthrough;
    }
    chain.values = (payload: unknown) => {
      insertedValues.push(payload);
      return chain;
    };
    chain.set = (payload: unknown) => {
      updatedSets.push(payload);
      return chain;
    };
    chain.onConflictDoUpdate = () => {
      onConflictCalls += 1;
      return chain;
    };
    chain.returning = () => Promise.resolve(next());
    chain.then = (
      resolve: (value: unknown) => unknown,
      reject?: (reason: unknown) => unknown,
    ) => Promise.resolve().then(next).then(resolve, reject);
    ops.push(op);
    return chain;
  }

  const db = {
    select: () => makeChain('select', () => selected.shift() ?? []),
    selectDistinct: () => makeChain('selectDistinct', () => selected.shift() ?? []),
    insert: () => makeChain('insert', () => selected.shift() ?? []),
    update: () => makeChain('update', () => selected.shift() ?? []),
    delete: () =>
      makeChain('delete', () => {
        deleteCount += 1;
        return selected.shift() ?? [];
      }),
    execute: async () => {
      executeCalls += 1;
      ops.push('execute');
      return [];
    },
    transaction: async (fn: (tx: unknown) => unknown) => fn(db),
  };

  return { db };
});

vi.mock('@/domains/audit/service', () => ({
  recordPlatformAudit: vi.fn(),
}));

const {
  clearOrganisationFeatureFlagOverride,
  FeatureFlagGovernanceError,
  FeatureFlagOrganisationNotFoundError,
  listOperatorFeatureFlags,
  operatorCanSetFlag,
  setOperatorFeatureFlag,
} = await import('@/domains/feature-flags');
const { recordPlatformAudit } = await import('@/domains/audit/service');

const ORG_A = '00000000-0000-4000-8000-000000000010';
const ORG_B = '00000000-0000-4000-8000-000000000020';

const ACTOR = {
  actorUserId: '00000000-0000-4000-8000-000000000001',
  sessionId: 'session-1',
  correlationId: 'corr-1',
  requestId: 'req-1',
} as const;

beforeEach(() => {
  selected.length = 0;
  ops.length = 0;
  insertedValues.length = 0;
  updatedSets.length = 0;
  onConflictCalls = 0;
  executeCalls = 0;
  deleteCount = 0;
  vi.mocked(recordPlatformAudit).mockReset();
  vi.mocked(recordPlatformAudit).mockResolvedValue({
    id: 'audit-1',
    organisationId: null,
    hash: 'h',
    prevHash: null,
    timestamp: new Date(),
  });
});

describe('feature-flag governance catalog', () => {
  it('blocks platform operators from enabling aiFeatures at any scope while allowing kill-switch disable', () => {
    expect(operatorCanSetFlag('aiFeatures', null, true)).toBe(false);
    expect(operatorCanSetFlag('aiFeatures', ORG_A, true)).toBe(false);
    expect(operatorCanSetFlag('aiFeatures', ORG_A, false)).toBe(true);
    expect(operatorCanSetFlag('aiFeatures', null, false)).toBe(true);
    expect(operatorCanSetFlag('calendar-resource-hard-block', null, true)).toBe(true);
    expect(operatorCanSetFlag('calendar-resource-hard-block', ORG_A, true)).toBe(true);
  });
});

describe('setOperatorFeatureFlag', () => {
  it('rejects unknown flag keys with ZodError', async () => {
    await expect(
      setOperatorFeatureFlag(
        {
          key: 'unknown-flag' as never,
          organisationId: null,
          enabled: true,
        },
        ACTOR,
      ),
    ).rejects.toBeInstanceOf(ZodError);
    expect(ops).toEqual([]);
    expect(recordPlatformAudit).not.toHaveBeenCalled();
  });

  it('denies enabling aiFeatures (platform or tenant) and writes a denied platform audit entry', async () => {
    await expect(
      setOperatorFeatureFlag(
        { key: 'aiFeatures', organisationId: null, enabled: true },
        ACTOR,
      ),
    ).rejects.toBeInstanceOf(FeatureFlagGovernanceError);

    await expect(
      setOperatorFeatureFlag(
        { key: 'aiFeatures', organisationId: ORG_A, enabled: true },
        ACTOR,
      ),
    ).rejects.toBeInstanceOf(FeatureFlagGovernanceError);

    expect(ops).toEqual([]);
    expect(recordPlatformAudit).toHaveBeenCalledTimes(2);
    expect(vi.mocked(recordPlatformAudit).mock.calls[0]?.[0]).toMatchObject({
      action: 'admin.feature_flag_changed',
      resourceType: 'feature_flag',
      resourceId: 'aiFeatures',
      result: 'denied',
      reason: 'ai_features.governance_required',
      actingRole: 'platform-operator',
    });
  });

  it('allows an operator to disable aiFeatures for an organisation as an emergency kill switch', async () => {
    // 1. org exists, 2. existing flag row is enabled=true, 3. upsert
    selected.push([{ id: ORG_A }], [{ id: 'ff-1', enabled: true }], []);

    const result = await setOperatorFeatureFlag(
      { key: 'aiFeatures', organisationId: ORG_A, enabled: false },
      ACTOR,
    );

    expect(result).toEqual({
      key: 'aiFeatures',
      organisationId: ORG_A,
      enabled: false,
      changed: true,
    });
    expect(executeCalls).toBe(1);
    expect(onConflictCalls).toBe(1);
    expect(recordPlatformAudit).toHaveBeenCalledOnce();
    expect(vi.mocked(recordPlatformAudit).mock.calls[0]?.[0]).toMatchObject({
      action: 'admin.feature_flag_changed',
      resourceType: 'feature_flag',
      resourceId: 'aiFeatures',
      result: 'success',
      reason: 'feature_flag.tenant_override_updated',
    });
    expect(vi.mocked(recordPlatformAudit).mock.calls[0]?.[1]).toBeDefined();
  });

  it('inserts and updates platform defaults (NULL organisationId) with an advisory lock and without onConflictDoUpdate', async () => {
    // Insert path: no existing platform row
    selected.push([], []);

    const first = await setOperatorFeatureFlag(
      { key: 'calendar-resource-hard-block', organisationId: null, enabled: true },
      ACTOR,
    );
    expect(first.changed).toBe(true);
    expect(executeCalls).toBe(1);
    expect(onConflictCalls).toBe(0);
    expect(insertedValues).toEqual([
      {
        organisationId: null,
        key: 'calendar-resource-hard-block',
        enabled: true,
      },
    ]);
    expect(recordPlatformAudit).toHaveBeenCalledOnce();

    // Update path with duplicate legacy NULL rows: updates first row and cleans up duplicates
    selected.length = 0;
    ops.length = 0;
    updatedSets.length = 0;
    vi.mocked(recordPlatformAudit).mockClear();
    selected.push(
      [
        { id: 'ff-keep', enabled: true },
        { id: 'ff-dup', enabled: true },
      ],
      [],
      [],
    );

    const second = await setOperatorFeatureFlag(
      { key: 'calendar-resource-hard-block', organisationId: null, enabled: false },
      ACTOR,
    );
    expect(second.changed).toBe(true);
    expect(onConflictCalls).toBe(0);
    expect(deleteCount).toBe(1);
    expect(updatedSets).toHaveLength(1);
    expect(recordPlatformAudit).toHaveBeenCalledOnce();
  });

  it('does not write or audit when a platform default is unchanged', async () => {
    selected.push([{ id: 'ff-1', enabled: true }]);

    const result = await setOperatorFeatureFlag(
      { key: 'calendar-resource-hard-block', organisationId: null, enabled: true },
      ACTOR,
    );
    expect(result.changed).toBe(false);
    expect(insertedValues).toHaveLength(0);
    expect(updatedSets).toHaveLength(0);
    expect(recordPlatformAudit).not.toHaveBeenCalled();
  });

  it('rejects unknown organisation IDs with FeatureFlagOrganisationNotFoundError', async () => {
    selected.push([]);

    await expect(
      setOperatorFeatureFlag(
        { key: 'calendar-resource-hard-block', organisationId: ORG_A, enabled: true },
        ACTOR,
      ),
    ).rejects.toBeInstanceOf(FeatureFlagOrganisationNotFoundError);
    expect(recordPlatformAudit).not.toHaveBeenCalled();
  });
});

describe('clearOrganisationFeatureFlagOverride', () => {
  it('deletes the tenant override and audits on the platform chain', async () => {
    selected.push([{ id: ORG_A }], [{ id: 'ff-1', enabled: true }]);

    const result = await clearOrganisationFeatureFlagOverride(
      { key: 'calendar-resource-hard-block', organisationId: ORG_A },
      ACTOR,
    );
    expect(result).toEqual({
      key: 'calendar-resource-hard-block',
      organisationId: ORG_A,
      cleared: true,
    });
    expect(executeCalls).toBe(1);
    expect(recordPlatformAudit).toHaveBeenCalledOnce();
    expect(vi.mocked(recordPlatformAudit).mock.calls[0]?.[0]).toMatchObject({
      action: 'admin.feature_flag_changed',
      resourceId: 'calendar-resource-hard-block',
      result: 'success',
      reason: 'feature_flag.override_cleared',
    });
  });

  it('returns cleared=false without auditing when no override row exists', async () => {
    selected.push([{ id: ORG_A }], []);

    const result = await clearOrganisationFeatureFlagOverride(
      { key: 'calendar-resource-hard-block', organisationId: ORG_A },
      ACTOR,
    );
    expect(result.cleared).toBe(false);
    expect(recordPlatformAudit).not.toHaveBeenCalled();
  });

  it('clears a platform-wide aiFeatures emergency disable row when organisationId is null', async () => {
    selected.push([{ id: 'ff-plat-ai', enabled: false }]);

    const result = await clearOrganisationFeatureFlagOverride(
      { key: 'aiFeatures', organisationId: null },
      ACTOR,
    );
    expect(result).toEqual({
      key: 'aiFeatures',
      organisationId: null,
      cleared: true,
    });
    expect(executeCalls).toBe(1);
    expect(recordPlatformAudit).toHaveBeenCalledOnce();
    expect(vi.mocked(recordPlatformAudit).mock.calls[0]?.[0]).toMatchObject({
      action: 'admin.feature_flag_changed',
      resourceId: 'aiFeatures',
      result: 'success',
      reason: 'feature_flag.platform_default_cleared',
    });
  });
});

describe('listOperatorFeatureFlags', () => {
  it('builds platform defaults, sorted overrides, and AI governance flags', async () => {
    const now = new Date('2026-11-01T00:00:00.000Z');
    selected.push(
      [
        {
          id: ORG_B,
          legalName: 'Wurundjeri Council',
          slug: 'wurundjeri',
          status: 'active',
        },
        {
          id: ORG_A,
          legalName: 'Awabakal Land Council',
          slug: 'awabakal',
          status: 'active',
        },
      ],
      [
        {
          id: 'ff-plat',
          organisationId: null,
          key: 'calendar-resource-hard-block',
          enabled: true,
          updatedAt: now,
        },
        {
          id: 'ff-ai-a',
          organisationId: ORG_A,
          key: 'aiFeatures',
          enabled: true,
          updatedAt: now,
        },
      ],
      [{ organisationId: ORG_A }],
    );

    const snapshot = await listOperatorFeatureFlags();
    expect(snapshot.platformDefaults).toEqual([
      {
        key: 'calendar-resource-hard-block',
        enabled: true,
        hasStoredRow: true,
        updatedAt: now.toISOString(),
      },
      {
        key: 'aiFeatures',
        enabled: false,
        hasStoredRow: false,
        updatedAt: null,
      },
    ]);
    expect(snapshot.overrides).toEqual([
      {
        id: 'ff-ai-a',
        key: 'aiFeatures',
        organisationId: ORG_A,
        organisationName: 'Awabakal Land Council',
        organisationSlug: 'awabakal',
        organisationStatus: 'active',
        enabled: true,
        hasAiGovernanceApproval: true,
        updatedAt: now.toISOString(),
      },
    ]);
    expect(snapshot.organisationsTruncated).toBe(false);
    expect(
      snapshot.organisations.find((o) => o.id === ORG_A)?.hasAiGovernanceApproval,
    ).toBe(true);
    expect(
      snapshot.organisations.find((o) => o.id === ORG_B)?.hasAiGovernanceApproval,
    ).toBe(false);
  });

  it('loads override organisations that fall outside a filtered or capped directory page', async () => {
    const now = new Date('2026-11-01T00:00:00.000Z');
    const orgOutside = '00000000-0000-4000-8000-000000009999';
    const pageOf501 = Array.from({ length: 501 }, (_, idx) => ({
      id: `00000000-0000-4000-8000-${String(idx + 1).padStart(12, '0')}`,
      legalName: `Council ${String(idx + 1).padStart(3, '0')}`,
      slug: `council-${idx + 1}`,
      status: 'active',
    }));
    selected.push(
      pageOf501,
      [
        {
          id: 'ff-extra',
          organisationId: orgOutside,
          key: 'aiFeatures',
          enabled: true,
          updatedAt: now,
        },
      ],
      [{ organisationId: orgOutside }],
      // Follow-up fetch for missing override organisations:
      [
        {
          id: orgOutside,
          legalName: 'Wurundjeri Council',
          slug: 'wurundjeri',
          status: 'active',
        },
      ],
    );

    const snapshot = await listOperatorFeatureFlags({ q: 'council' });
    expect(snapshot.organisations).toHaveLength(500);
    expect(snapshot.organisationsTruncated).toBe(true);
    expect(snapshot.overrides).toEqual([
      expect.objectContaining({
        organisationId: orgOutside,
        organisationName: 'Wurundjeri Council',
        enabled: true,
        hasAiGovernanceApproval: true,
      }),
    ]);
  });
});
