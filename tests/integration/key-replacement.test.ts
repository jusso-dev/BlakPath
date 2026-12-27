import { randomUUID } from 'node:crypto';
import { eq } from 'drizzle-orm';
import { afterAll, beforeAll, describe, expect, it } from 'vitest';

/**
 * Replacing an organisation's CMK against real Postgres: every stored field
 * must open afterwards, with nothing left on the old key. Skipped unless
 * RUN_INTEGRATION=true.
 */
const integration =
  process.env.RUN_INTEGRATION === 'true' ? describe.sequential : describe.skip;

const NEXT_ARN =
  'arn:aws:kms:ap-southeast-2:333333333333:key/cccccccc-dddd-4eee-8fff-000000000001';

const SECRET = {
  name: 'Replacement Applicant',
  intake: { contact: 'intake detail' },
  clientNotes: 'client note',
  webhook: 'whsec-fixture',
} as const;

/**
 * One at a time: `organisation-keys` and `blind-index` import each other, and
 * the test loader can wait forever when both start together.
 */
async function loadRuntime() {
  const client = await import('@/db/client');
  const schema = await import('@/db/schema');
  const keys = await import('@/domains/organisation-keys');
  const stores = await import('@/domains/organisation-keys/rewrap-stores');
  const fields = await import('@/lib/encryption/tenant-fields');
  const blind = await import('@/lib/encryption/blind-index');
  const rewrap = await import('@/lib/encryption/rewrap');
  const provider = await import('@/lib/encryption/provider');
  return { ...client, schema, keys, ...stores, fields, ...blind, ...rewrap, ...provider };
}

type Runtime = Awaited<ReturnType<typeof loadRuntime>>;

