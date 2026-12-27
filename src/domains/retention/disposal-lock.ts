import { sql } from 'drizzle-orm';
import type { Database } from '@/db/client';
import { ConcurrencyConflictError } from '@/lib/concurrency/error';

/**
 * Orders disposal against the acts that protect a record.
 *
 * The sweep deletes files and rows, and neither can be undone. It takes this
 * lock for one record at a time, checks holds and open rights requests again
 * while holding it, and keeps it until the record is gone. Placing a hold or
 * logging a rights request shares the lock, so it either commits first and is
 * seen, or waits and finds the record already disposed of.
 *
 * Take it before any row lock. It is released when the transaction ends.
 */

type Tx = Parameters<Parameters<Database['transaction']>[0]>[0];

const LOCK_NOT_AVAILABLE = '55P03';

function lockName(organisationId: string): string {
  return `retention-disposal:${organisationId}`;
}

/** Sweep side. Exclusive: waits for protections that are mid-commit. */
export async function lockForDisposal(tx: Tx, organisationId: string): Promise<void> {
  await tx.execute(
    sql`select pg_advisory_xact_lock(hashtextextended(${lockName(organisationId)}, 0))`,
  );
}

function isLockTimeout(error: unknown): boolean {
  let current: unknown = error;
  for (let depth = 0; depth < 5 && current && typeof current === 'object'; depth += 1) {
    const { code, cause } = current as { code?: unknown; cause?: unknown };
    if (code === LOCK_NOT_AVAILABLE) return true;
    current = cause;
  }
  return false;
}

/**
 * Protecting side. Shared, so people do not wait for each other. Re-check that
 * the record still exists after this returns. If a long disposal outlasts the
 * session lock timeout the caller gets a "try again", never a silent miss.
 */
export async function lockAgainstDisposal(tx: Tx, organisationId: string): Promise<void> {
  try {
    await tx.execute(
      sql`select pg_advisory_xact_lock_shared(hashtextextended(${lockName(organisationId)}, 0))`,
    );
  } catch (error) {
    if (!isLockTimeout(error)) throw error;
    throw new ConcurrencyConflictError(
      'Retention is disposing of records right now. Wait a moment and try again.',
    );
  }
}
