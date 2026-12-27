import { beforeEach, describe, expect, it, vi } from 'vitest';
import { runWithTenantContext } from '@/lib/tenancy/context';
import { ORG_ID, tenantContext } from './helpers/tenant';
import { script, scriptedDatabase, trackAudit } from './helpers/scripted-db';

const dbMock = vi.hoisted(() => ({
  db: null as Record<string, unknown> | null,
  executeCalls: 0,
}));
const auditSpy = vi.hoisted(() => vi.fn());

vi.mock('@/db/tenant-db', () => {
  const scope = (organisationId: string) => ({
    organisationId,
    get db() {
      return dbMock.db;
    },
    where: (_col: unknown, ...extra: unknown[]) => extra,
    insertValues: <T extends Record<string, unknown>>(values: T) => ({
      ...values,
      organisationId,
    }),
    assertOwned: <T extends { organisationId: string }>(row: T | undefined) => row,
  });
  return {
    currentScope: () => scope(ORG_ID),
    scopeFor: (orgId: string) => scope(orgId),
  };
});

vi.mock('@/domains/audit/service', () => ({
  recordAudit: auditSpy,
}));

const { getTenantAiFeatures, setTenantAiFeatures, tenantAiOptedIn } =
  await import('@/domains/mcp/opt-in');

beforeEach(() => {
  script.reset();
  const baseDb = scriptedDatabase();
  dbMock.executeCalls = 0;
  baseDb.execute = async () => {
    dbMock.executeCalls += 1;
    script.ops.push('execute');
    return [];
  };
  const origTransaction = baseDb.transaction as (
    fn: (tx: unknown) => Promise<unknown>,
  ) => Promise<unknown>;
  baseDb.transaction = async (fn: (tx: unknown) => Promise<unknown>) =>
    origTransaction(async (tx) => {
      (tx as Record<string, unknown>).execute = baseDb.execute;
      return fn(tx);
    });
  dbMock.db = baseDb;
  auditSpy.mockReset();
  trackAudit(auditSpy);
});

describe('tenant AI features platform kill switch and locking', () => {
  it('blocks tenantAiOptedIn when a platform-wide aiFeatures=false kill switch is stored', async () => {
    // 1. approval query (.limit(1) consumes synchronously in Promise.all)
    // 2. flagRows query (awaited via .then)
    script.results.push(
      [{ id: 'approval-1' }],
      [
        { organisationId: ORG_ID, enabled: true },
        { organisationId: null, enabled: false },
      ],
    );

    const optedIn = await runWithTenantContext(tenantContext(['tenant:configure']), () =>
      tenantAiOptedIn(),
    );
    expect(optedIn).toBe(false);
  });

  it('allows tenantAiOptedIn when tenant is enabled with governance approval and no platform kill switch exists', async () => {
    script.results.push(
      [{ id: 'approval-1' }],
      [{ organisationId: ORG_ID, enabled: true }],
    );

    const status = await runWithTenantContext(tenantContext(['tenant:configure']), () =>
      getTenantAiFeatures(),
    );
    expect(status).toEqual({
      enabled: true,
      governanceRecorded: true,
      platformDisabled: false,
    });
  });

  it('never enables AI features from a platform row alone without tenant opt-in', async () => {
    script.results.push(
      [{ id: 'approval-1' }],
      [{ organisationId: null, enabled: true }],
    );

    const optedIn = await runWithTenantContext(tenantContext(['tenant:configure']), () =>
      tenantAiOptedIn(),
    );
    expect(optedIn).toBe(false);
  });

  it('acquires the per-organisation advisory lock when changing tenant AI features', async () => {
    const baseDb = dbMock.db!;
    const origInsert = baseDb.insert as () => Record<string, unknown>;
    baseDb.insert = () => {
      const chain = origInsert();
      chain.onConflictDoUpdate = () => chain;
      return chain;
    };

    script.results.push(
      [], // featureFlags upsert
      [{ id: 'approval-1' }], // readStatus approval
      [{ organisationId: ORG_ID, enabled: false }], // readStatus flagRows
    );

    const status = await runWithTenantContext(tenantContext(['tenant:configure']), () =>
      setTenantAiFeatures({ enabled: false }, true),
    );
    expect(dbMock.executeCalls).toBe(1);
    expect(status.enabled).toBe(false);
    expect(script.audits[0]?.inTransaction).toBe(true);
  });
});
