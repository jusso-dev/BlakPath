import { vi } from 'vitest';

/**
 * Stand-in for the BullMQ queue, so a test decides when a job runs. Like BullMQ,
 * a finished job keeps its id and adding that id again does nothing.
 *
 *   vi.mock('@/lib/queues', async (importOriginal) => ({
 *     ...(await importOriginal<object>()),
 *     ...(await import('./helpers/fake-queue')).fakeQueue,
 *   }));
 */
export interface FakeJob {
  name: string;
  data: Record<string, string>;
  state: 'waiting' | 'completed' | 'failed';
  finishedOn?: number;
}

export const jobs = new Map<string, FakeJob>();

export const addJob = vi.fn(
  async (
    _queue: string,
    name: string,
    data: Record<string, string>,
    options: { jobId: string },
  ): Promise<string> => {
    const id = options.jobId.replaceAll(':', '-');
    if (!jobs.has(id)) jobs.set(id, { name, data, state: 'waiting' });
    return id;
  },
);

async function getJob(id: string) {
  const job = jobs.get(id);
  return (
    job && {
      finishedOn: job.finishedOn,
      getState: async () => job.state,
      remove: async () => void jobs.delete(id),
    }
  );
}

export const fakeQueue = { addJob, getQueue: () => ({ getJob }) };

/** Run one waiting job through `process`, recording how it ended. */
export async function runJob(
  id: string,
  process: (job: { id: string } & FakeJob) => Promise<void>,
): Promise<void> {
  const job = jobs.get(id);
  if (job?.state !== 'waiting') throw new Error(`Expected a waiting job ${id}.`);
  try {
    await process({ id, ...job });
    job.state = 'completed';
  } catch {
    job.state = 'failed';
  }
  job.finishedOn = Date.now();
}
