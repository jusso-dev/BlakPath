import { randomUUID } from 'node:crypto';
import { readdirSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { eq } from 'drizzle-orm';
import { afterAll, beforeAll, describe, expect, it } from 'vitest';
import type { TenantContext } from '@/lib/tenancy/context';

/**
 * Cross-tenant suite for the domain services (#72).
 *
 * Organisations A and B hold the same full set of records, and the same person
 * works in both with every permission. Each case runs a service function in A's
 * context with B's ids, so the only thing left to refuse it is tenancy. Then:
 *
 *   1. the call must be refused, or come back empty;
 *   2. nothing returned or thrown may carry B's canary text;
 *   3. a digest of every row B owns, in every table, must be unchanged;
 *   4. the control: the same call in B's own context must work, so a case
 *      cannot pass because its fixture was wrong.
 *
 * B's personal fields are stored as legacy plaintext on purpose. Sealed values
 * would let a leak hide behind A's key failing to open B's ciphertext.
 *
 * Needs a disposable migrated Postgres and Redis. Skipped unless
 * RUN_INTEGRATION=true. Object storage is not needed.
 */
const enabled = process.env.RUN_INTEGRATION === 'true';
const integration = enabled ? describe : describe.skip;

/* ---------------------------------------------------------------------------
 * Domain modules in scope
 * ------------------------------------------------------------------------- */

const MODULES = {
  'api-keys/service': () => import('@/domains/api-keys/service'),
  'applications/service': () => import('@/domains/applications/service'),
  'applications/subject-bundle': () => import('@/domains/applications/subject-bundle'),
  'calendar/service': () => import('@/domains/calendar/service'),
  'certificates/service': () => import('@/domains/certificates/service'),
  'certificates/templates': () => import('@/domains/certificates/templates'),
  'consent/service': () => import('@/domains/consent/service'),
  'correspondence/service': () => import('@/domains/correspondence/service'),
  'decisions/service': () => import('@/domains/decisions/service'),
  'evidence/service': () => import('@/domains/evidence/service'),
  'family-links/service': () => import('@/domains/family-links/service'),
  'forms/service': () => import('@/domains/forms/service'),
  'imports/service': () => import('@/domains/imports/service'),
  'meetings/service': () => import('@/domains/meetings/service'),
  'memberships/service': () => import('@/domains/memberships/service'),
  'notifications/service': () => import('@/domains/notifications/service'),
  'organisation-settings/service': () =>
    import('@/domains/organisation-settings/service'),
  'portal/service': () => import('@/domains/portal/service'),
  'reporting/generate': () => import('@/domains/reporting/generate'),
  'reporting/service': () => import('@/domains/reporting/service'),
  'representatives/service': () => import('@/domains/representatives/service'),
  'retention/service': () => import('@/domains/retention/service'),
  'reviews/service': () => import('@/domains/reviews/service'),
  'rights-requests/service': () => import('@/domains/rights-requests/service'),
  'roles/service': () => import('@/domains/roles/service'),
  'scim/credentials': () => import('@/domains/scim/credentials'),
  'sso/service': () => import('@/domains/sso/service'),
  'tasks/service': () => import('@/domains/tasks/service'),
  'teams/service': () => import('@/domains/teams/service'),
  'webhooks/deliver': () => import('@/domains/webhooks/deliver'),
  'webhooks/service': () => import('@/domains/webhooks/service'),
};

type ModuleKey = keyof typeof MODULES;
type Domains = { [K in ModuleKey]: Awaited<ReturnType<(typeof MODULES)[K]>> };
type FunctionName = `${ModuleKey}.${string}`;

/** Domain files that open a tenant scope but are not driven by this suite. */
const MODULES_NOT_COVERED: Record<string, string> = {
  'audit/log': 'Tenant filter is proved by tests/integration/audit-log-viewer.test.ts.',
  'break-glass/service':
    'Reads another tenant by design, under an approved grant. See tests/integration/break-glass.test.ts.',
  'dashboard/layout': 'Stores the caller’s own card order. Takes no record id.',
  'dashboard/stats': 'Returns counts for the active tenant. Takes no record id.',
  'correspondence/delivery':
    'Worker delivery and sweep, scoped to the job’s organisation. See tests/integration/correspondence.test.ts.',
  'evidence/sweep': 'Worker sweep over one organisation id. Takes no record id.',
  'family-links/cultural-safety':
    'Reads the active tenant’s wording. Takes no record id.',
  'mcp/opt-in': 'Reads and sets the active tenant’s own opt-in. Takes no record id.',
  'notifications/dispatch':
    'Fans out to one organisation’s own staff from ids its callers have already loaded.',
  'organisations/public-start':
    'Creates a case for the caller in the active tenant. Takes no record id.',
  'reporting/maintenance': 'Worker sweep over one organisation id. Takes no record id.',
  'retention/sweep':
    'Worker sweep over one organisation id. See tests/integration/retention-sweep.test.ts.',
  'webhooks/sweep': 'Worker sweep over one organisation id. Takes no record id.',
};

/** Exported functions in the modules above that no case calls, and why. */
const FUNCTIONS_NOT_COVERED: ReadonlyArray<{
  readonly reason: string;
  readonly functions: readonly FunctionName[];
}> = [
  {
    reason: 'Creates a record in the active tenant and takes no other record’s id.',
    functions: [
      'api-keys/service.createApiKey',
      'correspondence/service.createTemplate',
      'meetings/service.createMeeting',
      'meetings/service.importMeetingsFromIcs',
      'organisation-settings/service.addOrganisationDomain',
      'reporting/service.requestExport',
      'retention/service.createPolicy',
      'roles/service.createCustomRole',
      'scim/credentials.createScimCredential',
      'sso/service.createSsoBinding',
      'teams/service.createTeam',
      'webhooks/service.createEndpoint',
    ],
  },
  {
    reason:
      'Public path: a secret token or printed code is the capability, not a tenant.',
    functions: [
      'certificates/service.checkCertificateHolder',
      'certificates/service.verifyCertificate',
      'correspondence/service.getPublicCertificateDownloadUrl',
      'correspondence/service.getPublicCorrespondence',
      'forms/service.completePublicFileUpload',
      'forms/service.getPublicForm',
      'forms/service.requestPublicFileUpload',
      'forms/service.savePublicDraft',
      'forms/service.submitPublicResponse',
      'memberships/service.acceptMembershipInvitation',
      'memberships/service.createInvitedAccount',
      'memberships/service.getMembershipInvitationPreview',
    ],
  },
  {
    reason: 'Pure helper: no database access.',
    functions: [
      'api-keys/service.isPermission',
      'applications/subject-bundle.subjectBundleFilename',
      'certificates/service.canonicalCoaPayload',
      'certificates/service.canonicalCoaPayloadV2',
      'certificates/service.canonicalPayloadForVersion',
      'correspondence/service.templateRevision',
      'family-links/service.canReadFamilyLinks',
      'forms/service.formRevision',
      'forms/service.hashConsentWording',
      'notifications/service.renderNotificationEmail',
      'organisation-settings/service.lookupTxt',
      'reporting/generate.claimableCondition',
      'reporting/generate.csvStream',
      'retention/service.listDisposalCatalogue',
    ],
  },
  {
    reason:
      'Internal step: takes a row or a trusted organisation id its caller has already verified.',
    functions: [
      'applications/service.recordApplicationTransitionAudit',
      'certificates/service.rebuildCanonicalPayload',
      'evidence/service.requestFormFileUpload',
      'notifications/service.createNotification',
      'notifications/service.queueNotification',
      'organisation-settings/service.readPublicConsentWording',
      'retention/service.queueRetentionSweep',
    ],
  },
  {
    reason: 'Returns a bare number or flag for the active tenant. Takes no record id.',
    functions: [
      'calendar/service.countUpcoming',
      'calendar/service.resourceHardBlock',
      'notifications/service.getEmailNotificationPreference',
      'notifications/service.unreadCount',
    ],
  },
  {
    reason: 'Reads the active tenant’s settings row only. Takes no record id.',
    functions: ['organisation-settings/service.readEvidenceRequirements'],
  },
  {
    reason: 'Thin wrapper over a covered function.',
    functions: [
      'certificates/templates.getCertificateTemplate',
      'retention/service.exportDestructionRegister',
      'webhooks/service.emitWebhookEventSafe',
    ],
  },
  {
    reason:
      'Wrapper over previewRetentionSweep. See tests/integration/retention-sweep.test.ts.',
    functions: ['retention/service.previewRetention'],
  },
  {
    reason:
      'Returns two counts, so there is no text to trace. The tenant filter is proved by tests/integration/rights-requests.test.ts.',
    functions: ['rights-requests/service.countRightsRequestsDue'],
  },
];

/* ---------------------------------------------------------------------------
 * Fixtures
 * ------------------------------------------------------------------------- */

const RECORDS = [
  'organisation',
  'actorMembership',
  'staffUser',
  'staffMembership',
  'role',
  'unusedRole',
  'applicantRole',
  'invitation',
  'team',
  'group',
  'client',
  'intakeCase',
  'reviewCase',
  'agendaCase',
  'sittingCase',
  'looseCase',
  'looseCaseTwo',
  'bulkCase',
  'votingCase',
  'proposalCase',
  'uncertifiedCase',
  'draftCertificateCase',
  'signedCertificateCase',
  'revocableCertificateCase',
  'evidenceRequest',
  'pendingEvidence',
  'quarantinedEvidence',
  'cleanEvidence',
  'formEvidence',
  'draftReview',
  'finalisedReview',
  'reviewComment',
  'meeting',
  'spareMeeting',
  'agendaItem',
  'sittingAgendaItem',
  'attendance',
  'conflict',
  'proposedDecision',
  'vote',
  'uncertifiedDecision',
  'draftCertificateDecision',
  'signedCertificateDecision',
  'revocableCertificateDecision',
  'certificateTemplate',
  'draftCertificate',
  'signedCertificate',
  'revocableCertificate',
  'letterTemplate',
  'draftLetter',
  'sentLetter',
  'consent',
  'consentToWithdraw',
  'rightsRequest',
  'clientConsent',
  'representative',
  'linkToApprove',
  'linkToDispute',
  'linkToWithdraw',
  'form',
  'formInvitation',
  'uploadInvitation',
  'responseForCase',
  'responseToAttach',
  'responseToAttachTwo',
  'responseByReference',
  'caseResponse',
  'task',
  'calendarEvent',
  'attendee',
  'staffAttendee',
  'reminder',
  'webhookEndpoint',
  'disabledEndpoint',
  'settledDelivery',
  'pendingDelivery',
  'apiKey',
  'policy',
  'policyToDelete',
  'authoritySignoff',
  'destruction',
  'hold',
  'readyExport',
  'pendingExport',
  'notification',
  'emailNotification',
  'domain',
  'domainToRemove',
  'ssoBinding',
  'scimCredential',
  'scimCredentialToRotate',
] as const;

type RecordIds = Record<(typeof RECORDS)[number], string>;

interface Tenant extends RecordIds {
  /** Text planted in this tenant's rows. It must never surface elsewhere. */
  readonly canary: string;
  readonly context: TenantContext;
  readonly externalReference: string;
  readonly reference: string;
  readonly domainToken: string;
}

async function loadRuntime() {
  // One at a time: parallel dynamic imports of these barrels can deadlock on
  // the organisation-keys / storage import cycle (see evidence/index.ts).
  const client = await import('@/db/client');
  const schema = await import('@/db/schema');
  const tenancy = await import('@/lib/tenancy/context');
  const tenantDb = await import('@/db/tenant-db');
  const catalog = await import('@/lib/permissions/catalog');
  const seal = await import('@/lib/encryption/tenant-fields');
  const dns = await import('@/domains/organisation-settings/dns');
  const audit = await import('@/domains/audit/service');
  const keys = await import('@/domains/organisation-keys');
  const loaded: Partial<Record<ModuleKey, unknown>> = {};
  for (const key of Object.keys(MODULES) as ModuleKey[]) {
    loaded[key] = await MODULES[key]();
  }
  return {
    ...client,
    schema,
    tenancy,
    tenantDb,
    catalog,
    seal,
    dns,
    audit,
    keys,
    domains: loaded as Domains,
  };
}

type Runtime = Awaited<ReturnType<typeof loadRuntime>>;

let runtime: Runtime;
let a: Tenant;
let b: Tenant;
/** The one person who works in both organisations. */
const actorUserId = randomUUID();
const suffix = randomUUID().slice(0, 8);
/** Invited to both organisations under the same address. */
const sharedInvitee = `invitee-${suffix}@example.test`;

const domain = <K extends ModuleKey>(key: K): Domains[K] => runtime.domains[key];

const HOUR = 60 * 60 * 1000;
const fromNow = (hours: number) => new Date(Date.now() + hours * HOUR);

async function seedTenant(label: 'a' | 'b'): Promise<Tenant> {
  const { db, schema: s } = runtime;
  const ids = Object.fromEntries(
    RECORDS.map((record) => [record, randomUUID()]),
  ) as RecordIds;
  const canary = `canary-${label}-${suffix}`;
  const organisationId = ids.organisation;
  const own = { organisationId };
  // References are per tenant, so B's never resolves inside A.
  const reference = `APP-2026-${randomUUID().slice(0, 6).toUpperCase()}`;
  const externalReference = `legacy-${canary}`;
  const domainToken = `token-${canary}`;
  const hash = (name: string) => `${name}-${canary}`;
  const objectKey = (name: string) => `${organisationId}/fixtures/${name}`;

  await db.insert(s.organisations).values({
    id: organisationId,
    legalName: `Organisation ${canary}`,
    slug: canary,
    status: 'active',
  });
  await runtime.keys.ensureOrganisationKey(organisationId);
  await db.insert(s.organisationSettings).values({
    ...own,
    consentWording: { title: `Notice ${canary}`, body: `Wording ${canary}` },
  });
  await db.insert(s.organisationDomains).values([
    {
      ...own,
      id: ids.domain,
      domain: `verify.${canary}.example.test`,
      verificationToken: domainToken,
    },
    {
      ...own,
      id: ids.domainToRemove,
      domain: `remove.${canary}.example.test`,
      verificationToken: domainToken,
    },
  ]);
  await db.insert(s.organisationSsoProviders).values({
    ...own,
    id: ids.ssoBinding,
    providerKey: 'fixture',
    issuer: `https://${canary}.example.test`,
    clientId: canary,
    domain: `verify.${canary}.example.test`,
  });
  await db.insert(s.scimCredentials).values([
    {
      ...own,
      id: ids.scimCredential,
      name: `Directory ${canary}`,
      tokenHash: hash('scim'),
      prefix: 'scim_fix',
    },
    {
      ...own,
      id: ids.scimCredentialToRotate,
      name: `Directory two ${canary}`,
      tokenHash: hash('scim-two'),
      prefix: 'scim_fix',
    },
  ]);

  // People, roles and teams.
  await db.insert(s.users).values({
    id: ids.staffUser,
    name: `Staff ${canary}`,
    email: `staff-${canary}@example.test`,
    emailVerified: true,
  });
  await db.insert(s.memberships).values([
    { ...own, id: ids.actorMembership, userId: actorUserId, status: 'active' },
    { ...own, id: ids.staffMembership, userId: ids.staffUser, status: 'active' },
  ]);
  await db.insert(s.roles).values([
    { ...own, id: ids.role, slug: 'fixture-role', name: `Role ${canary}` },
    { ...own, id: ids.unusedRole, slug: 'unused-role', name: `Unused role ${canary}` },
    // The case-participant picker lists members by this slug.
    { ...own, id: ids.applicantRole, slug: 'applicant', name: `Applicant ${canary}` },
  ]);
  await db
    .insert(s.permissions)
    .values({
      key: 'application:read-assigned',
      description: 'Fixture',
      category: 'application',
    })
    .onConflictDoNothing();
  await db
    .insert(s.rolePermissions)
    .values({ roleId: ids.role, permissionKey: 'application:read-assigned' });
  await db.insert(s.membershipRoles).values([
    { membershipId: ids.staffMembership, roleId: ids.role },
    { membershipId: ids.staffMembership, roleId: ids.applicantRole },
  ]);
  await db.insert(s.teams).values({
    ...own,
    id: ids.team,
    slug: 'fixture-team',
    name: `Team ${canary}`,
  });
  await db
    .insert(s.teamMemberships)
    .values({ ...own, teamId: ids.team, userId: ids.staffUser });
  await db.insert(s.groups).values({
    ...own,
    id: ids.group,
    slug: 'fixture-group',
    name: `Group ${canary}`,
  });
  await db
    .insert(s.groupMemberships)
    .values({ ...own, groupId: ids.group, userId: ids.staffUser });
  await db.insert(s.clients).values({
    ...own,
    id: ids.client,
    displayName: `Client ${canary}`,
    notes: `Client notes ${canary}`,
    assignedTeamId: ids.team,
  });
  await db.insert(s.membershipInvitations).values({
    ...own,
    id: ids.invitation,
    email: sharedInvitee,
    roleId: ids.role,
    tokenHash: hash('invitation'),
    status: 'pending',
    expiresAt: fromNow(24),
  });

  // Cases. The shared person is the applicant on each, so an applicant check
  // cannot be what refuses the call.
  type CaseStatus = (typeof s.applications.$inferInsert)['status'];
  const cases: ReadonlyArray<[string, NonNullable<CaseStatus>]> = [
    [ids.intakeCase, 'draft'],
    [ids.reviewCase, 'in_review'],
    [ids.agendaCase, 'ready_for_committee'],
    [ids.sittingCase, 'in_committee'],
    [ids.looseCase, 'ready_for_committee'],
    [ids.looseCaseTwo, 'ready_for_committee'],
    [ids.bulkCase, 'ready_for_committee'],
    [ids.votingCase, 'in_committee'],
    [ids.proposalCase, 'in_committee'],
    [ids.uncertifiedCase, 'decided'],
    [ids.draftCertificateCase, 'decided'],
    [ids.signedCertificateCase, 'decided'],
    [ids.revocableCertificateCase, 'decided'],
  ];
  await db.insert(s.applications).values(
    cases.map(([id, status], index) => ({
      ...own,
      id,
      status,
      reference: index === 0 ? reference : `${canary}-${index}`,
      externalReference: index === 0 ? externalReference : null,
      applicantName: `Applicant ${canary}`,
      applicantUserId: actorUserId,
      currentAssigneeUserId: ids.staffUser,
      clientId: ids.client,
    })),
  );
  await db.insert(s.applicationNotes).values({
    ...own,
    applicationId: ids.intakeCase,
    body: `Shared note ${canary}`,
    visibility: 'shared',
  });

  // Forms come before evidence, which can point at an invitation.
  await db.insert(s.forms).values({
    ...own,
    id: ids.form,
    title: `Form ${canary}`,
    status: 'published',
  });
  await db.insert(s.formInvitations).values([
    {
      ...own,
      id: ids.formInvitation,
      formId: ids.form,
      tokenHash: hash('form'),
      recipientName: `Recipient ${canary}`,
      expiresAt: fromNow(24),
    },
    {
      ...own,
      id: ids.uploadInvitation,
      formId: ids.form,
      tokenHash: hash('upload'),
      expiresAt: fromNow(24),
    },
  ]);
  await db.insert(s.formResponses).values(
    [
      ids.responseForCase,
      ids.responseToAttach,
      ids.responseToAttachTwo,
      ids.responseByReference,
      ids.caseResponse,
    ].map((id) => ({
      ...own,
      id,
      formId: ids.form,
      answers: { supplied: `Answer ${canary}` },
      respondentName: `Respondent ${canary}`,
      applicationId: id === ids.caseResponse ? ids.intakeCase : null,
    })),
  );

  // Evidence.
  await db.insert(s.evidenceRequests).values({
    ...own,
    id: ids.evidenceRequest,
    applicationId: ids.intakeCase,
    description: `Request ${canary}`,
    dueAt: fromNow(72),
  });
  const file = {
    ...own,
    uploadedByUserId: actorUserId,
    fileName: `${canary}.pdf`,
    declaredContentType: 'application/pdf',
    sizeBytes: 1024,
  };
  await db.insert(s.evidence).values([
    {
      ...file,
      id: ids.pendingEvidence,
      applicationId: ids.intakeCase,
      status: 'pending',
      quarantineKey: objectKey('pending'),
    },
    {
      ...file,
      id: ids.quarantinedEvidence,
      applicationId: ids.intakeCase,
      status: 'quarantined',
      quarantineKey: objectKey('quarantined'),
    },
    {
      ...file,
      id: ids.cleanEvidence,
      applicationId: ids.intakeCase,
      status: 'clean',
      evidenceKey: objectKey('clean'),
    },
    {
      ...file,
      id: ids.formEvidence,
      uploadedByUserId: null,
      formInvitationId: ids.uploadInvitation,
      status: 'pending',
      quarantineKey: objectKey('form'),
    },
  ]);

  // Reviews and family links.
  await db.insert(s.reviews).values([
    {
      ...own,
      id: ids.draftReview,
      applicationId: ids.reviewCase,
      content: `Review ${canary}`,
    },
    {
      ...own,
      id: ids.finalisedReview,
      applicationId: ids.reviewCase,
      content: `Finalised review ${canary}`,
      status: 'finalised',
    },
  ]);
  await db.insert(s.reviewComments).values({
    ...own,
    id: ids.reviewComment,
    reviewId: ids.draftReview,
    body: `Comment ${canary}`,
  });
  await db.insert(s.familyLinks).values(
    [ids.linkToApprove, ids.linkToDispute, ids.linkToWithdraw].map((id) => ({
      ...own,
      id,
      applicationId: ids.reviewCase,
      relationship: 'Grandparent',
      relativeName: `Relative ${canary}`,
      // Only the requester may withdraw; someone else must approve or dispute.
      requestedByUserId: id === ids.linkToWithdraw ? actorUserId : ids.staffUser,
    })),
  );

  // Meetings and decisions.
  await db.insert(s.meetings).values({
    ...own,
    id: ids.meeting,
    title: `Meeting ${canary}`,
    scheduledStart: fromNow(48),
    minutes: `Minutes ${canary}`,
  });
  await db.insert(s.meetings).values({
    ...own,
    id: ids.spareMeeting,
    title: `Spare meeting ${canary}`,
    scheduledStart: fromNow(72),
  });
  await db.insert(s.meetingAgendaItems).values([
    {
      ...own,
      id: ids.agendaItem,
      meetingId: ids.meeting,
      applicationId: ids.agendaCase,
    },
    {
      ...own,
      id: ids.sittingAgendaItem,
      meetingId: ids.meeting,
      applicationId: ids.sittingCase,
      position: 1,
    },
  ]);
  await db.insert(s.meetingAttendance).values({
    ...own,
    id: ids.attendance,
    meetingId: ids.meeting,
    userId: ids.staffUser,
    present: true,
    note: `Attendance ${canary}`,
  });
  await db.insert(s.conflictDeclarations).values([
    {
      ...own,
      id: ids.conflict,
      applicationId: ids.agendaCase,
      meetingId: ids.meeting,
      // Separation of duties: someone other than the declarant clears a conflict.
      declaredByUserId: ids.staffUser,
      reason: `Conflict ${canary}`,
    },
    {
      ...own,
      id: randomUUID(),
      applicationId: ids.agendaCase,
      meetingId: ids.meeting,
      declaredByUserId: actorUserId,
      reason: `Actor conflict ${canary}`,
    },
  ]);
  const decided = {
    ...own,
    proposedOutcome: 'confirmed' as const,
    finalOutcome: 'confirmed' as const,
    status: 'finalised' as const,
    rationale: `Rationale ${canary}`,
    finalisedAt: new Date(),
  };
  await db.insert(s.decisions).values([
    {
      ...own,
      id: ids.proposedDecision,
      applicationId: ids.votingCase,
      proposedOutcome: 'confirmed',
      rationale: `Proposal ${canary}`,
    },
    { ...decided, id: ids.uncertifiedDecision, applicationId: ids.uncertifiedCase },
    {
      ...decided,
      id: ids.draftCertificateDecision,
      applicationId: ids.draftCertificateCase,
    },
    {
      ...decided,
      id: ids.signedCertificateDecision,
      applicationId: ids.signedCertificateCase,
    },
    {
      ...decided,
      id: ids.revocableCertificateDecision,
      applicationId: ids.revocableCertificateCase,
    },
  ]);
  await db.insert(s.decisionVotes).values({
    ...own,
    id: ids.vote,
    decisionId: ids.proposedDecision,
    voterUserId: actorUserId,
    choice: 'for',
    note: `Vote ${canary}`,
  });

  // Certificates and letters.
  await db.insert(s.certificateTemplates).values({
    ...own,
    id: ids.certificateTemplate,
    templateVersion: 1,
    wording: `Certificate wording ${canary}`,
    signatoryName: `Signatory ${canary}`,
    signatoryRole: 'Chair',
    contentHash: hash('template'),
  });
  await db.insert(s.certificates).values([
    {
      ...own,
      id: ids.draftCertificate,
      applicationId: ids.draftCertificateCase,
      decisionId: ids.draftCertificateDecision,
      reference: `CERT-DRAFT-${canary}`,
      verificationCode: hash('draft'),
      pdfObjectKey: objectKey('draft.pdf'),
      sha256: 'a'.repeat(64),
    },
    {
      ...own,
      id: ids.signedCertificate,
      applicationId: ids.signedCertificateCase,
      decisionId: ids.signedCertificateDecision,
      reference: `CERT-SIGNED-${canary}`,
      verificationCode: hash('signed'),
      status: 'signed',
      signedAt: new Date(),
      pdfObjectKey: objectKey('signed.pdf'),
    },
    {
      ...own,
      id: ids.revocableCertificate,
      applicationId: ids.revocableCertificateCase,
      decisionId: ids.revocableCertificateDecision,
      reference: `CERT-REVOCABLE-${canary}`,
      verificationCode: hash('revocable'),
      status: 'signed',
      signedAt: new Date(),
      pdfObjectKey: objectKey('revocable.pdf'),
    },
  ]);
  const letter = {
    ...own,
    applicationId: ids.reviewCase,
    kind: 'general' as const,
    subjectTemplate: `Subject ${canary}`,
    bodyTemplate: `Body ${canary}`,
    recipientName: `Recipient ${canary}`,
    recipientEmail: `recipient-${canary}@example.test`,
  };
  await db.insert(s.correspondenceTemplates).values({
    ...own,
    id: ids.letterTemplate,
    name: `Template ${canary}`,
    kind: 'general',
    subjectTemplate: `Subject ${canary}`,
    bodyTemplate: `Body ${canary}`,
  });
  await db.insert(s.correspondenceItems).values([
    { ...letter, id: ids.draftLetter, channel: 'email' },
    {
      ...letter,
      id: ids.sentLetter,
      channel: 'letter',
      status: 'sent',
      pdfObjectKey: objectKey('letter.pdf'),
      portalTokenHash: hash('letter'),
      sentAt: new Date(),
    },
  ]);

  // Consent and representatives.
  const consent = {
    ...own,
    subjectUserId: ids.staffUser,
    purpose: 'representative-access',
    notes: `Consent ${canary}`,
  };
  await db.insert(s.consentRecords).values([
    { ...consent, id: ids.consent },
    { ...consent, id: ids.consentToWithdraw },
    { ...consent, id: ids.clientConsent, subjectUserId: null, clientId: ids.client },
  ]);
  await db.insert(s.representativeAuthorisations).values({
    ...own,
    id: ids.representative,
    subjectUserId: ids.staffUser,
    representativeUserId: actorUserId,
    purpose: `Representation ${canary}`,
    consentRecordId: ids.consent,
  });

  // Rights requests. Names and notes are legacy plaintext, like the rest.
  await db.insert(s.rightsRequests).values({
    ...own,
    id: ids.rightsRequest,
    requestType: 'access',
    clientId: ids.client,
    requesterContact: `Contact ${canary}`,
    notes: `Request ${canary}`,
    receivedOn: '2026-12-01',
    dueOn: '2026-12-31',
    originalDueOn: '2026-12-31',
  });

  // Work board and calendar.
  await db.insert(s.tasks).values({ ...own, id: ids.task, title: `Task ${canary}` });
  await db.insert(s.calendarEvents).values({
    ...own,
    id: ids.calendarEvent,
    title: `Event ${canary}`,
    startAt: fromNow(1),
    endAt: fromNow(2),
  });
  await db.insert(s.calendarEventAttendees).values([
    {
      ...own,
      id: ids.attendee,
      eventId: ids.calendarEvent,
      email: `guest-${canary}@example.test`,
      displayName: `Guest ${canary}`,
    },
    {
      ...own,
      id: ids.staffAttendee,
      eventId: ids.calendarEvent,
      userId: ids.staffUser,
    },
  ]);
  // Already due, so a reminder sweep that ignored the tenant would send it.
  await db.insert(s.calendarEventReminders).values({
    ...own,
    id: ids.reminder,
    eventId: ids.calendarEvent,
    minutesBefore: 120,
  });

  // Integrations.
  await db.insert(s.webhookEndpoints).values(
    await Promise.all(
      [ids.webhookEndpoint, ids.disabledEndpoint].map(async (id) => ({
        ...own,
        id,
        url: `https://hooks.${canary}.example.test/in`,
        secretCiphertext: await runtime.seal.sealWebhookSecret(
          organisationId,
          id,
          `secret-${canary}`,
        ),
        events: ['decision.finalised'],
        active: id === ids.webhookEndpoint,
      })),
    ),
  );
  await db.insert(s.webhookDeliveries).values([
    {
      ...own,
      id: ids.settledDelivery,
      endpointId: ids.webhookEndpoint,
      event: 'decision.finalised',
      payload: { note: canary },
      status: 'failed',
      attempts: 3,
    },
    // On a disabled endpoint, so the control settles it without a network call.
    {
      ...own,
      id: ids.pendingDelivery,
      endpointId: ids.disabledEndpoint,
      event: 'decision.finalised',
      payload: { note: canary },
    },
  ]);
  await db.insert(s.apiKeys).values({
    ...own,
    id: ids.apiKey,
    name: `Key ${canary}`,
    keyHash: hash('api-key'),
    prefix: 'bp_fix',
  });

  // Retention and exports.
  const policy = {
    ...own,
    resourceType: 'evidence',
    disposalClass: 'supporting_evidence',
    jurisdiction: 'nsw',
    retentionDays: 3650,
    action: 'anonymise' as const,
    disposalAuthorityRef: `Authority ${canary}`,
    createdByUserId: ids.staffUser,
  };
  await db.insert(s.retentionPolicies).values([
    { ...policy, id: ids.policy },
    { ...policy, id: ids.policyToDelete },
  ]);
  await db.insert(s.disposalAuthoritySignoffs).values({
    ...own,
    id: ids.authoritySignoff,
    jurisdiction: 'nsw',
    disposalClass: 'supporting_evidence',
    catalogueVersion: 'fixture',
    authorityReference: `Authority ${canary}`,
    signedOffByUserId: ids.staffUser,
  });
  await db.insert(s.destructionRegister).values({
    ...own,
    id: ids.destruction,
    resourceType: 'evidence',
    resourceId: randomUUID(),
    disposalClass: 'supporting_evidence',
    jurisdiction: 'nsw',
    authorityReference: `Authority ${canary}`,
    policyId: ids.policy,
    destroyedAt: new Date(),
    correlationId: randomUUID(),
  });
  await db.insert(s.legalHolds).values({
    ...own,
    id: ids.hold,
    resourceType: 'evidence',
    resourceId: ids.cleanEvidence,
    reason: `Hold ${canary}`,
  });
  await db.insert(s.exportRequests).values([
    {
      ...own,
      id: ids.readyExport,
      type: 'applications',
      status: 'ready',
      objectKey: objectKey('export.csv'),
      expiresAt: fromNow(24),
    },
    { ...own, id: ids.pendingExport, type: 'decisions' },
  ]);

  // The shared person's inbox in this tenant.
  const notice = {
    ...own,
    userId: actorUserId,
    type: 'fixture',
    title: `Notice ${canary}`,
  };
  await db.insert(s.notifications).values([
    { ...notice, id: ids.notification },
    { ...notice, id: ids.emailNotification },
  ]);

  // Gives this tenant's audit chain a row for the digest to protect.
  await runtime.audit.recordAudit({
    organisationId,
    actorUserId,
    actingRole: 'integration-tester',
    action: 'record.created',
    resourceType: 'record',
    resourceId: ids.intakeCase,
    result: 'success',
  });

  return {
    ...ids,
    canary,
    reference,
    externalReference,
    domainToken,
    context: {
      organisationId,
      userId: actorUserId,
      membershipId: ids.actorMembership,
      permissions: new Set<string>(runtime.catalog.ALL_PERMISSIONS),
      roles: ['integration-tester'],
      sessionId: randomUUID(),
      correlationId: randomUUID(),
      requestId: randomUUID(),
    },
  };
}

/* ---------------------------------------------------------------------------
 * Cases
 * ------------------------------------------------------------------------- */

/**
 * How A's call must end.
 *   - `denied`: AuthorizationError POLICY_DENIED or TenantIsolationError. A
 *     PERMISSION_DENIED would mean a missing permission did the refusing.
 *   - `empty`: nothing found (null, undefined, false or an empty list).
 *   - `error`: this domain's own not-found error, matched exactly.
 *   - `value`: a partial result that must report the id as unavailable.
 */
type Refusal =
  | 'denied'
  | 'empty'
  | { readonly error: Readonly<Record<string, string>> }
  | { readonly value: (result: unknown) => void };

/**
 * What the same call must do in B's own context.
 *   - `resolves` (default): succeed, and find something when A's was empty.
 *   - `passes-tenancy`: get past the tenant check. For calls that then need
 *     object storage or a signing key, which this suite does not require.
 *   - `writes`: change B's rows. For worker functions that return nothing.
 */
type Control =
  | 'resolves'
  | 'passes-tenancy'
  | 'writes'
  | { readonly value: (result: unknown) => void };

interface TenantCase {
  readonly fn: FunctionName;
  /** Which id is foreign, when the function takes more than one. */
  readonly via?: string;
  /**
   * `target` owns the ids under attack. `own` is the caller's tenant: A during
   * the attack, B during the control.
   */
  readonly run: (target: Tenant, own: Tenant) => unknown;
  readonly refusal?: Refusal;
  readonly control?: Control;
}

const upload = {
  fileName: 'supporting-record.pdf',
  contentType: 'application/pdf',
  sizeBytes: 1024,
};

/**
 * Order matters for the control pass only: within a domain, reads come first
 * and calls that end a record's life come last.
 */
const CASES: readonly TenantCase[] = [
  // Applications
  {
    fn: 'applications/service.getApplication',
    run: (t) => domain('applications/service').getApplication(t.intakeCase),
  },
  {
    fn: 'applications/service.getApplicationCaseRecord',
    run: (t) => domain('applications/service').getApplicationCaseRecord(t.intakeCase),
  },
  {
    fn: 'applications/subject-bundle.buildApplicationSubjectBundle',
    run: (t) =>
      domain('applications/subject-bundle').buildApplicationSubjectBundle(t.intakeCase),
  },
  {
    fn: 'applications/service.listApplications',
    via: 'assignee filter',
    run: async (t) =>
      (
        await domain('applications/service').listApplications({
          assigneeUserId: t.staffUser,
        })
      ).items,
    refusal: 'empty',
  },
  {
    fn: 'applications/service.createApplication',
    via: 'client',
    run: (t) =>
      domain('applications/service').createApplication({
        applicantName: 'Fixture applicant',
        clientId: t.client,
      }),
  },
  {
    fn: 'applications/service.createApplication',
    via: 'applicant account',
    run: (t) =>
      domain('applications/service').createApplication({
        applicantName: 'Fixture applicant',
        applicantUserId: t.staffUser,
      }),
  },
  {
    fn: 'applications/service.updateIntake',
    run: (t) =>
      domain('applications/service').updateIntake(t.intakeCase, { priority: 'high' }),
  },
  {
    fn: 'applications/service.updateIntake',
    via: 'client',
    run: (t, own) =>
      domain('applications/service').updateIntake(own.intakeCase, { clientId: t.client }),
  },
  {
    fn: 'applications/service.assignApplication',
    run: (t, own) =>
      domain('applications/service').assignApplication(t.intakeCase, {
        assigneeUserId: own.staffUser,
      }),
  },
  {
    fn: 'applications/service.assignApplication',
    via: 'assignee',
    run: (t, own) =>
      domain('applications/service').assignApplication(own.intakeCase, {
        assigneeUserId: t.staffUser,
      }),
  },
  {
    fn: 'applications/service.bulkAssignApplications',
    run: (t, own) =>
      domain('applications/service').bulkAssignApplications({
        applicationIds: [t.reviewCase],
        assigneeUserId: own.staffUser,
      }),
    refusal: {
      value: (result) =>
        expect(result).toEqual({
          succeeded: [],
          skipped: [{ id: b.reviewCase, reason: 'unavailable' }],
        }),
    },
    control: {
      value: (result) =>
        expect(result).toEqual({ succeeded: [b.reviewCase], skipped: [] }),
    },
  },
  {
    fn: 'applications/service.bulkAssignApplications',
    via: 'assignee',
    run: (t, own) =>
      domain('applications/service').bulkAssignApplications({
        applicationIds: [own.reviewCase],
        assigneeUserId: t.staffUser,
      }),
  },
  {
    fn: 'applications/service.addNote',
    run: (t) =>
      domain('applications/service').addNote(t.intakeCase, { body: 'Fixture note' }),
  },
  {
    fn: 'applications/service.pauseApplicationCommunications',
    run: (t) =>
      domain('applications/service').pauseApplicationCommunications(t.intakeCase),
  },
  {
    fn: 'applications/service.resumeApplicationCommunications',
    run: (t) =>
      domain('applications/service').resumeApplicationCommunications(t.intakeCase),
  },
  {
    fn: 'applications/service.transitionApplication',
    run: (t) =>
      domain('applications/service').transitionApplication(t.intakeCase, 'submit'),
  },
  {
    fn: 'applications/service.applyApplicationTransition',
    run: (t) =>
      domain('applications/service').applyApplicationTransition(
        runtime.tenantDb.currentScope().db,
        t.intakeCase,
        'begin_intake',
      ),
  },

  // Applicant portal
  {
    fn: 'portal/service.getApplicantPortal',
    run: (t) => domain('portal/service').getApplicantPortal(t.intakeCase),
  },

  // Bulk import
  {
    fn: 'imports/service.runApplicationImport',
    via: 'client on a row',
    run: (t) =>
      domain('imports/service').runApplicationImport({
        rows: [{ applicantName: 'Fixture applicant', clientId: t.client }],
      }),
    refusal: {
      value: (result) =>
        expect(result).toMatchObject({
          created: 0,
          failures: [{ index: 0, error: 'Not permitted for this row.' }],
        }),
    },
    control: {
      value: (result) => expect(result).toMatchObject({ created: 1, failures: [] }),
    },
  },
  {
    fn: 'imports/service.runApplicationImport',
    via: 'external reference already used by the other tenant',
    run: (t) =>
      domain('imports/service').runApplicationImport({
        dryRun: true,
        rows: [
          { applicantName: 'Fixture applicant', externalReference: t.externalReference },
        ],
      }),
    // "Skipped" would tell A that B holds this reference.
    refusal: { value: (result) => expect(result).toMatchObject({ skipped: 0 }) },
    control: { value: (result) => expect(result).toMatchObject({ skipped: 1 }) },
  },

  // Evidence
  {
    fn: 'evidence/service.listForApplication',
    run: (t) => domain('evidence/service').listForApplication(t.intakeCase),
  },
  {
    fn: 'evidence/service.listRequestsForApplication',
    run: (t) => domain('evidence/service').listRequestsForApplication(t.intakeCase),
  },
  {
    fn: 'evidence/service.getDownloadUrl',
    run: (t) => domain('evidence/service').getDownloadUrl(t.cleanEvidence),
  },
  {
    fn: 'evidence/service.requestUpload',
    run: (t) => domain('evidence/service').requestUpload(t.intakeCase, upload),
  },
  {
    fn: 'evidence/service.requestUpload',
    via: 'evidence request it fulfils',
    run: (t, own) =>
      domain('evidence/service').requestUpload(own.intakeCase, {
        ...upload,
        fulfilsRequestId: t.evidenceRequest,
      }),
  },
  {
    fn: 'evidence/service.requestFurtherEvidence',
    run: (t) =>
      domain('evidence/service').requestFurtherEvidence(t.intakeCase, {
        description: 'Fixture request',
      }),
  },
  {
    fn: 'evidence/service.classifyEvidence',
    run: (t) =>
      domain('evidence/service').classifyEvidence(t.cleanEvidence, {
        classification: 'Fixture',
      }),
  },
  {
    fn: 'evidence/service.completeUpload',
    run: (t) => domain('evidence/service').completeUpload(t.pendingEvidence),
    control: 'passes-tenancy',
  },
  {
    fn: 'evidence/service.completeFormFileUpload',
    run: (t, own) =>
      domain('evidence/service').completeFormFileUpload({
        organisationId: own.organisation,
        formInvitationId: t.uploadInvitation,
        evidenceId: t.formEvidence,
        correlationId: randomUUID(),
      }),
    control: 'passes-tenancy',
  },
  {
    fn: 'evidence/service.processEvidenceScan',
    run: (t, own) =>
      domain('evidence/service').processEvidenceScan({
        organisationId: own.organisation,
        evidenceId: t.quarantinedEvidence,
        correlationId: randomUUID(),
      }),
    refusal: 'empty',
    control: 'writes',
  },
  {
    fn: 'evidence/service.attachFormEvidenceToApplication',
    run: (t, own) =>
      domain('evidence/service').attachFormEvidenceToApplication(
        t.uploadInvitation,
        own.intakeCase,
      ),
    refusal: 'empty',
    control: 'writes',
  },

  // Reviews
  {
    fn: 'reviews/service.listReviewsForApplication',
    run: (t) => domain('reviews/service').listReviewsForApplication(t.reviewCase),
  },
  {
    fn: 'reviews/service.listReviewComments',
    run: (t) => domain('reviews/service').listReviewComments(t.draftReview),
  },
  {
    fn: 'reviews/service.createReview',
    run: (t) =>
      domain('reviews/service').createReview(t.reviewCase, { content: 'Fixture review' }),
  },
  {
    fn: 'reviews/service.addReviewComment',
    run: (t) =>
      domain('reviews/service').addReviewComment(t.draftReview, { body: 'Fixture' }),
  },
  {
    fn: 'reviews/service.finaliseReview',
    run: (t) => domain('reviews/service').finaliseReview(t.draftReview),
  },
  {
    fn: 'reviews/service.reopenReview',
    run: (t) => domain('reviews/service').reopenReview(t.finalisedReview),
  },

  // Family links
  {
    fn: 'family-links/service.listFamilyLinks',
    run: (t) => domain('family-links/service').listFamilyLinks(t.reviewCase),
  },
  {
    fn: 'family-links/service.requestFamilyLink',
    run: (t) =>
      domain('family-links/service').requestFamilyLink(t.reviewCase, {
        relationship: 'Grandparent',
        relativeName: 'Fixture relative',
      }),
  },
  {
    fn: 'family-links/service.approveFamilyLink',
    run: (t) =>
      domain('family-links/service').approveFamilyLink(t.reviewCase, t.linkToApprove),
  },
  {
    fn: 'family-links/service.disputeFamilyLink',
    run: (t) =>
      domain('family-links/service').disputeFamilyLink(t.reviewCase, t.linkToDispute),
  },
  {
    fn: 'family-links/service.withdrawFamilyLink',
    run: (t) =>
      domain('family-links/service').withdrawFamilyLink(t.reviewCase, t.linkToWithdraw),
  },

  // Decisions
  {
    fn: 'decisions/service.listDecisions',
    run: (t) => domain('decisions/service').listDecisions(t.votingCase),
  },
  {
    fn: 'decisions/service.getDecisionWithVotes',
    run: (t) => domain('decisions/service').getDecisionWithVotes(t.proposedDecision),
  },
  {
    fn: 'decisions/service.actorConflictedOnApplication',
    run: (t) => domain('decisions/service').actorConflictedOnApplication(t.agendaCase),
    refusal: 'empty',
  },
  {
    fn: 'decisions/service.proposeDecision',
    run: (t) =>
      domain('decisions/service').proposeDecision(t.proposalCase, {
        outcome: 'confirmed',
      }),
  },
  {
    fn: 'decisions/service.proposeDecision',
    via: 'meeting',
    run: (t, own) =>
      domain('decisions/service').proposeDecision(own.sittingCase, {
        outcome: 'confirmed',
        meetingId: t.meeting,
      }),
  },
  {
    fn: 'decisions/service.castVote',
    run: (t) =>
      domain('decisions/service').castVote(t.proposedDecision, { choice: 'against' }),
  },
  {
    fn: 'decisions/service.withdrawVote',
    run: (t) => domain('decisions/service').withdrawVote(t.proposedDecision),
    control: 'writes',
  },
  {
    fn: 'decisions/service.finaliseDecision',
    run: (t) =>
      domain('decisions/service').finaliseDecision(t.proposedDecision, {
        outcome: 'confirmed',
      }),
  },

  // Meetings
  {
    fn: 'meetings/service.getMeeting',
    run: (t) => domain('meetings/service').getMeeting(t.meeting),
  },
  {
    fn: 'meetings/service.getMeetingPack',
    run: (t) => domain('meetings/service').getMeetingPack(t.meeting),
  },
  {
    fn: 'meetings/service.listAgenda',
    run: (t) => domain('meetings/service').listAgenda(t.meeting),
  },
  {
    fn: 'meetings/service.listAttendance',
    run: (t) => domain('meetings/service').listAttendance(t.meeting),
  },
  {
    fn: 'meetings/service.listMeetingRoster',
    run: (t) => domain('meetings/service').listMeetingRoster(t.meeting),
  },
  {
    fn: 'meetings/service.listMeetingConflicts',
    run: (t) => domain('meetings/service').listMeetingConflicts(t.meeting),
  },
  {
    fn: 'meetings/service.listMeetingsForApplication',
    run: (t) => domain('meetings/service').listMeetingsForApplication(t.agendaCase),
    refusal: 'empty',
  },
  {
    fn: 'meetings/service.addAgendaItem',
    run: (t, own) =>
      domain('meetings/service').addAgendaItem(t.meeting, {
        applicationId: own.looseCase,
      }),
  },
  {
    fn: 'meetings/service.addAgendaItem',
    via: 'case',
    run: (t, own) =>
      domain('meetings/service').addAgendaItem(own.meeting, {
        applicationId: t.looseCaseTwo,
      }),
  },
  {
    fn: 'meetings/service.bulkAddAgendaItems',
    run: (t, own) =>
      domain('meetings/service').bulkAddAgendaItems(t.meeting, {
        applicationIds: [own.bulkCase],
      }),
  },
  {
    fn: 'meetings/service.bulkAddAgendaItems',
    via: 'case',
    run: (t, own) =>
      domain('meetings/service').bulkAddAgendaItems(own.meeting, {
        applicationIds: [t.votingCase],
      }),
    refusal: {
      value: (result) =>
        expect(result).toMatchObject({
          succeeded: [],
          skipped: [{ id: b.votingCase, reason: 'unavailable' }],
        }),
    },
    control: {
      value: (result) => expect(result).toMatchObject({ succeeded: [b.votingCase] }),
    },
  },
  {
    fn: 'meetings/service.declareConflict',
    run: (t) =>
      domain('meetings/service').declareConflict({ applicationId: t.looseCase }),
  },
  {
    fn: 'meetings/service.declareConflict',
    via: 'meeting',
    run: (t, own) =>
      domain('meetings/service').declareConflict({
        applicationId: own.looseCase,
        meetingId: t.meeting,
      }),
  },
  {
    fn: 'meetings/service.clearConflict',
    run: (t) => domain('meetings/service').clearConflict(t.conflict),
  },
  {
    fn: 'meetings/service.recordAttendance',
    run: (t, own) =>
      domain('meetings/service').recordAttendance(t.meeting, {
        userId: own.staffUser,
        present: false,
      }),
  },
  {
    fn: 'meetings/service.recordAttendance',
    via: 'member',
    run: (t, own) =>
      domain('meetings/service').recordAttendance(own.meeting, {
        userId: t.staffUser,
        present: true,
      }),
  },
  {
    fn: 'meetings/service.attestQuorum',
    run: (t) => domain('meetings/service').attestQuorum(t.meeting, { present: true }),
  },
  {
    fn: 'meetings/service.updateMeeting',
    run: (t) =>
      domain('meetings/service').updateMeeting(t.spareMeeting, { title: 'Fixture' }),
  },
  {
    fn: 'meetings/service.cancelMeeting',
    run: (t) => domain('meetings/service').cancelMeeting(t.spareMeeting),
  },
  {
    fn: 'meetings/service.recordMinutes',
    run: (t) =>
      domain('meetings/service').recordMinutes(t.meeting, { minutes: 'Fixture minutes' }),
  },
  {
    fn: 'meetings/service.removeAgendaItem',
    run: (t) => domain('meetings/service').removeAgendaItem(t.agendaItem),
    control: 'writes',
  },

  // Certificates
  {
    fn: 'certificates/service.listCertificates',
    run: (t) => domain('certificates/service').listCertificates(t.signedCertificateCase),
  },
  {
    fn: 'certificates/service.findDecisionOutcome',
    run: (t, own) =>
      domain('certificates/service').findDecisionOutcome(
        own.organisation,
        t.signedCertificateDecision,
      ),
    refusal: 'empty',
  },
  {
    fn: 'certificates/service.getPreviewUrl',
    run: (t) => domain('certificates/service').getPreviewUrl(t.draftCertificate),
  },
  {
    fn: 'certificates/service.getDownloadUrl',
    run: (t) => domain('certificates/service').getDownloadUrl(t.signedCertificate),
  },
  {
    fn: 'certificates/service.generateCertificate',
    run: (t) =>
      domain('certificates/service').generateCertificate({
        decisionId: t.uncertifiedDecision,
      }),
    control: 'passes-tenancy',
  },
  {
    fn: 'certificates/service.signCertificate',
    run: (t) => domain('certificates/service').signCertificate(t.draftCertificate),
    control: 'passes-tenancy',
  },
  {
    fn: 'certificates/service.reissueCertificate',
    run: (t) => domain('certificates/service').reissueCertificate(t.signedCertificate),
    control: 'passes-tenancy',
  },
  {
    fn: 'certificates/service.revokeCertificate',
    run: (t) =>
      domain('certificates/service').revokeCertificate(t.revocableCertificate, {
        reason: 'Fixture',
      }),
  },

  // Correspondence
  {
    fn: 'correspondence/service.listCorrespondence',
    run: (t) => domain('correspondence/service').listCorrespondence(t.reviewCase),
  },
  {
    fn: 'correspondence/service.getLetterDownloadUrl',
    run: (t) => domain('correspondence/service').getLetterDownloadUrl(t.sentLetter),
  },
  {
    fn: 'correspondence/service.updateTemplate',
    run: (t) =>
      domain('correspondence/service').updateTemplate(t.letterTemplate, { active: true }),
  },
  {
    fn: 'correspondence/service.draftCorrespondence',
    run: (t) =>
      domain('correspondence/service').draftCorrespondence(t.reviewCase, {
        kind: 'general',
        channel: 'letter',
      }),
  },
  {
    fn: 'correspondence/service.draftCorrespondence',
    via: 'template',
    run: (t, own) =>
      domain('correspondence/service').draftCorrespondence(own.reviewCase, {
        kind: 'general',
        channel: 'letter',
        templateId: t.letterTemplate,
      }),
  },
  {
    fn: 'correspondence/service.draftCorrespondence',
    via: 'decision',
    run: (t, own) =>
      domain('correspondence/service').draftCorrespondence(own.uncertifiedCase, {
        kind: 'outcome',
        channel: 'letter',
        decisionId: t.uncertifiedDecision,
      }),
  },
  {
    fn: 'correspondence/service.draftCorrespondence',
    via: 'evidence request',
    run: (t, own) =>
      domain('correspondence/service').draftCorrespondence(own.intakeCase, {
        kind: 'evidence_request',
        channel: 'letter',
        evidenceRequestId: t.evidenceRequest,
      }),
  },
  {
    fn: 'correspondence/service.draftCorrespondence',
    via: 'certificate',
    run: (t, own) =>
      domain('correspondence/service').draftCorrespondence(own.signedCertificateCase, {
        kind: 'certificate',
        channel: 'letter',
        certificateId: t.signedCertificate,
      }),
  },
  {
    fn: 'correspondence/service.sendCorrespondence',
    run: (t) => domain('correspondence/service').sendCorrespondence(t.draftLetter),
  },
  {
    fn: 'correspondence/service.sendEvidenceRequestNotice',
    run: (t) =>
      domain('correspondence/service').sendEvidenceRequestNotice(
        t.intakeCase,
        t.evidenceRequest,
        { channel: 'email', recipientEmail: `notice-${suffix}@example.test` },
      ),
  },

  // Rights requests. Updates are refused before the version token is compared.
  {
    fn: 'rights-requests/service.getRightsRequest',
    run: (t) => domain('rights-requests/service').getRightsRequest(t.rightsRequest),
  },
  {
    fn: 'rights-requests/service.createRightsRequest',
    via: 'case',
    run: (t) =>
      domain('rights-requests/service').createRightsRequest({
        requestType: 'access',
        receivedOn: '2026-12-01',
        applicationId: t.intakeCase,
      }),
  },
  {
    fn: 'rights-requests/service.createRightsRequest',
    via: 'client',
    run: (t) =>
      domain('rights-requests/service').createRightsRequest({
        requestType: 'access',
        receivedOn: '2026-12-01',
        clientId: t.client,
      }),
  },
  {
    fn: 'rights-requests/service.transitionRightsRequest',
    run: (t) =>
      domain('rights-requests/service').transitionRightsRequest(t.rightsRequest, {
        version: 'stale',
        to: 'in_progress',
      }),
    control: 'passes-tenancy',
  },
  {
    fn: 'rights-requests/service.extendRightsRequest',
    run: (t) =>
      domain('rights-requests/service').extendRightsRequest(t.rightsRequest, {
        version: 'stale',
        dueOn: '2099-01-01',
        reason: 'large_search',
      }),
    control: 'passes-tenancy',
  },

  // Consent
  {
    fn: 'consent/service.listConsents',
    run: (t) => domain('consent/service').listConsents(t.staffUser),
    refusal: 'empty',
  },
  {
    fn: 'consent/service.listConsentsForClient',
    run: (t) => domain('consent/service').listConsentsForClient(t.client),
  },
  {
    fn: 'consent/service.hasLiveConsent',
    run: (t) =>
      domain('consent/service').hasLiveConsent(t.staffUser, 'representative-access'),
    refusal: 'empty',
  },
  {
    fn: 'consent/service.assertKnownAccount',
    run: (t) => domain('consent/service').assertKnownAccount(t.staffUser),
    control: 'passes-tenancy',
  },
  {
    fn: 'consent/service.recordConsent',
    via: 'account',
    run: (t) =>
      domain('consent/service').recordConsent({
        subjectUserId: t.staffUser,
        purpose: 'Fixture',
      }),
  },
  {
    fn: 'consent/service.recordConsent',
    via: 'client',
    run: (t) =>
      domain('consent/service').recordConsent({ clientId: t.client, purpose: 'Fixture' }),
  },
  {
    fn: 'consent/service.withdrawConsent',
    run: (t) => domain('consent/service').withdrawConsent(t.consentToWithdraw),
  },

  // Representatives
  {
    fn: 'representatives/service.requestRepresentativeAccess',
    via: 'consent record',
    run: (t) =>
      domain('representatives/service').requestRepresentativeAccess({
        subjectUserId: t.staffUser,
        representativeUserId: actorUserId,
        purpose: 'Fixture',
        consentRecordId: t.consent,
      }),
  },
  {
    fn: 'representatives/service.activateRepresentativeAccess',
    run: (t) =>
      domain('representatives/service').activateRepresentativeAccess(t.representative),
  },
  {
    fn: 'representatives/service.revokeRepresentativeAccess',
    run: (t) =>
      domain('representatives/service').revokeRepresentativeAccess(t.representative),
  },

  // Forms
  {
    fn: 'forms/service.getForm',
    run: (t) => domain('forms/service').getForm(t.form),
  },
  {
    fn: 'forms/service.listInvitations',
    run: (t) => domain('forms/service').listInvitations(t.form),
    refusal: 'empty',
  },
  {
    fn: 'forms/service.listResponses',
    run: (t) => domain('forms/service').listResponses(t.form),
    refusal: 'empty',
  },
  {
    fn: 'forms/service.listResponsesForApplication',
    run: (t) => domain('forms/service').listResponsesForApplication(t.intakeCase),
  },
  {
    fn: 'forms/service.createForm',
    via: 'case',
    run: (t) =>
      domain('forms/service').createForm({
        title: 'Fixture form',
        applicationId: t.intakeCase,
      }),
  },
  {
    fn: 'forms/service.updateForm',
    run: (t) => domain('forms/service').updateForm(t.form, { title: 'Fixture form' }),
  },
  {
    fn: 'forms/service.publishForm',
    run: (t) => domain('forms/service').publishForm(t.form),
  },
  {
    fn: 'forms/service.createInvitation',
    run: (t) => domain('forms/service').createInvitation(t.form, {}),
  },
  {
    fn: 'forms/service.revokeInvitation',
    run: (t) => domain('forms/service').revokeInvitation(t.formInvitation),
  },
  {
    fn: 'forms/service.createCaseFromResponse',
    run: (t) => domain('forms/service').createCaseFromResponse(t.form, t.responseForCase),
  },
  {
    fn: 'forms/service.attachResponseToCase',
    run: (t, own) =>
      domain('forms/service').attachResponseToCase(t.form, t.responseToAttach, {
        applicationId: own.intakeCase,
      }),
  },
  {
    fn: 'forms/service.attachResponseToCase',
    via: 'case',
    run: (t, own) =>
      domain('forms/service').attachResponseToCase(own.form, own.responseToAttachTwo, {
        applicationId: t.intakeCase,
      }),
  },
  {
    fn: 'forms/service.attachResponseToCase',
    via: 'case reference',
    run: (t, own) =>
      domain('forms/service').attachResponseToCase(own.form, own.responseByReference, {
        reference: t.reference,
      }),
  },
  {
    fn: 'forms/service.closeForm',
    run: (t) => domain('forms/service').closeForm(t.form),
  },

  // Work board
  {
    fn: 'tasks/service.createTask',
    via: 'case',
    run: (t) =>
      domain('tasks/service').createTask({
        title: 'Fixture task',
        applicationId: t.intakeCase,
      }),
  },
  {
    fn: 'tasks/service.createTask',
    via: 'assignee',
    run: (t) =>
      domain('tasks/service').createTask({
        title: 'Fixture task',
        assigneeUserId: t.staffUser,
      }),
  },
  {
    fn: 'tasks/service.updateTask',
    run: (t) => domain('tasks/service').updateTask(t.task, { title: 'Fixture task' }),
  },
  {
    fn: 'tasks/service.updateTask',
    via: 'case',
    run: (t, own) =>
      domain('tasks/service').updateTask(own.task, { applicationId: t.intakeCase }),
  },
  {
    fn: 'tasks/service.updateTask',
    via: 'assignee',
    run: (t, own) =>
      domain('tasks/service').updateTask(own.task, { assigneeUserId: t.staffUser }),
  },
  {
    fn: 'tasks/service.assignTask',
    run: (t) => domain('tasks/service').assignTask(t.task, { assigneeUserId: null }),
  },
  {
    fn: 'tasks/service.assignTask',
    via: 'assignee',
    run: (t, own) =>
      domain('tasks/service').assignTask(own.task, { assigneeUserId: t.staffUser }),
  },
  {
    fn: 'tasks/service.moveTask',
    run: (t) => domain('tasks/service').moveTask(t.task, { status: 'in_progress' }),
  },
  {
    fn: 'tasks/service.completeTask',
    run: (t) => domain('tasks/service').completeTask(t.task),
  },
  {
    fn: 'tasks/service.deleteTask',
    run: (t) => domain('tasks/service').deleteTask(t.task),
    control: 'writes',
  },

  // Calendar
  {
    fn: 'calendar/service.getCalendarEventDetails',
    run: (t) => domain('calendar/service').getCalendarEventDetails(t.calendarEvent),
  },
  {
    fn: 'calendar/service.createCalendarEvent',
    via: 'meeting',
    run: (t) =>
      domain('calendar/service').createCalendarEvent({
        title: 'Fixture event',
        startAt: fromNow(5),
        meetingId: t.meeting,
      }),
  },
  {
    fn: 'calendar/service.updateCalendarEvent',
    run: (t) =>
      domain('calendar/service').updateCalendarEvent(t.calendarEvent, {
        location: 'Fixture room',
      }),
  },
  {
    fn: 'calendar/service.addAttendee',
    run: (t) =>
      domain('calendar/service').addAttendee(t.calendarEvent, {
        email: `added-${suffix}@example.test`,
      }),
  },
  {
    fn: 'calendar/service.addAttendee',
    via: 'member',
    run: (t, own) =>
      domain('calendar/service').addAttendee(own.calendarEvent, { userId: t.staffUser }),
  },
  {
    fn: 'calendar/service.respondAttendee',
    run: (t) => domain('calendar/service').respondAttendee(t.attendee, 'accepted'),
  },
  {
    fn: 'calendar/service.inviteAttendees',
    run: (t) => domain('calendar/service').inviteAttendees(t.calendarEvent),
  },
  {
    fn: 'calendar/service.addReminder',
    run: (t) =>
      domain('calendar/service').addReminder(t.calendarEvent, { minutesBefore: 10 }),
  },
  {
    fn: 'calendar/service.removeReminder',
    run: (t) => domain('calendar/service').removeReminder(t.calendarEvent, t.reminder),
    control: 'writes',
  },
  {
    fn: 'calendar/service.removeAttendee',
    run: (t) => domain('calendar/service').removeAttendee(t.attendee),
    control: 'writes',
  },
  {
    fn: 'calendar/service.deleteCalendarEvent',
    run: (t) => domain('calendar/service').deleteCalendarEvent(t.calendarEvent),
    control: 'writes',
  },

  // Teams, groups and clients
  {
    fn: 'teams/service.addTeamMember',
    run: (t, own) =>
      domain('teams/service').addTeamMember({ teamId: t.team, userId: own.staffUser }),
  },
  {
    fn: 'teams/service.addTeamMember',
    via: 'member',
    run: (t, own) =>
      domain('teams/service').addTeamMember({ teamId: own.team, userId: t.staffUser }),
  },
  {
    fn: 'teams/service.createGroup',
    via: 'team',
    run: (t) =>
      domain('teams/service').createGroup({
        slug: 'second-group',
        name: 'Fixture group',
        teamId: t.team,
      }),
  },
  {
    fn: 'teams/service.addGroupMember',
    run: (t, own) =>
      domain('teams/service').addGroupMember({ groupId: t.group, userId: own.staffUser }),
  },
  {
    fn: 'teams/service.addGroupMember',
    via: 'member',
    run: (t, own) =>
      domain('teams/service').addGroupMember({ groupId: own.group, userId: t.staffUser }),
  },
  {
    fn: 'teams/service.createClient',
    via: 'team',
    run: (t) =>
      domain('teams/service').createClient({
        displayName: 'Fixture client',
        assignedTeamId: t.team,
      }),
  },
  {
    fn: 'teams/service.createClient',
    via: 'linked account',
    run: (t) =>
      domain('teams/service').createClient({
        displayName: 'Fixture client',
        linkedUserId: t.staffUser,
      }),
  },
  {
    fn: 'teams/service.assignClient',
    run: (t, own) =>
      domain('teams/service').assignClient(t.client, { assignedTeamId: own.team }),
  },
  {
    fn: 'teams/service.assignClient',
    via: 'team',
    run: (t, own) =>
      domain('teams/service').assignClient(own.client, { assignedTeamId: t.team }),
  },
  {
    fn: 'teams/service.removeTeamMember',
    run: (t) =>
      domain('teams/service').removeTeamMember({ teamId: t.team, userId: t.staffUser }),
  },
  {
    fn: 'teams/service.removeGroupMember',
    run: (t) =>
      domain('teams/service').removeGroupMember({
        groupId: t.group,
        userId: t.staffUser,
      }),
  },

  // Webhooks
  {
    fn: 'webhooks/service.listDeliveries',
    run: (t) => domain('webhooks/service').listDeliveries(t.webhookEndpoint),
    refusal: 'empty',
  },
  {
    fn: 'webhooks/service.redeliverDelivery',
    run: (t) =>
      domain('webhooks/service').redeliverDelivery(t.webhookEndpoint, t.settledDelivery),
  },
  {
    fn: 'webhooks/service.rotateEndpointSecret',
    run: (t) => domain('webhooks/service').rotateEndpointSecret(t.webhookEndpoint),
    // The service reports a missing endpoint as a permission failure. The
    // control shows the caller does hold the permission.
    refusal: {
      error: { name: 'AuthorizationError', code: 'PERMISSION_DENIED' },
    },
  },
  {
    fn: 'webhooks/deliver.processWebhookDelivery',
    run: (t, own) =>
      domain('webhooks/deliver').processWebhookDelivery({
        organisationId: own.organisation,
        deliveryId: t.pendingDelivery,
        correlationId: randomUUID(),
      }),
    refusal: 'empty',
    control: 'writes',
  },
  {
    fn: 'webhooks/service.deleteEndpoint',
    run: (t) => domain('webhooks/service').deleteEndpoint(t.webhookEndpoint),
    control: 'writes',
  },

  // API keys
  {
    fn: 'api-keys/service.revokeApiKey',
    run: (t) => domain('api-keys/service').revokeApiKey(t.apiKey),
  },

  // Retention
  {
    fn: 'retention/service.placeHold',
    via: 'application',
    run: (t) =>
      domain('retention/service').placeHold({
        resourceType: 'application',
        resourceId: t.intakeCase,
        reason: 'Fixture',
      }),
    refusal: {
      error: { name: 'RetentionTargetError', code: 'RETENTION_TARGET_MISSING' },
    },
  },
  {
    fn: 'retention/service.placeHold',
    via: 'evidence',
    run: (t) =>
      domain('retention/service').placeHold({
        resourceType: 'evidence',
        resourceId: t.cleanEvidence,
        reason: 'Fixture',
      }),
    refusal: {
      error: { name: 'RetentionTargetError', code: 'RETENTION_TARGET_MISSING' },
    },
  },
  {
    fn: 'retention/service.placeHold',
    via: 'form response',
    run: (t) =>
      domain('retention/service').placeHold({
        resourceType: 'form_response',
        resourceId: t.caseResponse,
        reason: 'Fixture',
      }),
    refusal: {
      error: { name: 'RetentionTargetError', code: 'RETENTION_TARGET_MISSING' },
    },
  },
  {
    fn: 'retention/service.releaseHold',
    run: (t) => domain('retention/service').releaseHold(t.hold),
  },
  {
    fn: 'retention/service.activatePolicy',
    run: (t) => domain('retention/service').activatePolicy(t.policy),
  },
  {
    fn: 'retention/service.deletePolicy',
    run: (t) => domain('retention/service').deletePolicy(t.policyToDelete),
    refusal: 'empty',
    control: 'writes',
  },

  // Reporting
  {
    fn: 'reporting/service.getExportDownloadUrl',
    run: (t) => domain('reporting/service').getExportDownloadUrl(t.readyExport),
  },
  {
    fn: 'reporting/generate.processExport',
    run: (t, own) =>
      domain('reporting/generate').processExport({
        organisationId: own.organisation,
        exportRequestId: t.pendingExport,
        correlationId: randomUUID(),
      }),
    refusal: 'empty',
    control: 'writes',
  },

  // Notifications
  {
    fn: 'notifications/service.markRead',
    run: (t) => domain('notifications/service').markRead(t.notification),
    refusal: 'empty',
  },
  {
    fn: 'notifications/service.markEmailed',
    run: (t, own) =>
      domain('notifications/service').markEmailed(own.organisation, t.emailNotification),
    refusal: 'empty',
    control: 'writes',
  },

  // Organisation settings, SSO and SCIM
  {
    fn: 'organisation-settings/service.verifyOrganisationDomain',
    run: (t) =>
      domain('organisation-settings/service').verifyOrganisationDomain(
        t.domain,
        async () => ({
          ok: true,
          records: [[runtime.dns.verificationTxtValue(t.domainToken)]],
        }),
      ),
  },
  {
    fn: 'organisation-settings/service.removeOrganisationDomain',
    run: (t) =>
      domain('organisation-settings/service').removeOrganisationDomain(t.domainToRemove),
    control: 'writes',
  },
  {
    fn: 'sso/service.setSsoBindingEnabled',
    run: (t) => domain('sso/service').setSsoBindingEnabled(t.ssoBinding, false),
  },
  {
    fn: 'scim/credentials.revokeScimCredential',
    run: (t) => domain('scim/credentials').revokeScimCredential(t.scimCredential),
  },
  {
    fn: 'scim/credentials.rotateScimCredential',
    run: (t) => domain('scim/credentials').rotateScimCredential(t.scimCredentialToRotate),
  },

  // Roles and memberships last: these change who may act in the control pass.
  {
    fn: 'roles/service.updateCustomRole',
    run: (t) => domain('roles/service').updateCustomRole(t.role, { name: 'Fixture' }),
  },
  {
    fn: 'roles/service.deleteCustomRole',
    run: (t) => domain('roles/service').deleteCustomRole(t.unusedRole),
    control: 'writes',
  },
  {
    fn: 'memberships/service.addMember',
    via: 'role',
    run: (t, own) =>
      domain('memberships/service').addMember({
        email: `staff-${own.canary}@example.test`,
        roleId: t.role,
      }),
  },
  {
    fn: 'memberships/service.createMembershipInvitation',
    via: 'role',
    run: (t) =>
      domain('memberships/service').createMembershipInvitation({
        email: `role-${suffix}@example.test`,
        roleId: t.role,
      }),
  },
  {
    fn: 'memberships/service.createMembershipInvitation',
    via: 'team',
    run: (t, own) =>
      domain('memberships/service').createMembershipInvitation({
        email: `team-${suffix}@example.test`,
        roleId: own.role,
        teamId: t.team,
      }),
  },
  {
    fn: 'memberships/service.clearEmailSuppression',
    via: 'membership',
    run: (t) =>
      domain('memberships/service').clearEmailSuppression({
        kind: 'membership',
        id: t.staffMembership,
      }),
    // Nothing is suppressed, so the owner's own call answers "nothing to clear".
    control: { value: (result) => expect(result).toBe(false) },
  },
  {
    fn: 'memberships/service.clearEmailSuppression',
    via: 'invitation',
    run: (t) =>
      domain('memberships/service').clearEmailSuppression({
        kind: 'invitation',
        id: t.invitation,
      }),
    control: { value: (result) => expect(result).toBe(false) },
  },
  {
    fn: 'memberships/service.resendMembershipInvitation',
    run: (t) => domain('memberships/service').resendMembershipInvitation(t.invitation),
  },
  {
    fn: 'memberships/service.revokeMembershipInvitation',
    run: (t) => domain('memberships/service').revokeMembershipInvitation(t.invitation),
    control: 'writes',
  },
  {
    fn: 'memberships/service.changeMemberRole',
    run: (t, own) =>
      domain('memberships/service').changeMemberRole(t.staffMembership, own.role),
    control: 'writes',
  },
  {
    fn: 'memberships/service.changeMemberRole',
    via: 'role',
    run: (t, own) =>
      domain('memberships/service').changeMemberRole(own.staffMembership, t.role),
    control: 'writes',
  },
  {
    fn: 'memberships/service.changeMemberStatus',
    run: (t) =>
      domain('memberships/service').changeMemberStatus(t.staffMembership, 'suspended'),
    control: 'writes',
  },
];

/** Reads that take no record id. A's answer must hold nothing of B's. */
const TENANT_WIDE_READS: ReadonlyArray<{
  readonly fn: FunctionName;
  readonly run: () => unknown;
}> = [
  {
    fn: 'api-keys/service.listApiKeys',
    run: () => domain('api-keys/service').listApiKeys(),
  },
  {
    fn: 'applications/service.listApplicationParticipants',
    run: () => domain('applications/service').listApplicationParticipants(),
  },
  {
    fn: 'applications/service.listRegisterAssignees',
    run: () => domain('applications/service').listRegisterAssignees(),
  },
  {
    fn: 'applications/service.listAgendaCases',
    run: () => domain('applications/service').listAgendaCases(),
  },
  {
    fn: 'applications/service.listApplications',
    run: () => domain('applications/service').listApplications({ limit: 100 }),
  },
  {
    fn: 'calendar/service.listCalendarStaffOptions',
    run: () => domain('calendar/service').listCalendarStaffOptions(),
  },
  {
    fn: 'calendar/service.listCalendarEvents',
    run: () => domain('calendar/service').listCalendarEvents(),
  },
  {
    fn: 'calendar/service.listOccurrences',
    run: () =>
      domain('calendar/service').listOccurrences({ from: fromNow(-24), to: fromNow(24) }),
  },
  {
    fn: 'certificates/templates.loadCurrentCertificateTemplate',
    run: () => domain('certificates/templates').loadCurrentCertificateTemplate(),
  },
  {
    fn: 'correspondence/service.listTemplates',
    run: () => domain('correspondence/service').listTemplates(),
  },
  { fn: 'forms/service.listForms', run: () => domain('forms/service').listForms() },
  {
    fn: 'meetings/service.listMeetings',
    run: () => domain('meetings/service').listMeetings(),
  },
  {
    fn: 'meetings/service.exportMeetingsIcs',
    run: () => domain('meetings/service').exportMeetingsIcs(new Date()),
  },
  {
    fn: 'memberships/service.listManagedMembers',
    run: () => domain('memberships/service').listManagedMembers(),
  },
  {
    fn: 'memberships/service.listAssignableRoles',
    run: () => domain('memberships/service').listAssignableRoles(),
  },
  {
    fn: 'memberships/service.listMembershipInvitations',
    run: () => domain('memberships/service').listMembershipInvitations(),
  },
  {
    fn: 'notifications/service.listNotifications',
    run: () => domain('notifications/service').listNotifications(100),
  },
  {
    fn: 'rights-requests/service.listRightsRequests',
    run: () => domain('rights-requests/service').listRightsRequests(),
  },
  {
    fn: 'rights-requests/service.listRightsRequestClients',
    run: () => domain('rights-requests/service').listRightsRequestClients(),
  },
  {
    fn: 'organisation-settings/service.getOrganisationSettings',
    run: () => domain('organisation-settings/service').getOrganisationSettings(),
  },
  {
    fn: 'organisation-settings/service.listOrganisationDomains',
    run: () => domain('organisation-settings/service').listOrganisationDomains(),
  },
  {
    fn: 'portal/service.listOwnApplications',
    run: () => domain('portal/service').listOwnApplications(),
  },
  {
    fn: 'reporting/service.listExports',
    run: () => domain('reporting/service').listExports(),
  },
  {
    fn: 'representatives/service.listRepresentativeAuthorisations',
    run: () => domain('representatives/service').listRepresentativeAuthorisations(),
  },
  {
    fn: 'retention/service.listPolicies',
    run: () => domain('retention/service').listPolicies(),
  },
  {
    fn: 'retention/service.listDisposalAuthorities',
    run: () => domain('retention/service').listDisposalAuthorities(),
  },
  {
    fn: 'retention/service.listHolds',
    run: () => domain('retention/service').listHolds(),
  },
  {
    fn: 'retention/service.listDestructionRegister',
    run: () => domain('retention/service').listDestructionRegister(),
  },
  {
    fn: 'roles/service.listOrganisationRoles',
    run: () => domain('roles/service').listOrganisationRoles(),
  },
  {
    fn: 'scim/credentials.listScimCredentials',
    run: () => domain('scim/credentials').listScimCredentials(),
  },
  {
    fn: 'sso/service.listSsoBindings',
    run: () => domain('sso/service').listSsoBindings(),
  },
  { fn: 'tasks/service.listTasks', run: () => domain('tasks/service').listTasks() },
  {
    fn: 'tasks/service.listBoardTasks',
    run: () => domain('tasks/service').listBoardTasks(),
  },
  {
    fn: 'teams/service.listActiveStaff',
    run: () => domain('teams/service').listActiveStaff(),
  },
  { fn: 'teams/service.listClients', run: () => domain('teams/service').listClients() },
  {
    fn: 'teams/service.listClientOptions',
    run: () => domain('teams/service').listClientOptions(),
  },
  {
    fn: 'teams/service.listGroupMembers',
    run: () => domain('teams/service').listGroupMembers(),
  },
  { fn: 'teams/service.listGroups', run: () => domain('teams/service').listGroups() },
  {
    fn: 'teams/service.listTeamMembers',
    run: () => domain('teams/service').listTeamMembers(),
  },
  {
    fn: 'teams/service.listTeamOptions',
    run: () => domain('teams/service').listTeamOptions(),
  },
  { fn: 'teams/service.listTeams', run: () => domain('teams/service').listTeams() },
  {
    fn: 'webhooks/service.listEndpoints',
    run: () => domain('webhooks/service').listEndpoints(),
  },
];

/**
 * Writes that take no record id but touch many rows, or a row the same person
 * also has in B. They must succeed for A and leave B alone.
 */
const TENANT_WIDE_WRITES: ReadonlyArray<{
  readonly fn: FunctionName;
  readonly run: (own: Tenant) => unknown;
}> = [
  {
    fn: 'calendar/service.processReminderSweep',
    run: (own) =>
      domain('calendar/service').processReminderSweep({
        organisationId: own.organisation,
        correlationId: randomUUID(),
      }),
  },
  {
    fn: 'certificates/templates.publishCertificateTemplate',
    run: () =>
      domain('certificates/templates').publishCertificateTemplate({
        wording: 'Replacement wording for the fixture certificate.',
        signatoryName: 'Fixture signatory',
        signatoryRole: 'Chair',
      }),
  },
  {
    fn: 'correspondence/service.seedStarterTemplates',
    run: () => domain('correspondence/service').seedStarterTemplates(),
  },
  {
    // Revokes an earlier pending invitation to the same address, which B has too.
    fn: 'memberships/service.createMembershipInvitation',
    run: (own) =>
      domain('memberships/service').createMembershipInvitation({
        email: sharedInvitee,
        roleId: own.role,
      }),
  },
  {
    fn: 'notifications/service.markAllRead',
    run: () => domain('notifications/service').markAllRead(),
  },
  {
    fn: 'notifications/service.setEmailNotificationPreference',
    run: () => domain('notifications/service').setEmailNotificationPreference(false),
  },
  {
    fn: 'organisation-settings/service.updateOrganisationSetting',
    run: () =>
      domain('organisation-settings/service').updateOrganisationSetting({
        field: 'consentWording',
        value: { body: 'Replacement wording' },
      }),
  },
  {
    // Supersedes the current sign-off for the class, which B has too.
    fn: 'retention/service.signDisposalAuthority',
    run: () =>
      domain('retention/service').signDisposalAuthority({
        jurisdiction: 'nsw',
        disposalClass: 'supporting_evidence',
        authorityReference: 'Fixture authority',
        permanent: false,
        minimumRetentionDays: 3650,
      }),
  },
  {
    fn: 'webhooks/service.emitWebhookEvent',
    run: (own) =>
      domain('webhooks/service').emitWebhookEvent({
        organisationId: own.organisation,
        event: 'decision.finalised',
        payload: { fixture: true },
      }),
  },
];

/** Raise these with new cases. A lower number means coverage was lost. */
const EXPECTED_COVERAGE = { withForeignIds: 150, reads: 42, writes: 9, total: 199 };

/* ---------------------------------------------------------------------------
 * Harness
 * ------------------------------------------------------------------------- */

type Outcome =
  | { readonly ok: true; readonly value: unknown }
  | { readonly ok: false; readonly error: unknown };

function attempt(tenant: Tenant, run: () => unknown): Promise<Outcome> {
  return runtime.tenancy.runWithTenantContext(tenant.context, async () => {
    try {
      return { ok: true, value: await run() } as const;
    } catch (error) {
      return { ok: false, error } as const;
    }
  });
}

function text(value: unknown): string {
  // Name and message only: a driver error can carry a circular cause.
  if (value instanceof Error) return `${value.name}: ${value.message}`;
  return typeof value === 'string' ? value : (JSON.stringify(value) ?? '');
}

function describeOutcome(outcome: Outcome): string {
  return outcome.ok
    ? `returned ${text(outcome.value).slice(0, 300)}`
    : `threw ${text(outcome.error).slice(0, 300)}`;
}

function isEmpty(value: unknown): boolean {
  return value == null || value === false || (Array.isArray(value) && value.length === 0);
}

function isTenancyDenial(error: unknown): boolean {
  if (!(error instanceof Error)) return false;
  if (error instanceof runtime.tenancy.TenantIsolationError) return true;
  return (
    error.name === 'AuthorizationError' &&
    (error as Error & { code?: unknown }).code === 'POLICY_DENIED'
  );
}

/** Every id and marker that belongs to one tenant only. */
function marksOf(tenant: Tenant): string[] {
  return [tenant.canary, ...RECORDS.map((record) => tenant[record])];
}

/** One row per table: how many rows the tenant has there, and their digest. */
async function digestOf(tenant: Tenant): Promise<Record<string, string>> {
  const rows = await runtime.sqlClient.unsafe<Array<{ name: string; digest: string }>>(
    digestQuery,
    [tenant.organisation],
  );
  return Object.fromEntries(rows.map((row) => [row.name, row.digest]));
}

let lastDigestOfB: Record<string, string> = {};

/** Tables where B's rows changed since the last call. Read it before asserting. */
async function tablesChangedInB(): Promise<string[]> {
  const before = lastDigestOfB;
  lastDigestOfB = await digestOf(b);
  return Object.keys(lastDigestOfB).filter(
    (name) => lastDigestOfB[name] !== before[name],
  );
}

let digestQuery = '';
let tenantTables: string[] = [];

async function prepareDigest(): Promise<void> {
  const rows = await runtime.sqlClient<Array<{ name: string }>>`
    select c.table_name as name
    from information_schema.columns c
    join information_schema.tables t
      on t.table_schema = c.table_schema and t.table_name = c.table_name
    where c.table_schema = 'public'
      and c.column_name = 'organisation_id'
      and t.table_type = 'BASE TABLE'
    order by 1`;
  tenantTables = rows.map((row) => row.name);
  const members = 'select id from memberships where organisation_id = $1';
  const sources: Array<[string, string]> = [
    ...tenantTables.map((name): [string, string] => [name, 'organisation_id = $1']),
    // Tables a tenant owns through a parent, with no organisation_id of their own.
    ['organisations', 'id = $1'],
    ['membership_roles', `membership_id in (${members})`],
    ['role_permissions', 'role_id in (select id from roles where organisation_id = $1)'],
    ['users', 'id in (select user_id from memberships where organisation_id = $1)'],
  ];
  digestQuery = sources
    .map(
      ([name, where]) =>
        `select '${name}' as name, count(*) || ':' || md5(coalesce(string_agg(x::text, '|' order by x::text), '')) as digest from "${name}" x where ${where}`,
    )
    .join(' union all ');
}

const label = (entry: { readonly fn: string; readonly via?: string }) =>
  entry.via ? `${entry.fn} (${entry.via})` : entry.fn;

integration('cross-tenant access to domain services', () => {
  beforeAll(async () => {
    runtime = await loadRuntime();
    await runtime.db.insert(runtime.schema.users).values({
      id: actorUserId,
      name: 'Shared fixture person',
      email: `shared-${suffix}@example.test`,
      emailVerified: true,
    });
    a = await seedTenant('a');
    b = await seedTenant('b');
    await prepareDigest();
    lastDigestOfB = await digestOf(b);
  }, 120_000);

  afterAll(async () => {
    await runtime?.sqlClient.end({ timeout: 5 });
  });

  describe('coverage', () => {
    const functionsIn = (key: ModuleKey) =>
      Object.entries(runtime.domains[key])
        .filter(
          ([, value]) =>
            typeof value === 'function' &&
            !/^class\b/.test(Function.prototype.toString.call(value)),
        )
        .map(([name]) => `${key}.${name}`);
    const names = (entries: ReadonlyArray<{ readonly fn: string }>) =>
      new Set(entries.map((entry) => entry.fn));

    it('accounts for every exported function, by a case or a reason', () => {
      const exported = (Object.keys(MODULES) as ModuleKey[]).flatMap(functionsIn).sort();
      const covered = names([...CASES, ...TENANT_WIDE_READS, ...TENANT_WIDE_WRITES]);
      const excused = FUNCTIONS_NOT_COVERED.flatMap((entry) => entry.functions);
      expect(new Set(excused).size, 'a function is excused twice').toBe(excused.length);
      expect(
        excused.filter((name) => covered.has(name)),
        'covered, so drop the excuse',
      ).toEqual([]);
      expect([...covered, ...excused].sort()).toEqual(exported);
    });

    it('accounts for every domain file that opens a tenant scope', () => {
      const root = join(process.cwd(), 'src/domains');
      const scoped = readdirSync(root, { recursive: true, encoding: 'utf8' })
        .filter((file) => file.endsWith('.ts') && !file.endsWith('.test.ts'))
        .filter((file) =>
          readFileSync(join(root, file), 'utf8').includes("from '@/db/tenant-db'"),
        )
        .map((file) => file.replace(/\.ts$/, ''))
        .sort();
      expect(
        [...Object.keys(MODULES), ...Object.keys(MODULES_NOT_COVERED)].sort(),
      ).toEqual(scoped);
    });

    it('has not lost coverage', () => {
      expect({
        withForeignIds: names(CASES).size,
        reads: names(TENANT_WIDE_READS).size,
        writes: names(TENANT_WIDE_WRITES).size,
        total: names([...CASES, ...TENANT_WIDE_READS, ...TENANT_WIDE_WRITES]).size,
      }).toEqual(EXPECTED_COVERAGE);
    });
  });

  describe('A cannot reach B', () => {
    it.each(CASES.map((entry) => [label(entry), entry] as const))(
      '%s',
      async (_label, entry) => {
        const outcome = await attempt(a, () => entry.run(b, a));
        const changed = await tablesChangedInB();
        const summary = describeOutcome(outcome);
        const refusal = entry.refusal ?? 'denied';

        if (refusal === 'denied') {
          expect(!outcome.ok && isTenancyDenial(outcome.error), summary).toBe(true);
        } else if (refusal === 'empty') {
          expect(outcome.ok && isEmpty(outcome.value), summary).toBe(true);
        } else if ('error' in refusal) {
          expect(outcome.ok ? summary : outcome.error).toMatchObject(refusal.error);
        } else {
          expect(outcome.ok, summary).toBe(true);
          if (outcome.ok) refusal.value(outcome.value);
        }

        expect(text(outcome.ok ? outcome.value : outcome.error)).not.toContain(b.canary);
        expect(changed, 'tables where B’s rows changed').toEqual([]);
      },
    );

    it.each(TENANT_WIDE_WRITES.map((entry) => [entry.fn, entry] as const))(
      '%s leaves B’s rows alone',
      async (_label, entry) => {
        const beforeA = await digestOf(a);
        const outcome = await attempt(a, () => entry.run(a));
        const changed = await tablesChangedInB();
        expect(outcome.ok, describeOutcome(outcome)).toBe(true);
        expect(await digestOf(a), 'the write did nothing').not.toEqual(beforeA);
        expect(changed, 'tables where B’s rows changed').toEqual([]);
      },
    );

    it('left no row in A that points at a record of B', async () => {
      const marks = marksOf(b);
      const planted: string[] = [];
      for (const name of tenantTables) {
        // A's audit trail rightly names the ids A was refused.
        if (name === 'audit_events') continue;
        const rows = await runtime.sqlClient.unsafe<Array<{ body: string }>>(
          `select x::text as body from "${name}" x where organisation_id = $1`,
          [a.organisation],
        );
        for (const { body } of rows) {
          const found = marks.filter((mark) => body.includes(mark));
          if (found.length > 0) planted.push(`${name}: ${found.join(', ')}`);
        }
      }
      expect(planted).toEqual([]);
    });

    it.each(TENANT_WIDE_READS.map((entry) => [entry.fn, entry] as const))(
      '%s lists nothing of B’s',
      async (_label, entry) => {
        const fromA = await attempt(a, entry.run);
        expect(fromA.ok, describeOutcome(fromA)).toBe(true);
        const answer = text(fromA.ok ? fromA.value : '');
        expect(marksOf(b).filter((mark) => answer.includes(mark))).toEqual([]);

        // Control: the same read in B does return B's rows.
        const fromB = await attempt(b, entry.run);
        const own = text(fromB.ok ? fromB.value : '');
        expect(
          marksOf(b).some((mark) => own.includes(mark)),
          describeOutcome(fromB),
        ).toBe(true);
      },
    );
  });

  describe('control: B can', () => {
    it.each(CASES.map((entry) => [label(entry), entry] as const))(
      '%s',
      async (_label, entry) => {
        const control = entry.control ?? 'resolves';
        const before = control === 'writes' ? await digestOf(b) : null;
        const outcome = await attempt(b, () => entry.run(b, b));
        const summary = describeOutcome(outcome);

        if (control === 'writes') {
          expect(await digestOf(b), summary).not.toEqual(before);
        } else if (control === 'passes-tenancy') {
          expect(outcome.ok || !isTenancyDenial(outcome.error), summary).toBe(true);
        } else {
          expect(outcome.ok, summary).toBe(true);
          if (control !== 'resolves') {
            if (outcome.ok) control.value(outcome.value);
          } else {
            expect(outcome.ok && isEmpty(outcome.value), summary).toBe(false);
          }
        }
      },
    );
  });

  // Last: it removes B.
  describe('closing a tenant', () => {
    /** Evidence that must outlive the tenant, so it has no foreign key to it. */
    const KEPT = [
      'audit_events',
      'audit_integrity_checkpoints',
      'destruction_certificates',
    ];

    async function tablesHolding(tenant: Tenant): Promise<string[]> {
      const rows = await runtime.sqlClient.unsafe<Array<{ name: string; n: number }>>(
        tenantTables
          .map(
            (name) =>
              `select '${name}' as name, count(*)::int as n from "${name}" where organisation_id = $1`,
          )
          .join(' union all '),
        [tenant.organisation],
      );
      return rows.filter((row) => row.n > 0).map((row) => row.name);
    }

    it('removes every row the tenant owns and nothing of another tenant', async () => {
      const before = await tablesHolding(b);
      // Proves the check below looks at real rows across the schema.
      expect(before.length).toBeGreaterThan(30);
      const digestOfA = await digestOf(a);

      await runtime.db
        .delete(runtime.schema.organisations)
        .where(eq(runtime.schema.organisations.id, b.organisation));

      expect((await tablesHolding(b)).filter((name) => !KEPT.includes(name))).toEqual([]);
      expect(await tablesHolding(b)).toContain('audit_events');
      expect(await digestOf(a)).toEqual(digestOfA);
    });
  });
});
