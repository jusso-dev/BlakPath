import Link from 'next/link';
import { usePathname, useRouter, useSearchParams } from 'next/navigation';
import { useCallback, useEffect, useMemo, useRef, useState, useTransition } from 'react';
import { RefreshCw, Repeat, X } from 'lucide-react';
import {
  CalendarEventDetail,
  describeRecurrence,
  type CalendarDetailEvent,
  type CalendarDetailStaffOption,
} from '@/components/calendar/calendar-event-detail';
import {
  OutlookSyncDialog,
  type OutlookConnectionStatus,
} from '@/components/calendar/outlook-sync-dialog';
import { Alert } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import { expandOccurrences } from '@/domains/calendar/recurrence';
import { cn } from '@/lib/utils';

/**
 * RangerOS-parity calendar: month + week + day + agenda views, recurrence
 * expansion, event creation/editing, attendee RSVP & reminders, resource-conflict
 * feedback, plus `.ics` import/export. Times stored UTC, displayed in viewer
 * local zone. Committee meetings arrive as `events`; general calendar events
 * arrive as `calendarEvents` (same shape).
 */

export interface CalendarEvent {
  id: string;
  title: string;
  /** ISO 8601 start timestamp. */
  start: string;
  /** ISO 8601 end timestamp, if any. */
  end?: string | null;
  status: string;
  location?: string | null;
  description?: string | null;
  resource?: string | null;
  allDay?: boolean;
  rrule?: string | null;
  exdate?: string | null;
  timezone?: string;
  /** Committee meetings link into the sitting. Calendar events do not. */
  href?: string;
}

interface ExpandedCalendarItem extends CalendarEvent {
  /** Stable React key unique per occurrence. */
  occurrenceKey: string;
  /** True when generated from an RRULE series. */
  recurring: boolean;
}

const WEEKDAYS = ['Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat', 'Sun'] as const;
const DAY_HOURS = Array.from({ length: 13 }, (_, index) => index + 7); // 07:00 – 19:00

type CalendarView = 'month' | 'week' | 'day' | 'agenda';

function ymd(date: Date): string {
  return `${date.getFullYear()}-${String(date.getMonth() + 1).padStart(2, '0')}-${String(
    date.getDate(),
  ).padStart(2, '0')}`;
}

function startOfDay(date: Date): Date {
  return new Date(date.getFullYear(), date.getMonth(), date.getDate(), 0, 0, 0, 0);
}

function endOfDay(date: Date): Date {
  return new Date(date.getFullYear(), date.getMonth(), date.getDate(), 23, 59, 59, 999);
}

/** Days (Mon-anchored) that make up the 6-week grid containing `month`. */
function monthGrid(year: number, month: number): Date[] {
  const first = new Date(year, month, 1);
  const offset = (first.getDay() + 6) % 7;
  const gridStart = new Date(year, month, 1 - offset);
  return Array.from({ length: 42 }, (_, i) => {
    const d = new Date(gridStart);
    d.setDate(gridStart.getDate() + i);
    return d;
  });
}

/** Monday-starting 7 days containing `anchor`. */
function weekDays(anchor: Date): Date[] {
  const offset = (anchor.getDay() + 6) % 7;
  const monday = new Date(anchor);
  monday.setDate(anchor.getDate() - offset);
  return Array.from({ length: 7 }, (_, i) => {
    const d = new Date(monday);
    d.setDate(monday.getDate() + i);
    return d;
  });
}

const MONTH_NAMES = [
  'January',
  'February',
  'March',
  'April',
  'May',
  'June',
  'July',
  'August',
  'September',
  'October',
  'November',
  'December',
];

function formatTime(iso: string): string {
  return new Date(iso).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
}

function formatHourLabel(hour: number): string {
  const sample = new Date(2026, 0, 1, hour, 0, 0, 0);
  return sample.toLocaleTimeString('en-AU', { hour: 'numeric', minute: '2-digit' });
}

function expandForWindow(
  items: readonly CalendarEvent[],
  from: Date,
  to: Date,
): ExpandedCalendarItem[] {
  const out: ExpandedCalendarItem[] = [];
  for (const item of items) {
    const start = new Date(item.start);
    const end = item.end ? new Date(item.end) : null;
    if (item.rrule) {
      const occurrences = expandOccurrences({
        start,
        end,
        rrule: item.rrule,
        exdate: item.exdate ?? null,
        timezone: item.timezone ?? null,
        from,
        to,
      });
      for (const occ of occurrences) {
        out.push({
          ...item,
          start: occ.start.toISOString(),
          end: occ.end ? occ.end.toISOString() : null,
          occurrenceKey: `${item.id}::${occ.start.toISOString()}`,
          recurring: true,
        });
      }
    } else if (start >= from && start <= to) {
      out.push({
        ...item,
        occurrenceKey: `${item.id}::${item.start}`,
        recurring: false,
      });
    }
  }
  return out;
}

function detailToCalendarEvent(event: CalendarDetailEvent): CalendarEvent {
  return {
    id: event.id,
    title: event.title,
    start: event.startAt,
    end: event.endAt,
    status: event.status,
    location: event.location,
    description: event.description,
    resource: event.resource,
    allDay: event.allDay,
    rrule: event.rrule,
    exdate: event.exdate,
    timezone: event.timezone,
  };
}

function EventLabel({
  event,
  withTime,
  onSelectCalendarEvent,
}: {
  event: ExpandedCalendarItem;
  withTime: boolean;
  onSelectCalendarEvent?: ((eventId: string) => void) | undefined;
}) {
  const timePrefix = event.allDay ? 'All day' : formatTime(event.start);
  const text = withTime ? `${timePrefix} ${event.title}` : event.title;
  if (event.href) {
    return (
      <Link href={event.href} className="underline-offset-2 hover:underline">
        {text}
      </Link>
    );
  }
  if (onSelectCalendarEvent) {
    return (
      <button
        type="button"
        onClick={() => onSelectCalendarEvent(event.id)}
        className="w-full truncate text-left underline-offset-2 hover:underline"
      >
        {text}
      </button>
    );
  }
  return text;
}

