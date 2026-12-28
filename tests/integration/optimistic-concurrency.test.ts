import { generateKeyPairSync, randomUUID } from 'node:crypto';
import { afterAll, describe, expect, it } from 'vitest';
import { ConcurrencyConflictError } from '@/lib/concurrency/error';

/**
 * Real row races. Skipped unless RUN_INTEGRATION=true and DATABASE_URL points
 * at a migrated database. A claim barrier holds both attempts after their
 * reads so exactly one conditional update can win.
 */
const integration = process.env.RUN_INTEGRATION === 'true' ? describe : describe.skip;

type ClaimHost = { __blakpathClaimBarrier?: () => Promise<void> };

function holdClaims(parties: number): () => void {
  let arrived = 0;
  let release: () => void = () => {};
  const gate = new Promise<void>((resolve) => {
    release = resolve;
  });
  (globalThis as ClaimHost).__blakpathClaimBarrier = async () => {
    arrived += 1;
    if (arrived >= parties) release();
    await Promise.race([
      gate,
      new Promise<void>((_, reject) => {
        setTimeout(() => reject(new Error('claim barrier timed out')), 10_000);
      }),
    ]);
  };
  return () => {
    delete (globalThis as ClaimHost).__blakpathClaimBarrier;
  };
}

function assertOneConflict(results: PromiseSettledResult<unknown>[]): void {
  const won = results.filter((result) => result.status === 'fulfilled');
  const lost = results.filter(
    (result): result is PromiseRejectedResult =>
      result.status === 'rejected' && result.reason instanceof ConcurrencyConflictError,
  );
  expect(won).toHaveLength(1);
  expect(lost).toHaveLength(1);
  expect(lost[0]?.reason).toMatchObject({ status: 409, code: 'CONCURRENCY_CONFLICT' });
}

