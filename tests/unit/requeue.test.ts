import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { QUEUE_WAIT_MS } from '@/lib/deadline';

const queue = vi.hoisted(() => ({ getJob: vi.fn() }));
vi.mock('@/lib/queues', () => ({
  QueueName: { Email: 'email' },
  getQueue: () => queue,
}));

const { QueueName } = await import('@/lib/queues');
const { clearFinishedJob, FAILED_RETRY_MS } = await import('@/lib/queues/requeue');

const NOW = new Date('2026-12-28T00:00:00.000Z');
const never = () => new Promise<never>(() => undefined);
const clear = () => clearFinishedJob(QueueName.Email, 'job-1', NOW);

function job(state: string, finishedOn?: number) {
  return {
    finishedOn,
    getState: vi.fn(async (): Promise<string> => state),
    remove: vi.fn(async (): Promise<void> => undefined),
  };
}

describe('clearFinishedJob', () => {
  beforeEach(() => {
    vi.useFakeTimers();
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  it.each([
    { state: 'waiting', cleared: false },
    { state: 'active', cleared: false },
    { state: 'delayed', cleared: false },
    { state: 'completed', cleared: true },
  ])('makes way for a new job only when a $state one is done', async (example) => {
    const existing = job(example.state);
    queue.getJob.mockResolvedValue(existing);
    expect(await clear()).toBe(example.cleared);
    expect(existing.remove).toHaveBeenCalledTimes(example.cleared ? 1 : 0);
  });

  it('waits before clearing a job that failed', async () => {
    queue.getJob.mockResolvedValue(job('failed', NOW.getTime() - FAILED_RETRY_MS + 1));
    expect(await clear()).toBe(false);
    queue.getJob.mockResolvedValue(job('failed', NOW.getTime() - FAILED_RETRY_MS));
    expect(await clear()).toBe(true);
  });

  it.each(['getJob', 'getState', 'remove'] as const)(
    'gives up when Redis stops answering at %s',
    async (step) => {
      const existing = job('completed');
      if (step === 'getJob') queue.getJob.mockImplementation(never);
      else {
        existing[step].mockImplementation(never);
        queue.getJob.mockResolvedValue(existing);
      }
      const attempt = expect(clear()).rejects.toThrow(/No answer/);
      await vi.advanceTimersByTimeAsync(QUEUE_WAIT_MS);
      await attempt;
    },
  );
});
