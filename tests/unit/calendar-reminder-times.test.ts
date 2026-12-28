import { describe, expect, it } from 'vitest';
import {
  datesToRemind,
  reminderKey,
  reminderStart,
} from '@/domains/calendar/reminder-times';

const at = (iso: string) => new Date(iso);
const weekly = {
  // Mondays at 10 am in Sydney; clocks go back on 4 April 2027.
  startAt: at('2027-03-21T23:00:00.000Z'),
  rrule: 'FREQ=WEEKLY;COUNT=4',
  exdate: '20270328T230000Z',
  timezone: 'Australia/Sydney',
};

describe('dates to remind people about', () => {
  const remind = (now: string, sentAt: string | null, minutesBefore = 60) =>
    datesToRemind({
      event: weekly,
      minutesBefore,
      sentAt: sentAt ? at(sentAt) : null,
      now: at(now),
    }).map((date) => date.toISOString());

  it('reminds for each date once, following the local time and skipped dates', () => {
    expect(remind('2027-03-21T21:59:00.000Z', null)).toEqual([]);
    expect(remind('2027-03-21T22:00:00.000Z', null)).toEqual([
      '2027-03-21T23:00:00.000Z',
    ]);
    const sent = '2027-03-21T22:00:00.000Z';
    expect(remind('2027-03-21T22:05:00.000Z', sent)).toEqual([]);
    // The second week is skipped, and the third is an hour later in UTC.
    expect(remind('2027-03-28T22:30:00.000Z', sent)).toEqual([]);
    expect(remind('2027-04-04T22:30:00.000Z', sent)).toEqual([]);
    expect(remind('2027-04-04T23:00:00.000Z', sent)).toEqual([
      '2027-04-05T00:00:00.000Z',
    ]);
    expect(remind('2027-04-19T00:00:00.000Z', '2027-04-11T23:00:00.000Z')).toEqual([]);
  });

  it('starts a new reminder with the next date only', () => {
    const daily = { ...weekly, rrule: 'FREQ=DAILY;COUNT=30', exdate: null };
    const dates = (sentAt: Date | null, now: string) =>
      datesToRemind({ event: daily, minutesBefore: 10_080, sentAt, now: at(now) }).map(
        (date) => date.toISOString(),
      );
    const added = at('2027-03-23T00:00:00.000Z');
    expect(dates(null, added.toISOString())).toEqual(['2027-03-23T23:00:00.000Z']);
    // From then on, one a day with a week's notice, even after a missed run.
    expect(dates(added, '2027-03-24T23:30:00.000Z')).toEqual([
      '2027-03-30T23:00:00.000Z',
      '2027-03-31T23:00:00.000Z',
    ]);
  });

  it('reads the date back from a notice, but not from older ones', () => {
    const start = at('2027-04-05T00:00:00.000Z');
    expect(reminderStart(reminderKey('r-1', 'u-1', start))).toEqual(start);
    expect(reminderStart('calendar-reminder:r-1:u-1')).toBeNull();
    expect(reminderStart('calendar-reminder:r-1:u-1:soon')).toBeNull();
    expect(reminderStart(null)).toBeNull();
  });
});
