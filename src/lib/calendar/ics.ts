import { wallTimeToUtc, zoneFormatterFor } from './zone';

/**
 * RFC 5545 iCalendar serialiser + parser.
 *
 * The serialiser is adapted from RangerOS's dependency-free `calendar-ics`
 * (exporting to Outlook / Google / Apple Calendar); the parser is new so
 * BlakPath can also IMPORT `.ics` files. Both are pure — no DB, no network — so
 * they unit-test without any harness. Times are emitted in UTC ("Z"); every
 * major client converts to the viewer's local zone on import.
 */

export type IcsEventStatus = 'CONFIRMED' | 'TENTATIVE' | 'CANCELLED';

export interface IcsEvent {
  uid: string;
  start: Date;
  end?: Date;
  summary: string;
  description?: string | null;
  location?: string | null;
  url?: string | null;
  status?: IcsEventStatus;
  categories?: string[];
  /** Recurrence rule (RRULE value without the name). */
  rrule?: string | null;
  /** Exception dates as UTC Dates. */
  exdates?: Date[];
}

const DEFAULT_DURATION_MS = 60 * 60 * 1000;

function pad(value: number): string {
  return value.toString().padStart(2, '0');
}

/** YYYYMMDDTHHMMSSZ in UTC. */
export function formatIcsUtc(date: Date): string {
  return (
    `${date.getUTCFullYear()}${pad(date.getUTCMonth() + 1)}${pad(date.getUTCDate())}` +
    `T${pad(date.getUTCHours())}${pad(date.getUTCMinutes())}${pad(date.getUTCSeconds())}Z`
  );
}

/** Escape per RFC 5545 §3.3.11 (TEXT): backslash, semicolon, comma, newline. */
export function escapeIcsText(value: string): string {
  return value
    .replace(/\\/g, '\\\\')
    .replace(/;/g, '\\;')
    .replace(/,/g, '\\,')
    .replace(/\r?\n/g, '\\n');
}

/** Reverse {@link escapeIcsText} for parsed values. */
export function unescapeIcsText(value: string): string {
  // One pass, so an escaped backslash before an `n` is not read as a newline.
  return value.replace(/\\([nN,;\\])/g, (_match, char: string) =>
    char === 'n' || char === 'N' ? '\n' : char,
  );
}

/**
 * Fold content lines to <=75 octets (RFC 5545 §3.1); continuation lines begin
 * with a single space. Byte-aware so multi-byte characters are never split.
 */
export function foldIcsLine(line: string): string {
  const encoder = new TextEncoder();
  if (encoder.encode(line).length <= 75) return line;

  const chunks: string[] = [];
  let chunk = '';
  let bytes = 0;
  for (const char of line) {
    const charBytes = encoder.encode(char).length;
    const max = chunks.length === 0 ? 75 : 74; // continuation lines lose 1 to the leading space
    if (bytes + charBytes > max) {
      chunks.push(chunk);
      chunk = char;
      bytes = charBytes;
    } else {
      chunk += char;
      bytes += charBytes;
    }
  }
  chunks.push(chunk);
  return chunks.join('\r\n ');
}

function eventLines(event: IcsEvent, stamp: string): string[] {
  const lines = [
    'BEGIN:VEVENT',
    `UID:${escapeIcsText(event.uid)}`,
    `DTSTAMP:${stamp}`,
    `DTSTART:${formatIcsUtc(event.start)}`,
    `DTEND:${formatIcsUtc(event.end ?? new Date(event.start.getTime() + DEFAULT_DURATION_MS))}`,
    `SUMMARY:${escapeIcsText(event.summary)}`,
  ];
  if (event.description) lines.push(`DESCRIPTION:${escapeIcsText(event.description)}`);
  if (event.location) lines.push(`LOCATION:${escapeIcsText(event.location)}`);
  if (event.url) lines.push(`URL:${escapeIcsText(event.url)}`);
  if (event.status) lines.push(`STATUS:${event.status}`);
  if (event.rrule) lines.push(`RRULE:${event.rrule}`);
  if (event.exdates && event.exdates.length > 0) {
    lines.push(`EXDATE:${event.exdates.map((d) => formatIcsUtc(d)).join(',')}`);
  }
  if (event.categories && event.categories.length > 0) {
    lines.push(`CATEGORIES:${event.categories.map(escapeIcsText).join(',')}`);
  }
  lines.push('END:VEVENT');
  return lines;
}

