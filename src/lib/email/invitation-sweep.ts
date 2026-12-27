import { and, asc, eq, gt, isNotNull, isNull, lt, ne, or } from 'drizzle-orm';
import { applications, formInvitations, forms, membershipInvitations } from '@/db/schema';
import { scopeFor } from '@/db/tenant-db';
import {
  invitationEmailJobId,
  queueInvitationEmail,
  type QueueInvitationEmailInput,
} from '@/lib/email/queue';
import { logger } from '@/lib/observability/logger';
import { QueueName } from '@/lib/queues';
import { clearFinishedJob, withinDeadline } from '@/lib/queues/requeue';

/**
 * Queue invitations whose email never went out (worker side, per tenant).
 *
 * An invitation is saved with its link sealed on the row, and the seal is
 * cleared only once the email is sent. So a pending invitation that still has
 * its seal has not been emailed: Redis or the email provider was unavailable,
 * or the process stopped in between.
 */

/** Long enough that an invitation being sent normally is left alone. */
const STALE_MS = 5 * 60 * 1000;

const SWEEP_BATCH = 200;

export async function sweepWaitingInvitations(input: {
  organisationId: string;
  correlationId: string;
  now?: Date;
}): Promise<{ queued: number }> {
  const { organisationId, correlationId } = input;
  const now = input.now ?? new Date();
  const staleBefore = new Date(now.getTime() - STALE_MS);
  const { db } = scopeFor(organisationId);

  const staff = await db
    .select({
      id: membershipInvitations.id,
      lastSentAt: membershipInvitations.lastSentAt,
    })
    .from(membershipInvitations)
    .where(
      and(
        eq(membershipInvitations.organisationId, organisationId),
        eq(membershipInvitations.status, 'pending'),
        isNotNull(membershipInvitations.tokenSeal),
        lt(membershipInvitations.lastSentAt, staleBefore),
        gt(membershipInvitations.expiresAt, now),
      ),
    )
    .orderBy(asc(membershipInvitations.lastSentAt))
    .limit(SWEEP_BATCH);

  // `pending` only: someone who has opened the form already has the link.
  const recipients = await db
    .select({ id: formInvitations.id })
    .from(formInvitations)
    .innerJoin(
      forms,
      and(eq(forms.id, formInvitations.formId), eq(forms.organisationId, organisationId)),
    )
    .leftJoin(
      applications,
      and(
        eq(applications.id, forms.applicationId),
        eq(applications.organisationId, organisationId),
      ),
    )
    .where(
      and(
        eq(formInvitations.organisationId, organisationId),
        eq(formInvitations.status, 'pending'),
        isNotNull(formInvitations.tokenSeal),
        isNotNull(formInvitations.recipientEmail),
        lt(formInvitations.createdAt, staleBefore),
        or(isNull(formInvitations.expiresAt), gt(formInvitations.expiresAt, now)),
        ne(forms.status, 'closed'),
        isNull(forms.deletedAt),
        isNull(applications.communicationsPausedAt),
        isNull(applications.deletedAt),
      ),
    )
    .orderBy(asc(formInvitations.createdAt))
    .limit(SWEEP_BATCH);

  const waiting: QueueInvitationEmailInput[] = [
    ...staff.map(({ id, lastSentAt }) => ({
      organisationId,
      correlationId,
      invitationId: id,
      kind: 'membership' as const,
      generation: String(lastSentAt.getTime()),
    })),
    ...recipients.map(({ id }) => ({
      organisationId,
      correlationId,
      invitationId: id,
      kind: 'form' as const,
    })),
  ];

  let queued = 0;
  for (const invitation of waiting) {
    // The queue stores ids with `-` in place of `:` (see `addJob`).
    const jobId = invitationEmailJobId(invitation).replaceAll(':', '-');
    if (await withinDeadline(clearFinishedJob(QueueName.Email, jobId, now))) {
      await queueInvitationEmail(invitation);
      queued += 1;
    }
  }
  if (queued > 0) {
    logger.warn(
      { organisationId, correlationId, queued },
      'queued invitations left waiting',
    );
  }
  return { queued };
}
