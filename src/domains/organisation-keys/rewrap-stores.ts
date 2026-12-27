import { and, asc, eq, gte, sql, type SQL } from 'drizzle-orm';
import { db, type Database } from '@/db/client';
import { evidence } from '@/db/schema';
import { isEnvelopeV2 } from '@/lib/encryption/envelope';
import { parseStoredEnvelope, serializeEnvelope } from '@/lib/encryption/field-codec';
import { ENCRYPTED_COLUMNS, type InventoryColumn } from '@/lib/encryption/inventory';
import type {
  FieldRewrapStore,
  ObjectRewrapStore,
  RewrapFieldItem,
  RewrapObjectItem,
} from '@/lib/encryption/rewrap';
import { env } from '@/lib/env';
import { copyObjectUnderKey } from '@/lib/storage/object-rewrap';
import { EVIDENCE_BUCKET, QUARANTINE_BUCKET, s3 } from '@/lib/storage/s3';

export function expandEvidenceObjects(
  rows: readonly {
    id: string;
    quarantineKey: string | null;
    evidenceKey: string | null;
  }[],
  afterId: string | null,
  limit: number,
  buckets: { readonly quarantine: string; readonly evidence: string },
): RewrapObjectItem[] {
  const items: RewrapObjectItem[] = [];
  for (const row of rows) {
    // `#e` sorts before `#q`. Emit that order so a cursor cannot skip the
    // later slot on the same evidence row.
    const candidates: RewrapObjectItem[] = [];
    if (row.evidenceKey) {
      candidates.push({
        id: `${row.id}#e`,
        bucket: buckets.evidence,
        key: row.evidenceKey,
        kmsKeyArn: null,
      });
    }
    if (row.quarantineKey) {
      candidates.push({
        id: `${row.id}#q`,
        bucket: buckets.quarantine,
        key: row.quarantineKey,
        kmsKeyArn: null,
      });
    }
    for (const item of candidates) {
      if (afterId !== null && item.id <= afterId) continue;
      items.push(item);
      if (items.length >= limit) return items;
    }
  }
  return items;
}

interface FieldPosition {
  readonly column: number;
  readonly afterRowId: string | null;
}

function fieldItemId(column: InventoryColumn, rowId: string): string {
  return `${column.table}.${column.column}:${rowId}`;
}

/**
 * Where to resume. A column that has left the inventory restarts the walk,
 * which is safe: items already on the new key are skipped.
 */
function parseFieldCursor(cursor: string | null): FieldPosition {
  if (!cursor) return { column: 0, afterRowId: null };
  const split = cursor.lastIndexOf(':');
  const name = cursor.slice(0, split);
  const column = ENCRYPTED_COLUMNS.findIndex(
    (candidate) => `${candidate.table}.${candidate.column}` === name,
  );
  if (split <= 0 || column === -1) return { column: 0, afterRowId: null };
  return { column, afterRowId: cursor.slice(split + 1) };
}

/** Table and column names come from the inventory constant, never from input. */
function identifiers(column: InventoryColumn): { table: SQL; value: SQL } {
  return {
    table: sql`${sql.identifier(column.table)}`,
    value: sql`${sql.identifier(column.column)}`,
  };
}

/**
 * The stored value is a complete version-2 envelope, by the same test as
 * `plaintextResidueSql`. Legacy values are not under a CMK, so they are skipped.
 */
function isEnvelopeColumn(column: InventoryColumn): SQL {
  const { value } = identifiers(column);
  return column.kind === 'jsonb'
    ? sql`(jsonb_typeof(${value}) = 'object' and ${value}->>'v' = '2' and ${value} ?& array['ciphertext', 'wrappedDek', 'kid'])`
    : sql`(left(${value}, 6) = '{"v":2' and position('"ciphertext":' in ${value}) > 0 and position('"wrappedDek":' in ${value}) > 0 and position('"kid":' in ${value}) > 0)`;
}

/**
 * Every envelope of one organisation, read from the columns the app reads.
 *
 * The walk follows the encryption inventory, so a column added there is
 * re-wrapped without another change here.
 */
