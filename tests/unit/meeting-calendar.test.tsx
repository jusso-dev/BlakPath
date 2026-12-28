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
import {
  describeRecurrence,
  formatReminderLead,
} from '@/components/calendar/calendar-event-detail';
import { MeetingCalendar } from '@/components/calendar/meeting-calendar';

const navigation = vi.hoisted(() => ({ refresh: vi.fn(), push: vi.fn() }));

vi.mock('next/navigation', () => ({
  useRouter: () => navigation,
}));

function todayIsoAt(hour: number, minute = 0): string {
  const d = new Date();
  d.setHours(hour, minute, 0, 0);
  return d.toISOString();
}

beforeEach(() => {
  navigation.refresh.mockClear();
  vi.stubGlobal('fetch', vi.fn());
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('calendar formatting helpers', () => {
  it('formats reminder lead times in human-readable units', () => {
    expect(formatReminderLead(0)).toBe('At event start');
    expect(formatReminderLead(15)).toBe('15 minutes before');
    expect(formatReminderLead(60)).toBe('1 hour before');
    expect(formatReminderLead(120)).toBe('2 hours before');
    expect(formatReminderLead(1440)).toBe('1 day before');
    expect(formatReminderLead(2880)).toBe('2 days before');
    expect(formatReminderLead(10080)).toBe('1 week before');
  });

  it('describes RRULE recurrence cleanly', () => {
    expect(describeRecurrence(null)).toBeNull();
    expect(describeRecurrence('FREQ=WEEKLY;COUNT=4')).toBe('Weekly · 4 occurrences');
    expect(describeRecurrence('FREQ=DAILY;COUNT=1')).toBe('Daily · 1 occurrence');
  });
});

describe('MeetingCalendar UI', () => {
  it('switches to Day view and displays all-day and timed events', async () => {
    render(
      <MeetingCalendar
        events={[
          {
            id: 'mtg-1',
            title: 'Committee sitting',
            start: todayIsoAt(10, 0),
            end: todayIsoAt(11, 30),
            status: 'scheduled',
            location: 'Council hall',
            href: '/meetings/mtg-1',
          },
        ]}
        calendarEvents={[
          {
            id: 'cal-allday',
            title: 'Community open day',
            start: todayIsoAt(9, 0),
            allDay: true,
            status: 'scheduled',
            location: 'Main office',
          },
        ]}
      />,
    );

    const dayButton = await screen.findByRole('button', { name: 'Day' });
    fireEvent.click(dayButton);

    expect(screen.getByLabelText('Day view')).toBeTruthy();
    expect(screen.getByText('Community open day')).toBeTruthy();
    expect(screen.getByText(/Committee sitting/)).toBeTruthy();
    expect(screen.getByRole('button', { name: 'Previous day' })).toBeTruthy();
    expect(screen.getByRole('button', { name: 'Next day' })).toBeTruthy();
  });

  it('expands recurring calendar events across occurrences in Agenda view', async () => {
    render(
      <MeetingCalendar
        events={[]}
        calendarEvents={[
          {
            id: 'cal-recur',
            title: 'Weekly intake clinic',
            start: todayIsoAt(14, 0),
            end: todayIsoAt(15, 0),
            status: 'scheduled',
            rrule: 'FREQ=WEEKLY;COUNT=3',
          },
        ]}
      />,
    );

    fireEvent.click(await screen.findByRole('button', { name: 'Agenda' }));
    const matches = screen.getAllByText('Weekly intake clinic');
    expect(matches).toHaveLength(3);
  });

  it('creates an event with recurrence and resource and updates the view immediately', async () => {
    const fetchMock = vi.mocked(fetch);
    const createdStart = todayIsoAt(13, 0);
    fetchMock.mockResolvedValueOnce(
      new Response(
        JSON.stringify({
          event: {
            id: 'cal-new',
            title: 'Elder consultation',
            description: 'Tea provided',
            location: 'Community room',
            resource: 'Room A',
            startAt: createdStart,
            endAt: null,
            allDay: false,
            rrule: 'FREQ=WEEKLY;COUNT=2',
            exdate: null,
            timezone: 'Australia/Sydney',
            status: 'scheduled',
          },
          conflicts: [],
        }),
        { status: 201, headers: { 'content-type': 'application/json' } },
      ),
    );

    render(<MeetingCalendar events={[]} calendarEvents={[]} />);

    fireEvent.change(await screen.findByLabelText('Event title'), {
      target: { value: 'Elder consultation' },
    });
    const d = new Date(createdStart);
    const pad = (n: number) => String(n).padStart(2, '0');
    const localInput = `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
    fireEvent.change(screen.getByLabelText('Start'), { target: { value: localInput } });
    fireEvent.change(screen.getByLabelText('Resource (optional)'), {
      target: { value: 'Room A' },
    });
    fireEvent.change(screen.getByLabelText('Repeats'), {
      target: { value: 'WEEKLY' },
    });
    fireEvent.change(screen.getByLabelText('Occurrences'), {
      target: { value: '2' },
    });

    fireEvent.click(screen.getByRole('button', { name: 'Create event' }));

    expect(await screen.findByText('Event created.')).toBeTruthy();
    expect(fetchMock).toHaveBeenCalledWith(
      '/api/calendar/events',
      expect.objectContaining({ method: 'POST' }),
    );
    const body = JSON.parse(String(fetchMock.mock.calls[0]?.[1]?.body)) as Record<
      string,
      unknown
    >;
    expect(body.title).toBe('Elder consultation');
    expect(body.resource).toBe('Room A');
    expect(body.rrule).toBe('FREQ=WEEKLY;COUNT=2');
    expect(navigation.refresh).toHaveBeenCalled();
  });

  it('opens event details, displays attendees and reminders, and supports RSVP & reminders', async () => {
    const fetchMock = vi.mocked(fetch);
    const eventStart = todayIsoAt(11, 0);
    const detailPayload = {
      event: {
        id: 'cal-1',
        title: 'Intake clinic',
        description: 'Support walk-in applicants',
        location: 'Office',
        resource: 'Room 2',
        startAt: eventStart,
        endAt: todayIsoAt(12, 0),
        allDay: false,
        rrule: null,
        exdate: null,
        timezone: 'Australia/Sydney',
        status: 'scheduled',
      },
      attendees: [
        {
          id: 'att-1',
          userId: 'user-self',
          email: null,
          displayName: 'Case Officer',
          responseStatus: 'needs-action',
        },
        {
          id: 'att-2',
          userId: null,
          email: 'guest@example.test',
          displayName: 'Community Elder',
          responseStatus: 'tentative',
        },
      ],
      reminders: [
        {
          id: 'rem-1',
          minutesBefore: 30,
          channel: 'in-app',
          sentAt: null,
        },
      ],
    };

    // Initial GET details
    fetchMock.mockResolvedValueOnce(
      new Response(JSON.stringify(detailPayload), {
        status: 200,
        headers: { 'content-type': 'application/json' },
      }),
    );
    // PATCH RSVP
    fetchMock.mockResolvedValueOnce(
      new Response(
        JSON.stringify({ attendee: { id: 'att-1', responseStatus: 'accepted' } }),
        {
          status: 200,
          headers: { 'content-type': 'application/json' },
        },
      ),
    );
    // Reload GET details after RSVP
    fetchMock.mockResolvedValueOnce(
      new Response(
        JSON.stringify({
          ...detailPayload,
          attendees: [
            { ...detailPayload.attendees[0], responseStatus: 'accepted' },
            detailPayload.attendees[1],
          ],
        }),
        { status: 200, headers: { 'content-type': 'application/json' } },
      ),
    );
    // POST add reminder
    fetchMock.mockResolvedValueOnce(
      new Response(
        JSON.stringify({
          reminder: { id: 'rem-2', minutesBefore: 1440, channel: 'email', sentAt: null },
        }),
        { status: 201, headers: { 'content-type': 'application/json' } },
      ),
    );
    // Reload GET details after reminder
    fetchMock.mockResolvedValueOnce(
      new Response(
        JSON.stringify({
          ...detailPayload,
          reminders: [
            detailPayload.reminders[0],
            { id: 'rem-2', minutesBefore: 1440, channel: 'email', sentAt: null },
          ],
        }),
        { status: 200, headers: { 'content-type': 'application/json' } },
      ),
    );

    render(
      <MeetingCalendar
        events={[]}
        calendarEvents={[
          {
            id: 'cal-1',
            title: 'Intake clinic',
            start: eventStart,
            status: 'scheduled',
          },
        ]}
        canCreateEvent
        canUpdateEvent
        canDeleteEvent={false}
        currentUserId="user-self"
      />,
    );

    fireEvent.click(await screen.findByRole('button', { name: 'Agenda' }));
    fireEvent.click(screen.getByRole('button', { name: 'Intake clinic' }));

    expect(await screen.findByLabelText('Event details')).toBeTruthy();
    expect(await screen.findByText('Support walk-in applicants')).toBeTruthy();
    expect(screen.getByText('Community Elder')).toBeTruthy();
    expect(
      screen.getByRole('button', { name: 'Remove 30 minutes before reminder' }),
    ).toBeTruthy();
    expect(screen.queryByRole('button', { name: /delete event/i })).toBeNull();

    // Update RSVP
    fireEvent.change(screen.getByLabelText('RSVP for Case Officer'), {
      target: { value: 'accepted' },
    });
    expect(await screen.findByText('Attendance response saved.')).toBeTruthy();

    // Add reminder
    fireEvent.change(screen.getByLabelText('When'), { target: { value: '1440' } });
    fireEvent.change(screen.getByLabelText('Channel'), { target: { value: 'email' } });
    fireEvent.click(screen.getByRole('button', { name: 'Add reminder' }));

    await waitFor(() => {
      expect(
        screen.getByRole('button', { name: 'Remove 1 day before reminder' }),
      ).toBeTruthy();
    });
  });

  it('hides create and move forms when the viewer lacks write permissions', async () => {
    render(
      <MeetingCalendar
        events={[]}
        calendarEvents={[]}
        canCreateEvent={false}
        canUpdateEvent={false}
      />,
    );

    await screen.findByRole('button', { name: 'Week' });
    expect(screen.queryByLabelText('Create calendar event')).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Week' }));
    expect(screen.queryByLabelText('Move calendar event')).toBeNull();
  });

  it('omits unchanged timestamps and UNTIL recurrence rules on title-only edit and preserves active edits across RSVP refresh', async () => {
    const fetchMock = vi.mocked(fetch);
    const preciseStart = '2026-10-20T12:00:30.000Z';
    const preciseEnd = '2026-10-20T13:00:45.000Z';
    const untilDate = new Date(Date.now() + 30 * 86_400_000)
      .toISOString()
      .replace(/[-:]/g, '')
      .replace(/\.\d{3}Z$/, 'Z');
    const untilRule = `FREQ=WEEKLY;UNTIL=${untilDate}`;
    const basePayload = {
      event: {
        id: 'cal-precise',
        title: 'Weekly yarning circle',
        description: null,
        location: 'Hall',
        resource: null,
        startAt: preciseStart,
        endAt: preciseEnd,
        allDay: false,
        rrule: untilRule,
        exdate: null,
        timezone: 'Australia/Sydney',
        status: 'scheduled',
      },
      attendees: [
        {
          id: 'att-1',
          userId: 'user-self',
          email: null,
          displayName: 'Chair',
          responseStatus: 'needs-action',
        },
      ],
      reminders: [],
    };

    // 1. Initial details GET
    fetchMock.mockResolvedValueOnce(
      new Response(JSON.stringify(basePayload), {
        status: 200,
        headers: { 'content-type': 'application/json' },
      }),
    );
    // 2. RSVP PATCH
    fetchMock.mockResolvedValueOnce(
      new Response(
        JSON.stringify({ attendee: { id: 'att-1', responseStatus: 'accepted' } }),
        { status: 200, headers: { 'content-type': 'application/json' } },
      ),
    );
    // 3. Reload details GET after RSVP
    fetchMock.mockResolvedValueOnce(
      new Response(
        JSON.stringify({
          ...basePayload,
          attendees: [{ ...basePayload.attendees[0], responseStatus: 'accepted' }],
        }),
        { status: 200, headers: { 'content-type': 'application/json' } },
      ),
    );
    // 4. Save title-only edit PATCH
    fetchMock.mockResolvedValueOnce(
      new Response(
        JSON.stringify({
          event: { ...basePayload.event, title: 'Updated yarning circle' },
          conflicts: [],
        }),
        { status: 200, headers: { 'content-type': 'application/json' } },
      ),
    );

    render(
      <MeetingCalendar
        events={[]}
        calendarEvents={[
          {
            id: 'cal-precise',
            title: 'Weekly yarning circle',
            start: todayIsoAt(10, 0),
            status: 'scheduled',
            rrule: untilRule,
          },
        ]}
        canUpdateEvent
        currentUserId="user-self"
      />,
    );

    // Recurring event is not draggable in Week view
    fireEvent.click(await screen.findByRole('button', { name: 'Week' }));
    const weekButtons = screen.getAllByRole('button', { name: /Weekly yarning circle/ });
    const weekListItem = weekButtons[0]?.closest('li');
    expect(weekListItem?.getAttribute('draggable')).toBe('false');

    // Open details and begin editing
    fireEvent.click(weekButtons[0]!);
    expect(await screen.findByLabelText('Event details')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Edit event' }));

    const titleInput = screen.getByLabelText('Title') as HTMLInputElement;
    fireEvent.change(titleInput, { target: { value: 'Updated yarning circle' } });

    // Trigger RSVP while edit form is open — unsaved title edit must survive
    fireEvent.change(screen.getByLabelText('RSVP for Chair'), {
      target: { value: 'accepted' },
    });
    expect(await screen.findByText('Attendance response saved.')).toBeTruthy();
    expect((screen.getByLabelText('Title') as HTMLInputElement).value).toBe(
      'Updated yarning circle',
    );

    // Save edit — unchanged startAt, endAt, and UNTIL rrule must be omitted
    fireEvent.click(screen.getByRole('button', { name: 'Save changes' }));
    expect(await screen.findByText('Event updated.')).toBeTruthy();
    const patchCall = fetchMock.mock.calls.find(
      ([url, init]) =>
        url === '/api/calendar/events/cal-precise' && init?.method === 'PATCH',
    );
    const patchBody = JSON.parse(String(patchCall?.[1]?.body)) as Record<string, unknown>;
    // Nothing else is sent, so a colleague's other changes are left alone.
    expect(patchBody).toEqual({
      title: 'Updated yarning circle',
      expected: { title: 'Weekly yarning circle' },
    });
  });

  it('reports mutation success even when detail refresh fails, and retires local overrides on server refresh', async () => {
    const fetchMock = vi.mocked(fetch);
    const eventStart = todayIsoAt(11, 0);
    const detailPayload = {
      event: {
        id: 'cal-1',
        title: 'Intake clinic',
        description: null,
        location: 'Office',
        resource: null,
        startAt: eventStart,
        endAt: todayIsoAt(12, 0),
        allDay: false,
        rrule: null,
        exdate: null,
        timezone: 'Australia/Sydney',
        status: 'scheduled',
      },
      attendees: [],
      reminders: [],
    };

    // Initial GET
    fetchMock.mockResolvedValueOnce(
      new Response(JSON.stringify(detailPayload), {
        status: 200,
        headers: { 'content-type': 'application/json' },
      }),
    );
    // POST reminder succeeds
    fetchMock.mockResolvedValueOnce(
      new Response(JSON.stringify({ reminder: { id: 'rem-1' } }), {
        status: 201,
        headers: { 'content-type': 'application/json' },
      }),
    );
    // Follow-up GET fails
    fetchMock.mockRejectedValueOnce(new Error('network blip'));

    const { rerender } = render(
      <MeetingCalendar
        events={[]}
        calendarEvents={[
          { id: 'cal-1', title: 'Intake clinic', start: eventStart, status: 'scheduled' },
        ]}
        canUpdateEvent
      />,
    );

    fireEvent.click(await screen.findByRole('button', { name: 'Agenda' }));
    fireEvent.click(screen.getByRole('button', { name: 'Intake clinic' }));
    expect(await screen.findByLabelText('Event details')).toBeTruthy();

    fireEvent.click(screen.getByRole('button', { name: 'Add reminder' }));
    expect(
      await screen.findByText(
        'Reminder added. Could not refresh details; reopen to view the latest list.',
      ),
    ).toBeTruthy();
    expect(screen.queryByText('Could not add reminder.')).toBeNull();

    // Server prop refresh supersedes prior optimistic overrides
    rerender(
      <MeetingCalendar
        events={[]}
        calendarEvents={[
          {
            id: 'cal-1',
            title: 'Server updated clinic',
            start: eventStart,
            status: 'scheduled',
          },
        ]}
        canUpdateEvent
      />,
    );
    expect(screen.getByRole('button', { name: 'Server updated clinic' })).toBeTruthy();
  });

  it('says what an import left out', async () => {
    vi.mocked(fetch).mockResolvedValue(
      Response.json({
        created: 3,
        alreadyHere: 4,
        cancelled: 1,
        unreadable: 2,
        repeating: 1,
      }),
    );
    const { container } = render(<MeetingCalendar events={[]} />);
    const input = container.querySelector('input[type="file"]');
    if (!input) throw new Error('Expected a file input.');
    const file = new File(['BEGIN:VCALENDAR'], 'meetings.ics', { type: 'text/calendar' });
    fireEvent.change(input, { target: { files: [file] } });
    expect(
      await screen.findByText(
        'Imported 3 meetings. 1 meeting repeats: only the first date was added. Left out 4 already in BlakPath. Left out 1 cancelled. Left out 2 because the time could not be read. Add them by hand.',
      ),
    ).toBeTruthy();
  });

  describe('when someone else has changed the event', () => {
    const event = {
      id: 'cal-1',
      title: 'Clinic',
      description: null,
      location: 'Hall',
      resource: null,
      startAt: todayIsoAt(10, 0),
      endAt: null,
      allDay: false,
      rrule: null,
      exdate: null,
      timezone: 'Australia/Sydney',
      status: 'scheduled',
    };
    const reply = (body: unknown, status = 200) =>
      vi.mocked(fetch).mockResolvedValueOnce(Response.json(body, { status }));
    const details = (change: Partial<Record<keyof typeof event, unknown>> = {}) =>
      reply({ event: { ...event, ...change }, attendees: [], reminders: [] });
    const refuse = () => reply({ code: 'CONCURRENCY_CONFLICT', error: 'Changed.' }, 409);
    const sent = (call: number) =>
      JSON.parse(String(vi.mocked(fetch).mock.calls[call]?.[1]?.body)) as unknown;
    const press = (name: string) => fireEvent.click(screen.getByRole('button', { name }));
    const titleInput = () => screen.getByLabelText<HTMLInputElement>('Title');

    const page = (change: { startAt?: string } = {}) => (
      <MeetingCalendar
        events={[]}
        calendarEvents={[
          {
            id: 'cal-1',
            title: 'Clinic',
            start: change.startAt ?? event.startAt,
            end: null,
            status: 'scheduled',
            allDay: false,
            rrule: null,
          },
        ]}
        canUpdateEvent
      />
    );

    async function openEditForm(change: Parameters<typeof details>[0] = {}) {
      details(change);
      const view = render(page());
      fireEvent.click(await screen.findByRole('button', { name: 'Week' }));
      fireEvent.click(screen.getAllByRole('button', { name: /Clinic/ })[0]!);
      fireEvent.click(await screen.findByRole('button', { name: 'Edit event' }));
      return view;
    }

    it('keeps the edits, shows what is saved, and replaces it only when asked', async () => {
      const { container } = await openEditForm();
      fireEvent.change(titleInput(), { target: { value: 'My title' } });
      // The form for adding an event has a box with the same label.
      const form = within(screen.getByRole('form', { name: 'Edit calendar event' }));
      fireEvent.change(form.getByLabelText('End (optional)'), {
        target: { value: `${event.startAt.slice(0, 4)}-12-31T23:00` },
      });
      refuse();
      details({ title: 'Their title', status: 'cancelled', location: 'Office' });
      press('Save changes');
      const saved = await screen.findByRole('region', { name: 'Saved event' });
      // A change to the end is checked against everything that says when it is.
      expect(sent(1)).toMatchObject({
        title: 'My title',
        expected: {
          title: 'Clinic',
          startAt: event.startAt,
          endAt: null,
          allDay: false,
          rrule: null,
        },
      });
      expect(titleInput().value).toBe('My title');
      expect(saved.textContent).toContain('Title: Their title');
      expect(saved.textContent).toContain('When: ');
      // Not something this person is changing, so there is nothing to choose.
      expect(saved.textContent).not.toContain('Location');
      const results = await axe.run(container, {
        runOnly: { type: 'tag', values: ['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa'] },
      });
      expect(results.violations).toEqual([]);

      reply({ event: { ...event, title: 'My title', status: 'cancelled' } });
      press('Replace these with my changes');
      expect(await screen.findByText('Event updated.')).toBeTruthy();
      expect(sent(3)).toMatchObject({ expected: { title: 'Their title' } });
      expect(sent(3)).not.toHaveProperty('status');
      expect(sent(3)).not.toHaveProperty('location');
    });

    it('can take the saved event, and says when it cannot be loaded', async () => {
      await openEditForm();
      fireEvent.change(titleInput(), { target: { value: 'My title' } });
      refuse();
      reply({}, 503);
      press('Save changes');
      expect(await screen.findByText(/newer event could not be loaded/)).toBeTruthy();
      expect(titleInput().value).toBe('My title');
      refuse();
      details({ title: 'Their title' });
      press('Save changes');
      fireEvent.click(
        await screen.findByRole('button', { name: 'Discard mine and use this one' }),
      );
      expect(titleInput().value).toBe('Their title');
      expect(screen.queryByRole('region', { name: 'Saved event' })).toBeNull();
      // Nothing is left to save, so nothing is sent.
      const calls = vi.mocked(fetch).mock.calls.length;
      press('Save changes');
      expect(await screen.findByText('Nothing was changed.')).toBeTruthy();
      expect(vi.mocked(fetch).mock.calls).toHaveLength(calls);
    });

    it('still replaces a field after its first value is put back', async () => {
      await openEditForm();
      fireEvent.change(titleInput(), { target: { value: 'My title' } });
      refuse();
      details({ title: 'Their title' });
      press('Save changes');
      await screen.findByRole('region', { name: 'Saved event' });
      fireEvent.change(titleInput(), { target: { value: 'Clinic' } });
      reply({ event });
      press('Replace these with my changes');
      expect(await screen.findByText('Event updated.')).toBeTruthy();
      expect(sent(3)).toEqual({ title: 'Clinic', expected: { title: 'Their title' } });
    });

    it('keeps the comparison open while the start time is being retyped', async () => {
      await openEditForm();
      const form = within(screen.getByRole('form', { name: 'Edit calendar event' }));
      const start = form.getByLabelText<HTMLInputElement>('Start');
      const typed = start.value;
      fireEvent.change(start, { target: { value: '2027-02-01T09:00' } });
      refuse();
      details({ startAt: todayIsoAt(15, 0) });
      press('Save changes');
      await screen.findByRole('region', { name: 'Saved event' });
      fireEvent.change(start, { target: { value: '' } });
      expect(screen.getByRole('region', { name: 'Saved event' })).toBeTruthy();
      fireEvent.change(start, { target: { value: typed } });
      reply({ event });
      press('Replace these with my changes');
      expect(await screen.findByText('Event updated.')).toBeTruthy();
      expect(sent(3)).toMatchObject({
        startAt: event.startAt,
        expected: { startAt: todayIsoAt(15, 0) },
      });
    });

    it('sends nothing for blank text or repeats put back as they were', async () => {
      await openEditForm({ location: '', description: ' ' });
      const repeats = within(
        screen.getByRole('form', { name: 'Edit calendar event' }),
      ).getByLabelText('Repeats');
      fireEvent.change(repeats, { target: { value: 'DAILY' } });
      fireEvent.change(repeats, { target: { value: 'none' } });
      press('Save changes');
      expect(await screen.findByText('Nothing was changed.')).toBeTruthy();
      expect(fetch).toHaveBeenCalledTimes(1);
    });

    it('refuses a drag of an event someone else has changed, and keeps an open edit', async () => {
      const { rerender } = await openEditForm();
      fireEvent.change(titleInput(), { target: { value: 'My title' } });
      fireEvent.change(screen.getByLabelText(/^Event$/), { target: { value: 'cal-1' } });
      fireEvent.change(screen.getByLabelText(/new date/i), {
        target: { value: '2027-02-01' },
      });
      refuse();
      press('Move event');
      expect(await screen.findByText(/already changed this event/)).toBeTruthy();
      expect(sent(1)).toMatchObject({
        expected: { startAt: event.startAt, allDay: false, rrule: null },
      });

      // The refreshed calendar has the new time, and the panel reads it again.
      const moved = { startAt: todayIsoAt(15, 0) };
      details(moved);
      rerender(page(moved));
      await waitFor(() => expect(fetch).toHaveBeenCalledTimes(3));
      await screen.findByText(new Date(moved.startAt).toLocaleString('en-AU'));
      expect(titleInput().value).toBe('My title');
    });
  });
});
