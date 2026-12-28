// @vitest-environment jsdom
import axe from 'axe-core';
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { TaskBoard, type BoardTask } from '@/components/board/task-board';

const task: BoardTask = {
  id: 'task-1',
  title: 'Ring the family',
  description: null,
  status: 'todo',
  priority: 'normal',
  assigneeUserId: null,
  assigneeName: null,
  assigneeLeft: false,
  dueAt: null,
};
const people = [
  { userId: 'kylie', name: 'Kylie' },
  { userId: 'sam', name: 'Sam' },
];
const board = (change: Partial<BoardTask> = {}, canEdit = true) =>
  render(
    <TaskBoard
      initialTasks={[{ ...task, ...change }]}
      people={people}
      canEdit={canEdit}
    />,
  );
const reply = (body: unknown, status = 200) =>
  vi.mocked(fetch).mockResolvedValueOnce(Response.json(body, { status }));
const sent = (call: number) => {
  const [url, init] = vi.mocked(fetch).mock.calls[call] ?? [];
  return [init?.method, url, init?.body && JSON.parse(String(init.body))] as unknown[];
};
const press = (name: string) => fireEvent.click(screen.getByRole('button', { name }));
const open = () => press('Edit Ring the family');
const type = (label: string, value: string) =>
  fireEvent.change(screen.getByLabelText(label), { target: { value } });

beforeEach(() => {
  vi.stubGlobal('fetch', vi.fn());
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('changing a task on the board', () => {
  it('gives it to someone with a due date, and sends nothing else', async () => {
    const { container } = board();
    open();
    const { violations } = await axe.run(container, {
      runOnly: { type: 'tag', values: ['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa'] },
    });
    expect(violations).toEqual([]);
    type('Who is doing it', 'kylie');
    type('Due', '2099-02-01');
    const dueAt = new Date('2099-02-01T17:00').toISOString();
    reply({ task: { ...task, assigneeUserId: 'kylie', dueAt } });
    press('Save');
    expect(await screen.findByText('Ring the family saved.')).toBeTruthy();
    expect(sent(0)).toEqual([
      'PATCH',
      '/api/tasks/task-1',
      {
        assigneeUserId: 'kylie',
        dueAt,
        expected: { assigneeUserId: null, dueAt: null },
      },
    ]);
    expect(screen.getByText('Kylie')).toBeTruthy();
    expect(screen.getByText(/^Due 1 Feb 2099$/)).toBeTruthy();
  });

  it('shows work that is late, or held by someone who left', async () => {
    board({
      dueAt: '2020-01-01T06:00:00.000Z',
      assigneeUserId: 'gone',
      assigneeName: 'Lee',
      assigneeLeft: true,
    });
    expect(screen.getByText(/^Overdue, was due/)).toBeTruthy();
    expect(screen.getByText('Lee (no longer has access)')).toBeTruthy();
    // Changing something else leaves it with them.
    open();
    expect(screen.getByLabelText<HTMLSelectElement>('Who is doing it').value).toBe(
      'gone',
    );
    type('Priority', 'urgent');
    reply({ task: { ...task, priority: 'urgent', assigneeUserId: 'gone' } });
    press('Save');
    await screen.findByText('Ring the family saved.');
    expect(sent(0)[2]).toEqual({ priority: 'urgent', expected: { priority: 'normal' } });
    expect(screen.getByText('Lee (no longer has access)')).toBeTruthy();
  });

  it('shows what a colleague saved before replacing it', async () => {
    board();
    open();
    type('Who is doing it', 'kylie');
    reply({ code: 'CONCURRENCY_CONFLICT' }, 409);
    // They moved it too, which must not rebuild the form.
    reply({ tasks: [{ ...task, assigneeUserId: 'sam', status: 'done' }] });
    press('Save');
    const saved = await screen.findByRole('region', { name: 'Saved task' });
    expect(within(saved).getByText('Who is doing it: Sam')).toBeTruthy();
    reply({ task: { ...task, assigneeUserId: 'kylie' } });
    press('Replace these with my changes');
    await screen.findByText('Ring the family saved.');
    expect(sent(2)[2]).toEqual({
      assigneeUserId: 'kylie',
      expected: { assigneeUserId: 'sam' },
    });
    const done = screen.getByRole('region', { name: 'Done' });
    expect(within(done).getByText('Ring the family')).toBeTruthy();
  });

  it('asks before deleting', async () => {
    board();
    open();
    press('Delete task');
    expect(fetch).not.toHaveBeenCalled();
    reply({ ok: true });
    press('Yes, delete it');
    await waitFor(() => expect(screen.queryByText('Ring the family')).toBeNull());
    expect(sent(0).slice(0, 2)).toEqual(['DELETE', '/api/tasks/task-1']);
    // The keyboard moves just after the card goes.
    await waitFor(() => expect(document.activeElement?.textContent).toBe('To do'));
  });

  it('keeps one card open while another is opened and closed', () => {
    render(
      <TaskBoard
        initialTasks={[task, { ...task, id: 'task-2', title: 'Scan letters' }]}
        people={people}
        canEdit
      />,
    );
    open();
    type('Details', 'Half written');
    press('Edit Scan letters');
    const second = screen.getByRole('form', { name: 'Edit Scan letters' });
    fireEvent.click(within(second).getByRole('button', { name: 'Cancel' }));
    expect(document.activeElement).toBe(
      screen.getByRole('button', { name: 'Edit Scan letters' }),
    );
    expect(screen.getByLabelText<HTMLTextAreaElement>('Details').value).toBe(
      'Half written',
    );
    expect(fetch).not.toHaveBeenCalled();
  });

  it('asks for a name instead of sending an empty one', async () => {
    board();
    open();
    type('Task', '   ');
    press('Save');
    expect((await screen.findByRole('alert')).textContent).toContain(
      'Give the task a short name.',
    );
    expect(fetch).not.toHaveBeenCalled();
  });

  it('offers no changes to someone who can only read it', () => {
    board({}, false);
    expect(screen.getByText('Ring the family')).toBeTruthy();
    expect(screen.queryAllByRole('button')).toEqual([]);
    expect(screen.queryByRole('combobox')).toBeNull();
  });
});
