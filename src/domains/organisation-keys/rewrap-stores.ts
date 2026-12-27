import { sql, type SQL } from 'drizzle-orm';
import { db, type Database } from '@/db/client';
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
import { logger } from '@/lib/observability/logger';
import { copyObjectUnderKey } from '@/lib/storage/object-rewrap';
import { EVIDENCE_BUCKET, QUARANTINE_BUCKET, s3 } from '@/lib/storage/s3';

interface ColumnRef {
  readonly table: string;
  readonly column: string;
}

/**
 * Every column that holds the key of a file stored under the tenant CMK. A unit
 * test compares this with the schema, so a new file column cannot be missed.
 */
export const STORED_OBJECT_COLUMNS: ReadonlyArray<
  ColumnRef & { readonly bucket: 'evidence' | 'quarantine' }
> = [
  { table: 'evidence', column: 'evidence_key', bucket: 'evidence' },
  { table: 'evidence', column: 'quarantine_key', bucket: 'quarantine' },
  { table: 'certificates', column: 'pdf_object_key', bucket: 'evidence' },
  { table: 'certificate_templates', column: 'logo_object_key', bucket: 'evidence' },
  { table: 'correspondence_items', column: 'pdf_object_key', bucket: 'evidence' },
  { table: 'export_requests', column: 'object_key', bucket: 'evidence' },
];

function itemId(column: ColumnRef, rowId: string): string {
  return `${column.table}.${column.column}:${rowId}`;
}

/**
 * Where to resume in a list of columns. A column that has left the list
 * restarts the walk, which is safe: re-wrapping an item twice changes nothing.
 */
function parseCursor(
  columns: readonly ColumnRef[],
  cursor: string | null,
): { column: number; afterRowId: string | null } {
  if (!cursor) return { column: 0, afterRowId: null };
  const split = cursor.lastIndexOf(':');
  const name = cursor.slice(0, split);
  const column = columns.findIndex(
    (candidate) => `${candidate.table}.${candidate.column}` === name,
  );
  if (split <= 0 || column === -1) return { column: 0, afterRowId: null };
  return { column, afterRowId: cursor.slice(split + 1) };
}

/** Table and column names come from constants in this repository, never from input. */
function identifiers(column: ColumnRef): { table: SQL; value: SQL } {
  return {
    table: sql`${sql.identifier(column.table)}`,
    value: sql`${sql.identifier(column.column)}`,
  };
}

/** Up to `limit` non-null values after `cursor`, column by column, then by row id. */
async function readColumns<C extends ColumnRef>(
  database: Database,
  organisationId: string,
  columns: readonly C[],
  cursor: string | null,
  limit: number,
  only: (column: C) => SQL = () => sql`true`,
): Promise<Array<{ column: C; rowId: string; raw: string }>> {
  const found: Array<{ column: C; rowId: string; raw: string }> = [];
  const start = parseCursor(columns, cursor);
  for (const [index, column] of columns.entries()) {
    if (index < start.column) continue;
    if (found.length >= limit) break;
    const { table, value } = identifiers(column);
    const after = index === start.column ? start.afterRowId : null;
    const rows = (await database.execute(sql`
      select id::text as id, ${value}::text as raw from ${table}
      where organisation_id = ${organisationId}
        and ${value} is not null
        and ${only(column)}
        ${after ? sql`and id > ${after}::uuid` : sql``}
      order by ${table}.id
      limit ${limit - found.length}
    `)) as unknown as ReadonlyArray<{ id: string; raw: string }>;
    for (const row of rows) found.push({ column, rowId: row.id, raw: row.raw });
  }
  return found;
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
 * Stored envelopes, and how many of them one CMK wraps. Both come from one
 * query per column, so a row added or removed meanwhile cannot skew the pair.
 */
export async function countEnvelopes(
  organisationId: string,
  kmsKeyArn: string,
  database: Database = db,
): Promise<{ total: number; underKey: number }> {
  const count = { total: 0, underKey: 0 };
  for (const column of ENCRYPTED_COLUMNS) {
    const { table, value } = identifiers(column);
    const isUnderKey =
      column.kind === 'jsonb'
        ? sql`starts_with(${value}->>'kid', ${`${kmsKeyArn}#`})`
        : sql`position(${`"kid":"${kmsKeyArn}#`} in ${value}) > 0`;
    const rows = (await database.execute(sql`
      select count(*)::int as total,
             count(*) filter (where ${isUnderKey})::int as under_key
      from ${table}
      where organisation_id = ${organisationId}
        and ${value} is not null
        and ${isEnvelopeColumn(column)}
    `)) as unknown as ReadonlyArray<{ total: number; under_key: number }>;
    count.total += Number(rows[0]?.total ?? 0);
    count.underKey += Number(rows[0]?.under_key ?? 0);
  }
  return count;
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
      seen.clear();
      const values = await readColumns(
        database,
        organisationId,
        ENCRYPTED_COLUMNS,
        afterId,
        limit,
        isEnvelopeColumn,
      );
      return values.map((stored): RewrapFieldItem => {
        const { column, rowId, raw } = stored;
        const envelope = parseStoredEnvelope(JSON.parse(raw));
        if (!envelope || !isEnvelopeV2(envelope)) {
          throw new Error('Stored envelope is not version 2');
        }
        const id = itemId(column, rowId);
        seen.set(id, stored);
        return {
          id,
          binding: { table: column.table, column: column.column, rowId },
          envelope,
        };
      });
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
      return (await countEnvelopes(organisationId, kmsKeyArn, database)).underKey;
    },
  };
}

/** S3 has no such object. A missing bucket is a fault, so it does not count. */
function objectIsGone(error: unknown): boolean {
  return error instanceof Error && error.name === 'NoSuchKey';
}

/** Every stored file of one organisation: evidence, PDFs, logos and exports. */
export function objectStoreFor(
  organisationId: string,
  database: Database = db,
): ObjectRewrapStore {
  return {
    async list(afterId, limit) {
      const values = await readColumns(
        database,
        organisationId,
        STORED_OBJECT_COLUMNS,
        afterId,
        limit,
      );
      return values.map(({ column, rowId, raw }): RewrapObjectItem => ({
        id: itemId(column, rowId),
        bucket: column.bucket === 'quarantine' ? QUARANTINE_BUCKET : EVIDENCE_BUCKET,
        key: raw,
        kmsKeyArn: null,
      }));
    },
    async copyInPlace(item, kmsKeyArn) {
      if (env.S3_ENDPOINT) {
        throw new Error(
          'Object re-wrap requires SSE-KMS. A local S3 endpoint cannot rotate a tenant CMK.',
        );
      }
      if (!item.key.startsWith(`${organisationId}/`)) {
        throw new Error('Stored object is outside this organisation');
      }
      try {
        await copyObjectUnderKey(s3, { bucket: item.bucket, key: item.key, kmsKeyArn });
      } catch (error) {
        // Expired exports and quarantine files can go before their row does.
        // There is nothing left to re-wrap, and stopping would block the rest.
        if (!objectIsGone(error)) throw error;
        logger.warn(
          { organisationId, itemId: item.id },
          're-wrap skipped a missing file',
        );
      }
    },
  };
}
