import { createRequire } from 'node:module';
import { pathToFileURL } from 'node:url';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import {
  getDocument,
  GlobalWorkerOptions,
  type PDFPageProxy,
} from 'pdfjs-dist/legacy/build/pdf.mjs';
import { permissionsForRole, type SystemRoleSlug } from '@/lib/permissions/roles';
import { AuthorizationError } from '@/lib/permissions/errors';
import type { TenantContext } from '@/lib/tenancy/context';

const mocks = vi.hoisted(() => {
  const selectResults: unknown[][] = [];
  const selectSpy = vi.fn(() => {
    const rows = selectResults.shift() ?? [];
    const chain = {
      from: () => chain,
      innerJoin: () => chain,
      where: () => chain,
      orderBy: () => chain,
      limit: () => Promise.resolve(rows),
      then: (
        onFulfilled: (v: unknown) => unknown,
        onRejected?: (e: unknown) => unknown,
      ) => Promise.resolve(rows).then(onFulfilled, onRejected),
    };
    return chain;
  });

  return {
    selectResults,
    selectSpy,
    ctx: null as TenantContext | null,
    getApplicationCaseRecord: vi.fn(),
    loadDeceasedNameWarning: vi.fn(),
    recordAudit: vi.fn(),
    requireRecentAuth: vi.fn(),
    withRequestTenant: vi.fn((fn: () => Promise<unknown>) => fn()),
  };
});

vi.mock('@/lib/tenancy/context', () => ({
  requireTenantContext: () => {
    if (!mocks.ctx) throw new Error('missing ctx');
    return mocks.ctx;
  },
}));

vi.mock('@/db/tenant-db', () => ({
  currentScope: () => ({
    organisationId: mocks.ctx!.organisationId,
    db: { select: mocks.selectSpy },
    where: (...parts: unknown[]) => parts,
  }),
}));

vi.mock('@/domains/applications/service', () => ({
  getApplicationCaseRecord: (...args: unknown[]) =>
    mocks.getApplicationCaseRecord(...args),
}));

vi.mock('@/domains/family-links', async () => {
  const actual = (await vi.importActual('@/domains/family-links')) as Record<
    string,
    unknown
  >;
  return {
    ...actual,
    loadDeceasedNameWarning: () => mocks.loadDeceasedNameWarning(),
  };
});

vi.mock('@/domains/audit/service', () => ({
  recordAudit: (...args: unknown[]) => mocks.recordAudit(...args),
}));

vi.mock('@/lib/encryption/tenant-fields', () => ({
  openFormResponses: (_orgId: string, rows: unknown[]) => Promise.resolve(rows),
  openFamilyRows: (_orgId: string, rows: unknown[]) => Promise.resolve(rows),
  openDecisionRows: (_orgId: string, rows: unknown[]) => Promise.resolve(rows),
  openCorrespondenceItemRows: (_orgId: string, rows: unknown[]) => Promise.resolve(rows),
  openConsentRows: (_orgId: string, rows: unknown[]) => Promise.resolve(rows),
}));

vi.mock('@/lib/auth/session', async () => {
  const actual = (await vi.importActual('@/lib/auth/session')) as Record<string, unknown>;
  return {
    ...actual,
    requireRecentAuth: (...args: unknown[]) => mocks.requireRecentAuth(...args),
  };
});

vi.mock('@/lib/http/tenant-route', () => ({
  withRequestTenant: (fn: () => Promise<unknown>) => mocks.withRequestTenant(fn),
}));

import {
  BUNDLE_MARGIN_PT,
  DECEASED_RELATIVE_REDACTED_LABEL,
  buildApplicationSubjectBundle,
  renderSubjectBundlePdf,
  subjectBundleFilename,
} from '@/domains/applications';
import { GET as getSubjectBundleRoute } from '@/app/api/applications/[id]/subject-bundle/route';

