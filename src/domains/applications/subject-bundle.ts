import { and, asc, desc, eq, isNull, ne, or } from 'drizzle-orm';
import {
  certificates,
  consentRecords,
  correspondenceItems,
  decisions,
  evidence,
  evidenceRequests,
  familyLinks,
  formResponses,
  forms,
  organisations,
} from '@/db/schema';
import { currentScope } from '@/db/tenant-db';
import { recordAudit } from '@/domains/audit/service';
import { canReadFamilyLinks, loadDeceasedNameWarning } from '@/domains/family-links';
import {
  openConsentRows,
  openCorrespondenceItemRows,
  openDecisionRows,
  openFamilyRows,
  openFormResponses,
} from '@/lib/encryption/tenant-fields';
import type { Permission } from '@/lib/permissions/catalog';
import { requireAny, subjectFromContext } from '@/lib/permissions/check';
import { AuthorizationError } from '@/lib/permissions/errors';
import { requireTenantContext } from '@/lib/tenancy/context';
import { getApplicationCaseRecord } from './service';

/**
 * Individual rights — APP 12 Subject Access Bundle export for a single case.
 *
 * Assembles the applicant-facing personal information held across tenant
 * tables for one application so an authorised staff member can fulfil an
 * Australian Privacy Principle 12 access request cleanly and consistently.
 *
 * Cultural safety & privacy boundaries:
 * - Staff-only internal notes (`visibility !== 'shared'`), internal committee
 *   votes, conflict-of-interest declarations, unfinalised decision proposals,
 *   draft certificates, and unsent correspondence drafts are NEVER included.
 * - Security and storage internals (S3 object keys, malware signatures, KMS
 *   key ARNs, holder binding salts/hashes, blind-index hashes, portal token
 *   hashes, and respondent IP addresses) are NEVER included.
 * - Genealogy (`family_links`) is loaded ONLY when the exporting actor holds
 *   `canReadFamilyLinks(subject)` (never bypassing separation of duties).
 *   Internal researcher notes and decider notes are excluded, and deceased
 *   relative names are withheld by default unless explicitly opted in.
 * - Every bundle download is audited as `export.downloaded` with non-PII
 *   metadata only.
 *
 * PRODUCT INVARIANT: BlakPath never scores, ranks, predicts, or decides
 * Aboriginality. All outcomes included in the bundle are recorded human acts.
 */

export const SUBJECT_BUNDLE_PERMISSIONS = [
  'report:export',
  'correspondence:send',
] as const satisfies readonly Permission[];

const STAFF_CASE_READ_PERMISSIONS = [
  'application:read-any',
  'application:read-assigned',
] as const satisfies readonly Permission[];

const UUID_PATTERN = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

export const DECEASED_RELATIVE_REDACTED_LABEL =
  '[Deceased relative name withheld — cultural safety]';

export type SubjectBundleFormat = 'json' | 'pdf';

export interface BuildSubjectBundleOptions {
  readonly format?: SubjectBundleFormat;
  /**
   * When true AND the caller has genealogy read permission, deceased relative
   * names are included in the family-links section. Defaults to `false` so
   * deceased names are withheld unless explicitly requested.
   */
  readonly includeDeceasedNames?: boolean;
}

export interface SubjectBundleOmittedSection {
  readonly section: string;
  readonly explanation: string;
}

export interface SubjectBundleFamilyLink {
  readonly id: string;
  readonly relationship: string;
  readonly relativeName: string;
  readonly relativeNameRedacted: boolean;
  readonly community: string | null;
  readonly relativeDeceased: boolean;
  readonly status: string;
  readonly createdAt: string;
}

