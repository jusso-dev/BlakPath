// @vitest-environment jsdom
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

function page(onAgenda: string[]) {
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
        status: 'scheduled',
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
