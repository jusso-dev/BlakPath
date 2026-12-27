import { randomUUID } from 'node:crypto';
import { eq } from 'drizzle-orm';
import { afterAll, beforeAll, beforeEach, describe, expect, it, vi } from 'vitest';
import type { TenantContext } from '@/lib/tenancy/context';
import * as queue from './helpers/fake-queue';

/**
 * Emailing the guests of a calendar event on real Postgres. Skipped unless
 * RUN_INTEGRATION=true.
 */
const integration =
  process.env.RUN_INTEGRATION === 'true' ? describe.sequential : describe.skip;

vi.mock('@/lib/queues', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  ...(await import('./helpers/fake-queue')).fakeQueue,
}));
const mailer = vi.hoisted(() => ({
  sendEmail: vi.fn(async (_email: { to: string; text: string }) => undefined),
}));
vi.mock('@/lib/email/mailer', () => mailer);

async function loadRuntime() {
  const client = await import('@/db/client');
  const schema = await import('@/db/schema');
  const tenancy = await import('@/lib/tenancy/context');
  const keys = await import('@/domains/organisation-keys');
  const calendar = await import('@/domains/calendar');
  const { PROCESSORS } = await import('@worker/processors');
  const { logger } = await import('@/lib/observability/logger');
  return { ...client, schema, tenancy, keys, calendar, PROCESSORS, logger };
}

integration('calendar invitations', () => {
  let runtime: Awaited<ReturnType<typeof loadRuntime>>;
  let context: TenantContext;
  let eventId: string;
  const organisationId = randomUUID();
  const guests = ['first.guest@example.test', 'second.guest@example.test'];

  const asStaff = <T>(work: () => Promise<T>) =>
    runtime.tenancy.runWithTenantContext(context, work);
  const invite = () => asStaff(() => runtime.calendar.inviteAttendees(eventId));

  /** Run every waiting job through the real email processor. */
  async function work() {
    for (const [id, job] of queue.jobs) {
      if (job.state !== 'waiting') continue;
      await queue.runJob(id, (next) =>
        runtime.PROCESSORS.email(next as never, runtime.logger),
      );
    }
  }
  const emails = () => mailer.sendEmail.mock.calls.map(([email]) => email);

  /** Ids of the sealed email copies this organisation has stored. */
  async function saved(): Promise<string[]> {
    const { correspondenceMessages } = runtime.schema;
    const rows = await runtime.db
      .select({ id: correspondenceMessages.id })
      .from(correspondenceMessages)
      .where(eq(correspondenceMessages.organisationId, organisationId));
    return rows.map((row) => row.id);
  }

  beforeAll(async () => {
    runtime = await loadRuntime();
    const { db, schema } = runtime;
    const userId = randomUUID();
    const membershipId = randomUUID();
    const suffix = organisationId.slice(0, 8);
    await db.insert(schema.users).values({
      id: userId,
      name: 'Calendar Officer',
      email: `calendar-${suffix}@example.test`,
      emailVerified: true,
    });
    await db.insert(schema.organisations).values({
      id: organisationId,
      legalName: 'Calendar Invitation Organisation',
      slug: `calendar-${suffix}`,
      status: 'active',
    });
    await runtime.keys.ensureOrganisationKey(organisationId);
    await db
      .insert(schema.memberships)
      .values({ id: membershipId, organisationId, userId, status: 'active' });
    context = {
      organisationId,
      userId,
      membershipId,
      permissions: new Set(['calendar:create', 'calendar:update-any']),
      roles: ['integration-tester'],
      sessionId: randomUUID(),
      correlationId: randomUUID(),
      requestId: randomUUID(),
    } as TenantContext;
  });

  afterAll(async () => {
    await runtime?.sqlClient.end({ timeout: 5 });
  });

  beforeEach(async () => {
    queue.jobs.clear();
    mailer.sendEmail.mockReset();
    mailer.sendEmail.mockResolvedValue(undefined);
    const { db, schema } = runtime;
    eventId = randomUUID();
    await db.insert(schema.calendarEvents).values({
      id: eventId,
      organisationId,
      title: 'Community meeting',
      startAt: new Date('2027-02-01T23:00:00.000Z'),
      timezone: 'Australia/Sydney',
    });
    await db
      .insert(schema.calendarEventAttendees)
      .values(guests.map((email) => ({ organisationId, eventId, email })));
  });

  it('emails guests the new time when the event moves', async () => {
    expect(await invite()).toEqual({ invited: 2, notQueued: 0 });
    await work();
    expect(emails().map((email) => email.to)).toEqual(expect.arrayContaining(guests));
    expect(emails()[0]?.text).toContain('10:00 am');

    await asStaff(() =>
      runtime.calendar.updateCalendarEvent(eventId, {
        startAt: new Date('2027-02-02T03:30:00.000Z'),
      }),
    );
    mailer.sendEmail.mockClear();
    expect(await invite()).toEqual({ invited: 2, notQueued: 0 });
    await work();
    expect(emails().map((email) => email.to)).toEqual(expect.arrayContaining(guests));
    expect(emails()[0]?.text).toContain('2:30 pm');
  });

  it('emails guests again after the first attempt failed', async () => {
    mailer.sendEmail.mockRejectedValue(new Error('email provider down'));
    await invite();
    await work();
    mailer.sendEmail.mockReset();
    mailer.sendEmail.mockResolvedValue(undefined);
    await invite();
    await work();
    expect(emails()).toHaveLength(2);
  });

  it('says so when the queue is down, and keeps no unsent copy', async () => {
    const before = await saved();
    queue.addJob.mockRejectedValueOnce(new Error('queue down'));
    expect(await invite()).toEqual({ invited: 0, notQueued: 2 });
    expect(await saved()).toEqual(before);

    expect(await invite()).toEqual({ invited: 2, notQueued: 0 });
  });

  it('deletes the saved copy once the email is sent, not before', async () => {
    const before = await saved();
    mailer.sendEmail.mockRejectedValueOnce(new Error('email provider down'));
    await invite();
    expect(await saved()).toHaveLength(before.length + 2);
    await work();
    // One was sent. The other failed, and its retry still needs the copy.
    expect(emails()).toHaveLength(2);
    expect(await saved()).toHaveLength(before.length + 1);
  });

  it('keeps the copy of a case letter sent the same way', async () => {
    const { applications, correspondenceItems } = runtime.schema;
    const { queueTenantEmail } = await import('@/lib/email/queue');
    const applicationId = randomUUID();
    await runtime.db.insert(applications).values({
      id: applicationId,
      organisationId,
      reference: `APP-COPY-${applicationId.slice(0, 8)}`,
      applicantName: 'Name supplied for letter testing',
    });
    // Letters queued before they had their own job carry a plain message id.
    const messageId = await queueTenantEmail({
      organisationId,
      correlationId: randomUUID(),
      to: 'applicant@example.test',
      subject: 'A letter',
      text: 'Read your letter.',
    });
    await runtime.db.insert(correspondenceItems).values({
      organisationId,
      applicationId,
      kind: 'general',
      channel: 'email',
      subjectTemplate: 'sealed',
      bodyTemplate: 'sealed',
      messageId,
    });
    await work();
    expect(emails()).toHaveLength(1);
    expect(await saved()).toContain(messageId);
  });
});
