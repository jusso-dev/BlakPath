import { and, eq, inArray, isNull, or } from 'drizzle-orm';
import { uuidv7 } from 'uuidv7';
import { db, type Database } from '@/db/client';
import {
  membershipRoles,
  memberships,
  organisations,
  roles,
  scimCredentials,
  sessions,
  users,
} from '@/db/schema';
import { recordAudit } from '@/domains/audit/service';
import { parseBearer } from '@/domains/api-keys/keys';
import {
  isOnlyActiveAdministrator,
  lockMembershipAccess,
  ORGANISATION_ADMIN_SLUG,
  withdrawPendingInvitations,
} from '@/domains/memberships/access-lock';
import { AuthorizationError } from '@/lib/permissions/errors';
import { enforceScimRateLimit } from './rate-limit';
import { diffRoleIds, mapGroupsToRoles, scimControllableRoles } from './roles';
import { scimUserSchema, type ScimUserInput } from './schemas';
import { hashScimToken, looksLikeScimToken } from './tokens';

/**
 * SCIM 2.0 directory provisioning.
 *
 * The bearer token resolves to one organisation. The path organisation must
 * match that credential; it is never the source of tenancy. Group lists replace
 * the SCIM-managed role set. A revoked membership is terminal for SCIM.
 * Suspending or revoking access also deletes the user's sessions.
 */

type DbTx = Parameters<Parameters<Database['transaction']>[0]>[0];

export interface ScimPrincipal {
  readonly organisationId: string;
  readonly credentialId: string;
  readonly allowOrganisationAdmin: boolean;
}

const SCIM_ACTOR = { actorUserId: null, actingRole: 'scim' } as const;

function displayName(input: ScimUserInput): string {
  const formatted = input.name?.formatted?.trim();
  if (formatted) return formatted;
  const parts = [input.name?.givenName, input.name?.familyName]
    .map((part) => part?.trim())
    .filter(Boolean);
  if (parts.length > 0) return parts.join(' ');
  return input.userName;
}

async function touchLastUsed(credentialId: string): Promise<void> {
  try {
    await db
      .update(scimCredentials)
      .set({ lastUsedAt: new Date() })
      .where(eq(scimCredentials.id, credentialId));
  } catch {
    // A failed stamp must not deny a credential that already matched.
  }
}

/**
 * Resolve the SCIM caller from the bearer token. The organisation comes from
 * the credential row. `pathOrganisationId` must equal it.
 */
export async function authenticateScim(
  request: Request,
  pathOrganisationId: string,
): Promise<ScimPrincipal> {
  const raw = parseBearer(request.headers.get('authorization'));
  if (!raw || !looksLikeScimToken(raw)) {
    enforceScimRateLimit('invalid');
    throw new AuthorizationError('POLICY_DENIED');
  }
  const tokenHash = hashScimToken(raw);
  enforceScimRateLimit(tokenHash);

  const [credential] = await db
    .select({
      id: scimCredentials.id,
      organisationId: scimCredentials.organisationId,
      allowOrganisationAdmin: scimCredentials.allowOrganisationAdmin,
      revokedAt: scimCredentials.revokedAt,
      expiresAt: scimCredentials.expiresAt,
    })
    .from(scimCredentials)
    .where(eq(scimCredentials.tokenHash, tokenHash))
    .limit(1);
  if (!credential || credential.revokedAt) {
    throw new AuthorizationError('POLICY_DENIED');
  }
  if (credential.expiresAt && credential.expiresAt.getTime() <= Date.now()) {
    throw new AuthorizationError('POLICY_DENIED');
  }
  if (credential.organisationId !== pathOrganisationId) {
    throw new AuthorizationError('POLICY_DENIED');
  }

  const [org] = await db
    .select({ id: organisations.id, status: organisations.status })
    .from(organisations)
    .where(eq(organisations.id, credential.organisationId))
    .limit(1);
  if (!org || org.status !== 'active') {
    throw new AuthorizationError('POLICY_DENIED');
  }

  await touchLastUsed(credential.id);
  return {
    organisationId: credential.organisationId,
    credentialId: credential.id,
    allowOrganisationAdmin: credential.allowOrganisationAdmin,
  };
}

function assertSameOrg(auth: ScimPrincipal, pathOrganisationId: string): void {
  if (auth.organisationId !== pathOrganisationId) {
    throw new AuthorizationError('POLICY_DENIED');
  }
}

/** The person's membership of this organisation. Call with the access lock held. */
async function findMembership(tx: DbTx, organisationId: string, userId: string) {
  const [membership] = await tx
    .select({ id: memberships.id, status: memberships.status })
    .from(memberships)
    .where(
      and(eq(memberships.organisationId, organisationId), eq(memberships.userId, userId)),
    )
    .limit(1);
  return membership;
}

