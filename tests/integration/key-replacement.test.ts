import { randomUUID } from 'node:crypto';
import { eq } from 'drizzle-orm';
import { afterAll, beforeAll, beforeEach, describe, expect, it, vi } from 'vitest';
import * as queue from './helpers/fake-queue';

/**
 * Replacing an organisation's CMK against real Postgres: every stored field
 * must open afterwards, with nothing left on the old key. Skipped unless
 * RUN_INTEGRATION=true.
 */
const integration =
  process.env.RUN_INTEGRATION === 'true' ? describe.sequential : describe.skip;

// Local storage cannot re-encrypt under a KMS key, so the copy call is recorded.
const copyObjectUnderKey = vi.hoisted(() =>
  vi.fn(async (_client: unknown, _params: { bucket: string; key: string }) => undefined),
);
vi.mock('@/lib/storage/object-rewrap', () => ({ copyObjectUnderKey }));
vi.mock('@/lib/queues', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  ...(await import('./helpers/fake-queue')).fakeQueue,
}));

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

  describe('when its job does not finish', () => {
    beforeEach(() => queue.jobs.clear());

    const replace = (organisationId: string) =>
      runtime.keys.replaceOrganisationKey({
        organisationId,
        kmsKeyArn: NEXT_ARN,
        correlationId: randomUUID(),
      });
    const resume = async (rewrapId: string, minutesFromNow = 0) => {
      const now = new Date(Date.now() + minutesFromNow * 60_000);
      return (await runtime.keys.resumeKeyReplacements(now)).includes(rewrapId);
    };
    const work = (id: string) =>
      queue.runJob(id, async ({ data }) => {
        await runtime.keys.processOrganisationKeyRewrap({
          organisationId: data.organisationId ?? '',
          rewrapId: data.rewrapId ?? '',
        });
      });
    const previousKey = async (organisationId: string) =>
      (await runtime.keys.getOrganisationKey(organisationId))?.previousKmsKeyArn;

    it.each(['active', 'onboarding'] as const)(
      'starts a replacement the queue missed for an %s organisation',
      async (status) => {
        const { organisations: table } = runtime.schema;
        const ids = await seed();
        await runtime.db
          .update(table)
          .set({ status })
          .where(eq(table.id, ids.organisationId));
        queue.addJob.mockRejectedValueOnce(new Error('queue down'));
        const { rewrapId } = await replace(ids.organisationId);
        expect(queue.jobs.size).toBe(0);

        expect(await resume(rewrapId)).toBe(true);
        // Its job is waiting now, so it is not queued twice.
        expect(await resume(rewrapId)).toBe(false);
        await work(`key-rewrap-${rewrapId}`);
        expect(await previousKey(ids.organisationId)).toBeNull();
        expect(await openAll(ids)).toEqual(expected);
        expect(await resume(rewrapId)).toBe(false);
      },
    );

    it('tries again an hour after every attempt failed', async () => {
      const ids = await seed();
      const { rewrapId } = await replace(ids.organisationId);
      const id = `key-rewrap-${rewrapId}`;
      await queue.runJob(id, async () => {
        throw new Error('KMS unavailable');
      });
      expect(await resume(rewrapId, 30)).toBe(false);
      expect(await previousKey(ids.organisationId)).not.toBeNull();
      expect(await resume(rewrapId, 61)).toBe(true);
      await work(id);
      expect(await previousKey(ids.organisationId)).toBeNull();
    });

    it('leaves a suspended organisation alone', async () => {
      const { organisations: table } = runtime.schema;
      const ids = await seed();
      queue.addJob.mockRejectedValueOnce(new Error('queue down'));
      const { rewrapId } = await replace(ids.organisationId);
      await runtime.db
        .update(table)
        .set({ status: 'suspended' })
        .where(eq(table.id, ids.organisationId));
      expect(await resume(rewrapId)).toBe(false);
    });

    it('never drops the key a newer replacement still needs', async () => {
      const { db, schema, keys } = runtime;
      const { organisationKeyRewraps } = schema;
      const ids = await seed();
      const first = await replace(ids.organisationId);
      await work(`key-rewrap-${first.rewrapId}`);
      // As if the first had stopped after clearing its key, before completing.
      await db
        .update(organisationKeyRewraps)
        .set({ status: 'running', finishedAt: null })
        .where(eq(organisationKeyRewraps.id, first.rewrapId));
      await keys.replaceOrganisationKey({
        organisationId: ids.organisationId,
        kmsKeyArn: NEXT_ARN.replace(/1$/, '2'),
        correlationId: randomUUID(),
      });

      await keys.processOrganisationKeyRewrap({
        organisationId: ids.organisationId,
        rewrapId: first.rewrapId,
      });
      expect(await previousKey(ids.organisationId)).toBe(NEXT_ARN);
      expect(await openAll(ids)).toEqual(expected);
      const [row] = await db
        .select({ status: organisationKeyRewraps.status })
        .from(organisationKeyRewraps)
        .where(eq(organisationKeyRewraps.id, first.rewrapId));
      expect(row?.status).toBe('completed');
    });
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

  describe('stored files', () => {
    beforeEach(async () => {
      copyObjectUnderKey.mockReset();
      copyObjectUnderKey.mockResolvedValue(undefined);
      vi.stubEnv('S3_ENDPOINT', undefined);
      (await import('@/lib/env')).__resetEnvCache();
    });

    afterAll(async () => {
      vi.unstubAllEnvs();
      (await import('@/lib/env')).__resetEnvCache();
    });

    async function seedFiles() {
      const { db, schema } = runtime;
      const ids = await seed();
      const { organisationId, applicationId } = ids;
      const key = (name: string) => `${organisationId}/${name}`;
      await db.insert(schema.evidence).values({
        organisationId,
        applicationId,
        fileName: 'fixture.pdf',
        declaredContentType: 'application/pdf',
        sizeBytes: 10,
        evidenceKey: key('evidence'),
        quarantineKey: key('quarantine'),
      });
      const decisionId = randomUUID();
      await db.insert(schema.decisions).values({
        id: decisionId,
        organisationId,
        applicationId,
        proposedOutcome: 'confirmed',
      });
      await db.insert(schema.certificates).values({
        organisationId,
        applicationId,
        decisionId,
        reference: `CERT-${organisationId.slice(0, 8)}`,
        verificationCode: randomUUID().replace(/-/g, ''),
        pdfObjectKey: key('certificate'),
      });
      await db.insert(schema.certificateTemplates).values({
        organisationId,
        templateVersion: 1,
        wording: 'Fixture wording',
        signatoryName: 'Fixture Chair',
        signatoryRole: 'Chair',
        contentHash: 'd'.repeat(64),
        logoObjectKey: key('logo'),
      });
      await db.insert(schema.exportRequests).values({
        organisationId,
        type: 'applications',
        status: 'ready',
        objectKey: key('export'),
      });
      const replaced = await runtime.keys.rotateOrganisationKey(organisationId, NEXT_ARN);
      return { ...ids, key, rewrapId: replaced.rewrapId };
    }

    const NAMES = ['certificate', 'evidence', 'export', 'logo', 'quarantine'];

    it('re-encrypts every kind of file under the new key', async () => {
      const { organisationId, key, rewrapId } = await seedFiles();
      const done = await runtime.keys.processOrganisationKeyRewrap({
        organisationId,
        rewrapId,
      });
      expect(done).toMatchObject({ phase: 'done', objectsDone: NAMES.length });
      const copies = copyObjectUnderKey.mock.calls.map(([, params]) => params);
      expect(copies.map((copy) => copy.key).sort()).toEqual(NAMES.map(key));
      for (const copy of copies) expect(copy).toMatchObject({ kmsKeyArn: NEXT_ARN });
      const quarantined = copies.find((copy) => copy.key === key('quarantine'));
      const kept = copies.find((copy) => copy.key === key('evidence'));
      expect(quarantined?.bucket).not.toBe(kept?.bucket);
    });

    it('skips a file that no longer exists and finishes', async () => {
      const { organisationId, rewrapId } = await seedFiles();
      copyObjectUnderKey.mockRejectedValueOnce(
        Object.assign(new Error('gone'), { name: 'NoSuchKey' }),
      );
      const done = await runtime.keys.processOrganisationKeyRewrap({
        organisationId,
        rewrapId,
      });
      expect(done).toMatchObject({ phase: 'done', objectsDone: NAMES.length });
    });

    it('stops and keeps the old key when storage is misconfigured', async () => {
      const { organisationId, rewrapId } = await seedFiles();
      copyObjectUnderKey.mockRejectedValueOnce(
        Object.assign(new Error('no bucket'), {
          name: 'NoSuchBucket',
          $metadata: { httpStatusCode: 404 },
        }),
      );
      await expect(
        runtime.keys.processOrganisationKeyRewrap({ organisationId, rewrapId }),
      ).rejects.toThrow('no bucket');
      const row = await runtime.keys.getOrganisationKey(organisationId);
      expect(row?.previousKmsKeyArn).toBeTruthy();
    });
  });
});