integration('organisation key replacement', () => {
  let runtime: Runtime;
  const organisations: string[] = [];

  beforeAll(async () => {
    runtime = await loadRuntime();
  });

  afterAll(async () => {
    for (const id of organisations) {
      await runtime.db
        .delete(runtime.schema.organisations)
        .where(eq(runtime.schema.organisations.id, id));
    }
    await runtime?.sqlClient.end({ timeout: 5 });
  });

  async function seed() {
    const { db, schema, keys, fields } = runtime;
    const organisationId = randomUUID();
    organisations.push(organisationId);
    await db.insert(schema.organisations).values({
      id: organisationId,
      legalName: 'Key Replacement Organisation',
      slug: `key-replacement-${organisationId.slice(0, 8)}`,
      status: 'active',
    });
    await keys.ensureOrganisationKey(organisationId);

    const applicationId = randomUUID();
    const sealed = await fields.sealApplicationFields(organisationId, applicationId, {
      applicantName: SECRET.name,
      intake: SECRET.intake,
      reference: `APP-${applicationId.slice(0, 8)}`,
    });
    await db.insert(schema.applications).values({
      id: applicationId,
      organisationId,
      reference: `APP-${applicationId.slice(0, 8)}`,
      ...sealed,
      applicantName: sealed.applicantName ?? '',
    });

    const clientId = randomUUID();
    await db.insert(schema.clients).values({
      id: clientId,
      organisationId,
      displayName: 'Fixture client',
      notes: await sealClientNotes(organisationId, clientId, SECRET.clientNotes),
    });

    const webhookId = randomUUID();
    await db.insert(schema.webhookEndpoints).values({
      id: webhookId,
      organisationId,
      url: 'https://example.test/hooks',
      secretCiphertext: await fields.sealWebhookSecret(
        organisationId,
        webhookId,
        SECRET.webhook,
      ),
    });
    return { organisationId, applicationId, clientId, webhookId };
  }

  async function sealClientNotes(organisationId: string, id: string, notes: string) {
    const [{ scopeFor }, { sealText }] = await Promise.all([
      import('@/lib/encryption/scope'),
      import('@/lib/encryption/field-codec'),
    ]);
    return sealText(
      await scopeFor(organisationId),
      { table: 'clients', column: 'notes', rowId: id },
      notes,
    );
  }

  async function openAll(ids: Awaited<ReturnType<typeof seed>>) {
    const { db, schema, fields } = runtime;
    const [application] = await db
      .select()
      .from(schema.applications)
      .where(eq(schema.applications.id, ids.applicationId));
    const [client] = await db
      .select()
      .from(schema.clients)
      .where(eq(schema.clients.id, ids.clientId));
    const [webhook] = await db
      .select()
      .from(schema.webhookEndpoints)
      .where(eq(schema.webhookEndpoints.id, ids.webhookId));
    if (!application || !client || !webhook) throw new Error('fixture missing');
    const [openedApplication] = await fields.openApplicationRows(ids.organisationId, [
      application,
    ]);
    const [openedClient] = await fields.openClientRows(ids.organisationId, [client]);
    return {
      name: openedApplication?.applicantName,
      intake: openedApplication?.intake,
      clientNotes: openedClient?.notes,
      webhook: await fields.openWebhookSecret(
        ids.organisationId,
        webhook.id,
        webhook.secretCiphertext,
      ),
    };
  }

  const expected = {
    name: SECRET.name,
    intake: SECRET.intake,
    clientNotes: SECRET.clientNotes,
    webhook: SECRET.webhook,
  };

  it('opens every field and keeps search working after the old key is dropped', async () => {
    const { keys } = runtime;
    const ids = await seed();
    const before = await keys.getOrganisationKey(ids.organisationId);
    if (!before) throw new Error('key missing');
    const index = await runtime.blindIndex(ids.organisationId, SECRET.name);
    const store = runtime.fieldStoreFor(ids.organisationId);
    // Name, intake, client notes and webhook secret.
    expect(await store.countUnder(before.kmsKeyArn)).toBe(4);

    const replaced = await keys.rotateOrganisationKey(ids.organisationId, NEXT_ARN);
    // Between the switch and the job, old wraps and search must both still work.
    expect(await openAll(ids)).toEqual(expected);
    expect(await runtime.blindIndex(ids.organisationId, SECRET.name)).toBe(index);

    const done = await keys.processOrganisationKeyRewrap({
      organisationId: ids.organisationId,
      rewrapId: replaced.rewrapId,
    });
    expect(done).toMatchObject({ phase: 'done', fieldsDone: 4 });

    const after = await keys.getOrganisationKey(ids.organisationId);
    expect(after).toMatchObject({
      kmsKeyArn: NEXT_ARN,
      previousKmsKeyArn: null,
      status: 'active',
    });
    expect(await store.countUnder(before.kmsKeyArn)).toBe(0);
    expect(await store.countUnder(NEXT_ARN)).toBe(4);
    expect(await openAll(ids)).toEqual(expected);
    expect(await runtime.blindIndex(ids.organisationId, SECRET.name)).toBe(index);
  });

  it('resumes from any item and never overwrites a newer edit', async () => {
    const { db, schema, keys } = runtime;
    const ids = await seed();
    const from = (await keys.getOrganisationKey(ids.organisationId))?.kmsKeyArn ?? '';
    await keys.rotateOrganisationKey(ids.organisationId, NEXT_ARN);
    const store = runtime.fieldStoreFor(ids.organisationId);

    // One item at a time visits the same items as one page.
    const all = (await store.list(null, 100)).map((item) => item.id);
    const walked: string[] = [];
    let cursor: string | null = null;
    for (;;) {
      const [item] = await store.list(cursor, 1);
      if (!item) break;
      walked.push(item.id);
      cursor = item.id;
    }
    expect(walked).toEqual(all);
    expect(all).toHaveLength(4);

    const items = await store.list(null, 100);
    await db
      .update(schema.clients)
      .set({ notes: await sealClientNotes(ids.organisationId, ids.clientId, 'edited') })
      .where(eq(schema.clients.id, ids.clientId));
    for (const item of items) {
      await store.save(
        await runtime.rewrapFieldEnvelope({
          organisationId: ids.organisationId,
          fromArn: from,
          toArn: NEXT_ARN,
          toVersion: 2,
          item,
          provider: runtime.createKeyProvider(),
        }),
      );
    }
    expect(await openAll(ids)).toEqual({ ...expected, clientNotes: 'edited' });
    expect(await store.countUnder(from)).toBe(0);
  });
});