const ORG_ID = '00000000-0000-4000-8000-000000000010';
const APP_ID = '00000000-0000-4000-8000-000000000101';
const USER_ID = '00000000-0000-4000-8000-000000000201';
const APPLICANT_USER_ID = '00000000-0000-4000-8000-000000000301';

const require = createRequire(import.meta.url);
GlobalWorkerOptions.workerSrc = pathToFileURL(
  require.resolve('pdfjs-dist/legacy/build/pdf.worker.mjs'),
).href;

interface TextRun {
  str: string;
  x: number;
  y: number;
  width: number;
}

function isTextItem(
  item: unknown,
): item is { str: string; width: number; transform: number[] } {
  if (typeof item !== 'object' || item === null) return false;
  if (!('str' in item) || !('width' in item) || !('transform' in item)) return false;
  return (
    typeof item.str === 'string' &&
    typeof item.width === 'number' &&
    Array.isArray(item.transform)
  );
}

async function readPdfPages(
  pdf: Buffer,
): Promise<Array<{ width: number; runs: TextRun[]; text: string }>> {
  const doc = await getDocument({
    data: new Uint8Array(pdf),
    disableFontFace: true,
    isEvalSupported: false,
    useSystemFonts: false,
    verbosity: 0,
  }).promise;
  const pages: Array<{ width: number; runs: TextRun[]; text: string }> = [];
  for (let i = 1; i <= doc.numPages; i += 1) {
    const page: PDFPageProxy = await doc.getPage(i);
    const width = page.getViewport({ scale: 1 }).width;
    const content = await page.getTextContent();
    const runs: TextRun[] = [];
    for (const item of content.items) {
      if (!isTextItem(item) || item.str.length === 0) continue;
      const x = item.transform[4];
      const y = item.transform[5];
      if (x === undefined || y === undefined) continue;
      runs.push({ str: item.str, x, y, width: item.width });
    }
    pages.push({
      width,
      runs,
      text: runs
        .map((run) => run.str)
        .join(' ')
        .replace(/\s+/g, ' '),
    });
  }
  return pages;
}

function makeCtx(role: SystemRoleSlug): TenantContext {
  return {
    organisationId: ORG_ID,
    userId: USER_ID,
    membershipId: '00000000-0000-4000-8000-000000000401',
    roles: [role],
    permissions: new Set(permissionsForRole(role)),
    sessionId: 'sess-subject-bundle',
    requestId: 'req-subject-bundle',
    correlationId: 'corr-subject-bundle',
  };
}

function sampleCaseRecord() {
  return {
    application: {
      id: APP_ID,
      organisationId: ORG_ID,
      reference: 'APP-2026-YOL001',
      externalReference: 'REG-2026-44',
      applicantName: 'Ŋarritj Djalu',
      applicantUserId: APPLICANT_USER_ID,
      status: 'decided',
      priority: 'normal',
      intake: {
        community: 'Galiwin’ku',
        contactMethod: 'post',
      },
      createdAt: new Date('2026-09-01T00:00:00.000Z'),
      submittedAt: new Date('2026-09-02T00:00:00.000Z'),
      decidedAt: new Date('2026-09-20T00:00:00.000Z'),
      withdrawnAt: null,
      withdrawnReason: null,
      closedAt: null,
      communicationsPausedAt: new Date('2026-09-25T00:00:00.000Z'),
      communicationsPauseReason: 'sorry_business',
    },
    assigneeUserIds: [USER_ID],
    assignments: [],
    statusHistory: [
      {
        id: 'hist-2',
        fromStatus: 'in_review',
        toStatus: 'decided',
        action: 'record_decision',
        note: 'INTERNAL STAFF TRANSITION COMMENT — DO NOT EXPORT',
        createdAt: new Date('2026-09-20T00:00:00.000Z'),
      },
      {
        id: 'hist-1',
        fromStatus: null,
        toStatus: 'draft',
        action: 'create',
        note: null,
        createdAt: new Date('2026-09-01T00:00:00.000Z'),
      },
    ],
    notes: [
      {
        id: 'note-staff',
        body: 'STAFF ONLY INTERNAL NOTE — NEVER INCLUDE',
        visibility: 'staff',
        createdAt: new Date('2026-09-05T00:00:00.000Z'),
      },
      {
        id: 'note-shared',
        body: 'Applicant confirmed preferred postal address in Galiwin’ku.',
        visibility: 'shared',
        createdAt: new Date('2026-09-06T00:00:00.000Z'),
      },
    ],
  };
}

