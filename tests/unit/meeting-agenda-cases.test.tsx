// @vitest-environment jsdom
import axe from 'axe-core';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  MeetingWorkspace,
  type MeetingWorkspaceProps,
} from '@/components/meetings/meeting-workspace';

const navigation = vi.hoisted(() => ({ refresh: vi.fn() }));
vi.mock('next/navigation', () => ({ useRouter: () => navigation }));

const cases = [
  { id: 'ready-1', reference: 'APP-1', status: 'ready_for_committee' },
  { id: 'ready-2', reference: 'APP-2', status: 'in_committee' },
  { id: 'open-1', reference: 'APP-3', status: 'in_review' },
];

function page(onAgenda: string[], status = 'scheduled') {
  const agenda: MeetingWorkspaceProps['agenda'] = onAgenda.map((applicationId) => ({
    id: `item-${applicationId}`,
    applicationId,
    reference: applicationId,
    applicationStatus: 'in_committee',
    notes: null,
    documents: [],
    actorConflicted: false,
    conflicts: [],
    decisions: [],
  }));
  return (
    <MeetingWorkspace
      meeting={{
        id: 'meet-1',
        title: 'Sitting',
        scheduledStart: '2027-02-01T09:00:00.000Z',
        scheduledEnd: null,
        location: null,
        status,
        notes: null,
        minutes: null,
        minutesRecordedAt: null,
        quorumPresent: null,
        quorumNote: null,
        quorumAttestedAt: null,
      }}
      packVisible={false}
      agenda={agenda}
      cases={cases}
      roster={[]}
      attendance={[]}
      currentUserId="user-1"
      permissions={{
        cancel: true,
        agenda: true,
        declareConflict: false,
        recordRoll: false,
        selfAttendance: false,
        proposeDecision: false,
        vote: false,
        finaliseDecision: false,
      }}
    />
  );
}

const picker = () => screen.getByLabelText<HTMLSelectElement>('Add a case');
const add = () => fireEvent.click(screen.getByRole('button', { name: 'Add to agenda' }));
const sent = () =>
  vi
    .mocked(fetch)
    .mock.calls.map(([, init]) => JSON.parse(String(init?.body)) as unknown);

beforeEach(() => {
  navigation.refresh.mockClear();
  vi.stubGlobal(
    'fetch',
    vi.fn(async () => Response.json({})),
  );
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('adding cases to an agenda', () => {
  it('puts cases ready for the committee in their own group', () => {
    render(page([]));
    const groups = [...picker().querySelectorAll('optgroup')].map((group) => [
      group.label,
      [...group.querySelectorAll('option')].map((option) => option.value),
    ]);
    expect(groups).toEqual([
      ['Ready for the committee', ['ready-1', 'ready-2']],
      ['Other open cases', ['open-1']],
    ]);
  });

  it('adds the case on show, not the one added before it', async () => {
    const { rerender } = render(page([]));
    add();
    await waitFor(() => expect(navigation.refresh).toHaveBeenCalledTimes(1));
    rerender(page(['ready-1']));
    expect(picker().value).toBe('ready-2');
    add();
    await waitFor(() => expect(navigation.refresh).toHaveBeenCalledTimes(2));
    rerender(page(['ready-1', 'ready-2']));
    expect(picker().value).toBe('open-1');
    add();
    await waitFor(() => expect(navigation.refresh).toHaveBeenCalledTimes(3));
    expect(sent()).toEqual([
      { applicationId: 'ready-1' },
      { applicationId: 'ready-2' },
      { applicationId: 'open-1' },
    ]);
    rerender(page(['ready-1', 'ready-2', 'open-1']));
    expect(screen.queryByLabelText('Add a case')).toBeNull();
  });
});

describe('cancelling a meeting', () => {
  const press = (name: string) => fireEvent.click(screen.getByRole('button', { name }));

  it('asks first, then cancels, and stops offering cases', async () => {
    const { container, rerender } = render(page(['ready-1']));
    press('Cancel meeting');
    press('Keep the meeting');
    expect(fetch).not.toHaveBeenCalled();
    press('Cancel meeting');
    const { violations } = await axe.run(container, {
      runOnly: { type: 'tag', values: ['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa'] },
    });
    expect(violations).toEqual([]);
    press('Yes, cancel the meeting');
    expect(await screen.findByText('Meeting cancelled.')).toBeTruthy();
    expect(vi.mocked(fetch).mock.calls[0]).toMatchObject([
      '/api/meetings/meet-1',
      { method: 'DELETE', headers: { 'Content-Type': 'application/json' } },
    ]);
    rerender(page(['ready-1'], 'cancelled'));
    expect(screen.getByText('This meeting is cancelled')).toBeTruthy();
    expect(screen.queryByRole('button', { name: 'Cancel meeting' })).toBeNull();
    expect(screen.queryByLabelText('Add a case')).toBeNull();
    expect(screen.queryByRole('button', { name: 'Remove from agenda' })).toBeNull();
  });

  it('says when a case could not be moved back', async () => {
    vi.mocked(fetch).mockResolvedValueOnce(Response.json({ casesNotReturned: 1 }));
    render(page(['ready-1']));
    press('Remove from agenda');
    expect(
      await screen.findByText(/1 case is still marked as in committee/),
    ).toBeTruthy();
  });

  it('says why a meeting that was held cannot be cancelled', async () => {
    vi.mocked(fetch).mockResolvedValueOnce(
      Response.json({ code: 'MEETING_HELD' }, { status: 409 }),
    );
    render(page([]));
    press('Cancel meeting');
    press('Yes, cancel the meeting');
    expect(await screen.findByText(/has minutes or a recorded outcome/)).toBeTruthy();
  });
});
