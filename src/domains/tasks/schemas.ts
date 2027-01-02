import { z } from 'zod';
import { BOARD_COLUMNS, BOARD_PRIORITIES } from './board';

/** Input validation for the work-board (tasks) domain (zod v4). */

/** Create a task. Only a title is required; everything else is optional. */
export const createTaskSchema = z.object({
  title: z.string().trim().min(1).max(200),
  description: z.string().trim().max(5000).optional(),
  priority: z.enum(BOARD_PRIORITIES).optional(),
  assigneeUserId: z.uuid().optional(),
  applicationId: z.uuid().optional(),
  dueAt: z.coerce.date().optional(),
});
export type CreateTaskInput = z.input<typeof createTaskSchema>;

/** Edit a task. Whatever is left out stays as it is. */
export const updateTaskSchema = z
  .object({
    title: z.string().trim().min(1).max(200).optional(),
    description: z.string().trim().max(5000).optional(),
    priority: z.enum(BOARD_PRIORITIES).optional(),
    /** Null leaves the task with nobody. */
    assigneeUserId: z.uuid().nullable().optional(),
    applicationId: z.uuid().optional(),
    /** Null takes the due date off. */
    dueAt: z.coerce.date().nullable().optional(),
    /**
     * What the person saw before editing. If any of these no longer holds, someone
     * else changed it and the update is refused.
     */
    expected: z
      .object({
        title: z.string().optional(),
        description: z.string().nullable().optional(),
        priority: z.enum(BOARD_PRIORITIES).optional(),
        assigneeUserId: z.uuid().nullable().optional(),
        dueAt: z.coerce.date().nullable().optional(),
      })
      .optional(),
  })
  .refine(
    ({ expected: _expected, ...fields }) =>
      Object.values(fields).some((field) => field !== undefined),
    { message: 'Provide at least one field to update.' },
  );
export type UpdateTaskInput = z.input<typeof updateTaskSchema>;

/** Assign (or clear, with null) a task's assignee. */
export const assignTaskSchema = z.object({
  assigneeUserId: z.uuid().nullable(),
});
export type AssignTaskInput = z.input<typeof assignTaskSchema>;

/**
 * Move a task to a column, optionally between two neighbours already in that
 * column. `beforeId`/`afterId` identify the cards the drop landed between.
 */
export const moveTaskSchema = z.object({
  status: z.enum(BOARD_COLUMNS),
  beforeId: z.uuid().optional(),
  afterId: z.uuid().optional(),
});
export type MoveTaskInput = z.input<typeof moveTaskSchema>;
