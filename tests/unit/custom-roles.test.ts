import { beforeEach, describe, expect, it, vi } from 'vitest';
import { ZodError } from 'zod';
import { AuthorizationError } from '@/lib/permissions/errors';
import { SYSTEM_ROLE_SEED } from '@/lib/permissions/roles';
import { runWithTenantContext } from '@/lib/tenancy/context';
import { ORG_ID, tenantContext } from './helpers/tenant';
import { script, scriptedDatabase, trackAudit } from './helpers/scripted-db';

const dbMock = vi.hoisted(() => ({
  db: null as Record<string, unknown> | null,
}));
const auditSpy = vi.hoisted(() => vi.fn());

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

import {
  RoleInUseError,
  RoleSeparationOfDutiesError,
  RoleSlugConflictError,
  createCustomRole,
  createCustomRoleSchema,
  deleteCustomRole,
  evaluateRoleSeparationOfDuties,
  updateCustomRole,
} from '@/domains/roles';

const ROLE_ID = '00000000-0000-4000-8000-000000000501';

describe('separation of duties for custom roles', () => {
  it('accepts every built-in tenant role template cleanly', () => {
    for (const template of SYSTEM_ROLE_SEED) {
      if (template.slug === 'platform-operator') continue;
      expect(evaluateRoleSeparationOfDuties(template.permissions), template.slug).toEqual(
        [],
      );
    }
  });

  it('rejects platform-operator break-glass:request on any custom role', () => {
    const violations = evaluateRoleSeparationOfDuties(['break-glass:request']);
    expect(violations.map((v) => v.rule)).toContain('platform-only');
  });

  it('rejects combining organisation admin permissions with evidence, decision, or certificate keys', () => {
    const adminWithDecision = evaluateRoleSeparationOfDuties([
      'membership:manage',
      'decision:vote',
    ]);
    expect(adminWithDecision.map((v) => v.rule)).toContain('admin-vs-case-authority');

    const adminWithEvidence = evaluateRoleSeparationOfDuties([
      'tenant:configure',
      'evidence:download',
    ]);
    expect(adminWithEvidence.map((v) => v.rule)).toContain('admin-vs-case-authority');
  });

  it('rejects combining intake/case preparation with decision finalisation or certificate signing', () => {
    const prepWithFinalise = evaluateRoleSeparationOfDuties([
      'application:update-intake',
      'decision:finalise',
    ]);
    expect(prepWithFinalise.map((v) => v.rule)).toContain('intake-vs-finalise-sign');

    const prepWithSign = evaluateRoleSeparationOfDuties([
      'application:assign',
      'certificate:sign',
    ]);
    expect(prepWithSign.map((v) => v.rule)).toContain('intake-vs-finalise-sign');
  });

  it('rejects combining applicant self-service keys with staff-wide keys and requires mcp:read for mcp:read-pii', () => {
    expect(
      evaluateRoleSeparationOfDuties([
        'application:read-own',
        'application:read-any',
      ]).map((v) => v.rule),
    ).toContain('applicant-vs-staff');

    expect(evaluateRoleSeparationOfDuties(['mcp:read-pii']).map((v) => v.rule)).toContain(
      'mcp-pii-requires-read',
    );
  });

  it('rejects system role slugs in createCustomRoleSchema', () => {
    expect(() =>
      createCustomRoleSchema.parse({
        slug: 'committee-chair',
        name: 'Fake Chair',
        permissions: ['application:read-any'],
      }),
    ).toThrow(ZodError);
  });
});

describe('custom roles service', () => {
  beforeEach(() => {
    script.reset();
    dbMock.db = scriptedDatabase();
    auditSpy.mockReset();
    trackAudit(auditSpy);
  });

  it('requires membership:manage and refuses SoD violations with a denied audit', async () => {
    await expect(
      runWithTenantContext(tenantContext(['application:read-any']), () =>
        createCustomRole({
          slug: 'liaison',
          name: 'Liaison',
          permissions: ['application:read-assigned'],
        }),
      ),
    ).rejects.toBeInstanceOf(AuthorizationError);

    await expect(
      runWithTenantContext(tenantContext(['membership:manage']), () =>
        createCustomRole({
          slug: 'super-admin',
          name: 'Super Admin',
          permissions: ['membership:manage', 'decision:finalise'],
        }),
      ),
    ).rejects.toBeInstanceOf(RoleSeparationOfDutiesError);
    expect(script.ops).toEqual([]);
    expect(auditSpy).toHaveBeenCalledWith(
      expect.objectContaining({
        action: 'role.created',
        result: 'denied',
        reason: 'role.separation_of_duties',
      }),
    );
  });

  it('creates a valid custom role with transactional audit and rejects duplicate slugs', async () => {
    // Duplicate slug check returns existing row
    script.results.push([{ id: ROLE_ID }]);
    await expect(
      runWithTenantContext(tenantContext(['membership:manage']), () =>
        createCustomRole({
          slug: 'community-liaison',
          name: 'Community Liaison',
          permissions: ['application:read-assigned', 'correspondence:send'],
        }),
      ),
    ).rejects.toBeInstanceOf(RoleSlugConflictError);

    script.reset();
    script.results.push(
      [], // no duplicate slug
      [
        {
          id: ROLE_ID,
          organisationId: ORG_ID,
          slug: 'community-liaison',
          name: 'Community Liaison',
          description: 'Supports families',
          isSystem: false,
        },
      ],
      [], // role_permissions insert
    );

    const created = await runWithTenantContext(tenantContext(['membership:manage']), () =>
      createCustomRole({
        slug: 'community-liaison',
        name: 'Community Liaison',
        description: 'Supports families',
        permissions: ['correspondence:send', 'application:read-assigned'],
      }),
    );
    expect(created.slug).toBe('community-liaison');
    expect(created.permissions).toEqual([
      'application:read-assigned',
      'correspondence:send',
    ]);
    expect(script.audits).toHaveLength(1);
    expect(script.audits[0]?.action).toBe('role.created');
    expect(script.audits[0]?.inTransaction).toBe(true);
  });

  it('refuses modifying or deleting non-custom roles and blocks deleting a role still in use', async () => {
    // Missing or system role -> loadOwnedCustomRole returns empty
    script.results.push([]);
    await expect(
      runWithTenantContext(tenantContext(['membership:manage']), () =>
        updateCustomRole(ROLE_ID, { name: 'Edited' }),
      ),
    ).rejects.toBeInstanceOf(AuthorizationError);

    // Role in use by an active member -> RoleInUseError
    script.reset();
    script.results.push(
      [
        {
          id: ROLE_ID,
          organisationId: ORG_ID,
          slug: 'community-liaison',
          name: 'Community Liaison',
          isSystem: false,
        },
      ],
      [{ id: 'mr-1' }],
      [],
    );
    await expect(
      runWithTenantContext(tenantContext(['membership:manage']), () =>
        deleteCustomRole(ROLE_ID),
      ),
    ).rejects.toBeInstanceOf(RoleInUseError);

    // Unused custom role deletes cleanly with transactional audit
    script.reset();
    script.results.push(
      [
        {
          id: ROLE_ID,
          organisationId: ORG_ID,
          slug: 'community-liaison',
          name: 'Community Liaison',
          isSystem: false,
        },
      ],
      [],
      [],
      [{ id: ROLE_ID }],
    );
    await runWithTenantContext(tenantContext(['membership:manage']), () =>
      deleteCustomRole(ROLE_ID),
    );
    expect(script.audits).toHaveLength(1);
    expect(script.audits[0]?.action).toBe('role.deleted');
    expect(script.audits[0]?.inTransaction).toBe(true);
  });
});
