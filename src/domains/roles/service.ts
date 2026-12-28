import { and, eq, inArray, isNull, ne, or } from 'drizzle-orm';
import { z } from 'zod';
import {
  membershipInvitations,
  membershipRoles,
  memberships,
  rolePermissions,
  roles,
} from '@/db/schema';
import { currentScope } from '@/db/tenant-db';
import { expectRow } from '@/db/expect-row';
import { recordAudit } from '@/domains/audit/service';
import { beforeConditionalWrite } from '@/lib/concurrency/claim';
import { ConcurrencyConflictError } from '@/lib/concurrency/error';
import { contentRevision } from '@/lib/concurrency/revision';
import { isPermission, type Permission } from '@/lib/permissions/catalog';
import { requirePermission, subjectFromContext } from '@/lib/permissions/check';
import { AuthorizationError } from '@/lib/permissions/errors';
import { requireTenantContext } from '@/lib/tenancy/context';
import {
  RoleInUseError,
  RoleSeparationOfDutiesError,
  RoleSlugConflictError,
} from './errors';
import {
  createCustomRoleSchema,
  updateCustomRoleSchema,
  type CreateCustomRoleInput,
  type UpdateCustomRoleInput,
} from './schemas';
import { evaluateRoleSeparationOfDuties } from './separation-of-duties';

/**
 * Custom roles service — tenant-scoped, permission-checked, SoD-enforced, audited.
 *
 * Built-in system roles (`isSystem === true` or `organisationId === null`) are
 * always read-only. Custom roles belong to a single organisation (`isSystem =
 * false`) and must satisfy every separation-of-duties rule before saving.
 */

export interface OrganisationRoleView {
  readonly id: string;
  readonly slug: string;
  readonly name: string;
  readonly description: string | null;
  readonly isSystem: boolean;
  readonly permissions: readonly Permission[];
  readonly memberCount: number;
  /** Names this saved copy of what the editor changes. Members do not affect it. */
  readonly revision: string;
}

/** `permissions` must be sorted. */
function roleRevision(
  role: { name: string; description: string | null },
  permissions: readonly Permission[],
): string {
  return contentRevision([role.name, role.description, permissions]);
}

const uuidSchema = z.uuid();

function isUuid(value: string): boolean {
  return uuidSchema.safeParse(value).success;
}

function getPgError(error: unknown): { code?: string; constraint?: string } | null {
  let current: unknown = error;
  for (let depth = 0; depth < 4 && current && typeof current === 'object'; depth += 1) {
    const record = current as { code?: unknown; constraint?: unknown; cause?: unknown };
    if (typeof record.code === 'string') {
      return {
        code: record.code,
        ...(typeof record.constraint === 'string'
          ? { constraint: record.constraint }
          : {}),
      };
    }
    current = record.cause;
  }
  return null;
}

function assertRoleManage(): ReturnType<typeof requireTenantContext> {
  const ctx = requireTenantContext();
  requirePermission(subjectFromContext(ctx), 'membership:manage');
  return ctx;
}

async function loadOwnedCustomRole(roleId: string) {
  if (!isUuid(roleId)) return null;
  const scope = currentScope();
  const [role] = await scope.db
    .select()
    .from(roles)
    .where(
      and(
        eq(roles.id, roleId),
        eq(roles.organisationId, scope.organisationId),
        eq(roles.isSystem, false),
      ),
    )
    .limit(1);
  return role ?? null;
}

