'use client';

import { useRef, useState, type FormEvent } from 'react';
import { SavedElsewhere } from '@/components/concurrency/saved-elsewhere';
import { useFieldEdits } from '@/components/concurrency/use-field-edits';
import { Alert } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Textarea } from '@/components/ui/textarea';
import { BOARD_PRIORITIES, type BoardPriority } from '@/domains/tasks/board';
import { toLocalDateTimeInput } from '@/lib/calendar/date-input';

export interface TaskPerson {
  userId: string;
  name: string;
}

export interface TaskFields {
  title: string;
  description: string | null;
  priority: BoardPriority;
  assigneeUserId: string | null;
  dueAt: string | null;
}

type Field = keyof TaskFields;
const FIELDS: readonly Field[] = [
  'title',
  'assigneeUserId',
  'dueAt',
  'priority',
  'description',
];

const LABELS: Record<Field, string> = {
  title: 'Task',
  assigneeUserId: 'Who is doing it',
  dueAt: 'Due',
  priority: 'Priority',
  description: 'Details',
};

export const PRIORITY_LABELS: Record<BoardPriority, string> = {
  low: 'Low',
  normal: 'Normal',
  high: 'High',
  urgent: 'Urgent',
};

export function formatDue(dueAt: string): string {
  // Pinned locale: server and browser defaults differ; unpinned formatting
  // caused hydration mismatch elsewhere (form invitations).
  return new Date(dueAt).toLocaleDateString('en-AU', {
    day: 'numeric',
    month: 'short',
    year: 'numeric',
  });
}

const selectClass =
  'border-input bg-surface text-foreground h-10 w-full rounded-md border px-2 text-sm';

/**
 * Edit one card on the board. Sends only what the person changed, with what they
 * saw before, so a clash with a colleague is refused instead of written over.
 */