async function auditRefusedReinstatement(
  organisationId: string,
  membershipId: string,
): Promise<void> {
  await recordAudit({
    action: 'membership.reinstated',
    resourceType: 'membership',
    resourceId: membershipId,
    result: 'denied',
    reason: 'scim',
    organisationId,
    ...SCIM_ACTOR,
  });
}

/**
 * End the user's sessions scoped to this organisation so another tenant's
 * active session is never terminated or recorded in this tenant's audit trail.
 * Unbound sessions (where no organisation is selected yet) are also cleared
 * when access is newly suspended or revoked.
 */
async function deleteUserSessions(
  tx: DbTx,
  organisationId: string,
  userId: string,
  includeUnbound = true,
): Promise<string[]> {
  const scopeFilter = includeUnbound
    ? or(
        eq(sessions.activeOrganisationId, organisationId),
        isNull(sessions.activeOrganisationId),
      )
    : eq(sessions.activeOrganisationId, organisationId);
  const removed = await tx
    .delete(sessions)
    .where(and(eq(sessions.userId, userId), scopeFilter))
    .returning({ id: sessions.id });
  return removed.map((row) => row.id);
}

interface RoleSync {
  added: string[];
  removed: string[];
}

/**
 * Replace the SCIM-managed roles with the IdP set. Roles outside that set are
 * left alone. The last active organisation-admin role is kept so directory
 * sync cannot lock the tenant out of administration.
 */
async function replaceScimRoles(
  tx: DbTx,
  organisationId: string,
  membershipId: string,
  membershipStatus: 'active' | 'suspended' | 'invited',
  desiredSlugs: readonly string[],
  allowOrganisationAdmin: boolean,
): Promise<RoleSync> {
  const controllable = scimControllableRoles(allowOrganisationAdmin);
  const tenantRoles = await tx
    .select({ id: roles.id, slug: roles.slug })
    .from(roles)
    .where(eq(roles.organisationId, organisationId));
  const bySlug = new Map(tenantRoles.map((role) => [role.slug, role.id]));
  const slugById = new Map(tenantRoles.map((role) => [role.id, role.slug]));
  const controllableIds = controllable
    .map((slug) => bySlug.get(slug))
    .filter((id): id is string => Boolean(id));
  if (controllableIds.length === 0) return { added: [], removed: [] };

  const current = await tx
    .select({ roleId: membershipRoles.roleId })
    .from(membershipRoles)
    .where(
      and(
        eq(membershipRoles.membershipId, membershipId),
        inArray(membershipRoles.roleId, controllableIds),
      ),
    );
  const desiredIds = desiredSlugs
    .map((slug) => bySlug.get(slug))
    .filter((id): id is string => Boolean(id));
  const adminRoleId = bySlug.get(ORGANISATION_ADMIN_SLUG);
  const currentIds = current.map((row) => row.roleId);
  const nextDesired = new Set(desiredIds);
  if (
    adminRoleId &&
    currentIds.includes(adminRoleId) &&
    !nextDesired.has(adminRoleId) &&
    membershipStatus === 'active' &&
    (await isOnlyActiveAdministrator(tx, organisationId, membershipId))
  ) {
    nextDesired.add(adminRoleId);
  }

  const diff = diffRoleIds(currentIds, [...nextDesired]);
  if (diff.remove.length > 0) {
    await tx
      .delete(membershipRoles)
      .where(
        and(
          eq(membershipRoles.membershipId, membershipId),
          inArray(membershipRoles.roleId, diff.remove),
        ),
      );
  }
  for (const roleId of diff.add) {
    await tx
      .insert(membershipRoles)
      .values({ id: uuidv7(), membershipId, roleId })
      .onConflictDoNothing({
        target: [membershipRoles.membershipId, membershipRoles.roleId],
      });
  }
  return {
    added: diff.add.map((id) => slugById.get(id) ?? id),
    removed: diff.remove.map((id) => slugById.get(id) ?? id),
  };
}

