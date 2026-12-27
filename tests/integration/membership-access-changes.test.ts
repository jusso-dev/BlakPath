import { randomUUID } from 'node:crypto';
import { and, eq } from 'drizzle-orm';
import { beforeAll, beforeEach, describe, expect, it, vi } from 'vitest';
import type * as TenantFields from '@/lib/encryption/tenant-fields';
import type { TenantContext } from '@/lib/tenancy/context';

/**
 * Who has access to an organisation, on real Postgres: invitations must not
 * undo a later decision, and an organisation always keeps an administrator.
 * Skipped unless RUN_INTEGRATION=true.
 */
const integration =
  process.env.RUN_INTEGRATION === 'true' ? describe.sequential : describe.skip;

vi.mock('@/lib/email/queue', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  queueInvitationEmail: vi.fn(async () => undefined),
}));

/** Runs once between a resend reading the invitation and updating it. */
const hooks = vi.hoisted(() => ({
  beforeSeal: null as (() => Promise<unknown>) | null,
}));
vi.mock('@/lib/encryption/tenant-fields', async (importOriginal) => {
  const original = await importOriginal<typeof TenantFields>();
  return {
    ...original,
    sealInvitationToken: async (
      ...args: Parameters<typeof original.sealInvitationToken>
    ) => {
      const run = hooks.beforeSeal;
      hooks.beforeSeal = null;
      await run?.();
      return original.sealInvitationToken(...args);
    },
  };
});

const DENIED = { code: 'POLICY_DENIED' };

async function loadRuntime() {
  const client = await import('@/db/client');
  const schema = await import('@/db/schema');
  const tenancy = await import('@/lib/tenancy/context');
  const keys = await import('@/domains/organisation-keys');
  const memberships = await import('@/domains/memberships');
  const scim = await import('@/domains/scim/service');
  return { ...client, schema, tenancy, keys, memberships, scim };
}

type Runtime = Awaited<ReturnType<typeof loadRuntime>>;

interface Person {
  userId: string;
  email: string;
}
interface Member extends Person {
  membershipId: string;
}

