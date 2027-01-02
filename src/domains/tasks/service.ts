import { and, asc, eq, inArray, isNull, sql } from 'drizzle-orm';
import { z } from 'zod';
import {
  applications,
  membershipRoles,
  memberships,
  rolePermissions,
  tasks,
  users,
} from '@/db/schema';
import { currentScope } from '@/db/tenant-db';
import { expectRow } from '@/db/expect-row';
import { recordAudit } from '@/domains/audit/service';
import { notifyTaskAssigned } from '@/domains/notifications/dispatch';
import { ConcurrencyConflictError } from '@/lib/concurrency/error';
import { requireTenantContext } from '@/lib/tenancy/context';
import { requireAny, subjectFromContext } from '@/lib/permissions/check';
import { AuthorizationError } from '@/lib/permissions/errors';
import { positionBetween, type BoardColumn } from './board';
import { TASK_READ, TASK_WRITE } from './permissions';
import {
  assignTaskSchema,
  createTaskSchema,
  moveTaskSchema,
  updateTaskSchema,
  type AssignTaskInput,
  type CreateTaskInput,
  type MoveTaskInput,
  type UpdateTaskInput,
} from './schemas';

/**
 * Work-board (tasks) service — tenant-scoped, permission-checked, audited.
 *
 * Staff create tasks, assign them, and drag them across columns. Reads require
 * an application-read capability; every mutation requires the ability to work a
 * matter (`application:read-any` or `application:assign`). All state changes go
 * through this file so the tenant guard and the audit trail are never skipped.
 *
 * PRODUCT INVARIANT: a task organises human work. It never scores, ranks or
 * determines a person's Aboriginality; an optional `applicationId` only records
 * which matter the work relates to.
 */

export type TaskRow = typeof tasks.$inferSelect;
type Tx = Parameters<
  Parameters<ReturnType<typeof currentScope>['db']['transaction']>[0]
>[0];

const uuidSchema = z.uuid();

function isUuid(value: string): boolean {
  return uuidSchema.safeParse(value).success;
}

/** Assignee must be an active member of the active tenant who can open the board. */
async function assertCanHoldTask(userId: string): Promise<void> {
  const scope = currentScope();
  const [member] = await scope.db
    .select({ id: memberships.id })
    .from(memberships)
    .innerJoin(membershipRoles, eq(membershipRoles.membershipId, memberships.id))
    .innerJoin(rolePermissions, eq(rolePermissions.roleId, membershipRoles.roleId))
    .where(
      scope.where(
        memberships.organisationId,
        eq(memberships.userId, userId),
        eq(memberships.status, 'active'),
        inArray(rolePermissions.permissionKey, [...TASK_READ]),
      ),
    )
    .limit(1);
  if (!member) throw new AuthorizationError('POLICY_DENIED');
}

/** Application link must point to a live application in the active tenant. */
async function assertTenantApplication(applicationId: string): Promise<void> {
  const scope = currentScope();
  const [app] = await scope.db
    .select({ id: applications.id })
    .from(applications)
    .where(
      scope.where(
        applications.organisationId,
        eq(applications.id, applicationId),
        isNull(applications.deletedAt),
      ),
    )
    .limit(1);
  if (!app) throw new AuthorizationError('POLICY_DENIED');
}

/** Load a single live task within the active tenant, or null. */
async function loadTask(id: string): Promise<TaskRow | null> {
  if (!isUuid(id)) return null;
  const scope = currentScope();
  const rows = await scope.db
    .select()
    .from(tasks)
    .where(scope.where(tasks.organisationId, eq(tasks.id, id), isNull(tasks.deletedAt)))
    .limit(1);
  return scope.assertOwned(rows[0]) ?? null;
}

/** List every live task in the tenant, ordered by column then rank. */
export async function listTasks(): Promise<TaskRow[]> {
  const ctx = requireTenantContext();
  requireAny(subjectFromContext(ctx), TASK_READ);

  const scope = currentScope();
  return scope.db
    .select()
    .from(tasks)
    .where(scope.where(tasks.organisationId, isNull(tasks.deletedAt)))
    .orderBy(asc(tasks.status), asc(tasks.position), asc(tasks.id));
}