integration('optimistic concurrency', () => {
  let closeDatabase: (() => Promise<unknown>) | undefined;
  const organisationIds: string[] = [];
  const userIds: string[] = [];

  afterAll(async () => {
    delete (globalThis as ClaimHost).__blakpathClaimBarrier;
    delete process.env.COA_SIGNING_LOCAL_KEY_PEM;
    if (!closeDatabase) return;
    const [{ db }, schema, drizzle, env] = await Promise.all([
      import('@/db/client'),
      import('@/db/schema'),
      import('drizzle-orm'),
      import('@/lib/env'),
    ]);
    env.__resetEnvCache();
    // audit_events is append-only; its rows stay behind by design.
    for (const organisationId of organisationIds) {
      await db
        .delete(schema.organisations)
        .where(drizzle.eq(schema.organisations.id, organisationId));
    }
    for (const userId of userIds) {
      await db.delete(schema.users).where(drizzle.eq(schema.users.id, userId));
    }
    await closeDatabase();
  });

  async function runtime() {
    const [
      { db, sqlClient },
      schema,
      tenancy,
      applications,
      certificates,
      decisions,
      forms,
      reviews,
      drizzle,
      env,
    ] = await Promise.all([
      import('@/db/client'),
      import('@/db/schema'),
      import('@/lib/tenancy/context'),
      import('@/domains/applications'),
      import('@/domains/certificates'),
      import('@/domains/decisions'),
      import('@/domains/forms'),
      import('@/domains/reviews'),
      import('drizzle-orm'),
      import('@/lib/env'),
    ]);
    closeDatabase = () => sqlClient.end({ timeout: 5 });
    return {
      db,
      schema,
      tenancy,
      applications,
      certificates,
      decisions,
      forms,
      reviews,
      drizzle,
      env,
    };
  }

  async function staffContext() {
    const rt = await runtime();
    const orgId = randomUUID();
    const actorId = randomUUID();
    const membershipId = randomUUID();
    const suffix = orgId.slice(0, 8);
    organisationIds.push(orgId);
    userIds.push(actorId);
    await rt.db.insert(rt.schema.users).values({
      id: actorId,
      name: 'Concurrency Test Staff',
      email: `concurrency-${suffix}@example.test`,
      emailVerified: true,
    });
    await rt.db.insert(rt.schema.organisations).values({
      id: orgId,
      legalName: 'Concurrency Test Organisation',
      slug: `concurrency-${suffix}`,
      status: 'active',
    });
    const { ensureOrganisationKey } = await import('@/domains/organisation-keys');
    await ensureOrganisationKey(orgId);
    await rt.db.insert(rt.schema.memberships).values({
      id: membershipId,
      organisationId: orgId,
      userId: actorId,
      status: 'active',
    });
    const ctx = {
      organisationId: orgId,
      userId: actorId,
      membershipId,
      permissions: new Set([
        'application:create',
        'application:read-any',
        'application:update-intake',
        'review:create',
        'review:finalise',
        'decision:propose',
        'decision:finalise',
        'certificate:sign',
      ]),
      roles: ['integration-tester'],
      sessionId: randomUUID(),
      correlationId: randomUUID(),
      requestId: randomUUID(),
    };
    return { rt, ctx };
  }

  it('lets one application transition win and writes one history row', async () => {
    const { rt, ctx } = await staffContext();
    const application = await rt.tenancy.runWithTenantContext(ctx, () =>
      rt.applications.createApplication({
        applicantName: 'Name supplied for concurrency testing',
        priority: 'normal',
      }),
    );
    const release = holdClaims(2);
    try {
      const results = await Promise.allSettled([
        rt.tenancy.runWithTenantContext(ctx, () =>
          rt.applications.transitionApplication(application.id, 'submit'),
        ),
        rt.tenancy.runWithTenantContext(ctx, () =>
          rt.applications.transitionApplication(application.id, 'submit'),
        ),
      ]);
      assertOneConflict(results);
    } finally {
      release();
    }

    const history = await rt.db
      .select({
        fromStatus: rt.schema.applicationStatusHistory.fromStatus,
        toStatus: rt.schema.applicationStatusHistory.toStatus,
        action: rt.schema.applicationStatusHistory.action,
      })
      .from(rt.schema.applicationStatusHistory)
      .where(
        rt.drizzle.eq(rt.schema.applicationStatusHistory.applicationId, application.id),
      );
    expect(history.filter((row) => row.action === 'submit')).toEqual([
      { fromStatus: 'draft', toStatus: 'submitted', action: 'submit' },
    ]);
    const [stored] = await rt.db
      .select({ status: rt.schema.applications.status })
      .from(rt.schema.applications)
      .where(rt.drizzle.eq(rt.schema.applications.id, application.id));
    expect(stored?.status).toBe('submitted');
  });

  it('lets one certificate sign win', async () => {
    const { rt, ctx } = await staffContext();
    const { privateKey } = generateKeyPairSync('rsa', { modulusLength: 2048 });
    process.env.COA_SIGNING_LOCAL_KEY_PEM = privateKey
      .export({ type: 'pkcs8', format: 'pem' })
      .toString();
    rt.env.__resetEnvCache();

    const applicationId = randomUUID();
    const decisionId = randomUUID();
    const certificateId = randomUUID();
    await rt.db.insert(rt.schema.applications).values({
      id: applicationId,
      organisationId: ctx.organisationId,
      reference: `APP-RACE-${applicationId.slice(0, 8)}`,
      applicantName: 'Name supplied for certificate concurrency',
      status: 'decided',
    });
    await rt.db.insert(rt.schema.decisions).values({
      id: decisionId,
      organisationId: ctx.organisationId,
      applicationId,
      proposedOutcome: 'confirmed',
      finalOutcome: 'confirmed',
      status: 'finalised',
    });
    await rt.db.insert(rt.schema.certificates).values({
      id: certificateId,
      organisationId: ctx.organisationId,
      applicationId,
      decisionId,
      reference: `CERT-RACE-${certificateId.slice(0, 8)}`,
      verificationCode: randomUUID().replace(/-/g, ''),
      status: 'draft',
      // Signing seals the PDF digest and holder binding; supply both so the
      // race is over the status claim, not fixture gaps.
      sha256: 'a'.repeat(64),
      holderBindingSalt: 'b'.repeat(32),
      holderNameHash: 'c'.repeat(64),
    });

    const release = holdClaims(2);
    try {
      const results = await Promise.allSettled([
        rt.tenancy.runWithTenantContext(ctx, () =>
          rt.certificates.signCertificate(certificateId),
        ),
        rt.tenancy.runWithTenantContext(ctx, () =>
          rt.certificates.signCertificate(certificateId),
        ),
      ]);
      assertOneConflict(results);
    } finally {
      release();
    }

    const [stored] = await rt.db
      .select({
        status: rt.schema.certificates.status,
        signature: rt.schema.certificates.signature,
      })
      .from(rt.schema.certificates)
      .where(rt.drizzle.eq(rt.schema.certificates.id, certificateId));
    expect(stored?.status).toBe('signed');
    expect(stored?.signature).toEqual(expect.any(String));
  });

  it('lets one public form submit win and stores one response', async () => {
    const { rt, ctx } = await staffContext();
    const fieldId = randomUUID();
    const { token, invitationId } = await rt.tenancy.runWithTenantContext(
      ctx,
      async () => {
        const form = await rt.forms.createForm({
          title: 'Concurrency public form',
          description: 'Collects information supplied by the recipient.',
        });
        await rt.forms.updateForm(form.id, {
          fields: [
            {
              id: fieldId,
              key: 'supplied_name',
              label: 'Name as supplied',
              type: 'text',
              required: true,
            },
          ],
        });
        await rt.forms.publishForm(form.id);
        const invitation = await rt.forms.createInvitation(form.id, {
          recipientName: 'Concurrency recipient',
        });
        return { token: invitation.token, invitationId: invitation.invitation.id };
      },
    );

    const answers = { supplied_name: 'Name supplied once' };
    const release = holdClaims(2);
    try {
      const results = await Promise.allSettled([
        rt.forms.submitPublicResponse(token, answers),
        rt.forms.submitPublicResponse(token, answers),
      ]);
      assertOneConflict(results);
    } finally {
      release();
    }

    const responses = await rt.db
      .select({ id: rt.schema.formResponses.id })
      .from(rt.schema.formResponses)
      .where(rt.drizzle.eq(rt.schema.formResponses.invitationId, invitationId));
    expect(responses).toHaveLength(1);
    const [invitation] = await rt.db
      .select({ status: rt.schema.formInvitations.status })
      .from(rt.schema.formInvitations)
      .where(rt.drizzle.eq(rt.schema.formInvitations.id, invitationId));
    expect(invitation?.status).toBe('completed');
  });

  it("does not let an old page replace a colleague's form", async () => {
    const { rt, ctx } = await staffContext();
    const { formRevision, getForm, updateForm } = rt.forms;
    const run = <T>(work: () => Promise<T>) => rt.tenancy.runWithTenantContext(ctx, work);
    const opened = await run(() => rt.forms.createForm({ title: 'Family history' }));
    const seenRevision = formRevision(opened);
    const question = {
      id: randomUUID(),
      key: 'family_line',
      label: 'Family line',
      type: 'text' as const,
      required: false,
    };

    // Publishing is not an edit, so it does not get in the way of one.
    await run(() => rt.forms.publishForm(opened.id));
    const first = await run(() =>
      updateForm(opened.id, { fields: [question], seenRevision }),
    );
    await expect(
      run(() => updateForm(opened.id, { title: 'Old page', fields: [], seenRevision })),
    ).rejects.toMatchObject({ code: 'CONCURRENCY_CONFLICT', status: 409 });
    const kept = await run(() => getForm(opened.id));
    expect(kept.title).toBe('Family history');
    expect(kept.fields).toEqual([question]);

    // The revision a save returns is the one the page would load.
    expect(formRevision(first)).toBe(formRevision(kept));
    const release = holdClaims(2);
    try {
      const rename = (title: string) =>
        run(() => updateForm(opened.id, { title, seenRevision: formRevision(kept) }));
      assertOneConflict(await Promise.allSettled([rename('One'), rename('Two')]));
    } finally {
      release();
    }
  });

  async function settingsAdmin() {
    const { rt, ctx } = await staffContext();
    const settings = await import('@/domains/organisation-settings');
    const admin = { ...ctx, permissions: new Set(['tenant:configure'] as const) };
    const run = <T>(work: () => Promise<T>) =>
      rt.tenancy.runWithTenantContext(admin, work);
    return {
      organisationId: ctx.organisationId,
      read: () => run(settings.getOrganisationSettings),
      save: (input: Record<string, unknown>) =>
        run(() => settings.updateOrganisationSetting(input)),
      consent: (body: string, check: Record<string, unknown> = {}) =>
        run(() =>
          settings.updateOrganisationSetting({
            field: 'consentWording',
            value: { title: 'Consent', body },
            ...check,
          }),
        ),
    };
  }

  it("does not let an old page replace a colleague's organisation settings", async () => {
    const { organisationId, read, save, consent } = await settingsAdmin();
    const conflict = { code: 'CONCURRENCY_CONFLICT', status: 409 };
    await consent('First wording', { expected: null });
    const first = (await read()).consentWording;

    const agreed = await consent('Agreed wording', { expected: first, organisationId });
    await expect(consent('Old page', { expected: first })).rejects.toMatchObject(
      conflict,
    );
    const kept = (await read()).consentWording;
    expect(kept).toEqual({ title: 'Consent', body: 'Agreed wording' });
    expect(agreed.consentWording).toEqual(kept);

    // Another section is not a change to this one.
    await save({ field: 'branding', value: { primaryColor: '#1B4D3E' }, expected: null });
    // Key order is not a difference, and two saves at once let one through.
    const expected = { body: 'Agreed wording', title: 'Consent' };
    assertOneConflict(
      await Promise.allSettled([
        consent('Three', { expected }),
        consent('Four', { expected }),
      ]),
    );
    // Saving what is already there is fine, and so is a caller that does not check.
    await consent((await read()).consentWording?.body ?? '', { expected: first });
    expect((await consent('Unchecked')).consentWording?.body).toBe('Unchecked');

    // The person has switched organisation in another tab since opening the page.
    await expect(
      consent('For another organisation', { organisationId: randomUUID() }),
    ).rejects.toMatchObject({ code: 'ORGANISATION_CHANGED', status: 409 });
    expect((await read()).consentWording?.body).toBe('Unchecked');
  });

  it('handles two first saves of organisation settings at once', async () => {
    const same = await settingsAdmin();
    const different = await settingsAdmin();
    // Both read that there is no row before either creates it.
    let release = holdClaims(2);
    try {
      assertOneConflict(
        await Promise.allSettled([
          same.consent('One', { expected: null }),
          same.consent('Two', { expected: null }),
        ]),
      );
    } finally {
      release();
    }
    release = holdClaims(2);
    try {
      await Promise.all([
        different.consent('Wording', { expected: null }),
        different.save({
          field: 'branding',
          value: { primaryColor: '#1B4D3E' },
          expected: null,
        }),
      ]);
    } finally {
      release();
    }
    expect(await different.read()).toMatchObject({
      consentWording: { body: 'Wording' },
      branding: { primaryColor: '#1B4D3E' },
    });
  });

  it('does not let an old page give back a permission a colleague removed', async () => {
    const { rt, ctx } = await staffContext();
    const roles = await import('@/domains/roles');
    const admin = { ...ctx, permissions: new Set(['membership:manage'] as const) };
    const run = <T>(work: () => Promise<T>) =>
      rt.tenancy.runWithTenantContext(admin, work);
    const { id } = await run(() =>
      roles.createCustomRole({
        slug: 'case-helper',
        name: 'Case helper',
        permissions: ['application:read-assigned', 'correspondence:send'],
      }),
    );
    const load = async () => {
      const role = (await run(roles.listOrganisationRoles)).find((row) => row.id === id);
      if (!role) throw new Error('role missing');
      return role;
    };
    const save = (input: Parameters<typeof roles.updateCustomRole>[1]) =>
      run(() => roles.updateCustomRole(id, input));

    const { revision: seenRevision, permissions } = await load();
    const narrowed = await save({
      permissions: ['application:read-assigned'],
      seenRevision,
    });
    await expect(
      save({ name: 'Renamed', permissions: [...permissions], seenRevision }),
    ).rejects.toMatchObject({ code: 'CONCURRENCY_CONFLICT', status: 409 });
    const kept = await load();
    expect(kept).toMatchObject({
      name: 'Case helper',
      permissions: ['application:read-assigned'],
    });
    // The revision a save returns is the one the page would load.
    expect(narrowed.revision).toBe(kept.revision);

    const release = holdClaims(2);
    try {
      const rename = (name: string) => save({ name, seenRevision: kept.revision });
      assertOneConflict(await Promise.allSettled([rename('One'), rename('Two')]));
    } finally {
      release();
    }
  });

  it('lets one review finalise and one decision finalise win', async () => {
    const { rt, ctx } = await staffContext();
    const application = await rt.tenancy.runWithTenantContext(ctx, () =>
      rt.applications.createApplication({
        applicantName: 'Name supplied for governance concurrency',
        priority: 'normal',
      }),
    );
    await rt.db
      .update(rt.schema.applications)
      .set({ status: 'in_committee' })
      .where(rt.drizzle.eq(rt.schema.applications.id, application.id));

    const review = await rt.tenancy.runWithTenantContext(ctx, () =>
      rt.reviews.createReview(application.id, {
        content: 'Observations recorded by a person for the committee.',
      }),
    );
    const decision = await rt.tenancy.runWithTenantContext(ctx, () =>
      rt.decisions.proposeDecision(application.id, {
        outcome: 'confirmed',
        rationale: 'Outcome the committee will record.',
      }),
    );

    const releaseReviews = holdClaims(2);
    try {
      const reviewResults = await Promise.allSettled([
        rt.tenancy.runWithTenantContext(ctx, () => rt.reviews.finaliseReview(review.id)),
        rt.tenancy.runWithTenantContext(ctx, () => rt.reviews.finaliseReview(review.id)),
      ]);
      assertOneConflict(reviewResults);
    } finally {
      releaseReviews();
    }

    const releaseDecisions = holdClaims(2);
    try {
      const decisionResults = await Promise.allSettled([
        rt.tenancy.runWithTenantContext(ctx, () =>
          rt.decisions.finaliseDecision(decision.id, {
            outcome: 'confirmed',
            note: 'Recorded by an authorised person.',
          }),
        ),
        rt.tenancy.runWithTenantContext(ctx, () =>
          rt.decisions.finaliseDecision(decision.id, {
            outcome: 'not_confirmed',
            note: 'Conflicting concurrent finalise.',
          }),
        ),
      ]);
      assertOneConflict(decisionResults);
    } finally {
      releaseDecisions();
    }

    const history = await rt.db
      .select({ action: rt.schema.applicationStatusHistory.action })
      .from(rt.schema.applicationStatusHistory)
      .where(
        rt.drizzle.eq(rt.schema.applicationStatusHistory.applicationId, application.id),
      );
    expect(history.filter((row) => row.action === 'record_decision')).toHaveLength(1);
  });

  it('does not let an old page put back a corrected name', async () => {
    const { rt, ctx } = await staffContext();
    const run = <T>(work: () => Promise<T>) => rt.tenancy.runWithTenantContext(ctx, work);
    const { id } = await run(() =>
      rt.applications.createApplication({ applicantName: 'Name typed in a hurry' }),
    );
    await run(() =>
      rt.applications.updateIntake(id, {
        applicantName: 'Name as the person gave it',
        expected: { applicantName: 'Name typed in a hurry' },
      }),
    );

    // A colleague's page still shows the first name.
    await expect(
      run(() =>
        rt.applications.updateIntake(id, {
          applicantName: 'Name typed in a hurry',
          priority: 'high',
          expected: { applicantName: 'Name typed in a hurry', priority: 'normal' },
        }),
      ),
    ).rejects.toMatchObject({ code: 'CONCURRENCY_CONFLICT', status: 409 });
    // Changing only the priority does not clash with the name.
    const saved = await run(() =>
      rt.applications.updateIntake(id, {
        priority: 'high',
        expected: { priority: 'normal' },
      }),
    );
    expect(saved).toMatchObject({
      applicantName: 'Name as the person gave it',
      priority: 'high',
    });
    await expect(
      run(() =>
        rt.applications.updateIntake(id, {
          priority: 'low',
          expected: { clientId: randomUUID() },
        }),
      ),
    ).rejects.toMatchObject({ code: 'CONCURRENCY_CONFLICT' });
  });

  it('lets one of two simultaneous name changes win', async () => {
    const { rt, ctx } = await staffContext();
    const run = <T>(work: () => Promise<T>) => rt.tenancy.runWithTenantContext(ctx, work);
    const { id } = await run(() =>
      rt.applications.createApplication({ applicantName: 'First name' }),
    );
    const release = holdClaims(2);
    try {
      const rename = (applicantName: string) =>
        run(() =>
          rt.applications.updateIntake(id, {
            applicantName,
            expected: { applicantName: 'First name' },
          }),
        );
      assertOneConflict(
        await Promise.allSettled([rename('Second name'), rename('Third name')]),
      );
    } finally {
      release();
    }
  });

  it('does not let an old page replace newer minutes or quorum', async () => {
    const { rt, ctx } = await staffContext();
    const meetings = await import('@/domains/meetings');
    const organiser = {
      ...ctx,
      permissions: new Set(['meeting:create', 'meeting:agenda-manage'] as const),
    };
    const run = <T>(work: () => Promise<T>) =>
      rt.tenancy.runWithTenantContext(organiser, work);
    const { id } = await run(() =>
      meetings.createMeeting({
        title: 'Sitting with two note takers',
        scheduledStart: new Date('2027-02-01T00:00:00.000Z'),
      }),
    );

    const first = await run(() =>
      meetings.recordMinutes(id, { minutes: 'Full minutes.', seenRecordedAt: null }),
    );
    const conflict = { code: 'CONCURRENCY_CONFLICT', status: 409 };
    await expect(
      run(() => meetings.recordMinutes(id, { minutes: 'Draft.', seenRecordedAt: null })),
    ).rejects.toMatchObject(conflict);
    expect((await run(() => meetings.getMeeting(id))).minutes).toBe('Full minutes.');
    // Having seen them, a person may replace them.
    const seenRecordedAt = first.minutesRecordedAt?.toISOString();
    const second = await run(() =>
      meetings.recordMinutes(id, { minutes: 'Combined minutes.', seenRecordedAt }),
    );
    expect(second.minutes).toBe('Combined minutes.');

    await run(() => meetings.attestQuorum(id, { present: true, seenRecordedAt: null }));
    await expect(
      run(() => meetings.attestQuorum(id, { present: false, seenRecordedAt: null })),
    ).rejects.toMatchObject(conflict);
    expect((await run(() => meetings.getMeeting(id))).quorumPresent).toBe(true);
  });
});
