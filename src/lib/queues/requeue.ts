import { QUEUE_WAIT_MS, withinDeadline } from '@/lib/deadline';
import { getQueue, type QueueName } from '@/lib/queues';

/**
 * Helpers for work whose record of being done is in Postgres and whose job in
 * Redis is only a nudge: case letters and invitation emails.
 */

/** Work that failed every attempt is tried again after this. */
export const FAILED_RETRY_MS = 60 * 60 * 1000;

/**
 * Make way for a job to be added again. A finished job keeps its id, and adding
 * the same id does nothing, so it is removed first. Returns false when the job
 * will still run, or failed too recently to try again. Rejects if Redis does not
 * answer in time.
 */
export function clearFinishedJob(
  name: QueueName,
  jobId: string,
  now: Date,
): Promise<boolean> {
  return withinDeadline(clearIfFinished(name, jobId, now), QUEUE_WAIT_MS);
}

async function clearIfFinished(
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