function queueStandardSelects(includeFamilyLinks: boolean) {
  mocks.selectResults.length = 0;
  // 1. organisations
  mocks.selectResults.push([
    {
      id: ORG_ID,
      legalName: 'Yolŋu Region Aboriginal Corporation',
      tradingName: 'Yolŋu Council',
    },
  ]);
  // 2. evidence
  mocks.selectResults.push([
    {
      id: 'ev-1',
      fileName: 'family-photo-archive.pdf',
      status: 'clean',
      classification: 'community_record',
      containsDeceasedPerson: true,
      sizeBytes: 4096,
      receiptChannel: 'in_person',
      receivedOn: '2026-09-03',
      createdAt: new Date('2026-09-03T01:00:00.000Z'),
    },
  ]);
  // 3. evidenceRequests
  mocks.selectResults.push([
    {
      id: 'req-1',
      description: 'Copy of birth extract if available',
      status: 'fulfilled',
      dueAt: new Date('2026-09-10T00:00:00.000Z'),
      fulfilledAt: new Date('2026-09-08T00:00:00.000Z'),
      cancelledAt: null,
      createdAt: new Date('2026-09-04T00:00:00.000Z'),
    },
  ]);
  // 4. formResponses
  mocks.selectResults.push([
    {
      id: 'resp-1',
      formTitle: 'Community Intake Form',
      respondentName: 'Ŋarritj Djalu',
      respondentEmail: 'applicant@example.test',
      submittedAt: new Date('2026-09-02T02:00:00.000Z'),
      answers: { country: 'East Arnhem', language: 'Yolŋu Matha' },
      noticeAcknowledgedAt: new Date('2026-09-02T01:59:00.000Z'),
      noticeVersion: 'v2',
    },
  ]);
  // 5. familyLinks (ONLY queued when actor has genealogy access!)
  if (includeFamilyLinks) {
    mocks.selectResults.push([
      {
        id: 'fam-1',
        relationship: 'grandmother',
        relativeName: 'Aunty Deceased Elder',
        community: 'Galiwin’ku',
        notes: 'INTERNAL RESEARCHER NOTE — DO NOT EXPORT',
        decisionNote: 'INTERNAL DECIDER NOTE — DO NOT EXPORT',
        relativeDeceased: true,
        status: 'approved',
        createdAt: new Date('2026-09-07T00:00:00.000Z'),
      },
      {
        id: 'fam-2',
        relationship: 'uncle',
        relativeName: 'Uncle Living Relative',
        community: 'Nhulunbuy',
        notes: 'INTERNAL LIVING NOTE — DO NOT EXPORT',
        decisionNote: null,
        relativeDeceased: false,
        status: 'approved',
        createdAt: new Date('2026-09-08T00:00:00.000Z'),
      },
    ]);
  }
  // 6. decisions (finalised only)
  mocks.selectResults.push([
    {
      id: 'dec-1',
      status: 'finalised',
      finalOutcome: 'confirmed',
      rationale: 'Committee confirmed community connection at September meeting.',
      finalisedAt: new Date('2026-09-20T00:00:00.000Z'),
    },
  ]);
  // 7. certificates (issued/revoked only)
  mocks.selectResults.push([
    {
      id: 'cert-1',
      reference: 'CERT-2026-0001',
      status: 'signed',
      signedAt: new Date('2026-09-21T00:00:00.000Z'),
      revokedAt: null,
      revokedReason: null,
      createdAt: new Date('2026-09-21T00:00:00.000Z'),
    },
  ]);
  // 8. correspondenceItems (sent only)
  mocks.selectResults.push([
    {
      id: 'corr-1',
      kind: 'outcome_confirmed',
      channel: 'post',
      subjectTemplate: 'Confirmation outcome',
      bodyTemplate: 'Template body',
      renderedSubject: 'Confirmation letter for Ŋarritj Djalu',
      renderedBody:
        'Dear Ŋarritj, your Confirmation of Aboriginality certificate is ready.',
      recipientName: 'Ŋarritj Djalu',
      recipientEmail: null,
      sentAt: new Date('2026-09-22T00:00:00.000Z'),
    },
  ]);
  // 9. consentRecords
  mocks.selectResults.push([
    {
      id: 'con-1',
      purpose: 'evidence-handling',
      method: 'verbal_witnessed',
      guardianRelationship: null,
      status: 'granted',
      grantedAt: new Date('2026-09-01T00:00:00.000Z'),
      expiresAt: null,
      revokedAt: null,
      notes: 'Verbal consent confirmed at intake.',
      wordingVersion: '2026-12',
      wordingSnapshot: null,
    },
  ]);
}

