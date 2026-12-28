import { describe, expect, it } from 'vitest';
import {
  anyOverlap,
  bookedTimes,
  isOverBefore,
  expandOccurrences,
  formatExdates,
  overlaps,
  parseExdates,
  parseRrule,
} from '@/domains/calendar/recurrence';
import { buildIcs, parseIcs } from '@/lib/calendar/ics';

describe('parseRrule', () => {
  it('parses weekly count', () => {
    expect(parseRrule('FREQ=WEEKLY;COUNT=4')).toEqual({ freq: 'WEEKLY', count: 4 });
  });
  it('rejects unsupported freq', () => {
    expect(parseRrule('FREQ=MONTHLY;COUNT=4')).toBeNull();
  });
});

describe('expandOccurrences', () => {
  it('expands weekly count within range', () => {
    const start = new Date('2026-09-01T09:00:00Z');
    const out = expandOccurrences({
      start,
      end: new Date('2026-09-01T10:00:00Z'),
      rrule: 'FREQ=WEEKLY;COUNT=3',
      from: new Date('2026-09-01T00:00:00Z'),
      to: new Date('2026-10-01T00:00:00Z'),
    });
    expect(out).toHaveLength(3);
    expect(out[1]?.start.toISOString()).toBe('2026-09-08T09:00:00.000Z');
  });
  it('returns single outside recurrence', () => {
    const start = new Date('2026-09-01T09:00:00Z');
    const out = expandOccurrences({
      start,
      end: null,
      from: new Date('2026-10-01T00:00:00Z'),
      to: new Date('2026-11-01T00:00:00Z'),
    });
    expect(out).toHaveLength(0);
  });

  it('preserves local wall-clock time across Australia/Sydney spring-forward DST', () => {
    // Sat 2026-10-03 09:00 AEST (+10:00) -> 2026-10-02T23:00:00Z
    // Sydney clocks spring forward on Sun 2026-10-04 to AEDT (+11:00).
    // Next occurrence Sat 2026-10-10 09:00 AEDT -> 2026-10-09T22:00:00Z.
    const start = new Date('2026-10-02T23:00:00.000Z');
    const end = new Date('2026-10-03T00:00:00.000Z');
    const out = expandOccurrences({
      start,
      end,
      rrule: 'FREQ=WEEKLY;COUNT=2',
      timezone: 'Australia/Sydney',
      from: new Date('2026-10-01T00:00:00.000Z'),
      to: new Date('2026-10-20T00:00:00.000Z'),
    });
    expect(out.map((o) => o.start.toISOString())).toEqual([
      '2026-10-02T23:00:00.000Z',
      '2026-10-09T22:00:00.000Z',
    ]);
    expect(out[1]?.end?.toISOString()).toBe('2026-10-09T23:00:00.000Z');
  });

  it('preserves local midnight across Australia/Sydney fall-back DST', () => {
    // Sat 2026-04-04 00:00 AEDT (+11:00) -> 2026-04-03T13:00:00Z
    // Sydney clocks fall back on Sun 2026-04-05 to AEST (+10:00).
    // Next occurrence Sat 2026-04-11 00:00 AEST -> 2026-04-10T14:00:00Z.
    const start = new Date('2026-04-03T13:00:00.000Z');
    const out = expandOccurrences({
      start,
      end: null,
      rrule: 'FREQ=WEEKLY;COUNT=2',
      timezone: 'Australia/Sydney',
      from: new Date('2026-04-01T00:00:00.000Z'),
      to: new Date('2026-04-20T00:00:00.000Z'),
    });
    expect(out.map((o) => o.start.toISOString())).toEqual([
      '2026-04-03T13:00:00.000Z',
      '2026-04-10T14:00:00.000Z',
    ]);
  });

  it('applies pre-transition offset across spring-forward nonexistent wall times (RFC 5545)', () => {
    // America/New_York springs forward on Sun 2026-03-08 at 02:00 EST -> 03:00 EDT.
    // Daily 02:30 starting Sat 2026-03-07 02:30 EST (07:30Z):
    // - Sat 2026-03-07 02:30 EST -> 2026-03-07T07:30:00Z
    // - Sun 2026-03-08 02:30 (gap) -> 02:30 EST = 03:30 EDT -> 2026-03-08T07:30:00Z
    // - Mon 2026-03-09 02:30 EDT -> 2026-03-09T06:30:00Z
    const start = new Date('2026-03-07T07:30:00.000Z');
    const out = expandOccurrences({
      start,
      end: null,
      rrule: 'FREQ=DAILY;COUNT=3',
      timezone: 'America/New_York',
      from: new Date('2026-03-07T00:00:00.000Z'),
      to: new Date('2026-03-10T00:00:00.000Z'),
    });
    expect(out.map((o) => o.start.toISOString())).toEqual([
      '2026-03-07T07:30:00.000Z',
      '2026-03-08T07:30:00.000Z',
      '2026-03-09T06:30:00.000Z',
    ]);
  });

  it('chooses the earlier instant on fall-back ambiguous wall times (RFC 5545)', () => {
    // Australia/Sydney falls back on Sun 2026-04-05 at 03:00 AEDT -> 02:00 AEST.
    // Daily 02:30 starting Sat 2026-04-04 02:30 AEDT (+11h = 2026-04-03T15:30:00Z):
    // - Sat 2026-04-04 02:30 AEDT -> 2026-04-03T15:30:00Z
    // - Sun 2026-04-05 02:30 (fold: first 02:30 AEDT) -> 2026-04-04T15:30:00Z
    // - Mon 2026-04-06 02:30 AEST -> 2026-04-05T16:30:00Z
    const start = new Date('2026-04-03T15:30:00.000Z');
    const out = expandOccurrences({
      start,
      end: null,
      rrule: 'FREQ=DAILY;COUNT=3',
      timezone: 'Australia/Sydney',
      from: new Date('2026-04-03T00:00:00.000Z'),
      to: new Date('2026-04-07T00:00:00.000Z'),
    });
    expect(out.map((o) => o.start.toISOString())).toEqual([
      '2026-04-03T15:30:00.000Z',
      '2026-04-04T15:30:00.000Z',
      '2026-04-05T16:30:00.000Z',
    ]);
  });

  it('falls back safely when timezone is invalid', () => {
    const start = new Date('2026-09-01T09:00:00.000Z');
    const out = expandOccurrences({
      start,
      end: null,
      rrule: 'FREQ=DAILY;COUNT=2',
      timezone: 'Invalid/Timezone',
      from: new Date('2026-09-01T00:00:00.000Z'),
      to: new Date('2026-09-05T00:00:00.000Z'),
    });
    expect(out.map((o) => o.start.toISOString())).toEqual([
      '2026-09-01T09:00:00.000Z',
      '2026-09-02T09:00:00.000Z',
    ]);
  });
});

