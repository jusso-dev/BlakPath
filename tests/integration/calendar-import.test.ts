import { randomUUID } from 'node:crypto';
import { asc, eq } from 'drizzle-orm';
import { afterAll, beforeAll, describe, expect, it } from 'vitest';
import type { TenantContext } from '@/lib/tenancy/context';

/** Importing an Outlook file on real Postgres. Skipped unless RUN_INTEGRATION=true. */
const integration = process.env.RUN_INTEGRATION === 'true' ? describe : describe.skip;

const OUTLOOK = `BEGIN:VCALENDAR
PRODID:-//Microsoft Corporation//Outlook 16.0 MIMEDIR//EN
VERSION:2.0
METHOD:PUBLISH
BEGIN:VTIMEZONE
TZID:AUS Eastern Standard Time
BEGIN:STANDARD
DTSTART:16010401T030000
RRULE:FREQ=YEARLY;BYDAY=1SU;BYMONTH=4
TZOFFSETFROM:+1100
TZOFFSETTO:+1000
END:STANDARD
BEGIN:DAYLIGHT
DTSTART:16011007T020000
RRULE:FREQ=YEARLY;BYDAY=1SU;BYMONTH=10
TZOFFSETFROM:+1000
TZOFFSETTO:+1100
END:DAYLIGHT
END:VTIMEZONE
BEGIN:VEVENT
DESCRIPTION:Papers are in the pack.\\n
DTEND;TZID="AUS Eastern Standard Time":20270201T113000
DTSTART;TZID="AUS Eastern Standard Time":20270201T100000
LOCATION:Boardroom
RRULE:FREQ=MONTHLY;COUNT=6;BYDAY=1MO
SUMMARY;LANGUAGE=en-au:Summer sitting
UID:040000008200E00074C5B7101A82E008
BEGIN:VALARM
TRIGGER:-PT15M
ACTION:DISPLAY
DESCRIPTION:Reminder
END:VALARM
END:VEVENT
BEGIN:VEVENT
DTSTART;TZID="AUS Eastern Standard Time":20270705T100000
DTEND;TZID="AUS Eastern Standard Time":20270705T113000
SUMMARY:Winter sitting
END:VEVENT
BEGIN:VEVENT
DTSTART;TZID="AUS Eastern Standard Time":20270802T100000
STATUS:CANCELLED
SUMMARY:Cancelled sitting
END:VEVENT
BEGIN:VEVENT
DTSTART;TZID="Customized Time Zone":20270906T100000
SUMMARY:Unknown zone sitting
END:VEVENT
END:VCALENDAR
`.replaceAll('\n', '\r\n');

integration('calendar import', () => {
  const organisationId = randomUUID();
  const userId = randomUUID();
  let close: (() => Promise<void>) | undefined;

  const context = {
    organisationId,
    userId,
    membershipId: randomUUID(),
    permissions: new Set(['meeting:create']),
    roles: ['integration-tester'],
    sessionId: randomUUID(),
    correlationId: randomUUID(),
    requestId: randomUUID(),
  } as TenantContext;

  beforeAll(async () => {
    const { db, sqlClient } = await import('@/db/client');
    const { organisations, users } = await import('@/db/schema');
    close = () => sqlClient.end({ timeout: 5 });
    await db.insert(users).values({
      id: userId,
      name: 'Meeting Organiser',
      email: `calendar-import-${userId.slice(0, 8)}@example.test`,
      emailVerified: true,
    });
    await db.insert(organisations).values({
      id: organisationId,
      legalName: 'Calendar Import Organisation',
      slug: `calendar-import-${organisationId.slice(0, 8)}`,
      status: 'active',
    });
  });
  afterAll(async () => close?.());

  it('stores the times the file means, and reports what it left out', async () => {
    const { db } = await import('@/db/client');
    const { meetings } = await import('@/db/schema');
    const { runWithTenantContext } = await import('@/lib/tenancy/context');
    const { importMeetingsFromIcs } = await import('@/domains/meetings');
    const result = await runWithTenantContext(context, () =>
      importMeetingsFromIcs(OUTLOOK),
    );
    const stored = await db
      .select({
        title: meetings.title,
        start: meetings.scheduledStart,
        end: meetings.scheduledEnd,
        location: meetings.location,
        notes: meetings.notes,
      })
      .from(meetings)
      .where(eq(meetings.organisationId, organisationId))
      .orderBy(asc(meetings.scheduledStart));
    // 10 am in Sydney: UTC+11 in February, UTC+10 in July.
    expect(stored).toEqual([
      {
        title: 'Summer sitting',
        start: new Date('2027-01-31T23:00:00.000Z'),
        end: new Date('2027-02-01T00:30:00.000Z'),
        location: 'Boardroom',
        notes: 'Papers are in the pack.\n',
      },
      {
        title: 'Winter sitting',
        start: new Date('2027-07-05T00:00:00.000Z'),
        end: new Date('2027-07-05T01:30:00.000Z'),
        location: null,
        notes: null,
      },
    ]);
    expect(result).toEqual({ created: 2, cancelled: 1, unreadable: 1, repeating: 1 });
  }, 30_000);

  it('saves nothing when one meeting cannot be saved', async () => {
    const { db } = await import('@/db/client');
    const { auditEvents, meetings } = await import('@/db/schema');
    const { runWithTenantContext } = await import('@/lib/tenancy/context');
    const { importMeetingsFromIcs } = await import('@/domains/meetings');
    const count = async () => [
      await db.$count(meetings, eq(meetings.organisationId, organisationId)),
      await db.$count(auditEvents, eq(auditEvents.organisationId, organisationId)),
    ];
    const before = await count();
    // Postgres refuses a null character in text, so the second insert fails.
    const event = (title: string) =>
      `BEGIN:VEVENT\nDTSTART:20270201T100000Z\nSUMMARY:${title}\nEND:VEVENT\n`;
    const file = `BEGIN:VCALENDAR\n${event('First')}${event('Bad \u0000 title')}END:VCALENDAR`;
    await expect(
      runWithTenantContext(context, () => importMeetingsFromIcs(file)),
    ).rejects.toThrow();
    expect(await count()).toEqual(before);
  }, 30_000);
});
