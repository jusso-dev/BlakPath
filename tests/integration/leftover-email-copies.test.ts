import { randomUUID } from 'node:crypto';
import { eq } from 'drizzle-orm';
import { afterAll, beforeAll, describe, expect, it } from 'vitest';

/** The clean-up command on real Postgres. Skipped unless RUN_INTEGRATION=true. */
const integration = process.env.RUN_INTEGRATION === 'true' ? describe : describe.skip;

integration('leftover copies of calendar emails', () => {
  const [mine, theirs] = [randomUUID(), randomUUID()];
  let close: (() => Promise<void>) | undefined;

  async function load() {
    const client = await import('@/db/client');
    close = () => client.sqlClient.end({ timeout: 5 });
    const { clearLeftoverCopies } = await import('@/lib/email/leftover-copies');
    return { db: client.db, schema: await import('@/db/schema'), clearLeftoverCopies };
  }
  let runtime: Awaited<ReturnType<typeof load>>;

  const now = new Date('2027-01-31T00:00:00.000Z');
  const copy = (organisationId: string, daysOld: number, awaitingDelivery = false) => ({
    id: randomUUID(),
    organisationId,
    recipient: 'sealed',
    subject: 'sealed',
    textBody: 'sealed',
    awaitingDelivery,
    createdAt: new Date(now.getTime() - daysOld * 86_400_000),
  });
  const left = async (organisationId: string) => {
    const { correspondenceMessages } = runtime.schema;
    const rows = await runtime.db
      .select({ id: correspondenceMessages.id })
      .from(correspondenceMessages)
      .where(eq(correspondenceMessages.organisationId, organisationId));
    return rows.map((row) => row.id).sort();
  };

  beforeAll(async () => {
    runtime = await load();
    await runtime.db.insert(runtime.schema.organisations).values(
      [mine, theirs].map((id) => ({
        id,
        legalName: 'Leftover Organisation',
        slug: `leftover-${id.slice(0, 8)}`,
        status: 'active' as const,
      })),
    );
  });
  afterAll(async () => close?.());

  it('counts first, and deletes only old copies nothing refers to', async () => {
    const { db, schema, clearLeftoverCopies } = runtime;
    const old = Array.from({ length: 620 }, () => copy(mine, 30));
    const recent = copy(mine, 7);
    const waiting = copy(mine, 30, true);
    const letter = copy(mine, 30);
    const other = copy(theirs, 30);
    await db
      .insert(schema.correspondenceMessages)
      .values([...old, recent, waiting, letter, other]);
    const applicationId = randomUUID();
    await db.insert(schema.applications).values({
      id: applicationId,
      organisationId: mine,
      reference: `LEFT-${mine.slice(0, 8)}`,
      applicantName: 'sealed',
    });
    await db.insert(schema.correspondenceItems).values({
      organisationId: mine,
      applicationId,
      kind: 'general',
      channel: 'email',
      subjectTemplate: 'sealed',
      bodyTemplate: 'sealed',
      messageId: letter.id,
    });
    const run = (remove: boolean) =>
      clearLeftoverCopies({ remove, organisationId: mine, now });

    expect(await run(false)).toEqual([{ organisationId: mine, found: 620, deleted: 0 }]);
    expect(await left(mine)).toHaveLength(623);
    expect(await run(true)).toEqual([{ organisationId: mine, found: 620, deleted: 620 }]);
    expect(await left(mine)).toEqual([recent.id, waiting.id, letter.id].sort());
    expect(await left(theirs)).toEqual([other.id]);
    expect(await run(true)).toEqual([]);
    await expect(
      clearLeftoverCopies({ remove: true, organisationId: randomUUID(), now }),
    ).rejects.toThrow('No organisation has that id.');
  }, 30_000);
});