describe('overlaps', () => {
  it('detects overlap and adjacency', () => {
    const a = new Date('2026-09-01T09:00:00Z');
    const b = new Date('2026-09-01T09:30:00Z');
    const c = new Date('2026-09-01T10:00:00Z');
    expect(overlaps(a, c, b, null)).toBe(true);
    expect(overlaps(a, b, c, null)).toBe(false);
  });
});

describe('exdates', () => {
  it('parses and formats exception lists symmetrically', () => {
    const stamps = [Date.UTC(2026, 8, 8, 9, 0, 0), Date.UTC(2026, 8, 15, 9, 0, 0)];
    const text = formatExdates(stamps);
    expect(text).toBe('20260908T090000Z,20260915T090000Z');
    expect(parseExdates(text)).toEqual(stamps);
    expect(parseExdates('garbage')).toEqual([]);
  });

  it('skips excepted occurrences during expansion', () => {
    const start = new Date('2026-09-01T09:00:00Z');
    const out = expandOccurrences({
      start,
      end: new Date('2026-09-01T10:00:00Z'),
      rrule: 'FREQ=WEEKLY;COUNT=3',
      exdate: '20260908T090000Z',
      from: new Date('2026-09-01T00:00:00Z'),
      to: new Date('2026-10-01T00:00:00Z'),
    });
    expect(out.map((o) => o.start.toISOString())).toEqual([
      '2026-09-01T09:00:00.000Z',
      '2026-09-15T09:00:00.000Z',
    ]);
  });

  it('round-trips RRULE + EXDATE through ICS', () => {
    const ics = buildIcs({
      events: [
        {
          uid: 'r1@blakpath',
          start: new Date(Date.UTC(2026, 8, 1, 9, 0, 0)),
          summary: 'Weekly clinic',
          rrule: 'FREQ=WEEKLY;COUNT=4',
          exdates: [new Date(Date.UTC(2026, 8, 8, 9, 0, 0))],
        },
      ],
      now: new Date(Date.UTC(2026, 7, 1, 0, 0, 0)),
    });
    expect(ics).toContain('RRULE:FREQ=WEEKLY;COUNT=4');
    expect(ics).toContain('EXDATE:20260908T090000Z');
    const [parsed] = parseIcs(ics).events;
    expect(parsed?.rrule).toBe('FREQ=WEEKLY;COUNT=4');
    expect(parsed?.exdates).toEqual([new Date(Date.UTC(2026, 8, 8, 9, 0, 0))]);
  });
});

