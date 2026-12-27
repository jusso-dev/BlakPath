/**
 * Stop waiting for `work` after `ms`.
 *
 * The Redis client is shared with BullMQ, which needs it to retry forever. So a
 * command issued while Redis is down neither fails nor returns, and whatever
 * awaits it hangs. Wrap those waits so the caller's own error handling runs.
 * The work itself is not cancelled and may still finish later.
 */
export async function withinDeadline<T>(work: Promise<T>, ms: number): Promise<T> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  const deadline = new Promise<never>((_, reject) => {
    timer = setTimeout(() => reject(new Error(`No answer within ${ms} ms`)), ms);
  });
  try {
    return await Promise.race([work, deadline]);
  } finally {
    clearTimeout(timer);
  }
}

/** A request is waiting on a limit check, so give a brief reconnect a chance only. */
export const REDIS_LIMIT_WAIT_MS = 2_000;

/** Queueing a job. */
export const QUEUE_WAIT_MS = 5_000;