beforeEach(() => {
  mocks.selectResults.length = 0;
  mocks.selectSpy.mockClear();
  mocks.getApplicationCaseRecord.mockReset();
  mocks.loadDeceasedNameWarning.mockReset();
  mocks.recordAudit.mockReset();
  mocks.requireRecentAuth.mockReset();
  mocks.withRequestTenant.mockClear();

  mocks.getApplicationCaseRecord.mockResolvedValue(sampleCaseRecord());
  mocks.loadDeceasedNameWarning.mockResolvedValue(
    'Aboriginal and Torres Strait Islander readers are advised that this bundle may reference people who have passed away.',
  );
  mocks.recordAudit.mockResolvedValue(undefined);
  mocks.requireRecentAuth.mockResolvedValue(undefined);
});

describe('APP 12 Subject Access Bundle service', () => {
  it('refuses roles without release/export permission or staff case read', async () => {
    for (const role of [
      'applicant',
      'organisation-admin',
      'committee-member',
      'genealogy-officer',
    ] as const) {
      mocks.ctx = makeCtx(role);
      await expect(buildApplicationSubjectBundle(APP_ID)).rejects.toBeInstanceOf(
        AuthorizationError,
      );
    }
    expect(mocks.getApplicationCaseRecord).not.toHaveBeenCalled();
  });

  it('refuses malformed non-UUID application ids before hitting the database', async () => {
    mocks.ctx = makeCtx('records-officer');
    await expect(buildApplicationSubjectBundle('not-a-uuid')).rejects.toBeInstanceOf(
      AuthorizationError,
    );
    expect(mocks.getApplicationCaseRecord).not.toHaveBeenCalled();
    expect(mocks.selectSpy).not.toHaveBeenCalled();
  });

  it('excludes staff-only notes, transition comments, and genealogy when exported by records-officer', async () => {
    mocks.ctx = makeCtx('records-officer');
    queueStandardSelects(false);

    const bundle = await buildApplicationSubjectBundle(APP_ID, { format: 'json' });
    const serialized = JSON.stringify(bundle);

    expect(bundle.schemaVersion).toBe('1.0');
    expect(bundle.application.applicantName).toBe('Ŋarritj Djalu');
    expect(bundle.sharedNotes).toHaveLength(1);
    expect(bundle.sharedNotes[0]!.body).toContain('preferred postal address');
    expect(bundle.statusHistory.map((s) => s.toStatus)).toEqual(['draft', 'decided']);
    expect(bundle.familyLinks).toBeNull();
    expect(bundle.tablesCovered).not.toContain('family_links');
    expect(bundle.omittedSections.map((s) => s.section)).toContain('familyLinks');
    expect(bundle.notice.statement).toMatch(/never scores, ranks, predicts/i);
    expect(bundle.notice.correctionAndComplaint).toMatch(/APP 13/i);
    expect(bundle.notice.correctionAndComplaint).toMatch(/OAIC/i);

    // Zero internal staff notes or transition comments leak into the bundle.
    expect(serialized).not.toContain('STAFF ONLY INTERNAL NOTE');
    expect(serialized).not.toContain('INTERNAL STAFF TRANSITION COMMENT');

    // Audit records non-PII metadata only.
    expect(mocks.recordAudit).toHaveBeenCalledTimes(1);
    const auditCall = mocks.recordAudit.mock.calls[0]?.[0] as {
      action: string;
      resourceType: string;
      resourceId: string;
      after?: { data: Record<string, unknown> };
    };
    expect(auditCall.action).toBe('export.downloaded');
    expect(auditCall.resourceType).toBe('export');
    expect(auditCall.resourceId).toBe(APP_ID);
    const auditText = JSON.stringify(auditCall);
    expect(auditText).not.toContain('Ŋarritj');
    expect(auditText).not.toContain('Galiwin');
  });

  it('redacts deceased relative names by default for genealogy-authorised staff and excludes research notes', async () => {
    mocks.ctx = makeCtx('case-officer');
    queueStandardSelects(true);

    const bundle = await buildApplicationSubjectBundle(APP_ID);
    const serialized = JSON.stringify(bundle);

    expect(bundle.familyLinks).toHaveLength(2);
    expect(bundle.familyLinks![0]).toMatchObject({
      relationship: 'grandmother',
      relativeName: DECEASED_RELATIVE_REDACTED_LABEL,
      relativeNameRedacted: true,
      relativeDeceased: true,
    });
    expect(bundle.familyLinks![1]).toMatchObject({
      relationship: 'uncle',
      relativeName: 'Uncle Living Relative',
      relativeNameRedacted: false,
      relativeDeceased: false,
    });
    expect(bundle.notice.deceasedNamesIncluded).toBe(false);
    expect(bundle.omittedSections.map((s) => s.section)).toContain(
      'deceasedRelativeNames',
    );
    expect(serialized).not.toContain('Aunty Deceased Elder');
    expect(serialized).not.toContain('INTERNAL RESEARCHER NOTE');
    expect(serialized).not.toContain('INTERNAL DECIDER NOTE');
  });

  it('includes deceased relative names only when explicitly opted in by a genealogy-authorised role', async () => {
    mocks.ctx = makeCtx('case-officer');
    queueStandardSelects(true);

    const bundle = await buildApplicationSubjectBundle(APP_ID, {
      includeDeceasedNames: true,
    });

    expect(bundle.notice.deceasedNamesIncluded).toBe(true);
    expect(bundle.familyLinks![0]).toMatchObject({
      relativeName: 'Aunty Deceased Elder',
      relativeNameRedacted: false,
    });
    expect(bundle.omittedSections.map((s) => s.section)).not.toContain(
      'deceasedRelativeNames',
    );
  });

  it('sanitises attachment filenames safely', () => {
    expect(subjectBundleFilename('APP-2026-0001', 'pdf')).toBe(
      'subject-access-APP-2026-0001.pdf',
    );
    expect(subjectBundleFilename('APP/2026 "evil"\r\n', 'json')).toBe(
      'subject-access-APP_2026__evil___.json',
    );
  });
});