describe('booked times', () => {
  const at = (iso: string) => new Date(iso);
  const booking = {
    startAt: at('2027-02-01T00:00:00.000Z'),
    endAt: null,
    allDay: false,
    rrule: null,
    exdate: null,
    timezone: 'Australia/Sydney',
  };

  it('holds an all-day event from midnight to midnight, across a clock change', () => {
    // Daylight saving ends on Sunday 4 April 2027, so that day has 25 hours.
    const [day] = bookedTimes({
      ...booking,
      allDay: true,
      startAt: at('2027-04-03T23:00:00.000Z'),
    });
    expect(day).toEqual({
      start: Date.parse('2027-04-03T13:00:00.000Z'),
      end: Date.parse('2027-04-04T14:00:00.000Z'),
    });
  });

  it('does not count the day an all-day event ends at midnight', () => {
    const [days] = bookedTimes({
      ...booking,
      allDay: true,
      startAt: at('2027-01-31T13:00:00.000Z'),
      endAt: at('2027-02-02T13:00:00.000Z'),
    });
    expect(days).toEqual({
      start: Date.parse('2027-01-31T13:00:00.000Z'),
      end: Date.parse('2027-02-02T13:00:00.000Z'),
    });
  });

  it('finds an overlap anywhere in two lists, but not where they only touch', () => {
    const times = (...pairs: [number, number][]) =>
      pairs.map(([start, end]) => ({ start, end }));
    expect(anyOverlap(times([0, 1], [10, 12]), times([2, 9], [11, 13]))).toBe(true);
    expect(anyOverlap(times([0, 2], [4, 6]), times([2, 4], [6, 8]))).toBe(false);
    expect(anyOverlap([], times([0, 1]))).toBe(false);
  });

  it('only rules out a repeating booking once its last date has passed', () => {
    const weekly = { ...booking, rrule: 'FREQ=WEEKLY;COUNT=4' };
    expect(isOverBefore(weekly, Date.parse('2027-02-22T00:30:00.000Z'))).toBe(false);
    expect(isOverBefore(weekly, Date.parse('2027-04-01T00:00:00.000Z'))).toBe(true);
    const until = { ...booking, rrule: 'FREQ=DAILY;UNTIL=20270301T000000Z' };
    expect(isOverBefore(until, Date.parse('2027-03-01T00:30:00.000Z'))).toBe(false);
    expect(isOverBefore(until, Date.parse('2027-03-10T00:00:00.000Z'))).toBe(true);
  });
});
