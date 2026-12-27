import { randomUUID } from 'node:crypto';
import { eq } from 'drizzle-orm';
import { afterAll, beforeAll, describe, expect, it } from 'vitest';

/**
 * Database proof for issue #86: deleting an account never erases a vote, a
 * conflict declaration or a consent record. Skipped unless RUN_INTEGRATION=true
 * and a migrated Postgres is available at DATABASE_URL.
 */
const integration =
  process.env.RUN_INTEGRATION === 'true' ? describe.sequential : describe.skip;

const FOREIGN_KEY_VIOLATIONS = new Set(['23001', '23503']);

async function loadRuntime() {
  const [client, schema] = await Promise.all([
    import('@/db/client'),
    import('@/db/schema'),
  ]);
  return { ...client, schema };
}

type Runtime = Awaited<ReturnType<typeof loadRuntime>>;

function isForeignKeyViolation(error: unknown): boolean {
  let current: unknown = error;
  for (let depth = 0; depth < 5 && current && typeof current === 'object'; depth += 1) {
    const row = current as { code?: unknown; cause?: unknown };
    if (typeof row.code === 'string' && FOREIGN_KEY_VIOLATIONS.has(row.code)) return true;
    current = row.cause;
  }
  return false;
}

integration('governance records survive account deletion', () => {
  let runtime: Runtime;
  const organisationId = randomUUID();
  const applicationId = randomUUID();
  const decisionId = randomUUID();
  const suffix = randomUUID().slice(0, 8);
  const people = {
    voter: randomUUID(),
    declarer: randomUUID(),
    consenting: randomUUID(),
    unreferenced: randomUUID(),
  };

  beforeAll(async () => {
    runtime = await loadRuntime();
    const { db, schema } = runtime;
    await db.insert(schema.users).values(
      Object.entries(people).map(([role, id]) => ({
        id,
        name: `Retention Test ${role}`,
        email: `retention-${role}-${suffix}@example.test`,
        emailVerified: true,
      })),
    );
    await db.insert(schema.organisations).values({
      id: organisationId,
      legalName: 'Governance Retention Organisation',
      slug: `governance-retention-${suffix}`,
      status: 'active',
    });
    await db.insert(schema.applications).values({
      id: applicationId,
      organisationId,
      reference: `APP-${suffix}`,
      applicantName: 'Fixture applicant',
    });
    await db.insert(schema.decisions).values({
      id: decisionId,
      organisationId,
      applicationId,
      proposedOutcome: 'confirmed',
    });
    await db.insert(schema.decisionVotes).values({
      organisationId,
      decisionId,
      voterUserId: people.voter,
      choice: 'for',
    });
    await db.insert(schema.conflictDeclarations).values({
      organisationId,
      applicationId,
      declaredByUserId: people.declarer,
    });
    await db.insert(schema.consentRecords).values({
      organisationId,
      subjectUserId: people.consenting,
      purpose: 'evidence-handling',
    });
  });

  afterAll(async () => {
    if (runtime) {
      const { db, schema } = runtime;
      await db
        .delete(schema.organisations)
        .where(eq(schema.organisations.id, organisationId));
      for (const id of Object.values(people)) {
        await db.delete(schema.users).where(eq(schema.users.id, id));
      }
      await runtime.sqlClient.end({ timeout: 5 });
    }
  });

  async function deleteUser(id: string): Promise<unknown> {
    try {
      await runtime.db
        .delete(runtime.schema.users)
        .where(eq(runtime.schema.users.id, id));
      return null;
    } catch (error) {
      return error;
    }
  }

  it.each(['voter', 'declarer', 'consenting'] as const)(
    'refuses to delete the %s account while its record exists',
    async (role) => {
      expect(isForeignKeyViolation(await deleteUser(people[role]))).toBe(true);
    },
  );

  it('keeps the vote, declaration and consent record', async () => {
    const { db, schema } = runtime;
    const [votes, declarations, consents] = await Promise.all([
      db
        .select({ userId: schema.decisionVotes.voterUserId })
        .from(schema.decisionVotes)
        .where(eq(schema.decisionVotes.organisationId, organisationId)),
      db
        .select({ userId: schema.conflictDeclarations.declaredByUserId })
        .from(schema.conflictDeclarations)
        .where(eq(schema.conflictDeclarations.organisationId, organisationId)),
      db
        .select({ userId: schema.consentRecords.subjectUserId })
        .from(schema.consentRecords)
        .where(eq(schema.consentRecords.organisationId, organisationId)),
    ]);
    expect(votes).toEqual([{ userId: people.voter }]);
    expect(declarations).toEqual([{ userId: people.declarer }]);
    expect(consents).toEqual([{ userId: people.consenting }]);
  });

  it('still deletes an account with no governance records', async () => {
    expect(await deleteUser(people.unreferenced)).toBeNull();
  });
});