integration('membership access changes', () => {
  let runtime: Runtime;
  let organisationId: string;
  let adminRoleId: string;
  let officerRoleId: string;
  let admin: Member;

  beforeAll(async () => {
    runtime = await loadRuntime();
  });

  async function person(label: string): Promise<Person> {
    const userId = randomUUID();
    const email = `${label}-${userId.slice(0, 8)}@example.test`;
    await runtime.db
      .insert(runtime.schema.users)
      .values({ id: userId, name: label, email, emailVerified: true });
    return { userId, email };
  }

  async function member(label: string, roleId: string): Promise<Member> {
    const someone = await person(label);
    const membershipId = randomUUID();
    await runtime.db.insert(runtime.schema.memberships).values({
      id: membershipId,
      organisationId,
      userId: someone.userId,
      status: 'active',
    });
    await runtime.db
      .insert(runtime.schema.membershipRoles)
      .values({ id: randomUUID(), membershipId, roleId });
    return { ...someone, membershipId };
  }

  function contextFor(actor: Member): TenantContext {
    return {
      organisationId,
      userId: actor.userId,
      membershipId: actor.membershipId,
      permissions: new Set(['membership:manage', 'tenant:configure']),
      roles: ['organisation-admin'],
      sessionId: randomUUID(),
      correlationId: randomUUID(),
      requestId: randomUUID(),
    } as TenantContext;
  }

  const as = <T>(actor: Member, work: () => Promise<T>): Promise<T> =>
    runtime.tenancy.runWithTenantContext(contextFor(actor), work);

  const invite = (email: string, roleId: string) =>
    as(admin, () => runtime.memberships.createMembershipInvitation({ email, roleId }));

  const accept = (someone: Person, token: string) =>
    runtime.memberships.acceptMembershipInvitation({
      token,
      userId: someone.userId,
      userEmail: someone.email,
      emailVerified: true,
      sessionId: randomUUID(),
    });

  async function access(userId: string) {
    const { memberships, membershipRoles } = runtime.schema;
    const rows = await runtime.db
      .select({
        id: memberships.id,
        status: memberships.status,
        roleId: membershipRoles.roleId,
      })
      .from(memberships)
      .leftJoin(membershipRoles, eq(membershipRoles.membershipId, memberships.id))
      .where(
        and(
          eq(memberships.organisationId, organisationId),
          eq(memberships.userId, userId),
        ),
      );
    return {
      id: rows[0]?.id ?? '',
      status: rows[0]?.status,
      roleIds: rows.map((row) => row.roleId),
    };
  }

  async function invitationStatus(id: string) {
    const { membershipInvitations } = runtime.schema;
    const [row] = await runtime.db
      .select({ status: membershipInvitations.status })
      .from(membershipInvitations)
      .where(eq(membershipInvitations.id, id));
    return row?.status;
  }

  /** As it would be for a link sent before invitations were withdrawn. */
  async function reopen(id: string) {
    await runtime.db
      .update(runtime.schema.membershipInvitations)
      .set({ status: 'pending', revokedAt: null })
      .where(eq(runtime.schema.membershipInvitations.id, id));
  }

  async function activeAdministrators(): Promise<number> {
    const { memberships, membershipRoles } = runtime.schema;
    const rows = await runtime.db
      .select({ id: memberships.id })
      .from(memberships)
      .innerJoin(membershipRoles, eq(membershipRoles.membershipId, memberships.id))
      .where(
        and(
          eq(memberships.organisationId, organisationId),
          eq(memberships.status, 'active'),
          eq(membershipRoles.roleId, adminRoleId),
        ),
      );
    return rows.length;
  }

  beforeEach(async () => {
    organisationId = randomUUID();
    adminRoleId = randomUUID();
    officerRoleId = randomUUID();
    await runtime.db.insert(runtime.schema.organisations).values({
      id: organisationId,
      legalName: 'Membership Access Organisation',
      slug: `membership-access-${organisationId.slice(0, 8)}`,
      status: 'active',
    });
    await runtime.db.insert(runtime.schema.roles).values([
      {
        id: adminRoleId,
        organisationId,
        slug: 'organisation-admin',
        name: 'Organisation Administrator',
        isSystem: true,
      },
      {
        id: officerRoleId,
        organisationId,
        slug: 'case-officer',
        name: 'Case Officer',
        isSystem: true,
      },
    ]);
    admin = await member('admin', adminRoleId);
    await runtime.keys.ensureOrganisationKey(organisationId);
  });

  it('lets an invited person join, and a removed person rejoin on a new invitation', async () => {
    const someone = await person('joiner');
    const first = await invite(someone.email, officerRoleId);
    await accept(someone, first.token);
    const joined = await access(someone.userId);
    expect(joined).toMatchObject({ status: 'active', roleIds: [officerRoleId] });

    await as(admin, () => runtime.memberships.changeMemberStatus(joined.id, 'revoked'));
    const second = await invite(someone.email, officerRoleId);
    await accept(someone, second.token);
    expect(await access(someone.userId)).toMatchObject({ status: 'active' });
  });

  it.each(['suspended', 'revoked'] as const)(
    'does not let an unused invitation restore a %s member',
    async (status) => {
      const someone = await person('stale-invite');
      const { invitation, token } = await invite(someone.email, adminRoleId);
      const added = await as(admin, () =>
        runtime.memberships.addMember({ email: someone.email, roleId: officerRoleId }),
      );
      expect(await invitationStatus(invitation.id)).toBe('revoked');
      await as(admin, () => runtime.memberships.changeMemberStatus(added.id, status));

      await reopen(invitation.id);
      await expect(accept(someone, token)).rejects.toMatchObject(DENIED);
      expect(await access(someone.userId)).toMatchObject({
        status,
        roleIds: [officerRoleId],
      });
    },
  );

  it('does not let an unused invitation replace the role of an active member', async () => {
    const someone = await person('active-member');
    const { invitation, token } = await invite(someone.email, adminRoleId);
    await as(admin, () =>
      runtime.memberships.addMember({ email: someone.email, roleId: officerRoleId }),
    );
    await reopen(invitation.id);
    await expect(accept(someone, token)).rejects.toMatchObject(DENIED);
    expect((await access(someone.userId)).roleIds).toEqual([officerRoleId]);
  });

  it('withdraws unused invitations when directory sync removes someone', async () => {
    const auth = {
      organisationId,
      credentialId: randomUUID(),
      allowOrganisationAdmin: false,
    };
    const someone = await person('directory');
    const { invitation, token } = await invite(someone.email, officerRoleId);
    await runtime.scim.provisionScimUser(auth, organisationId, {
      userName: someone.email,
      active: true,
    });
    expect(await invitationStatus(invitation.id)).toBe('revoked');
    await runtime.scim.revokeScimUser(auth, organisationId, someone.email);

    await reopen(invitation.id);
    await expect(accept(someone, token)).rejects.toMatchObject(DENIED);
    expect(await access(someone.userId)).toMatchObject({ status: 'revoked' });
  });

  it('keeps an administrator when two of them remove each other at once', async () => {
    for (let round = 0; round < 5; round += 1) {
      const other = await member(`other-${round}`, adminRoleId);
      const results = await Promise.allSettled([
        as(admin, () =>
          runtime.memberships.changeMemberStatus(other.membershipId, 'revoked'),
        ),
        as(other, () =>
          runtime.memberships.changeMemberRole(admin.membershipId, officerRoleId),
        ),
      ]);
      expect(await activeAdministrators()).toBe(1);
      expect(results.filter((result) => result.status === 'fulfilled')).toHaveLength(1);
      if (results[1].status === 'fulfilled') admin = other;
    }
  });

  it('keeps an administrator when directory sync and a person act at once', async () => {
    const auth = {
      organisationId,
      credentialId: randomUUID(),
      allowOrganisationAdmin: true,
    };
    for (let round = 0; round < 5; round += 1) {
      const other = await member(`synced-${round}`, adminRoleId);
      const results = await Promise.allSettled([
        runtime.scim.revokeScimUser(auth, organisationId, admin.email),
        as(admin, () =>
          runtime.memberships.changeMemberStatus(other.membershipId, 'suspended'),
        ),
      ]);
      expect(await activeAdministrators()).toBe(1);
      if (results[0].status === 'fulfilled') admin = other;
    }
  });

  it('keeps a newer invitation when directory sync repeats an earlier removal', async () => {
    const auth = {
      organisationId,
      credentialId: randomUUID(),
      allowOrganisationAdmin: false,
    };
    const someone = await member('returning', officerRoleId);
    await runtime.scim.revokeScimUser(auth, organisationId, someone.email);
    const { invitation, token } = await invite(someone.email, officerRoleId);

    await runtime.scim.revokeScimUser(auth, organisationId, someone.email);
    await runtime.scim.setScimUserActive(auth, organisationId, someone.email, false);
    expect(await invitationStatus(invitation.id)).toBe('pending');
    await accept(someone, token);
    expect(await access(someone.userId)).toMatchObject({ status: 'active' });
  });

  it('refuses a resend when the invitation is withdrawn part-way through', async () => {
    const someone = await person('resend-race');
    const { invitation } = await invite(someone.email, officerRoleId);
    hooks.beforeSeal = () =>
      as(admin, () => runtime.memberships.revokeMembershipInvitation(invitation.id));
    await expect(
      as(admin, () => runtime.memberships.resendMembershipInvitation(invitation.id)),
    ).rejects.toMatchObject(DENIED);
    expect(await invitationStatus(invitation.id)).toBe('revoked');
  });

  it('withdraws a link that was resent first', async () => {
    const someone = await person('resend-first');
    const { invitation } = await invite(someone.email, officerRoleId);
    const resent = await as(admin, () =>
      runtime.memberships.resendMembershipInvitation(invitation.id),
    );
    await as(admin, () => runtime.memberships.revokeMembershipInvitation(invitation.id));
    await expect(accept(someone, resent.token)).rejects.toMatchObject(DENIED);
  });
});
