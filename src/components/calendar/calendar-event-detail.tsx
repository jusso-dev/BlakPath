'use client';

import {
  Bell,
  CalendarClock,
  CheckCircle2,
  Circle,
  Clock3,
  Mail,
  MapPin,
  Repeat,
  Trash2,
  Users,
  X,
  XCircle,
} from 'lucide-react';
import { useEffect, useRef, useState, type FormEvent } from 'react';
import { SavedElsewhere } from '@/components/concurrency/saved-elsewhere';
import { Alert } from '@/components/ui/alert';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { parseRrule } from '@/domains/calendar/recurrence';

export interface CalendarDetailStaffOption {
  userId: string;
  name: string;
  email: string;
}

export interface CalendarDetailEvent {
  id: string;
  title: string;
  description: string | null;
  location: string | null;
  resource: string | null;
  startAt: string;
  endAt: string | null;
  allDay: boolean;
  rrule: string | null;
  exdate: string | null;
  timezone: string;
  status: string;
}

interface AttendeeItem {
  id: string;
  userId: string | null;
  email: string | null;
  displayName: string | null;
  responseStatus: string;
}

interface ReminderItem {
  id: string;
  minutesBefore: number;
  channel: string;
  sentAt: string | null;
}

interface EventDetailsPayload {
  event: CalendarDetailEvent;
  attendees: AttendeeItem[];
  reminders: ReminderItem[];
}

export interface CalendarEventDetailProps {
  eventId: string;
  /** Changes whenever the parent calendar updates this event (e.g. reschedule). */
  eventRevision?: string | undefined;
  canUpdate: boolean;
  canDelete: boolean;
  currentUserId?: string | undefined;
  staffOptions?: readonly CalendarDetailStaffOption[] | undefined;
  onClose: () => void;
  onUpdated: (event: CalendarDetailEvent) => void;
  onDeleted: (eventId: string) => void;
}

const REMINDER_PRESETS = [
  { minutes: 15, label: '15 minutes before' },
  { minutes: 30, label: '30 minutes before' },
  { minutes: 60, label: '1 hour before' },
  { minutes: 120, label: '2 hours before' },
  { minutes: 1440, label: '1 day before' },
  { minutes: 2880, label: '2 days before' },
  { minutes: 10080, label: '1 week before' },
] as const;