async function auditRoleChanges(
  tx: DbTx,
  organisationId: string,
  membershipId: string,
  credentialId: string,
  changes: RoleSync,
): Promise<void> {
  for (const slug of changes.removed) {
    await recordAudit(
      {
        action: 'membership.role_removed',
        resourceType: 'membership',
        resourceId: membershipId,
        result: 'success',
        reason: 'scim',
        organisationId,
        actorUserId: null,
        actingRole: 'scim',
        after: {
          data: { role: slug, scimAuthId: credentialId },
          allow: ['role', 'scimAuthId'],
        },
      },
      tx,
    );
  }
  for (const slug of changes.added) {
    await recordAudit(
      {
        action: 'membership.role_assigned',
        resourceType: 'membership',
        resourceId: membershipId,
        result: 'success',
        reason: 'scim',
        organisationId,
        actorUserId: null,
        actingRole: 'scim',
        after: {
          data: { role: slug, scimAuthId: credentialId },
          allow: ['role', 'scimAuthId'],
        },
      },
      tx,
    );
  }
}

async function auditSessionRevokes(
  tx: DbTx,
  organisationId: string,
  sessionIds: readonly string[],
): Promise<void> {
  for (const sessionId of sessionIds) {
    await recordAudit(
      {
        action: 'session.revoked',
        resourceType: 'session',
        resourceId: sessionId,
        result: 'success',
        reason: 'scim',
        organisationId,
        actorUserId: null,
        actingRole: 'scim',
      },
      tx,
    );
  }
}

async function findUserId(email: string): Promise<string | undefined> {
  const [user] = await db
    .select({ id: users.id })
    .from(users)
    .where(eq(users.email, email))
    .limit(1);
  return user?.id;
}

/** Provision or update a user. Revoked memberships are not reactivated. */
export async function provisionScimUser(
  auth: ScimPrincipal,
  pathOrganisationId: string,
  raw: unknown,
): Promise<{ id: string; userName: string; active: boolean }> {
  assertSameOrg(auth, pathOrganisationId);
  const input = scimUserSchema.parse(raw);
  const email = input.userName.trim().toLowerCase();
  const organisationId = auth.organisationId;
  const nextStatus = input.active === false ? 'suspended' : 'active';
  const desired = mapGroupsToRoles(input, auth.allowOrganisationAdmin);

  const foundUserId = await findUserId(email);
  const userId = foundUserId ?? uuidv7();

  // Everything commits together: a user created here rolls back with the audit.
  const outcome = await db.transaction(async (tx) => {
    await lockMembershipAccess(tx, organisationId);
    const existing = foundUserId
      ? await findMembership(tx, organisationId, foundUserId)
      : undefined;
    if (existing?.status === 'revoked') {
      return { membershipId: existing.id, refused: true };
    }

    if (!foundUserId) {
      await tx.insert(users).values({
        id: userId,
        name: displayName(input),
        email,
        emailVerified: true,
      });
    }

    if (
      existing &&
      existing.status === 'active' &&
      nextStatus !== 'active' &&
      (await isOnlyActiveAdministrator(tx, organisationId, existing.id))
    ) {
      throw new AuthorizationError('POLICY_DENIED');
    }

    let membershipId = existing?.id;
    if (existing) {
      await tx
        .update(memberships)
        .set({ status: nextStatus })
        .where(eq(memberships.id, existing.id));
    } else {
      membershipId = uuidv7();
      await tx.insert(memberships).values({
        id: membershipId,
        organisationId,
        userId,
        status: nextStatus,
      });
    }
    if (!membershipId) throw new AuthorizationError('POLICY_DENIED');
    await withdrawPendingInvitations(tx, organisationId, userId, SCIM_ACTOR);

    const changes = await replaceScimRoles(
      tx,
      organisationId,
      membershipId,
      nextStatus === 'suspended' ? 'suspended' : 'active',
      desired,
      auth.allowOrganisationAdmin,
    );
    const revokedSessionIds =
      nextStatus === 'suspended'
        ? await deleteUserSessions(
            tx,
            organisationId,
            userId,
            !existing || existing.status !== 'suspended',
          )
        : [];

    await auditRoleChanges(tx, organisationId, membershipId, auth.credentialId, changes);
    await auditSessionRevokes(tx, organisationId, revokedSessionIds);
    if (existing && existing.status !== nextStatus) {
      await recordAudit(
        {
          action:
            nextStatus === 'active' ? 'membership.reinstated' : 'membership.suspended',
          resourceType: 'membership',
          resourceId: membershipId,
          result: 'success',
          reason: 'scim',
          organisationId,
          actorUserId: null,
          actingRole: 'scim',
        },
        tx,
      );
    }
    if (!existing) {
      await recordAudit(
        {
          action: 'membership.invitation_accepted',
          resourceType: 'membership',
          resourceId: membershipId,
          result: 'success',
          reason: 'scim.provision',
          organisationId,
          actorUserId: null,
          actingRole: 'scim',
          after: {
            // `credential*` keys are denylisted; this is the credential row id.
            data: { scimAuthId: auth.credentialId, status: nextStatus },
            allow: ['scimAuthId', 'status'],
          },
        },
        tx,
      );
    }
    return { membershipId, refused: false };
  });
  if (outcome.refused) {
    await auditRefusedReinstatement(organisationId, outcome.membershipId);
    throw new AuthorizationError('POLICY_DENIED');
  }

  return {
    id: outcome.membershipId,
    userName: email,
    active: nextStatus === 'active',
  };
}

