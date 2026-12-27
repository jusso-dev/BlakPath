import { afterEach, describe, expect, it, vi } from 'vitest';
import { assertTenant, scopeFor } from '@/db/tenant-db';
import { platformKey, tenantKey } from '@/lib/redis';
import { TenantIsolationError } from '@/lib/tenancy/context';

/**
 * Guards from docs/tenant-isolation.md that need no database: the row check,
 * the cache-key prefix and the object-key namespace.
 */

const ORG_A = '00000000-0000-4000-8000-00000000000a';
const ORG_B = '00000000-0000-4000-8000-00000000000b';

const send = vi.hoisted(() => vi.fn(async () => ({})));
vi.mock('@/domains/organisation-keys', () => ({
  getOrganisationKey: vi.fn(async (organisationId: string) => ({
    organisationId,
    kmsKeyArn:
      'arn:aws:kms:ap-southeast-2:111111111111:key/aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee',
    status: 'active',
  })),
}));

afterEach(() => {
  vi.unstubAllEnvs();
  send.mockClear();
});

describe('row ownership', () => {
  it('returns a row of the active tenant and passes a missing one through', () => {
    const row = { id: 'row', organisationId: ORG_A };
    expect(scopeFor(ORG_A).assertOwned(row)).toBe(row);
    expect(scopeFor(ORG_A).assertOwned(undefined)).toBeUndefined();
  });

  it('throws on a row of another tenant', () => {
    expect(() =>
      scopeFor(ORG_A).assertOwned({ id: 'row', organisationId: ORG_B }),
    ).toThrow(TenantIsolationError);
  });

  it('throws when expected and actual tenants differ', () => {
    expect(() => assertTenant(ORG_A, ORG_B)).toThrow(TenantIsolationError);
    expect(() => assertTenant(ORG_A, ORG_A)).not.toThrow();
  });
});

describe('cache keys', () => {
  it('gives the same entry a different key in each tenant', () => {
    const a = tenantKey(ORG_A, 'mcp-rl', 'key', 1);
    expect(a).toContain(ORG_A);
    expect(a).not.toBe(tenantKey(ORG_B, 'mcp-rl', 'key', 1));
  });

  it('cannot be built without a tenant or a name', () => {
    expect(() => tenantKey('', 'entry')).toThrow(/organisationId/);
    expect(() => tenantKey(ORG_A)).toThrow(/key part/);
  });

  it('keeps platform entries out of every tenant namespace', () => {
    const forged = platformKey('org', ORG_A, 'entry');
    expect(forged).not.toBe(tenantKey(ORG_A, 'entry'));
    expect(forged.startsWith(`bp:org:${ORG_A}`)).toBe(false);
  });
});

describe('object keys', () => {
  async function storage() {
    vi.stubEnv('S3_ENDPOINT', 'http://minio.test:9000');
    vi.stubEnv('S3_ACCESS_KEY_ID', 'test-access-key');
    vi.stubEnv('S3_SECRET_ACCESS_KEY', 'test-secret-key');
    (await import('@/lib/env')).__resetEnvCache();
    const storageModule = await import('@/lib/storage/s3');
    vi.spyOn(storageModule.s3, 'send').mockImplementation(send);
    return storageModule;
  }

  it.each([
    ['another tenant', `${ORG_B}/evidence/file`],
    ['a tenant whose id starts the same', `${ORG_A}0/evidence/file`],
    ['no tenant', 'evidence/file'],
  ])('refuses to presign a download from %s', async (_label, key) => {
    const { presignDownload } = await storage();
    await expect(
      presignDownload({ organisationId: ORG_A, key, fileName: 'file.pdf' }),
    ).rejects.toThrow(/namespaced/);
  });

  it('presigns a download inside the tenant namespace', async () => {
    const { presignDownload } = await storage();
    const key = `${ORG_A}/evidence/file`;
    const { url } = await presignDownload({
      organisationId: ORG_A,
      key,
      fileName: 'file.pdf',
    });
    expect(new URL(url).pathname.endsWith(key)).toBe(true);
  });

  it('refuses to move another tenant file out of quarantine', async () => {
    const { moveQuarantineToEvidence } = await storage();
    await expect(
      moveQuarantineToEvidence({
        organisationId: ORG_A,
        key: `${ORG_B}/evidence/file`,
        contentType: 'application/pdf',
        ifMatch: '"etag"',
      }),
    ).rejects.toThrow(/namespaced/);
    expect(send).not.toHaveBeenCalled();
  });
});