export function TaskEditor({
  taskId,
  saved,
  people,
  holderName,
  onRefused,
  onSaved,
  onDeleted,
  onCancel,
}: {
  taskId: string;
  /** The task as the board has it now. */
  saved: TaskFields;
  people: readonly TaskPerson[];
  /** Name of whoever holds it now, who may not be on the list any more. */
  holderName: string;
  /** Fetches the newer copy after a clash. */
  onRefused: () => Promise<void>;
  onSaved: (task: TaskFields) => void;
  onDeleted: () => void;
  onCancel: () => void;
}) {
  const { base, refused, overtaken, seen, ...edits } = useFieldEdits(saved, FIELDS);
  const [title, setTitle] = useState(saved.title);
  const [description, setDescription] = useState(saved.description ?? '');
  const [priority, setPriority] = useState(saved.priority);
  const [assignee, setAssignee] = useState(saved.assigneeUserId);
  const [due, setDue] = useState(dateOf(saved.dueAt));
  const [busy, setBusy] = useState(false);
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const deleteButton = useRef<HTMLButtonElement>(null);
  const id = (field: string) => `task-${taskId}-${field}`;

  function dateOf(iso: string | null): string {
    return toLocalDateTimeInput(iso).slice(0, 10);
  }
  // Due at the end of the working day, so it is not overdue on the morning it is
  // due and shows as the same date across Australia. A date left alone keeps its
  // exact saved time.
  function dueTime(): string | null {
    if (due === dateOf(base.dueAt)) return base.dueAt;
    const date = new Date(`${due}T17:00`);
    return Number.isNaN(date.getTime()) ? null : date.toISOString();
  }
  const values: TaskFields = {
    title: title.trim(),
    description: description.trim() || null,
    priority,
    assigneeUserId: assignee,
    dueAt: dueTime(),
  };
  const changes = edits.changesIn(values);

  function restart() {
    edits.restart();
    setTitle(saved.title);
    setDescription(saved.description ?? '');
    setPriority(saved.priority);
    setAssignee(saved.assigneeUserId);
    setDue(dateOf(saved.dueAt));
    setError(null);
  }

  function shown(field: Field): string {
    if (field === 'priority') return PRIORITY_LABELS[saved.priority];
    if (field === 'dueAt') return saved.dueAt ? formatDue(saved.dueAt) : 'none';
    if (field === 'assigneeUserId') return saved.assigneeUserId ? holderName : 'Nobody';
    return saved[field] ?? 'none';
  }

  async function onSubmit(event: FormEvent) {
    event.preventDefault();
    if (!values.title) {
      setError('Give the task a short name.');
      return;
    }
    if (changes.length === 0) {
      onCancel();
      return;
    }
    const pick = (from: TaskFields) =>
      Object.fromEntries(changes.map((field) => [field, from[field]]));
    setBusy(true);
    setError(null);
    try {
      const response = await fetch(`/api/tasks/${taskId}`, {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        // An emptied box goes as empty text, which clears it.
        body: JSON.stringify({
          ...pick(values),
          ...(changes.includes('description')
            ? { description: values.description ?? '' }
            : {}),
          expected: pick(seen),
        }),
      });
      if (response.ok) {
        const { task } = (await response.json()) as { task: TaskFields };
        onSaved(task);
        return;
      }
      if (response.status === 409) {
        edits.refuse(changes);
        await onRefused();
        return;
      }
      setError(
        response.status === 403
          ? 'That was refused. The task may have been deleted, or that person can no longer take it.'
          : 'That could not be saved. Please try again.',
      );
    } catch {
      setError('That could not be saved. Check your connection and try again.');
    } finally {
      setBusy(false);
    }
  }

  async function onDelete() {
    setBusy(true);
    setError(null);
    try {
      const response = await fetch(`/api/tasks/${taskId}`, {
        method: 'DELETE',
        headers: { 'Content-Type': 'application/json' },
      });
      if (response.ok) {
        onDeleted();
        return;
      }
      setError('That task could not be deleted. It may already be gone.');
    } catch {
      setError('That task could not be deleted. Check your connection and try again.');
    } finally {
      setBusy(false);
    }
  }

  const listed = assignee === null || people.some((person) => person.userId === assignee);

  return (
    <form
      onSubmit={onSubmit}
      aria-label={`Edit ${saved.title}`}
      className="flex flex-col gap-3"
    >
      <div className="grid gap-1">
        <Label htmlFor={id('title')}>{LABELS.title}</Label>
        {/* Two lines, so a long name can be read. It is still one line of text. */}
        <Textarea
          id={id('title')}
          value={title}
          onChange={(event) => setTitle(event.target.value.replace(/\s*\n\s*/g, ' '))}
          onKeyDown={(event) => {
            if (event.key !== 'Enter' || event.nativeEvent.isComposing) return;
            event.preventDefault();
            event.currentTarget.form?.requestSubmit();
          }}
          rows={2}
          className="min-h-0"
          maxLength={200}
          required
          autoFocus
        />
      </div>
      <div className="grid gap-1">
        <Label htmlFor={id('assignee')}>{LABELS.assigneeUserId}</Label>
        <select
          id={id('assignee')}
          value={assignee ?? ''}
          onChange={(event) => setAssignee(event.target.value || null)}
          className={selectClass}
        >
          <option value="">Nobody</option>
          {listed ? null : <option value={assignee ?? ''}>{holderName}</option>}
          {people.map((person) => (
            <option key={person.userId} value={person.userId}>
              {person.name}
            </option>
          ))}
        </select>
      </div>
      <div className="grid gap-1">
        <Label htmlFor={id('due')}>{LABELS.dueAt}</Label>
        <Input
          id={id('due')}
          type="date"
          value={due}
          onChange={(event) => setDue(event.target.value)}
        />
      </div>
      <div className="grid gap-1">
        <Label htmlFor={id('priority')}>{LABELS.priority}</Label>
        <select
          id={id('priority')}
          value={priority}
          onChange={(event) => setPriority(event.target.value as BoardPriority)}
          className={selectClass}
        >
          {BOARD_PRIORITIES.map((option) => (
            <option key={option} value={option}>
              {PRIORITY_LABELS[option]}
            </option>
          ))}
        </select>
      </div>
      <div className="grid gap-1">
        <Label htmlFor={id('details')}>{LABELS.description}</Label>
        <Textarea
          id={id('details')}
          value={description}
          onChange={(event) => setDescription(event.target.value)}
          maxLength={5000}
          rows={3}
        />
      </div>
      {refused ? (
        <SavedElsewhere
          what="task"
          overtaken={overtaken}
          saving={busy}
          onDiscard={restart}
        >
          {changes.length === 0 ? <p>It already has your changes.</p> : null}
          {changes.map((field) => (
            <p key={field} className="break-words whitespace-pre-wrap">
              {LABELS[field]}: {shown(field)}
            </p>
          ))}
        </SavedElsewhere>
      ) : null}
      {error ? (
        <Alert tone="destructive" role="alert">
          {error}
        </Alert>
      ) : null}
      <div className="flex flex-wrap gap-2">
        <Button type="submit" size="sm" disabled={busy}>
          {busy ? 'Saving…' : overtaken ? 'Replace these with my changes' : 'Save'}
        </Button>
        <Button
          type="button"
          size="sm"
          variant="ghost"
          disabled={busy}
          onClick={onCancel}
        >
          Cancel
        </Button>
        <Button
          ref={deleteButton}
          type="button"
          size="sm"
          variant="ghost"
          disabled={busy}
          aria-expanded={confirmDelete}
          onClick={() => setConfirmDelete(true)}
        >
          Delete task
        </Button>
      </div>
      {confirmDelete ? (
        <div role="group" aria-label="Delete this task?" className="flex flex-col gap-2">
          <p className="text-sm">Delete this task? It cannot be brought back here.</p>
          <div className="flex flex-wrap gap-2">
            <Button
              type="button"
              size="sm"
              variant="destructive"
              disabled={busy}
              onClick={() => void onDelete()}
            >
              Yes, delete it
            </Button>
            <Button
              type="button"
              size="sm"
              variant="ghost"
              disabled={busy}
              autoFocus
              onClick={() => {
                setConfirmDelete(false);
                deleteButton.current?.focus();
              }}
            >
              Keep it
            </Button>
          </div>
        </div>
      ) : null}
    </form>
  );
}
