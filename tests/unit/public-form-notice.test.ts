import { beforeEach, describe, expect, it, vi } from 'vitest';
import { AuthorizationError } from '@/lib/permissions/errors';
import { ORG_ID } from './helpers/tenant';
import { script, scriptedDatabase, trackAudit } from './helpers/scripted-db';

const dbMock = vi.hoisted(() => ({
  db: null as Record<string, unknown> | null,
}));
const auditSpy = vi.hoisted(() => vi.fn());
const consentMock = vi.hoisted(() => vi.fn());

vi.mock('@/db/client', () => ({
  get db() {
    return dbMock.db;
  },
}));

vi.mock('@/db/tenant-db', () => ({
  currentScope: () => ({
    organisationId: ORG_ID,
    get db() {
      return dbMock.db;
    },
    where: (_col: unknown, ...extra: unknown[]) => extra,
    insertValues: <T extends Record<string, unknown>>(values: T) => ({
      ...values,
      organisationId: ORG_ID,
    }),
    assertOwned: <T extends { organisationId: string }>(row: T | undefined) => row,
  }),
  scopeFor: (orgId: string) => ({
    organisationId: orgId,
    get db() {
      return dbMock.db;
    },
    where: (_col: unknown, ...extra: unknown[]) => extra,
    insertValues: <T extends Record<string, unknown>>(values: T) => ({
      ...values,
      organisationId: orgId,
    }),
    assertOwned: <T extends { organisationId: string }>(row: T | undefined) => row,
  }),
}));

vi.mock('@/domains/audit/service', () => ({
  recordAudit: auditSpy,
}));

vi.mock('@/domains/organisation-settings', () => ({
  readPublicConsentWording: consentMock,
}));

vi.mock('@/lib/encryption/tenant-fields', () => ({
  openFormDraft: vi.fn(async () => null),
  openFormResponses: vi.fn(async (_orgId: string, rows: unknown[]) => rows),
  sealFormDraft: vi.fn(),
  sealFormResponse: vi.fn(async (_orgId: string, _id: string, data: unknown) => data),
  sealInvitationToken: vi.fn(),
}));

import {
  FormNoticeStaleError,
  getPublicForm,
  hashConsentWording,
  submitPublicResponse,
} from '@/domains/forms/service';
import { errorResponse } from '@/lib/http/error-response';

const INVITATION = {
  id: '00000000-0000-4000-8000-000000000701',
  organisationId: ORG_ID,
  formId: '00000000-0000-4000-8000-000000000702',
  status: 'opened',
  expiresAt: null,
  recipientName: 'Alex',
  recipientEmail: 'alex@example.test',
  draftAnswers: null,
  draftExpiresAt: null,
};

const FORM = {
  id: '00000000-0000-4000-8000-000000000702',
  organisationId: ORG_ID,
  title: 'Community Info',
  description: null,
  status: 'published',
  deletedAt: null,
  applicationId: null,
  fields: [
    {
      id: '00000000-0000-4000-8000-000000000703',
      key: 'note',
      type: 'text',
      label: 'Note',
      required: true,
    },
  ],
};

const CONSENT = {
  title: 'APP 5 Collection Notice',
  version: '2026-12',
  body: 'We collect this information to support your application.',
};

beforeEach(() => {
  script.reset();
  dbMock.db = scriptedDatabase();
  auditSpy.mockReset();
  trackAudit(auditSpy);
  consentMock.mockReset();
});

describe('public form APP 5 collection notice acknowledgement (#40)', () => {
  it('returns the canonical SHA-256 hash alongside consent wording in getPublicForm', async () => {
    consentMock.mockResolvedValueOnce(CONSENT);
    script.results.push([INVITATION], [FORM], [{ status: 'active' }]);

    const publicForm = await getPublicForm('valid-token');
    expect(publicForm.consentWording).toEqual({
      title: CONSENT.title,
      version: CONSENT.version,
      body: CONSENT.body,
      sha256: hashConsentWording(CONSENT),
    });
  });

  it('rejects submission when organisation consent wording is published but not acknowledged or stale', async () => {
    consentMock.mockResolvedValue(CONSENT);

    // Missing acknowledgement
    script.results.push([INVITATION], [FORM], [{ status: 'active' }]);
    await expect(
      submitPublicResponse('valid-token', { note: 'Hello' }),
    ).rejects.toBeInstanceOf(AuthorizationError);
    expect(script.writes).toEqual([]);

    // Stale/mismatched SHA-256 hash raises distinct FormNoticeStaleError (HTTP 409)
    script.reset();
    script.results.push([INVITATION], [FORM], [{ status: 'active' }]);
    await expect(
      submitPublicResponse('valid-token', { note: 'Hello' }, undefined, {
        acknowledged: true,
        version: CONSENT.version,
        sha256: '0'.repeat(64),
      }),
    ).rejects.toBeInstanceOf(FormNoticeStaleError);
    expect(script.writes).toEqual([]);

    const staleResponse = errorResponse(new FormNoticeStaleError());
    expect(staleResponse.status).toBe(409);
    await expect(staleResponse.json()).resolves.toMatchObject({
      code: 'STALE_PRIVACY_NOTICE',
    });
  });

  it('records notice version, SHA-256 hash, and timestamp on formResponses and audit when acknowledged', async () => {
    consentMock.mockResolvedValueOnce(CONSENT);
    const expectedHash = hashConsentWording(CONSENT);
    script.results.push(
      [INVITATION],
      [FORM],
      [{ status: 'active' }],
      [{ id: INVITATION.id }], // claim invitation
      [], // insert formResponses
    );

    const result = await submitPublicResponse(
      'valid-token',
      { note: 'Hello' },
      '203.0.113.9',
      {
        acknowledged: true,
        version: CONSENT.version,
        sha256: expectedHash,
      },
    );
    expect(result).toEqual({ ok: true });

    const insertedResponse = script.writes.find((w) => w.op === 'values')
      ?.payload as Record<string, unknown>;
    expect(insertedResponse?.noticeVersion).toBe('2026-12');
    expect(insertedResponse?.noticeSha256).toBe(expectedHash);
    expect(insertedResponse?.noticeAcknowledgedAt).toBeInstanceOf(Date);
    expect(auditSpy).toHaveBeenCalledWith(
      expect.objectContaining({
        action: 'form.response_submitted',
        after: {
          data: { noticeVersion: '2026-12', noticeSha256: expectedHash },
          allow: ['noticeVersion', 'noticeSha256'],
        },
      }),
      expect.anything(),
    );
    expect(script.audits[0]?.inTransaction).toBe(true);
  });
});
