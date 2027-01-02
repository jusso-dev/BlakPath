'use client';

import { useEffect, useMemo, useState } from 'react';
import {
  DndContext,
  KeyboardSensor,
  PointerSensor,
  closestCorners,
  useDroppable,
  useSensor,
  useSensors,
  type Announcements,
  type DragEndEvent,
} from '@dnd-kit/core';
import {
  SortableContext,
  sortableKeyboardCoordinates,
  useSortable,
  verticalListSortingStrategy,
} from '@dnd-kit/sortable';
import { CSS } from '@dnd-kit/utilities';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { useHydrated } from '@/lib/hooks/use-hydrated';
import {
  formatDue,
  PRIORITY_LABELS,
  TaskEditor,
  type TaskFields,
  type TaskPerson,
} from '@/components/board/task-editor';
import {
  BOARD_COLUMNS,
  dropCard,
  isDoneColumn,
  type BoardColumn,
  type BoardPriority,
} from '@/domains/tasks/board';
import { cn } from '@/lib/utils';

/**
 * The Kanban work board.
 *
 * Cards are draggable within and between the four columns. A drop optimistically
 * updates local state and POSTs the move to the API with the destination
 * neighbours; if the request fails the board reverts to its previous state.
 *
 * PRODUCT INVARIANT: this board organises human work only. Moving a card to
 * `done` marks a task finished — it never scores or determines a person.
 */

export interface BoardTask extends TaskFields {
  id: string;
  status: BoardColumn;
  assigneeName: string | null;
  /** Whoever holds it is no longer an active member. */
  assigneeLeft: boolean;
}

/** A task as the API returns it, without anyone's name. */
type SavedTask = TaskFields & { id: string; status: BoardColumn };

const COLUMN_LABELS: Record<BoardColumn, string> = {
  todo: 'To do',
  in_progress: 'In progress',
  blocked: 'Blocked',
  done: 'Done',
};

/** Priority chip styling. Colour is never the only signal — the label names it. */
const PRIORITY_CHIP: Record<BoardPriority, string> = {
  low: 'bg-muted text-muted-foreground',
  normal: 'bg-primary/10 text-primary',
  high: 'bg-primary/20 text-primary',
  urgent: 'bg-primary text-primary-foreground',
};

/** Who holds a task, saying so when they have left. */
function holder(task: BoardTask): string {
  const name = task.assigneeName ?? 'Someone';
  return task.assigneeLeft ? `${name} (no longer has access)` : name;
}

function isOverdue(task: BoardTask): boolean {
  return (
    task.dueAt !== null &&
    !isDoneColumn(task.status) &&
    new Date(task.dueAt).getTime() < Date.now()
  );
}

type OpenCards = ReadonlyMap<string, BoardColumn>;

const editButtonId = (taskId: string) => `edit-task-${taskId}`;
const columnHeadingId = (status: BoardColumn) => `board-column-${status}`;

/** What a card needs from the board. */
interface CardActions {
  canEdit: boolean;
  people: readonly TaskPerson[];
  /** Open cards, with the column each was in when it was opened. */
  editing: OpenCards;
  onEdit: (task: BoardTask) => void;
  onCancel: (taskId: string) => void;
  onMove: (taskId: string, status: BoardColumn) => void;
  onRefused: () => Promise<void>;
  onSaved: (taskId: string, fields: TaskFields) => void;
  onDeleted: (taskId: string) => void;
}