/** Serialise events into a single VCALENDAR document. */
export function buildIcs(input: {
  events: IcsEvent[];
  calendarName?: string;
  now: Date;
}): string {
  const stamp = formatIcsUtc(input.now);
  const lines = [
    'BEGIN:VCALENDAR',
    'VERSION:2.0',
    'PRODID:-//BlakPath//Meetings//EN',
    'CALSCALE:GREGORIAN',
    'METHOD:PUBLISH',
    `X-WR-CALNAME:${escapeIcsText(input.calendarName ?? 'BlakPath Meetings')}`,
    ...input.events.flatMap((event) => eventLines(event, stamp)),
    'END:VCALENDAR',
  ];
  // CRLF line endings + trailing CRLF are required by the spec; fold each line.
  return lines.map(foldIcsLine).join('\r\n') + '\r\n';
}

/* ---------------------------------------------------------------------------
 * Parser
 * ------------------------------------------------------------------------- */

/** A single event parsed from an .ics document. */
export interface ParsedIcsEvent {
  uid?: string;
  start: Date;
  end?: Date;
  summary: string;
  description?: string;
  location?: string;
  status?: string;
  rrule?: string;
  exdates?: Date[];
}

/** Unfold RFC 5545 lines: a leading space/tab continues the previous line. */
function unfoldLines(text: string): string[] {
  const rawLines = text.replace(/\r\n/g, '\n').replace(/\r/g, '\n').split('\n');
  const out: string[] = [];
  for (const line of rawLines) {
    if ((line.startsWith(' ') || line.startsWith('\t')) && out.length > 0) {
      out[out.length - 1] += line.slice(1);
    } else {
      out.push(line);
    }
  }
  return out;
}

/**
 * Parse an iCalendar date-time: UTC (`...Z`), local (`YYYYMMDDTHHMMSS`) or
 * date-only (`YYYYMMDD`, the start of that day). A value without `Z` is
 * wall-clock time in `zone`, or UTC when no zone is given. Returns null if
 * unparseable, or for a date that does not exist, such as 31 February.
 */
export function parseIcsDate(
  value: string,
  zone: Intl.DateTimeFormat | null = null,
): Date | null {
  const match = /^(\d{4})(\d{2})(\d{2})(?:T(\d{2})(\d{2})(\d{2})(Z)?)?$/.exec(
    value.trim(),
  );
  if (!match) return null;
  const [year, month, day, hour, minute, second] = match
    .slice(1, 7)
    .map((part) => Number(part ?? 0)) as [number, number, number, number, number, number];
  const utc = new Date(Date.UTC(year, month - 1, day, hour, minute, second));
  // `Date.UTC` rolls an impossible field over into the next one.
  const exists =
    utc.getUTCMonth() === month - 1 &&
    utc.getUTCDate() === day &&
    utc.getUTCHours() === hour &&
    utc.getUTCMinutes() === minute;
  if (!exists) return null;
  if (zone && !match[7]) {
    return wallTimeToUtc({ year, month, day, hour, minute, second }, 0, zone);
  }
  return utc;
}

/** Index of the first `char` outside double quotes, or -1. */
function indexOutsideQuotes(text: string, char: string): number {
  let quoted = false;
  for (let i = 0; i < text.length; i += 1) {
    if (text[i] === '"') quoted = !quoted;
    else if (!quoted && text[i] === char) return i;
  }
  return -1;
}

/**
 * Split a content line into its property name, value and `TZID` parameter, as
 * in `DTSTART;TZID=Australia/Sydney:20270201T100000`. A quoted parameter may
 * itself contain `:` or `;`.
 */
function splitProperty(line: string): { name: string; value: string; tzid?: string } {
  const colon = indexOutsideQuotes(line, ':');
  if (colon === -1) return { name: line.toUpperCase(), value: '' };
  const property = line.slice(0, colon);
  const value = line.slice(colon + 1);
  const name = property.split(';')[0]!.toUpperCase();
  const tzid = /;TZID=(?:"([^"]*)"|([^;]*))/i.exec(property);
  const zone = tzid?.[1] ?? tzid?.[2];
  return { name, value, ...(zone ? { tzid: zone } : {}) };
}

