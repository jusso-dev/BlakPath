import { setTimeout as sleep } from 'node:timers/promises';
import { sql } from 'drizzle-orm';
import { afterAll, beforeAll, describe, expect, it } from 'vitest';

/**
 * Real Postgres sessions: the disposal lock must outlast a slow file deletion,
 * and losing the session must cancel the deletion. Skipped unless
 * RUN_INTEGRATION=true.
 */
const integration =
  process.env.RUN_INTEGRATION === 'true' ? describe.sequential : describe.skip;

async function loadRuntime() {
  const [client, lock] = await Promise.all([
    import('@/db/client'),
    import('@/domains/retention/disposal-lock'),
  ]);
  return { ...client, ...lock };
}

integration('disposal lock during slow work', () => {
  let runtime: Awaited<ReturnType<typeof loadRuntime>>;

  beforeAll(async () => {
    runtime = await loadRuntime();
  });

  afterAll(async () => {
    await runtime?.sqlClient.end({ timeout: 5 });
  });

  it('keeps the lock when one deletion outlasts the idle limit', async () => {
    const organisationId = crypto.randomUUID();
    let order = '';
    let protection: Promise<void> | undefined;
    await runtime.withDisposalLock(
      runtime.db,
      organisationId,
      async (tx, hold) => {
        await tx.execute(sql`set local idle_in_transaction_session_timeout = '1500ms'`);
        await hold.during(async () => {
          protection = runtime.db.transaction(async (other) => {
            await runtime.lockAgainstDisposal(other, organisationId);
            order += 'protected';
          });
          await sleep(4_000);
          order += 'deleted,';
        });
      },
      200,
    );
    await protection;
    expect(order).toBe('deleted,protected');
  });

  it('cancels the deletion at once when the session is lost', async () => {
    let cancelled = false;
    let carriedOn = false;
    const disposal = runtime.withDisposalLock(
      runtime.db,
      crypto.randomUUID(),
      async (tx, hold) => {
        const [row] = (await tx.execute(
          sql`select pg_backend_pid() as pid`,
        )) as unknown as Array<{ pid: number }>;
        await hold.during(async (signal) => {
          await runtime.db.execute(sql`select pg_terminate_backend(${row?.pid ?? 0})`);
          try {
            await sleep(20_000, undefined, { signal });
          } finally {
            cancelled = signal.aborted;
          }
        });
        carriedOn = true;
      },
      50,
    );
    await expect(disposal).rejects.toThrow();
    // Long enough for a stray heartbeat or rollback to surface as an uncaught error.
    await sleep(500);
    expect({ cancelled, carriedOn }).toEqual({ cancelled: true, carriedOn: false });
  });

  it('rolls back and frees the lock when the deletion itself fails', async () => {
    const organisationId = crypto.randomUUID();
    await expect(
      runtime.withDisposalLock(runtime.db, organisationId, (_tx, hold) =>
        hold.during(async () => {
          throw new Error('storage refused');
        }),
      ),
    ).rejects.toThrow('storage refused');
    await runtime.db.transaction((tx) => runtime.lockAgainstDisposal(tx, organisationId));
  });
});
