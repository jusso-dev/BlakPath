import { beforeEach, describe, expect, it, vi } from 'vitest';
import { tenantContext } from './helpers/tenant';

const apps = vi.hoisted(() => ({
  createApplication: vi.fn(async () => ({ id: 'app-1' })),
}));
const audit = vi.hoisted(() => ({ recordAudit: vi.fn(async () => undefined) }));

class MockExternalReferenceConflictError extends Error {
  readonly code = 'EXTERNAL_REFERENCE_CONFLICT' as const;
  constructor(cause?: unknown) {
    super('An application with this external reference already exists.', { cause });
    this.name = 'ExternalReferenceConflictError';
  }
}

vi.mock('@/domains/applications/service', () => ({
  createApplication: apps.createApplication,
  ExternalReferenceConflictError: MockExternalReferenceConflictError,
}));

vi.mock('@/domains/audit/service', () => ({
  recordAudit: audit.recordAudit,
}));

const existingRefRows = vi.hoisted(() => ({
  rows: [] as { externalReference: string | null }[],
}));

vi.mock('@/db/tenant-db', () => ({
  currentScope: () => ({
    organisationId: 'org-1',
    where: (_col: unknown, ...extra: unknown[]) => extra,
    db: {
      select: () => ({
        from: () => ({
          where: async () => existingRefRows.rows,
        }),
      }),
    },
  }),
}));

const { runApplicationImport } = await import('@/domains/imports');
const { AuthorizationError } = await import('@/lib/permissions/errors');
const { TenantContextError, runWithTenantContext } =
  await import('@/lib/tenancy/context');

const row = { applicantName: 'Ada Jones' };

beforeEach(() => {
  apps.createApplication.mockReset();
  apps.createApplication.mockResolvedValue({ id: 'app-1' });
  audit.recordAudit.mockClear();
  existingRefRows.rows = [];
});

