import { and, asc, eq, gt, isNull, lt } from 'drizzle-orm';
import { applications, correspondenceItems, correspondenceMessages } from '@/db/schema';
import { scopeFor } from '@/db/tenant-db';
import { queueSavedMessage } from '@/lib/email/queue';
import { logger } from '@/lib/observability/logger';

/**
 * Queue letters that were sent but never reached the email queue (worker side,
 * per tenant).
 *
 * Sending saves the letter and its email in Postgres, then queues the email in
 * Redis. A crash or a Redis outage in between leaves the email waiting here.
 * Nothing goes out while communications on the case are paused, or once the
 * link in the email has expired.
 */

/** Long enough that a request still queueing its own email is left alone. */
export const LETTER_STALE_MS = 5 * 60 * 1000;

const SWEEP_BATCH = 200;

export async function sweepWaitingLetters(input: {
  organisationId: string;
  correlationId: string;
  now?: Date;
}): Promise<{ queued: number }> {
  const { organisationId, correlationId } = input;
  const now = input.now ?? new Date();
  const waiting = await scopeFor(organisationId)
    .db.select({ id: correspondenceMessages.id })
    .from(correspondenceMessages)
    .innerJoin(
      correspondenceItems,
      and(
        eq(correspondenceItems.messageId, correspondenceMessages.id),
        eq(correspondenceItems.organisationId, organisationId),
      ),
    )
    .innerJoin(
      applications,
      and(
        eq(applications.id, correspondenceItems.applicationId),
        eq(applications.organisationId, organisationId),
      ),
    )
    .where(
      and(
        eq(correspondenceMessages.organisationId, organisationId),
        eq(correspondenceMessages.awaitingQueue, true),
        lt(correspondenceMessages.createdAt, new Date(now.getTime() - LETTER_STALE_MS)),
        gt(correspondenceItems.portalExpiresAt, now),
        isNull(applications.communicationsPausedAt),
        isNull(applications.deletedAt),
      ),
    )
    .orderBy(asc(correspondenceMessages.createdAt))
    .limit(SWEEP_BATCH);

  let queued = 0;
  for (const { id } of waiting) {
    // The queue is unavailable. The next sweep tries again.
    if (!(await queueSavedMessage({ organisationId, correlationId, messageId: id })))
      break;
    queued += 1;
  }
  if (queued > 0) {
    logger.warn({ organisationId, correlationId, queued }, 'queued letters left waiting');
  }
  return { queued };
}
