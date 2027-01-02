import { setTimeout as sleep } from 'node:timers/promises';
import { describe, expect, it } from 'vitest';
import { withDisposalLock } from '@/domains/retention/disposal-lock';

describe('withDisposalLock heartbeat abort', () => {
  it('aborts in-flight storage deletion and stops later targets when heartbeat fails', async () => {
    let executeCalls = 0;
    let firstAborted = false;
    let secondStarted = false;

    const fakeDb = {
      async transaction<T>(fn: (tx: unknown) => Promise<T>): Promise<T> {
        const tx = {
          async execute() {
            executeCalls += 1;
            // First execute is pg_advisory_xact_lock; second is the heartbeat SELECT 1.
            if (executeCalls >= 2) {
              throw new Error('database session lost');
            }
            return [];
          },
        };
        return fn(tx);
      },
    };

    await expect(
      withDisposalLock(
        fakeDb as never,
        '018f0000-0000-7000-8000-000000000001',
        async (_tx, hold) => {
          await hold.during(async (signal) => {
            try {
              await sleep(2_000, undefined, { signal });
            } finally {
              firstAborted = signal.aborted;
            }
          });
          await hold.during(async () => {
            secondStarted = true;
          });
        },
        15,
      ),
    ).rejects.toThrow('database session lost');

    expect(firstAborted).toBe(true);
    expect(secondStarted).toBe(false);
  });
});
