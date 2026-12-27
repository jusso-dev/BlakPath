import type { S3Client } from '@aws-sdk/client-s3';
import { describe, expect, it } from 'vitest';
import { assertBucketReachable, objectKeyUsage } from '@/lib/storage/object-key-usage';

const ARN =
  'arn:aws:kms:ap-southeast-2:111111111111:key/aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee';
const FILE = { bucket: 'evidence', key: 'org/file' };

function clientThat(answer: () => unknown): S3Client {
  return { send: async () => answer() } as unknown as S3Client;
}

function awsError(name: string, httpStatusCode: number): Error {
  return Object.assign(new Error(name), { name, $metadata: { httpStatusCode } });
}

describe('which key a stored file is under', () => {
  it('reports the KMS key', async () => {
    const client = clientThat(() => ({
      ServerSideEncryption: 'aws:kms',
      SSEKMSKeyId: ARN,
    }));
    expect(await objectKeyUsage(client, FILE)).toEqual({
      state: 'stored',
      kmsKeyArn: ARN,
    });
  });

  it('reports no KMS key for a file encrypted another way', async () => {
    const client = clientThat(() => ({ ServerSideEncryption: 'AES256' }));
    expect(await objectKeyUsage(client, FILE)).toEqual({
      state: 'stored',
      kmsKeyArn: null,
    });
  });

  it('tells a missing file from one it may not read', async () => {
    const missing = clientThat(() => {
      throw awsError('NotFound', 404);
    });
    expect(await objectKeyUsage(missing, FILE)).toEqual({ state: 'missing' });
    const denied = clientThat(() => {
      throw awsError('Forbidden', 403);
    });
    await expect(objectKeyUsage(denied, FILE)).rejects.toThrow('Forbidden');
  });

  it('refuses a bucket that is missing or cannot be listed', async () => {
    for (const error of [awsError('NotFound', 404), awsError('Forbidden', 403)]) {
      const client = clientThat(() => {
        throw error;
      });
      await expect(assertBucketReachable(client, 'evidence')).rejects.toThrow(
        'Bucket evidence cannot be reached or listed',
      );
    }
    await expect(
      assertBucketReachable(
        clientThat(() => ({})),
        'evidence',
      ),
    ).resolves.toBeUndefined();
  });
});
