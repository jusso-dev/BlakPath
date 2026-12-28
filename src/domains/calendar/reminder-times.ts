import { expandOccurrences } from './recurrence';

/** How long after an event starts a late reminder is still worth sending. */
export const REMINDER_GRACE_MS = 2 * 3_600_000;

/**
 * The dates a reminder should go out for now, usually none or one.
 *
 * A repeating event has a reminder for each date. `sentAt` is when this reminder
 * last went out, so only dates that fell due since then are left. One that has
 * never gone out starts with the next date, or a new daily event with a week's
 * notice would send seven at once.
 */
export function datesToRemind(input: {
  event: {
    startAt: Date;
    rrule: string | null;
    exdate: string | null;
    timezone: string;
  };
  minutesBefore: number;
  sentAt: Date | null;
  now: Date;
}): Date[] {
  const { event, sentAt, now } = input;
  const leadMs = input.minutesBefore * 60_000;
  const due = expandOccurrences({
    start: event.startAt,
    rrule: event.rrule,
    exdate: event.exdate,
    timezone: event.timezone,
    from: new Date(now.getTime() - REMINDER_GRACE_MS),
    to: new Date(now.getTime() + leadMs),
  }).map((occurrence) => occurrence.start);
  if (!sentAt) {
    const next = due.find((start) => start >= now) ?? due.at(-1);
    return next ? [next] : [];
  }
  return due.filter((start) => start.getTime() - leadMs > sentAt.getTime());
}

/** One notice per reminder, person and date, however often the sweep runs. */
export function reminderKey(reminderId: string, userId: string, start: Date): string {
  return `calendar-reminder:${reminderId}:${userId}:${start.toISOString()}`;
}

/** The date a notice is about, from its key. Null for older keys without one. */
export function reminderStart(key: string | null | undefined): Date | null {
  const iso = /^calendar-reminder:[^:]+:[^:]+:(.+)$/.exec(key ?? '')?.[1];
  const start = iso ? new Date(iso) : null;
  return start && !Number.isNaN(start.getTime()) ? start : null;
}
