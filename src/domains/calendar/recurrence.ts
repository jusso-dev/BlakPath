/**
 * Pure recurrence + conflict helpers. No DB, no network — unit-tested.
 * Supports master RRULE subset used by BlakPath: FREQ=DAILY|WEEKLY with
 * COUNT (1..365) or UNTIL (UTC basic format). Anything else returns single.
 */

export interface Occurrence {
  start: Date;
  end: Date | null;
}

interface ParsedRule {
  freq: 'DAILY' | 'WEEKLY';
  count?: number;
  until?: Date;
}

export function parseRrule(rrule: string | null | undefined): ParsedRule | null {
  if (!rrule) return null;
  const match = /^FREQ=(DAILY|WEEKLY);(COUNT=(\d{1,3})|UNTIL=(\d{8}T\d{6}Z))$/.exec(
    rrule.trim(),
  );
  if (!match) return null;
  const freq = match[1] as 'DAILY' | 'WEEKLY';
  if (match[3]) {
    const count = Math.min(365, Math.max(1, Number(match[3])));
    return { freq, count };
  }
  if (match[4]) {
    const v = match[4];
    const until = new Date(
      Date.UTC(
        Number(v.slice(0, 4)),
        Number(v.slice(4, 6)) - 1,
        Number(v.slice(6, 8)),
        Number(v.slice(9, 11)),
        Number(v.slice(11, 13)),
        Number(v.slice(13, 15)),
      ),
    );
    return { freq, until };
  }
  return null;
}

/** Parse EXDATE comma list (UTC basic format) into timestamps. Invalid skipped. */
export function parseExdates(exdate: string | null | undefined): number[] {
  if (!exdate) return [];
  const out: number[] = [];
  for (const part of exdate.split(',')) {
    const v = part.trim();
    const m = /^(\d{4})(\d{2})(\d{2})T(\d{2})(\d{2})(\d{2})Z$/.exec(v);
    if (!m) continue;
    out.push(
      Date.UTC(
        Number(m[1]),
        Number(m[2]) - 1,
        Number(m[3]),
        Number(m[4]),
        Number(m[5]),
        Number(m[6]),
      ),
    );
  }
  return out;
}

/** Serialise timestamps to EXDATE comma list. */
export function formatExdates(timestamps: readonly number[]): string {
  return timestamps
    .map((t) => {
      const d = new Date(t);
      const p = (n: number, w = 2) => String(n).padStart(w, '0');
      return `${d.getUTCFullYear()}${p(d.getUTCMonth() + 1)}${p(d.getUTCDate())}T${p(d.getUTCHours())}${p(d.getUTCMinutes())}${p(d.getUTCSeconds())}Z`;
    })
    .join(',');
}

interface WallClockParts {
  year: number;
  month: number;
  day: number;
  hour: number;
  minute: number;
  second: number;
}

function createZoneFormatter(
  timezone: string | null | undefined,
): Intl.DateTimeFormat | null {
  if (!timezone) return null;
  try {
    return new Intl.DateTimeFormat('en-CA', {
      timeZone: timezone,
      year: 'numeric',
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
      second: '2-digit',
      hourCycle: 'h23',
    });
  } catch {
    return null;
  }
}

function wallPartsInZone(date: Date, formatter: Intl.DateTimeFormat): WallClockParts {
  const parts = formatter.formatToParts(date);
  let year = 0;
  let month = 1;
  let day = 1;
  let hour = 0;
  let minute = 0;
  let second = 0;
  for (const part of parts) {
    if (part.type === 'year') year = Number(part.value);
    else if (part.type === 'month') month = Number(part.value);
    else if (part.type === 'day') day = Number(part.value);
    else if (part.type === 'hour') hour = Number(part.value) % 24;
    else if (part.type === 'minute') minute = Number(part.value);
    else if (part.type === 'second') second = Number(part.value);
  }
  return { year, month, day, hour, minute, second };
}

function zoneOffsetMs(utcMs: number, formatter: Intl.DateTimeFormat): number {
  const p = wallPartsInZone(new Date(utcMs), formatter);
  const asUtc = Date.UTC(p.year, p.month - 1, p.day, p.hour, p.minute, p.second);
  // Align to whole seconds so sub-second milliseconds cancel out cleanly.
  const wholeSecondUtc = Math.floor(utcMs / 1000) * 1000;
  return asUtc - wholeSecondUtc;
}