function TaskCard({ task, actions }: { task: BoardTask; actions: CardActions }) {
  const { canEdit, people, onEdit, onMove } = actions;
  const editing = actions.editing.has(task.id);
  const hydrated = useHydrated();
  const { attributes, listeners, setNodeRef, transform, transition, isDragging } =
    useSortable({ id: task.id, disabled: !canEdit || editing });
  const moveId = `move-task-${task.id}`;
  // The server and the browser can disagree about the time, so wait for the browser.
  const overdue = hydrated && isOverdue(task);

  if (editing) {
    return (
      <li
        ref={setNodeRef}
        className="border-border bg-surface rounded-md border p-3 text-left shadow-sm"
      >
        <TaskEditor
          taskId={task.id}
          saved={task}
          people={people}
          holderName={holder(task)}
          onRefused={actions.onRefused}
          onSaved={(fields) => actions.onSaved(task.id, fields)}
          onDeleted={() => actions.onDeleted(task.id)}
          onCancel={() => actions.onCancel(task.id)}
        />
      </li>
    );
  }

  return (
    <li
      ref={setNodeRef}
      style={{ transform: CSS.Transform.toString(transform), transition }}
      className={cn(
        'border-border bg-surface flex flex-col gap-2 rounded-md border p-3 text-left shadow-sm',
        isDragging && 'opacity-60',
      )}
    >
      <div
        {...(canEdit ? { ...attributes, ...listeners } : {})}
        className={cn(
          'focus-visible:ring-ring focus-visible:ring-offset-background rounded-sm focus-visible:ring-2 focus-visible:ring-offset-2 focus-visible:outline-none',
          canEdit && 'cursor-grab active:cursor-grabbing',
        )}
      >
        <p className="text-primary text-sm font-medium">{task.title}</p>
        <div className="mt-2 flex flex-wrap items-center gap-2">
          <span
            className={cn(
              'rounded-full px-2 py-0.5 text-xs font-medium',
              PRIORITY_CHIP[task.priority],
            )}
          >
            {PRIORITY_LABELS[task.priority]}
          </span>
          {task.assigneeUserId ? (
            <span
              className={cn(
                'text-xs',
                task.assigneeLeft
                  ? 'text-destructive font-medium'
                  : 'text-muted-foreground',
              )}
            >
              {holder(task)}
            </span>
          ) : null}
          {task.dueAt ? (
            <span
              className={cn(
                'text-xs',
                overdue ? 'text-destructive font-medium' : 'text-muted-foreground',
              )}
            >
              {overdue ? 'Overdue, was due' : 'Due'} {formatDue(task.dueAt)}
            </span>
          ) : null}
        </div>
        {task.description ? (
          <p className="text-muted-foreground mt-2 line-clamp-3 text-xs break-words whitespace-pre-wrap">
            {task.description}
          </p>
        ) : null}
      </div>
      {canEdit ? (
        <div className="flex items-center gap-2">
          <Label htmlFor={moveId} className="sr-only">
            Move {task.title} to
          </Label>
          <select
            id={moveId}
            value={task.status}
            onChange={(event) => onMove(task.id, event.target.value as BoardColumn)}
            className="border-input bg-surface text-foreground h-9 min-w-0 flex-1 rounded-md border px-2 text-sm"
          >
            {BOARD_COLUMNS.map((status) => (
              <option key={status} value={status}>
                {COLUMN_LABELS[status]}
              </option>
            ))}
          </select>
          <Button
            type="button"
            size="sm"
            variant="outline"
            disabled={!hydrated}
            aria-label={`Edit ${task.title}`}
            id={editButtonId(task.id)}
            onClick={() => onEdit(task)}
          >
            Edit
          </Button>
        </div>
      ) : null}
    </li>
  );
}

function Column({
  status,
  tasks,
  actions,
}: {
  status: BoardColumn;
  tasks: BoardTask[];
  actions: CardActions;
}) {
  const { setNodeRef, isOver } = useDroppable({ id: status });

  return (
    <section
      ref={setNodeRef}
      aria-label={COLUMN_LABELS[status]}
      className={cn(
        'border-border bg-muted/30 flex min-w-64 flex-1 flex-col gap-3 rounded-lg border p-3 transition-colors',
        isOver && 'bg-status-info-surface ring-status-info ring-2',
      )}
    >
      <header className="flex items-center justify-between">
        <h2
          id={columnHeadingId(status)}
          tabIndex={-1}
          className="text-primary text-sm font-semibold"
        >
          {COLUMN_LABELS[status]}
        </h2>
        <span className="text-muted-foreground text-xs">{tasks.length}</span>
      </header>
      <SortableContext
        items={tasks.map((task) => task.id)}
        strategy={verticalListSortingStrategy}
      >
        <ul className="flex min-h-16 flex-col gap-2">
          {tasks.map((task) => (
            <TaskCard key={task.id} task={task} actions={actions} />
          ))}
        </ul>
      </SortableContext>
    </section>
  );
}