/** A board task enriched with its assignee's display name (for the UI). */
export interface BoardTaskView extends TaskRow {
  assigneeName: string | null;
  /** Someone holds it who is no longer an active member. */
  assigneeLeft: boolean;
}

/**
 * List live tasks with the assignee's display name resolved via a left join, so
 * the board can show who holds each card without a second round-trip.
 */
export async function listBoardTasks(): Promise<BoardTaskView[]> {
  const ctx = requireTenantContext();
  requireAny(subjectFromContext(ctx), TASK_READ);

  const scope = currentScope();
  const rows = await scope.db
    .select({
      task: tasks,
      assigneeName: users.name,
      assigneeStatus: memberships.status,
    })
    .from(tasks)
    .leftJoin(
      memberships,
      and(
        eq(memberships.organisationId, scope.organisationId),
        eq(memberships.userId, tasks.assigneeUserId),
      ),
    )
    .leftJoin(users, eq(memberships.userId, users.id))
    .where(scope.where(tasks.organisationId, isNull(tasks.deletedAt)))
    .orderBy(asc(tasks.status), asc(tasks.position), asc(tasks.id));

  return rows.map((r) => ({
    ...r.task,
    assigneeName: r.assigneeName ?? null,
    assigneeLeft: r.task.assigneeUserId !== null && r.assigneeStatus !== 'active',
  }));
}

export interface TaskAssignee {
  userId: string;
  name: string;
}

/** People a task can be given to: active members who can open the board. */
export async function listTaskAssignees(): Promise<TaskAssignee[]> {
  const ctx = requireTenantContext();
  requireAny(subjectFromContext(ctx), TASK_WRITE);

  const scope = currentScope();
  return scope.db
    .selectDistinct({ userId: users.id, name: users.name })
    .from(memberships)
    .innerJoin(users, eq(users.id, memberships.userId))
    .innerJoin(membershipRoles, eq(membershipRoles.membershipId, memberships.id))
    .innerJoin(rolePermissions, eq(rolePermissions.roleId, membershipRoles.roleId))
    .where(
      scope.where(
        memberships.organisationId,
        eq(memberships.status, 'active'),
        inArray(rolePermissions.permissionKey, [...TASK_READ]),
      ),
    )
    .orderBy(asc(users.name), asc(users.id));
}

/** Tell someone a task is now theirs, unless they took it themselves. */
async function tellAssignee(task: TaskRow, previous: string | null): Promise<void> {
  const ctx = requireTenantContext();
  const { assigneeUserId } = task;
  if (!assigneeUserId || assigneeUserId === previous || assigneeUserId === ctx.userId) {
    return;
  }
  await notifyTaskAssigned({
    organisationId: ctx.organisationId,
    correlationId: ctx.correlationId,
    taskId: task.id,
    assigneeUserId,
  });
}

/** The next free position at the bottom of a column (max + 1, or 0 if empty). */
async function nextPositionInColumn(status: BoardColumn): Promise<number> {
  const scope = currentScope();
  const rows = await scope.db
    .select({ max: sql<number | null>`max(${tasks.position})` })
    .from(tasks)
    .where(
      scope.where(
        tasks.organisationId,
        eq(tasks.status, status),
        isNull(tasks.deletedAt),
      ),
    );
  const currentMax = rows[0]?.max ?? null;
  return currentMax === null ? 0 : currentMax + 1;
}

/** Create a task, appended to the bottom of its column. */
export async function createTask(rawInput: CreateTaskInput): Promise<TaskRow> {
  const ctx = requireTenantContext();
  requireAny(subjectFromContext(ctx), TASK_WRITE);

  const input = createTaskSchema.parse(rawInput);
  if (input.assigneeUserId && input.assigneeUserId !== ctx.userId) {
    await assertCanHoldTask(input.assigneeUserId);
  }
  if (input.applicationId) {
    await assertTenantApplication(input.applicationId);
  }
  const status: BoardColumn = 'todo';
  const position = await nextPositionInColumn(status);

  const scope = currentScope();
  const task = await scope.db.transaction(async (tx) => {
    const inserted = await tx
      .insert(tasks)
      .values(
        scope.insertValues({
          title: input.title,
          status,
          position,
          createdByUserId: ctx.userId,
          ...(input.description !== undefined ? { description: input.description } : {}),
          ...(input.priority !== undefined ? { priority: input.priority } : {}),
          ...(input.assigneeUserId !== undefined
            ? { assigneeUserId: input.assigneeUserId }
            : {}),
          ...(input.applicationId !== undefined
            ? { applicationId: input.applicationId }
            : {}),
          ...(input.dueAt !== undefined ? { dueAt: input.dueAt } : {}),
        }),
      )
      .returning();
    const row = expectRow(inserted[0], 'task');

    await recordAudit(
      {
        action: 'task.created',
        resourceType: 'task',
        resourceId: row.id,
        result: 'success',
        after: { data: { title: row.title }, allow: ['title'] },
      },
      tx,
    );

    return row;
  });
  await tellAssignee(task, null);
  return task;
}