export interface ParsedIcs {
  events: ParsedIcsEvent[];
  /** Events left out because the start is missing, or a time cannot be read. */
  unreadable: number;
}

/**
 * Parse an .ics document into events. One bad entry never rejects an
 * otherwise-valid file: it is left out and counted. Times without a zone use the
 * file's own `X-WR-TIMEZONE`, or `defaultTimeZone` when it names none. A zone that
 * is not recognised has no knowable time, and a wrong time is worse than none.
 */
export function parseIcs(
  text: string,
  options: { defaultTimeZone?: string } = {},
): ParsedIcs {
  const lines = unfoldLines(text);
  const events: ParsedIcsEvent[] = [];
  let unreadable = 0;

  const fileZone = lines
    .map(splitProperty)
    .find((property) => property.name === 'X-WR-TIMEZONE')
    ?.value.trim();
  const zones = new Map<string, Intl.DateTimeFormat | null>();
  const readDate = (value: string, tzid: string | undefined): Date | null => {
    if (value.trim().endsWith('Z')) return parseIcsDate(value);
    const name = tzid || fileZone || options.defaultTimeZone || 'UTC';
    let zone = zones.get(name);
    if (zone === undefined) {
      zone = zoneFormatterFor(name);
      zones.set(name, zone);
    }
    return zone && parseIcsDate(value, zone);
  };

  let inEvent = false;
  /** Depth inside a component nested in the event, such as a reminder. */
  let nested = 0;
  let current: {
    uid?: string;
    start?: Date | null;
    end?: Date | null;
    summary?: string;
    description?: string;
    location?: string;
    status?: string;
    rrule?: string;
    exdates?: Date[];
  } = {};

  for (const line of lines) {
    const trimmed = line.trim();
    if (trimmed === 'BEGIN:VEVENT') {
      inEvent = true;
      nested = 0;
      current = {};
      continue;
    }
    if (trimmed === 'END:VEVENT') {
      inEvent = false;
      // `end` is null when the file gives one that cannot be read.
      if (current.start && current.end !== null) {
        events.push({
          ...(current.uid ? { uid: current.uid } : {}),
          start: current.start,
          ...(current.end ? { end: current.end } : {}),
          summary: current.summary ?? '(untitled)',
          ...(current.description ? { description: current.description } : {}),
          ...(current.location ? { location: current.location } : {}),
          ...(current.status ? { status: current.status } : {}),
          ...(current.rrule ? { rrule: current.rrule } : {}),
          ...(current.exdates && current.exdates.length > 0
            ? { exdates: current.exdates }
            : {}),
        });
      } else {
        unreadable += 1;
      }
      continue;
    }
    if (!inEvent) continue;

    const { name, value, tzid } = splitProperty(line);
    // A reminder has its own DESCRIPTION, which is not the event's.
    if (name === 'BEGIN') nested += 1;
    else if (name === 'END') nested -= 1;
    if (nested > 0) continue;
    switch (name) {
      case 'UID':
        current.uid = unescapeIcsText(value);
        break;
      case 'DTSTART':
        current.start = readDate(value, tzid);
        break;
      case 'DTEND':
        current.end = readDate(value, tzid);
        break;
      case 'SUMMARY':
        current.summary = unescapeIcsText(value);
        break;
      case 'DESCRIPTION':
        current.description = unescapeIcsText(value);
        break;
      case 'LOCATION':
        current.location = unescapeIcsText(value);
        break;
      case 'STATUS':
        current.status = value.trim().toUpperCase();
        break;
      case 'RRULE':
        current.rrule = value.trim();
        break;
      case 'EXDATE': {
        const dates = value
          .split(',')
          .map((part) => readDate(part, tzid))
          .filter((d): d is Date => d !== null);
        if (dates.length > 0) current.exdates = [...(current.exdates ?? []), ...dates];
        break;
      }
      default:
        break;
    }
  }

  return { events, unreadable };
}
