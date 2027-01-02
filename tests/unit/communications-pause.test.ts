import { beforeEach, describe, expect, it, vi } from 'vitest';
import { AuthorizationError } from '@/lib/permissions/errors';
import { runWithTenantContext } from '@/lib/tenancy/context';
import { sendBlock } from '@/domains/correspondence/compose';
import { CorrespondenceError } from '@/domains/correspondence/errors';
import {
  COMMUNICATION_PAUSE_LABELS,
  communicationPauseLabel,
} from '@/domains/applications/communications-pause';
import { ORG_ID, USER_ID, tenantContext } from './helpers/tenant';
import { script, scriptedDatabase, trackAudit } from './helpers/scripted-db';

const dbMock = vi.hoisted(() => ({
  db: null as Record<string, unknown> | null,
}));

const auditSpy = vi.hoisted(() => vi.fn());
const openApplicationRowsSpy = vi.hoisted(() => vi.fn());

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

vi.mock('@/lib/encryption/tenant-fields', () => ({
  openApplicationRows: openApplicationRowsSpy,
  openNoteRows: async (_orgId: string, rows: unknown[]) => rows,
  sealApplicationFields: async (_orgId: string, _id: string, fields: unknown) => fields,
  sealNoteBody: async (_orgId: string, _id: string, body: string) => body,
}));

import {
  pauseApplicationCommunications,
  resumeApplicationCommunications,
} from '@/domains/applications/service';

const APP_ID = '00000000-0000-4000-8000-000000000101';

function makePauseRow(overrides: Record<string, unknown> = {}) {
  return {
    id: APP_ID,
    applicantUserId: null,
    clientId: null,
    communicationsPausedAt: null,
    communicationsPausedByUserId: null,
    communicationsPauseReason: null,
    ...overrides,
  };
}

beforeEach(() => {
  script.reset();
  dbMock.db = scriptedDatabase();
  auditSpy.mockReset();
  openApplicationRowsSpy.mockReset();
  trackAudit(auditSpy);
});

