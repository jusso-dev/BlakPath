import { beforeEach, describe, expect, it, vi } from 'vitest';
import { AuthorizationError } from '@/lib/permissions/errors';
import { runWithTenantContext } from '@/lib/tenancy/context';
import { ORG_ID, tenantContext } from './helpers/tenant';
import { script, scriptedDatabase, trackAudit } from './helpers/scripted-db';

const dbMock = vi.hoisted(() => ({
  db: null as Record<string, unknown> | null,
}));

const auditSpy = vi.hoisted(() => vi.fn());
const sealWebhookSpy = vi.hoisted(() => vi.fn());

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
  sealWebhookSecret: sealWebhookSpy,
  openFormDraft: vi.fn(),
  openFormResponses: vi.fn(async (_orgId: string, rows: unknown[]) => rows),
  sealFormDraft: vi.fn(),
  sealFormResponse: vi.fn(),
  sealInvitationToken: vi.fn(),
  openCorrespondenceItemRows: vi.fn(async (_orgId: string, rows: unknown[]) => rows),
  openTemplateRows: vi.fn(async (_orgId: string, rows: unknown[]) => rows),
  sealCorrespondenceItemText: vi.fn(),
  sealTemplateText: vi.fn(),
}));

import {
  getLetterDownloadUrl,
  sendCorrespondence,
  updateTemplate,
} from '@/domains/correspondence/service';
import {
  createForm,
  getForm,
  listInvitations,
  listResponses,
  revokeInvitation,
} from '@/domains/forms/service';
import { activatePolicy, deletePolicy, releaseHold } from '@/domains/retention/service';
import {
  deleteEndpoint,
  listDeliveries,
  redeliverDelivery,
  rotateEndpointSecret,
} from '@/domains/webhooks/service';

const VALID_UUID = '00000000-0000-4000-8000-000000000101';
const OTHER_UUID = '00000000-0000-4000-8000-000000000202';

beforeEach(() => {
  script.reset();
  dbMock.db = scriptedDatabase();
  auditSpy.mockReset();
  trackAudit(auditSpy);
  sealWebhookSpy.mockReset();
  sealWebhookSpy.mockResolvedValue('{"v":2,"ciphertext":"abc"}');
});

describe('forms service validation consistency', () => {
  it('refuses creating a form linked to an application outside the active tenant', async () => {
    script.results.push([]);

    await expect(
      runWithTenantContext(tenantContext(['application:update-intake']), () =>
        createForm({ title: 'Intake Follow-up', applicationId: VALID_UUID }),
      ),
    ).rejects.toBeInstanceOf(AuthorizationError);
    expect(script.ops).toEqual(['select']);
    expect(script.audits).toHaveLength(0);
  });

  it('rejects malformed non-UUID form and invitation identifiers without hitting the database', async () => {
    const ctx = tenantContext(['application:read-any']);
    await expect(
      runWithTenantContext(ctx, () => getForm('bad-id')),
    ).rejects.toBeInstanceOf(AuthorizationError);
    await expect(
      runWithTenantContext(ctx, () => revokeInvitation('bad-id')),
    ).rejects.toBeInstanceOf(AuthorizationError);
    await expect(
      runWithTenantContext(ctx, () => listInvitations('bad-id')),
    ).rejects.toBeInstanceOf(AuthorizationError);
    await expect(
      runWithTenantContext(ctx, () => listResponses('bad-id')),
    ).rejects.toBeInstanceOf(AuthorizationError);
    expect(script.ops).toEqual([]);
  });
});

