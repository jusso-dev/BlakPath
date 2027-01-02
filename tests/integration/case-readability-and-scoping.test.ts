import { randomUUID } from 'node:crypto';
import { afterAll, beforeAll, describe, expect, it } from 'vitest';
import { AuthorizationError } from '@/lib/permissions/errors';
import { errorResponse } from '@/lib/http/error-response';

/**
 * End-to-end Postgres checks for contextual case readability, mixed-role
 * scoping, and malformed-ID handling across applications, reviews,
 * family links, forms, and imports. Skipped unless RUN_INTEGRATION=true.
 */
const integration = process.env.RUN_INTEGRATION === 'true' ? describe : describe.skip;

async function loadRuntime() {
  const [
    client,
    schema,
    tenancy,
    applications,
    reviews,
    familyLinks,
    forms,
    imports,
    teams,
    orgKeys,
  ] = await Promise.all([
    import('@/db/client'),
    import('@/db/schema'),
    import('@/lib/tenancy/context'),
    import('@/domains/applications'),
    import('@/domains/reviews'),
    import('@/domains/family-links'),
    import('@/domains/forms'),
    import('@/domains/imports'),
    import('@/domains/teams'),
    import('@/domains/organisation-keys'),
  ]);
  return {
    ...client,
    schema,
    tenancy,
    applications,
    reviews,
    familyLinks,
    forms,
    imports,
    teams,
    orgKeys,
  };
}

type Runtime = Awaited<ReturnType<typeof loadRuntime>>;
type TenantContext = Parameters<Runtime['tenancy']['runWithTenantContext']>[0];