/** List built-in and custom roles visible to the active organisation. */
export async function listOrganisationRoles(): Promise<OrganisationRoleView[]> {
  assertRoleManage();
  const scope = currentScope();
  const allRows = await scope.db
    .select({
      id: roles.id,
      organisationId: roles.organisationId,
      slug: roles.slug,
      name: roles.name,
      description: roles.description,
      isSystem: roles.isSystem,
    })
    .from(roles)
    .where(
      and(
        ne(roles.slug, 'platform-operator'),
        or(
          eq(roles.organisationId, scope.organisationId),
          and(isNull(roles.organisationId), eq(roles.isSystem, true)),
        ),
      ),
    );

  // If the tenant has cloned system rows (provisioned organisations), prefer
  // the tenant-owned row for each slug and keep any uncloned templates too.
  const tenantSlugs = new Set(
    allRows.filter((r) => r.organisationId === scope.organisationId).map((r) => r.slug),
  );
  const visible = allRows.filter(
    (r) => r.organisationId === scope.organisationId || !tenantSlugs.has(r.slug),
  );
  if (visible.length === 0) return [];

  const roleIds = visible.map((r) => r.id);
  const [grantRows, memberRows] = await Promise.all([
    scope.db
      .select({
        roleId: rolePermissions.roleId,
        permissionKey: rolePermissions.permissionKey,
      })
      .from(rolePermissions)
      .where(inArray(rolePermissions.roleId, roleIds)),
    scope.db
      .select({
        roleId: membershipRoles.roleId,
        membershipId: membershipRoles.membershipId,
      })
      .from(membershipRoles)
      .innerJoin(memberships, eq(memberships.id, membershipRoles.membershipId))
      .where(
        and(
          eq(memberships.organisationId, scope.organisationId),
          inArray(membershipRoles.roleId, roleIds),
        ),
      ),
  ]);

  const grantsByRole = new Map<string, Permission[]>();
  for (const grant of grantRows) {
    if (!isPermission(grant.permissionKey)) continue;
    const list = grantsByRole.get(grant.roleId) ?? [];
    list.push(grant.permissionKey);
    grantsByRole.set(grant.roleId, list);
  }

  const membersByRole = new Map<string, Set<string>>();
  for (const row of memberRows) {
    const set = membersByRole.get(row.roleId) ?? new Set<string>();
    set.add(row.membershipId);
    membersByRole.set(row.roleId, set);
  }

  return visible
    .map((role) => {
      const permissions = [...new Set(grantsByRole.get(role.id) ?? [])].sort();
      return {
        id: role.id,
        slug: role.slug,
        name: role.name,
        description: role.description,
        isSystem: role.isSystem,
        permissions,
        memberCount: membersByRole.get(role.id)?.size ?? 0,
        revision: roleRevision(role, permissions),
      };
    })
    .sort((a, b) => {
      if (a.isSystem !== b.isSystem) return a.isSystem ? 1 : -1;
      return a.name.localeCompare(b.name);
    });
}

/** Create a tenant custom role after enforcing separation-of-duties constraints. */
export async function createCustomRole(
  rawInput: CreateCustomRoleInput,
): Promise<OrganisationRoleView> {
  assertRoleManage();
  const input = createCustomRoleSchema.parse(rawInput);

  const violations = evaluateRoleSeparationOfDuties(input.permissions);
  if (violations.length > 0) {
    await recordAudit({
      action: 'role.created',
      resourceType: 'role',
      resourceId: null,
      result: 'denied',
      reason: 'role.separation_of_duties',
      after: {
        data: { slug: input.slug, rules: violations.map((v) => v.rule) },
        allow: ['slug', 'rules'],
      },
    });
    throw new RoleSeparationOfDutiesError(violations);
  }

  const scope = currentScope();
  const existing = await scope.db
    .select({ id: roles.id })
    .from(roles)
    .where(
      and(eq(roles.organisationId, scope.organisationId), eq(roles.slug, input.slug)),
    )
    .limit(1);
  if (existing[0]) {
    throw new RoleSlugConflictError();
  }

  let created;
  try {
    created = await scope.db.transaction(async (tx) => {
      const inserted = await tx
        .insert(roles)
        .values(
          scope.insertValues({
            slug: input.slug,
            name: input.name,
            description: input.description ?? null,
            isSystem: false,
          }),
        )
        .returning();
      const row = expectRow(inserted[0], 'role');

      await tx.insert(rolePermissions).values(
        input.permissions.map((permissionKey) => ({
          roleId: row.id,
          permissionKey,
        })),
      );

      await recordAudit(
        {
          action: 'role.created',
          resourceType: 'role',
          resourceId: row.id,
          result: 'success',
          after: {
            data: { slug: row.slug, permissions: input.permissions },
            allow: ['slug', 'permissions'],
          },
        },
        tx,
      );
      return row;
    });
  } catch (error) {
    const pgError = getPgError(error);
    if (
      pgError?.code === '23505' &&
      (!pgError.constraint || pgError.constraint === 'roles_org_slug_unique')
    ) {
      throw new RoleSlugConflictError();
    }
    throw error;
  }

  return {
    id: created.id,
    slug: created.slug,
    name: created.name,
    description: created.description,
    isSystem: false,
    permissions: input.permissions,
    memberCount: 0,
    revision: roleRevision(created, input.permissions),
  };
}

