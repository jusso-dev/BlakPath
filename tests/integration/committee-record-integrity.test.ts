import { randomUUID } from 'node:crypto';
import { and, eq } from 'drizzle-orm';
import { beforeAll, beforeEach, describe, expect, it } from 'vitest';
import type { TenantContext } from '@/lib/tenancy/context';

/**
 * Votes and review comments stop when the record is finalised, even when both
 * happen at the same moment. Skipped unless RUN_INTEGRATION=true.
 */
const integration = process.env.RUN_INTEGRATION === 'true' ? describe : describe.skip;

const CHANGED = { code: 'CONCURRENCY_CONFLICT', status: 409 };

async function loadRuntime() {
  const client = await import('@/db/client');
  const schema = await import('@/db/schema');
  const tenancy = await import('@/lib/tenancy/context');
  const keys = await import('@/domains/organisation-keys');
  const applications = await import('@/domains/applications');
  const decisions = await import('@/domains/decisions');
  const reviews = await import('@/domains/reviews');
  return { ...client, schema, tenancy, keys, applications, decisions, reviews };
}

type Runtime = Awaited<ReturnType<typeof loadRuntime>>;

integration('committee record integrity', () => {
  let runtime: Runtime;
  let context: TenantContext;
  let decisionId: string;
  let reviewId: string;

  const asStaff = <T>(work: () => Promise<T>): Promise<T> =>
    runtime.tenancy.runWithTenantContext(context, work);

  beforeAll(async () => {
    runtime = await loadRuntime();
  });

  beforeEach(async () => {
    const { db, schema } = runtime;
    const organisationId = randomUUID();
    const userId = randomUUID();
    const membershipId = randomUUID();
    await db.insert(schema.users).values({
      id: userId,
      name: 'Committee Record Staff',
      email: `committee-record-${userId.slice(0, 8)}@example.test`,
      emailVerified: true,
    });
    await db.insert(schema.organisations).values({
      id: organisationId,
      legalName: 'Committee Record Organisation',
      slug: `committee-record-${organisationId.slice(0, 8)}`,
      status: 'active',
    });
    await runtime.keys.ensureOrganisationKey(organisationId);
    await db
      .insert(schema.memberships)
      .values({ id: membershipId, organisationId, userId, status: 'active' });
    context = {
      organisationId,
      userId,
      membershipId,
      permissions: new Set([
        'application:create',
        'application:read-any',
        'review:create',
        'review:finalise',
        'decision:propose',
        'decision:vote',
        'decision:finalise',
      ]),
      roles: ['integration-tester'],
      sessionId: randomUUID(),
      correlationId: randomUUID(),
      requestId: randomUUID(),
    } as TenantContext;

    const application = await asStaff(() =>
      runtime.applications.createApplication({
        applicantName: 'Name supplied for committee testing',
        priority: 'normal',
      }),
    );
    await db
      .update(schema.applications)
      .set({ status: 'in_committee' })
      .where(eq(schema.applications.id, application.id));
    const review = await asStaff(() =>
      runtime.reviews.createReview(application.id, { content: 'Observations.' }),
    );
    reviewId = review.id;
    const decision = await asStaff(() =>
      runtime.decisions.proposeDecision(application.id, { outcome: 'confirmed' }),
    );
    decisionId = decision.id;
  });

  /** Start `work` while the finalising transaction is still uncommitted. */
  async function whileFinalising(
    finalise: (tx: Pick<Runtime['db'], 'update'>) => Promise<unknown>,
    work: () => Promise<unknown>,
  ): Promise<PromiseSettledResult<unknown>> {
    let attempt: Promise<PromiseSettledResult<unknown>[]> | undefined;
    await runtime.db.transaction(async (tx) => {
      await finalise(tx);
      attempt = Promise.allSettled([asStaff(work)]);
      // Correct code waits for this commit, so do not wait for it here.
      await Promise.race([attempt, new Promise((resolve) => setTimeout(resolve, 750))]);
    });
    const [result] = (await attempt) ?? [];
    if (!result) throw new Error('Expected an attempt.');
    return result;
  }

  const finaliseDecisionRow = (tx: Pick<Runtime['db'], 'update'>) =>
    tx
      .update(runtime.schema.decisions)
      .set({ status: 'finalised', finalOutcome: 'confirmed', finalisedAt: new Date() })
      .where(eq(runtime.schema.decisions.id, decisionId));

  const votes = async () =>
    (
      await runtime.db
        .select({ choice: runtime.schema.decisionVotes.choice })
        .from(runtime.schema.decisionVotes)
        .where(eq(runtime.schema.decisionVotes.decisionId, decisionId))
    ).map((row) => row.choice);

  async function audited(action: string): Promise<number> {
    const { auditEvents } = runtime.schema;
    const rows = await runtime.db
      .select({ id: auditEvents.id })
      .from(auditEvents)
      .where(
        and(
          eq(auditEvents.organisationId, context.organisationId),
          eq(auditEvents.action, action),
        ),
      );
    return rows.length;
  }

  it('casts, changes and withdraws a vote while the decision is open', async () => {
    await asStaff(() => runtime.decisions.castVote(decisionId, { choice: 'for' }));
    const changed = await asStaff(() =>
      runtime.decisions.castVote(decisionId, {
        choice: 'against',
        note: 'Reconsidered.',
      }),
    );
    expect(changed).toMatchObject({ choice: 'against', note: 'Reconsidered.' });
    expect(await votes()).toEqual(['against']);
    await asStaff(() => runtime.decisions.withdrawVote(decisionId));
    expect(await votes()).toEqual([]);
    expect([
      await audited('vote.cast'),
      await audited('vote.changed'),
      await audited('vote.withdrawn'),
    ]).toEqual([1, 1, 1]);
  });

  it('does not record a withdrawal when there was no vote', async () => {
    await asStaff(() => runtime.decisions.withdrawVote(decisionId));
    expect(await audited('vote.withdrawn')).toBe(0);
  });

  it('keeps one vote when the same person submits twice at once', async () => {
    const results = await Promise.allSettled(
      Array.from({ length: 4 }, () =>
        asStaff(() => runtime.decisions.castVote(decisionId, { choice: 'for' })),
      ),
    );
    expect(results.map((result) => result.status)).toEqual(Array(4).fill('fulfilled'));
    expect(await votes()).toEqual(['for']);
    expect(await audited('vote.cast')).toBe(1);
  });

  it('refuses a new vote once the decision is finalised', async () => {
    const result = await whileFinalising(finaliseDecisionRow, () =>
      runtime.decisions.castVote(decisionId, { choice: 'for' }),
    );
    expect(result).toMatchObject({ status: 'rejected', reason: CHANGED });
    expect(await votes()).toEqual([]);
  });

  it('refuses to change a vote once the decision is finalised', async () => {
    await asStaff(() => runtime.decisions.castVote(decisionId, { choice: 'for' }));
    const result = await whileFinalising(finaliseDecisionRow, () =>
      runtime.decisions.castVote(decisionId, { choice: 'against' }),
    );
    expect(result).toMatchObject({ status: 'rejected', reason: CHANGED });
    expect(await votes()).toEqual(['for']);
  });

  it('refuses to withdraw a vote once the decision is finalised', async () => {
    await asStaff(() => runtime.decisions.castVote(decisionId, { choice: 'for' }));
    const result = await whileFinalising(finaliseDecisionRow, () =>
      runtime.decisions.withdrawVote(decisionId),
    );
    expect(result).toMatchObject({ status: 'rejected', reason: CHANGED });
    expect(await votes()).toEqual(['for']);
  });

  it('refuses a comment once the review is finalised', async () => {
    const { reviews, reviewComments } = runtime.schema;
    const result = await whileFinalising(
      (tx) =>
        tx
          .update(reviews)
          .set({ status: 'finalised', finalisedAt: new Date() })
          .where(eq(reviews.id, reviewId)),
      () => runtime.reviews.addReviewComment(reviewId, { body: 'Too late.' }),
    );
    expect(result).toMatchObject({ status: 'rejected', reason: CHANGED });
    const comments = await runtime.db
      .select({ id: reviewComments.id })
      .from(reviewComments)
      .where(eq(reviewComments.reviewId, reviewId));
    expect(comments).toEqual([]);
  });

  it('does not count a vote from someone with a conflict, and settles it at the end', async () => {
    const { conflictDeclarations } = runtime.schema;
    const meetings = await import('@/domains/meetings');
    const loaded = () =>
      asStaff(() => runtime.decisions.getDecisionWithVotes(decisionId));
    const counted = async () => {
      const { tally, votes: cast } = await loaded();
      expect(cast).toHaveLength(1);
      return [tally.for, tally.notCounted];
    };
    const { decision } = await loaded();
    context = {
      ...context,
      permissions: new Set([
        ...context.permissions,
        'conflict:declare' as const,
        'meeting:agenda-manage' as const,
      ]),
    };
    await asStaff(() => runtime.decisions.castVote(decisionId, { choice: 'for' }));
    expect(await counted()).toEqual([1, 0]);

    const declare = () =>
      asStaff(() => meetings.declareConflict({ applicationId: decision.applicationId }));
    /** Moves a declaration, so the test does not rest on two clocks agreeing. */
    const declaredAt = (id: string, fromNowMs: number) =>
      runtime.db
        .update(conflictDeclarations)
        .set({ createdAt: new Date(Date.now() + fromNowMs) })
        .where(eq(conflictDeclarations.id, id));
    const otherUserId = randomUUID();
    const otherMembershipId = randomUUID();
    await runtime.db.insert(runtime.schema.users).values({
      id: otherUserId,
      name: 'Committee Record Clearer',
      email: `committee-clearer-${otherUserId.slice(0, 8)}@example.test`,
      emailVerified: true,
    });
    await runtime.db.insert(runtime.schema.memberships).values({
      id: otherMembershipId,
      organisationId: context.organisationId,
      userId: otherUserId,
      status: 'active',
    });
    const otherChair: TenantContext = {
      ...context,
      userId: otherUserId,
      membershipId: otherMembershipId,
      permissions: new Set(['meeting:agenda-manage']),
      sessionId: randomUUID(),
      correlationId: randomUUID(),
      requestId: randomUUID(),
    };
    const asOtherChair = <T>(work: () => Promise<T>): Promise<T> =>
      runtime.tenancy.runWithTenantContext(otherChair, work);

    const conflict = await declare();
    expect(await counted()).toEqual([0, 1]);
    await asOtherChair(() => meetings.clearConflict(conflict.id));
    expect(await counted()).toEqual([1, 0]);

    // Declared again, and still in force when the outcome is recorded.
    const later = await declare();
    await declaredAt(later.id, -60_000);
    await runtime.db.transaction(finaliseDecisionRow);
    expect(await counted()).toEqual([0, 1]);
    await asOtherChair(() => meetings.clearConflict(later.id));
    expect(await counted()).toEqual([0, 1]);

    // One declared only after the outcome does not change the record.
    await declaredAt(later.id, 60_000);
    expect(await counted()).toEqual([1, 0]);
  });
});
