import { randomUUID } from 'node:crypto';
import { eq } from 'drizzle-orm';
import { afterAll, beforeAll, describe, expect, it } from 'vitest';
import type { TenantContext } from '@/lib/tenancy/context';

/**
 * Consent notes must open after an organisation replaces its key, whether they
 * were sealed when written or later by the backfill. Skipped unless
 * RUN_INTEGRATION=true.
 */
const integration =
  process.env.RUN_INTEGRATION === 'true' ? describe.sequential : describe.skip;

const NEXT_ARN =
  'arn:aws:kms:ap-southeast-2:333333333333:key/cccccccc-dddd-4eee-8fff-000000000002';

/**
 * One at a time: `organisation-keys` and `blind-index` import each other, and
 * the test loader can wait forever when both start together.
 */
async function loadRuntime() {
  const client = await import('@/db/client');
  const schema = await import('@/db/schema');
  const tenancy = await import('@/lib/tenancy/context');
  const keys = await import('@/domains/organisation-keys');
  const stores = await import('@/domains/organisation-keys/rewrap-stores');
  const backfill = await import('@/lib/encryption/backfill');
  const consent = await import('@/domains/consent');
  return { ...client, schema, tenancy, keys, ...stores, backfill, consent };
}

integration('consent notes across a key replacement', () => {
  let runtime: Awaited<ReturnType<typeof loadRuntime>>;
  const organisationId = randomUUID();
  const userId = randomUUID();

  beforeAll(async () => {
    runtime = await loadRuntime();
    const { db, schema, keys } = runtime;
    const suffix = organisationId.slice(0, 8);
    await db.insert(schema.users).values({
      id: userId,
      name: 'Consent Fixture',
      email: `consent-replacement-${suffix}@example.test`,
      emailVerified: true,
    });
    await db.insert(schema.organisations).values({
      id: organisationId,
      legalName: 'Consent Replacement Organisation',
      slug: `consent-replacement-${suffix}`,
      status: 'active',
    });
    await keys.ensureOrganisationKey(organisationId);
  });

  afterAll(async () => {
    if (runtime) {
      const { db, schema } = runtime;
      await db
        .delete(schema.organisations)
        .where(eq(schema.organisations.id, organisationId));
      await db.delete(schema.users).where(eq(schema.users.id, userId));
      await runtime.sqlClient.end({ timeout: 5 });
    }
  });

  it('opens notes sealed on write and notes sealed by the backfill', async () => {
    const { db, schema, tenancy, keys, backfill, consent } = runtime;
    const context: TenantContext = {
      organisationId,
      userId,
      membershipId: randomUUID(),
      permissions: new Set(['application:create', 'application:read-any']),
      roles: ['integration-tester'],
      sessionId: randomUUID(),
      correlationId: randomUUID(),
      requestId: randomUUID(),
    };

    await tenancy.runWithTenantContext(context, () =>
      consent.recordConsent({
        subjectUserId: userId,
        purpose: 'evidence-handling',
        notes: 'sealed when written',
      }),
    );
    await db.insert(schema.consentRecords).values({
      organisationId,
      subjectUserId: userId,
      purpose: 'evidence-handling',
      notes: 'sealed by the backfill',
    });
    await backfill.runBackfillUntilDone({ organisationId, correlationId: randomUUID() });

    const storedNotes = async () => {
      const rows = await db
        .select({ notes: schema.consentRecords.notes })
        .from(schema.consentRecords)
        .where(eq(schema.consentRecords.organisationId, organisationId));
      return rows.map((row) => row.notes ?? '');
    };
    for (const stored of await storedNotes()) expect(stored).toMatch(/^\{"v":2/);

    const before = await keys.getOrganisationKey(organisationId);
    if (!before) throw new Error('key missing');
    const replaced = await keys.rotateOrganisationKey(organisationId, NEXT_ARN);
    await keys.processOrganisationKeyRewrap({
      organisationId,
      rewrapId: replaced.rewrapId,
    });

    expect((await keys.getOrganisationKey(organisationId))?.previousKmsKeyArn).toBeNull();
    for (const stored of await storedNotes()) {
      expect(stored).toContain(NEXT_ARN);
      expect(stored).not.toContain(before.kmsKeyArn);
    }
    const opened = await tenancy.runWithTenantContext(context, () =>
      consent.listConsents(userId),
    );
    expect(opened.map((row) => row.notes).sort()).toEqual([
      'sealed by the backfill',
      'sealed when written',
    ]);
  });
});
