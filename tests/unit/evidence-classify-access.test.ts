import { beforeEach, describe, expect, it, vi } from 'vitest';
import { AuthorizationError } from '@/lib/permissions/errors';
import { ORG_ID, tenantContext } from './helpers/tenant';
import { script, scriptedDatabase, trackAudit } from './helpers/scripted-db';

const dbMock = vi.hoisted(() => ({
  db: null as Record<string, unknown> | null,
}));
const auditSpy = vi.hoisted(() => vi.fn());
const getApplicationSpy = vi.hoisted(() => vi.fn());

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
}));

vi.mock('@/domains/audit/service', () => ({
  recordAudit: auditSpy,
}));

vi.mock('@/domains/applications', () => ({
  getApplication: getApplicationSpy,
}));

import { classifyEvidence } from '@/domains/evidence/service';
import { runWithTenantContext } from '@/lib/tenancy/context';

const EVIDENCE_ID = '00000000-0000-4000-8000-000000000801';
const APPLICATION_ID = '00000000-0000-4000-8000-000000000802';

beforeEach(() => {
  script.reset();
  dbMock.db = scriptedDatabase();
  auditSpy.mockReset();
  trackAudit(auditSpy);
  getApplicationSpy.mockReset();
});

describe('classifyEvidence parent-application access enforcement', () => {
  it('refuses modifying containsDeceasedPerson or classification when the actor cannot read the parent application', async () => {
    script.results.push([
      {
        id: EVIDENCE_ID,
        organisationId: ORG_ID,
        applicationId: APPLICATION_ID,
        classification: 'Family photograph',
        containsDeceasedPerson: true,
        deletedAt: null,
      },
    ]);
    getApplicationSpy.mockRejectedValueOnce(new AuthorizationError('POLICY_DENIED'));

    await expect(
      runWithTenantContext(tenantContext(['evidence:classify']), () =>
        classifyEvidence(EVIDENCE_ID, { containsDeceasedPerson: false }),
      ),
    ).rejects.toBeInstanceOf(AuthorizationError);

    expect(getApplicationSpy).toHaveBeenCalledWith(APPLICATION_ID);
    expect(script.writes).toEqual([]);
    expect(auditSpy).not.toHaveBeenCalled();
  });

  it('updates classification and deceased warning when parent application access is permitted', async () => {
    const existing = {
      id: EVIDENCE_ID,
      organisationId: ORG_ID,
      applicationId: APPLICATION_ID,
      classification: null,
      containsDeceasedPerson: false,
      deletedAt: null,
    };
    const updated = {
      ...existing,
      classification: 'Archival photo',
      containsDeceasedPerson: true,
    };
    // 1. preflight loadEvidence, 2. FOR UPDATE select inside tx, 3. update returning
    script.results.push([existing], [existing], [updated]);
    getApplicationSpy.mockResolvedValueOnce({ application: { id: APPLICATION_ID } });

    const row = await runWithTenantContext(tenantContext(['evidence:classify']), () =>
      classifyEvidence(EVIDENCE_ID, {
        classification: 'Archival photo',
        containsDeceasedPerson: true,
      }),
    );

    expect(getApplicationSpy).toHaveBeenCalledWith(APPLICATION_ID);
    expect(row.containsDeceasedPerson).toBe(true);
    expect(row.classification).toBe('Archival photo');
    expect(auditSpy).toHaveBeenCalledWith(
      expect.objectContaining({
        action: 'evidence.classified',
        resourceId: EVIDENCE_ID,
      }),
      expect.anything(),
    );
  });
});
