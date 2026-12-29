import { and, asc, eq, inArray, lt, notExists } from 'drizzle-orm';
import { db } from '@/db/client';
import { correspondenceItems, correspondenceMessages, organisations } from '@/db/schema';
import { scopeFor } from '@/db/tenant-db';

/**
 * Saved copies of calendar emails that were sent before the worker began deleting
 * them. Each holds a guest's address, sealed. Nothing reads one again.
 *
 * A case letter's copy belongs to the case and follows its retention, so any copy
 * a letter refers to, or that is still waiting to go, is left alone.
 */

/**
 * A failed email job can be run again for seven days, and needs its copy. Anything
 * older than this can no longer be sent.
 */
export const LEFTOVER_AFTER_DAYS = 8;

const BATCH = 500;

export interface LeftoverReport {
  organisationId: string;
  /** Copies found, before any were deleted. */
  found: number;
  deleted: number;
}

function leftovers(organisationId: string, before: Date) {
  const scope = scopeFor(organisationId);
  return and(
    eq(correspondenceMessages.organisationId, organisationId),
    eq(correspondenceMessages.awaitingDelivery, false),
    lt(correspondenceMessages.createdAt, before),
    notExists(
      scope.db
        .select({ id: correspondenceItems.id })
        .from(correspondenceItems)
        .where(eq(correspondenceItems.messageId, correspondenceMessages.id)),
    ),
  );
}

/** Count leftover copies, and delete them only when `remove` is true. */
export async function clearLeftoverCopies(input: {
  remove: boolean;
  organisationId?: string;
  now?: Date;
}): Promise<LeftoverReport[]> {
  const now = input.now ?? new Date();
  const before = new Date(now.getTime() - LEFTOVER_AFTER_DAYS * 86_400_000);
  const targets = await db
    .select({ id: organisations.id })
    .from(organisations)
    .where(input.organisationId ? eq(organisations.id, input.organisationId) : undefined)
    .orderBy(asc(organisations.id));
  if (input.organisationId && targets.length === 0) {
    throw new Error('No organisation has that id.');
  }

  const reports: LeftoverReport[] = [];
  for (const { id: organisationId } of targets) {
    const { db: tenant } = scopeFor(organisationId);
    const found = await tenant.$count(
      correspondenceMessages,
      leftovers(organisationId, before),
    );
    let deleted = 0;
    while (input.remove) {
      const removed = await tenant
        .delete(correspondenceMessages)
        .where(
          and(
            eq(correspondenceMessages.organisationId, organisationId),
            inArray(
              correspondenceMessages.id,
              tenant
                .select({ id: correspondenceMessages.id })
                .from(correspondenceMessages)
                .where(leftovers(organisationId, before))
                .limit(BATCH),
            ),
          ),
        )
        .returning({ id: correspondenceMessages.id });
      deleted += removed.length;
      if (removed.length < BATCH) break;
    }
    if (found > 0 || deleted > 0) reports.push({ organisationId, found, deleted });
  }
  return reports;
}
