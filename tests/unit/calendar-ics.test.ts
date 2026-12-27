import { describe, expect, it } from 'vitest';
import {
  buildIcs,
  escapeIcsText,
  formatIcsUtc,
  parseIcs,
  parseIcsDate,
  unescapeIcsText,
  type IcsEvent,
} from '@/lib/calendar/ics';

const NOW = new Date(Date.UTC(2026, 6, 12, 3, 0, 0));

describe('ics serialisation', () => {
  it('formats UTC timestamps as YYYYMMDDTHHMMSSZ', () => {
    expect(formatIcsUtc(new Date(Date.UTC(2026, 7, 1, 9, 30, 0)))).toBe(
      '20260801T093000Z',
    );
  });

  it('escapes and unescapes RFC 5545 TEXT symmetrically', () => {
    const raw = 'Meeting; re: A, B\\C\nsecond line';
    expect(unescapeIcsText(escapeIcsText(raw))).toBe(raw);
  });

  it('emits a spec-shaped VCALENDAR with CRLF endings', () => {
    const event: IcsEvent = {
      uid: 'm1@blakpath',
      start: new Date(Date.UTC(2026, 7, 1, 9, 0, 0)),
      end: new Date(Date.UTC(2026, 7, 1, 10, 0, 0)),
      summary: 'Committee sitting',
      location: 'Meeting room',
    };
    const ics = buildIcs({ events: [event], now: NOW });
    expect(ics).toContain('BEGIN:VCALENDAR');
    expect(ics).toContain('PRODID:-//BlakPath//Meetings//EN');
    expect(ics).toContain('BEGIN:VEVENT');
    expect(ics).toContain('UID:m1@blakpath');
    expect(ics).toContain('DTSTART:20260801T090000Z');
    expect(ics).toContain('SUMMARY:Committee sitting');
    expect(ics).toContain('END:VCALENDAR');
    expect(ics.endsWith('\r\n')).toBe(true);
    expect(ics).toContain('\r\n');
  });
});

describe('ics parsing', () => {
  it('parses UTC, floating and date-only DTSTART forms', () => {
    expect(parseIcsDate('20260801T090000Z')?.toISOString()).toBe(
      '2026-08-01T09:00:00.000Z',
    );
    expect(parseIcsDate('20260801T090000')?.toISOString()).toBe(
      '2026-08-01T09:00:00.000Z',
    );
    expect(parseIcsDate('20260801')?.toISOString()).toBe('2026-08-01T00:00:00.000Z');
    expect(parseIcsDate('not-a-date')).toBeNull();
  });

  it('round-trips build → parse', () => {
    const event: IcsEvent = {
      uid: 'm2@blakpath',
      start: new Date(Date.UTC(2026, 7, 3, 14, 0, 0)),
      end: new Date(Date.UTC(2026, 7, 3, 15, 30, 0)),
      summary: 'Panel review; cohort A, B',
      description: 'Line one\nLine two',
      location: 'Boardroom',
    };
    const ics = buildIcs({ events: [event], now: NOW });
    const parsed = parseIcs(ics).events;
    expect(parsed).toHaveLength(1);
    const p = parsed[0]!;
    expect(p.uid).toBe('m2@blakpath');
    expect(p.summary).toBe('Panel review; cohort A, B');
    expect(p.description).toBe('Line one\nLine two');
    expect(p.location).toBe('Boardroom');
    expect(p.start.toISOString()).toBe('2026-08-03T14:00:00.000Z');
    expect(p.end?.toISOString()).toBe('2026-08-03T15:30:00.000Z');
  });

  it('unfolds long folded lines when parsing', () => {
    const longTitle = 'A'.repeat(120);
    const ics = buildIcs({
      events: [{ uid: 'x@bp', start: NOW, summary: longTitle }],
      now: NOW,
    });
    // The SUMMARY line must have been folded (contains a CRLF+space continuation).
    expect(ics).toContain('\r\n ');
    const parsed = parseIcs(ics).events;
    expect(parsed[0]!.summary).toBe(longTitle);
  });

  it('skips VEVENTs without a start rather than throwing', () => {
    const ics = [
      'BEGIN:VCALENDAR',
      'BEGIN:VEVENT',
      'SUMMARY:No start here',
      'END:VEVENT',
      'END:VCALENDAR',
    ].join('\r\n');
    expect(parseIcs(ics)).toEqual({ events: [], unreadable: 1 });
  });

  it('parses multiple events', () => {
    const ics = buildIcs({
      events: [
        { uid: 'a@bp', start: new Date(Date.UTC(2026, 0, 1, 9, 0, 0)), summary: 'One' },
        { uid: 'b@bp', start: new Date(Date.UTC(2026, 0, 2, 9, 0, 0)), summary: 'Two' },
      ],
      now: NOW,
    });
    expect(parseIcs(ics).events).toHaveLength(2);
  });
});

