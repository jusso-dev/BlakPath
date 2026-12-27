import { randomUUID } from 'node:crypto';
import { eq } from 'drizzle-orm';
import { afterAll, beforeAll, beforeEach, describe, expect, it, vi } from 'vitest';
import type { ObjectKeyUsage } from '@/lib/storage/object-key-usage';

/**
 * The key usage report against real rows. Storage answers are scripted: local
 * storage has no KMS keys. Skipped unless RUN_INTEGRATION=true.
 */
const integration =
  process.env.RUN_INTEGRATION === 'true' ? describe.sequential : describe.skip;

const storage = vi.hoisted(() => ({
  objectKeyUsage: vi.fn(),
  assertBucketReachable: vi.fn(async () => undefined),
}));
vi.mock('@/lib/storage/object-key-usage', () => storage);

const NEXT_ARN =
  'arn:aws:kms:ap-southeast-2:333333333333:key/cccccccc-dddd-4eee-8fff-000000000003';

/** One at a time: see key-replacement.test.ts. */
async function loadRuntime() {
  const client = await import('@/db/client');
  const schema = await import('@/db/schema');
  const env = await import('@/lib/env');
  const keys = await import('@/domains/organisation-keys');
  const usage = await import('@/domains/organisation-keys/key-usage');
  const fields = await import('@/lib/encryption/tenant-fields');
  return { ...client, schema, env, keys, ...usage, fields };
}

integration('key usage check', () => {
  let runtime: Awaited<ReturnType<typeof loadRuntime>>;
  const organisationId = randomUUID();
  const suffix = organisationId.slice(0, 8);
  const exportIds = [randomUUID(), randomUUID(), randomUUID()].sort();
  let currentArn = '';

  /** Script what storage says about each export file. */
  function storageSays(answers: Record<string, ObjectKeyUsage>) {
    storage.objectKeyUsage.mockImplementation(
      async (_client: unknown, { key }: { key: string }) => {
        const answer = answers[key.split('/').at(-1) ?? ''];
        if (!answer) throw new Error(`unexpected file ${key}`);
        return answer;
      },
    );
  }

  const under = (kmsKeyArn: string | null): ObjectKeyUsage => ({
    state: 'stored',
    kmsKeyArn,
  });

  beforeAll(async () => {
    vi.stubEnv('S3_ENDPOINT', undefined);
    runtime = await loadRuntime();
    runtime.env.__resetEnvCache();
    const { db, schema, keys, fields } = runtime;
    await db.insert(schema.organisations).values({
      id: organisationId,
      legalName: 'Key Usage Organisation',
      slug: `key-usage-${suffix}`,
      status: 'active',
    });
    await keys.ensureOrganisationKey(organisationId);
    currentArn = (await keys.getOrganisationKey(organisationId))?.kmsKeyArn ?? '';
    const webhookId = randomUUID();
    await db.insert(schema.webhookEndpoints).values({
      id: webhookId,
      organisationId,
      url: 'https://example.test/hooks',
      secretCiphertext: await fields.sealWebhookSecret(
        organisationId,
        webhookId,
        'whsec-fixture',
      ),
    });
    await db.insert(schema.exportRequests).values(
      exportIds.map((id, index) => ({
        id,
        organisationId,
        type: 'applications',
        status: 'ready' as const,
        objectKey: `${organisationId}/exports/file-${index}`,
      })),
    );
  });

  beforeEach(() => {
    storage.objectKeyUsage.mockReset();
  });

  afterAll(async () => {
    vi.unstubAllEnvs();
    if (runtime) {
      runtime.env.__resetEnvCache();
      await runtime.db
        .delete(runtime.schema.organisations)
        .where(eq(runtime.schema.organisations.id, organisationId));
      await runtime.sqlClient.end({ timeout: 5 });
    }
  });

  it('passes when everything stored is under the current key', async () => {
    storageSays({
      'file-0': under(currentArn),
      'file-1': under(currentArn),
      'file-2': { state: 'missing' },
    });
    expect(await runtime.checkKeyUsage(organisationId)).toEqual({
      organisationId,
      currentKeyArn: currentArn,
      replacementInProgress: false,
      fields: { checked: 1, onAnotherKey: 0 },
      files: { checked: 3, onAnotherKey: 0, missing: 1 },
      filesOnAnotherKey: [],
      onlyCurrentKeyInUse: true,
    });
  });

  it('fails and names a file left on another key, or on none', async () => {
    storageSays({
      'file-0': under(currentArn),
      'file-1': under(NEXT_ARN),
      'file-2': under(null),
    });
    const report = await runtime.checkKeyUsage(organisationId);
    expect(report.files).toEqual({ checked: 3, onAnotherKey: 2, missing: 0 });
    expect(report.filesOnAnotherKey).toEqual([
      `export_requests.object_key:${exportIds[1]}`,
      `export_requests.object_key:${exportIds[2]}`,
    ]);
    expect(report.onlyCurrentKeyInUse).toBe(false);
  });

  it('stops instead of guessing when a file cannot be read', async () => {
    storage.objectKeyUsage.mockRejectedValue(new Error('Forbidden'));
    await expect(runtime.checkKeyUsage(organisationId)).rejects.toThrow('Forbidden');
  });

  it('fails while a replacement is running, and counts fields on the old key', async () => {
    await runtime.keys.rotateOrganisationKey(organisationId, NEXT_ARN);
    storageSays({
      'file-0': under(NEXT_ARN),
      'file-1': under(NEXT_ARN),
      'file-2': under(NEXT_ARN),
    });
    expect(await runtime.checkKeyUsage(organisationId)).toMatchObject({
      currentKeyArn: NEXT_ARN,
      replacementInProgress: true,
      fields: { checked: 1, onAnotherKey: 1 },
      files: { onAnotherKey: 0 },
      onlyCurrentKeyInUse: false,
    });
  });

  it('refuses an unknown organisation', async () => {
    await expect(runtime.checkKeyUsage(randomUUID())).rejects.toThrow(
      'No organisation with a key has that id.',
    );
  });
});