/** What an import did, including anything the person needs to check or add. */
function importSummary(result: {
  created?: number;
  alreadyHere?: number;
  cancelled?: number;
  unreadable?: number;
  repeating?: number;
}): string {
  const meetings = (count: number) => `${count} meeting${count === 1 ? '' : 's'}`;
  const parts = [`Imported ${meetings(result.created ?? 0)}.`];
  if (result.repeating) {
    parts.push(
      `${meetings(result.repeating)} repeat${result.repeating === 1 ? 's' : ''}: only the first date was added.`,
    );
  }
  if (result.alreadyHere) {
    parts.push(`Left out ${result.alreadyHere} already in BlakPath.`);
  }
  if (result.cancelled) parts.push(`Left out ${result.cancelled} cancelled.`);
  if (result.unreadable) {
    parts.push(
      `Left out ${result.unreadable} because the time could not be read. Add ${result.unreadable === 1 ? 'it' : 'them'} by hand.`,
    );
  }
  return parts.join(' ');
}

function describeOutlookCallbackError(reason: string | null): string {
  switch (reason) {
    case 'access_denied':
    case 'cancelled':
      return 'Microsoft sign-in was cancelled before calendar access was granted.';
    case 'invalid_state':
    case 'state_mismatch':
    case 'expired_state':
      return 'Your sign-in session expired before returning to BlakPath. Please try connecting again.';
    case 'not_configured':
      return 'Microsoft Outlook sync is not configured for this environment.';
    case 'no_refresh_token':
    case 'token_exchange_failed':
      return 'Microsoft did not complete calendar authorisation. Please try again.';
    case 'permission_denied':
    case 'forbidden':
      return 'You do not have permission to connect Microsoft Outlook sync.';
    case 'missing_code':
      return 'Microsoft did not return an authorisation code. Please try again.';
    default:
      return 'Could not connect Microsoft Outlook. Please try again.';
  }
}

