import { randomUUID } from 'node:crypto';
import { eq } from 'drizzle-orm';
import { afterAll, beforeAll, beforeEach, describe, expect, it } from 'vitest';
import type { TenantContext } from '@/lib/tenancy/context';

/** The work board. Skipped unless RUN_INTEGRATION=true. */
const integration = process.env.RUN_INTEGRATION === 'true' ? describe : describe.skip;

integration('the work board', () => {
  let organisationId: string;
  let me: string;
  let close: (() => Promise<void>) | undefined;

  async function load() {
    const client = await import('@/db/client');
    close = () => client.sqlClient.end({ timeout: 5 });
    return {
      db: client.db,
      schema: await import('@/db/schema'),
      tenancy: await import('@/lib/tenancy/context'),
      tasks: await import('@/domains/tasks'),
    };
  }
  let runtime: Awaited<ReturnType<typeof load>>;

  const run = <T>(work: () => Promise<T>, permissions = ['application:read-any']) =>
    runtime.tenancy.runWithTenantContext(
      {
        organisationId,
        userId: me,
        membershipId: randomUUID(),
        permissions: new Set(permissions),
        roles: ['integration-tester'],
        sessionId: randomUUID(),
        correlationId: randomUUID(),
        requestId: randomUUID(),
      } as unknown as TenantContext,
      work,
    );
  async function member(name: string, permissionKey: string) {
    const { schema, db } = runtime;
    const [id, membershipId, roleId] = [randomUUID(), randomUUID(), randomUUID()];
    await db.insert(schema.users).values({
      id,
      name,
      email: `board-${id.slice(0, 8)}@example.test`,
      emailVerified: true,
    });
    await db
      .insert(schema.memberships)
      .values({ id: membershipId, organisationId, userId: id, status: 'active' });
    await db.insert(schema.roles).values({
      id: roleId,
      organisationId,
      slug: `role-${roleId.slice(0, 8)}`,
      name: 'Role',
      isSystem: false,
    });
    await db.insert(schema.rolePermissions).values({ roleId, permissionKey });
    await db.insert(schema.membershipRoles).values({ membershipId, roleId });
    return id;
  }
  const leave = (userId: string) =>
    runtime.db
      .update(runtime.schema.memberships)
      .set({ status: 'revoked' })
      .where(eq(runtime.schema.memberships.userId, userId));
  const add = (title: string) => run(() => runtime.tasks.createTask({ title }));
  const update = (id: string, input: Parameters<typeof runtime.tasks.updateTask>[1]) =>
    run(() => runtime.tasks.updateTask(id, input));

  beforeAll(async () => {
    runtime = await load();
  });
  beforeEach(async () => {
    organisationId = randomUUID();
    await runtime.db.insert(runtime.schema.organisations).values({
      id: organisationId,
      legalName: 'Work Board Organisation',
      slug: `board-${organisationId.slice(0, 8)}`,
      status: 'active',
    });
    me = await member('Me', 'application:read-any');
  });
  afterAll(async () => close?.());

  it('gives a task to someone who can open the board, and tells them once', async () => {
    const { schema, db, tasks } = runtime;
    const worker = await member('Worker', 'application:read-assigned');
    const applicant = await member('Applicant', 'application:read-own');
    const left = await member('Left', 'application:read-any');
    await leave(left);
    expect((await run(() => tasks.listTaskAssignees())).map(({ name }) => name)).toEqual([
      'Me',
      'Worker',
    ]);

    const { id } = await add('Ring the family');
    for (const assigneeUserId of [applicant, left]) {
      await expect(update(id, { assigneeUserId })).rejects.toMatchObject({
        code: 'POLICY_DENIED',
      });
    }
    await update(id, { assigneeUserId: worker });
    await update(id, { assigneeUserId: worker, title: 'Ring the family today' });
    await update(id, { assigneeUserId: me });
    const told = await db
      .select()
      .from(schema.notifications)
      .where(eq(schema.notifications.organisationId, organisationId));
    expect(told.map(({ userId, type }) => [userId, type])).toEqual([
      [worker, 'task.assigned'],
    ]);
    expect(`${told[0]?.title} ${told[0]?.body}`).not.toContain('family');
  });

  it('shows when whoever holds a task has left', async () => {
    const worker = await member('Worker', 'application:read-assigned');
    const { id } = await add('Scan the letters');
    await add('Nobody yet');
    await update(id, { assigneeUserId: worker });
    await leave(worker);
    const board = await run(() => runtime.tasks.listBoardTasks());
    expect(board.map((t) => [t.title, t.assigneeName, t.assigneeLeft])).toEqual([
      ['Scan the letters', 'Worker', true],
      ['Nobody yet', null, false],
    ]);
  });

  it('refuses a change to something a colleague changed first', async () => {
    const { id } = await add('First');
    const dueAt = new Date('2027-02-01T06:00:00.000Z');
    await update(id, { title: 'Second', dueAt, description: 'Notes' });
    await expect(
      update(id, { title: 'Mine', expected: { title: 'First' } }),
    ).rejects.toMatchObject({ code: 'CONCURRENCY_CONFLICT' });
    const cleared = await update(id, {
      dueAt: null,
      description: '',
      expected: { dueAt: dueAt.toISOString(), description: 'Notes' },
    });
    expect(cleared).toMatchObject({ title: 'Second', dueAt: null, description: null });

    await run(() => runtime.tasks.deleteTask(id));
    await expect(update(id, { title: 'Back' })).rejects.toMatchObject({
      code: 'POLICY_DENIED',
    });
  });
});
