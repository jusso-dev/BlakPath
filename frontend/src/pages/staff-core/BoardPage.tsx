import { useEffect } from 'react';
import { TaskBoard, type BoardTask } from '@/components/board/task-board';
import { ErrorPanel } from '@/components/errors/error-panel';
import { ForbiddenNotice } from '@/components/errors/forbidden-notice';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import { Button } from '@/components/ui/button';
import { usePageData } from '@/lib/api';

export interface BoardPageData {
  tasks: BoardTask[];
}

/**
 * Staff Kanban work board.
 *
 * Loads live tasks from `/api/page-data/board` and renders the drag-and-drop
 * board. A role without board access sees a 403 state.
 */
export function BoardPage() {
  const { data, loading, error, reload } =
    usePageData<BoardPageData>('/api/page-data/board');

  useEffect(() => {
    document.title = 'Work board — BlakPath';
  }, []);

  if (loading && !data) {
    return <PageSkeleton />;
  }

  if (error) {
    if (error.kind === 'forbidden') {
      return <ForbiddenNotice title="You do not have access to the work board" />;
    }

    return (
      <ErrorPanel
        status={error.status > 0 ? `Error ${error.status}` : 'Connection error'}
        title="We could not load the work board"
        actions={
          <Button type="button" onClick={reload}>
            Try again
          </Button>
        }
      >
        <p>{error.message}</p>
      </ErrorPanel>
    );
  }

  if (!data) return null;

  return (
    <div className="mx-auto w-full max-w-6xl px-4 py-8 sm:px-6">
      <h1 className="mb-6 text-2xl font-semibold tracking-tight">Work board</h1>
      <TaskBoard initialTasks={data.tasks} />
    </div>
  );
}

export default BoardPage;