/** Lock a live task until the transaction ends, so edits to it take turns. */
async function lockTask(tx: Tx, id: string): Promise<TaskRow> {
  const scope = currentScope();
  const [row] = await tx
    .select()
    .from(tasks)
    .where(scope.where(tasks.organisationId, eq(tasks.id, id), isNull(tasks.deletedAt)))
    .for('update');
  if (!row) throw new AuthorizationError('POLICY_DENIED');
  return row;
}

/**
 * Edit a task's fields. Refused when someone else changed the same field since the
 * person opened it. Whoever it is given to is told.
 */
export async function updateTask(
  id: string,
  rawInput: UpdateTaskInput,
): Promise<TaskRow> {
  const ctx = requireTenantContext();
  requireAny(subjectFromContext(ctx), TASK_WRITE);

  const { expected = {}, ...input } = updateTaskSchema.parse(rawInput);
  const existing = await loadTask(id);
  if (!existing) throw new AuthorizationError('POLICY_DENIED');
  if (input.assigneeUserId && input.assigneeUserId !== ctx.userId) {
    await assertCanHoldTask(input.assigneeUserId);
  }
  if (input.applicationId) {
    await assertTenantApplication(input.applicationId);
  }

  const scope = currentScope();
  const { task, previous } = await scope.db.transaction(async (tx) => {
    const current = await lockTask(tx, id);
    const same = (a: unknown, b: unknown) =>
      a instanceof Date && b instanceof Date ? a.getTime() === b.getTime() : a === b;
    const seen = Object.entries(expected) as Array<[keyof typeof expected, unknown]>;
    if (
      seen.some(([field, value]) => value !== undefined && !same(value, current[field]))
    ) {
      throw new ConcurrencyConflictError(
        'Someone else changed this task after you opened it.',
      );
    }
    const updated = await tx
      .update(tasks)
      .set({
        ...(input.title !== undefined ? { title: input.title } : {}),
        ...(input.description !== undefined
          ? { description: input.description || null }
          : {}),
        ...(input.priority !== undefined ? { priority: input.priority } : {}),
        ...(input.assigneeUserId !== undefined
          ? { assigneeUserId: input.assigneeUserId }
          : {}),
        ...(input.applicationId !== undefined
          ? { applicationId: input.applicationId }
          : {}),
        ...(input.dueAt !== undefined ? { dueAt: input.dueAt } : {}),
      })
      .where(scope.where(tasks.organisationId, eq(tasks.id, id)))
      .returning();
    const row = expectRow(updated[0], 'task');

    await recordAudit(
      {
        action: 'task.updated',
        resourceType: 'task',
        resourceId: id,
        result: 'success',
        after: {
          data: { title: row.title, assigneeUserId: row.assigneeUserId },
          allow: ['title', 'assigneeUserId'],
        },
      },
      tx,
    );

    return { task: row, previous: current.assigneeUserId };
  });
  await tellAssignee(task, previous);
  return task;
}

