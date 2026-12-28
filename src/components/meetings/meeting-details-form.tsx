'use client';

import { useRouter } from 'next/navigation';
import { useState, type FormEvent } from 'react';
import { SavedElsewhere } from '@/components/concurrency/saved-elsewhere';
import { Alert } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { toLocalDateTimeInput } from '@/lib/calendar/date-input';

export interface MeetingDetails {
  title: string;
  scheduledStart: string;
  scheduledEnd: string | null;
  location: string | null;
}

type Field = keyof MeetingDetails;
const FIELDS: readonly Field[] = ['title', 'scheduledStart', 'scheduledEnd', 'location'];

const LABELS: Record<Field, string> = {
  title: 'Title',
  scheduledStart: 'Starts',
  scheduledEnd: 'Ends',
  location: 'Location',
};

function shown(details: MeetingDetails, field: Field): string {
  const value = details[field];
  if (!value) return 'none';
  return field === 'scheduledStart' || field === 'scheduledEnd'
    ? new Date(value).toLocaleString('en-AU')
    : value;
}

/**
 * Change a meeting's title, time or place. Sends only what the person changed,
 * with what they saw before, so a colleague's other changes are left alone and
 * a clash is refused instead of being written over.
 */
export function MeetingDetailsForm({
  meetingId,
  saved,
  onDone,
}: {
  meetingId: string;
  /** The meeting as the page has it now. */
  saved: MeetingDetails;
  /** Closes the form, with a message to show if something was saved. */
  onDone: (message: string | null) => void;
}) {
  const router = useRouter();
  /** The meeting as it was when this person began. */
  const [base, setBase] = useState(saved);
  const [title, setTitle] = useState(saved.title);
  const [start, setStart] = useState(toLocalDateTimeInput(saved.scheduledStart));
  const [end, setEnd] = useState(toLocalDateTimeInput(saved.scheduledEnd));
  const [location, setLocation] = useState(saved.location ?? '');
  /** Fields in saves that were refused. */
  const [attempted, setAttempted] = useState<readonly Field[]>([]);
  const [refused, setRefused] = useState(false);
  /** The saved copy the last save was checked against. */
  const [against, setAgainst] = useState(saved);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  /** The page now holds a newer copy than the one that was refused. */
  const overtaken = refused && FIELDS.some((field) => saved[field] !== against[field]);

  function restart() {
    setBase(saved);
    setAgainst(saved);
    setTitle(saved.title);
    setStart(toLocalDateTimeInput(saved.scheduledStart));
    setEnd(toLocalDateTimeInput(saved.scheduledEnd));
    setLocation(saved.location ?? '');
    setAttempted([]);
    setRefused(false);
    setError(null);
  }

  // The boxes show no seconds, so a time left alone keeps its exact saved value.
  function time(typed: string, before: string | null): string | null {
    if (typed === toLocalDateTimeInput(before)) return before;
    const date = new Date(typed);
    return Number.isNaN(date.getTime()) ? null : date.toISOString();
  }
  const values: Record<Field, string | null> = {
    title: title.trim(),
    scheduledStart: time(start, base.scheduledStart),
    scheduledEnd: time(end, base.scheduledEnd),
    location: location.trim() || null,
  };
  const changes = FIELDS.filter(
    (field) =>
      (values[field] !== base[field] || attempted.includes(field)) &&
      !(overtaken && values[field] === saved[field]),
  );

  async function onSubmit(event: FormEvent) {
    event.preventDefault();
    if (changes.length === 0) {
      onDone(null);
      return;
    }
    const seen = overtaken ? saved : against;
    // The start and end say together when it is, so check both.
    const checked = new Set(changes);
    if (checked.has('scheduledStart') || checked.has('scheduledEnd')) {
      checked.add('scheduledStart').add('scheduledEnd');
    }
    setBusy(true);
    setError(null);
    try {
      const response = await fetch(`/api/meetings/${meetingId}`, {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          ...Object.fromEntries(changes.map((field) => [field, values[field]])),
          expected: Object.fromEntries([...checked].map((field) => [field, seen[field]])),
        }),
      });
      if (response.ok) {
        onDone('Meeting changed.');
        router.refresh();
        return;
      }
      const body = (await response.json().catch(() => null)) as { code?: string } | null;
      if (body?.code === 'CONCURRENCY_CONFLICT') {
        setAgainst(seen);
        setAttempted((fields) => [...fields, ...changes]);
        setRefused(true);
        router.refresh();
        return;
      }
      setError(
        body?.code === 'MEETING_HELD'
          ? 'This meeting has minutes or a recorded outcome, so it cannot be changed.'
          : response.status === 403
            ? 'Your role does not allow that, or the meeting is no longer available.'
            : 'That could not be saved. Check that the meeting ends after it starts.',
      );
    } catch {
      setError('That could not be saved. Check your connection and try again.');
    } finally {
      setBusy(false);
    }
  }

  return (
    <form
      onSubmit={onSubmit}
      aria-label="Change meeting details"
      className="border-border grid gap-4 rounded-lg border p-4 sm:grid-cols-2 print:hidden"
    >
      {error ? (
        <Alert tone="destructive" role="alert" className="sm:col-span-2">
          {error}
        </Alert>
      ) : null}
      <div className="grid gap-2 sm:col-span-2">
        <Label htmlFor="change-meeting-title">Title</Label>
        <Input
          id="change-meeting-title"
          value={title}
          onChange={(event) => setTitle(event.target.value)}
          maxLength={200}
          required
        />
      </div>
      <div className="grid gap-2">
        <Label htmlFor="change-meeting-start">Starts</Label>
        <Input
          id="change-meeting-start"
          type="datetime-local"
          value={start}
          onChange={(event) => setStart(event.target.value)}
          required
        />
      </div>
      <div className="grid gap-2">
        <Label htmlFor="change-meeting-end">Ends (optional)</Label>
        <Input
          id="change-meeting-end"
          type="datetime-local"
          value={end}
          onChange={(event) => setEnd(event.target.value)}
        />
      </div>
      <div className="grid gap-2 sm:col-span-2">
        <Label htmlFor="change-meeting-location">Location (optional)</Label>
        <Input
          id="change-meeting-location"
          value={location}
          onChange={(event) => setLocation(event.target.value)}
          maxLength={300}
        />
      </div>
      <p className="text-muted-foreground text-sm sm:col-span-2">
        Committee members get a notice when the time or place changes.
      </p>
      {refused ? (
        <div className="sm:col-span-2">
          <SavedElsewhere
            what="meeting"
            overtaken={overtaken}
            saving={busy}
            onDiscard={restart}
          >
            {changes.length === 0 ? <p>It already has your changes.</p> : null}
            {changes.map((field) => (
              <p key={field}>
                {LABELS[field]}: {shown(saved, field)}
              </p>
            ))}
          </SavedElsewhere>
        </div>
      ) : null}
      <div className="flex flex-wrap gap-2 sm:col-span-2">
        <Button type="submit" disabled={busy}>
          {busy
            ? 'Saving…'
            : overtaken
              ? 'Replace these with my changes'
              : 'Save changes'}
        </Button>
        <Button
          type="button"
          variant="ghost"
          disabled={busy}
          onClick={() => onDone(null)}
        >
          Close without saving
        </Button>
      </div>
    </form>
  );
}