/** Set active (reactivate or suspend). Revoked memberships stay revoked. */
export async function setScimUserActive(
  auth: ScimPrincipal,
  pathOrganisationId: string,
  email: string,
  active: boolean,
): Promise<void> {
  assertSameOrg(auth, pathOrganisationId);
  const normalised = email.trim().toLowerCase();
  const userId = await findUserId(normalised);
  if (!userId) throw new AuthorizationError('POLICY_DENIED');

  const nextStatus = active ? 'active' : 'suspended';
  const refusedMembershipId = await db.transaction(async (tx) => {
    await lockMembershipAccess(tx, auth.organisationId);
    const membership = await findMembership(tx, auth.organisationId, userId);
    if (!membership) throw new AuthorizationError('POLICY_DENIED');
    if (membership.status === 'revoked' && active) return membership.id;
    if (membership.status === 'active' && active) return null;
    if (
      !active &&
      (await isOnlyActiveAdministrator(tx, auth.organisationId, membership.id))
    ) {
      throw new AuthorizationError('POLICY_DENIED');
    }

    // Directory delete is final, so suspending a removed person only ends
    // sessions scoped to this organisation.
    const changed = membership.status !== 'revoked' && membership.status !== nextStatus;
    if (changed) {
      await tx
        .update(memberships)
        .set({ status: nextStatus })
        .where(eq(memberships.id, membership.id));
      // Only on a real change. A repeated request must not cancel an invitation
      // an administrator has sent since.
      await withdrawPendingInvitations(tx, auth.organisationId, userId, SCIM_ACTOR);
    }
    const revokedSessionIds = active
      ? []
      : await deleteUserSessions(tx, auth.organisationId, userId, changed);
    await auditSessionRevokes(tx, auth.organisationId, revokedSessionIds);
    if (changed) {
      await recordAudit(
        {
          action: active ? 'membership.reinstated' : 'membership.suspended',
          resourceType: 'membership',
          resourceId: membership.id,
          result: 'success',
          reason: 'scim',
          organisationId: auth.organisationId,
          ...SCIM_ACTOR,
        },
        tx,
      );
    }
    return null;
  });
  if (refusedMembershipId) {
    await auditRefusedReinstatement(auth.organisationId, refusedMembershipId);
    throw new AuthorizationError('POLICY_DENIED');
  }
}

/**
 * Directory delete. The membership row is kept and marked revoked so a later
 * provision cannot restore it. Sessions for that user in this organisation are
 * deleted.
 */
export async function revokeScimUser(
  auth: ScimPrincipal,
  pathOrganisationId: string,
  email: string,
): Promise<void> {
  assertSameOrg(auth, pathOrganisationId);
  const normalised = email.trim().toLowerCase();
  const userId = await findUserId(normalised);
  if (!userId) throw new AuthorizationError('POLICY_DENIED');

  await db.transaction(async (tx) => {
    await lockMembershipAccess(tx, auth.organisationId);
    const membership = await findMembership(tx, auth.organisationId, userId);
    if (!membership) throw new AuthorizationError('POLICY_DENIED');
    if (await isOnlyActiveAdministrator(tx, auth.organisationId, membership.id)) {
      throw new AuthorizationError('POLICY_DENIED');
    }

    const changed = membership.status !== 'revoked';
    if (changed) {
      await tx
        .update(memberships)
        .set({ status: 'revoked' })
        .where(eq(memberships.id, membership.id));
      // Only on a real change. A repeated request must not cancel an invitation
      // an administrator has sent since.
      await withdrawPendingInvitations(tx, auth.organisationId, userId, SCIM_ACTOR);
    }
    const revokedSessionIds = await deleteUserSessions(
      tx,
      auth.organisationId,
      userId,
      changed,
    );
    await auditSessionRevokes(tx, auth.organisationId, revokedSessionIds);
    if (changed) {
      await recordAudit(
        {
          action: 'membership.revoked',
          resourceType: 'membership',
          resourceId: membership.id,
          result: 'success',
          reason: 'scim',
          organisationId: auth.organisationId,
          actorUserId: null,
          actingRole: 'scim',
        },
        tx,
      );
    }
  });
}
