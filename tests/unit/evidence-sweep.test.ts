import { beforeEach, describe, expect, it, vi } from 'vitest';
import type * as DlqModule from '@/lib/queues/dlq';
import { expectAuditedInTransaction, script, trackAudit } from './helpers/scripted-db';
import { ORG_ID } from './helpers/tenant';

const deps = vi.hoisted(() => ({
  recordAudit: vi.fn(async (_input: unknown, _tx?: unknown) => undefined),
  enqueueMalwareScan: vi.fn(async () => 'job-1'),
  inFlightScanEvidenceIds: vi.fn(async () => new Set<string>()),
  deleteObject: vi.fn(async () => undefined),
  dlqGetJobs: vi.fn(async (): Promise<unknown[]> => []),
  onTxCommit: undefined as (() => void) | undefined,
  failNextCommit: false,
}));

vi.mock('@/db/tenant-db', async () => {
  const { scriptedTenantModule } = await import('./helpers/scripted-db');
  const { ORG_ID: orgId } = await import('./helpers/tenant');
  const tenant = scriptedTenantModule(orgId);
  const scope = tenant.currentScope();
  const baseTransaction = scope.db.transaction as (
    fn: (tx: unknown) => Promise<unknown>,
  ) => Promise<unknown>;
  scope.db.transaction = async (fn: (tx: unknown) => Promise<unknown>) => {
    const result = await baseTransaction(fn);
    if (deps.failNextCommit) {
      deps.failNextCommit = false;
      throw new Error('simulated commit failure');
    }
    deps.onTxCommit?.();
    return result;
  };
  return { ...tenant, scopeFor: () => scope };
});

vi.mock('@/domains/audit/service', () => ({
  recordAudit: deps.recordAudit,
}));

vi.mock('@/lib/queues/dlq', async (importOriginal) => {
  const actual = await importOriginal<typeof DlqModule>();
  return {
    ...actual,
    getMalwareScanDlq: () => ({
      getJobs: deps.dlqGetJobs,
    }),
  };
});

vi.mock('@/lib/queues/malware-scan', () => ({
  enqueueMalwareScan: deps.enqueueMalwareScan,
  freshScanJobId: (id: string, ts: number) => `scan:${id}:${ts}`,
  inFlightScanEvidenceIds: deps.inFlightScanEvidenceIds,
}));

vi.mock('@/lib/storage/s3', () => ({
  QUARANTINE_BUCKET: 'blakpath-quarantine',
  deleteObject: deps.deleteObject,
  isMissingObject: () => false,
}));

vi.mock('@/lib/env', () => ({
  env: {
    EVIDENCE_QUARANTINE_REQUEUE_AFTER_MS: 300_000,
    EVIDENCE_PENDING_EXPIRE_MS: 86_400_000,
    EVIDENCE_QUARANTINE_ALARM_AGE_SECONDS: 900,
  },
}));

vi.mock('@/lib/observability/logger', () => ({
  logger: { info: vi.fn(), warn: vi.fn(), error: vi.fn() },
}));

const { sweepEvidenceScans } = await import('@/domains/evidence/sweep');

const LIVE_ID = '00000000-0000-4000-8000-000000000101';
const CLEAN_ID = '00000000-0000-4000-8000-000000000102';
const PENDING_ID = '00000000-0000-4000-8000-000000000103';

beforeEach(() => {
  script.reset();
  deps.recordAudit.mockReset();
  trackAudit(deps.recordAudit);
  deps.enqueueMalwareScan.mockReset();
  deps.enqueueMalwareScan.mockResolvedValue('job-1');
  deps.inFlightScanEvidenceIds.mockReset();
  deps.inFlightScanEvidenceIds.mockResolvedValue(new Set());
  deps.deleteObject.mockReset();
  deps.deleteObject.mockResolvedValue(undefined);
  deps.dlqGetJobs.mockReset();
  deps.dlqGetJobs.mockResolvedValue([]);
  deps.onTxCommit = undefined;
  deps.failNextCommit = false;
});

