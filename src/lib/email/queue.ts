import { and, eq } from 'drizzle-orm';
import { correspondenceMessages } from '@/db/schema';
import { scopeFor } from '@/db/tenant-db';
import { insertSealedCorrespondence } from '@/lib/encryption/tenant-fields';
import { logger } from '@/lib/observability/logger';
import { addJob, QueueName } from '@/lib/queues';

/**
 * Tenant invitation email enqueue.
 *
 * Tenant-facing emails (form invitations, notification copies) are delivered
 * out-of-band by the worker's Email processor, so a slow or unavailable relay
 * never blocks a request. Verification mail stays on the request. Password
 * reset mail uses the platform `auth-email` queue (no organisation on the
 * request), not this helper.
 *
 * Every payload carries `organisationId` + `correlationId` so the job satisfies
 * the tenant invariant enforced by `addJob`. Invitation jobs carry the opaque
 * invitation id only — never a recipient address, subject, body or bearer
 * token. Other tenant mail is sealed under the tenant key and Redis receives
 * only `organisationId`, `correlationId` and `messageId`.
 */
export const INVITATION_EMAIL_JOB = {
  form: 'form-invitation',
  membership: 'membership-invitation',
} as const;

export type InvitationEmailKind = keyof typeof INVITATION_EMAIL_JOB;

export interface QueueInvitationEmailInput {
  organisationId: string;
  correlationId: string;
  invitationId: string;
  kind: InvitationEmailKind;
  /** Stable per send. Omit when the invitation id itself is the send. */
  generation?: string;
}

export function invitationEmailJobId(input: QueueInvitationEmailInput): string {
  const jobName = INVITATION_EMAIL_JOB[input.kind];
  return input.generation
    ? `${jobName}:${input.invitationId}:${input.generation}`
    : `${jobName}:${input.invitationId}`;
}

export async function queueInvitationEmail(
  input: QueueInvitationEmailInput,
): Promise<void> {
  if (!input.invitationId) {
    throw new Error('Invitation email job is missing invitationId');
  }
  await addJob(
    QueueName.Email,
    INVITATION_EMAIL_JOB[input.kind],
    {
      organisationId: input.organisationId,
      correlationId: input.correlationId,
      invitationId: input.invitationId,
    },
    { jobId: invitationEmailJobId(input) },
  );
}

export interface QueueTenantEmailInput {
  organisationId: string;
  correlationId: string;
  to: string;
  subject: string;
  text: string;
  html?: string;
  /** Stable BullMQ id when the caller needs idempotent delivery. */
  jobId?: string;
}

/** Seals the message, enqueues delivery, and returns the sealed message id. */
export async function queueTenantEmail(input: QueueTenantEmailInput): Promise<string> {
  const messageId = await insertSealedCorrespondence({
    organisationId: input.organisationId,
    recipient: input.to,
    subject: input.subject,
    textBody: input.text,
    htmlBody: input.html ?? null,
  });
  await addJob(
    QueueName.Email,
    'send',
    {
      organisationId: input.organisationId,
      correlationId: input.correlationId,
      messageId,
    },
    input.jobId ? { jobId: input.jobId } : {},
  );
  return messageId;
}

/** The queue client waits indefinitely while Redis is down, so stop waiting here. */
const QUEUE_WAIT_MS = 5_000;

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

/** The message is the queue's responsibility now, so the sweep leaves it alone. */
export async function markMessageQueued(
  organisationId: string,
  messageId: string,
): Promise<void> {
  await scopeFor(organisationId)
    .db.update(correspondenceMessages)
    .set({ awaitingQueue: false })
    .where(
      and(
        eq(correspondenceMessages.organisationId, organisationId),
        eq(correspondenceMessages.id, messageId),
        eq(correspondenceMessages.awaitingQueue, true),
      ),
    );
}

/**
 * Queue a message that was saved with `awaitingQueue`. Never throws: the message
 * is already stored, so a failure leaves it for the sweep. The message id is the
 * job id, so a late or repeated attempt does not send a second copy.
 */
export async function queueSavedMessage(input: {
  organisationId: string;
  correlationId: string;
  messageId: string;
}): Promise<boolean> {
  try {
    await withinDeadline(
      addJob(QueueName.Email, 'send', { ...input }, { jobId: input.messageId }),
    );
    await markMessageQueued(input.organisationId, input.messageId);
    return true;
  } catch (err) {
    logger.warn(
      { err, organisationId: input.organisationId, messageId: input.messageId },
      'email not queued; left for the sweep',
    );
    return false;
  }
}
