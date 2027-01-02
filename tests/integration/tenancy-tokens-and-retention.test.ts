import { createHash, randomUUID } from 'node:crypto';
import { and, eq } from 'drizzle-orm';
import { afterAll, beforeAll, beforeEach, describe, expect, it, vi } from 'vitest';

const integration = process.env.RUN_INTEGRATION === 'true' ? describe : describe.skip;

vi.mock('@/lib/queues', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  ...(await import('./helpers/fake-queue')).fakeQueue,
}));

const s3Mocks = vi.hoisted(() => ({
  deleteAllObjectVersions: vi.fn(async (_params: { bucket: string; key: string }) => {}),
  presignDownload: vi.fn(async () => ({
    url: 'https://storage.example.test/signed',
    expiresIn: 300,
  })),
  putObjectBytes: vi.fn(async () => undefined),
  deleteObject: vi.fn(async () => undefined),
}));

vi.mock('@/lib/storage/s3', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  deleteAllObjectVersions: s3Mocks.deleteAllObjectVersions,
  presignDownload: s3Mocks.presignDownload,
  putObjectBytes: s3Mocks.putObjectBytes,
  deleteObject: s3Mocks.deleteObject,
}));

async function loadRuntime() {
  const [
    client,
    schema,
    tenancy,
    memberships,
    correspondence,
    applications,
    email,
    keys,
    fields,
    sweep,
    disposal,
    rules,
  ] = await Promise.all([
    import('@/db/client'),
    import('@/db/schema'),
    import('@/lib/tenancy/context'),
    import('@/domains/memberships'),
    import('@/domains/correspondence'),
    import('@/domains/applications'),
    import('@/domains/email'),
    import('@/domains/organisation-keys'),
    import('@/lib/encryption/tenant-fields'),
    import('@/domains/retention/sweep'),
    import('@/domains/retention/disposal'),
    import('@/domains/retention/rules'),
  ]);
  return {
    ...client,
    schema,
    tenancy,
    memberships,
    correspondence,
    applications,
    email,
    keys,
    fields,
    sweep,
    disposal,
    rules,
  };
}

type Runtime = Awaited<ReturnType<typeof loadRuntime>>;
type TenantContext = Parameters<Runtime['tenancy']['runWithTenantContext']>[0];

const DAY = 24 * 60 * 60 * 1000;

function sha256(value: string): string {
  return createHash('sha256').update(value, 'utf8').digest('hex');
}