describe('Sorry Business communication pause', () => {
  it('formats closed coded pause reasons cleanly', () => {
    expect(communicationPauseLabel('sorry_business')).toBe(
      COMMUNICATION_PAUSE_LABELS.sorry_business,
    );
    expect(communicationPauseLabel('family_request')).toBe('Family or community request');
    expect(communicationPauseLabel(null)).toBe('Sorry Business or cultural pause');
  });

  it('blocks callers without application:update-intake or application:assign', async () => {
    await expect(
      runWithTenantContext(tenantContext(['application:read-any']), () =>
        pauseApplicationCommunications(APP_ID, { reason: 'sorry_business' }),
      ),
    ).rejects.toBeInstanceOf(AuthorizationError);
    expect(script.ops).toEqual([]);
  });

  it('pauses outbound communications with a non-PII DTO, transactional audit, and no-op handling', async () => {
    const pausedAt = new Date('2026-11-01T00:00:00.000Z');
    script.results.push(
      [makePauseRow()],
      [
        makePauseRow({
          communicationsPausedAt: pausedAt,
          communicationsPausedByUserId: USER_ID,
          communicationsPauseReason: 'sorry_business',
        }),
      ],
    );

    const paused = await runWithTenantContext(
      tenantContext(['application:read-any', 'application:update-intake']),
      () => pauseApplicationCommunications(APP_ID, { reason: 'sorry_business' }),
    );
    expect(paused).toEqual({
      id: APP_ID,
      communicationsPausedAt: pausedAt,
      communicationsPausedByUserId: USER_ID,
      communicationsPauseReason: 'sorry_business',
    });
    expect(openApplicationRowsSpy).not.toHaveBeenCalled();
    expect(script.audits).toHaveLength(1);
    expect(script.audits[0]?.action).toBe('application.updated');
    expect(script.audits[0]?.inTransaction).toBe(true);

    // Repeating with the same reason is a clean no-op with no extra audit and no PII disclosure.
    script.reset();
    script.results.push([
      makePauseRow({
        communicationsPausedAt: pausedAt,
        communicationsPausedByUserId: USER_ID,
        communicationsPauseReason: 'sorry_business',
      }),
    ]);
    const repeated = await runWithTenantContext(
      tenantContext(['application:read-any', 'application:assign']),
      () => pauseApplicationCommunications(APP_ID, { reason: 'sorry_business' }),
    );
    expect(repeated).toEqual({
      id: APP_ID,
      communicationsPausedAt: pausedAt,
      communicationsPausedByUserId: USER_ID,
      communicationsPauseReason: 'sorry_business',
    });
    expect(openApplicationRowsSpy).not.toHaveBeenCalled();
    expect(script.ops).toEqual(['select']);
    expect(script.audits).toHaveLength(0);
  });

  it('resumes paused communications with transactional audit and ignores already-active cases', async () => {
    const pausedAt = new Date('2026-11-01T00:00:00.000Z');
    script.results.push(
      [
        makePauseRow({
          communicationsPausedAt: pausedAt,
          communicationsPausedByUserId: USER_ID,
          communicationsPauseReason: 'sorry_business',
        }),
      ],
      [makePauseRow()],
    );

    const resumed = await runWithTenantContext(
      tenantContext(['application:read-any', 'application:update-intake']),
      () => resumeApplicationCommunications(APP_ID),
    );
    expect(resumed).toEqual({
      id: APP_ID,
      communicationsPausedAt: null,
      communicationsPausedByUserId: null,
      communicationsPauseReason: null,
    });
    expect(openApplicationRowsSpy).not.toHaveBeenCalled();
    expect(script.audits).toHaveLength(1);
    expect(script.audits[0]?.action).toBe('application.updated');
    expect(script.audits[0]?.inTransaction).toBe(true);

    // Already active -> no write, no audit
    script.reset();
    script.results.push([makePauseRow()]);
    const alreadyActive = await runWithTenantContext(
      tenantContext(['application:read-any', 'application:update-intake']),
      () => resumeApplicationCommunications(APP_ID),
    );
    expect(alreadyActive.communicationsPausedAt).toBeNull();
    expect(script.ops).toEqual(['select']);
    expect(script.audits).toHaveLength(0);
  });

  it('refuses an unassigned case officer from pausing or resuming without decrypting PII', async () => {
    script.results.push(
      [makePauseRow()], // application row (clientId null -> skips client team query)
      [], // active assignees
    );
    await expect(
      runWithTenantContext(
        tenantContext(['application:read-assigned', 'application:update-intake']),
        () => pauseApplicationCommunications(APP_ID, { reason: 'sorry_business' }),
      ),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
    expect(openApplicationRowsSpy).not.toHaveBeenCalled();
    expect(script.audits).toHaveLength(0);

    script.reset();
    script.results.push(
      [
        makePauseRow({
          communicationsPausedAt: new Date('2026-11-01T00:00:00.000Z'),
          communicationsPausedByUserId: USER_ID,
          communicationsPauseReason: 'sorry_business',
        }),
      ],
      [], // active assignees
    );
    await expect(
      runWithTenantContext(
        tenantContext(['application:read-assigned', 'application:update-intake']),
        () => resumeApplicationCommunications(APP_ID),
      ),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
    expect(openApplicationRowsSpy).not.toHaveBeenCalled();
    expect(script.audits).toHaveLength(0);
  });

  it('allows an assigned case officer to pause communications without decrypting PII', async () => {
    const pausedAt = new Date('2026-11-01T00:00:00.000Z');
    script.results.push(
      [makePauseRow()],
      [{ assigneeUserId: USER_ID }], // active assignees
      [
        makePauseRow({
          communicationsPausedAt: pausedAt,
          communicationsPausedByUserId: USER_ID,
          communicationsPauseReason: 'family_request',
        }),
      ],
    );
    const paused = await runWithTenantContext(
      tenantContext(['application:read-assigned', 'application:update-intake']),
      () => pauseApplicationCommunications(APP_ID, { reason: 'family_request' }),
    );
    expect(paused.communicationsPauseReason).toBe('family_request');
    expect(openApplicationRowsSpy).not.toHaveBeenCalled();
    expect(script.audits).toHaveLength(1);
  });

  it('blocks sending correspondence while communications are paused', () => {
    const block = sendBlock({
      kind: 'general',
      status: 'draft',
      channel: 'email',
      communicationsPaused: true,
      decisionStatus: null,
      certificateStatus: null,
      evidenceDueAt: null,
      recipientEmail: 'applicant@example.test',
      missingMergeFields: [],
      hasRelatedRecord: true,
    });
    expect(block).toBe('communications_paused');
    const error = new CorrespondenceError('communications_paused');
    expect(error.status).toBe(409);
    expect(error.message).toContain('Sorry Business');
  });
});