describe('webhooks service validation consistency', () => {
  it('refuses deleting a missing or already-deleted endpoint without writing an audit entry', async () => {
    script.results.push([]);

    await expect(
      runWithTenantContext(tenantContext(['tenant:configure']), () =>
        deleteEndpoint(VALID_UUID),
      ),
    ).rejects.toBeInstanceOf(AuthorizationError);
    expect(script.ops).toEqual(['update']);
    expect(script.audits).toHaveLength(0);
  });

  it('rejects malformed webhook identifiers before sealing secrets or querying Postgres', async () => {
    const ctx = tenantContext(['tenant:configure']);
    await expect(
      runWithTenantContext(ctx, () => rotateEndpointSecret('not-a-uuid')),
    ).rejects.toBeInstanceOf(AuthorizationError);
    await expect(
      runWithTenantContext(ctx, () => deleteEndpoint('not-a-uuid')),
    ).rejects.toBeInstanceOf(AuthorizationError);
    await expect(
      runWithTenantContext(ctx, () => listDeliveries('not-a-uuid')),
    ).rejects.toBeInstanceOf(AuthorizationError);
    await expect(
      runWithTenantContext(ctx, () => redeliverDelivery('not-a-uuid', VALID_UUID)),
    ).rejects.toBeInstanceOf(AuthorizationError);
    expect(sealWebhookSpy).not.toHaveBeenCalled();
    expect(script.ops).toEqual([]);
  });
});

describe('retention service validation consistency', () => {
  it('throws AuthorizationError (not 500) when releasing a missing or already-released hold', async () => {
    script.results.push([]);

    await expect(
      runWithTenantContext(tenantContext(['retention:manage']), () =>
        releaseHold(VALID_UUID),
      ),
    ).rejects.toBeInstanceOf(AuthorizationError);
    expect(script.audits).toHaveLength(0);
  });

  it('rejects malformed retention identifiers without touching the database', async () => {
    const ctx = tenantContext(['retention:manage']);
    await expect(
      runWithTenantContext(ctx, () => activatePolicy('not-a-uuid')),
    ).rejects.toBeInstanceOf(AuthorizationError);
    await expect(
      runWithTenantContext(ctx, () => deletePolicy('not-a-uuid')),
    ).rejects.toBeInstanceOf(AuthorizationError);
    await expect(
      runWithTenantContext(ctx, () => releaseHold('not-a-uuid')),
    ).rejects.toBeInstanceOf(AuthorizationError);
    expect(script.ops).toEqual([]);
  });
});

describe('correspondence service validation consistency', () => {
  it('enforces correspondence:send permission before querying the database', async () => {
    await expect(
      runWithTenantContext(tenantContext(['application:read-any']), () =>
        sendCorrespondence(VALID_UUID),
      ),
    ).rejects.toBeInstanceOf(AuthorizationError);
    expect(script.ops).toEqual([]);
  });

  it('refuses sending correspondence when the path applicationId does not match the item', async () => {
    script.results.push([
      {
        id: VALID_UUID,
        organisationId: ORG_ID,
        applicationId: OTHER_UUID,
        kind: 'general',
        channel: 'email',
        status: 'draft',
      },
    ]);

    await expect(
      runWithTenantContext(tenantContext(['correspondence:send']), () =>
        sendCorrespondence(VALID_UUID, VALID_UUID),
      ),
    ).rejects.toBeInstanceOf(AuthorizationError);
    expect(script.ops).toEqual(['select']);
    expect(script.audits).toHaveLength(0);
  });

  it('rejects malformed correspondence and template identifiers without querying Postgres', async () => {
    await expect(
      runWithTenantContext(tenantContext(['correspondence:send']), () =>
        sendCorrespondence('bad-id'),
      ),
    ).rejects.toBeInstanceOf(AuthorizationError);
    await expect(
      runWithTenantContext(tenantContext(['correspondence:send']), () =>
        getLetterDownloadUrl('bad-id'),
      ),
    ).rejects.toBeInstanceOf(AuthorizationError);
    await expect(
      runWithTenantContext(tenantContext(['correspondence:manage-templates']), () =>
        updateTemplate('bad-id', { active: false }),
      ),
    ).rejects.toBeInstanceOf(AuthorizationError);
    expect(script.ops).toEqual([]);
  });
});
