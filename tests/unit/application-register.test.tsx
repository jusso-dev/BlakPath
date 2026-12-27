// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import axe from 'axe-core';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  ApplicationRegister,
  type RegisterApplication,
} from '@/components/applications/application-register';

const navigation = vi.hoisted(() => ({ refresh: vi.fn(), push: vi.fn() }));

vi.mock('next/navigation', () => ({
  useRouter: () => navigation,
}));

const APPLICATIONS: RegisterApplication[] = [
  {
    id: '00000000-0000-4000-8000-000000000101',
    reference: 'APP-2026-AAA111',
    applicantName: 'Nadia Yarran',
    status: 'ready_for_committee',
    priority: 'normal',
    createdAt: '2026-10-01T00:00:00.000Z',
  },
  {
    id: '00000000-0000-4000-8000-000000000102',
    reference: 'APP-2026-BBB222',
    applicantName: 'Kieran Mundine',
    status: 'in_intake',
    priority: 'high',
    createdAt: '2026-10-02T00:00:00.000Z',
  },
];

const ASSIGNEES = [
  { userId: '00000000-0000-4000-8000-000000000020', name: 'Case Officer Sam' },
];

const MEETINGS = [
  {
    id: '00000000-0000-4000-8000-000000000201',
    title: 'November Committee Sitting',
    scheduledStart: '2026-11-12T00:00:00.000Z',
  },
];

beforeEach(() => {
  navigation.refresh.mockClear();
  vi.stubGlobal('fetch', vi.fn());
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('ApplicationRegister bulk actions', () => {
  it('hides bulk selection controls when the user lacks bulk permissions', () => {
    render(
      <ApplicationRegister
        applications={APPLICATIONS}
        participants={[]}
        clients={[]}
        assignees={ASSIGNEES}
        meetings={MEETINGS}
        exports={[]}
        statuses={['draft', 'in_intake', 'ready_for_committee']}
        filters={{ q: '', status: '', assignee: '', cursor: '' }}
        nextCursor={null}
        currentUserId="user-1"
        canCreate={false}
        canExport={false}
        canAssign={false}
        canManageAgenda={false}
      />,
    );

    expect(screen.queryByRole('checkbox')).toBeNull();
    expect(screen.queryByRole('region', { name: 'Bulk actions' })).toBeNull();
  });

  it('supports selecting cases, passes WCAG 2.2 AA axe checks, and runs bulk assign', async () => {
    const fetchMock = vi.mocked(fetch);
    fetchMock.mockResolvedValueOnce(
      new Response(
        JSON.stringify({
          succeeded: APPLICATIONS.map((a) => a.id),
          skipped: [],
        }),
        { status: 200, headers: { 'content-type': 'application/json' } },
      ),
    );

    const { container } = render(
      <ApplicationRegister
        applications={APPLICATIONS}
        participants={[]}
        clients={[]}
        assignees={ASSIGNEES}
        meetings={MEETINGS}
        exports={[]}
        statuses={['draft', 'in_intake', 'ready_for_committee']}
        filters={{ q: '', status: '', assignee: '', cursor: '' }}
        nextCursor={null}
        currentUserId="user-1"
        canCreate={false}
        canExport={false}
        canAssign
        canManageAgenda
      />,
    );

    fireEvent.click(screen.getByLabelText('Select all visible (2)'));
    expect(screen.getByText('2 selected')).toBeTruthy();
    expect(screen.getByRole('region', { name: 'Bulk actions' })).toBeTruthy();

    // Check WCAG 2.2 AA accessibility with bulk toolbar open
    const results = await axe.run(container, {
      runOnly: { type: 'tag', values: ['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa'] },
    });
    expect(results.violations).toEqual([]);

    fireEvent.change(screen.getByLabelText('Assign selected to'), {
      target: { value: ASSIGNEES[0]!.userId },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Assign selected' }));

    expect(await screen.findByText('Assigned 2 applications.')).toBeTruthy();
    expect(fetchMock).toHaveBeenCalledWith(
      '/api/applications/bulk/assign',
      expect.objectContaining({ method: 'POST' }),
    );
    expect(navigation.refresh).toHaveBeenCalled();
  });

  it('adds selected applications to a committee meeting agenda and reports skipped duplicates', async () => {
    const fetchMock = vi.mocked(fetch);
    fetchMock.mockResolvedValueOnce(
      new Response(
        JSON.stringify({
          succeeded: [APPLICATIONS[0]!.id],
          skipped: [{ id: APPLICATIONS[1]!.id, reason: 'already_on_agenda' }],
        }),
        { status: 200, headers: { 'content-type': 'application/json' } },
      ),
    );

    render(
      <ApplicationRegister
        applications={APPLICATIONS}
        participants={[]}
        clients={[]}
        assignees={ASSIGNEES}
        meetings={MEETINGS}
        exports={[]}
        statuses={['draft', 'in_intake', 'ready_for_committee']}
        filters={{ q: '', status: '', assignee: '', cursor: '' }}
        nextCursor={null}
        currentUserId="user-1"
        canCreate={false}
        canExport={false}
        canAssign={false}
        canManageAgenda
      />,
    );

    fireEvent.click(screen.getByLabelText('Select Nadia Yarran (APP-2026-AAA111)'));
    fireEvent.click(screen.getByLabelText('Select Kieran Mundine (APP-2026-BBB222)'));

    fireEvent.change(screen.getByLabelText('Add selected to meeting agenda'), {
      target: { value: MEETINGS[0]!.id },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Add to agenda' }));

    expect(
      await screen.findByText(
        'Added 1 application to the meeting agenda (1 already on agenda).',
      ),
    ).toBeTruthy();
    expect(fetchMock).toHaveBeenCalledWith(
      `/api/meetings/${MEETINGS[0]!.id}/agenda/bulk`,
      expect.objectContaining({ method: 'POST' }),
    );
    expect(navigation.refresh).toHaveBeenCalled();
  });
});
