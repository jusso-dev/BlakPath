import { and, asc, eq, gt, isNull, lt } from 'drizzle-orm';
import type { Logger } from 'pino';
import { applications, correspondenceItems, correspondenceMessages } from '@/db/schema';
import { scopeFor } from '@/db/tenant-db';
import { sendEmail } from '@/lib/email/mailer';
import { openCorrespondence } from '@/lib/encryption/tenant-fields';
import { logger } from '@/lib/observability/logger';
import { addJob, getQueue, QueueName } from '@/lib/queues';

/**
 * Emailing a case letter.
 *
 * Sending a letter saves its sealed email in the same transaction, marked
 * `awaitingDelivery`. That mark is the record of whether the applicant has been
 * emailed: only a completed delivery clears it. The queue job is just a nudge,
 * so losing one (a crash, a Redis or email outage) delays a letter and never
 * loses it. The sweep nudges again.
 *
 * Pause and link expiry are checked at the moment of delivery, whenever the job
 * was queued. A letter on a paused case waits until the case resumes.
 */

/** Long enough that a letter being delivered normally is left alone. */
export const LETTER_STALE_MS = 5 * 60 * 1000;

/** A letter that failed every attempt is tried again after this, until its link expires. */
export const LETTER_RETRY_MS = 60 * 60 * 1000;

/** The queue client waits indefinitely while Redis is down, so stop waiting here. */
export const QUEUE_WAIT_MS = 5_000;

const SWEEP_BATCH = 200;

interface LetterRef {
  organisationId: string;
  correlationId: string;
  messageId: string;
}

async function withinDeadline<T>(work: Promise<T>): Promise<T> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  const deadline = new Promise<never>((_, reject) => {
    timer = setTimeout(
      () => reject(new Error('The email queue did not answer in time')),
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
 * `letterMessageId`, not `messageId`: a worker from before this file would send
 * a `messageId` job without recording the delivery, and the sweep would then
 * send a second copy. It drops this one, and the sweep queues it again.
 */
async function addLetterJob(letter: LetterRef): Promise<void> {
  await addJob(
    QueueName.Email,
    'letter',
    {
      organisationId: letter.organisationId,
      correlationId: letter.correlationId,
      letterMessageId: letter.messageId,
    },
    { jobId: letter.messageId },
  );
}

/** Queue a letter that was just saved. Never throws: the sweep covers a failure. */
export async function queueLetter(letter: LetterRef): Promise<void> {
  try {
    await withinDeadline(addLetterJob(letter));
  } catch (err) {
    logger.warn(
      { err, organisationId: letter.organisationId, messageId: letter.messageId },
      'letter not queued; left for the sweep',
    );
  }
}

/**
 * Queue a waiting letter again. A finished job keeps its id, and adding the same
 * id does nothing, so it is removed first. A job that will still run is left.
 */
async function requeueLetter(letter: LetterRef, now: Date): Promise<boolean> {
  const job = await getQueue(QueueName.Email).getJob(letter.messageId);
  if (job) {
    const state = await job.getState();
    if (state === 'failed') {
      if (now.getTime() - (job.finishedOn ?? 0) < LETTER_RETRY_MS) return false;
    } else if (state !== 'completed' && state !== 'unknown') {
      return false;
    }
    await job.remove();
  }
  await addLetterJob(letter);
  return true;
}

function letterRows(organisationId: string) {
  return scopeFor(organisationId)
    .db.select({
      id: correspondenceMessages.id,
      awaitingDelivery: correspondenceMessages.awaitingDelivery,
      linkExpiresAt: correspondenceItems.portalExpiresAt,
      pausedAt: applications.communicationsPausedAt,
      caseDeletedAt: applications.deletedAt,
    })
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
    .$dynamic();
}

/** Worker side. Send one letter, if it is still waiting and may still go. */
export async function deliverLetter(input: {
  organisationId: string;
  messageId: string;
  logger: Logger;
}): Promise<void> {
  const { organisationId, messageId } = input;
  const thisMessage = and(
    eq(correspondenceMessages.organisationId, organisationId),
    eq(correspondenceMessages.id, messageId),
  );
  const [letter] = await letterRows(organisationId).where(thisMessage).limit(1);
  const held = !letter
    ? 'not found'
    : !letter.awaitingDelivery
      ? 'already delivered'
      : letter.caseDeletedAt
        ? 'case disposed'
        : letter.pausedAt
          ? 'communications paused'
          : !letter.linkExpiresAt || letter.linkExpiresAt.getTime() <= Date.now()
            ? 'link expired'
            : null;
  if (held) {
    input.logger.info({ organisationId, messageId, held }, 'letter not emailed');
    return;
  }

  const message = await openCorrespondence(organisationId, messageId);
  if (!message) throw new Error('Letter email could not be opened');
  await sendEmail({
    to: message.to,
    subject: message.subject,
    text: message.text,
    ...(message.html ? { html: message.html } : {}),
  });
  await scopeFor(organisationId)
    .db.update(correspondenceMessages)
    .set({ awaitingDelivery: false })
    .where(thisMessage);
}

/** Worker side, per tenant. Queue letters that are still waiting. */
export async function sweepWaitingLetters(input: {
  organisationId: string;
  correlationId: string;
  now?: Date;
}): Promise<{ queued: number }> {
  const { organisationId, correlationId } = input;
  const now = input.now ?? new Date();
  const waiting = await letterRows(organisationId)
    .where(
      and(
        eq(correspondenceMessages.organisationId, organisationId),
        eq(correspondenceMessages.awaitingDelivery, true),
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
    const letter = { organisationId, correlationId, messageId: id };
    if (await withinDeadline(requeueLetter(letter, now))) queued += 1;
  }
  if (queued > 0) {
    logger.warn({ organisationId, correlationId, queued }, 'queued letters left waiting');
  }
  return { queued };
}