integration(
  'tenancy lifecycle, public token guards, and retention disposal integrity',
  () => {
    let runtime: Runtime;

    beforeAll(async () => {
      runtime = await loadRuntime();
    });

    beforeEach(() => {
      s3Mocks.deleteAllObjectVersions.mockReset();
      s3Mocks.deleteAllObjectVersions.mockResolvedValue(undefined);
      s3Mocks.presignDownload.mockReset();
      s3Mocks.presignDownload.mockResolvedValue({
        url: 'https://storage.example.test/signed',
        expiresIn: 300,
      });
    });

    afterAll(async () => {
      await runtime?.sqlClient.end({ timeout: 5 });
    });

    async function createOrgFixture(status: 'onboarding' | 'active' = 'active') {
      const organisationId = randomUUID();
      const adminUserId = randomUUID();
      const approverUserId = randomUUID();
      const adminMembershipId = randomUUID();
      const adminRoleId = randomUUID();
      const officerRoleId = randomUUID();
      const suffix = randomUUID().slice(0, 8);

      await runtime.db.insert(runtime.schema.organisations).values({
        id: organisationId,
        legalName: `Hardening Org ${suffix}`,
        slug: `hardening-org-${suffix}`,
        status,
      });
      await runtime.db.insert(runtime.schema.users).values([
        {
          id: adminUserId,
          name: 'Tenant Admin',
          email: `admin-${suffix}@example.test`,
          emailVerified: true,
        },
        {
          id: approverUserId,
          name: 'Second Approver',
          email: `approver-${suffix}@example.test`,
          emailVerified: true,
        },
      ]);
      await runtime.db.insert(runtime.schema.roles).values([
        {
          id: adminRoleId,
          organisationId,
          slug: 'organisation-admin',
          name: 'Organisation Administrator',
          isSystem: true,
        },
        {
          id: officerRoleId,
          organisationId,
          slug: 'case-officer',
          name: 'Case Officer',
          isSystem: true,
        },
      ]);
      await runtime.db.insert(runtime.schema.memberships).values({
        id: adminMembershipId,
        organisationId,
        userId: adminUserId,
        status: 'active',
      });
      await runtime.db.insert(runtime.schema.membershipRoles).values({
        id: randomUUID(),
        membershipId: adminMembershipId,
        roleId: adminRoleId,
      });
      await runtime.keys.ensureOrganisationKey(organisationId);

      const adminCtx: TenantContext = {
        organisationId,
        userId: adminUserId,
        membershipId: adminMembershipId,
        permissions: new Set([
          'membership:manage',
          'application:create',
          'application:read-any',
          'correspondence:send',
          'correspondence:manage-templates',
          'certificate:issue',
          'decision:finalise',
        ]),
        roles: ['organisation-admin'],
        sessionId: randomUUID(),
        correlationId: randomUUID(),
        requestId: randomUUID(),
      };

      return {
        organisationId,
        adminUserId,
        approverUserId,
        adminMembershipId,
        adminRoleId,
        officerRoleId,
        adminCtx,
        suffix,
      };
    }

    it('refuses invitation preview, signup, and acceptance for suspended or closed orgs, clears tokenSeal, and validates UUIDs', async () => {
      const fixture = await createOrgFixture('onboarding');
      const inviteeEmail = `invitee-${fixture.suffix}@example.test`;
      const created = await runtime.tenancy.runWithTenantContext(fixture.adminCtx, () =>
        runtime.memberships.createMembershipInvitation({
          email: inviteeEmail,
          roleId: fixture.officerRoleId,
        }),
      );

      // Onboarding organisations still accept invitation previews.
      const preview = await runtime.memberships.getMembershipInvitationPreview(
        created.token,
      );
      expect(preview.roleName).toBe('Case Officer');

      // Suspended and closed organisations refuse preview, invited signup, and acceptance.
      const existingUserId = randomUUID();
      const sessionId = randomUUID();
      await runtime.db.insert(runtime.schema.users).values({
        id: existingUserId,
        name: 'Existing Invitee',
        email: inviteeEmail,
        emailVerified: true,
      });
      await runtime.db.insert(runtime.schema.sessions).values({
        id: sessionId,
        userId: existingUserId,
        token: `sess-${fixture.suffix}`,
        expiresAt: new Date(Date.now() + DAY),
      });

      for (const status of ['suspended', 'closed'] as const) {
        await runtime.db
          .update(runtime.schema.organisations)
          .set({ status })
          .where(eq(runtime.schema.organisations.id, fixture.organisationId));

        await expect(
          runtime.memberships.getMembershipInvitationPreview(created.token),
        ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
        await expect(
          runtime.memberships.createInvitedAccount({
            token: created.token,
            name: 'Blocked Signup',
            password: 'ValidLongPassword123!',
          }),
        ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
        await expect(
          runtime.memberships.acceptMembershipInvitation({
            token: created.token,
            userId: existingUserId,
            userEmail: inviteeEmail,
            emailVerified: true,
            sessionId,
          }),
        ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
      }

      // Re-activating allows acceptance and clears tokenSeal.
      await runtime.db
        .update(runtime.schema.organisations)
        .set({ status: 'active' })
        .where(eq(runtime.schema.organisations.id, fixture.organisationId));
      await runtime.memberships.acceptMembershipInvitation({
        token: created.token,
        userId: existingUserId,
        userEmail: inviteeEmail,
        emailVerified: true,
        sessionId,
      });
      const [acceptedRow] = await runtime.db
        .select({
          status: runtime.schema.membershipInvitations.status,
          tokenSeal: runtime.schema.membershipInvitations.tokenSeal,
        })
        .from(runtime.schema.membershipInvitations)
        .where(eq(runtime.schema.membershipInvitations.id, created.invitation.id))
        .limit(1);
      expect(acceptedRow).toEqual({ status: 'accepted', tokenSeal: null });

      // Revoking a pending invitation clears tokenSeal and blocks clearEmailSuppression.
      const bouncedEmail = `revoked-invite-${fixture.suffix}@example.test`;
      await runtime.email.recordSuppression({ address: bouncedEmail, kind: 'bounce' });
      const pending = await runtime.tenancy.runWithTenantContext(fixture.adminCtx, () =>
        runtime.memberships.createMembershipInvitation({
          email: bouncedEmail,
          roleId: fixture.officerRoleId,
        }),
      );
      await runtime.tenancy.runWithTenantContext(fixture.adminCtx, () =>
        runtime.memberships.revokeMembershipInvitation(pending.invitation.id),
      );
      const [revokedRow] = await runtime.db
        .select({
          status: runtime.schema.membershipInvitations.status,
          tokenSeal: runtime.schema.membershipInvitations.tokenSeal,
        })
        .from(runtime.schema.membershipInvitations)
        .where(eq(runtime.schema.membershipInvitations.id, pending.invitation.id))
        .limit(1);
      expect(revokedRow).toEqual({ status: 'revoked', tokenSeal: null });

      await expect(
        runtime.tenancy.runWithTenantContext(fixture.adminCtx, () =>
          runtime.memberships.clearEmailSuppression({
            kind: 'invitation',
            id: pending.invitation.id,
          }),
        ),
      ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
      expect(await runtime.email.isSuppressed(bouncedEmail)).toBe(true);

      // Malformed UUIDs fail cleanly with POLICY_DENIED rather than Postgres 22P02.
      await runtime.tenancy.runWithTenantContext(fixture.adminCtx, async () => {
        await expect(
          runtime.memberships.clearEmailSuppression({
            kind: 'membership',
            id: 'not-a-uuid',
          }),
        ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
        await expect(
          runtime.memberships.resendMembershipInvitation('not-a-uuid'),
        ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
        await expect(
          runtime.memberships.revokeMembershipInvitation('not-a-uuid'),
        ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
        await expect(
          runtime.memberships.changeMemberRole('not-a-uuid', fixture.officerRoleId),
        ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
        await expect(
          runtime.memberships.changeMemberStatus('not-a-uuid', 'suspended'),
        ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
        await expect(
          runtime.memberships.addMember({ email: inviteeEmail, roleId: 'not-a-uuid' }),
        ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
        await expect(
          runtime.memberships.createMembershipInvitation({
            email: `team-${fixture.suffix}@example.test`,
            roleId: fixture.officerRoleId,
            teamId: 'not-a-uuid',
          }),
        ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
      });
    });

    it('refuses public correspondence and certificate links when org is unavailable or records are soft-deleted', async () => {
      const fixture = await createOrgFixture('active');
      const app = await runtime.tenancy.runWithTenantContext(fixture.adminCtx, () =>
        runtime.applications.createApplication({ applicantName: 'Sam Public' }),
      );
      const decisionId = randomUUID();
      const certificateId = randomUUID();
      const correspondenceId = randomUUID();
      const token = `corr-token-${randomUUID()}`;

      await runtime.db.insert(runtime.schema.decisions).values({
        id: decisionId,
        organisationId: fixture.organisationId,
        applicationId: app.id,
        proposedOutcome: 'confirmed',
        status: 'finalised',
        finalOutcome: 'confirmed',
        finalisedAt: new Date(),
      });
      await runtime.db.insert(runtime.schema.certificates).values({
        id: certificateId,
        organisationId: fixture.organisationId,
        applicationId: app.id,
        decisionId,
        reference: `CERT-2027-${fixture.suffix.slice(0, 4)}`,
        verificationCode: `V-${fixture.suffix}`,
        status: 'signed',
        pdfObjectKey: `${fixture.organisationId}/certificates/${certificateId}.pdf`,
      });
      const sealed = await runtime.fields.sealCorrespondenceItemText(
        fixture.organisationId,
        correspondenceId,
        {
          subjectTemplate: 'Certificate ready',
          bodyTemplate: 'Your certificate is ready.',
          renderedSubject: 'Certificate ready',
          renderedBody: 'Your certificate is ready.',
        },
      );
      await runtime.db.insert(runtime.schema.correspondenceItems).values({
        id: correspondenceId,
        organisationId: fixture.organisationId,
        applicationId: app.id,
        kind: 'certificate',
        channel: 'email',
        status: 'sent',
        subjectTemplate: sealed.subjectTemplate!,
        bodyTemplate: sealed.bodyTemplate!,
        renderedSubject: sealed.renderedSubject!,
        renderedBody: sealed.renderedBody!,
        certificateId,
        portalTokenHash: sha256(token),
        portalExpiresAt: new Date(Date.now() + 7 * DAY),
        sentByUserId: fixture.adminUserId,
        sentAt: new Date(),
      });

      // Baseline: live org + live application + live signed certificate resolves.
      const live = await runtime.correspondence.getPublicCorrespondence(token);
      expect(live).toMatchObject({
        subject: 'Certificate ready',
        certificateAvailable: true,
      });
      expect(await runtime.correspondence.getPublicCertificateDownloadUrl(token)).toBe(
        'https://storage.example.test/signed',
      );

      // Suspended and closed organisations block both correspondence view and download.
      for (const status of ['suspended', 'closed'] as const) {
        await runtime.db
          .update(runtime.schema.organisations)
          .set({ status })
          .where(eq(runtime.schema.organisations.id, fixture.organisationId));
        expect(await runtime.correspondence.getPublicCorrespondence(token)).toBeNull();
        expect(
          await runtime.correspondence.getPublicCertificateDownloadUrl(token),
        ).toBeNull();
      }
      await runtime.db
        .update(runtime.schema.organisations)
        .set({ status: 'active' })
        .where(eq(runtime.schema.organisations.id, fixture.organisationId));

      // Soft-deleted certificate is hidden from public download & staff drafting.
      await runtime.db
        .update(runtime.schema.certificates)
        .set({ deletedAt: new Date() })
        .where(eq(runtime.schema.certificates.id, certificateId));
      const withoutCert = await runtime.correspondence.getPublicCorrespondence(token);
      expect(withoutCert?.certificateAvailable).toBe(false);
      expect(
        await runtime.correspondence.getPublicCertificateDownloadUrl(token),
      ).toBeNull();
      await expect(
        runtime.tenancy.runWithTenantContext(fixture.adminCtx, () =>
          runtime.correspondence.draftCorrespondence(app.id, {
            kind: 'certificate',
            channel: 'email',
            certificateId,
          }),
        ),
      ).rejects.toMatchObject({ code: 'POLICY_DENIED' });

      // Soft-deleted decision is refused by staff drafting.
      await runtime.db
        .update(runtime.schema.decisions)
        .set({ deletedAt: new Date() })
        .where(eq(runtime.schema.decisions.id, decisionId));
      await expect(
        runtime.tenancy.runWithTenantContext(fixture.adminCtx, () =>
          runtime.correspondence.draftCorrespondence(app.id, {
            kind: 'outcome',
            channel: 'email',
            decisionId,
          }),
        ),
      ).rejects.toMatchObject({ code: 'POLICY_DENIED' });

      // Soft-deleted application hides the public correspondence token completely.
      await runtime.db
        .update(runtime.schema.applications)
        .set({ deletedAt: new Date() })
        .where(eq(runtime.schema.applications.id, app.id));
      expect(await runtime.correspondence.getPublicCorrespondence(token)).toBeNull();
    });

    it('protects standalone form responses attached to cases, wipes invitation drafts/seals, and prevents duplicate purges', async () => {
      const fixture = await createOrgFixture('active');
      const oldDate = new Date(Date.now() - 400 * DAY);

      // 1. Standalone form (forms.applicationId = null) whose response is attached
      //    to an official decided application via formResponses.applicationId.
      const officialAppId = randomUUID();
      const standaloneFormId = randomUUID();
      const officialInvitationId = randomUUID();
      const officialResponseId = randomUUID();

      const sealedOfficialApp = await runtime.fields.sealApplicationFields(
        fixture.organisationId,
        officialAppId,
        { applicantName: 'Official Applicant' },
      );
      await runtime.db.insert(runtime.schema.applications).values({
        id: officialAppId,
        organisationId: fixture.organisationId,
        reference: `APP-OFF-${fixture.suffix}`,
        applicantName: sealedOfficialApp.applicantName!,
        applicantNameBidx: sealedOfficialApp.applicantNameBidx,
        applicantNameTokenBidx: sealedOfficialApp.applicantNameTokenBidx,
        status: 'decided',
        createdAt: oldDate,
      });
      await runtime.db.insert(runtime.schema.forms).values({
        id: standaloneFormId,
        organisationId: fixture.organisationId,
        title: 'Reusable Community Intake Form',
        status: 'published',
        applicationId: null,
        createdAt: oldDate,
      });
      await runtime.db.insert(runtime.schema.formInvitations).values({
        id: officialInvitationId,
        organisationId: fixture.organisationId,
        formId: standaloneFormId,
        tokenHash: sha256(`official-inv-${fixture.suffix}`),
        recipientName: 'Official Applicant',
        recipientEmail: `official-${fixture.suffix}@example.test`,
        status: 'completed',
        createdAt: oldDate,
      });
      const sealedOfficialResp = await runtime.fields.sealFormResponse(
        fixture.organisationId,
        officialResponseId,
        {
          answers: { story: 'Protected genealogy' },
          respondentEmail: 'off@example.test',
        },
      );
      await runtime.db.insert(runtime.schema.formResponses).values({
        id: officialResponseId,
        organisationId: fixture.organisationId,
        formId: standaloneFormId,
        invitationId: officialInvitationId,
        applicationId: officialAppId,
        answers: sealedOfficialResp.answers,
        respondentName: 'Official Applicant',
        respondentEmail: sealedOfficialResp.respondentEmail,
        submittedAt: oldDate,
        createdAt: oldDate,
      });

      // 2. Non-official application with:
      //    - a standalone response attached via formResponses.applicationId (with a legal hold first, then released)
      //    - an open case-bound form invitation carrying draftAnswers and tokenSeal
      const draftAppId = randomUUID();
      const draftAppRespId = randomUUID();
      const draftAppRespInvId = randomUUID();
      const caseFormId = randomUUID();
      const caseOpenInvId = randomUUID();

      const sealedDraftApp = await runtime.fields.sealApplicationFields(
        fixture.organisationId,
        draftAppId,
        { applicantName: 'Draft Applicant' },
      );
      await runtime.db.insert(runtime.schema.applications).values({
        id: draftAppId,
        organisationId: fixture.organisationId,
        reference: `APP-DRF-${fixture.suffix}`,
        applicantName: sealedDraftApp.applicantName!,
        applicantNameBidx: sealedDraftApp.applicantNameBidx,
        applicantNameTokenBidx: sealedDraftApp.applicantNameTokenBidx,
        status: 'draft',
        createdAt: oldDate,
      });
      await runtime.db.insert(runtime.schema.formInvitations).values({
        id: draftAppRespInvId,
        organisationId: fixture.organisationId,
        formId: standaloneFormId,
        tokenHash: sha256(`draft-resp-inv-${fixture.suffix}`),
        recipientName: 'Draft Applicant',
        recipientEmail: `draft-${fixture.suffix}@example.test`,
        status: 'completed',
        createdAt: oldDate,
      });
      const sealedDraftResp = await runtime.fields.sealFormResponse(
        fixture.organisationId,
        draftAppRespId,
        {
          answers: { note: 'Private draft note' },
          respondentEmail: 'draft@example.test',
        },
      );
      await runtime.db.insert(runtime.schema.formResponses).values({
        id: draftAppRespId,
        organisationId: fixture.organisationId,
        formId: standaloneFormId,
        invitationId: draftAppRespInvId,
        applicationId: draftAppId,
        answers: sealedDraftResp.answers,
        respondentName: 'Draft Applicant',
        respondentEmail: sealedDraftResp.respondentEmail,
        submittedAt: oldDate,
        createdAt: oldDate,
      });
      await runtime.db.insert(runtime.schema.forms).values({
        id: caseFormId,
        organisationId: fixture.organisationId,
        title: 'Case-Bound Follow-up Form',
        status: 'published',
        applicationId: draftAppId,
        createdAt: oldDate,
      });
      await runtime.db.insert(runtime.schema.formInvitations).values({
        id: caseOpenInvId,
        organisationId: fixture.organisationId,
        formId: caseFormId,
        tokenHash: sha256(`case-open-inv-${fixture.suffix}`),
        tokenSeal: { v: 2, iv: 'a', tag: 'b', wrappedDek: 'c', ciphertext: 'd' },
        recipientName: 'Draft Applicant',
        recipientEmail: `draft-${fixture.suffix}@example.test`,
        status: 'opened',
        draftAnswers: { partial: 'Sensitive draft answer' },
        draftSavedAt: oldDate,
        draftExpiresAt: new Date(Date.now() + 7 * DAY),
        createdAt: oldDate,
      });

      // Place a legal hold on the standalone form response attached to draftAppId:
      // this hold MUST block anonymisation of draftAppId itself!
      const holdId = randomUUID();
      await runtime.db.insert(runtime.schema.legalHolds).values({
        id: holdId,
        organisationId: fixture.organisationId,
        resourceType: 'form_response',
        resourceId: draftAppRespId,
        reason: 'Pending review',
        placedByUserId: fixture.adminUserId,
      });

      // Activate anonymise policies for both form_response and application (no disposal authority).
      await runtime.db.insert(runtime.schema.retentionPolicies).values([
        {
          id: randomUUID(),
          organisationId: fixture.organisationId,
          resourceType: 'form_response',
          retentionDays: runtime.rules.MIN_RETENTION_DAYS,
          action: 'anonymise',
          active: true,
          createdByUserId: fixture.adminUserId,
          approvedByUserId: fixture.approverUserId,
          approvedAt: new Date(),
          jurisdiction: 'nsw',
          disposalClass: 'application_matter',
        },
        {
          id: randomUUID(),
          organisationId: fixture.organisationId,
          resourceType: 'application',
          retentionDays: runtime.rules.MIN_RETENTION_DAYS,
          action: 'anonymise',
          active: true,
          createdByUserId: fixture.adminUserId,
          approvedByUserId: fixture.approverUserId,
          approvedAt: new Date(),
          jurisdiction: 'nsw',
          disposalClass: 'application_matter',
        },
      ]);

      await runtime.sweep.processRetentionSweep({
        organisationId: fixture.organisationId,
        correlationId: randomUUID(),
      });

      // Official case's standalone response MUST remain intact (official record protection).
      const [officialRespAfter] = await runtime.db
        .select({
          anonymisedAt: runtime.schema.formResponses.anonymisedAt,
          respondentName: runtime.schema.formResponses.respondentName,
        })
        .from(runtime.schema.formResponses)
        .where(eq(runtime.schema.formResponses.id, officialResponseId))
        .limit(1);
      expect(officialRespAfter).toEqual({
        anonymisedAt: null,
        respondentName: 'Official Applicant',
      });

      // Draft app MUST remain intact because its attached standalone response has a legal hold.
      const [draftAppHeld] = await runtime.db
        .select({ anonymisedAt: runtime.schema.applications.anonymisedAt })
        .from(runtime.schema.applications)
        .where(eq(runtime.schema.applications.id, draftAppId))
        .limit(1);
      expect(draftAppHeld?.anonymisedAt).toBeNull();

      // Release the legal hold and run the sweep again.
      await runtime.db
        .update(runtime.schema.legalHolds)
        .set({ releasedAt: new Date(), releasedByUserId: fixture.adminUserId })
        .where(eq(runtime.schema.legalHolds.id, holdId));
      await runtime.sweep.processRetentionSweep({
        organisationId: fixture.organisationId,
        correlationId: randomUUID(),
      });

      // Draft app, its attached standalone form response, and BOTH invitations (including
      // draftAnswers, tokenSeal, recipient fields, and open status) must now be wiped!
      const [draftAppAfter] = await runtime.db
        .select({ anonymisedAt: runtime.schema.applications.anonymisedAt })
        .from(runtime.schema.applications)
        .where(eq(runtime.schema.applications.id, draftAppId))
        .limit(1);
      expect(draftAppAfter?.anonymisedAt).not.toBeNull();

      const [draftRespAfter] = await runtime.db
        .select({
          anonymisedAt: runtime.schema.formResponses.anonymisedAt,
          respondentName: runtime.schema.formResponses.respondentName,
        })
        .from(runtime.schema.formResponses)
        .where(eq(runtime.schema.formResponses.id, draftAppRespId))
        .limit(1);
      expect(draftRespAfter?.anonymisedAt).not.toBeNull();
      expect(draftRespAfter?.respondentName).toBeNull();

      const [openInvAfter] = await runtime.db
        .select({
          status: runtime.schema.formInvitations.status,
          recipientName: runtime.schema.formInvitations.recipientName,
          recipientEmail: runtime.schema.formInvitations.recipientEmail,
          draftAnswers: runtime.schema.formInvitations.draftAnswers,
          draftSavedAt: runtime.schema.formInvitations.draftSavedAt,
          draftExpiresAt: runtime.schema.formInvitations.draftExpiresAt,
          tokenSeal: runtime.schema.formInvitations.tokenSeal,
        })
        .from(runtime.schema.formInvitations)
        .where(eq(runtime.schema.formInvitations.id, caseOpenInvId))
        .limit(1);
      expect(openInvAfter).toEqual({
        status: 'revoked',
        recipientName: null,
        recipientEmail: null,
        draftAnswers: null,
        draftSavedAt: null,
        draftExpiresAt: null,
        tokenSeal: null,
      });

      const [standaloneInvAfter] = await runtime.db
        .select({
          recipientName: runtime.schema.formInvitations.recipientName,
          recipientEmail: runtime.schema.formInvitations.recipientEmail,
        })
        .from(runtime.schema.formInvitations)
        .where(eq(runtime.schema.formInvitations.id, draftAppRespInvId))
        .limit(1);
      expect(standaloneInvAfter).toEqual({ recipientName: null, recipientEmail: null });

      // 3. Concurrent purge sweep idempotency: running two overlapping purge sweeps
      //    writes at most ONE destruction_register row per record.
      const purgeOrg = await createOrgFixture('active');
      const purgeAppId = randomUUID();
      const sealedPurgeApp = await runtime.fields.sealApplicationFields(
        purgeOrg.organisationId,
        purgeAppId,
        { applicantName: 'Concurrent Purge' },
      );
      await runtime.db.insert(runtime.schema.applications).values({
        id: purgeAppId,
        organisationId: purgeOrg.organisationId,
        reference: `APP-PRG-${purgeOrg.suffix}`,
        applicantName: sealedPurgeApp.applicantName!,
        applicantNameBidx: sealedPurgeApp.applicantNameBidx,
        applicantNameTokenBidx: sealedPurgeApp.applicantNameTokenBidx,
        status: 'draft',
        createdAt: oldDate,
      });
      await runtime.db.insert(runtime.schema.disposalAuthoritySignoffs).values({
        id: randomUUID(),
        organisationId: purgeOrg.organisationId,
        catalogueVersion: runtime.disposal.CATALOGUE_VERSION,
        jurisdiction: 'nsw',
        disposalClass: 'application_matter',
        authorityReference: 'NSW-GA28-TEST',
        permanent: false,
        signedOffByUserId: purgeOrg.adminUserId,
      });
      await runtime.db.insert(runtime.schema.retentionPolicies).values({
        id: randomUUID(),
        organisationId: purgeOrg.organisationId,
        resourceType: 'application',
        retentionDays: runtime.rules.MIN_RETENTION_DAYS,
        action: 'purge',
        active: true,
        createdByUserId: purgeOrg.adminUserId,
        approvedByUserId: purgeOrg.approverUserId,
        approvedAt: new Date(),
        jurisdiction: 'nsw',
        disposalClass: 'application_matter',
        disposalAuthorityRef: 'NSW-GA28-TEST',
      });

      await Promise.all([
        runtime.sweep.processRetentionSweep({
          organisationId: purgeOrg.organisationId,
          correlationId: randomUUID(),
        }),
        runtime.sweep.processRetentionSweep({
          organisationId: purgeOrg.organisationId,
          correlationId: randomUUID(),
        }),
      ]);

      const registerRows = await runtime.db
        .select({ id: runtime.schema.destructionRegister.id })
        .from(runtime.schema.destructionRegister)
        .where(
          and(
            eq(
              runtime.schema.destructionRegister.organisationId,
              purgeOrg.organisationId,
            ),
            eq(runtime.schema.destructionRegister.resourceId, purgeAppId),
          ),
        );
      expect(registerRows).toHaveLength(1);
    });
  },
);
