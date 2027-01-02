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

/** Well inside the 30-second idle limit in src/db/postgres-options.ts. */
const HEARTBEAT_MS = 10_000;

function lockName(organisationId: string): string {
  return `retention-disposal:${organisationId}`;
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

/** Runs slow work outside the database while the disposal lock stays held. */
export interface DisposalHold {
  during(work: (signal: AbortSignal) => Promise<void>): Promise<void>;
}

/** Never settles. Nothing refers to it afterwards, so it is collected. */
function park(): Promise<never> {
  return new Promise<never>(() => undefined);
}

/**
 * Sweep side. Runs `dispose` in a transaction that holds the lock exclusively.
 *
 * Deleting files leaves the transaction idle, and an idle session is closed
 * after 30 seconds, which would release the lock mid-deletion. `hold.during`
 * queries the session every few seconds to prevent that.
 *
 * If the session is lost anyway, the transaction rejects at once and `signal`
 * cancels the deletion. `dispose` must then never touch the session again: the
 * driver throws an uncaught error for any query on a closed connection, even
 * the rollback it sends when the callback fails. So the callback is parked. Its
 * result no longer matters, because the caller already has the rejection.
 */
export async function withDisposalLock<T>(
  db: Pick<Database, 'transaction'>,
  organisationId: string,
  dispose: (tx: Tx, hold: DisposalHold) => Promise<T>,
  heartbeatMs: number = HEARTBEAT_MS,
): Promise<T> {
  const ended = new AbortController();
  let transactionRejected = false;
  let heartbeatError: unknown = null;
  try {
    return await db.transaction(async (tx) => {
      // Waits for protections that are mid-commit.
      await tx.execute(
        sql`select pg_advisory_xact_lock(hashtextextended(${lockName(organisationId)}, 0))`,
      );
      const hold: DisposalHold = {
        async during(work) {
          if (transactionRejected) await park();
          if (heartbeatError !== null) throw heartbeatError;
          if (ended.signal.aborted) throw ended.signal.reason;
          const beat: { pending: Promise<unknown> } = { pending: Promise.resolve() };
          const timer = setInterval(() => {
            beat.pending = tx.execute(sql`select 1`).catch((err) => {
              // Abort the in-flight deletion immediately so no further storage
              // mutations run once the database session or lock may be lost.
              if (heartbeatError === null) heartbeatError = err;
              ended.abort(err);
            });
          }, heartbeatMs);
          const stop = () => clearInterval(timer);
          ended.signal.addEventListener('abort', stop, { once: true });
          try {
            await work(ended.signal);
          } catch (error) {
            if (heartbeatError !== null && !transactionRejected) {
              await Promise.resolve();
            }
            if (transactionRejected) await park();
            throw heartbeatError ?? error;
          } finally {
            stop();
            await beat.pending;
          }
          if (heartbeatError !== null && !transactionRejected) {
            await Promise.resolve();
          }
          if (transactionRejected) await park();
          if (heartbeatError !== null) throw heartbeatError;
          if (ended.signal.aborted) await park();
        },
      };
      return dispose(tx, hold);
    });
  } catch (error) {
    transactionRejected = true;
    ended.abort(error);
    throw error;
  }
}
