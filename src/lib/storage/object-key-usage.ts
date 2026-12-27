import { HeadBucketCommand, HeadObjectCommand, type S3Client } from '@aws-sdk/client-s3';
import { isMissingObject } from './s3';

/** What encrypts a stored file. `kmsKeyArn` is null when it is not SSE-KMS. */
export type ObjectKeyUsage =
  | { readonly state: 'missing' }
  | { readonly state: 'stored'; readonly kmsKeyArn: string | null };

/**
 * Throws unless the bucket exists and may be listed. `HeadObject` answers 404
 * for a missing bucket as well as a missing file, so without this a wrong bucket
 * name would make every file look absent.
 */
export async function assertBucketReachable(
  client: S3Client,
  bucket: string,
): Promise<void> {
  try {
    await client.send(new HeadBucketCommand({ Bucket: bucket }));
  } catch (error) {
    throw new Error(`Bucket ${bucket} cannot be reached or listed`, { cause: error });
  }
}

/** Reads metadata only, so it works even when the file's key is disabled. */
export async function objectKeyUsage(
  client: S3Client,
  params: { bucket: string; key: string },
): Promise<ObjectKeyUsage> {
  try {
    const head = await client.send(
      new HeadObjectCommand({ Bucket: params.bucket, Key: params.key }),
    );
    const usesKms = head.ServerSideEncryption === 'aws:kms';
    return { state: 'stored', kmsKeyArn: usesKms ? (head.SSEKMSKeyId ?? null) : null };
  } catch (error) {
    if (isMissingObject(error)) return { state: 'missing' };
    throw error;
  }
}