integration('case readability and role scoping', () => {
  let runtime: Runtime;
  let organisationId: string;
  let intake: TenantContext;
  let orgAdmin: TenantContext;
  let caseOfficer: TenantContext;
  let genealogyB: TenantContext;
  let mixedCommitteeApplicant: TenantContext;
  let otherApplicantUserId: string;
  let caseOfficerUserId: string;
  let genealogyBUserId: string;
  let orgAdminUserId: string;

  beforeAll(async () => {
    runtime = await loadRuntime();
    organisationId = randomUUID();
    const suffix = randomUUID().slice(0, 8);

    const intakeUserId = randomUUID();
    orgAdminUserId = randomUUID();
    caseOfficerUserId = randomUUID();
    genealogyBUserId = randomUUID();
    const mixedUserId = randomUUID();
    otherApplicantUserId = randomUUID();

    const intakeMembershipId = randomUUID();
    const orgAdminMembershipId = randomUUID();
    const caseOfficerMembershipId = randomUUID();
    const genealogyBMembershipId = randomUUID();
    const mixedMembershipId = randomUUID();
    const otherApplicantMembershipId = randomUUID();

    await runtime.db.insert(runtime.schema.users).values([
      {
        id: intakeUserId,
        name: 'Scoping Intake Officer',
        email: `scoping-intake-${suffix}@example.test`,
        emailVerified: true,
      },
      {
        id: orgAdminUserId,
        name: 'Scoping Org Admin',
        email: `scoping-admin-${suffix}@example.test`,
        emailVerified: true,
      },
      {
        id: caseOfficerUserId,
        name: 'Scoping Case Officer',
        email: `scoping-case-${suffix}@example.test`,
        emailVerified: true,
      },
      {
        id: genealogyBUserId,
        name: 'Scoping Genealogy Officer',
        email: `scoping-genealogy-${suffix}@example.test`,
        emailVerified: true,
      },
      {
        id: mixedUserId,
        name: 'Scoping Mixed Committee Applicant',
        email: `scoping-mixed-${suffix}@example.test`,
        emailVerified: true,
      },
      {
        id: otherApplicantUserId,
        name: 'Scoping Other Applicant',
        email: `scoping-other-${suffix}@example.test`,
        emailVerified: true,
      },
    ]);

    await runtime.db.insert(runtime.schema.organisations).values({
      id: organisationId,
      legalName: 'Scoping Test Council',
      slug: `scoping-test-${suffix}`,
      status: 'active',
    });
    await runtime.orgKeys.ensureOrganisationKey(organisationId);

    await runtime.db.insert(runtime.schema.memberships).values([
      {
        id: intakeMembershipId,
        organisationId,
        userId: intakeUserId,
        status: 'active',
      },
      {
        id: orgAdminMembershipId,
        organisationId,
        userId: orgAdminUserId,
        status: 'active',
      },
      {
        id: caseOfficerMembershipId,
        organisationId,
        userId: caseOfficerUserId,
        status: 'active',
      },
      {
        id: genealogyBMembershipId,
        organisationId,
        userId: genealogyBUserId,
        status: 'active',
      },
      {
        id: mixedMembershipId,
        organisationId,
        userId: mixedUserId,
        status: 'active',
      },
      {
        id: otherApplicantMembershipId,
        organisationId,
        userId: otherApplicantUserId,
        status: 'active',
      },
    ]);

    const base = {
      organisationId,
      correlationId: randomUUID(),
      requestId: randomUUID(),
    };

    intake = {
      ...base,
      userId: intakeUserId,
      membershipId: intakeMembershipId,
      sessionId: randomUUID(),
      roles: ['intake-officer'],
      permissions: new Set([
        'application:create',
        'application:read-any',
        'application:update-intake',
        'application:assign',
        'review:create',
        'review:finalise',
        'family-link:request',
        'family-link:approve',
        'team:create',
        'team:manage',
        'client:create',
        'client:assign-team',
        'client:read-any',
      ]),
    };

    orgAdmin = {
      ...base,
      userId: orgAdminUserId,
      membershipId: orgAdminMembershipId,
      sessionId: randomUUID(),
      roles: ['organisation-admin'],
      permissions: new Set([
        'membership:manage',
        'tenant:configure',
        'team:create',
        'team:manage',
        'client:create',
        'client:assign-team',
        'client:read-any',
      ]),
    };

    caseOfficer = {
      ...base,
      userId: caseOfficerUserId,
      membershipId: caseOfficerMembershipId,
      sessionId: randomUUID(),
      roles: ['case-officer'],
      permissions: new Set([
        'application:read-assigned',
        'application:update-intake',
        'review:create',
        'review:finalise',
      ]),
    };

    genealogyB = {
      ...base,
      userId: genealogyBUserId,
      membershipId: genealogyBMembershipId,
      sessionId: randomUUID(),
      roles: ['genealogy-officer'],
      permissions: new Set([
        'application:read-assigned',
        'family-link:request',
        'family-link:approve',
      ]),
    };

    mixedCommitteeApplicant = {
      ...base,
      userId: mixedUserId,
      membershipId: mixedMembershipId,
      sessionId: randomUUID(),
      roles: ['committee-member', 'applicant'],
      permissions: new Set([
        'application:create',
        'application:read-own',
        'application:read-any',
        'evidence:upload-own',
        'decision:vote',
      ]),
    };
  });

  afterAll(async () => {
    await runtime?.sqlClient.end({ timeout: 5 });
  });

  it('returns zero rows to an organisation admin added to a client team without application:read-*', async () => {
    const { tenancy, applications, teams } = runtime;
    const run = <T>(ctx: TenantContext, fn: () => Promise<T>) =>
      tenancy.runWithTenantContext(ctx, fn);

    const team = await run(orgAdmin, () =>
      teams.createTeam({
        slug: `admin-team-${randomUUID().slice(0, 8)}`,
        name: 'Admin Team',
      }),
    );
    await run(orgAdmin, () =>
      teams.addTeamMember({ teamId: team.id, userId: orgAdminUserId, role: 'member' }),
    );
    const client = await run(orgAdmin, () =>
      teams.createClient({ displayName: 'Team Client', assignedTeamId: team.id }),
    );
    const app = await run(intake, () =>
      applications.createApplication({
        applicantName: 'Confidential Applicant',
        clientId: client.id,
        priority: 'normal',
      }),
    );

    const list = await run(orgAdmin, () => applications.listApplications({ limit: 50 }));
    expect(list.items).toEqual([]);
    await expect(
      run(orgAdmin, () => applications.getApplication(app.id)),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
  });

  it('enforces case readability on mutations, pause/resume, reviews, forms, and family links', async () => {
    const { tenancy, applications, reviews, familyLinks, forms } = runtime;
    const run = <T>(ctx: TenantContext, fn: () => Promise<T>) =>
      tenancy.runWithTenantContext(ctx, fn);

    const app = await run(intake, () =>
      applications.createApplication({
        applicantName: 'Scoped Case Subject',
        priority: 'normal',
      }),
    );
    await run(intake, () => applications.transitionApplication(app.id, 'submit'));
    const review = await run(intake, () =>
      reviews.createReview(app.id, { content: 'Initial assessment' }),
    );
    const link = await run(intake, () =>
      familyLinks.requestFamilyLink(app.id, {
        relationship: 'grandmother',
        relativeName: 'Aunty Ruth',
        community: 'Example Country',
      }),
    );

    // Case-bound form with a real submitted response + a standalone form with an unlinked response.
    const caseForm = await run(intake, () =>
      forms.createForm({
        title: 'Case-only follow-up',
        applicationId: app.id,
      }),
    );
    await run(intake, () =>
      forms.updateForm(caseForm.id, {
        fields: [
          { id: randomUUID(), key: 'note', label: 'Note', type: 'text', required: true },
        ],
      }),
    );
    await run(intake, () => forms.publishForm(caseForm.id));
    const caseInvite = await run(intake, () => forms.createInvitation(caseForm.id, {}));
    await forms.submitPublicResponse(caseInvite.token, { note: 'Private case detail' });
    const pendingCaseInvite = await run(intake, () =>
      forms.createInvitation(caseForm.id, {}),
    );

    const standaloneForm = await run(intake, () =>
      forms.createForm({
        title: 'General intake template',
      }),
    );
    await run(intake, () =>
      forms.updateForm(standaloneForm.id, {
        fields: [
          { id: randomUUID(), key: 'note', label: 'Note', type: 'text', required: true },
        ],
      }),
    );
    await run(intake, () => forms.publishForm(standaloneForm.id));
    const standaloneInvite = await run(intake, () =>
      forms.createInvitation(standaloneForm.id, {}),
    );
    await forms.submitPublicResponse(standaloneInvite.token, {
      note: 'Unlinked intake detail',
    });

    // Unassigned case officer is refused across every case-scoped write and form read/write.
    await expect(
      run(caseOfficer, () =>
        applications.updateIntake(app.id, { applicantName: 'Tampered' }),
      ),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
    await expect(
      run(caseOfficer, () => applications.transitionApplication(app.id, 'begin_intake')),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
    await expect(
      run(caseOfficer, () =>
        applications.addNote(app.id, { body: 'Unauthorised note', visibility: 'staff' }),
      ),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
    await expect(
      run(caseOfficer, () =>
        applications.pauseApplicationCommunications(app.id, {
          reason: 'sorry_business',
        }),
      ),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
    await expect(
      run(caseOfficer, () => applications.resumeApplicationCommunications(app.id)),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
    await expect(
      run(caseOfficer, () =>
        reviews.addReviewComment(review.id, { body: 'Unassigned comment' }),
      ),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
    await expect(
      run(caseOfficer, () => reviews.finaliseReview(review.id)),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
    await expect(
      run(caseOfficer, () =>
        forms.createForm({ title: 'Attached', applicationId: app.id }),
      ),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
    await expect(
      run(caseOfficer, () => forms.getForm(caseForm.id)),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
    await expect(
      run(caseOfficer, () => forms.updateForm(caseForm.id, { title: 'Changed' })),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
    await expect(
      run(caseOfficer, () => forms.closeForm(caseForm.id)),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
    await expect(
      run(caseOfficer, () => forms.createInvitation(caseForm.id, {})),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
    await expect(
      run(caseOfficer, () => forms.revokeInvitation(pendingCaseInvite.invitation.id)),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
    await expect(
      run(caseOfficer, () => forms.listInvitations(caseForm.id)),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
    await expect(
      run(caseOfficer, () => forms.listResponses(caseForm.id)),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });

    const visibleForms = await run(caseOfficer, () => forms.listForms());
    expect(visibleForms.some((f) => f.id === caseForm.id)).toBe(false);
    expect(visibleForms.some((f) => f.id === standaloneForm.id)).toBe(true);
    const standaloneResponses = await run(caseOfficer, () =>
      forms.listResponses(standaloneForm.id),
    );
    expect(standaloneResponses).toEqual([]);

    // Unassigned genealogy officer cannot approve or dispute links on the unassigned case.
    await expect(
      run(genealogyB, () => familyLinks.approveFamilyLink(app.id, link.id)),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
    await expect(
      run(genealogyB, () => familyLinks.disputeFamilyLink(app.id, link.id)),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });

    // Once assigned, both officers can perform their scoped actions cleanly.
    await run(intake, () =>
      applications.assignApplication(app.id, { assigneeUserId: caseOfficerUserId }),
    );
    const moved = await run(caseOfficer, () =>
      applications.transitionApplication(app.id, 'begin_intake'),
    );
    expect(moved.status).toBe('intake_review');
    const updated = await run(caseOfficer, () =>
      applications.updateIntake(app.id, { applicantName: 'Scoped Case Subject Updated' }),
    );
    expect(updated.applicantName).toBe('Scoped Case Subject Updated');
    const note = await run(caseOfficer, () =>
      applications.addNote(app.id, { body: 'Assigned note', visibility: 'staff' }),
    );
    expect(note.body).toBe('Assigned note');
    const paused = await run(caseOfficer, () =>
      applications.pauseApplicationCommunications(app.id, { reason: 'sorry_business' }),
    );
    expect(paused.communicationsPauseReason).toBe('sorry_business');
    const resumed = await run(caseOfficer, () =>
      applications.resumeApplicationCommunications(app.id),
    );
    expect(resumed.communicationsPausedAt).toBeNull();
    await run(caseOfficer, () =>
      reviews.addReviewComment(review.id, { body: 'Assigned review note' }),
    );
    const finalised = await run(caseOfficer, () => reviews.finaliseReview(review.id));
    expect(finalised.status).toBe('finalised');
    const reopened = await run(caseOfficer, () => reviews.reopenReview(review.id));
    expect(reopened.status).toBe('draft');
    const assignedResponses = await run(caseOfficer, () =>
      forms.listResponses(caseForm.id),
    );
    expect(assignedResponses).toHaveLength(1);

    await run(intake, () =>
      applications.assignApplication(app.id, {
        assigneeUserId: genealogyBUserId,
        roleContext: 'genealogy',
      }),
    );
    const approvedLink = await run(genealogyB, () =>
      familyLinks.approveFamilyLink(app.id, link.id, { note: 'Confirmed with family.' }),
    );
    expect(approvedLink.status).toBe('approved');
  });

  it('prevents mixed committee+applicant roles from moving another applicant case or running imports/participant listings', async () => {
    const { tenancy, applications, imports } = runtime;
    const run = <T>(ctx: TenantContext, fn: () => Promise<T>) =>
      tenancy.runWithTenantContext(ctx, fn);

    const otherApp = await run(intake, () =>
      applications.createApplication({
        applicantName: 'Another Person',
        applicantUserId: otherApplicantUserId,
        priority: 'normal',
      }),
    );
    const ownApp = await run(intake, () =>
      applications.createApplication({
        applicantName: 'Own Matter',
        applicantUserId: mixedCommitteeApplicant.userId,
        priority: 'normal',
      }),
    );

    await expect(
      run(mixedCommitteeApplicant, () =>
        applications.transitionApplication(otherApp.id, 'submit'),
      ),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
    await expect(
      run(mixedCommitteeApplicant, () =>
        applications.transitionApplication(otherApp.id, 'withdraw'),
      ),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });

    // Own application can still be submitted and withdrawn by the same mixed user.
    const submittedOwn = await run(mixedCommitteeApplicant, () =>
      applications.transitionApplication(ownApp.id, 'submit'),
    );
    expect(submittedOwn.status).toBe('submitted');
    const withdrawnOwn = await run(mixedCommitteeApplicant, () =>
      applications.transitionApplication(ownApp.id, 'withdraw'),
    );
    expect(withdrawnOwn.status).toBe('withdrawn');

    // Participant listing and bulk imports stay blocked without staff intake permissions.
    await expect(
      run(mixedCommitteeApplicant, () => applications.listApplicationParticipants()),
    ).rejects.toBeInstanceOf(AuthorizationError);
    await expect(
      run(mixedCommitteeApplicant, () =>
        imports.runApplicationImport({
          rows: [{ applicantName: 'Should Fail' }],
          dryRun: true,
        }),
      ),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
  });

  it('rejects malformed UUIDs and invalid cursors with client-safe 4xx responses', async () => {
    const { tenancy, applications, reviews, familyLinks } = runtime;
    const run = <T>(ctx: TenantContext, fn: () => Promise<T>) =>
      tenancy.runWithTenantContext(ctx, fn);

    for (const call of [
      () => run(intake, () => applications.getApplication('not-a-uuid')),
      () =>
        run(intake, () =>
          applications.updateIntake('not-a-uuid', { applicantName: 'x' }),
        ),
      () => run(intake, () => reviews.finaliseReview('not-a-uuid')),
      () => run(intake, () => familyLinks.approveFamilyLink(randomUUID(), 'not-a-uuid')),
    ]) {
      let caught: unknown;
      try {
        await call();
      } catch (err) {
        caught = err;
      }
      expect(caught).toBeInstanceOf(AuthorizationError);
      expect(errorResponse(caught).status).toBe(403);
    }

    let cursorErr: unknown;
    try {
      await run(intake, () =>
        applications.listApplications({ cursor: 'invalid-cursor' }),
      );
    } catch (err) {
      cursorErr = err;
    }
    expect(errorResponse(cursorErr).status).toBe(400);
  });
});