export interface ApplicationSubjectBundle {
  readonly schemaVersion: '1.0';
  readonly generatedAt: string;
  readonly notice: {
    readonly authority: 'APP 12 (Privacy Act 1988 (Cth))';
    readonly statement: string;
    readonly correctionAndComplaint: string;
    readonly deceasedNamesIncluded: boolean;
    readonly deceasedWarning: string;
  };
  readonly organisation: {
    readonly id: string;
    readonly legalName: string;
    readonly tradingName: string | null;
  };
  readonly tablesCovered: readonly string[];
  readonly omittedSections: readonly SubjectBundleOmittedSection[];
  readonly application: {
    readonly id: string;
    readonly reference: string;
    readonly externalReference: string | null;
    readonly applicantName: string;
    readonly status: string;
    readonly priority: string;
    readonly intake: unknown;
    readonly createdAt: string;
    readonly submittedAt: string | null;
    readonly decidedAt: string | null;
    readonly withdrawnAt: string | null;
    readonly withdrawnReason: string | null;
    readonly closedAt: string | null;
    readonly communicationsPaused: boolean;
    readonly communicationsPausedAt: string | null;
    readonly communicationsPauseReason: string | null;
  };
  readonly statusHistory: ReadonlyArray<{
    readonly id: string;
    readonly fromStatus: string | null;
    readonly toStatus: string;
    readonly action: string;
    readonly createdAt: string;
  }>;
  readonly sharedNotes: ReadonlyArray<{
    readonly id: string;
    readonly body: string;
    readonly createdAt: string;
  }>;
  readonly evidence: ReadonlyArray<{
    readonly id: string;
    readonly fileName: string;
    readonly status: string;
    readonly classification: string | null;
    readonly containsDeceasedPerson: boolean;
    readonly sizeBytes: number;
    readonly receiptChannel: string | null;
    readonly receivedOn: string | null;
    readonly createdAt: string;
  }>;
  readonly evidenceRequests: ReadonlyArray<{
    readonly id: string;
    readonly description: string;
    readonly status: string;
    readonly dueAt: string | null;
    readonly fulfilledAt: string | null;
    readonly cancelledAt: string | null;
    readonly createdAt: string;
  }>;
  readonly formResponses: ReadonlyArray<{
    readonly id: string;
    readonly formTitle: string;
    readonly respondentName: string | null;
    readonly respondentEmail: string | null;
    readonly submittedAt: string;
    readonly answers: unknown;
    readonly noticeAcknowledgedAt: string | null;
    readonly noticeVersion: string | null;
  }>;
  readonly familyLinks: readonly SubjectBundleFamilyLink[] | null;
  readonly decisions: ReadonlyArray<{
    readonly id: string;
    readonly status: string;
    readonly finalOutcome: string | null;
    readonly rationale: string | null;
    readonly finalisedAt: string | null;
  }>;
  readonly certificates: ReadonlyArray<{
    readonly id: string;
    readonly reference: string;
    readonly status: string;
    readonly signedAt: string | null;
    readonly revokedAt: string | null;
    readonly revokedReason: string | null;
    readonly createdAt: string;
  }>;
  readonly sentCorrespondence: ReadonlyArray<{
    readonly id: string;
    readonly kind: string;
    readonly channel: string;
    readonly subject: string | null;
    readonly body: string | null;
    readonly recipientName: string | null;
    readonly recipientEmail: string | null;
    readonly sentAt: string | null;
  }>;
  readonly consentRecords: ReadonlyArray<{
    readonly id: string;
    readonly purpose: string;
    readonly method: string;
    readonly guardianRelationship: string | null;
    readonly status: string;
    readonly grantedAt: string;
    readonly expiresAt: string | null;
    readonly revokedAt: string | null;
    readonly notes: string | null;
    readonly wordingVersion: string | null;
    readonly wordingSnapshot: string | null;
  }>;
}

/** Sanitise an application reference for safe use inside a download filename. */
export function subjectBundleFilename(
  reference: string,
  format: SubjectBundleFormat,
): string {
  const safeRef = reference.replace(/[^A-Za-z0-9._-]/g, '_') || 'case';
  return `subject-access-${safeRef}.${format}`;
}

/**
 * Assemble an audited APP 12 Subject Access Bundle for one application.
 *
 * Requires an export/release capability (`report:export` or
 * `correspondence:send`), a staff case-read capability (`application:read-any`
 * or `application:read-assigned`), and case readability via
 * `getApplicationCaseRecord`.
 */
