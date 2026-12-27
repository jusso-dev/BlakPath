import { beforeEach, describe, expect, it, vi } from 'vitest';

const addJob = vi.hoisted(() => vi.fn(async () => 'job'));
vi.mock('@/lib/queues', () => ({
  addJob,
  QueueName: { EncryptionBackfill: 'encryption-backfill' },
}));

const { enqueueEncryptionBackfillCursor } = await import('@/lib/encryption/backfill');

const ORGANISATION = '00000000-0000-4000-8000-000000000001';

function jobIds(): unknown[] {
  return (addJob.mock.calls as unknown as Array<[string, string, object, object]>).map(
    ([, , , options]) => (options as { jobId?: string }).jobId,
  );
}

beforeEach(() => {
  addJob.mockClear();
});

describe('encryption backfill job ids', () => {
  it('collapses a retry but not a later run', async () => {
    const batch = { organisationId: ORGANISATION, cursor: 'clients:' };
    await enqueueEncryptionBackfillCursor({ ...batch, correlationId: 'run-1' });
    await enqueueEncryptionBackfillCursor({ ...batch, correlationId: 'run-1' });
    await enqueueEncryptionBackfillCursor({ ...batch, correlationId: 'run-2' });
    const [first, retry, laterRun] = jobIds();
    expect(retry).toBe(first);
    expect(laterRun).not.toBe(first);
  });

  it('starts each run under its own id', async () => {
    for (const correlationId of ['run-1', 'run-2']) {
      await enqueueEncryptionBackfillCursor({
        organisationId: ORGANISATION,
        correlationId,
      });
    }
    expect(new Set(jobIds()).size).toBe(2);
  });
});
