import { createServer, type Server, type Socket } from 'node:net';
import { afterAll, beforeAll, describe, expect, it } from 'vitest';
import { QUEUE_WAIT_MS, REDIS_LIMIT_WAIT_MS, withinDeadline } from '@/lib/deadline';

/**
 * Redis accepts the connection and never answers, as in a failover. The shared
 * client waits forever by design (BullMQ needs that), so each caller must stop
 * waiting and take its own safe path.
 */
const ID = '00000000-0000-4000-8000-000000000001';

describe('when Redis stops answering', () => {
  const sockets = new Set<Socket>();
  let server: Server;
  const previousUrl = process.env.REDIS_URL;

  beforeAll(async () => {
    server = createServer((socket) => {
      sockets.add(socket);
      socket.on('error', () => undefined);
      socket.on('close', () => sockets.delete(socket));
    });
    await new Promise<void>((resolve) => {
      server.listen(0, '127.0.0.1', resolve);
    });
    const address = server.address();
    if (!address || typeof address === 'string') throw new Error('No test port.');
    process.env.REDIS_URL = `redis://127.0.0.1:${address.port}`;
    const { __resetEnvCache } = await import('@/lib/env');
    __resetEnvCache();
  });

  afterAll(async () => {
    const { redis } = await import('@/lib/redis');
    redis.disconnect();
    for (const socket of sockets) socket.destroy();
    await new Promise((resolve) => server.close(resolve));
    process.env.REDIS_URL = previousUrl;
  });

  /** Resolve `work`, and require it to have stopped waiting near `limitMs`. */
  async function settlesBy<T>(limitMs: number, work: () => Promise<T>): Promise<T> {
    const startedAt = performance.now();
    const result = await work();
    const waited = performance.now() - startedAt;
    expect(waited).toBeGreaterThan(limitMs * 0.9);
    expect(waited).toBeLessThan(limitMs * 2);
    return result;
  }

  it('really does leave a plain command waiting', async () => {
    const { redis } = await import('@/lib/redis');
    await expect(withinDeadline(redis.get('probe'), 300)).rejects.toThrow(/No answer/);
  });

  it('refuses requests instead of holding them open', async () => {
    const { REQUEST_LIMITS, limitIp } = await import('@/lib/http/request-limits');
    const response = await settlesBy(REDIS_LIMIT_WAIT_MS, () =>
      limitIp(REQUEST_LIMITS.publicFormPost, '203.0.113.9'),
    );
    expect(response?.status).toBe(429);
  });

  it('refuses sign-in and auth requests', async () => {
    const { decideSignIn } = await import('@/lib/auth/sign-in-guard');
    const { createAuthRateLimitStorage } = await import('@/lib/auth/rate-limit-storage');
    const [signIn, auth] = await settlesBy(REDIS_LIMIT_WAIT_MS, () =>
      Promise.all([
        decideSignIn('person@example.test'),
        createAuthRateLimitStorage().consume('sign-in', { window: 60, max: 5 }),
      ]),
    );
    expect(signIn.action).toBe('lock');
    expect(auth.allowed).toBe(false);
  });

  it('refuses MCP calls and falls back to local counting for certificates', async () => {
    const { consumeMcpRateLimit, McpRateLimitError } =
      await import('@/domains/mcp/rate-limit');
    const { allowCertificateLookup } =
      await import('@/domains/certificates/verify-limit');
    const [mcp, lookup] = await settlesBy(REDIS_LIMIT_WAIT_MS, () =>
      Promise.all([
        consumeMcpRateLimit(ID, ID).catch((error: unknown) => error),
        allowCertificateLookup('203.0.113.9'),
      ]),
    );
    expect(mcp).toBeInstanceOf(McpRateLimitError);
    expect(lookup).toBe(true);
  });

  it('gives up on queueing a job or a password reset', async () => {
    const { addJob, QueueName } = await import('@/lib/queues');
    const { enqueuePasswordResetEmail } = await import('@/lib/auth/reset-queue');
    const results = await settlesBy(QUEUE_WAIT_MS, () =>
      Promise.allSettled([
        addJob(QueueName.Email, 'send', { organisationId: ID, correlationId: ID }),
        enqueuePasswordResetEmail({
          to: 'person@example.test',
          name: 'Person',
          url: 'https://example.test/reset',
        }),
      ]),
    );
    expect(results.map((result) => result.status)).toEqual(['rejected', 'rejected']);
  }, 15_000);
});
