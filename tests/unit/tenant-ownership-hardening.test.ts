import { beforeEach, describe, expect, it, vi } from 'vitest';
import { AuthorizationError } from '@/lib/permissions/errors';
import { runWithTenantContext } from '@/lib/tenancy/context';
import { ORG_ID, USER_ID, tenantContext } from './helpers/tenant';
import { script, scriptedDatabase, trackAudit } from './helpers/scripted-db';

const dbMock = vi.hoisted(() => ({
  db: null as Record<string, unknown> | null,
}));
const auditSpy = vi.hoisted(() => vi.fn());
const presignSpy = vi.hoisted(() => vi.fn());

vi.mock('@/db/tenant-db', () => {
  const scope = (organisationId: string) => ({
    organisationId,
    get db() {
      return dbMock.db;
    },
    where: (_col: unknown, ...extra: unknown[]) => extra,
    insertValues: <T extends Record<string, unknown>>(values: T) => ({
      ...values,
      organisationId,
    }),
    assertOwned: <T extends { organisationId: string }>(row: T | undefined) => {
      if (row && row.organisationId !== organisationId) {
        throw new Error('cross-tenant row');
      }
      return row;
    },
  });
  return {
    currentScope: () => scope(ORG_ID),
    scopeFor: (orgId: string) => scope(orgId),
  };
});

vi.mock('@/domains/audit/service', () => ({
  recordAudit: auditSpy,
}));

vi.mock('@/lib/storage/s3', () => ({
  EVIDENCE_BUCKET: 'evidence',
  QUARANTINE_BUCKET: 'quarantine',
  objectKey: (...parts: string[]) => parts.join('/'),
  presignUpload: presignSpy,
  presignDownload: vi.fn(),
  headObject: vi.fn(),
  getObjectStream: vi.fn(),
  deleteObject: vi.fn(),
  moveQuarantineToEvidence: vi.fn(),
  isMissingObject: () => false,
}));

vi.mock('@/lib/encryption/tenant-fields', () => ({
  openApplicationRows: async (_orgId: string, rows: unknown[]) => rows,
  openNoteRows: async (_orgId: string, rows: unknown[]) => rows,
  sealApplicationFields: async (_orgId: string, _id: string, fields: unknown) => fields,
  sealNoteBody: async (_orgId: string, _id: string, body: string) => body,
  openMeetingRows: async (_orgId: string, rows: unknown[]) => rows,
  openAttendanceRows: async (_orgId: string, rows: unknown[]) => rows,
  openConflictRows: async (_orgId: string, rows: unknown[]) => rows,
  sealAttendanceNote: async (_orgId: string, _id: string, note: string | null) => note,
  sealConflictReason: async (_orgId: string, _id: string, reason: string | null) =>
    reason,
  sealMeetingText: async (_orgId: string, _id: string, text: string | null) => text,
}));

import { createApplication } from '@/domains/applications';
import { requestUpload } from '@/domains/evidence';
import { declareConflict, removeAgendaItem } from '@/domains/meetings';
import { assignTask, createTask, updateTask } from '@/domains/tasks';

const OTHER_USER = '00000000-0000-4000-8000-000000000020';
const APP_ID = '00000000-0000-4000-8000-000000000101';
const TASK_ID = '00000000-0000-4000-8000-000000000150';
const MEETING_ID = '00000000-0000-4000-8000-000000000201';
const ITEM_ID = '00000000-0000-4000-8000-000000000202';
const REQUEST_ID = '00000000-0000-4000-8000-000000000301';

