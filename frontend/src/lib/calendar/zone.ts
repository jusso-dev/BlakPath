/**
 * Wall-clock time in a named zone, to and from instants. Pure: the zone rules
 * come from the runtime's `Intl` data.
 */

export interface WallClockParts {
  year: number;
  month: number;
  day: number;
  hour: number;
  minute: number;
  second: number;
}

/** Null when `timezone` is empty or not a zone this runtime knows. */
export function createZoneFormatter(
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

export function wallPartsInZone(
  date: Date,
  formatter: Intl.DateTimeFormat,
): WallClockParts {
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

/** The instant a clock in the formatter's zone shows `target`. */
export function wallTimeToUtc(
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

/** Zone names Outlook writes, for the places BlakPath is used. */
const WINDOWS_ZONES: Readonly<Record<string, string>> = {
  'AUS Eastern Standard Time': 'Australia/Sydney',
  'E. Australia Standard Time': 'Australia/Brisbane',
  'Tasmania Standard Time': 'Australia/Hobart',
  'Cen. Australia Standard Time': 'Australia/Adelaide',
  'AUS Central Standard Time': 'Australia/Darwin',
  'W. Australia Standard Time': 'Australia/Perth',
  'Aus Central W. Standard Time': 'Australia/Eucla',
  'Lord Howe Standard Time': 'Australia/Lord_Howe',
  'New Zealand Standard Time': 'Pacific/Auckland',
  '(UTC+10:00) Canberra, Melbourne, Sydney': 'Australia/Sydney',
  '(UTC+10:00) Brisbane': 'Australia/Brisbane',
  '(UTC+10:00) Hobart': 'Australia/Hobart',
  '(UTC+09:30) Adelaide': 'Australia/Adelaide',
  '(UTC+09:30) Darwin': 'Australia/Darwin',
  '(UTC+08:00) Perth': 'Australia/Perth',
};

/**
 * Formatter for the zone name in a calendar file: an IANA name, one of
 * Outlook's, or an IANA name behind a vendor prefix. Null when it is none of
 * these, so the caller can refuse rather than guess a time.
 */
export function zoneFormatterFor(name: string): Intl.DateTimeFormat | null {
  const zone = name.trim();
  const known = createZoneFormatter(WINDOWS_ZONES[zone] ?? zone);
  if (known) return known;
  // `/vendor.example/America/Argentina/Buenos_Aires`: longest ending first.
  const segments = zone.split('/').filter(Boolean);
  for (let from = 1; from < segments.length - 1; from += 1) {
    const formatter = createZoneFormatter(segments.slice(from).join('/'));
    if (formatter) return formatter;
  }
  return null;
}
