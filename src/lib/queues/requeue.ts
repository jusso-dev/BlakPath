import { getQueue, type QueueName } from '@/lib/queues';

/**
 * Helpers for work whose record of being done is in Postgres and whose job in
 * Redis is only a nudge: case letters and invitation emails.
 */

/** The queue client waits indefinitely while Redis is down, so stop waiting here. */
export const QUEUE_WAIT_MS = 5_000;

/** Work that failed every attempt is tried again after this. */
export const FAILED_RETRY_MS = 60 * 60 * 1000;

export async function withinDeadline<T>(work: Promise<T>): Promise<T> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  const deadline = new Promise<never>((_, reject) => {
    timer = setTimeout(
      () => reject(new Error('The queue did not answer in time')),
      QUEUE_WAIT_MS,
    );
  });
  try {
    return await Promise.race([work, deadline]);
  } finally {
    clearTimeout(timer);
  }
}

/**
 * Make way for a job to be added again. A finished job keeps its id, and adding
 * the same id does nothing, so it is removed first. Returns false when the job
 * will still run, or failed too recently to try again.
 */
export async function clearFinishedJob(
  name: QueueName,
  jobId: string,
  now: Date,
): Promise<boolean> {
  const job = await getQueue(name).getJob(jobId);
  if (!job) return true;
  const state = await job.getState();
  if (state === 'failed') {
    if (now.getTime() - (job.finishedOn ?? 0) < FAILED_RETRY_MS) return false;
  } else if (state !== 'completed' && state !== 'unknown') {
    return false;
  }
  await job.remove();
  return true;
}