/** Assign a task to someone, or clear the assignee with `null`. */
export async function assignTask(
  id: string,
  rawInput: AssignTaskInput,
): Promise<TaskRow> {
  const ctx = requireTenantContext();
  requireAny(subjectFromContext(ctx), TASK_WRITE);

  const input = assignTaskSchema.parse(rawInput);
  const existing = await loadTask(id);
  if (!existing) throw new AuthorizationError('POLICY_DENIED');
  if (input.assigneeUserId && input.assigneeUserId !== ctx.userId) {
    await assertCanHoldTask(input.assigneeUserId);
  }

  const scope = currentScope();
  const { task, previous } = await scope.db.transaction(async (tx) => {
    const current = await lockTask(tx, id);
    const updated = await tx
      .update(tasks)
      .set({ assigneeUserId: input.assigneeUserId })
      .where(scope.where(tasks.organisationId, eq(tasks.id, id)))
      .returning();
    const row = expectRow(updated[0], 'task');

    await recordAudit(
      {
        action: 'task.assigned',
        resourceType: 'task',
        resourceId: id,
        result: 'success',
        after: {
          data: { assigneeUserId: input.assigneeUserId },
          allow: ['assigneeUserId'],
        },
      },
      tx,
    );

    return { task: row, previous: current.assigneeUserId };
  });
  await tellAssignee(task, previous);
  return task;
}

/** Read one live task's position within the tenant, or undefined. */
async function positionOf(id: string, status: BoardColumn): Promise<number | undefined> {
  const scope = currentScope();
  const rows = await scope.db
    .select({ position: tasks.position })
    .from(tasks)
    .where(
      scope.where(
        tasks.organisationId,
        eq(tasks.id, id),
        eq(tasks.status, status),
        isNull(tasks.deletedAt),
      ),
    )
    .limit(1);
  return rows[0]?.position;
}

/**
 * Move a task to a column and slot it between its dropped neighbours. Neighbour
 * positions are read from the TARGET column within this tenant, so a stale or
 * cross-column id simply contributes no bound.
 */
export async function moveTask(id: string, rawInput: MoveTaskInput): Promise<TaskRow> {
  const ctx = requireTenantContext();
  requireAny(subjectFromContext(ctx), TASK_WRITE);

  const input = moveTaskSchema.parse(rawInput);
  const existing = await loadTask(id);
  if (!existing) throw new AuthorizationError('POLICY_DENIED');

  const before = input.beforeId
    ? await positionOf(input.beforeId, input.status)
    : undefined;
  const after = input.afterId ? await positionOf(input.afterId, input.status) : undefined;
  const position = positionBetween(before, after);

  const scope = currentScope();
  return scope.db.transaction(async (tx) => {
    await lockTask(tx, id);
    const updated = await tx
      .update(tasks)
      .set({ status: input.status, position })
      .where(scope.where(tasks.organisationId, eq(tasks.id, id)))
      .returning();
    const row = expectRow(updated[0], 'task');

    await recordAudit(
      {
        action: 'task.moved',
        resourceType: 'task',
        resourceId: id,
        result: 'success',
        after: { data: { status: input.status }, allow: ['status'] },
      },
      tx,
    );

    return row;
  });
}

/** Mark a task done. */
export async function completeTask(id: string): Promise<TaskRow> {
  const ctx = requireTenantContext();
  requireAny(subjectFromContext(ctx), TASK_WRITE);

  const existing = await loadTask(id);
  if (!existing) throw new AuthorizationError('POLICY_DENIED');

  const scope = currentScope();
  return scope.db.transaction(async (tx) => {
    await lockTask(tx, id);
    const updated = await tx
      .update(tasks)
      .set({ status: 'done' })
      .where(scope.where(tasks.organisationId, eq(tasks.id, id)))
      .returning();
    const row = expectRow(updated[0], 'task');

    await recordAudit(
      {
        action: 'task.completed',
        resourceType: 'task',
        resourceId: id,
        result: 'success',
      },
      tx,
    );

    return row;
  });
}

/** Soft-delete a task (removes it from the board; the row is retained). */
export async function deleteTask(id: string): Promise<void> {
  const ctx = requireTenantContext();
  requireAny(subjectFromContext(ctx), TASK_WRITE);

  const existing = await loadTask(id);
  if (!existing) throw new AuthorizationError('POLICY_DENIED');

  const scope = currentScope();
  await scope.db.transaction(async (tx) => {
    await lockTask(tx, id);
    await tx
      .update(tasks)
      .set({ deletedAt: new Date() })
      .where(scope.where(tasks.organisationId, eq(tasks.id, id)));

    await recordAudit(
      {
        action: 'task.deleted',
        resourceType: 'task',
        resourceId: id,
        result: 'success',
      },
      tx,
    );
  });
}
