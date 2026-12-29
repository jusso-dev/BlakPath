// @vitest-environment jsdom
import axe from 'axe-core';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  MeetingDetailsForm,
  type MeetingDetails,
} from '@/components/meetings/meeting-details-form';

const navigation = vi.hoisted(() => ({ refresh: vi.fn() }));
vi.mock('next/navigation', () => ({ useRouter: () => navigation }));

const opened: MeetingDetails = {
  title: 'Sitting',
  // Seconds the boxes do not show.
  scheduledStart: '2027-02-01T09:00:30.000Z',
  scheduledEnd: null,
  location: 'Office',
};
const onDone = vi.fn();
const form = (change: Partial<MeetingDetails> = {}) => (
  <MeetingDetailsForm
    meetingId="meet-1"
    saved={{ ...opened, ...change }}
    onDone={onDone}
  />
);
const reply = (body: unknown, status = 200) =>
  vi.mocked(fetch).mockResolvedValueOnce(Response.json(body, { status }));
const refuse = () => reply({ code: 'CONCURRENCY_CONFLICT' }, 409);
const sent = (call: number) =>
  JSON.parse(String(vi.mocked(fetch).mock.calls[call]?.[1]?.body)) as unknown;
const press = (name: string) => fireEvent.click(screen.getByRole('button', { name }));
const type = (label: string, value: string) =>
  fireEvent.change(screen.getByLabelText(label), { target: { value } });

beforeEach(() => {
  onDone.mockClear();
  navigation.refresh.mockClear();
  vi.stubGlobal('fetch', vi.fn());
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('changing a meeting', () => {
  it('sends only what was changed, with what was there before', async () => {
    render(form());
    type('Title', 'Special sitting');
    reply({ meeting: {} });
    press('Save changes');
    await waitFor(() => expect(onDone).toHaveBeenCalledWith('Meeting changed.'));
    expect(sent(0)).toEqual({
      title: 'Special sitting',
      expected: { title: 'Sitting' },
    });
  });

  it('checks the start and end together, and sends nothing for no change', async () => {
    render(form());
    type('Ends (optional)', '2027-02-01T23:00');
    reply({ meeting: {} });
    press('Save changes');
    await waitFor(() => expect(onDone).toHaveBeenCalledTimes(1));
    expect(sent(0)).toMatchObject({
      expected: { scheduledStart: opened.scheduledStart, scheduledEnd: null },
    });
    expect(sent(0)).not.toHaveProperty('scheduledStart');

    cleanup();
    render(form());
    press('Save changes');
    expect(onDone).toHaveBeenLastCalledWith(null);
    expect(fetch).toHaveBeenCalledTimes(1);
  });

  it('keeps the edits after each clash, and never sends a field left alone', async () => {
    const { container, rerender } = render(form());
    type('Title', 'Mine');
    refuse();
    press('Save changes');
    expect((await screen.findByRole('alert')).textContent).toMatch(/were not saved/);
    rerender(form({ title: 'Theirs', location: 'Hall' }));
    expect(screen.getByRole('region', { name: 'Saved meeting' }).textContent).toContain(
      'Title: Theirs',
    );
    const { violations } = await axe.run(container, {
      runOnly: { type: 'tag', values: ['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa'] },
    });
    expect(violations).toEqual([]);

    // Changed yet again before this person saved.
    refuse();
    press('Replace these with my changes');
    await waitFor(() => expect(navigation.refresh).toHaveBeenCalledTimes(2));
    rerender(form({ title: 'Theirs again', location: 'Library' }));
    reply({ meeting: {} });
    press('Replace these with my changes');
    await waitFor(() => expect(onDone).toHaveBeenCalledWith('Meeting changed.'));
    expect(sent(2)).toEqual({ title: 'Mine', expected: { title: 'Theirs again' } });
  });

  it('can take the saved details, and says when a meeting was held', async () => {
    const { rerender } = render(form());
    type('Title', 'Mine');
    refuse();
    press('Save changes');
    await screen.findByRole('alert');
    rerender(form({ title: 'Theirs' }));
    press('Discard mine and use this one');
    expect(screen.getByLabelText<HTMLInputElement>('Title').value).toBe('Theirs');
    type('Location (optional)', 'Hall');
    reply({ code: 'MEETING_HELD' }, 409);
    press('Save changes');
    expect(await screen.findByText(/has minutes or a recorded outcome/)).toBeTruthy();
    expect(onDone).not.toHaveBeenCalled();
  });
});