export function fieldStoreFor(
  organisationId: string,
  database: Database = db,
): FieldRewrapStore {
  /** What `list` read, so `save` can tell whether someone has edited it since. */
  const seen = new Map<string, { column: InventoryColumn; rowId: string; raw: string }>();

  return {
    async list(afterId, limit) {
      const items: RewrapFieldItem[] = [];
      seen.clear();
      const start = parseFieldCursor(afterId);
      for (
        let index = start.column;
        index < ENCRYPTED_COLUMNS.length && items.length < limit;
        index += 1
      ) {
        const column = ENCRYPTED_COLUMNS[index];
        if (!column) break;
        const { table, value } = identifiers(column);
        const after = index === start.column ? start.afterRowId : null;
        const rows = (await database.execute(sql`
          select id::text as id, ${value}::text as raw from ${table}
          where organisation_id = ${organisationId}
            and ${value} is not null
            and ${isEnvelopeColumn(column)}
            ${after ? sql`and id > ${after}::uuid` : sql``}
          order by ${table}.id
          limit ${limit - items.length}
        `)) as unknown as ReadonlyArray<{ id: string; raw: string }>;
        for (const row of rows) {
          const envelope = parseStoredEnvelope(JSON.parse(row.raw));
          if (!envelope || !isEnvelopeV2(envelope)) {
            throw new Error('Stored envelope is not version 2');
          }
          const id = fieldItemId(column, row.id);
          seen.set(id, { column, rowId: row.id, raw: row.raw });
          items.push({
            id,
            binding: { table: column.table, column: column.column, rowId: row.id },
            envelope,
          });
        }
      }
      return items;
    },

    async save(item) {
      const read = seen.get(item.id);
      if (!read) throw new Error('Re-wrap item was not read from this store');
      const { table, value } = identifiers(read.column);
      const next = serializeEnvelope(item.envelope);
      // An edit made since the read is already sealed under the new key, or is
      // caught by the final count. Either way it must not be overwritten.
      const cast = read.column.kind === 'jsonb' ? sql`::jsonb` : sql``;
      await database.execute(sql`
        update ${table} set ${value} = ${next}${cast}
        where organisation_id = ${organisationId}
          and id = ${read.rowId}::uuid
          and ${value} = ${read.raw}${cast}
      `);
    },

    async countUnder(kmsKeyArn) {
      let total = 0;
      for (const column of ENCRYPTED_COLUMNS) {
        const { table, value } = identifiers(column);
        const underKey =
          column.kind === 'jsonb'
            ? sql`starts_with(${value}->>'kid', ${`${kmsKeyArn}#`})`
            : sql`position(${`"kid":"${kmsKeyArn}#`} in ${value}) > 0`;
        const rows = (await database.execute(sql`
          select count(*)::int as n from ${table}
          where organisation_id = ${organisationId}
            and ${value} is not null
            and ${isEnvelopeColumn(column)}
            and ${underKey}
        `)) as unknown as ReadonlyArray<{ n: number }>;
        total += Number(rows[0]?.n ?? 0);
      }
      return total;
    },
  };
}

export function objectStoreFor(
  organisationId: string,
  database: Database = db,
): ObjectRewrapStore {
  return {
    async list(afterId, limit) {
      const rowId = afterId ? afterId.split('#')[0] : null;
      if (afterId && !rowId) return [];
      const rows = await database
        .select({
          id: evidence.id,
          quarantineKey: evidence.quarantineKey,
          evidenceKey: evidence.evidenceKey,
        })
        .from(evidence)
        .where(
          and(
            eq(evidence.organisationId, organisationId),
            rowId ? gte(evidence.id, rowId) : undefined,
          ),
        )
        .orderBy(asc(evidence.id))
        .limit(limit + 1);
      return expandEvidenceObjects(rows, afterId, limit, {
        quarantine: QUARANTINE_BUCKET,
        evidence: EVIDENCE_BUCKET,
      });
    },
    async copyInPlace(item, kmsKeyArn) {
      if (env.S3_ENDPOINT) {
        throw new Error(
          'Object re-wrap requires SSE-KMS. A local S3 endpoint cannot rotate a tenant CMK.',
        );
      }
      await copyObjectUnderKey(s3, {
        bucket: item.bucket,
        key: item.key,
        kmsKeyArn,
      });
    },
  };
}
