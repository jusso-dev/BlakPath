import { DEFAULT_EVENT_TIMEZONE } from '@/domains/calendar/format';
import { createZoneFormatter, wallPartsInZone } from '@/lib/calendar/zone';

/** A display-safe weekly count used by the dashboard's application activity chart. */
export interface ApplicationActivityPoint {
  label: string;
  count: number;
}

const DAY_MS = 86_400_000;
const WEEKS = 8;
const formatter = createZoneFormatter(DEFAULT_EVENT_TIMEZONE);

/**
 * The Monday of the local week an instant falls in, as a day number. Counted on
 * the calendar, not the clock, so the server's own time zone and the two changes
 * to daylight saving do not move a week's edge.
 */
function mondayOf(at: Date): number {
  if (!formatter) throw new Error(`Unknown time zone: ${DEFAULT_EVENT_TIMEZONE}`);
  const { year, month, day } = wallPartsInZone(at, formatter);
  const date = Date.UTC(year, month - 1, day);
  const daysSinceMonday = (new Date(date).getUTCDay() + 6) % 7;
  return date / DAY_MS - daysSinceMonday;
}

/** Early enough to include all of the oldest week shown, wherever `now` falls. */
export function activitySince(now: Date): Date {
  return new Date((mondayOf(now) - (WEEKS - 1) * 7 - 1) * DAY_MS);
}

/** Build eight complete weekly buckets, including quiet weeks as zero. */
export function buildApplicationActivity(
  createdAt: readonly Date[],
  now: Date,
): ApplicationActivityPoint[] {
  const thisWeek = mondayOf(now);
  const counts = new Map<number, number>();
  for (const created of createdAt) {
    const week = mondayOf(created);
    counts.set(week, (counts.get(week) ?? 0) + 1);
  }
  return Array.from({ length: WEEKS }, (_, index) => {
    const week = thisWeek - (WEEKS - 1 - index) * 7;
    return {
      label: new Date(week * DAY_MS).toLocaleDateString('en-AU', {
        day: 'numeric',
        month: 'short',
        timeZone: 'UTC',
      }),
      count: counts.get(week) ?? 0,
    };
  });
}
