import { beforeEach, describe, expect, it, vi } from 'vitest';
import { AuthorizationError } from '@/lib/permissions/errors';
import { runWithTenantContext } from '@/lib/tenancy/context';
import { script, scriptedTenantModule } from './helpers/scripted-db';
import { ORG_ID, tenantContext } from './helpers/tenant';

const deps = vi.hoisted(() => ({
  presignDownload: vi.fn(async () => ({
    url: 'https://example.test/signed',
    expiresIn: 300,
  })),
  recordAudit: vi.fn(async () => undefined),
}));

vi.mock('@/db/tenant-db', () => scriptedTenantModule(ORG_ID));
vi.mock('@/lib/storage/s3', () => ({
  EVIDENCE_BUCKET: 'blakpath-evidence',
  presignDownload: deps.presignDownload,
}));
vi.mock('@/domains/audit/service', () => ({
  recordAudit: deps.recordAudit,
}));

const { getExportDownloadUrl } = await import('@/domains/reporting/service');

const EXPORT_ID = '00000000-0000-4000-8000-000000000701';

beforeEach(() => {
  script.reset();
  deps.presignDownload.mockClear();
  deps.recordAudit.mockClear();
});

describe('reporting service getExportDownloadUrl', () => {
  it('rejects malformed export ids before querying the database', async () => {
    await expect(
      runWithTenantContext(tenantContext(['report:export']), () =>
        getExportDownloadUrl('not-a-uuid'),
      ),
    ).rejects.toBeInstanceOf(AuthorizationError);
    expect(script.ops).toEqual([]);
    expect(deps.presignDownload).not.toHaveBeenCalled();
  });

  it('rejects a row owned by another organisation', async () => {
    script.results.push([
      {
        id: EXPORT_ID,
        organisationId: '00000000-0000-4000-8000-000000000999',
        type: 'applications',
        status: 'ready',
        objectKey: 'other/export.csv',
        expiresAt: new Date(Date.now() + 60_000),
      },
    ]);

    await expect(
      runWithTenantContext(tenantContext(['report:export']), () =>
        getExportDownloadUrl(EXPORT_ID),
      ),
    ).rejects.toThrow('Row does not belong to the active tenant scope.');
    expect(deps.presignDownload).not.toHaveBeenCalled();
  });
});