describe('application import', () => {
  it('requires a tenant and application:create before validating the batch', async () => {
    await expect(runApplicationImport({ rows: [row] })).rejects.toBeInstanceOf(
      TenantContextError,
    );
    await expect(
      runWithTenantContext(tenantContext([]), () =>
        runApplicationImport({ rows: [row] }),
      ),
    ).rejects.toBeInstanceOf(AuthorizationError);
    expect(apps.createApplication).not.toHaveBeenCalled();
  });

  it('refuses applicant roles and mixed roles without staff intake or read-any permissions', async () => {
    const applicant = {
      ...tenantContext(['application:create', 'application:read-own']),
      roles: ['applicant'],
    };
    const representative = {
      ...tenantContext(['application:create', 'application:read-own']),
      roles: ['applicant-representative'],
    };
    const mixedAdminApplicant = {
      ...tenantContext([
        'application:create',
        'application:read-own',
        'membership:manage',
      ]),
      roles: ['organisation-admin', 'applicant'],
    };
    const mixedCommitteeApplicant = {
      ...tenantContext([
        'application:create',
        'application:read-own',
        'application:read-any',
        'decision:vote',
      ]),
      roles: ['committee-member', 'applicant'],
    };

    for (const ctx of [
      applicant,
      representative,
      mixedAdminApplicant,
      mixedCommitteeApplicant,
    ]) {
      await expect(
        runWithTenantContext(ctx, () =>
          runApplicationImport({
            rows: [{ applicantName: 'Ada Jones', externalReference: 'LEGACY-001' }],
            dryRun: true,
          }),
        ),
      ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
    }
    expect(apps.createApplication).not.toHaveBeenCalled();
    expect(audit.recordAudit).not.toHaveBeenCalled();

    const mixedIntakeApplicant = {
      ...tenantContext([
        'application:create',
        'application:read-own',
        'application:update-intake',
      ]),
      roles: ['case-officer', 'applicant'],
    };
    const result = await runWithTenantContext(mixedIntakeApplicant, () =>
      runApplicationImport({ rows: [row], dryRun: true }),
    );
    expect(result.dryRun).toBe(true);
    expect(result.total).toBe(1);
  });

  it('rejects an empty batch and a batch over 100 rows before writing', async () => {
    const run = (raw: unknown) =>
      runWithTenantContext(tenantContext(['application:create']), () =>
        runApplicationImport(raw),
      );
    await expect(run({ rows: [] })).rejects.toThrow();
    await expect(run({ rows: Array.from({ length: 101 }, () => row) })).rejects.toThrow();
    expect(apps.createApplication).not.toHaveBeenCalled();
    expect(audit.recordAudit).not.toHaveBeenCalled();
  });

  it('dry-runs validation without creating matters or deciding an outcome', async () => {
    const result = await runWithTenantContext(tenantContext(['application:create']), () =>
      runApplicationImport({ rows: [row, { applicantName: 'Bea' }], dryRun: true }),
    );

    expect(result).toEqual({ dryRun: true, total: 2, created: 0, failures: [] });
    expect(Object.keys(result).sort()).toEqual([
      'created',
      'dryRun',
      'failures',
      'total',
    ]);
    expect(apps.createApplication).not.toHaveBeenCalled();
    expect(audit.recordAudit).toHaveBeenCalledWith(
      expect.objectContaining({
        action: 'import.completed',
        result: 'success',
        reason: 'import.dry_run',
      }),
    );
  });

  it('creates each valid row through intake and records client-safe per-row failures', async () => {
    apps.createApplication
      .mockResolvedValueOnce({ id: 'app-1' })
      .mockRejectedValueOnce(new Error('internal postgres detail: secret_table'));

    const result = await runWithTenantContext(tenantContext(['application:create']), () =>
      runApplicationImport({
        rows: [row, { applicantName: 'Bea' }],
      }),
    );

    expect(result).toEqual({
      dryRun: false,
      total: 2,
      created: 1,
      failures: [{ index: 1, error: 'Could not import this row.' }],
    });
    expect(apps.createApplication).toHaveBeenCalledTimes(2);
    expect(apps.createApplication).toHaveBeenNthCalledWith(1, {
      applicantName: 'Ada Jones',
      priority: 'normal',
    });
    expect(audit.recordAudit).toHaveBeenCalledWith(
      expect.objectContaining({
        action: 'import.completed',
        result: 'failure',
        reason: 'import.committed',
      }),
    );
  });

  it('skips already-imported and duplicate externalReference rows idempotently in dry-run and commit', async () => {
    existingRefRows.rows = [{ externalReference: 'LEGACY-001' }];

    const dry = await runWithTenantContext(tenantContext(['application:create']), () =>
      runApplicationImport({
        dryRun: true,
        rows: [
          { applicantName: 'Existing Person', externalReference: 'LEGACY-001' },
          { applicantName: 'New Person', externalReference: 'LEGACY-002' },
          { applicantName: 'Duplicate In Batch', externalReference: 'LEGACY-002' },
        ],
      }),
    );
    expect(dry).toEqual({
      dryRun: true,
      total: 3,
      created: 0,
      skipped: 2,
      failures: [],
    });
    expect(apps.createApplication).not.toHaveBeenCalled();

    // Commit skips DB duplicate, creates first occurrence, skips in-batch duplicate,
    // and treats a concurrent unique-index collision (23505) as an idempotent skip.
    apps.createApplication.mockResolvedValueOnce({ id: 'app-2' }).mockRejectedValueOnce(
      Object.assign(new Error('duplicate key'), {
        code: '23505',
        constraint: 'applications_org_external_ref_unique',
      }),
    );

    const committed = await runWithTenantContext(
      tenantContext(['application:create']),
      () =>
        runApplicationImport({
          rows: [
            { applicantName: 'Existing Person', externalReference: 'LEGACY-001' },
            { applicantName: 'New Person', externalReference: 'LEGACY-002' },
            { applicantName: 'Duplicate In Batch', externalReference: 'LEGACY-002' },
            { applicantName: 'Concurrent Person', externalReference: 'LEGACY-003' },
          ],
        }),
    );
    expect(committed).toEqual({
      dryRun: false,
      total: 4,
      created: 1,
      skipped: 3,
      failures: [],
    });
    expect(apps.createApplication).toHaveBeenCalledTimes(2);
  });

  it('skips only applications_org_external_ref_unique collisions and keeps unrelated 23505 failures', async () => {
    apps.createApplication
      .mockRejectedValueOnce(new MockExternalReferenceConflictError())
      .mockRejectedValueOnce(
        Object.assign(new Error('duplicate key'), {
          code: '23505',
          constraint_name: 'applications_org_external_ref_unique',
        }),
      )
      .mockRejectedValueOnce(
        Object.assign(new Error('duplicate generated ref'), {
          code: '23505',
          constraint_name: 'applications_org_reference_bidx_unique',
        }),
      )
      .mockRejectedValueOnce(
        Object.assign(new Error('unnamed unique'), { code: '23505' }),
      );

    const result = await runWithTenantContext(tenantContext(['application:create']), () =>
      runApplicationImport({
        rows: [
          { applicantName: 'Conflict Error', externalReference: 'EXT-1' },
          { applicantName: 'Postgres Constraint Name', externalReference: 'EXT-2' },
          { applicantName: 'Generated Ref Collision', externalReference: 'EXT-3' },
          { applicantName: 'Unnamed Unique Collision', externalReference: 'EXT-4' },
        ],
      }),
    );

    expect(result).toEqual({
      dryRun: false,
      total: 4,
      created: 0,
      skipped: 2,
      failures: [
        { index: 2, error: 'Could not import this row.' },
        { index: 3, error: 'Could not import this row.' },
      ],
    });
  });
});
