import { describe, expect, it } from 'vitest';
import { formatServerTime } from '@/domains/calendar/format';
import { activitySince, buildApplicationActivity } from '@/domains/dashboard/weeks';

/** These hold whatever time zone the server is set to. */
describe('server-side dates', () => {
  it('shows Sydney time, in and out of daylight saving', () => {
    const tidy = (value: string) => value.replace(/\s/g, ' ');
    expect(tidy(formatServerTime(new Date('2026-12-28T08:24:00Z')))).toBe(
      '28 Dec 2026, 7:24 pm',
    );
    expect(tidy(formatServerTime(new Date('2026-06-30T23:30:00Z')))).toBe(
      '1 July 2026, 9:30 am',
    );
  });

  it('starts each week on Monday morning in Sydney', () => {
    // Wednesday 14 October 2026. Daylight saving began on 4 October.
    const now = new Date('2026-10-14T02:00:00Z');
    const at = (iso: string) => new Date(iso);
    const weeks = buildApplicationActivity(
      [
        at('2026-10-11T12:59:59Z'), // Sunday, one second to midnight
        at('2026-10-11T13:00:00Z'), // Monday, midnight
        at('2026-08-23T14:00:00Z'), // Monday 24 August, the first moment shown
        at('2026-08-23T13:59:59Z'), // the second before, so not shown
      ],
      now,
    );
    expect(weeks.map(({ count }) => count)).toEqual([1, 0, 0, 0, 0, 0, 1, 1]);
    expect(weeks[0]?.label).toMatch(/^24 Aug/);
    expect(weeks.at(-1)?.label).toMatch(/^12 Oct/);
    // The rows read must reach back to the first moment of the oldest week.
    expect(activitySince(now).getTime()).toBeLessThanOrEqual(
      at('2026-08-23T14:00:00Z').getTime(),
    );
  });
});
