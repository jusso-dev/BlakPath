import { randomUUID } from 'node:crypto';
import { eq, sql } from 'drizzle-orm';
import { afterAll, beforeAll, describe, expect, it, vi } from 'vitest';

/**
 * The operator command's work against real Postgres: a dry run changes nothing,
 * applying seals and re-counts, and an edit made during a batch survives.
 * Skipped unless RUN_INTEGRATION=true.
 */
const integration =
  process.env.RUN_INTEGRATION === 'true' ? describe.sequential : describe.skip;

async function loadRuntime() {
  const [client, schema, operator, fields, keys] = await Promise.all([
    import('@/db/client'),
    import('@/db/schema'),
    import('@/lib/encryption/backfill-operator'),
    import('@/lib/encryption/tenant-fields'),
    import('@/domains/organisation-keys'),
  ]);
  return { ...client, schema, ...operator, fields, keys };
}

type Runtime = Awaited<ReturnType<typeof loadRuntime>>;
type Status = 'active' | 'suspended';

integration('encryption backfill command', () => {
  let runtime: Runtime;
  const created: string[] = [];

  beforeAll(async () => {
    runtime = await loadRuntime();
  });

  afterAll(async () => {
    for (const id of created) {
      await runtime.db
        .delete(runtime.schema.organisations)
        .where(eq(runtime.schema.organisations.id, id));
    }
    await runtime?.sqlClient.end({ timeout: 5 });
  });

  /** An organisation with one person record whose notes were never sealed. */
  async function legacyClient(status: Status = 'active') {
    const { db, schema, keys } = runtime;
    const organisationId = randomUUID();
    const clientId = randomUUID();
    created.push(organisationId);
    await db.insert(schema.organisations).values({
      id: organisationId,
      legalName: 'Backfill Fixture Organisation',
      slug: `backfill-${organisationId.slice(0, 8)}`,
      status: 'active',
    });
    await keys.ensureOrganisationKey(organisationId);
    await db.insert(schema.clients).values({
      id: clientId,
      organisationId,
      displayName: 'Fixture client',
      notes: 'legacy plaintext note',
    });
    if (status !== 'active') {
      await db
        .update(schema.organisations)
        .set({ status })
        .where(eq(schema.organisations.id, organisationId));
    }
    return { organisationId, clientId };
  }

  async function storedNotes(clientId: string) {
    const [row] = await runtime.db
      .select()
      .from(runtime.schema.clients)
      .where(eq(runtime.schema.clients.id, clientId));
    if (!row) throw new Error('client missing');
    return row;
  }

  it('counts without changing anything, then seals and counts again', async () => {
    const { organisationId, clientId } = await legacyClient();

    const [dryRun] = await runtime.backfillOrganisations({
      apply: false,
      organisationId,
    });
    expect(dryRun).toEqual({
      organisationId,
      outcome: 'pending',
      rowsSealed: 0,
      unsealed: { 'clients.notes': 1 },
    });
    expect(runtime.hasUnsealedValues(dryRun ? [dryRun] : [])).toBe(true);
    expect((await storedNotes(clientId)).notes).toBe('legacy plaintext note');

    const [applied] = await runtime.backfillOrganisations({
      apply: true,
      organisationId,
    });
    expect(applied).toEqual({
      organisationId,
      outcome: 'sealed',
      rowsSealed: 1,
      unsealed: {},
    });
    const row = await storedNotes(clientId);
    expect(row.notes).not.toContain('legacy plaintext note');
    const [opened] = await runtime.fields.openClientRows(organisationId, [row]);
    expect(opened?.notes).toBe('legacy plaintext note');

    const again = await runtime.backfillOrganisations({ apply: true, organisationId });
    expect(again.map((report) => report.outcome)).toEqual(['clean']);
    expect(runtime.hasUnsealedValues(again)).toBe(false);
  });

  it('reports a suspended organisation but leaves its records alone', async () => {
    const { organisationId, clientId } = await legacyClient('suspended');
    const reports = await runtime.backfillOrganisations({ apply: true, organisationId });
    expect(reports[0]).toMatchObject({
      outcome: 'not_operational',
      unsealed: { 'clients.notes': 1 },
    });
    expect(runtime.hasUnsealedValues(reports)).toBe(true);
    expect((await storedNotes(clientId)).notes).toBe('legacy plaintext note');
  });

  it('refuses an unknown organisation', async () => {
    await expect(
      runtime.backfillOrganisations({ apply: true, organisationId: randomUUID() }),
    ).rejects.toThrow('No organisation has that id.');
  });

  it('keeps an edit that lands while the batch is running', async () => {
    const { db, schema } = runtime;
    const { organisationId, clientId } = await legacyClient();
    let run: ReturnType<Runtime['backfillOrganisations']> | undefined;
    await db.transaction(async (tx) => {
      const [self] = (await tx.execute(
        sql`select pg_backend_pid() as pid`,
      )) as unknown as Array<{ pid: number }>;
      await tx
        .update(schema.clients)
        .set({ notes: 'edited by staff' })
        .where(eq(schema.clients.id, clientId));
      run = runtime.backfillOrganisations({ apply: true, organisationId });
      // Commit only once the backfill is waiting on this row.
      await vi.waitUntil(
        async () => {
          const rows = (await db.execute(
            sql`select 1 from pg_stat_activity where ${self?.pid ?? 0} = any(pg_blocking_pids(pid))`,
          )) as unknown as readonly unknown[];
          return rows.length > 0;
        },
        { timeout: 20_000, interval: 50 },
      );
    });
    expect((await run)?.[0]?.outcome).toBe('sealed');
    const [opened] = await runtime.fields.openClientRows(organisationId, [
      await storedNotes(clientId),
    ]);
    expect(opened?.notes).toBe('edited by staff');
  });
});