/** Update a tenant custom role's metadata and/or permissions. Built-in roles are immutable. */
export async function updateCustomRole(
  roleId: string,
  rawInput: UpdateCustomRoleInput,
): Promise<OrganisationRoleView> {
  assertRoleManage();
  const input = updateCustomRoleSchema.parse(rawInput);
  const existing = await loadOwnedCustomRole(roleId);
  if (!existing) throw new AuthorizationError('POLICY_DENIED');

  if (input.permissions) {
    const violations = evaluateRoleSeparationOfDuties(input.permissions);
    if (violations.length > 0) {
      await recordAudit({
        action: 'role.permissions_changed',
        resourceType: 'role',
        resourceId: roleId,
        result: 'denied',
        reason: 'role.separation_of_duties',
        after: {
          data: { slug: existing.slug, rules: violations.map((v) => v.rule) },
          allow: ['slug', 'rules'],
        },
      });
      throw new RoleSeparationOfDutiesError(violations);
    }
  }

  const scope = currentScope();
  const ownedRole = and(
    eq(roles.id, roleId),
    eq(roles.organisationId, scope.organisationId),
    eq(roles.isSystem, false),
  );
  await beforeConditionalWrite();
  const { saved: updated, beforePermissions } = await scope.db.transaction(async (tx) => {
    // Hold the role first, so simultaneous edits take turns and the grants read
    // next are the ones being replaced. Assigning the role is not held up.
    const [current] = await tx.select().from(roles).where(ownedRole).for('no key update');
    if (!current) throw new AuthorizationError('POLICY_DENIED');
    const currentGrants = await tx
      .select({ permissionKey: rolePermissions.permissionKey })
      .from(rolePermissions)
      .where(eq(rolePermissions.roleId, roleId));
    const currentPermissions = currentGrants
      .map((g) => g.permissionKey)
      .filter((key): key is Permission => isPermission(key))
      .sort();
    if (
      input.seenRevision !== undefined &&
      input.seenRevision !== roleRevision(current, currentPermissions)
    ) {
      throw new ConcurrencyConflictError(
        'Someone else changed this role after you opened it.',
      );
    }

    const patch: Partial<typeof roles.$inferInsert> = { updatedAt: new Date() };
    if (input.name !== undefined) patch.name = input.name;
    if (input.description !== undefined) patch.description = input.description;

    const rows = await tx.update(roles).set(patch).where(ownedRole).returning();
    const saved = expectRow(rows[0], 'role');

    if (input.permissions) {
      await tx.delete(rolePermissions).where(eq(rolePermissions.roleId, roleId));
      await tx.insert(rolePermissions).values(
        input.permissions.map((permissionKey) => ({
          roleId,
          permissionKey,
        })),
      );
      await recordAudit(
        {
          action: 'role.permissions_changed',
          resourceType: 'role',
          resourceId: roleId,
          result: 'success',
          before: { data: { permissions: currentPermissions }, allow: ['permissions'] },
          after: { data: { permissions: input.permissions }, allow: ['permissions'] },
        },
        tx,
      );
    }

    if (input.name !== undefined || input.description !== undefined) {
      await recordAudit(
        {
          action: 'role.updated',
          resourceType: 'role',
          resourceId: roleId,
          result: 'success',
          after: { data: { slug: saved.slug }, allow: ['slug'] },
        },
        tx,
      );
    }

    return { saved, beforePermissions: currentPermissions };
  });

  const memberRows = await scope.db
    .select({ membershipId: membershipRoles.membershipId })
    .from(membershipRoles)
    .innerJoin(memberships, eq(memberships.id, membershipRoles.membershipId))
    .where(
      and(
        eq(memberships.organisationId, scope.organisationId),
        eq(membershipRoles.roleId, roleId),
      ),
    );

  const permissions = input.permissions ?? beforePermissions;
  return {
    id: updated.id,
    slug: updated.slug,
    name: updated.name,
    description: updated.description,
    isSystem: false,
    permissions,
    memberCount: new Set(memberRows.map((r) => r.membershipId)).size,
    revision: roleRevision(updated, permissions),
  };
}

