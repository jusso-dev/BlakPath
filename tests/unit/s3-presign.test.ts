import { afterEach, describe, expect, it, vi } from 'vitest';

// Presigning requires an active tenant key; stub the key-custody lookup.
vi.mock('@/domains/organisation-keys', () => ({
  getOrganisationKey: vi.fn(async (organisationId: string) => ({
    organisationId,
    kmsKeyArn:
      'arn:aws:kms:ap-southeast-2:111111111111:key/aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee',
    status: 'active',
  })),
}));

// Dynamic import after vi.stubEnv: the env proxy caches on first read. Static
// dummy credentials and a local endpoint keep presigning entirely offline.
async function freshStorage() {
  vi.stubEnv('S3_ENDPOINT', 'http://minio.test:9000');
  vi.stubEnv('S3_ACCESS_KEY_ID', 'test-access-key');
  vi.stubEnv('S3_SECRET_ACCESS_KEY', 'test-secret-key');
  const { __resetEnvCache } = await import('@/lib/env');
  __resetEnvCache();
  return import('@/lib/storage/s3');
}

afterEach(() => {
  vi.unstubAllEnvs();
});

describe('presignUpload', () => {
  it('signs the declared Content-Type and Content-Length', async () => {
    const { presignUpload } = await freshStorage();
    const upload = await presignUpload({
      organisationId: 'org-1',
      key: 'org-1/applications/app-1/evidence/ev-1',
      contentType: 'image/heic',
      contentLength: 2048,
    });
    const signed = new URL(upload.url).searchParams.get('X-Amz-SignedHeaders') ?? '';
    expect(signed.split(';')).toEqual(
      expect.arrayContaining(['content-type', 'content-length']),
    );
    // The client must send exactly the signed type, so it is handed back.
    expect(upload.headers['Content-Type']).toBe('image/heic');
  });

  it('refuses to presign outside the tenant namespace', async () => {
    const { presignUpload } = await freshStorage();
    await expect(
      presignUpload({
        organisationId: 'org-1',
        key: 'org-2/applications/app-1/evidence/ev-1',
        contentType: 'application/pdf',
        contentLength: 10,
      }),
    ).rejects.toThrow(/namespaced/);
  });

  it('rejects dot and dot-dot path traversal segments in objectKey and tenant object helpers', async () => {
    const { objectKey, presignUpload, headObject, getObjectBytes, putObjectBytes } =
      await freshStorage();

    expect(() => objectKey('org-1', '..', 'org-2', 'file.pdf')).toThrow(/Unsafe/);
    expect(() => objectKey('org-1', '.', 'file.pdf')).toThrow(/Unsafe/);
    expect(() => objectKey('..', 'org-2', 'file.pdf')).toThrow(/Unsafe/);

    const traversalKey = 'org-1/../org-2/applications/app-1/evidence/ev-1';
    await expect(
      presignUpload({
        organisationId: 'org-1',
        key: traversalKey,
        contentType: 'application/pdf',
        contentLength: 10,
      }),
    ).rejects.toThrow(/namespaced/);
    await expect(
      headObject({ bucket: 'evidence', key: traversalKey, organisationId: 'org-1' }),
    ).rejects.toThrow(/namespaced/);
    await expect(
      getObjectBytes({ bucket: 'evidence', key: traversalKey, organisationId: 'org-1' }),
    ).rejects.toThrow(/namespaced/);
    await expect(
      putObjectBytes({
        bucket: 'evidence',
        key: traversalKey,
        body: Buffer.from('x'),
        contentType: 'application/pdf',
        organisationId: 'org-1',
      }),
    ).rejects.toThrow(/namespaced/);
  });

  it('fails closed in putObjectBytes when the tenant key is disabled even on a local endpoint', async () => {
    const { getOrganisationKey } = await import('@/domains/organisation-keys');
    const { TenantKeyUnavailableError } = await import('@/lib/encryption/errors');
    vi.mocked(getOrganisationKey).mockResolvedValueOnce({
      organisationId: 'org-1',
      kmsKeyArn:
        'arn:aws:kms:ap-southeast-2:111111111111:key/aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee',
      status: 'disabled',
    } as never);

    const { putObjectBytes } = await freshStorage();
    await expect(
      putObjectBytes({
        bucket: 'evidence',
        key: 'org-1/certificates/cert-1.pdf',
        body: Buffer.from('%PDF-1.4'),
        contentType: 'application/pdf',
        organisationId: 'org-1',
      }),
    ).rejects.toBeInstanceOf(TenantKeyUnavailableError);
  });

  it('signs response-cache-control=no-store on presigned downloads', async () => {
    const { presignDownload } = await freshStorage();
    const { url } = await presignDownload({
      organisationId: 'org-1',
      key: 'org-1/certificates/cert-1.pdf',
      fileName: 'certificate.pdf',
      disposition: 'inline',
    });
    expect(new URL(url).searchParams.get('response-cache-control')).toBe('no-store');
  });
});
