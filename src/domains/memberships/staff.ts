import { and, eq, exists, notInArray, type SQL } from 'drizzle-orm';
import { QueryBuilder } from 'drizzle-orm/pg-core';
import { membershipRoles, memberships, roles } from '@/db/schema';
import { APPLICANT_PORTAL_ROLE_SLUGS } from '@/lib/permissions/roles';

/**
 * An active member who works here, for a query on `memberships`. People who apply
 * through the portal are members too, and staff lists must not name them.
 * It does not limit the organisation: use it inside a tenant-scoped query.
 */
export function isActiveStaff(): SQL {
  return and(
    eq(memberships.status, 'active'),
    exists(
      new QueryBuilder()
        .select({ one: membershipRoles.id })
        .from(membershipRoles)
        .innerJoin(roles, eq(roles.id, membershipRoles.roleId))
        .where(
          and(
            eq(membershipRoles.membershipId, memberships.id),
            notInArray(roles.slug, [...APPLICANT_PORTAL_ROLE_SLUGS]),
          ),
        ),
    ),
  ) as SQL;
}