export async function buildApplicationSubjectBundle(
  applicationId: string,
  options: BuildSubjectBundleOptions = {},
): Promise<ApplicationSubjectBundle> {
  const ctx = requireTenantContext();
  const subject = subjectFromContext(ctx);
  requireAny(subject, SUBJECT_BUNDLE_PERMISSIONS);
  requireAny(subject, STAFF_CASE_READ_PERMISSIONS);

  if (!UUID_PATTERN.test(applicationId)) {
    throw new AuthorizationError('POLICY_DENIED');
  }

  const format: SubjectBundleFormat = options.format ?? 'json';
  const includeFamilyLinks = canReadFamilyLinks(subject);
  const includeDeceasedNames =
    includeFamilyLinks && options.includeDeceasedNames === true;

  // Enforces tenant ownership + contextual case-read policy and loads opened
  // application fields, status history, and notes in one read.
  const record = await getApplicationCaseRecord(applicationId);
  const application = record.application;
  const scope = currentScope();

  const [
    orgRows,
    deceasedWarning,
    evidenceRows,
    requestRows,
    rawFormResponseRows,
    rawFamilyRows,
    rawDecisionRows,
    certificateRows,
    rawCorrespondenceRows,
    rawConsentRows,
  ] = await Promise.all([
    scope.db
      .select({
        id: organisations.id,
        legalName: organisations.legalName,
        tradingName: organisations.tradingName,
      })
      .from(organisations)
      .where(eq(organisations.id, scope.organisationId))
      .limit(1),
    loadDeceasedNameWarning(),
    scope.db
      .select({
        id: evidence.id,
        fileName: evidence.fileName,
        status: evidence.status,
        classification: evidence.classification,
        containsDeceasedPerson: evidence.containsDeceasedPerson,
        sizeBytes: evidence.sizeBytes,
        receiptChannel: evidence.receiptChannel,
        receivedOn: evidence.receivedOn,
        createdAt: evidence.createdAt,
      })
      .from(evidence)
      .where(
        scope.where(
          evidence.organisationId,
          eq(evidence.applicationId, applicationId),
          isNull(evidence.deletedAt),
        ),
      )
      .orderBy(asc(evidence.createdAt)),
    scope.db
      .select({
        id: evidenceRequests.id,
        description: evidenceRequests.description,
        status: evidenceRequests.status,
        dueAt: evidenceRequests.dueAt,
        fulfilledAt: evidenceRequests.fulfilledAt,
        cancelledAt: evidenceRequests.cancelledAt,
        createdAt: evidenceRequests.createdAt,
      })
      .from(evidenceRequests)
      .where(
        scope.where(
          evidenceRequests.organisationId,
          eq(evidenceRequests.applicationId, applicationId),
        ),
      )
      .orderBy(asc(evidenceRequests.createdAt)),
    scope.db
      .select({
        id: formResponses.id,
        formTitle: forms.title,
        respondentName: formResponses.respondentName,
        respondentEmail: formResponses.respondentEmail,
        submittedAt: formResponses.submittedAt,
        answers: formResponses.answers,
        noticeAcknowledgedAt: formResponses.noticeAcknowledgedAt,
        noticeVersion: formResponses.noticeVersion,
      })
      .from(formResponses)
      .innerJoin(
        forms,
        and(
          eq(forms.id, formResponses.formId),
          eq(forms.organisationId, formResponses.organisationId),
        ),
      )
      .where(
        scope.where(
          formResponses.organisationId,
          eq(formResponses.applicationId, applicationId),
          isNull(formResponses.deletedAt),
        ),
      )
      .orderBy(desc(formResponses.submittedAt)),
    includeFamilyLinks
      ? scope.db
          .select({
            id: familyLinks.id,
            relationship: familyLinks.relationship,
            relativeName: familyLinks.relativeName,
            community: familyLinks.community,
            notes: familyLinks.notes,
            decisionNote: familyLinks.decisionNote,
            relativeDeceased: familyLinks.relativeDeceased,
            status: familyLinks.status,
            createdAt: familyLinks.createdAt,
          })
          .from(familyLinks)
          .where(
            scope.where(
              familyLinks.organisationId,
              eq(familyLinks.applicationId, applicationId),
              isNull(familyLinks.deletedAt),
            ),
          )
          .orderBy(asc(familyLinks.createdAt))
      : Promise.resolve(null),
    scope.db
      .select({
        id: decisions.id,
        status: decisions.status,
        finalOutcome: decisions.finalOutcome,
        rationale: decisions.rationale,
        finalisedAt: decisions.finalisedAt,
      })
      .from(decisions)
      .where(
        scope.where(
          decisions.organisationId,
          eq(decisions.applicationId, applicationId),
          eq(decisions.status, 'finalised'),
          isNull(decisions.deletedAt),
        ),
      )
      .orderBy(asc(decisions.finalisedAt)),
    scope.db
      .select({
        id: certificates.id,
        reference: certificates.reference,
        status: certificates.status,
        signedAt: certificates.signedAt,
        revokedAt: certificates.revokedAt,
        revokedReason: certificates.revokedReason,
        createdAt: certificates.createdAt,
      })
      .from(certificates)
      .where(
        scope.where(
          certificates.organisationId,
          eq(certificates.applicationId, applicationId),
          ne(certificates.status, 'draft'),
          isNull(certificates.deletedAt),
        ),
      )
      .orderBy(asc(certificates.createdAt)),
    scope.db
      .select({
        id: correspondenceItems.id,
        kind: correspondenceItems.kind,
        channel: correspondenceItems.channel,
        subjectTemplate: correspondenceItems.subjectTemplate,
        bodyTemplate: correspondenceItems.bodyTemplate,
        renderedSubject: correspondenceItems.renderedSubject,
        renderedBody: correspondenceItems.renderedBody,
        recipientName: correspondenceItems.recipientName,
        recipientEmail: correspondenceItems.recipientEmail,
        sentAt: correspondenceItems.sentAt,
      })
      .from(correspondenceItems)
      .where(
        scope.where(
          correspondenceItems.organisationId,
          eq(correspondenceItems.applicationId, applicationId),
          eq(correspondenceItems.status, 'sent'),
        ),
      )
      .orderBy(asc(correspondenceItems.sentAt)),
    application.applicantUserId || application.clientId
      ? scope.db
          .select({
            id: consentRecords.id,
            purpose: consentRecords.purpose,
            method: consentRecords.method,
            guardianRelationship: consentRecords.guardianRelationship,
            status: consentRecords.status,
            grantedAt: consentRecords.grantedAt,
            expiresAt: consentRecords.expiresAt,
            revokedAt: consentRecords.revokedAt,
            notes: consentRecords.notes,
            wordingVersion: consentRecords.wordingVersion,
            wordingSnapshot: consentRecords.wordingSnapshot,
          })
          .from(consentRecords)
          .where(
            scope.where(
              consentRecords.organisationId,
              application.applicantUserId && application.clientId
                ? or(
                    eq(consentRecords.subjectUserId, application.applicantUserId),
                    eq(consentRecords.clientId, application.clientId),
                  )
                : application.applicantUserId
                  ? eq(consentRecords.subjectUserId, application.applicantUserId)
                  : eq(consentRecords.clientId, application.clientId!),
            ),
          )
          .orderBy(asc(consentRecords.grantedAt))
      : Promise.resolve([]),
  ]);

  const [
    openedFormResponses,
    openedFamilyLinks,
    openedDecisions,
    openedCorrespondence,
    openedConsents,
  ] = await Promise.all([
    openFormResponses(scope.organisationId, rawFormResponseRows),
    rawFamilyRows
      ? openFamilyRows(scope.organisationId, rawFamilyRows)
      : Promise.resolve(null),
    openDecisionRows(scope.organisationId, rawDecisionRows),
    openCorrespondenceItemRows(scope.organisationId, rawCorrespondenceRows),
    openConsentRows(scope.organisationId, rawConsentRows),
  ]);

  let redactedDeceasedCount = 0;
  const projectedFamilyLinks: readonly SubjectBundleFamilyLink[] | null =
    openedFamilyLinks === null
      ? null
      : openedFamilyLinks.map((link) => {
          const shouldRedact = link.relativeDeceased && !includeDeceasedNames;
          if (shouldRedact) redactedDeceasedCount += 1;
          return {
            id: link.id,
            relationship: link.relationship,
            relativeName: shouldRedact
              ? DECEASED_RELATIVE_REDACTED_LABEL
              : link.relativeName,
            relativeNameRedacted: shouldRedact,
            community: link.community,
            relativeDeceased: link.relativeDeceased,
            status: link.status,
            createdAt: link.createdAt.toISOString(),
          };
        });

  const tablesCovered: string[] = [
    'applications',
    'application_status_history',
    'application_notes (shared only)',
    'evidence (metadata only)',
    'evidence_requests',
    'form_responses',
    ...(includeFamilyLinks ? ['family_links'] : []),
    'decisions (finalised only)',
    'certificates (issued/revoked only)',
    'correspondence_items (sent only)',
    ...(application.applicantUserId || application.clientId ? ['consent_records'] : []),
  ];

  const omittedSections: SubjectBundleOmittedSection[] = [
    {
      section: 'staffNotes',
      explanation:
        'Internal staff-only case notes are excluded from external APP 12 subject access bundles.',
    },
    {
      section: 'committeeDeliberations',
      explanation:
        'Individual committee member votes, conflict-of-interest declarations, and unfinalised proposals are excluded to protect third-party privacy under APP 12.3.',
    },
    {
      section: 'draftCorrespondenceAndCertificates',
      explanation:
        'Unsent internal correspondence drafts and draft certificates are excluded.',
    },
  ];

  if (!includeFamilyLinks) {
    omittedSections.push({
      section: 'familyLinks',
      explanation:
        'Genealogy records require family-link read permission (family-link:request or family-link:approve). Ask an authorised genealogy custodian if family-link records should accompany this release.',
    });
  } else if (redactedDeceasedCount > 0) {
    omittedSections.push({
      section: 'deceasedRelativeNames',
      explanation:
        'Names of deceased relatives were withheld by default for cultural safety. Re-export with deceased names included only when culturally appropriate and requested.',
    });
  }

  if (!application.applicantUserId && !application.clientId) {
    omittedSections.push({
      section: 'consentRecords',
      explanation:
        'No portal user account or client person record is linked to this application; any offline or paper consent records are held separately by the organisation.',
    });
  }

  const org = orgRows[0];
  const bundle: ApplicationSubjectBundle = {
    schemaVersion: '1.0',
    generatedAt: new Date().toISOString(),
    notice: {
      authority: 'APP 12 (Privacy Act 1988 (Cth))',
      statement:
        'This personal information bundle was compiled on request under Australian Privacy Principle 12. BlakPath is administrative software only: it never scores, ranks, predicts, infers, or decides Aboriginality. Every determination recorded here was made by authorised people in the organisation.',
      correctionAndComplaint:
        'Under APP 13 you may ask the organisation to correct inaccurate, out-of-date, incomplete, irrelevant, or misleading personal information, or to associate a correction statement with the record. If you are not satisfied with the response, you may complain to the Office of the Australian Information Commissioner (OAIC) at oaic.gov.au or on 1300 363 992.',
      deceasedNamesIncluded: includeDeceasedNames,
      deceasedWarning,
    },
    organisation: {
      id: org?.id ?? scope.organisationId,
      legalName: org?.legalName ?? 'Organisation',
      tradingName: org?.tradingName ?? null,
    },
    tablesCovered,
    omittedSections,
    application: {
      id: application.id,
      reference: application.reference,
      externalReference: application.externalReference ?? null,
      applicantName: application.applicantName,
      status: application.status,
      priority: application.priority,
      intake: application.intake,
      createdAt: application.createdAt.toISOString(),
      submittedAt: application.submittedAt?.toISOString() ?? null,
      decidedAt: application.decidedAt?.toISOString() ?? null,
      withdrawnAt: application.withdrawnAt?.toISOString() ?? null,
      withdrawnReason: application.withdrawnReason ?? null,
      closedAt: application.closedAt?.toISOString() ?? null,
      communicationsPaused: application.communicationsPausedAt != null,
      communicationsPausedAt: application.communicationsPausedAt?.toISOString() ?? null,
      communicationsPauseReason: application.communicationsPauseReason ?? null,
    },
    statusHistory: [...record.statusHistory].reverse().map((entry) => ({
      id: entry.id,
      fromStatus: entry.fromStatus,
      toStatus: entry.toStatus,
      action: entry.action,
      createdAt: entry.createdAt.toISOString(),
    })),
    sharedNotes: record.notes
      .filter((note) => note.visibility === 'shared')
      .map((note) => ({
        id: note.id,
        body: note.body,
        createdAt: note.createdAt.toISOString(),
      })),
    evidence: evidenceRows.map((item) => ({
      id: item.id,
      fileName: item.fileName,
      status: item.status,
      classification: item.classification,
      containsDeceasedPerson: item.containsDeceasedPerson,
      sizeBytes: item.sizeBytes,
      receiptChannel: item.receiptChannel,
      receivedOn: item.receivedOn,
      createdAt: item.createdAt.toISOString(),
    })),
    evidenceRequests: requestRows.map((request) => ({
      id: request.id,
      description: request.description,
      status: request.status,
      dueAt: request.dueAt?.toISOString() ?? null,
      fulfilledAt: request.fulfilledAt?.toISOString() ?? null,
      cancelledAt: request.cancelledAt?.toISOString() ?? null,
      createdAt: request.createdAt.toISOString(),
    })),
    formResponses: openedFormResponses.map((response) => ({
      id: response.id,
      formTitle: response.formTitle,
      respondentName: response.respondentName,
      respondentEmail: response.respondentEmail,
      submittedAt: response.submittedAt.toISOString(),
      answers: response.answers,
      noticeAcknowledgedAt: response.noticeAcknowledgedAt?.toISOString() ?? null,
      noticeVersion: response.noticeVersion,
    })),
    familyLinks: projectedFamilyLinks,
    decisions: openedDecisions.map((decision) => ({
      id: decision.id,
      status: decision.status,
      finalOutcome: decision.finalOutcome,
      rationale: decision.rationale,
      finalisedAt: decision.finalisedAt?.toISOString() ?? null,
    })),
    certificates: certificateRows.map((certificate) => ({
      id: certificate.id,
      reference: certificate.reference,
      status: certificate.status,
      signedAt: certificate.signedAt?.toISOString() ?? null,
      revokedAt: certificate.revokedAt?.toISOString() ?? null,
      revokedReason: certificate.revokedReason,
      createdAt: certificate.createdAt.toISOString(),
    })),
    sentCorrespondence: openedCorrespondence.map((item) => ({
      id: item.id,
      kind: item.kind,
      channel: item.channel,
      subject: item.renderedSubject ?? item.subjectTemplate,
      body: item.renderedBody,
      recipientName: item.recipientName,
      recipientEmail: item.recipientEmail,
      sentAt: item.sentAt?.toISOString() ?? null,
    })),
    consentRecords: openedConsents.map((consent) => ({
      id: consent.id,
      purpose: consent.purpose,
      method: consent.method,
      guardianRelationship: consent.guardianRelationship,
      status: consent.status,
      grantedAt: consent.grantedAt.toISOString(),
      expiresAt: consent.expiresAt?.toISOString() ?? null,
      revokedAt: consent.revokedAt?.toISOString() ?? null,
      notes: consent.notes,
      wordingVersion: consent.wordingVersion,
      wordingSnapshot: consent.wordingSnapshot,
    })),
  };

  // Audit the export with non-PII metadata only — never log applicant details.
  await recordAudit({
    action: 'export.downloaded',
    resourceType: 'export',
    resourceId: application.id,
    result: 'success',
    reason: 'subject_access.app12',
    after: {
      data: {
        kind: 'subject_access_bundle',
        format,
        deceasedUnredacted: includeDeceasedNames,
        includedFamilyLinks: includeFamilyLinks,
        tablesCovered: tablesCovered.join(', '),
      },
      allow: [
        'kind',
        'format',
        'deceasedUnredacted',
        'includedFamilyLinks',
        'tablesCovered',
      ],
    },
  });

  return bundle;
}