/** Delete an unused tenant custom role. Refuses built-in roles or roles still assigned. */
export async function deleteCustomRole(roleId: string): Promise<void> {
  assertRoleManage();
  if (!isUuid(roleId)) throw new AuthorizationError('POLICY_DENIED');

  const scope = currentScope();
  try {
    await scope.db.transaction(async (tx) => {
      // Lock the role row first so concurrent membership_roles or
      // membership_invitations inserts referencing this role (which acquire
      // FOR KEY SHARE on `roles`) serialise against our in-use checks.
      const lockedRows = await tx
        .select({ id: roles.id, slug: roles.slug })
        .from(roles)
        .where(
          and(
            eq(roles.id, roleId),
            eq(roles.organisationId, scope.organisationId),
            eq(roles.isSystem, false),
          ),
        )
        .for('update');
      const existing = lockedRows[0];
      if (!existing) throw new AuthorizationError('POLICY_DENIED');

      const assignedMembers = await tx
        .select({ id: membershipRoles.id })
        .from(membershipRoles)
        .innerJoin(memberships, eq(memberships.id, membershipRoles.membershipId))
        .where(
          and(
            eq(memberships.organisationId, scope.organisationId),
            eq(membershipRoles.roleId, roleId),
          ),
        )
        .limit(1);
      if (assignedMembers.length > 0) {
        throw new RoleInUseError();
      }

      // Invitations remain stored for organisation access history with
      // ON DELETE RESTRICT on role_id, so any referencing invitation blocks deletion.
      const linkedInvitations = await tx
        .select({ id: membershipInvitations.id })
        .from(membershipInvitations)
        .where(
          and(
            eq(membershipInvitations.organisationId, scope.organisationId),
            eq(membershipInvitations.roleId, roleId),
          ),
        )
        .limit(1);
      if (linkedInvitations.length > 0) {
        throw new RoleInUseError();
      }

      const deleted = await tx
        .delete(roles)
        .where(
          and(
            eq(roles.id, roleId),
            eq(roles.organisationId, scope.organisationId),
            eq(roles.isSystem, false),
          ),
        )
        .returning({ id: roles.id });
      if (deleted.length === 0) throw new AuthorizationError('POLICY_DENIED');

      await recordAudit(
        {
          action: 'role.deleted',
          resourceType: 'role',
          resourceId: roleId,
          result: 'success',
          before: { data: { slug: existing.slug }, allow: ['slug'] },
        },
        tx,
      );
    });
  } catch (error) {
    const pgError = getPgError(error);
    if (pgError?.code === '23503') {
      throw new RoleInUseError();
    }
    throw error;
  }
}
