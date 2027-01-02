import { and, eq, sql } from 'drizzle-orm';
import type { Database } from '@/db/client';
import {
  membershipInvitations,
  membershipRoles,
  memberships,
  roles,
  users,
} from '@/db/schema';
import { recordAudit, type RecordAuditInput } from '@/domains/audit/service';

/**
 * Rules shared by every path that changes who can use an organisation: staff
 * administration, invitations and directory sync.
 */

type Tx = Parameters<Parameters<Database['transaction']>[0]>[0];

export const ORGANISATION_ADMIN_SLUG = 'organisation-admin';

/**
 * One access change at a time per organisation. Take it first in the
 * transaction, then read the membership: "is this the last administrator" is
 * only true of rows read while the lock is held. Released at commit.
 */
export async function lockMembershipAccess(
  tx: Tx,
  organisationId: string,
): Promise<void> {
  const name = `membership-access:${organisationId}`;
  await tx.execute(sql`select pg_advisory_xact_lock(hashtextextended(${name}, 0))`);
}

/** Is this membership the only active administrator? Call with the lock held. */
export async function isOnlyActiveAdministrator(
  tx: Tx,
  organisationId: string,
  membershipId: string,
): Promise<boolean> {
  const rows = await tx
    .select({ membershipId: memberships.id })
    .from(memberships)
    .innerJoin(membershipRoles, eq(membershipRoles.membershipId, memberships.id))
    .innerJoin(roles, eq(membershipRoles.roleId, roles.id))
    .where(
      and(
        eq(memberships.organisationId, organisationId),
        eq(memberships.status, 'active'),
        eq(roles.slug, ORGANISATION_ADMIN_SLUG),
      ),
    );
  const ids = new Set(rows.map((row) => row.membershipId));
  return ids.size === 1 && ids.has(membershipId);
}

/**
 * Withdraw a person's unused invitations once their access is decided another
 * way. Otherwise an old link could undo a suspension or removal.
 */
export async function withdrawPendingInvitations(
  tx: Tx,
  organisationId: string,
  userId: string,
  actor: Pick<RecordAuditInput, 'actorUserId' | 'actingRole'> = {},
): Promise<void> {
  const [person] = await tx
    .select({ email: users.email })
    .from(users)
    .where(eq(users.id, userId))
    .limit(1);
  if (!person) return;
  const withdrawn = await tx
    .update(membershipInvitations)
    .set({ status: 'revoked', revokedAt: new Date(), tokenSeal: null })
    .where(
      and(
        eq(membershipInvitations.organisationId, organisationId),
        eq(membershipInvitations.email, person.email.toLowerCase()),
        eq(membershipInvitations.status, 'pending'),
      ),
    )
    .returning({ id: membershipInvitations.id });
  for (const { id } of withdrawn) {
    await recordAudit(
      {
        action: 'membership.invitation_revoked',
        resourceType: 'membership',
        resourceId: id,
        result: 'success',
        reason: 'membership.access_changed',
        organisationId,
        ...actor,
      },
      tx,
    );
  }
}
