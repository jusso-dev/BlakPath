import { TaskBoard, type BoardTask } from '@/components/board/task-board';
import { ForbiddenNotice } from '@/components/errors/forbidden-notice';
import { handlePageError } from '@/lib/http/page-errors';
import { withRequestTenant } from '@/lib/http/tenant-route';
import { listBoardTasks, listTaskAssignees, type TaskAssignee } from '@/domains/tasks';
import { TASK_WRITE } from '@/domains/tasks/permissions';
import { hasAny, subjectFromContext } from '@/lib/permissions/check';
import { requireTenantContext } from '@/lib/tenancy/context';

/**
 * Work board (RSC).
 *
 * Loads the tenant's live tasks inside a DB-verified tenant context and renders
 * the drag-and-drop Kanban board. An expired session or missing organisation
 * redirects; a role without board access sees a 403 state; anything else
 * surfaces as the 500 error page.
 */
export default async function BoardPage() {
  let tasks: BoardTask[];
  let people: TaskAssignee[];
  let canEdit: boolean;
  try {
    ({ tasks, people, canEdit } = await withRequestTenant(async () => {
      const canEdit = hasAny(subjectFromContext(requireTenantContext()), TASK_WRITE);
      const [rows, people] = await Promise.all([
        listBoardTasks(),
        canEdit ? listTaskAssignees() : [],
      ]);
      const tasks = rows.map((row) => ({
        id: row.id,
        title: row.title,
        status: row.status,
        priority: row.priority,
        description: row.description,
        assigneeUserId: row.assigneeUserId,
        assigneeName: row.assigneeName,
        assigneeLeft: row.assigneeLeft,
        dueAt: row.dueAt ? row.dueAt.toISOString() : null,
      }));
      return { tasks, people, canEdit };
    }));
  } catch (error) {
    await handlePageError(error);
    return <ForbiddenNotice title="You do not have access to the work board" />;
  }

  return (
    <div className="mx-auto w-full max-w-6xl px-4 py-8 sm:px-6">
      <h1 className="mb-6 text-2xl font-semibold tracking-tight">Work board</h1>
      <TaskBoard initialTasks={tasks} people={people} canEdit={canEdit} />
    </div>
  );
}