function toLocalDateTimeInput(iso: string | null | undefined): string {
  if (!iso) return '';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return '';
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

export function formatReminderLead(minutes: number): string {
  if (minutes === 0) return 'At event start';
  if (minutes % 10080 === 0) {
    const weeks = minutes / 10080;
    return `${weeks} ${weeks === 1 ? 'week' : 'weeks'} before`;
  }
  if (minutes % 1440 === 0) {
    const days = minutes / 1440;
    return `${days} ${days === 1 ? 'day' : 'days'} before`;
  }
  if (minutes % 60 === 0) {
    const hours = minutes / 60;
    return `${hours} ${hours === 1 ? 'hour' : 'hours'} before`;
  }
  return `${minutes} ${minutes === 1 ? 'minute' : 'minutes'} before`;
}

export function describeRecurrence(rrule: string | null | undefined): string | null {
  const parsed = parseRrule(rrule);
  if (!parsed) return null;
  const freq = parsed.freq === 'DAILY' ? 'Daily' : 'Weekly';
  if (parsed.count) {
    return `${freq} · ${parsed.count} ${parsed.count === 1 ? 'occurrence' : 'occurrences'}`;
  }
  if (parsed.until) {
    return `${freq} until ${parsed.until.toLocaleDateString('en-AU')}`;
  }
  return freq;
}

function eventStatusBadge(status: string): {
  tone: 'info' | 'success' | 'neutral';
  icon: typeof Circle;
  label: string;
} {
  if (status === 'completed') {
    return { tone: 'success', icon: CheckCircle2, label: 'Completed' };
  }
  if (status === 'cancelled') {
    return { tone: 'neutral', icon: XCircle, label: 'Cancelled' };
  }
  return { tone: 'info', icon: Clock3, label: 'Scheduled' };
}

function rsvpBadge(status: string): {
  tone: 'success' | 'warning' | 'destructive' | 'neutral';
  icon: typeof Circle;
  label: string;
} {
  if (status === 'accepted') {
    return { tone: 'success', icon: CheckCircle2, label: 'Accepted' };
  }
  if (status === 'tentative') {
    return { tone: 'warning', icon: Clock3, label: 'Tentative' };
  }
  if (status === 'declined') {
    return { tone: 'destructive', icon: XCircle, label: 'Declined' };
  }
  return { tone: 'neutral', icon: Circle, label: 'Needs action' };
}

type EditableField =
  | 'title'
  | 'description'
  | 'location'
  | 'resource'
  | 'startAt'
  | 'endAt'
  | 'allDay'
  | 'rrule'
  | 'status';
type EventChanges = Partial<Pick<CalendarDetailEvent, EditableField>>;

/** These say together when the event is, so a change to one is checked against all. */
const TIME_FIELDS = ['startAt', 'endAt', 'allDay', 'rrule'] as const;

/** What the changed fields held in the copy the person was looking at. */
function expectedValues(changes: EventChanges, seen: CalendarDetailEvent): EventChanges {
  const fields = new Set(Object.keys(changes) as EditableField[]);
  if (TIME_FIELDS.some((field) => fields.has(field))) {
    for (const field of TIME_FIELDS) fields.add(field);
  }
  return Object.fromEntries([...fields].map((field) => [field, seen[field]]));
}

function describeTime(event: CalendarDetailEvent): string {
  const show = (iso: string) =>
    event.allDay
      ? new Date(iso).toLocaleDateString('en-AU')
      : new Date(iso).toLocaleString('en-AU');
  return [
    show(event.startAt) + (event.endAt ? ` – ${show(event.endAt)}` : ''),
    event.allDay ? 'all day' : null,
    describeRecurrence(event.rrule),
  ]
    .filter(Boolean)
    .join(', ');
}

/** The saved values of what this person is changing, one line each. */
function savedValues(changes: EventChanges, saved: CalendarDetailEvent): string[] {
  const lines: string[] = [];
  if (changes.title !== undefined) lines.push(`Title: ${saved.title}`);
  if (TIME_FIELDS.some((field) => changes[field] !== undefined)) {
    lines.push(`When: ${describeTime(saved)}`);
  }
  if (changes.location !== undefined) lines.push(`Location: ${saved.location ?? 'none'}`);
  if (changes.resource !== undefined) lines.push(`Resource: ${saved.resource ?? 'none'}`);
  if (changes.status !== undefined) {
    lines.push(`Status: ${eventStatusBadge(saved.status).label}`);
  }
  if (changes.description !== undefined) {
    lines.push(`Description: ${saved.description ?? 'none'}`);
  }
  return lines;
}

function buildRrule(freq: 'none' | 'DAILY' | 'WEEKLY', count: string): string | null {
  if (freq === 'none') return null;
  const parsed = Math.min(365, Math.max(1, Math.trunc(Number(count) || 4)));
  return `FREQ=${freq};COUNT=${parsed}`;
}

export function CalendarEventDetail({
  eventId,
  eventRevision,
  canUpdate,
  canDelete,
  currentUserId,
  staffOptions = [],
  onClose,
  onUpdated,
  onDeleted,
}: CalendarEventDetailProps) {
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [details, setDetails] = useState<EventDetailsPayload | null>(null);
  const [busy, setBusy] = useState<string | null>(null);
  const [statusMessage, setStatusMessage] = useState<string | null>(null);
  const [actionError, setActionError] = useState<string | null>(null);

  // Edit form state
  /** The event as it was when this person began editing. */
  const [editBase, setEditBase] = useState<CalendarDetailEvent | null>(null);
  /** Set when a save was refused because someone else changed the event. */
  const [refused, setRefused] = useState(false);
  /** Fields in saves that were refused. */
  const [attempted, setAttempted] = useState<readonly EditableField[]>([]);
  /** The event as it is saved now, once read after a refusal. */
  const [newer, setNewer] = useState<CalendarDetailEvent | null>(null);
  const [editing, setEditing] = useState(false);
  const [editTitle, setEditTitle] = useState('');
  const [editStart, setEditStart] = useState('');
  const [editEnd, setEditEnd] = useState('');
  const [initialEditStart, setInitialEditStart] = useState('');
  const [initialEditEnd, setInitialEditEnd] = useState('');
  const [editAllDay, setEditAllDay] = useState(false);
  const [editLocation, setEditLocation] = useState('');
  const [editResource, setEditResource] = useState('');
  const [editDescription, setEditDescription] = useState('');
  const [editStatus, setEditStatus] = useState<'scheduled' | 'completed' | 'cancelled'>(
    'scheduled',
  );
  const [editFreq, setEditFreq] = useState<'none' | 'DAILY' | 'WEEKLY'>('none');
  const [editCount, setEditCount] = useState('4');
  const [editRecurrenceDirty, setEditRecurrenceDirty] = useState(false);

  // Attendee form state
  const [attendeeMode, setAttendeeMode] = useState<'staff' | 'email'>('email');
  const [attendeeUserId, setAttendeeUserId] = useState('');
  const [attendeeEmail, setAttendeeEmail] = useState('');
  const [attendeeName, setAttendeeName] = useState('');

  // Reminder form state
  const [reminderMinutes, setReminderMinutes] = useState('30');
  const [reminderChannel, setReminderChannel] = useState<'in-app' | 'email'>('in-app');

  // Delete confirmation
  const [confirmDelete, setConfirmDelete] = useState(false);
  const lastSavedRevision = useRef<string | undefined>(undefined);
  const editingNow = useRef(false);
  useEffect(() => {
    editingNow.current = editing;
  }, [editing]);

  function hydrateEditForm(event: CalendarDetailEvent) {
    const startInput = toLocalDateTimeInput(event.startAt);
    const endInput = toLocalDateTimeInput(event.endAt);
    setEditBase(event);
    setRefused(false);
    setAttempted([]);
    setNewer(null);
    setEditTitle(event.title);
    setEditStart(startInput);
    setEditEnd(endInput);
    setInitialEditStart(startInput);
    setInitialEditEnd(endInput);
    setEditAllDay(event.allDay);
    setEditLocation(event.location ?? '');
    setEditResource(event.resource ?? '');
    setEditDescription(event.description ?? '');
    setEditStatus(
      event.status === 'completed' || event.status === 'cancelled'
        ? event.status
        : 'scheduled',
    );
    const parsed = parseRrule(event.rrule);
    if (parsed) {
      setEditFreq(parsed.freq);
      setEditCount(String(parsed.count ?? 4));
    } else {
      setEditFreq('none');
      setEditCount('4');
    }
    setEditRecurrenceDirty(false);
  }

  useEffect(() => {
    if (eventRevision && lastSavedRevision.current === eventRevision) {
      lastSavedRevision.current = undefined;
      return;
    }
    let active = true;
    async function load() {
      try {
        const response = await fetch(`/api/calendar/events/${eventId}`);
        if (!active) return;
        if (!response.ok) {
          setLoadError('Could not load event details.');
          setLoading(false);
          return;
        }
        const payload = (await response.json()) as EventDetailsPayload;
        if (!active) return;
        setDetails(payload);
        // Someone part way through an edit keeps it. Saving checks for clashes.
        if (!editingNow.current) hydrateEditForm(payload.event);
        setLoadError(null);
      } catch {
        if (!active) return;
        setLoadError('Could not load event details.');
      } finally {
        if (active) setLoading(false);
      }
    }
    void load();
    return () => {
      active = false;
    };
  }, [eventId, eventRevision]);

  /** Reads the event again. Null if it could not be read. */
  async function refreshDetails(): Promise<CalendarDetailEvent | null> {
    const response = await fetch(`/api/calendar/events/${eventId}`);
    if (!response.ok) return null;
    const payload = (await response.json()) as EventDetailsPayload;
    setDetails(payload);
    return payload.event;
  }

  /** What the form holds. A field left alone keeps its exact saved value. */
  function formValues(base: CalendarDetailEvent): Required<EventChanges> {
    const text = (typed: string, saved: string | null) =>
      typed.trim() === (saved ?? '').trim() ? saved : typed.trim() || null;
    // The times shown have no seconds, so only send one that was edited.
    const time = (typed: string, shown: string, saved: string | null) => {
      if (typed === shown) return saved;
      const date = new Date(typed);
      return Number.isNaN(date.getTime()) ? null : date.toISOString();
    };
    return {
      title: editTitle.trim(),
      description: text(editDescription, base.description),
      location: text(editLocation, base.location),
      resource: text(editResource, base.resource),
      // Empty while someone is part way through typing a start time.
      startAt: time(editStart, initialEditStart, base.startAt) ?? '',
      endAt: time(editEnd, initialEditEnd, base.endAt),
      allDay: editAllDay,
      // Keeps an existing rule, such as one with an end date, unless edited.
      rrule: editRecurrenceDirty ? buildRrule(editFreq, editCount) : base.rrule,
      status: editStatus,
    };
  }

  /**
   * Only what this person changed, so the rest keeps whatever is saved now. A
   * field they tried to save still counts if they put its first value back.
   */
  function editedFields(base: CalendarDetailEvent): EventChanges {
    const values = formValues(base);
    const fields = (Object.keys(values) as EditableField[]).filter(
      (field) =>
        (values[field] !== base[field] || attempted.includes(field)) &&
        values[field] !== newer?.[field],
    );
    return Object.fromEntries(fields.map((field) => [field, values[field]]));
  }

  async function reloadAfterMutation(successText: string) {
    try {
      if (!(await refreshDetails())) {
        setStatusMessage(
          `${successText} Could not refresh details; reopen to view the latest list.`,
        );
        return;
      }
      setStatusMessage(successText);
    } catch {
      setStatusMessage(
        `${successText} Could not refresh details; reopen to view the latest list.`,
      );
    }
  }

  async function onSaveEdit(event: FormEvent) {
    event.preventDefault();
    if (!editTitle.trim() || !editStart) {
      setActionError('Provide a title and start time.');
      return;
    }
    if (!editBase) return;
    const changes = editedFields(editBase);
    if (Object.keys(changes).length === 0) {
      setActionError(null);
      setEditing(false);
      setStatusMessage(
        newer ? 'The event already has your changes.' : 'Nothing was changed.',
      );
      return;
    }
    setBusy('edit');
    setActionError(null);
    setStatusMessage(null);
    try {
      const response = await fetch(`/api/calendar/events/${eventId}`, {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          ...changes,
          expected: expectedValues(changes, newer ?? editBase),
        }),
      });
      if (response.status === 409) {
        const data = (await response.json()) as {
          code?: string;
          conflicts?: { title: string }[];
        };
        if (data.code === 'CONCURRENCY_CONFLICT') {
          setRefused(true);
          setAttempted((fields) => [
            ...fields,
            ...(Object.keys(changes) as EditableField[]),
          ]);
          const latest = await refreshDetails().catch(() => null);
          setNewer(latest);
          if (!latest) {
            setActionError('The newer event could not be loaded. Save again to retry.');
          }
          return;
        }
        const names = (data.conflicts ?? []).map((c) => c.title).join(', ');
        setActionError(`Blocked: resource already booked${names ? ` (${names})` : ''}.`);
        return;
      }
      if (response.status === 403) {
        setActionError(
          'You do not have permission to update this event, or it has been deleted.',
        );
        return;
      }
      if (!response.ok) {
        setActionError('Could not save changes. Check that end time is after start.');
        return;
      }
      const saved = (await response.json()) as {
        event: CalendarDetailEvent;
        conflicts?: unknown[];
      };
      lastSavedRevision.current = `${saved.event.startAt}|${saved.event.endAt ?? ''}|${saved.event.status}`;
      setDetails((prev) => (prev ? { ...prev, event: saved.event } : prev));
      hydrateEditForm(saved.event);
      setEditing(false);
      const conflictCount = Array.isArray(saved.conflicts) ? saved.conflicts.length : 0;
      setStatusMessage(
        conflictCount > 0
          ? `Event updated. Warning: ${conflictCount} resource conflict(s).`
          : 'Event updated.',
      );
      onUpdated(saved.event);
    } catch {
      setActionError('Could not save changes.');
    } finally {
      setBusy(null);
    }
  }

  async function onDelete() {
    setBusy('delete');
    setActionError(null);
    setStatusMessage(null);
    try {
      const response = await fetch(`/api/calendar/events/${eventId}`, {
        method: 'DELETE',
        headers: { 'Content-Type': 'application/json' },
      });
      if (!response.ok) {
        setActionError(
          response.status === 403
            ? 'You do not have permission to delete events.'
            : 'Could not delete event.',
        );
        return;
      }
      onDeleted(eventId);
    } catch {
      setActionError('Could not delete event.');
    } finally {
      setBusy(null);
    }
  }

  async function onAddAttendee(event: FormEvent) {
    event.preventDefault();
    const payload: Record<string, string> = {};
    if (attendeeMode === 'staff') {
      if (!attendeeUserId) {
        setActionError('Select a staff member to add.');
        return;
      }
      payload.userId = attendeeUserId;
      const chosen = staffOptions.find((s) => s.userId === attendeeUserId);
      if (chosen) payload.displayName = chosen.name;
    } else {
      if (!attendeeEmail.trim()) {
        setActionError('Enter an email address.');
        return;
      }
      payload.email = attendeeEmail.trim();
      if (attendeeName.trim()) payload.displayName = attendeeName.trim();
    }
    setBusy('add-attendee');
    setActionError(null);
    setStatusMessage(null);
    try {
      const response = await fetch(`/api/calendar/events/${eventId}/attendees`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
      });
      if (!response.ok) {
        setActionError(
          response.status === 403
            ? 'You do not have permission to add attendees.'
            : 'Could not add attendee. Check the details and try again.',
        );
        setBusy(null);
        return;
      }
      setAttendeeUserId('');
      setAttendeeEmail('');
      setAttendeeName('');
    } catch {
      setActionError('Could not add attendee.');
      setBusy(null);
      return;
    }
    await reloadAfterMutation('Attendee added.');
    setBusy(null);
  }

  async function onRespondAttendee(attendeeId: string, responseStatus: string) {
    setBusy(`rsvp:${attendeeId}`);
    setActionError(null);
    setStatusMessage(null);
    try {
      const response = await fetch(`/api/calendar/attendees/${attendeeId}`, {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ responseStatus }),
      });
      if (!response.ok) {
        setActionError('Could not update attendance response.');
        setBusy(null);
        return;
      }
    } catch {
      setActionError('Could not update attendance response.');
      setBusy(null);
      return;
    }
    await reloadAfterMutation('Attendance response saved.');
    setBusy(null);
  }

  async function onRemoveAttendee(attendeeId: string) {
    setBusy(`rm-attendee:${attendeeId}`);
    setActionError(null);
    setStatusMessage(null);
    try {
      const response = await fetch(`/api/calendar/attendees/${attendeeId}`, {
        method: 'DELETE',
        headers: { 'Content-Type': 'application/json' },
      });
      if (!response.ok) {
        setActionError('Could not remove attendee.');
        setBusy(null);
        return;
      }
    } catch {
      setActionError('Could not remove attendee.');
      setBusy(null);
      return;
    }
    await reloadAfterMutation('Attendee removed.');
    setBusy(null);
  }

  async function onSendInvites() {
    setBusy('invite');
    setActionError(null);
    setStatusMessage(null);
    try {
      const response = await fetch(`/api/calendar/events/${eventId}/invite`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
      });
      if (!response.ok) {
        setActionError('Could not send invitations.');
        return;
      }
      const data = (await response.json()) as { invited?: number; notQueued?: number };
      const count = data.invited ?? 0;
      const missed = data.notQueued ?? 0;
      if (missed > 0) {
        setActionError(
          `${missed} of ${count + missed} invitations could not be sent. Try again shortly.`,
        );
        return;
      }
      setStatusMessage(
        count === 0
          ? 'No external email attendees to invite.'
          : `Queued ${count} email invitation${count === 1 ? '' : 's'}.`,
      );
    } catch {
      setActionError('Could not send invitations.');
    } finally {
      setBusy(null);
    }
  }

  async function onAddReminder(event: FormEvent) {
    event.preventDefault();
    setBusy('add-reminder');
    setActionError(null);
    setStatusMessage(null);
    try {
      const response = await fetch(`/api/calendar/events/${eventId}/reminders`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          minutesBefore: Number(reminderMinutes),
          channel: reminderChannel,
        }),
      });
      if (!response.ok) {
        setActionError('Could not add reminder.');
        setBusy(null);
        return;
      }
    } catch {
      setActionError('Could not add reminder.');
      setBusy(null);
      return;
    }
    await reloadAfterMutation('Reminder added.');
    setBusy(null);
  }

  async function onRemoveReminder(reminderId: string) {
    setBusy(`rm-reminder:${reminderId}`);
    setActionError(null);
    setStatusMessage(null);
    try {
      const response = await fetch(
        `/api/calendar/events/${eventId}/reminders/${reminderId}`,
        { method: 'DELETE', headers: { 'Content-Type': 'application/json' } },
      );
      if (!response.ok) {
        setActionError('Could not remove reminder.');
        setBusy(null);
        return;
      }
    } catch {
      setActionError('Could not remove reminder.');
      setBusy(null);
      return;
    }
    await reloadAfterMutation('Reminder removed.');
    setBusy(null);
  }

  const staffById = new Map(staffOptions.map((s) => [s.userId, s]));

  const savedLines = editBase && newer ? savedValues(editedFields(editBase), newer) : [];

  return (
    <section
      aria-label="Event details"
      className="border-border bg-surface flex flex-col gap-5 rounded-xl border p-5"
    >
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <p className="text-muted-foreground text-xs font-medium uppercase">
            Calendar event
          </p>
          <h2 className="mt-1 text-lg font-semibold tracking-tight">
            {details?.event.title ?? (loading ? 'Loading event…' : 'Event unavailable')}
          </h2>
        </div>
        <Button
          type="button"
          variant="ghost"
          size="sm"
          onClick={onClose}
          aria-label="Close event details"
        >
          <X className="size-4" aria-hidden="true" />
          Close
        </Button>
      </div>

      {loadError ? (
        <Alert tone="destructive" role="alert">
          {loadError}
        </Alert>
      ) : null}
      {actionError ? (
        <Alert tone="destructive" role="alert">
          {actionError}
        </Alert>
      ) : null}
      {statusMessage ? (
        <p role="status" className="text-muted-foreground text-sm">
          {statusMessage}
        </p>
      ) : null}

      {details ? (
        <>
          <div className="flex flex-wrap items-center gap-3 text-sm">
            {(() => {
              const badge = eventStatusBadge(details.event.status);
              return (
                <Badge tone={badge.tone} icon={badge.icon}>
                  {badge.label}
                </Badge>
              );
            })()}
            <span className="text-foreground inline-flex items-center gap-1.5">
              <CalendarClock
                className="text-muted-foreground size-4"
                aria-hidden="true"
              />
              {details.event.allDay
                ? `${new Date(details.event.startAt).toLocaleDateString('en-AU')} (All day)`
                : `${new Date(details.event.startAt).toLocaleString('en-AU')}${
                    details.event.endAt
                      ? ` – ${new Date(details.event.endAt).toLocaleTimeString('en-AU', {
                          hour: '2-digit',
                          minute: '2-digit',
                        })}`
                      : ''
                  }`}
            </span>
            {details.event.location ? (
              <span className="text-muted-foreground inline-flex items-center gap-1">
                <MapPin className="size-4" aria-hidden="true" />
                {details.event.location}
              </span>
            ) : null}
            {details.event.resource ? (
              <span className="text-muted-foreground text-xs">
                Resource: {details.event.resource}
              </span>
            ) : null}
            {describeRecurrence(details.event.rrule) ? (
              <span className="text-muted-foreground inline-flex items-center gap-1 text-xs">
                <Repeat className="size-3.5" aria-hidden="true" />
                {describeRecurrence(details.event.rrule)}
              </span>
            ) : null}
          </div>

          {details.event.description ? (
            <p className="text-muted-foreground text-sm whitespace-pre-wrap">
              {details.event.description}
            </p>
          ) : null}

          {canUpdate || canDelete ? (
            <div className="flex flex-wrap items-center gap-2">
              {canUpdate ? (
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  onClick={() => {
                    if (!editing && details) hydrateEditForm(details.event);
                    setEditing((v) => !v);
                  }}
                >
                  {editing ? 'Cancel edit' : 'Edit event'}
                </Button>
              ) : null}
              {canDelete && !confirmDelete ? (
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  onClick={() => setConfirmDelete(true)}
                >
                  <Trash2 className="size-3.5" aria-hidden="true" />
                  Delete event
                </Button>
              ) : null}
              {canDelete && confirmDelete ? (
                <div className="flex items-center gap-2">
                  <Button
                    type="button"
                    size="sm"
                    variant="destructive"
                    disabled={busy === 'delete'}
                    onClick={() => void onDelete()}
                  >
                    {busy === 'delete' ? 'Deleting…' : 'Confirm delete'}
                  </Button>
                  <Button
                    type="button"
                    size="sm"
                    variant="ghost"
                    onClick={() => setConfirmDelete(false)}
                  >
                    Keep event
                  </Button>
                </div>
              ) : null}
            </div>
          ) : null}

          {editing && canUpdate ? (
            <form
              onSubmit={onSaveEdit}
              className="border-border grid gap-3 rounded-lg border p-4 sm:grid-cols-2"
              aria-label="Edit calendar event"
            >
              <div className="flex flex-col gap-1 sm:col-span-2">
                <label htmlFor="edit-cal-title" className="text-xs font-medium">
                  Title
                </label>
                <input
                  id="edit-cal-title"
                  className="border-input bg-surface rounded border px-2 py-1.5 text-sm"
                  value={editTitle}
                  onChange={(e) => setEditTitle(e.target.value)}
                  maxLength={200}
                  required
                />
              </div>
              <div className="flex flex-col gap-1">
                <label htmlFor="edit-cal-start" className="text-xs font-medium">
                  Start
                </label>
                <input
                  id="edit-cal-start"
                  type="datetime-local"
                  className="border-input bg-surface rounded border px-2 py-1.5 text-sm"
                  value={editStart}
                  onChange={(e) => setEditStart(e.target.value)}
                  required
                />
              </div>
              <div className="flex flex-col gap-1">
                <label htmlFor="edit-cal-end" className="text-xs font-medium">
                  End (optional)
                </label>
                <input
                  id="edit-cal-end"
                  type="datetime-local"
                  className="border-input bg-surface rounded border px-2 py-1.5 text-sm"
                  value={editEnd}
                  onChange={(e) => setEditEnd(e.target.value)}
                />
              </div>
              <div className="flex flex-col gap-1">
                <label htmlFor="edit-cal-location" className="text-xs font-medium">
                  Location
                </label>
                <input
                  id="edit-cal-location"
                  className="border-input bg-surface rounded border px-2 py-1.5 text-sm"
                  value={editLocation}
                  onChange={(e) => setEditLocation(e.target.value)}
                  maxLength={300}
                />
              </div>
              <div className="flex flex-col gap-1">
                <label htmlFor="edit-cal-resource" className="text-xs font-medium">
                  Resource (room or vehicle)
                </label>
                <input
                  id="edit-cal-resource"
                  className="border-input bg-surface rounded border px-2 py-1.5 text-sm"
                  value={editResource}
                  onChange={(e) => setEditResource(e.target.value)}
                  maxLength={200}
                />
              </div>
              <div className="flex flex-col gap-1">
                <label htmlFor="edit-cal-status" className="text-xs font-medium">
                  Status
                </label>
                <select
                  id="edit-cal-status"
                  className="border-input bg-surface rounded border px-2 py-1.5 text-sm"
                  value={editStatus}
                  onChange={(e) =>
                    setEditStatus(
                      e.target.value as 'scheduled' | 'completed' | 'cancelled',
                    )
                  }
                >
                  <option value="scheduled">Scheduled</option>
                  <option value="completed">Completed</option>
                  <option value="cancelled">Cancelled</option>
                </select>
              </div>
              <div className="flex items-end gap-2">
                <div className="flex flex-1 flex-col gap-1">
                  <label htmlFor="edit-cal-recurrence" className="text-xs font-medium">
                    Repeats
                  </label>
                  <select
                    id="edit-cal-recurrence"
                    className="border-input bg-surface rounded border px-2 py-1.5 text-sm"
                    value={editFreq}
                    onChange={(e) => {
                      setEditFreq(e.target.value as 'none' | 'DAILY' | 'WEEKLY');
                      setEditRecurrenceDirty(true);
                    }}
                  >
                    <option value="none">Does not repeat</option>
                    <option value="DAILY">Daily</option>
                    <option value="WEEKLY">Weekly</option>
                  </select>
                </div>
                {editFreq !== 'none' ? (
                  <div className="flex w-24 flex-col gap-1">
                    <label htmlFor="edit-cal-count" className="text-xs font-medium">
                      Count
                    </label>
                    <input
                      id="edit-cal-count"
                      type="number"
                      min={1}
                      max={365}
                      className="border-input bg-surface rounded border px-2 py-1.5 text-sm"
                      value={editCount}
                      onChange={(e) => {
                        setEditCount(e.target.value);
                        setEditRecurrenceDirty(true);
                      }}
                    />
                  </div>
                ) : null}
              </div>
              <div className="flex items-center gap-2 sm:col-span-2">
                <input
                  id="edit-cal-all-day"
                  type="checkbox"
                  checked={editAllDay}
                  onChange={(e) => setEditAllDay(e.target.checked)}
                />
                <label htmlFor="edit-cal-all-day" className="text-sm">
                  All-day event
                </label>
              </div>
              <div className="flex flex-col gap-1 sm:col-span-2">
                <label htmlFor="edit-cal-description" className="text-xs font-medium">
                  Description
                </label>
                <textarea
                  id="edit-cal-description"
                  rows={2}
                  maxLength={5000}
                  className="border-input bg-surface rounded border px-2 py-1.5 text-sm"
                  value={editDescription}
                  onChange={(e) => setEditDescription(e.target.value)}
                />
              </div>
              {refused && editBase ? (
                <div className="sm:col-span-2">
                  <SavedElsewhere
                    what="event"
                    overtaken={newer !== null}
                    saving={busy === 'edit'}
                    onDiscard={() => {
                      if (newer) hydrateEditForm(newer);
                    }}
                  >
                    {savedLines.length === 0 ? <p>It already has your changes.</p> : null}
                    {savedLines.map((line) => (
                      <p key={line} className="whitespace-pre-wrap">
                        {line}
                      </p>
                    ))}
                  </SavedElsewhere>
                </div>
              ) : null}
              <div className="flex gap-2 sm:col-span-2">
                <Button type="submit" size="sm" disabled={busy === 'edit'}>
                  {busy === 'edit'
                    ? 'Saving…'
                    : newer
                      ? 'Replace these with my changes'
                      : 'Save changes'}
                </Button>
              </div>
            </form>
          ) : null}

          <div className="border-border grid gap-6 border-t pt-4 md:grid-cols-2">
            {/* Attendees */}
            <div className="flex flex-col gap-3">
              <div className="flex items-center justify-between gap-2">
                <h3 className="inline-flex items-center gap-1.5 text-sm font-semibold">
                  <Users className="size-4" aria-hidden="true" />
                  Attendees ({details.attendees.length})
                </h3>
                {canUpdate &&
                details.attendees.some((a) => Boolean(a.email) && !a.userId) ? (
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    disabled={busy === 'invite'}
                    onClick={() => void onSendInvites()}
                  >
                    <Mail className="size-3.5" aria-hidden="true" />
                    {busy === 'invite' ? 'Sending…' : 'Email guests'}
                  </Button>
                ) : null}
              </div>

              {details.attendees.length === 0 ? (
                <p className="text-muted-foreground text-xs">No attendees added yet.</p>
              ) : (
                <ul className="divide-border divide-y rounded-lg border text-sm">
                  {details.attendees.map((attendee) => {
                    const staffMember = attendee.userId
                      ? staffById.get(attendee.userId)
                      : undefined;
                    const primaryLabel =
                      attendee.displayName ||
                      staffMember?.name ||
                      attendee.email ||
                      'Organisation member';
                    const secondaryLabel = attendee.email ?? staffMember?.email ?? null;
                    const badge = rsvpBadge(attendee.responseStatus);
                    const canRsvp =
                      canUpdate ||
                      (Boolean(currentUserId) && attendee.userId === currentUserId);
                    return (
                      <li
                        key={attendee.id}
                        className="flex flex-wrap items-center justify-between gap-2 px-3 py-2"
                      >
                        <div className="min-w-0">
                          <p className="truncate font-medium">{primaryLabel}</p>
                          {secondaryLabel && secondaryLabel !== primaryLabel ? (
                            <p className="text-muted-foreground truncate text-xs">
                              {secondaryLabel}
                            </p>
                          ) : null}
                        </div>
                        <div className="flex items-center gap-2">
                          {canRsvp ? (
                            <select
                              aria-label={`RSVP for ${primaryLabel}`}
                              className="border-input bg-surface rounded border px-2 py-1 text-xs"
                              value={attendee.responseStatus}
                              disabled={busy === `rsvp:${attendee.id}`}
                              onChange={(e) =>
                                void onRespondAttendee(attendee.id, e.target.value)
                              }
                            >
                              <option value="needs-action">Needs action</option>
                              <option value="accepted">Accepted</option>
                              <option value="tentative">Tentative</option>
                              <option value="declined">Declined</option>
                            </select>
                          ) : (
                            <Badge tone={badge.tone} icon={badge.icon}>
                              {badge.label}
                            </Badge>
                          )}
                          {canUpdate ? (
                            <Button
                              type="button"
                              size="sm"
                              variant="ghost"
                              aria-label={`Remove ${primaryLabel}`}
                              disabled={busy === `rm-attendee:${attendee.id}`}
                              onClick={() => void onRemoveAttendee(attendee.id)}
                            >
                              <Trash2 className="size-3.5" aria-hidden="true" />
                            </Button>
                          ) : null}
                        </div>
                      </li>
                    );
                  })}
                </ul>
              )}

              {canUpdate ? (
                <form
                  onSubmit={onAddAttendee}
                  className="flex flex-col gap-2 rounded-lg border p-3"
                  aria-label="Add attendee"
                >
                  {staffOptions.length > 0 ? (
                    <div className="flex gap-2 text-xs">
                      <button
                        type="button"
                        className={
                          attendeeMode === 'staff'
                            ? 'text-primary font-semibold underline underline-offset-4'
                            : 'text-muted-foreground'
                        }
                        onClick={() => setAttendeeMode('staff')}
                      >
                        Organisation member
                      </button>
                      <span aria-hidden="true">·</span>
                      <button
                        type="button"
                        className={
                          attendeeMode === 'email'
                            ? 'text-primary font-semibold underline underline-offset-4'
                            : 'text-muted-foreground'
                        }
                        onClick={() => setAttendeeMode('email')}
                      >
                        External email
                      </button>
                    </div>
                  ) : null}
                  {attendeeMode === 'staff' && staffOptions.length > 0 ? (
                    <div className="flex flex-col gap-1">
                      <label htmlFor="cal-attendee-staff" className="text-xs font-medium">
                        Member
                      </label>
                      <select
                        id="cal-attendee-staff"
                        className="border-input bg-surface rounded border px-2 py-1 text-sm"
                        value={attendeeUserId}
                        onChange={(e) => setAttendeeUserId(e.target.value)}
                      >
                        <option value="">Choose member…</option>
                        {staffOptions.map((member) => (
                          <option key={member.userId} value={member.userId}>
                            {member.name} ({member.email})
                          </option>
                        ))}
                      </select>
                    </div>
                  ) : (
                    <div className="grid gap-2 sm:grid-cols-2">
                      <div className="flex flex-col gap-1">
                        <label
                          htmlFor="cal-attendee-email"
                          className="text-xs font-medium"
                        >
                          Guest email
                        </label>
                        <input
                          id="cal-attendee-email"
                          type="email"
                          className="border-input bg-surface rounded border px-2 py-1 text-sm"
                          value={attendeeEmail}
                          onChange={(e) => setAttendeeEmail(e.target.value)}
                          placeholder="guest@example.org"
                        />
                      </div>
                      <div className="flex flex-col gap-1">
                        <label
                          htmlFor="cal-attendee-name"
                          className="text-xs font-medium"
                        >
                          Name (optional)
                        </label>
                        <input
                          id="cal-attendee-name"
                          className="border-input bg-surface rounded border px-2 py-1 text-sm"
                          value={attendeeName}
                          onChange={(e) => setAttendeeName(e.target.value)}
                          placeholder="Elder / guest name"
                        />
                      </div>
                    </div>
                  )}
                  <div>
                    <Button
                      type="submit"
                      size="sm"
                      variant="outline"
                      disabled={busy === 'add-attendee'}
                    >
                      {busy === 'add-attendee' ? 'Adding…' : 'Add attendee'}
                    </Button>
                  </div>
                </form>
              ) : null}
            </div>

            {/* Reminders */}
            <div className="flex flex-col gap-3">
              <h3 className="inline-flex items-center gap-1.5 text-sm font-semibold">
                <Bell className="size-4" aria-hidden="true" />
                Reminders ({details.reminders.length})
              </h3>

              {details.reminders.length === 0 ? (
                <p className="text-muted-foreground text-xs">No reminders set yet.</p>
              ) : (
                <ul className="divide-border divide-y rounded-lg border text-sm">
                  {details.reminders.map((reminder) => (
                    <li
                      key={reminder.id}
                      className="flex items-center justify-between gap-2 px-3 py-2"
                    >
                      <div>
                        <p className="font-medium">
                          {formatReminderLead(reminder.minutesBefore)}
                        </p>
                        <p className="text-muted-foreground text-xs">
                          {reminder.channel === 'email' ? 'Email' : 'In-app'} ·{' '}
                          {!reminder.sentAt
                            ? 'Pending'
                            : details.event.rrule
                              ? `Last sent ${new Date(reminder.sentAt).toLocaleDateString('en-AU')}`
                              : 'Sent'}
                        </p>
                      </div>
                      {canUpdate ? (
                        <Button
                          type="button"
                          size="sm"
                          variant="ghost"
                          aria-label={`Remove ${formatReminderLead(reminder.minutesBefore)} reminder`}
                          disabled={busy === `rm-reminder:${reminder.id}`}
                          onClick={() => void onRemoveReminder(reminder.id)}
                        >
                          <Trash2 className="size-3.5" aria-hidden="true" />
                        </Button>
                      ) : null}
                    </li>
                  ))}
                </ul>
              )}

              {canUpdate ? (
                <form
                  onSubmit={onAddReminder}
                  className="flex flex-wrap items-end gap-2 rounded-lg border p-3"
                  aria-label="Add reminder"
                >
                  <div className="flex flex-1 flex-col gap-1">
                    <label htmlFor="cal-reminder-lead" className="text-xs font-medium">
                      When
                    </label>
                    <select
                      id="cal-reminder-lead"
                      className="border-input bg-surface rounded border px-2 py-1 text-sm"
                      value={reminderMinutes}
                      onChange={(e) => setReminderMinutes(e.target.value)}
                    >
                      {REMINDER_PRESETS.map((preset) => (
                        <option key={preset.minutes} value={String(preset.minutes)}>
                          {preset.label}
                        </option>
                      ))}
                    </select>
                  </div>
                  <div className="flex flex-col gap-1">
                    <label htmlFor="cal-reminder-channel" className="text-xs font-medium">
                      Channel
                    </label>
                    <select
                      id="cal-reminder-channel"
                      className="border-input bg-surface rounded border px-2 py-1 text-sm"
                      value={reminderChannel}
                      onChange={(e) =>
                        setReminderChannel(e.target.value as 'in-app' | 'email')
                      }
                    >
                      <option value="in-app">In-app</option>
                      <option value="email">Email</option>
                    </select>
                  </div>
                  <Button
                    type="submit"
                    size="sm"
                    variant="outline"
                    disabled={busy === 'add-reminder'}
                  >
                    {busy === 'add-reminder' ? 'Adding…' : 'Add reminder'}
                  </Button>
                </form>
              ) : null}
            </div>
          </div>
        </>
      ) : null}
    </section>
  );
}