describe('APP 12 Subject Access Bundle PDF rendering', () => {
  it('renders Unicode Aboriginal names, cultural notices, and stays strictly inside A4 margins', async () => {
    mocks.ctx = makeCtx('case-officer');
    queueStandardSelects(true);
    const bundle = await buildApplicationSubjectBundle(APP_ID, { format: 'pdf' });

    const pdf = await renderSubjectBundlePdf(bundle);
    expect(pdf.subarray(0, 5).toString('ascii')).toBe('%PDF-');

    const pages = await readPdfPages(pdf);
    expect(pages.length).toBeGreaterThanOrEqual(1);

    const allText = pages.map((p) => p.text).join('\n');
    expect(allText).toContain('Yolŋu');
    expect(allText).toContain('Ŋarritj Djalu');
    expect(allText).toContain('Galiwin’ku');
    expect(allText).toContain(
      'never scores, ranks, predicts, infers, or decides Aboriginality',
    );
    expect(allText).toContain('Sorry Business');
    expect(allText).toContain('WARNING: may contain deceased person');
    expect(allText).toContain(DECEASED_RELATIVE_REDACTED_LABEL);
    expect(allText).not.toContain('Aunty Deceased Elder');
    expect(allText).not.toContain('STAFF ONLY INTERNAL NOTE');
    expect(pages[0]!.text).toContain(`Page 1 of ${pages.length}`);
    expect(pages.at(-1)!.text).toContain(`Page ${pages.length} of ${pages.length}`);

    for (const page of pages) {
      for (const run of page.runs) {
        expect(run.x).toBeGreaterThanOrEqual(BUNDLE_MARGIN_PT - 0.5);
        expect(run.x + run.width).toBeLessThanOrEqual(
          page.width - BUNDLE_MARGIN_PT + 0.5,
        );
      }
    }
  });
});