describe('sweepEvidenceScans hardening', () => {
  it('redrives only live quarantined UUIDs and removes stale or malformed DLQ jobs', async () => {
    const removeLive = vi.fn(async () => undefined);
    const removeAlreadyClean = vi.fn(async () => undefined);
    const removeBadId = vi.fn(async () => undefined);
    deps.dlqGetJobs.mockResolvedValue([
      {
        id: 'dlq-1',
        data: { organisationId: ORG_ID, evidenceId: LIVE_ID },
        remove: removeLive,
      },
      {
        id: 'dlq-2',
        data: { organisationId: ORG_ID, evidenceId: CLEAN_ID },
        remove: removeAlreadyClean,
      },
      {
        id: 'dlq-3',
        data: { organisationId: ORG_ID, evidenceId: 'not-a-uuid' },
        remove: removeBadId,
      },
    ]);
    script.results.push(
      [{ id: LIVE_ID }], // live quarantined lookup: only LIVE_ID is still quarantined
      [{ count: 1, oldest: new Date() }], // backlog stats
      [], // due quarantined
      [], // stale pending
    );

    const stats = await sweepEvidenceScans({
      organisationId: ORG_ID,
      correlationId: 'corr-dlq',
    });

    expect(stats).toEqual({ redriven: 1, requeued: 0, expired: 0 });
    expect(deps.enqueueMalwareScan).toHaveBeenCalledTimes(1);
    expect(deps.enqueueMalwareScan).toHaveBeenCalledWith(
      expect.objectContaining({ evidenceId: LIVE_ID }),
    );
    expect(deps.recordAudit).toHaveBeenCalledTimes(1);
    expect(deps.recordAudit).toHaveBeenCalledWith(
      expect.objectContaining({
        action: 'evidence.scan_requeued',
        resourceId: LIVE_ID,
        reason: 'evidence.scan_dlq_redrive',
      }),
    );
    expect(removeLive).toHaveBeenCalledTimes(1);
    expect(removeAlreadyClean).toHaveBeenCalledTimes(1);
    expect(removeBadId).toHaveBeenCalledTimes(1);
  });

  it('does not delete the quarantine object when completeUpload wins the race before expiry commits', async () => {
    const staleDate = new Date(Date.now() - 48 * 3_600_000);
    script.results.push(
      [{ count: 0, oldest: null }], // backlog stats
      [], // due quarantined
      [{ id: PENDING_ID, createdAt: staleDate, quarantineKey: `${ORG_ID}/pending-race` }],
      [], // conditional pending -> rejected update returns 0 rows (already quarantined)
    );

    const stats = await sweepEvidenceScans({
      organisationId: ORG_ID,
      correlationId: 'corr-race',
    });

    expect(stats).toEqual({ redriven: 0, requeued: 0, expired: 0 });
    expect(deps.deleteObject).not.toHaveBeenCalled();
    expect(deps.recordAudit).not.toHaveBeenCalled();
  });

  it('commits the pending rejection and audit before deleting the quarantine object', async () => {
    const staleDate = new Date(Date.now() - 48 * 3_600_000);
    const events: string[] = [];
    const trackedAudit = deps.recordAudit.getMockImplementation();
    deps.recordAudit.mockImplementation(async (input: unknown, tx?: unknown) => {
      events.push('audit');
      return trackedAudit?.(input, tx);
    });
    deps.onTxCommit = () => {
      events.push('commit');
    };
    deps.deleteObject.mockImplementation(async () => {
      events.push('deleteObject');
    });
    script.results.push(
      [{ count: 0, oldest: null }], // backlog stats
      [], // due quarantined
      [{ id: PENDING_ID, createdAt: staleDate, quarantineKey: `${ORG_ID}/stale-file` }],
      [{ id: PENDING_ID }], // conditional pending -> rejected update succeeds
    );

    const stats = await sweepEvidenceScans({
      organisationId: ORG_ID,
      correlationId: 'corr-expire',
    });

    expect(stats).toEqual({ redriven: 0, requeued: 0, expired: 1 });
    expect(events).toEqual(['audit', 'commit', 'deleteObject']);
    expectAuditedInTransaction('evidence.rejected');
    expect(deps.deleteObject).toHaveBeenCalledWith({
      bucket: 'blakpath-quarantine',
      key: `${ORG_ID}/stale-file`,
    });
  });

  it('does not delete the quarantine object if the rejection transaction fails on commit', async () => {
    const staleDate = new Date(Date.now() - 48 * 3_600_000);
    deps.failNextCommit = true;
    script.results.push(
      [{ count: 0, oldest: null }], // backlog stats
      [], // due quarantined
      [{ id: PENDING_ID, createdAt: staleDate, quarantineKey: `${ORG_ID}/commit-fail` }],
      [{ id: PENDING_ID }], // callback succeeds, but commit throws
    );

    await expect(
      sweepEvidenceScans({
        organisationId: ORG_ID,
        correlationId: 'corr-commit-fail',
      }),
    ).rejects.toThrow('simulated commit failure');
    expect(deps.deleteObject).not.toHaveBeenCalled();
  });
});