/**
 * Group tasks by column, preserving their incoming order. An open card stays where
 * it was opened: moving it would rebuild its form and lose what was typed.
 */
function groupByColumn(
  tasks: BoardTask[],
  editing: OpenCards,
): Record<BoardColumn, BoardTask[]> {
  const grouped: Record<BoardColumn, BoardTask[]> = {
    todo: [],
    in_progress: [],
    blocked: [],
    done: [],
  };
  for (const task of tasks) grouped[editing.get(task.id) ?? task.status].push(task);
  return grouped;
}

export function TaskBoard({
  initialTasks,
  people = [],
  canEdit = false,
}: {
  initialTasks: BoardTask[];
  /** Who a task can be given to. */
  people?: readonly TaskPerson[];
  /** May add, move, change and delete tasks. */
  canEdit?: boolean;
}) {
  const [tasks, setTasks] = useState<BoardTask[]>(initialTasks);
  const [editing, setEditing] = useState<OpenCards>(new Map());
  /** Where the keyboard goes once a card closes. */
  const [focusNext, setFocusNext] = useState<{ id: string } | null>(null);
  const [message, setMessage] = useState<string | null>(null);
  const [adding, setAdding] = useState(false);
  const [newTaskTitle, setNewTaskTitle] = useState('');
  const [creating, setCreating] = useState(false);
  const hydrated = useHydrated();

  const sensors = useSensors(
    useSensor(PointerSensor),
    useSensor(KeyboardSensor, { coordinateGetter: sortableKeyboardCoordinates }),
  );

  const columns = useMemo(() => groupByColumn(tasks, editing), [tasks, editing]);

  useEffect(() => {
    if (focusNext) document.getElementById(focusNext.id)?.focus();
  }, [focusNext]);

  function closeCard(taskId: string, focusId: string) {
    setEditing((open) => new Map([...open].filter(([id]) => id !== taskId)));
    setFocusNext({ id: focusId });
  }

  const announcements: Announcements = {
    onDragStart({ active }) {
      const task = tasks.find((candidate) => candidate.id === String(active.id));
      if (!task) return 'Task picked up.';
      return `${task.title} picked up from ${COLUMN_LABELS[task.status]}. Use the arrow keys to move it, Space to drop it, or Escape to cancel.`;
    },
    onDragOver({ active, over }) {
      if (!over) return undefined;
      const task = tasks.find((candidate) => candidate.id === String(active.id));
      const targetId = String(over.id);
      const targetColumn = (BOARD_COLUMNS as readonly string[]).includes(targetId)
        ? (targetId as BoardColumn)
        : tasks.find((candidate) => candidate.id === targetId)?.status;
      if (!task || !targetColumn) return undefined;
      return `${task.title} is over ${COLUMN_LABELS[targetColumn]}.`;
    },
    onDragEnd({ active, over }) {
      const task = tasks.find((candidate) => candidate.id === String(active.id));
      if (!task) return 'Task dropped.';
      if (!over) return `${task.title} was not moved.`;
      const targetId = String(over.id);
      const targetColumn = (BOARD_COLUMNS as readonly string[]).includes(targetId)
        ? (targetId as BoardColumn)
        : tasks.find((candidate) => candidate.id === targetId)?.status;
      return targetColumn
        ? `${task.title} was moved to ${COLUMN_LABELS[targetColumn]}.`
        : `${task.title} was dropped.`;
    },
    onDragCancel({ active }) {
      const task = tasks.find((candidate) => candidate.id === String(active.id));
      return task
        ? `Moving ${task.title} was cancelled.`
        : 'Moving the task was cancelled.';
    },
  };

  /** Which column a given task id currently sits in. */
  function columnOf(id: string): BoardColumn | undefined {
    return tasks.find((task) => task.id === id)?.status;
  }

  async function persistMove(
    taskId: string,
    status: BoardColumn,
    beforeId: string | undefined,
    afterId: string | undefined,
    previous: BoardTask[],
  ): Promise<boolean> {
    try {
      const res = await fetch(`/api/tasks/${taskId}/move`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          status,
          ...(beforeId ? { beforeId } : {}),
          ...(afterId ? { afterId } : {}),
        }),
      });
      if (!res.ok) {
        setTasks(previous);
        setMessage('Could not move the task. Your change was reverted.');
        return false;
      }
      return true;
    } catch {
      setTasks(previous);
      setMessage('Could not move the task. Your change was reverted.');
      return false;
    }
  }

  function onDragEnd(event: DragEndEvent) {
    const { active, over } = event;
    if (!over) return;
    const activeId = String(active.id);
    const overId = String(over.id);

    const fromColumn = columnOf(activeId);
    if (!fromColumn) return;

    // The drop target is either another card or an (empty) column droppable.
    const toColumn = (BOARD_COLUMNS as readonly string[]).includes(overId)
      ? (overId as BoardColumn)
      : columnOf(overId);
    if (!toColumn) return;
    if (activeId === overId && fromColumn === toColumn) return;

    const previous = tasks;

    const dropped = dropCard(tasks, activeId, toColumn, overId);
    if (!dropped) return;
    setTasks(dropped.cards);

    setMessage(null);
    void persistMove(activeId, toColumn, dropped.beforeId, dropped.afterId, previous);
  }

  /** Put a name to whoever holds a task the API returned. */
  function named(task: SavedTask, known: readonly BoardTask[]): BoardTask {
    const { id, status, title, description, priority, assigneeUserId, dueAt } = task;
    const fields = { id, status, title, description, priority, assigneeUserId, dueAt };
    const person = people.find((candidate) => candidate.userId === assigneeUserId);
    if (!assigneeUserId || person) {
      return { ...fields, assigneeName: person?.name ?? null, assigneeLeft: false };
    }
    // Not someone it could be given to now, so keep what the board knew of them.
    const before = known.find((candidate) => candidate.assigneeUserId === assigneeUserId);
    return {
      ...fields,
      assigneeName: before?.assigneeName ?? null,
      assigneeLeft: before?.assigneeLeft ?? false,
    };
  }

  /** Fetch the board again after a clash, keeping any open editor open. */
  async function refreshTasks() {
    const response = await fetch('/api/tasks', { cache: 'no-store' });
    if (!response.ok) throw new Error('Unable to load tasks.');
    const { tasks: latest } = (await response.json()) as { tasks: SavedTask[] };
    setTasks((current) => latest.map((task) => named(task, current)));
  }

  const actions: CardActions = {
    canEdit,
    people,
    editing,
    onEdit: (task) => {
      setMessage(null);
      setEditing((open) => new Map(open).set(task.id, task.status));
    },
    onCancel: (taskId) => closeCard(taskId, editButtonId(taskId)),
    onMove: moveTaskWithControl,
    onRefused: refreshTasks,
    onSaved: (taskId, fields) => {
      setTasks((current) =>
        current.map((task) =>
          task.id === taskId
            ? named({ ...fields, id: task.id, status: task.status }, current)
            : task,
        ),
      );
      closeCard(taskId, editButtonId(taskId));
      setMessage(`${fields.title} saved.`);
    },
    onDeleted: (taskId) => {
      closeCard(taskId, columnHeadingId(editing.get(taskId) ?? 'todo'));
      setTasks((current) => current.filter((task) => task.id !== taskId));
      setMessage('Task deleted.');
    },
  };

  async function createNewTask(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const title = newTaskTitle.trim();
    if (!title) {
      setMessage('Give the task a short name before adding it.');
      return;
    }

    setCreating(true);
    setMessage(null);
    try {
      const response = await fetch('/api/tasks', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ title }),
      });
      if (!response.ok) throw new Error('Unable to create task.');
      const { task } = (await response.json()) as { task: SavedTask };
      setTasks((current) => [...current, named(task, current)]);
      setNewTaskTitle('');
      setAdding(false);
    } catch {
      setMessage('We could not add that task. Please try again.');
    } finally {
      setCreating(false);
    }
  }

  function moveTaskWithControl(taskId: string, status: BoardColumn) {
    const task = tasks.find((candidate) => candidate.id === taskId);
    if (!task || task.status === status) return;
    const previous = tasks;
    const dropped = dropCard(tasks, taskId, status);
    if (!dropped) return;
    setTasks(dropped.cards);
    setMessage(`Moving ${task.title} to ${COLUMN_LABELS[status]}…`);
    void persistMove(taskId, status, dropped.beforeId, undefined, previous).then(
      (persisted) => {
        if (persisted) {
          setMessage(`${task.title} moved to ${COLUMN_LABELS[status]}.`);
        }
      },
    );
  }

  return (
    <div className="flex flex-col gap-3">
      <div className="border-border bg-surface flex flex-wrap items-center justify-between gap-3 rounded-lg border p-3">
        <div>
          <h2 className="font-semibold">Keep work moving</h2>
          <p className="text-muted-foreground text-sm">
            {canEdit
              ? 'Add a task, then use Edit to say who is doing it and when it is due. To move it, drag it or choose a column from its menu.'
              : 'You can see the board. Your role does not change it.'}
          </p>
        </div>
        {canEdit && !adding ? (
          <Button
            type="button"
            size="sm"
            disabled={!hydrated}
            onClick={() => setAdding(true)}
          >
            Add task
          </Button>
        ) : null}
      </div>
      {adding ? (
        <form
          onSubmit={createNewTask}
          className="border-border bg-surface flex flex-col gap-3 rounded-lg border p-3 sm:flex-row sm:items-end"
        >
          <div className="min-w-0 flex-1">
            <Label htmlFor="new-task-title" required>
              What needs to be done?
            </Label>
            <Input
              id="new-task-title"
              value={newTaskTitle}
              onChange={(event) => setNewTaskTitle(event.target.value)}
              placeholder="For example, review the new application"
              autoFocus
              disabled={creating}
            />
          </div>
          <div className="flex gap-2">
            <Button type="submit" size="sm" disabled={creating}>
              {creating ? 'Adding…' : 'Add task'}
            </Button>
            <Button
              type="button"
              variant="ghost"
              size="sm"
              disabled={creating}
              onClick={() => {
                setAdding(false);
                setNewTaskTitle('');
              }}
            >
              Cancel
            </Button>
          </div>
        </form>
      ) : null}
      {/* Always on the page, so a screen reader notices when its words change. */}
      <p
        role="status"
        className={cn(
          'text-sm font-medium',
          !message && 'sr-only',
          message && /^(Could not|We could not|Give the task)/.test(message)
            ? 'text-destructive'
            : 'text-muted-foreground',
        )}
      >
        {message}
      </p>
      <DndContext
        id="task-board-dnd"
        accessibility={{ announcements }}
        sensors={sensors}
        collisionDetection={closestCorners}
        onDragEnd={onDragEnd}
      >
        <div className="flex flex-col gap-4 md:flex-row md:items-start">
          {BOARD_COLUMNS.map((status) => (
            <Column
              key={status}
              status={status}
              tasks={columns[status]}
              actions={actions}
            />
          ))}
        </div>
      </DndContext>
    </div>
  );
}
