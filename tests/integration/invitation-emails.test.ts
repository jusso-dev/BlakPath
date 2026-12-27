import { randomUUID } from 'node:crypto';
import { eq } from 'drizzle-orm';
import { afterAll, beforeAll, beforeEach, describe, expect, it, vi } from 'vitest';
import type { TenantContext } from '@/lib/tenancy/context';
import * as queue from './helpers/fake-queue';

/**
 * Staff and form invitations reach the person even when the queue or the email
 * provider was down as they were sent. Skipped unless RUN_INTEGRATION=true.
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

const MINUTE = 60_000;

async function loadRuntime() {
  const client = await import('@/db/client');
  const schema = await import('@/db/schema');
  const tenancy = await import('@/lib/tenancy/context');
  const keys = await import('@/domains/organisation-keys');
  const memberships = await import('@/domains/memberships');
  const forms = await import('@/domains/forms');
  const { sweepWaitingInvitations } = await import('@/lib/email/invitation-sweep');
  const { PROCESSORS } = await import('@worker/processors');
  const { logger } = await import('@/lib/observability/logger');
  return {
    ...client,
    schema,
    tenancy,
    keys,
    memberships,
    forms,
    sweepWaitingInvitations,
    PROCESSORS,
    logger,
  };
}

integration('invitation emails', () => {
  let runtime: Awaited<ReturnType<typeof loadRuntime>>;
  let context: TenantContext;
  let organisationId: string;
  let roleId: string;
  let formId: string;

  const asStaff = <T>(work: () => Promise<T>) =>
    runtime.tenancy.runWithTenantContext(context, work);

  beforeAll(async () => {
    runtime = await loadRuntime();
  });

  afterAll(async () => {
    await runtime?.sqlClient.end({ timeout: 5 });
  });

  beforeEach(async () => {
    const { db, schema } = runtime;
    queue.jobs.clear();
    queue.addJob.mockClear();
    mailer.sendEmail.mockReset();
    mailer.sendEmail.mockResolvedValue(undefined);

    organisationId = randomUUID();
    roleId = randomUUID();
    const userId = randomUUID();
    const membershipId = randomUUID();
    const suffix = organisationId.slice(0, 8);
    await db.insert(schema.users).values({
      id: userId,
      name: 'Invitation Sender',
      email: `invitation-sender-${suffix}@example.test`,
      emailVerified: true,
    });
    await db.insert(schema.organisations).values({
      id: organisationId,
      legalName: 'Invitation Email Organisation',
      slug: `invitation-email-${suffix}`,
      status: 'active',
    });
    await runtime.keys.ensureOrganisationKey(organisationId);
    await db
      .insert(schema.memberships)
      .values({ id: membershipId, organisationId, userId, status: 'active' });
    await db.insert(schema.roles).values({
      id: roleId,
      organisationId,
      slug: 'case-officer',
      name: 'Case Officer',
      isSystem: true,
    });
    context = {
      organisationId,
      userId,
      membershipId,
      permissions: new Set(['membership:manage', 'application:read-any']),
      roles: ['integration-tester'],
      sessionId: randomUUID(),
      correlationId: randomUUID(),
      requestId: randomUUID(),
    } as TenantContext;
    const form = await asStaff(() =>
      runtime.forms.createForm({ title: 'Supporting details' }),
    );
    formId = form.id;
  });

  const inviteStaff = async () => {
    const { invitation, path } = await asStaff(() =>
      runtime.memberships.createMembershipInvitation({
        email: 'invited.person@example.test',
        roleId,
      }),
    );
    return { id: invitation.id, path };
  };
  const inviteToForm = async () => {
    const { invitation, path } = await asStaff(() =>
      runtime.forms.createInvitation(formId, {
        recipientEmail: 'invited.person@example.test',
      }),
    );
    return { id: invitation.id, path };
  };

  const sweep = (minutesFromNow = 10) =>
    runtime.sweepWaitingInvitations({
      organisationId,
      correlationId: randomUUID(),
      now: new Date(Date.now() + minutesFromNow * MINUTE),
    });

  /** Run every waiting job through the real email processor. */
  async function work() {
    for (const [id, job] of queue.jobs) {
      if (job.state !== 'waiting') continue;
      await queue.runJob(id, (next) =>
        runtime.PROCESSORS.email(next as never, runtime.logger),
      );
    }
  }

  describe.each([
    { kind: 'staff', invite: inviteStaff },
    { kind: 'form', invite: inviteToForm },
  ])('$kind invitation', ({ invite }) => {
    it('is emailed once', async () => {
      const { path } = await invite();
      await work();
      expect(mailer.sendEmail).toHaveBeenCalledTimes(1);
      expect(mailer.sendEmail).toHaveBeenCalledWith(
        expect.objectContaining({
          to: 'invited.person@example.test',
          text: expect.stringContaining(path) as string,
        }),
      );
      expect(await sweep()).toEqual({ queued: 0 });
    });

    it('is emailed later when the queue was down', async () => {
      queue.addJob.mockRejectedValueOnce(new Error('queue down'));
      const { path } = await invite();
      expect(queue.jobs.size).toBe(0);

      expect(await sweep(0)).toEqual({ queued: 0 });
      expect(await sweep()).toEqual({ queued: 1 });
      // Its job is still waiting, so it is not queued twice.
      expect(await sweep()).toEqual({ queued: 0 });
      await work();
      expect(mailer.sendEmail).toHaveBeenCalledTimes(1);
      expect(mailer.sendEmail.mock.calls[0]?.[0].text).toContain(path);
    });

    it('is tried again an hour after every attempt failed', async () => {
      mailer.sendEmail.mockRejectedValueOnce(new Error('email provider down'));
      await invite();
      await work();
      expect(await sweep(30)).toEqual({ queued: 0 });
      expect(await sweep(61)).toEqual({ queued: 1 });
      await work();
      expect(mailer.sendEmail).toHaveBeenCalledTimes(2);
      expect(await sweep(200)).toEqual({ queued: 0 });
    });

    it('is not emailed after it expires', async () => {
      queue.addJob.mockRejectedValueOnce(new Error('queue down'));
      await invite();
      expect(await sweep(60 * 24 * 400)).toEqual({ queued: 0 });
    });
  });

  it('does not email a staff invitation that was cancelled', async () => {
    queue.addJob.mockRejectedValueOnce(new Error('queue down'));
    const { id } = await inviteStaff();
    await asStaff(() => runtime.memberships.revokeMembershipInvitation(id));
    expect(await sweep()).toEqual({ queued: 0 });
  });

  it('sends only the newest link after a resend', async () => {
    queue.addJob.mockRejectedValueOnce(new Error('queue down'));
    const { id } = await inviteStaff();
    queue.addJob.mockRejectedValueOnce(new Error('queue down'));
    const resent = await asStaff(() =>
      runtime.memberships.resendMembershipInvitation(id),
    );
    expect(await sweep()).toEqual({ queued: 1 });
    await work();
    expect(mailer.sendEmail).toHaveBeenCalledTimes(1);
    expect(mailer.sendEmail.mock.calls[0]?.[0].text).toContain(resent.path);
  });

  it('does not email a link to someone who already opened the form', async () => {
    queue.addJob.mockRejectedValueOnce(new Error('queue down'));
    const { id } = await inviteToForm();
    await runtime.db
      .update(runtime.schema.formInvitations)
      .set({ status: 'opened' })
      .where(eq(runtime.schema.formInvitations.id, id));
    expect(await sweep()).toEqual({ queued: 0 });
  });

  it('holds a form invitation while its case is paused', async () => {
    const { applications, forms } = runtime.schema;
    const applicationId = randomUUID();
    const pause = (at: Date | null) =>
      runtime.db
        .update(applications)
        .set({ communicationsPausedAt: at })
        .where(eq(applications.id, applicationId));
    await runtime.db.insert(applications).values({
      id: applicationId,
      organisationId,
      reference: `APP-INVITE-${applicationId.slice(0, 8)}`,
      applicantName: 'Name supplied for invitation testing',
    });
    await runtime.db.update(forms).set({ applicationId }).where(eq(forms.id, formId));
    queue.addJob.mockRejectedValueOnce(new Error('queue down'));
    await inviteToForm();

    await pause(new Date());
    expect(await sweep()).toEqual({ queued: 0 });
    await pause(null);
    expect(await sweep()).toEqual({ queued: 1 });
  });
});