describe('tenant ownership hardening across domains', () => {
  beforeEach(() => {
    script.reset();
    dbMock.db = scriptedDatabase();
    auditSpy.mockReset();
    trackAudit(auditSpy);
    presignSpy.mockReset();
    presignSpy.mockResolvedValue({ url: 'https://upload.test', fields: {} });
  });

  it('refuses creating, updating, or assigning tasks to non-members or foreign applications', async () => {
    // createTask with non-member assignee
    script.results.push([]);
    await expect(
      runWithTenantContext(tenantContext(['application:assign']), () =>
        createTask({ title: 'Follow up', assigneeUserId: OTHER_USER }),
      ),
    ).rejects.toBeInstanceOf(AuthorizationError);
    expect(script.ops).toEqual(['select']);

    // createTask with foreign applicationId
    script.reset();
    script.results.push([]);
    await expect(
      runWithTenantContext(tenantContext(['application:assign']), () =>
        createTask({ title: 'Follow up', applicationId: APP_ID }),
      ),
    ).rejects.toBeInstanceOf(AuthorizationError);
    expect(script.ops).toEqual(['select']);

    // assignTask with non-member assignee
    script.reset();
    script.results.push([{ id: TASK_ID, organisationId: ORG_ID }], []);
    await expect(
      runWithTenantContext(tenantContext(['application:assign']), () =>
        assignTask(TASK_ID, { assigneeUserId: OTHER_USER }),
      ),
    ).rejects.toBeInstanceOf(AuthorizationError);
    expect(script.ops).toEqual(['select', 'select']);

    // updateTask rejects malformed task id before DB query
    script.reset();
    await expect(
      runWithTenantContext(tenantContext(['application:assign']), () =>
        updateTask('not-a-uuid', { title: 'Updated' }),
      ),
    ).rejects.toBeInstanceOf(AuthorizationError);
    expect(script.ops).toEqual([]);
  });

  it('refuses declareConflict for foreign applications or meetings and avoids auditing missing agenda deletes', async () => {
    // declareConflict: application not in tenant
    script.results.push([]);
    await expect(
      runWithTenantContext(tenantContext(['conflict:declare']), () =>
        declareConflict({ applicationId: APP_ID, reason: 'Kinship' }),
      ),
    ).rejects.toBeInstanceOf(AuthorizationError);
    expect(script.audits).toHaveLength(0);

    // declareConflict: owned app, foreign meeting
    script.reset();
    script.results.push([{ id: APP_ID, organisationId: ORG_ID }], []);
    await expect(
      runWithTenantContext(tenantContext(['conflict:declare']), () =>
        declareConflict({
          applicationId: APP_ID,
          meetingId: MEETING_ID,
          reason: 'Kinship',
        }),
      ),
    ).rejects.toBeInstanceOf(AuthorizationError);
    expect(script.audits).toHaveLength(0);

    // removeAgendaItem: missing item refuses without auditing success
    script.reset();
    script.results.push([]);
    await expect(
      runWithTenantContext(tenantContext(['meeting:agenda-manage']), () =>
        removeAgendaItem(ITEM_ID),
      ),
    ).rejects.toBeInstanceOf(AuthorizationError);
    expect(script.audits).toHaveLength(0);
  });

  it('refuses createApplication when linking a non-member applicantUserId', async () => {
    // assertActiveAssignee returns empty
    script.results.push([]);
    await expect(
      runWithTenantContext(tenantContext(['application:create']), () =>
        createApplication({
          applicantName: 'External Person',
          applicantUserId: OTHER_USER,
        }),
      ),
    ).rejects.toBeInstanceOf(AuthorizationError);
    expect(script.ops).toEqual(['select']);
    expect(script.audits).toHaveLength(0);
  });

  it('refuses evidence upload when fulfilsRequestId does not belong to the application', async () => {
    // 1. getApplication -> loadApplicationClaimOn
    // 2. activeAssigneeIds
    // 3. evidenceRequests ownership lookup -> empty
    script.results.push(
      [
        {
          id: APP_ID,
          organisationId: ORG_ID,
          applicantUserId: USER_ID,
          clientId: null,
          status: 'in_intake',
          versionText: '2026-10-01 00:00:00+00',
        },
      ],
      [],
      [],
    );

    await expect(
      runWithTenantContext(
        tenantContext(['application:read-own', 'evidence:upload-own']),
        () =>
          requestUpload(APP_ID, {
            fileName: 'birth-record.pdf',
            contentType: 'application/pdf',
            sizeBytes: 1024,
            fulfilsRequestId: REQUEST_ID,
          }),
      ),
    ).rejects.toBeInstanceOf(AuthorizationError);
    expect(presignSpy).not.toHaveBeenCalled();
  });
});
