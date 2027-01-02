import type { RightsRequestStatus } from './vocabulary';
import { isOpenStatus } from './workflow';

/**
 * Due dates for rights requests, worked out on calendar dates.
 *
 * Every value is a civil date (`YYYY-MM-DD`) with no time or zone, and all
 * arithmetic uses UTC midnights. A daylight-saving change therefore cannot
 * move a due date by a day. Only "today" depends on a zone.
 */

/**
 * Default response target in calendar days. This is a product default, not a
 * statement of law: APP 12 sets 30 days for agencies and "a reasonable
 * period" for organisations.
 */
export const RESPONSE_TARGET_DAYS = 30;

/** An open request due within this many days is flagged as due soon. */
export const DUE_SOON_DAYS = 7;

/** The zone the platform records civil dates in (see evidence receipt dates). */
const CIVIL_TIME_ZONE = 'Australia/Sydney';

const DAY_MS = 86_400_000;
const ISO_DATE = /^(\d{4})-(\d{2})-(\d{2})$/;

/** UTC midnight of a civil date, or null when it is not a real date. */
function parseCalendarDate(value: string): number | null {
  const match = ISO_DATE.exec(value);
  if (!match) return null;
  const time = Date.UTC(Number(match[1]), Number(match[2]) - 1, Number(match[3]));
  // Date.UTC rolls 31 February into March; a real date survives the round trip.
  return new Date(time).toISOString().slice(0, 10) === value ? time : null;
}

function requireCalendarDate(value: string): number {
  const time = parseCalendarDate(value);
  if (time === null) throw new Error('Not a calendar date.');
  return time;
}

export function isCalendarDate(value: string): boolean {
  return parseCalendarDate(value) !== null;
}

export function addCalendarDays(value: string, days: number): string {
  return new Date(requireCalendarDate(value) + days * DAY_MS).toISOString().slice(0, 10);
}

/** Whole days from `from` to `to`; negative when `to` is earlier. */
export function calendarDaysBetween(from: string, to: string): number {
  return Math.round((requireCalendarDate(to) - requireCalendarDate(from)) / DAY_MS);
}

/** Today's civil date in the platform zone. */
export function todayCalendarDate(now: Date = new Date()): string {
  // en-CA formats as YYYY-MM-DD.
  return new Intl.DateTimeFormat('en-CA', {
    timeZone: CIVIL_TIME_ZONE,
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
  }).format(now);
}

export function defaultDueDate(receivedOn: string): string {
  return addCalendarDays(receivedOn, RESPONSE_TARGET_DAYS);
}

/** "26 January 2027". Formatted in UTC because the value has no zone. */
export function formatCalendarDate(value: string): string {
  return new Intl.DateTimeFormat('en-AU', {
    timeZone: 'UTC',
    day: 'numeric',
    month: 'long',
    year: 'numeric',
  }).format(new Date(requireCalendarDate(value)));
}

export type DueState =
  | { readonly kind: 'closed' }
  | { readonly kind: 'overdue'; readonly days: number }
  | { readonly kind: 'due_soon'; readonly days: number }
  | { readonly kind: 'on_track'; readonly days: number };

/** Where an open request sits against its due date. A due date of today is not overdue. */
export function dueStateFor(
  request: { readonly status: RightsRequestStatus; readonly dueOn: string },
  today: string,
): DueState {
  if (!isOpenStatus(request.status)) return { kind: 'closed' };
  const days = calendarDaysBetween(today, request.dueOn);
  if (days < 0) return { kind: 'overdue', days: -days };
  return { kind: days <= DUE_SOON_DAYS ? 'due_soon' : 'on_track', days };
}

function plural(days: number): string {
  return `${days} ${days === 1 ? 'day' : 'days'}`;
}

/** Text for the due state, so it never depends on colour. */
export function dueStateLabel(state: DueState): string | null {
  switch (state.kind) {
    case 'closed':
      return null;
    case 'overdue':
      return `Overdue by ${plural(state.days)}`;
    case 'due_soon':
      return state.days === 0 ? 'Due today' : `Due soon: ${plural(state.days)} left`;
    case 'on_track':
      return `${plural(state.days)} left`;
    default: {
      const unreachable: never = state;
      return unreachable;
    }
  }
}
