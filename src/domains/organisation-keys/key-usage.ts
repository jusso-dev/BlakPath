import type { RewrapObjectItem } from '@/lib/encryption/rewrap';
import { env } from '@/lib/env';
import { assertBucketReachable, objectKeyUsage } from '@/lib/storage/object-key-usage';
import { EVIDENCE_BUCKET, QUARANTINE_BUCKET, s3 } from '@/lib/storage/s3';
import { countEnvelopes, objectStoreFor } from './rewrap-stores';
import { getOrganisationKey } from './service';

/**
 * Which key every current field and file of one organisation is under.
 *
 * A finished replacement does not prove the old key is unused: an upload that
 * was running at the switch can save its file afterwards. This looks at what is
 * stored now, so it can run later, just before the old key is disabled. It
 * changes nothing, and reports ids and counts only.
 */

const PAGE = 500;
const PARALLEL_HEADS = 10;
const MAX_LISTED = 50;

export interface KeyUsageReport {
  readonly organisationId: string;
  readonly currentKeyArn: string;
  /** A replacement is still running, so the previous key is needed. */
  readonly replacementInProgress: boolean;
  readonly fields: { readonly checked: number; readonly onAnotherKey: number };
  readonly files: {
    readonly checked: number;
    readonly onAnotherKey: number;
    /** Recorded in the database but no longer in storage, such as an expired export. */
    readonly missing: number;
  };
  /** `table.column:rowId` of files on another key. At most 50. */
  readonly filesOnAnotherKey: readonly string[];
  /** Everything stored now is under the current key. Says nothing about backups. */
  readonly onlyCurrentKeyInUse: boolean;
}

async function* storedFiles(organisationId: string): AsyncGenerator<RewrapObjectItem[]> {
  const store = objectStoreFor(organisationId);
  let cursor: string | null = null;
  for (;;) {
    const page: readonly RewrapObjectItem[] = await store.list(cursor, PAGE);
    const last = page.at(-1);
    if (!last) return;
    for (let start = 0; start < page.length; start += PARALLEL_HEADS) {
      yield page.slice(start, start + PARALLEL_HEADS);
    }
    cursor = last.id;
  }
}

export async function checkKeyUsage(organisationId: string): Promise<KeyUsageReport> {
  if (env.S3_ENDPOINT) {
    throw new Error('Local storage does not use KMS keys, so there is nothing to check.');
  }
  const key = await getOrganisationKey(organisationId);
  if (!key) throw new Error('No organisation with a key has that id.');

  await assertBucketReachable(s3, EVIDENCE_BUCKET);
  await assertBucketReachable(s3, QUARANTINE_BUCKET);

  const files = { checked: 0, onAnotherKey: 0, missing: 0 };
  const filesOnAnotherKey: string[] = [];
  for await (const batch of storedFiles(organisationId)) {
    const usages = await Promise.all(
      batch.map(async (item) => ({ item, usage: await objectKeyUsage(s3, item) })),
    );
    for (const { item, usage } of usages) {
      files.checked += 1;
      if (usage.state === 'missing') {
        files.missing += 1;
      } else if (usage.kmsKeyArn !== key.kmsKeyArn) {
        files.onAnotherKey += 1;
        if (filesOnAnotherKey.length < MAX_LISTED) filesOnAnotherKey.push(item.id);
      }
    }
  }

  const { total, underKey } = await countEnvelopes(organisationId, key.kmsKeyArn);
  const fields = { checked: total, onAnotherKey: total - underKey };
  const replacementInProgress = key.previousKmsKeyArn !== null;

  return {
    organisationId,
    currentKeyArn: key.kmsKeyArn,
    replacementInProgress,
    fields,
    files,
    filesOnAnotherKey,
    onlyCurrentKeyInUse:
      !replacementInProgress && fields.onAnotherKey === 0 && files.onAnotherKey === 0,
  };
}