describe('ics time zones', () => {
  const file = (lines: string[], header: string[] = []) =>
    [
      'BEGIN:VCALENDAR',
      ...header,
      'BEGIN:VEVENT',
      'SUMMARY:Sitting',
      ...lines,
      'END:VEVENT',
      'END:VCALENDAR',
    ].join('\r\n');
  const startOf = (ics: string) =>
    parseIcs(ics, { defaultTimeZone: 'Australia/Sydney' }).events[0]?.start.toISOString();

  it.each([
    // 10 am is UTC+11 in Sydney's summer and UTC+10 in winter.
    ['TZID=Australia/Sydney', '20270201T100000', '2027-01-31T23:00:00.000Z'],
    ['TZID=Australia/Sydney', '20270701T100000', '2027-07-01T00:00:00.000Z'],
    ['TZID=Australia/Brisbane', '20270201T100000', '2027-02-01T00:00:00.000Z'],
    ['TZID=Australia/Darwin', '20270201T100000', '2027-02-01T00:30:00.000Z'],
    ['TZID=AUS Eastern Standard Time', '20270201T100000', '2027-01-31T23:00:00.000Z'],
    [
      'TZID="(UTC+10:00) Canberra, Melbourne, Sydney"',
      '20270201T100000',
      '2027-01-31T23:00:00.000Z',
    ],
    ['TZID=/example.org/Australia/Perth', '20270201T100000', '2027-02-01T02:00:00.000Z'],
    [
      'TZID=/example.org/America/Argentina/Buenos_Aires',
      '20270201T100000',
      '2027-02-01T13:00:00.000Z',
    ],
    ['TZID=/example.org/Etc/GMT+10', '20270201T100000', '2027-02-01T20:00:00.000Z'],
    // `Z` is always UTC, whatever the parameter says.
    ['TZID=Australia/Sydney', '20270201T100000Z', '2027-02-01T10:00:00.000Z'],
  ])('reads %s %s', (parameter, value, expected) => {
    expect(startOf(file([`DTSTART;${parameter}:${value}`]))).toBe(expected);
  });

  it('uses the default zone, or the one the file names, when a time has none', () => {
    const lines = ['DTSTART:20270201T100000'];
    expect(startOf(file(lines))).toBe('2027-01-31T23:00:00.000Z');
    expect(startOf(file(lines, ['X-WR-TIMEZONE:Australia/Perth']))).toBe(
      '2027-02-01T02:00:00.000Z',
    );
    expect(startOf(file(['DTSTART;VALUE=DATE:20270201']))).toBe(
      '2027-01-31T13:00:00.000Z',
    );
  });

  it.each([
    ['its zone is unknown', ['DTSTART;TZID=Custom Zone 1:20270201T100000'], []],
    [
      'the file names an unknown zone',
      ['DTSTART:20270201T100000'],
      ['X-WR-TIMEZONE:Custom Zone 1'],
    ],
    [
      'its end cannot be read',
      ['DTSTART:20270201T100000Z', 'DTEND;TZID=Custom Zone 1:20270201T220000'],
      [],
    ],
    ['its date does not exist', ['DTSTART;TZID=Australia/Sydney:20270231T100000'], []],
    ['its time does not exist', ['DTSTART:20270201T250000Z'], []],
  ])('leaves out an event, without guessing, when %s', (_reason, lines, header) => {
    expect(
      parseIcs(file(lines, header), { defaultTimeZone: 'Australia/Sydney' }),
    ).toEqual({
      events: [],
      unreadable: 1,
    });
  });

  it('still reads exact times in a file that names an unknown zone', () => {
    const header = ['X-WR-TIMEZONE:Custom Zone 1'];
    expect(startOf(file(['DTSTART:20270201T100000Z'], header))).toBe(
      '2027-02-01T10:00:00.000Z',
    );
    expect(startOf(file(['DTSTART;TZID=Australia/Perth:20270201T100000'], header))).toBe(
      '2027-02-01T02:00:00.000Z',
    );
  });

  it('keeps the notes when the event has a reminder', () => {
    const ics = file([
      'DTSTART:20270201T100000Z',
      'DESCRIPTION:Bring the panel papers.',
      'BEGIN:VALARM',
      'ACTION:DISPLAY',
      'DESCRIPTION:REMINDER',
      'TRIGGER:-PT15M',
      'END:VALARM',
      'LOCATION:Boardroom',
    ]);
    expect(parseIcs(ics).events[0]).toMatchObject({
      description: 'Bring the panel papers.',
      location: 'Boardroom',
    });
  });

  it('does not read an escaped backslash before an n as a new line', () => {
    expect(unescapeIcsText('C:\\\\notes')).toBe('C:\\notes');
  });
});
