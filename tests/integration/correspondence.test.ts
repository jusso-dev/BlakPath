import { randomUUID } from 'node:crypto';
import { eq } from 'drizzle-orm';
import { afterAll, beforeAll, beforeEach, describe, expect, it, vi } from 'vitest';
import * as queue from './helpers/fake-queue';

/**
 * Database proof for human-sent correspondence (#99). Skipped unless
 * RUN_INTEGRATION=true and a migrated Postgres is available at DATABASE_URL.
 *
 * Delivery is sealed into `correspondence_messages` exactly as in production;
 * only the BullMQ enqueue is replaced so the test does not hold a Redis queue.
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
  const [client, schema, tenancy, applications, evidence, correspondence, fields] =
    await Promise.all([
      import('@/db/client'),
      import('@/db/schema'),
      import('@/lib/tenancy/context'),
      import('@/domains/applications'),
      import('@/domains/evidence'),
      import('@/domains/correspondence'),
      import('@/lib/encryption/tenant-fields'),
    ]);
  const delivery = await import('@/domains/correspondence/delivery');
  const worker = await import('@worker/processors');
  const { logger } = await import('@/lib/observability/logger');
  return {
    ...client,
    schema,
    tenancy,
    applications,
    evidence,
    correspondence,
    fields,
    delivery,
    worker,
    logger,
  };
}

type Runtime = Awaited<ReturnType<typeof loadRuntime>>;
type TenantContext = Parameters<Runtime['tenancy']['runWithTenantContext']>[0];

const ENVELOPE = /^\{"v":2/;

integration('correspondence', () => {
  let runtime: Runtime;
  let staff: TenantContext;
  let applicant: TenantContext;
  let organisationId: string;
  let applicationId: string;

  beforeAll(async () => {
    runtime = await loadRuntime();
    organisationId = randomUUID();
    const userId = randomUUID();
    const membershipId = randomUUID();
    const suffix = randomUUID().slice(0, 8);

    await runtime.db.insert(runtime.schema.users).values({
      id: userId,
      name: 'Correspondence Officer',
      email: `correspondence-${suffix}@example.test`,
      emailVerified: true,
    });
    await runtime.db.insert(runtime.schema.organisations).values({
      id: organisationId,
      legalName: 'Correspondence Test Organisation',
      slug: `correspondence-${suffix}`,
      status: 'active',
    });
    const { ensureOrganisationKey } = await import('@/domains/organisation-keys');
    await ensureOrganisationKey(organisationId);
    await runtime.db.insert(runtime.schema.memberships).values({
      id: membershipId,
      organisationId,
      userId,
      status: 'active',
    });

    const base = {
      organisationId,
      userId,
      membershipId,
      roles: ['integration-tester'],
      sessionId: randomUUID(),
      correlationId: randomUUID(),
      requestId: randomUUID(),
    };
    staff = {
      ...base,
      permissions: new Set([
        'application:create',
        'application:read-any',
        'evidence:request',
        'correspondence:send',
        'correspondence:manage-templates',
      ]),
    };
    applicant = { ...base, permissions: new Set(['application:read-own']) };

    const application = await runtime.tenancy.runWithTenantContext(staff, () =>
      runtime.applications.createApplication({ applicantName: 'Jane Letterhead' }),
    );
    applicationId = application.id;
  });

  afterAll(async () => {
    await runtime?.sqlClient.end({ timeout: 5 });
  });

  const asStaff = <T>(fn: () => Promise<T>) =>
    runtime.tenancy.runWithTenantContext(staff, fn);

  it('seals template text and opens it for staff', async () => {
    const created = await asStaff(() => runtime.correspondence.seedStarterTemplates());
    expect(created.length).toBeGreaterThan(0);
    const again = await asStaff(() => runtime.correspondence.seedStarterTemplates());
    expect(again).toHaveLength(0);

    const raw = await runtime.db
      .select()
      .from(runtime.schema.correspondenceTemplates)
      .where(eq(runtime.schema.correspondenceTemplates.organisationId, organisationId));
    expect(raw.length).toBe(created.length);
    for (const row of raw) {
      expect(row.subjectTemplate).toMatch(ENVELOPE);
      expect(row.bodyTemplate).toMatch(ENVELOPE);
    }

    const listed = await asStaff(() => runtime.correspondence.listTemplates());
    const general = listed.find((row) => row.kind === 'general');
    expect(general?.bodyTemplate).toContain('{{');

    const updated = await asStaff(() =>
      runtime.correspondence.updateTemplate(general?.id ?? '', {
        subjectTemplate: 'About {{application.reference}}',
        active: true,
      }),
    );
    expect(updated.subjectTemplate).toBe('About {{application.reference}}');

    await expect(
      asStaff(() =>
        runtime.correspondence.createTemplate({
          name: 'Bad field',
          kind: 'general',
          subjectTemplate: 'Hello {{applicant.dob}}',
          bodyTemplate: 'Body',
        }),
      ),
    ).rejects.toMatchObject({ name: 'CorrespondenceError', code: 'unknown_merge_field' });
  });

  it("does not let an old page replace a colleague's template wording", async () => {
    const { createTemplate, listTemplates, templateRevision, updateTemplate } =
      runtime.correspondence;
    const { id } = await asStaff(() =>
      createTemplate({
        name: 'Shared wording',
        kind: 'general',
        subjectTemplate: 'Hello',
        bodyTemplate: 'First wording',
      }),
    );
    const load = async () => {
      const row = (await asStaff(listTemplates)).find((item) => item.id === id);
      if (!row) throw new Error('template missing');
      return row;
    };
    const save = (bodyTemplate: string, seenRevision: string) =>
      asStaff(() => updateTemplate(id, { bodyTemplate, seenRevision }));
    const conflict = { code: 'CONCURRENCY_CONFLICT', status: 409 };

    const seenRevision = templateRevision(await load());
    const first = await save('Agreed wording', seenRevision);
    await expect(save('Old page', seenRevision)).rejects.toMatchObject(conflict);
    const kept = await load();
    expect(kept.bodyTemplate).toBe('Agreed wording');

    // The revision a save returns is the one the page would load.
    expect(templateRevision(first)).toBe(templateRevision(kept));

    // Two saves that both checked before either wrote: one wins.
    const host = globalThis as { __blakpathClaimBarrier?: () => Promise<void> };
    let waiting = 0;
    let open: () => void = () => {};
    const both = new Promise<void>((resolve) => {
      open = resolve;
    });
    host.__blakpathClaimBarrier = async () => {
      waiting += 1;
      if (waiting === 2) open();
      await both;
    };
    try {
      const results = await Promise.allSettled([
        save('One', templateRevision(kept)),
        save('Two', templateRevision(kept)),
      ]);
      expect(results.filter((result) => result.status === 'fulfilled')).toHaveLength(1);
      expect(results.find((result) => result.status === 'rejected')).toMatchObject({
        reason: conflict,
      });
    } finally {
      delete host.__blakpathClaimBarrier;
    }
  });

  it('drafts, sends once, and keeps only ciphertext and a hashed link', async () => {
    const { item, preview } = await asStaff(() =>
      runtime.correspondence.draftCorrespondence(applicationId, {
        kind: 'general',
        channel: 'email',
        subjectTemplate: 'Letter for {{applicant.name}}',
        bodyTemplate: 'Dear {{applicant.name}}, read it at {{portal.url}}.',
        recipientEmail: 'jane.letterhead@example.test',
      }),
    );
    expect(item.status).toBe('draft');
    expect(preview.subject).toBe('Letter for Jane Letterhead');
    expect(preview.email?.text).not.toContain('Jane Letterhead');

    const sent = await asStaff(() => runtime.correspondence.sendCorrespondence(item.id));
    expect(sent.status).toBe('sent');
    expect(sent.messageId).toBeTruthy();
    expect(sent.renderedBody).toContain('Dear Jane Letterhead');
    expect(sent.renderedBody).not.toMatch(/\/c\//);

    const [raw] = await runtime.db
      .select()
      .from(runtime.schema.correspondenceItems)
      .where(eq(runtime.schema.correspondenceItems.id, item.id));
    for (const value of [
      raw?.subjectTemplate,
      raw?.bodyTemplate,
      raw?.renderedSubject,
      raw?.renderedBody,
      raw?.recipientName,
      raw?.recipientEmail,
    ]) {
      expect(value).toMatch(ENVELOPE);
    }
    expect(raw?.portalTokenHash).toMatch(/^[0-9a-f]{64}$/);
    expect(raw?.messageId).toBe(sent.messageId);

    await expect(
      asStaff(() => runtime.correspondence.sendCorrespondence(item.id)),
    ).rejects.toMatchObject({ code: 'not_draft' });

    const letters = await asStaff(() =>
      runtime.correspondence.listCorrespondence(applicationId),
    );
    const listed = letters.find((letter) => letter.id === item.id);
    expect(listed?.recipientEmail).toBe('jane.letterhead@example.test');
    expect(listed?.emailText).toContain('[secure link]');
    expect(listed?.emailText).not.toContain('Jane Letterhead');

    // The applicant link opens the stored letter; the live link is only in the
    // sealed delivery copy.
    const message = await runtime.fields.openCorrespondence(
      organisationId,
      sent.messageId ?? '',
    );
    const token = message?.text.match(/\/c\/([A-Za-z0-9_-]+)/)?.[1] ?? '';
    expect(token.length).toBeGreaterThan(20);
    const view = await runtime.correspondence.getPublicCorrespondence(token);
    expect(view).toMatchObject({
      organisationName: 'Correspondence Test Organisation',
      subject: 'Letter for Jane Letterhead',
      kind: 'general',
      certificateAvailable: false,
    });
    expect(view?.body).toContain('the secure link sent with this letter');
    expect(
      await runtime.correspondence.getPublicCorrespondence('x'.repeat(36)),
    ).toBeNull();
    expect(
      await runtime.correspondence.getPublicCertificateDownloadUrl(token),
    ).toBeNull();
  });

  describe('emailing a letter', () => {
    const MINUTE = 60_000;
    const sweep = (minutesFromNow = 10) =>
      runtime.delivery.sweepWaitingLetters({
        organisationId,
        correlationId: randomUUID(),
        now: new Date(Date.now() + minutesFromNow * MINUTE),
      });

    async function sendLetter() {
      const { item } = await asStaff(() =>
        runtime.correspondence.draftCorrespondence(applicationId, {
          kind: 'general',
          channel: 'email',
          recipientEmail: 'jane.letterhead@example.test',
        }),
      );
      const sent = await asStaff(() =>
        runtime.correspondence.sendCorrespondence(item.id),
      );
      expect(sent.status).toBe('sent');
      return { ...sent, messageId: sent.messageId ?? '' };
    }

    /** One worker pass over a queued job, using the real email processor. */
    const work = (id: string) =>
      queue.runJob(id, (job) =>
        runtime.worker.PROCESSORS.email(job as never, runtime.logger),
      );

    async function awaiting(messageId: string) {
      const { correspondenceMessages } = runtime.schema;
      const [row] = await runtime.db
        .select({ awaitingDelivery: correspondenceMessages.awaitingDelivery })
        .from(correspondenceMessages)
        .where(eq(correspondenceMessages.id, messageId));
      return row?.awaitingDelivery;
    }

    const pause = (at: Date | null) =>
      runtime.db
        .update(runtime.schema.applications)
        .set({ communicationsPausedAt: at })
        .where(eq(runtime.schema.applications.id, applicationId));

    beforeEach(async () => {
      queue.jobs.clear();
      queue.addJob.mockClear();
      mailer.sendEmail.mockReset();
      mailer.sendEmail.mockResolvedValue(undefined);
      // Letters from earlier cases must not be swept into this one.
      await runtime.db
        .update(runtime.schema.correspondenceMessages)
        .set({ awaitingDelivery: false })
        .where(eq(runtime.schema.correspondenceMessages.organisationId, organisationId));
    });

    it('emails a letter once, however often its job runs', async () => {
      const { messageId } = await sendLetter();
      expect(await awaiting(messageId)).toBe(true);
      await work(messageId);
      expect(mailer.sendEmail).toHaveBeenCalledWith(
        expect.objectContaining({ to: 'jane.letterhead@example.test' }),
      );
      expect(await awaiting(messageId)).toBe(false);
      expect(await sweep()).toEqual({ queued: 0 });

      // A sweep that read the row just before delivery can still queue it.
      const data = { organisationId, correlationId: randomUUID() };
      queue.jobs.set(messageId, {
        name: 'letter',
        data: { ...data, letterMessageId: messageId },
        state: 'waiting',
      });
      await work(messageId);
      expect(mailer.sendEmail).toHaveBeenCalledTimes(1);
    });

    it('keeps a letter the queue refused, and emails it later', async () => {
      queue.addJob.mockRejectedValueOnce(new Error('queue down'));
      const { messageId } = await sendLetter();
      expect(queue.jobs.size).toBe(0);

      // Too recent: it may still be on its way.
      expect(await sweep(0)).toEqual({ queued: 0 });
      expect(await sweep()).toEqual({ queued: 1 });
      // Its job is still waiting, so it is not queued twice.
      expect(await sweep()).toEqual({ queued: 0 });
      await work(messageId);
      expect(mailer.sendEmail).toHaveBeenCalledTimes(1);
    });

    it('tries a failed letter again after an hour', async () => {
      mailer.sendEmail.mockRejectedValueOnce(new Error('email provider down'));
      const { messageId } = await sendLetter();
      await work(messageId);
      expect(queue.jobs.get(messageId)?.state).toBe('failed');
      expect(await awaiting(messageId)).toBe(true);

      expect(await sweep(30)).toEqual({ queued: 0 });
      expect(await sweep(61)).toEqual({ queued: 1 });
      await work(messageId);
      expect(mailer.sendEmail).toHaveBeenCalledTimes(2);
      expect(await awaiting(messageId)).toBe(false);
    });

    it('queues a letter again when an older worker dropped its job', async () => {
      const { messageId } = await sendLetter();
      const job = queue.jobs.get(messageId);
      expect(job?.data).not.toHaveProperty('messageId');
      if (job) Object.assign(job, { state: 'completed', finishedOn: Date.now() });
      expect(await sweep()).toEqual({ queued: 1 });
      await work(messageId);
      expect(mailer.sendEmail).toHaveBeenCalledTimes(1);
    });

    it('holds a queued letter while the case is paused', async () => {
      const { messageId } = await sendLetter();
      await pause(new Date());
      try {
        await work(messageId);
        expect(await sweep()).toEqual({ queued: 0 });
        expect(mailer.sendEmail).not.toHaveBeenCalled();
      } finally {
        await pause(null);
      }
      expect(await sweep()).toEqual({ queued: 1 });
      await work(messageId);
      expect(mailer.sendEmail).toHaveBeenCalledTimes(1);
    });

    it('never emails a letter whose link has expired', async () => {
      const { id, messageId } = await sendLetter();
      await runtime.db
        .update(runtime.schema.correspondenceItems)
        .set({ portalExpiresAt: new Date(Date.now() - 1000) })
        .where(eq(runtime.schema.correspondenceItems.id, id));
      await work(messageId);
      expect(await sweep()).toEqual({ queued: 0 });
      expect(mailer.sendEmail).not.toHaveBeenCalled();
    });
  });

  it('refuses sends that are missing their facts', async () => {
    await expect(
      asStaff(() =>
        runtime.correspondence.draftCorrespondence(applicationId, {
          kind: 'evidence_request',
          channel: 'email',
        }),
      ),
    ).rejects.toMatchObject({ code: 'related_record_required' });

    const request = await asStaff(() =>
      runtime.evidence.requestFurtherEvidence(applicationId, {
        description: 'Birth certificate copy',
      }),
    );
    await expect(
      asStaff(() =>
        runtime.correspondence.sendEvidenceRequestNotice(applicationId, request.id, {
          channel: 'email',
          recipientEmail: 'jane.letterhead@example.test',
        }),
      ),
    ).rejects.toMatchObject({ code: 'evidence_due_date_required' });

    const { item } = await asStaff(() =>
      runtime.correspondence.draftCorrespondence(applicationId, {
        kind: 'general',
        channel: 'email',
      }),
    );
    await expect(
      asStaff(() => runtime.correspondence.sendCorrespondence(item.id)),
    ).rejects.toMatchObject({ code: 'recipient_email_required' });
  });

  it('keeps drafts and letters away from applicant-only access', async () => {
    await expect(
      runtime.tenancy.runWithTenantContext(applicant, () =>
        runtime.correspondence.listCorrespondence(applicationId),
      ),
    ).rejects.toMatchObject({ name: 'AuthorizationError' });
    await expect(
      runtime.tenancy.runWithTenantContext(applicant, () =>
        runtime.correspondence.draftCorrespondence(applicationId, {
          kind: 'general',
          channel: 'letter',
        }),
      ),
    ).rejects.toMatchObject({ name: 'AuthorizationError' });
  });
});
