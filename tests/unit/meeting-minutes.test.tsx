// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import axe from 'axe-core';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  MeetingWorkspace,
  type MeetingWorkspaceProps,
} from '@/components/meetings/meeting-workspace';

const navigation = vi.hoisted(() => ({ refresh: vi.fn() }));
vi.mock('next/navigation', () => ({ useRouter: () => navigation }));

const NINE = '2027-02-01T09:00:00.000Z';
const TEN = '2027-02-01T10:00:00.000Z';

function page(meeting: Partial<MeetingWorkspaceProps['meeting']> = {}) {
  return (
    <MeetingWorkspace
      meeting={{
        id: 'meet-1',
        title: 'Sitting',
        scheduledStart: NINE,
        scheduledEnd: null,
        location: null,
        status: 'scheduled',
        notes: null,
        minutes: 'Opening minutes.',
        minutesRecordedAt: NINE,
        quorumPresent: null,
        quorumNote: null,
        quorumAttestedAt: null,
        ...meeting,
      }}
      packVisible={false}
      agenda={[]}
      cases={[]}
      roster={[]}
      attendance={[]}
      currentUserId="user-1"
      permissions={{
        cancel: true,
        agenda: false,
        declareConflict: false,
        recordRoll: true,
        selfAttendance: false,
        proposeDecision: false,
        vote: false,
        finaliseDecision: false,
      }}
    />
  );
}

const box = () =>
  screen.getByLabelText<HTMLTextAreaElement>('Minutes written by a person');
const write = (value: string) => fireEvent.change(box(), { target: { value } });
const press = (name: string) => fireEvent.click(screen.getByRole('button', { name }));
const sent = () => {
  const [, init] = vi.mocked(fetch).mock.calls.at(-1) ?? [];
  return JSON.parse(String(init?.body)) as unknown;
};
const savedAt = (minutesRecordedAt: string) =>
  Response.json({ meeting: { minutesRecordedAt } });

beforeEach(() => {
  navigation.refresh.mockClear();
  vi.stubGlobal('fetch', vi.fn());
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('meeting minutes', () => {
  it('saves against the minutes the person was looking at', async () => {
    vi.mocked(fetch).mockImplementation(async () => savedAt(TEN));
    const { rerender } = render(page());
    write('My minutes. ');
    press('Save minutes');
    expect(await screen.findByText('Minutes recorded.')).toBeTruthy();
    expect(sent()).toEqual({ minutes: 'My minutes. ', seenRecordedAt: NINE });

    // Still shown before the page catches up, and editable without a clash.
    expect(box().value).toBe('My minutes.');
    write('My minutes, corrected.');
    press('Save minutes');
    await screen.findByText('Minutes recorded.');
    expect(sent()).toMatchObject({ seenRecordedAt: TEN });

    rerender(page({ minutes: 'Later minutes.', minutesRecordedAt: TEN }));
    expect(box().value).toBe('Later minutes.');
  });

  it('keeps the person’s text when someone else saved first', async () => {
    vi.mocked(fetch).mockResolvedValueOnce(new Response('{}', { status: 409 }));
    const { container, rerender } = render(page());
    write('My long minutes.');
    press('Save minutes');
    expect(await screen.findByText(/yours were not saved/)).toBeTruthy();
    expect(navigation.refresh).toHaveBeenCalled();

    rerender(page({ minutes: 'Their minutes.', minutesRecordedAt: TEN }));
    expect(box().value).toBe('My long minutes.');
    expect(container.querySelector('blockquote')?.textContent).toBe('Their minutes.');
    const { violations } = await axe.run(container, {
      runOnly: { type: 'tag', values: ['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa'] },
    });
    expect(violations).toEqual([]);

    vi.mocked(fetch).mockResolvedValueOnce(savedAt('2027-02-01T11:00:00.000Z'));
    press('Replace the saved minutes with mine');
    expect(await screen.findByText('Minutes recorded.')).toBeTruthy();
    expect(sent()).toEqual({ minutes: 'My long minutes.', seenRecordedAt: TEN });
  });

  it('lets the person keep the saved minutes instead', () => {
    const { container, rerender } = render(page());
    write('My minutes.');
    rerender(page({ minutes: 'Their minutes.', minutesRecordedAt: TEN }));
    press('Discard mine and keep these');
    expect(box().value).toBe('Their minutes.');
    expect(container.querySelector('blockquote')).toBeNull();
  });

  it('follows newer minutes when the person has not written anything', () => {
    const { rerender } = render(page());
    rerender(page({ minutes: 'Their minutes.', minutesRecordedAt: TEN }));
    expect(box().value).toBe('Their minutes.');
    expect(screen.queryByText('Someone else has saved minutes')).toBeNull();
  });

  it('says when someone else recorded quorum first', async () => {
    vi.mocked(fetch).mockResolvedValueOnce(new Response('{}', { status: 409 }));
    render(page());
    fireEvent.click(screen.getByLabelText('Quorum was present'));
    press('Record quorum attestation');
    expect(await screen.findByText(/yours was not recorded/)).toBeTruthy();
    expect(sent()).toEqual({ present: true, seenRecordedAt: null });
  });
});