export function MeetingCalendar({
  events,
  calendarEvents = [],
  canCreateEvent = true,
  canUpdateEvent = true,
  canDeleteEvent = false,
  canImportMeetings = false,
  currentUserId,
  staffOptions = [],
  onReload,
}: {
  events: CalendarEvent[];
  calendarEvents?: CalendarEvent[];
  canCreateEvent?: boolean;
  canUpdateEvent?: boolean;
  canDeleteEvent?: boolean;
  canImportMeetings?: boolean;
  currentUserId?: string;
  staffOptions?: readonly CalendarDetailStaffOption[];
  onReload?: () => void;
}) {
  const router = useRouter();
  const pathname = usePathname();
  const searchParams = useSearchParams();
  const now = useMemo(() => new Date(), []);
  const [view, setView] = useState({ year: now.getFullYear(), month: now.getMonth() });
  const [mode, setMode] = useState<CalendarView>('month');
  const [weekAnchor, setWeekAnchor] = useState<Date>(now);
  const [dayAnchor, setDayAnchor] = useState<Date>(now);
  const [outlookDialogOpen, setOutlookDialogOpen] = useState(false);
  const [outlookStatus, setOutlookStatus] = useState<OutlookConnectionStatus | null>(
    null,
  );
  const [outlookBanner, setOutlookBanner] = useState<{
    tone: 'success' | 'destructive';
    title: string;
    message: string;
  } | null>(null);
  const [overlay, setOverlay] = useState<{
    serverRef: CalendarEvent[];
    created: CalendarEvent[];
    updated: Record<string, CalendarEvent>;
    deleted: string[];
  }>(() => ({
    serverRef: calendarEvents,
    created: [],
    updated: {},
    deleted: [],
  }));
  const [selectedEventId, setSelectedEventId] = useState<string | null>(null);
  const [pending, startTransition] = useTransition();
  const [importMessage, setImportMessage] = useState<string | null>(null);
  const [createMessage, setCreateMessage] = useState<string | null>(null);
  const [title, setTitle] = useState('');
  const [startAt, setStartAt] = useState('');
  const [endAt, setEndAt] = useState('');
  const [allDay, setAllDay] = useState(false);
  const [location, setLocation] = useState('');
  const [resource, setResource] = useState('');
  const [description, setDescription] = useState('');
  const [repeatFreq, setRepeatFreq] = useState<'none' | 'DAILY' | 'WEEKLY'>('none');
  const [repeatCount, setRepeatCount] = useState('4');
  const [mounted, setMounted] = useState(false);
  const [moveMessage, setMoveMessage] = useState<string | null>(null);
  const [moveId, setMoveId] = useState('');
  const [moveDate, setMoveDate] = useState('');
  const [dragId, setDragId] = useState<string | null>(null);
  const fileInput = useRef<HTMLInputElement>(null);

  // Merge server props with local mutations only for the current server prop
  // snapshot; once `router.refresh()` delivers a new `calendarEvents` prop,
  // retired local overrides yield to the authoritative server payload.
  const localCalendarEvents = useMemo(() => {
    const active = overlay.serverRef === calendarEvents ? overlay : null;
    const deleted = new Set(active?.deleted ?? []);
    const byId = new Map<string, CalendarEvent>();
    for (const item of calendarEvents) {
      if (!deleted.has(item.id)) byId.set(item.id, item);
    }
    for (const item of active?.created ?? []) {
      if (!deleted.has(item.id)) byId.set(item.id, item);
    }
    for (const [id, item] of Object.entries(active?.updated ?? {})) {
      if (!deleted.has(id)) byId.set(id, item);
    }
    return [...byId.values()];
  }, [calendarEvents, overlay]);

  function recordCreated(item: CalendarEvent) {
    setOverlay((prev) => {
      const base =
        prev.serverRef === calendarEvents
          ? prev
          : { serverRef: calendarEvents, created: [], updated: {}, deleted: [] };
      return { ...base, created: [...base.created, item] };
    });
  }

  function recordUpdated(item: CalendarEvent) {
    setOverlay((prev) => {
      const base =
        prev.serverRef === calendarEvents
          ? prev
          : { serverRef: calendarEvents, created: [], updated: {}, deleted: [] };
      return { ...base, updated: { ...base.updated, [item.id]: item } };
    });
  }

  function recordDeleted(id: string) {
    setOverlay((prev) => {
      const base =
        prev.serverRef === calendarEvents
          ? prev
          : { serverRef: calendarEvents, created: [], updated: {}, deleted: [] };
      return { ...base, deleted: [...base.deleted, id] };
    });
  }

  const refreshCalendar = useCallback(() => {
    if (onReload) {
      onReload();
    } else {
      router.refresh();
    }
  }, [onReload, router]);

  // Time-dependent display (today highlights, local-zone times) must only
  // render on client. Server/client clock or zone skew otherwise causes
  // hydration mismatch and spurious page errors in e2e.
  useEffect(() => {
    // eslint-disable-next-line react-hooks/set-state-in-effect -- client-only mount gate prevents SSR hydration mismatch on time-dependent display
    setMounted(true);
  }, []);

  // Silently fetch Outlook sync status for the toolbar indicator dot.
  // Fails silently on 401/403/500 or network errors so existing calendar
  // flows and tests are unaffected.
  const fetchOutlookStatusSilently = useCallback(async (signal?: AbortSignal) => {
    if (typeof fetch !== 'function') return;
    try {
      const res = await fetch('/api/calendar/outlook', {
        method: 'GET',
        credentials: 'same-origin',
        headers: { Accept: 'application/json' },
        signal,
      });
      if (!res.ok || signal?.aborted) return;
      const payload = (await res.json()) as {
        connection?: { status?: OutlookConnectionStatus } | null;
      };
      if (signal?.aborted) return;
      setOutlookStatus(payload.connection?.status ?? null);
    } catch {
      // Fail silently — Outlook sync status is optional chrome on the toolbar.
    }
  }, []);

  useEffect(() => {
    const controller = new AbortController();
    void fetchOutlookStatusSilently(controller.signal);
    return () => {
      controller.abort();
    };
  }, [fetchOutlookStatusSilently]);

  // Handle OAuth callback query params (?outlook=connected or ?outlook=error&reason=...).
  const outlookParam = searchParams.get('outlook');
  const outlookReasonParam = searchParams.get('reason');
  const searchParamsString = searchParams.toString();

  useEffect(() => {
    if (outlookParam !== 'connected' && outlookParam !== 'error') return;

    if (outlookParam === 'connected') {
      setOutlookBanner({
        tone: 'success',
        title: 'Microsoft Outlook connected',
        message:
          'Your Microsoft Outlook calendar is now connected and syncing with BlakPath.',
      });
      void fetchOutlookStatusSilently();
      refreshCalendar();
    } else {
      setOutlookBanner({
        tone: 'destructive',
        title: 'Could not connect Microsoft Outlook',
        message: describeOutlookCallbackError(outlookReasonParam),
      });
    }

    const nextParams = new URLSearchParams(searchParamsString);
    nextParams.delete('outlook');
    nextParams.delete('reason');
    const query = nextParams.toString();
    router.replace(query ? `${pathname}?${query}` : pathname);
  }, [
    outlookParam,
    outlookReasonParam,
    searchParamsString,
    pathname,
    router,
    fetchOutlookStatusSilently,
    refreshCalendar,
  ]);

  const todayKey = ymd(now);
  const allEvents = useMemo(
    () => [...events, ...localCalendarEvents],
    [events, localCalendarEvents],
  );
  // Only single (non-recurring) general calendar events are draggable/movable
  // via the quick-move path, and only when the viewer can update events.
  // Recurring series are edited from the detail panel so occurrence identity
  // is never overwritten silently.
  const movableEvents = useMemo(
    () => (canUpdateEvent ? localCalendarEvents.filter((e) => !e.rrule) : []),
    [canUpdateEvent, localCalendarEvents],
  );
  const movableIds = useMemo(
    () => new Set(movableEvents.map((e) => e.id)),
    [movableEvents],
  );
  const selectedCalendarEvent = useMemo(
    () =>
      selectedEventId
        ? localCalendarEvents.find((e) => e.id === selectedEventId)
        : undefined,
    [localCalendarEvents, selectedEventId],
  );
  const selectedEventRevision = selectedCalendarEvent
    ? `${selectedCalendarEvent.start}|${selectedCalendarEvent.end ?? ''}|${selectedCalendarEvent.status}`
    : undefined;

  const grid = useMemo(() => monthGrid(view.year, view.month), [view]);
  const week = useMemo(() => weekDays(weekAnchor), [weekAnchor]);

  const monthEventsByDay = useMemo(() => {
    const from = startOfDay(grid[0] ?? now);
    const to = endOfDay(grid[grid.length - 1] ?? now);
    const expanded = expandForWindow(allEvents, from, to);
    const map = new Map<string, ExpandedCalendarItem[]>();
    for (const item of expanded) {
      const key = ymd(new Date(item.start));
      const list = map.get(key);
      if (list) list.push(item);
      else map.set(key, [item]);
    }
    for (const list of map.values()) {
      list.sort((a, b) => +new Date(a.start) - +new Date(b.start));
    }
    return map;
  }, [allEvents, grid, now]);

  const weekEventsByDay = useMemo(() => {
    const from = startOfDay(week[0] ?? now);
    const to = endOfDay(week[week.length - 1] ?? now);
    const expanded = expandForWindow(allEvents, from, to);
    const map = new Map<string, ExpandedCalendarItem[]>();
    for (const item of expanded) {
      const key = ymd(new Date(item.start));
      const list = map.get(key);
      if (list) list.push(item);
      else map.set(key, [item]);
    }
    for (const list of map.values()) {
      list.sort((a, b) => +new Date(a.start) - +new Date(b.start));
    }
    return map;
  }, [allEvents, week, now]);

  const dayEvents = useMemo(() => {
    const from = startOfDay(dayAnchor);
    const to = endOfDay(dayAnchor);
    return expandForWindow(allEvents, from, to).sort(
      (a, b) => +new Date(a.start) - +new Date(b.start),
    );
  }, [allEvents, dayAnchor]);

  const dayAllDayEvents = useMemo(
    () => dayEvents.filter((event) => Boolean(event.allDay)),
    [dayEvents],
  );

  const dayTimedEvents = useMemo(
    () => dayEvents.filter((event) => !event.allDay),
    [dayEvents],
  );

  const dayHours = useMemo(() => {
    const hours = new Set<number>(DAY_HOURS);
    for (const item of dayTimedEvents) {
      hours.add(new Date(item.start).getHours());
    }
    return [...hours].sort((a, b) => a - b);
  }, [dayTimedEvents]);

  const agenda = useMemo(() => {
    // Expand recurring events across [1 year ago, 1 year ahead] and keep
    // all non-recurring events regardless of date so past/far-future records stay visible.
    const from = new Date(now.getTime() - 365 * 86_400_000);
    const to = new Date(now.getTime() + 365 * 86_400_000);
    const expanded: ExpandedCalendarItem[] = [];
    for (const item of allEvents) {
      if (item.rrule) {
        expanded.push(...expandForWindow([item], from, to));
      } else {
        expanded.push({
          ...item,
          occurrenceKey: `${item.id}::${item.start}`,
          recurring: false,
        });
      }
    }
    return expanded.sort((a, b) => +new Date(a.start) - +new Date(b.start)).slice(0, 100);
  }, [allEvents, now]);

  async function moveEvent(eventId: string, targetDay: Date): Promise<void> {
    const current = localCalendarEvents.find((e) => e.id === eventId);
    if (!current || !movableIds.has(eventId)) {
      setMoveMessage('Only calendar events can be moved; meetings stay put.');
      return;
    }
    const from = new Date(current.start);
    const to = new Date(targetDay);
    to.setHours(from.getHours(), from.getMinutes(), 0, 0);
    const shiftMs = to.getTime() - from.getTime();
    const end = current.end
      ? new Date(new Date(current.end).getTime() + shiftMs).toISOString()
      : null;
    try {
      const res = await fetch(`/api/calendar/events/${eventId}`, {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          startAt: to.toISOString(),
          ...(end ? { endAt: end } : {}),
          // Refused if someone else has changed when it is, or made it repeat,
          // since this calendar was loaded.
          expected: {
            startAt: current.start,
            endAt: current.end,
            allDay: current.allDay,
            rrule: current.rrule,
          },
        }),
      });
      if (res.status === 409) {
        const data = (await res.json()) as {
          code?: string;
          conflicts?: { title: string }[];
        };
        if (data.code === 'CONCURRENCY_CONFLICT') {
          setMoveMessage(
            'Someone else has already changed this event, so it was not moved. Check its new time and move it again if needed.',
          );
          router.refresh();
          return;
        }
        const names = (data.conflicts ?? []).map((c) => c.title).join(', ');
        setMoveMessage(`Blocked: resource already booked${names ? ` (${names})` : ''}.`);
        return;
      }
      if (res.status === 403) {
        setMoveMessage('No permission to move events.');
        return;
      }
      if (!res.ok) {
        setMoveMessage('Could not move event.');
        return;
      }
      const data = (await res.json()) as { event?: CalendarDetailEvent };
      if (data.event) {
        recordUpdated(detailToCalendarEvent(data.event));
      }
      setMoveMessage('Event moved.');
      router.refresh();
    } catch {
      setMoveMessage('Could not move event.');
    }
  }

  function onMoveSubmit(e: React.FormEvent) {
    e.preventDefault();
    if (!moveId || !moveDate) {
      setMoveMessage('Choose event and new date.');
      return;
    }
    const [y, m, d] = moveDate.split('-').map(Number);
    if (!y || !m || !d) {
      setMoveMessage('Enter valid date.');
      return;
    }
    startTransition(async () => {
      await moveEvent(moveId, new Date(y, m - 1, d));
    });
  }

  function shiftMonth(delta: number) {
    setView((v) => {
      const d = new Date(v.year, v.month + delta, 1);
      return { year: d.getFullYear(), month: d.getMonth() };
    });
  }

  function shiftWeek(delta: number) {
    setWeekAnchor((a) => {
      const d = new Date(a);
      d.setDate(a.getDate() + delta * 7);
      return d;
    });
  }

  function shiftDay(delta: number) {
    setDayAnchor((a) => {
      const d = new Date(a);
      d.setDate(a.getDate() + delta);
      return d;
    });
  }

  function openDayView(day: Date) {
    setDayAnchor(day);
    setMode('day');
  }

  async function onImportFile(event: React.ChangeEvent<HTMLInputElement>) {
    const file = event.target.files?.[0];
    if (!file) return;
    const text = await file.text();
    startTransition(async () => {
      try {
        const res = await fetch('/api/calendar/import', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ ics: text }),
        });
        if (!res.ok) {
          setImportMessage('Import failed. Check the file and your permissions.');
          return;
        }
        setImportMessage(importSummary(await res.json()));
        router.refresh();
      } catch {
        setImportMessage('Import failed.');
      } finally {
        if (fileInput.current) fileInput.current.value = '';
      }
    });
  }

  async function onCreateEvent(e: React.FormEvent) {
    e.preventDefault();
    if (!title.trim() || !startAt) {
      setCreateMessage('Give event title and start time.');
      return;
    }
    const rrule =
      repeatFreq === 'none'
        ? undefined
        : `FREQ=${repeatFreq};COUNT=${Math.min(365, Math.max(1, Math.trunc(Number(repeatCount) || 4)))}`;
    startTransition(async () => {
      try {
        const res = await fetch('/api/calendar/events', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            title: title.trim(),
            startAt: new Date(startAt).toISOString(),
            ...(endAt ? { endAt: new Date(endAt).toISOString() } : {}),
            ...(allDay ? { allDay: true } : {}),
            ...(location.trim() ? { location: location.trim() } : {}),
            ...(resource.trim() ? { resource: resource.trim() } : {}),
            ...(description.trim() ? { description: description.trim() } : {}),
            ...(rrule ? { rrule } : {}),
          }),
        });
        if (res.status === 401) {
          setCreateMessage('Sign in to create events.');
          return;
        }
        if (res.status === 403) {
          setCreateMessage('No permission to create events.');
          return;
        }
        if (res.status === 409) {
          const data = (await res.json()) as { conflicts?: { title: string }[] };
          const names = (data.conflicts ?? []).map((c) => c.title).join(', ');
          setCreateMessage(
            `Blocked: resource already booked${names ? ` (${names})` : ''}.`,
          );
          return;
        }
        if (!res.ok) {
          setCreateMessage('Could not create event. Check fields.');
          return;
        }
        const data: { event?: CalendarDetailEvent; conflicts?: unknown[] } =
          await res.json();
        if (data.event) {
          recordCreated(detailToCalendarEvent(data.event));
        }
        const conflictCount = Array.isArray(data.conflicts) ? data.conflicts.length : 0;
        setCreateMessage(
          conflictCount > 0
            ? `Event created. Warning: ${conflictCount} resource conflict(s).`
            : 'Event created.',
        );
        setTitle('');
        setStartAt('');
        setEndAt('');
        setAllDay(false);
        setLocation('');
        setResource('');
        setDescription('');
        setRepeatFreq('none');
        setRepeatCount('4');
        router.refresh();
      } catch {
        setCreateMessage('Could not create event.');
      }
    });
  }

  return (
    <section aria-label="Committee meeting calendar" className="flex flex-col gap-4">
      {!mounted ? (
        <p className="text-muted-foreground text-sm">Loading calendar…</p>
      ) : (
        <>
          <div className="flex flex-wrap items-center justify-between gap-3">
            <div className="flex items-center gap-2">
              {mode === 'month' ? (
                <>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    onClick={() => shiftMonth(-1)}
                    aria-label="Previous month"
                  >
                    ←
                  </Button>
                  <h2 className="min-w-48 text-center text-lg font-semibold tracking-tight">
                    {MONTH_NAMES[view.month]} {view.year}
                  </h2>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    onClick={() => shiftMonth(1)}
                    aria-label="Next month"
                  >
                    →
                  </Button>
                  <Button
                    type="button"
                    variant="ghost"
                    size="sm"
                    onClick={() =>
                      setView({ year: now.getFullYear(), month: now.getMonth() })
                    }
                  >
                    Today
                  </Button>
                </>
              ) : mode === 'week' ? (
                <>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    onClick={() => shiftWeek(-1)}
                    aria-label="Previous week"
                  >
                    ←
                  </Button>
                  <h2 className="min-w-48 text-center text-lg font-semibold tracking-tight">
                    Week of {week[0]?.toLocaleDateString('en-AU')}
                  </h2>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    onClick={() => shiftWeek(1)}
                    aria-label="Next week"
                  >
                    →
                  </Button>
                  <Button
                    type="button"
                    variant="ghost"
                    size="sm"
                    onClick={() => setWeekAnchor(new Date())}
                  >
                    Today
                  </Button>
                </>
              ) : mode === 'day' ? (
                <>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    onClick={() => shiftDay(-1)}
                    aria-label="Previous day"
                  >
                    ←
                  </Button>
                  <h2 className="min-w-56 text-center text-lg font-semibold tracking-tight">
                    {dayAnchor.toLocaleDateString('en-AU', {
                      weekday: 'long',
                      day: 'numeric',
                      month: 'long',
                      year: 'numeric',
                    })}
                  </h2>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    onClick={() => shiftDay(1)}
                    aria-label="Next day"
                  >
                    →
                  </Button>
                  <Button
                    type="button"
                    variant="ghost"
                    size="sm"
                    onClick={() => setDayAnchor(new Date())}
                  >
                    Today
                  </Button>
                </>
              ) : (
                <h2 className="text-lg font-semibold tracking-tight">
                  Agenda — next 100 events
                </h2>
              )}
            </div>

            <div
              className="flex items-center gap-2"
              role="group"
              aria-label="Calendar view"
            >
              {(['month', 'week', 'day', 'agenda'] as const).map((m) => (
                <Button
                  key={m}
                  type="button"
                  variant={mode === m ? 'primary' : 'outline'}
                  size="sm"
                  onClick={() => setMode(m)}
                  aria-pressed={mode === m}
                >
                  {m[0]?.toUpperCase() + m.slice(1)}
                </Button>
              ))}
            </div>

            <div className="flex flex-wrap items-center gap-2">
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={() => setOutlookDialogOpen(true)}
              >
                <RefreshCw className="size-3.5" aria-hidden="true" />
                <span>Outlook sync</span>
                {outlookStatus === 'active' ? (
                  <>
                    <span
                      aria-hidden="true"
                      className="size-2 rounded-full bg-emerald-600"
                    />
                    <span className="sr-only"> (connected)</span>
                  </>
                ) : outlookStatus === 'reauth_required' || outlookStatus === 'error' ? (
                  <>
                    <span
                      aria-hidden="true"
                      className="size-2 rounded-full bg-amber-500"
                    />
                    <span className="sr-only"> (needs attention)</span>
                  </>
                ) : null}
              </Button>
              <Button asChild variant="outline" size="sm">
                <a href="/api/calendar/meetings" download>
                  Download calendar file
                </a>
              </Button>
              {canImportMeetings ? (
                <>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    disabled={pending}
                    onClick={() => fileInput.current?.click()}
                  >
                    {pending ? 'Adding…' : 'Add calendar file'}
                  </Button>
                  <input
                    ref={fileInput}
                    type="file"
                    accept=".ics,text/calendar"
                    className="sr-only"
                    aria-label="Upload calendar file"
                    onChange={onImportFile}
                  />
                </>
              ) : null}
            </div>
          </div>

          {outlookBanner ? (
            <Alert
              tone={outlookBanner.tone}
              role={outlookBanner.tone === 'destructive' ? 'alert' : 'status'}
              title={outlookBanner.title}
            >
              <div className="flex flex-wrap items-center justify-between gap-3">
                <p>{outlookBanner.message}</p>
                <div className="flex items-center gap-2">
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    onClick={() => setOutlookDialogOpen(true)}
                  >
                    Open Outlook sync
                  </Button>
                  <Button
                    type="button"
                    variant="ghost"
                    size="sm"
                    aria-label="Dismiss Outlook status message"
                    onClick={() => setOutlookBanner(null)}
                    className="h-8 w-8 p-0"
                  >
                    <X className="size-4" aria-hidden="true" />
                  </Button>
                </div>
              </div>
            </Alert>
          ) : null}

          {importMessage ? (
            <p role="status" className="text-muted-foreground text-sm">
              {importMessage}
            </p>
          ) : null}

          {canCreateEvent ? (
            <form
              onSubmit={onCreateEvent}
              className="flex flex-col gap-3 rounded-lg border p-3"
              aria-label="Create calendar event"
            >
              <div className="flex flex-wrap items-end gap-2">
                <div className="flex flex-col gap-1">
                  <label htmlFor="cal-title" className="text-xs font-medium">
                    Event title
                  </label>
                  <input
                    id="cal-title"
                    className="border-input bg-surface rounded border px-2 py-1 text-sm"
                    value={title}
                    onChange={(e) => setTitle(e.target.value)}
                    placeholder="Intake clinic"
                  />
                </div>
                <div className="flex flex-col gap-1">
                  <label htmlFor="cal-start" className="text-xs font-medium">
                    Start
                  </label>
                  <input
                    id="cal-start"
                    type="datetime-local"
                    className="border-input bg-surface rounded border px-2 py-1 text-sm"
                    value={startAt}
                    onChange={(e) => setStartAt(e.target.value)}
                  />
                </div>
                <div className="flex flex-col gap-1">
                  <label htmlFor="cal-location" className="text-xs font-medium">
                    Location (optional)
                  </label>
                  <input
                    id="cal-location"
                    className="border-input bg-surface rounded border px-2 py-1 text-sm"
                    value={location}
                    onChange={(e) => setLocation(e.target.value)}
                    placeholder="Council chambers"
                  />
                </div>
                <Button type="submit" size="sm" disabled={pending}>
                  {pending ? 'Saving…' : 'Create event'}
                </Button>
              </div>

              <details className="text-sm">
                <summary className="text-muted-foreground hover:text-foreground cursor-pointer text-xs font-medium">
                  More options (end time, resource, recurrence, description)
                </summary>
                <div className="mt-3 grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
                  <div className="flex flex-col gap-1">
                    <label htmlFor="cal-end" className="text-xs font-medium">
                      End (optional)
                    </label>
                    <input
                      id="cal-end"
                      type="datetime-local"
                      className="border-input bg-surface rounded border px-2 py-1 text-sm"
                      value={endAt}
                      onChange={(e) => setEndAt(e.target.value)}
                    />
                  </div>
                  <div className="flex flex-col gap-1">
                    <label htmlFor="cal-resource" className="text-xs font-medium">
                      Resource (optional)
                    </label>
                    <input
                      id="cal-resource"
                      className="border-input bg-surface rounded border px-2 py-1 text-sm"
                      value={resource}
                      onChange={(e) => setResource(e.target.value)}
                      placeholder="Meeting room A"
                    />
                  </div>
                  <div className="flex flex-col gap-1">
                    <label htmlFor="cal-repeats" className="text-xs font-medium">
                      Repeats
                    </label>
                    <select
                      id="cal-repeats"
                      className="border-input bg-surface rounded border px-2 py-1 text-sm"
                      value={repeatFreq}
                      onChange={(e) =>
                        setRepeatFreq(e.target.value as 'none' | 'DAILY' | 'WEEKLY')
                      }
                    >
                      <option value="none">Does not repeat</option>
                      <option value="DAILY">Daily</option>
                      <option value="WEEKLY">Weekly</option>
                    </select>
                  </div>
                  {repeatFreq !== 'none' ? (
                    <div className="flex flex-col gap-1">
                      <label htmlFor="cal-repeat-count" className="text-xs font-medium">
                        Occurrences
                      </label>
                      <input
                        id="cal-repeat-count"
                        type="number"
                        min={1}
                        max={365}
                        className="border-input bg-surface rounded border px-2 py-1 text-sm"
                        value={repeatCount}
                        onChange={(e) => setRepeatCount(e.target.value)}
                      />
                    </div>
                  ) : (
                    <div className="flex items-end pb-1">
                      <label className="inline-flex items-center gap-2 text-xs font-medium">
                        <input
                          type="checkbox"
                          checked={allDay}
                          onChange={(e) => setAllDay(e.target.checked)}
                        />
                        All-day event
                      </label>
                    </div>
                  )}
                  {repeatFreq !== 'none' ? (
                    <div className="flex items-center sm:col-span-2 lg:col-span-4">
                      <label className="inline-flex items-center gap-2 text-xs font-medium">
                        <input
                          type="checkbox"
                          checked={allDay}
                          onChange={(e) => setAllDay(e.target.checked)}
                        />
                        All-day event
                      </label>
                    </div>
                  ) : null}
                  <div className="flex flex-col gap-1 sm:col-span-2 lg:col-span-4">
                    <label htmlFor="cal-description" className="text-xs font-medium">
                      Description (optional)
                    </label>
                    <textarea
                      id="cal-description"
                      rows={2}
                      maxLength={5000}
                      className="border-input bg-surface rounded border px-2 py-1 text-sm"
                      value={description}
                      onChange={(e) => setDescription(e.target.value)}
                      placeholder="Purpose, room setup or notes for staff"
                    />
                  </div>
                </div>
              </details>

              {createMessage ? (
                <p role="status" className="text-muted-foreground w-full text-sm">
                  {createMessage}
                </p>
              ) : null}
            </form>
          ) : null}

          {selectedEventId ? (
            <CalendarEventDetail
              key={selectedEventId}
              eventId={selectedEventId}
              eventRevision={selectedEventRevision}
              canUpdate={canUpdateEvent}
              canDelete={canDeleteEvent}
              currentUserId={currentUserId}
              staffOptions={staffOptions}
              onClose={() => setSelectedEventId(null)}
              onUpdated={(updated) => {
                recordUpdated(detailToCalendarEvent(updated));
                router.refresh();
              }}
              onDeleted={(deletedId) => {
                recordDeleted(deletedId);
                setSelectedEventId(null);
                router.refresh();
              }}
            />
          ) : null}

          {mode === 'agenda' ? (
            <ul className="divide-y rounded-lg border" aria-label="Agenda">
              {agenda.length === 0 ? (
                <li className="text-muted-foreground p-4 text-sm">No events yet.</li>
              ) : null}
              {agenda.map((event) => {
                const recurrence = describeRecurrence(event.rrule);
                return (
                  <li
                    key={event.occurrenceKey}
                    className="flex flex-wrap items-baseline justify-between gap-3 p-3"
                  >
                    <div>
                      <p className="text-sm font-medium">
                        <EventLabel
                          event={event}
                          withTime={false}
                          onSelectCalendarEvent={
                            event.href ? undefined : setSelectedEventId
                          }
                        />
                      </p>
                      <p className="text-muted-foreground text-xs">
                        {event.allDay
                          ? `${new Date(event.start).toLocaleDateString('en-AU')} (All day)`
                          : new Date(event.start).toLocaleString('en-AU')}
                        {event.location ? ` · ${event.location}` : ''}
                        {event.resource ? ` · Resource: ${event.resource}` : ''}
                        {recurrence ? ` · ${recurrence}` : ''}
                      </p>
                    </div>
                    <span className="text-muted-foreground text-xs">{event.status}</span>
                  </li>
                );
              })}
            </ul>
          ) : mode === 'day' ? (
            <div className="flex flex-col gap-3" aria-label="Day view">
              {dayAllDayEvents.length > 0 ? (
                <div className="border-border bg-surface-muted/50 rounded-lg border p-3">
                  <p className="text-muted-foreground text-xs font-semibold">All day</p>
                  <ul className="mt-1.5 space-y-1">
                    {dayAllDayEvents.map((event) => (
                      <li
                        key={event.occurrenceKey}
                        className={cn(
                          'flex items-center justify-between gap-2 rounded px-2 py-1 text-sm',
                          event.status === 'cancelled'
                            ? 'bg-muted text-muted-foreground line-through'
                            : 'bg-primary/10 text-primary',
                        )}
                      >
                        <span className="inline-flex min-w-0 items-center gap-1.5">
                          <EventLabel
                            event={event}
                            withTime={false}
                            onSelectCalendarEvent={
                              event.href ? undefined : setSelectedEventId
                            }
                          />
                          {event.recurring ? (
                            <Repeat
                              className="size-3.5 shrink-0"
                              aria-label="Recurring event"
                            />
                          ) : null}
                        </span>
                        {event.location ? (
                          <span className="text-muted-foreground shrink-0 text-xs">
                            {event.location}
                          </span>
                        ) : null}
                      </li>
                    ))}
                  </ul>
                </div>
              ) : null}

              <div className="border-border divide-border divide-y overflow-hidden rounded-lg border">
                {dayHours.map((hour) => {
                  const slotEvents = dayTimedEvents.filter(
                    (event) => new Date(event.start).getHours() === hour,
                  );
                  return (
                    <div
                      key={hour}
                      className="grid grid-cols-[5.5rem_minmax(0,1fr)] gap-3 px-3 py-2"
                    >
                      <div className="text-muted-foreground pt-0.5 text-xs font-medium">
                        {formatHourLabel(hour)}
                      </div>
                      <div className="min-h-8">
                        {slotEvents.length === 0 ? null : (
                          <ul className="space-y-1.5">
                            {slotEvents.map((event) => (
                              <li
                                key={event.occurrenceKey}
                                className={cn(
                                  'rounded px-2.5 py-1.5 text-sm',
                                  event.status === 'cancelled'
                                    ? 'bg-muted text-muted-foreground line-through'
                                    : 'bg-primary/10 text-primary',
                                )}
                              >
                                <div className="flex flex-wrap items-baseline justify-between gap-2">
                                  <span className="inline-flex min-w-0 items-center gap-1.5 font-medium">
                                    <EventLabel
                                      event={event}
                                      withTime
                                      onSelectCalendarEvent={
                                        event.href ? undefined : setSelectedEventId
                                      }
                                    />
                                    {event.recurring ? (
                                      <Repeat
                                        className="size-3.5 shrink-0"
                                        aria-label="Recurring event"
                                      />
                                    ) : null}
                                  </span>
                                  <span className="text-muted-foreground text-xs">
                                    {event.status}
                                  </span>
                                </div>
                                {event.location || event.resource ? (
                                  <p className="text-muted-foreground mt-0.5 text-xs">
                                    {[
                                      event.location,
                                      event.resource
                                        ? `Resource: ${event.resource}`
                                        : null,
                                    ]
                                      .filter(Boolean)
                                      .join(' · ')}
                                  </p>
                                ) : null}
                              </li>
                            ))}
                          </ul>
                        )}
                      </div>
                    </div>
                  );
                })}
              </div>
              {dayEvents.length === 0 ? (
                <p className="text-muted-foreground text-sm">
                  No meetings or events scheduled for this day.
                </p>
              ) : null}
            </div>
          ) : mode === 'week' ? (
            <>
              <div className="grid grid-cols-7 gap-2" aria-label="Week view">
                {week.map((day) => {
                  const key = ymd(day);
                  const items = weekEventsByDay.get(key) ?? [];
                  return (
                    <div
                      key={key}
                      className={cn(
                        'min-h-32 rounded-lg border p-2',
                        key === todayKey && 'border-primary',
                      )}
                      onDragOver={(e) => {
                        if (dragId) e.preventDefault();
                      }}
                      onDrop={() => {
                        if (dragId) {
                          const id = dragId;
                          setDragId(null);
                          startTransition(async () => {
                            await moveEvent(id, day);
                          });
                        }
                      }}
                    >
                      <button
                        type="button"
                        onClick={() => openDayView(day)}
                        className="hover:text-primary text-xs font-medium underline-offset-2 hover:underline"
                      >
                        {day.toLocaleDateString('en-AU', {
                          weekday: 'short',
                          day: 'numeric',
                        })}
                      </button>
                      <ul className="mt-1 space-y-1">
                        {items.map((event) => (
                          <li
                            key={event.occurrenceKey}
                            className={cn(
                              'truncate rounded px-1.5 py-0.5 text-xs',
                              event.status === 'cancelled'
                                ? 'bg-muted text-muted-foreground line-through'
                                : 'bg-primary/10 text-primary',
                            )}
                            title={
                              movableIds.has(event.id)
                                ? `Drag to move or select for details: ${event.title}`
                                : event.title
                            }
                            draggable={movableIds.has(event.id)}
                            onDragStart={() => setDragId(event.id)}
                            onDragEnd={() => setDragId(null)}
                          >
                            <EventLabel
                              event={event}
                              withTime
                              onSelectCalendarEvent={
                                event.href ? undefined : setSelectedEventId
                              }
                            />
                          </li>
                        ))}
                      </ul>
                    </div>
                  );
                })}
              </div>
              {canUpdateEvent ? (
                <form
                  onSubmit={onMoveSubmit}
                  className="flex flex-wrap items-end gap-2 rounded-lg border p-3"
                  aria-label="Move calendar event"
                >
                  <div className="flex flex-col gap-1">
                    <label htmlFor="cal-move-event" className="text-xs font-medium">
                      Event
                    </label>
                    <select
                      id="cal-move-event"
                      className="border-input bg-surface rounded border px-2 py-1 text-sm"
                      value={moveId}
                      onChange={(e) => setMoveId(e.target.value)}
                    >
                      <option value="">Choose event…</option>
                      {movableEvents.map((e) => (
                        <option key={e.id} value={e.id}>
                          {e.title}
                        </option>
                      ))}
                    </select>
                  </div>
                  <div className="flex flex-col gap-1">
                    <label htmlFor="cal-move-date" className="text-xs font-medium">
                      New date
                    </label>
                    <input
                      id="cal-move-date"
                      type="date"
                      className="border-input bg-surface rounded border px-2 py-1 text-sm"
                      value={moveDate}
                      onChange={(e) => setMoveDate(e.target.value)}
                    />
                  </div>
                  <Button type="submit" size="sm" disabled={pending}>
                    Move event
                  </Button>
                  {moveMessage ? (
                    <p role="status" className="text-muted-foreground w-full text-sm">
                      {moveMessage}
                    </p>
                  ) : null}
                </form>
              ) : null}
            </>
          ) : (
            <div className="border-border overflow-hidden rounded-lg border">
              <div className="border-border bg-muted/40 grid grid-cols-7 border-b">
                {WEEKDAYS.map((day) => (
                  <div
                    key={day}
                    className="text-muted-foreground px-2 py-2 text-center text-xs font-medium"
                  >
                    {day}
                  </div>
                ))}
              </div>
              <div className="grid grid-cols-7">
                {grid.map((day) => {
                  const key = ymd(day);
                  const items = monthEventsByDay.get(key) ?? [];
                  const inMonth = day.getMonth() === view.month;
                  const isToday = key === todayKey;
                  return (
                    <div
                      key={key}
                      className={cn(
                        'border-border min-h-24 border-r border-b p-1.5 last:border-r-0',
                        !inMonth && 'bg-muted/20 text-muted-foreground',
                      )}
                    >
                      <div className="flex items-center justify-between">
                        <button
                          type="button"
                          onClick={() => openDayView(day)}
                          aria-label={`View day ${day.toLocaleDateString('en-AU', {
                            day: 'numeric',
                            month: 'long',
                            year: 'numeric',
                          })}`}
                          className={cn(
                            'hover:bg-surface-muted inline-flex h-6 w-6 items-center justify-center rounded-full text-xs',
                            isToday &&
                              'bg-primary text-primary-foreground hover:bg-primary-hover font-semibold',
                          )}
                        >
                          {day.getDate()}
                        </button>
                      </div>
                      <ul className="mt-1 space-y-1">
                        {items.map((event) => (
                          <li
                            key={event.occurrenceKey}
                            title={event.title}
                            className={cn(
                              'truncate rounded px-1.5 py-0.5 text-xs',
                              event.status === 'cancelled'
                                ? 'bg-muted text-muted-foreground line-through'
                                : 'bg-primary/10 text-primary',
                            )}
                          >
                            <EventLabel
                              event={event}
                              withTime
                              onSelectCalendarEvent={
                                event.href ? undefined : setSelectedEventId
                              }
                            />
                          </li>
                        ))}
                      </ul>
                    </div>
                  );
                })}
              </div>
            </div>
          )}
          <OutlookSyncDialog
            open={outlookDialogOpen}
            onOpenChange={setOutlookDialogOpen}
            onStatusChange={setOutlookStatus}
            onSynced={refreshCalendar}
          />
        </>
      )}
    </section>
  );
}