describe('GET /api/applications/[id]/subject-bundle route', () => {
  it('rejects unsupported formats with HTTP 400 after step-up', async () => {
    mocks.ctx = makeCtx('records-officer');
    const response = await getSubjectBundleRoute(
      new Request(
        `http://localhost/api/applications/${APP_ID}/subject-bundle?format=xml`,
      ) as never,
      { params: Promise.resolve({ id: APP_ID }) },
    );
    expect(response.status).toBe(400);
    expect(mocks.requireRecentAuth).toHaveBeenCalledTimes(1);
    expect(mocks.withRequestTenant).not.toHaveBeenCalled();
  });

  it('returns a JSON attachment with no-store cache headers by default', async () => {
    mocks.ctx = makeCtx('records-officer');
    queueStandardSelects(false);

    const response = await getSubjectBundleRoute(
      new Request(`http://localhost/api/applications/${APP_ID}/subject-bundle`) as never,
      { params: Promise.resolve({ id: APP_ID }) },
    );

    expect(response.status).toBe(200);
    expect(response.headers.get('Content-Type')).toBe('application/json; charset=utf-8');
    expect(response.headers.get('Content-Disposition')).toBe(
      'attachment; filename="subject-access-APP-2026-YOL001.json"',
    );
    expect(response.headers.get('Cache-Control')).toBe('no-store');
    expect(response.headers.get('X-Content-Type-Options')).toBe('nosniff');
    const body = (await response.json()) as { application: { reference: string } };
    expect(body.application.reference).toBe('APP-2026-YOL001');
  });

  it('returns a PDF attachment when ?format=pdf is requested', async () => {
    mocks.ctx = makeCtx('case-officer');
    queueStandardSelects(true);

    const response = await getSubjectBundleRoute(
      new Request(
        `http://localhost/api/applications/${APP_ID}/subject-bundle?format=pdf&includeDeceasedNames=true`,
      ) as never,
      { params: Promise.resolve({ id: APP_ID }) },
    );

    expect(response.status).toBe(200);
    expect(response.headers.get('Content-Type')).toBe('application/pdf');
    expect(response.headers.get('Content-Disposition')).toBe(
      'attachment; filename="subject-access-APP-2026-YOL001.pdf"',
    );
    expect(response.headers.get('Cache-Control')).toBe('no-store');
    const bytes = Buffer.from(await response.arrayBuffer());
    expect(bytes.subarray(0, 5).toString('ascii')).toBe('%PDF-');
  });
});