function matchesWall(
  utcMs: number,
  target: WallClockParts,
  formatter: Intl.DateTimeFormat,
): boolean {
  const actual = wallPartsInZone(new Date(utcMs), formatter);
  return (
    actual.year === target.year &&
    actual.month === target.month &&
    actual.day === target.day &&
    actual.hour === target.hour &&
    actual.minute === target.minute &&
    actual.second === target.second
  );
}

function wallTimeToUtc(
  target: WallClockParts,
  ms: number,
  formatter: Intl.DateTimeFormat,
): Date {
  const targetWallMs = Date.UTC(
    target.year,
    target.month - 1,
    target.day,
    target.hour,
    target.minute,
    target.second,
    ms,
  );
  const offEarly = zoneOffsetMs(targetWallMs - 86_400_000, formatter);
  const offLate = zoneOffsetMs(targetWallMs + 86_400_000, formatter);
  const candEarly = targetWallMs - offEarly;
  const candLate = targetWallMs - offLate;
  const earlyMatches = matchesWall(candEarly, target, formatter);
  const lateMatches = matchesWall(candLate, target, formatter);

  if (earlyMatches && lateMatches) {
    // Fall-back fold: local wall time occurs twice; choose the earlier instant (RFC 5545).
    return new Date(Math.min(candEarly, candLate));
  }
  if (earlyMatches) return new Date(candEarly);
  if (lateMatches) return new Date(candLate);
  // Spring-forward gap: nonexistent local time; apply pre-transition offset
  // (RFC 5545 §3.3.5 / Erratum 4271).
  return new Date(candEarly);
}

/**
 * Expand master into occurrences within [from, to]. Caps at 365.
 * When `timezone` is a valid IANA zone, calendar dates advance in that
 * authoring timezone so local wall-clock time stays consistent across DST.
 */
export function expandOccurrences(input: {
  start: Date;
  end?: Date | null;
  rrule?: string | null;
  exdate?: string | null;
  timezone?: string | null;
  from: Date;
  to: Date;
}): Occurrence[] {
  const { start, end, rrule, exdate, timezone, from, to } = input;
  const rule = parseRrule(rrule);
  if (!rule) {
    return start >= from && start <= to ? [{ start, end: end ?? null }] : [];
  }
  const excluded = new Set(parseExdates(exdate));
  const stepDays = rule.freq === 'DAILY' ? 1 : 7;
  const durationMs = end ? end.getTime() - start.getTime() : 0;
  const formatter = createZoneFormatter(timezone);
  const baseWall = formatter ? wallPartsInZone(start, formatter) : null;
  const startMs = start.getUTCMilliseconds();
  const out: Occurrence[] = [];
  const max = rule.count ?? 365;
  for (let i = 0; i < max; i += 1) {
    let s: Date;
    if (i === 0) {
      s = start;
    } else if (formatter && baseWall) {
      const cal = new Date(
        Date.UTC(baseWall.year, baseWall.month - 1, baseWall.day + i * stepDays),
      );
      s = wallTimeToUtc(
        {
          year: cal.getUTCFullYear(),
          month: cal.getUTCMonth() + 1,
          day: cal.getUTCDate(),
          hour: baseWall.hour,
          minute: baseWall.minute,
          second: baseWall.second,
        },
        startMs,
        formatter,
      );
    } else {
      s = new Date(start.getTime() + i * stepDays * 86_400_000);
    }
    if (s > to) break;
    if (rule.until && s > rule.until) break;
    if (excluded.has(s.getTime())) continue;
    const e = end ? new Date(s.getTime() + durationMs) : null;
    if (s >= from && s <= to) out.push({ start: s, end: e });
    if (out.length >= 365) break;
  }
  return out;
}

/** True when [aStart,aEnd) overlaps [bStart,bEnd). Open end = 1h default. */
export function overlaps(
  aStart: Date,
  aEnd: Date | null,
  bStart: Date,
  bEnd: Date | null,
): boolean {
  const aE = aEnd ? aEnd.getTime() : aStart.getTime() + 3_600_000;
  const bE = bEnd ? bEnd.getTime() : bStart.getTime() + 3_600_000;
  return aStart.getTime() < bE && bStart.getTime() < aE;
}
