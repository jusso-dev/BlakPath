import { randomUUID } from 'node:crypto';
import { hash as argon2Hash } from '@node-rs/argon2';
import { expect, type Page } from '@playwright/test';
import postgres from 'postgres';
import type { SystemRoleSlug } from '@/lib/permissions/roles';
import { isolateSignInClient } from './auth';

const ARGON2_OPTIONS = {
  algorithm: 2, // Argon2id
  memoryCost: 19_456,
  timeCost: 2,
  parallelism: 1,
  outputLen: 32,
} as const;

export interface RoleAccount {
  userId: string;
  membershipId: string | null;
  organisationId: string;
  email: string;
  password: string;
  name: string;
  roleSlugs: readonly SystemRoleSlug[];
  isPlatformOperator: boolean;
}

export interface RoleProvisioner {
  organisationId: string;
  provisionAccount(options: {
    label: string;
    roleSlugs?: readonly SystemRoleSlug[];
    isPlatformOperator?: boolean;
    withPasskey?: boolean;
  }): Promise<RoleAccount>;
  linkRepresentativeToSeededApplicant(representativeUserId: string): Promise<void>;
  assignApplicationToUser(input: {
    applicationId: string;
    userId: string;
  }): Promise<void>;
  getSeededApplicantCaseId(): Promise<string>;
  getSeededOtherCaseId(): Promise<string>;
  cleanup(): Promise<void>;
}

/**
 * Provision isolated, single-role accounts against the local E2E Postgres
 * database so every system role can be exercised end-to-end through the real
 * browser UI without bundling permissions together.
 */
export async function createRoleProvisioner(): Promise<RoleProvisioner> {
  const databaseUrl =
    process.env.DATABASE_URL ??
    'postgres://blakpath:blakpath@localhost:5432/blakpath_test';
  const sql = postgres(databaseUrl, { max: 4 });

  const [org] = await sql<{ id: string }[]>`
    select id from organisations where slug = 'dev-org' limit 1
  `;
  if (!org) {
    await sql.end({ timeout: 5 });
    throw new Error('Development organisation (dev-org) not found. Run pnpm db:seed.');
  }
  const organisationId = org.id;

  const roleRows = await sql<{ id: string; slug: string }[]>`
    select id, slug from roles where organisation_id is null
  `;
  const roleIdBySlug = new Map(roleRows.map((row) => [row.slug, row.id]));

  const createdUserIds: string[] = [];
  const createdConsentIds: string[] = [];
  const createdRepAuthIds: string[] = [];
  const createdAssignmentIds: string[] = [];
  const passwordCache = new Map<string, string>();

  async function hashPassword(password: string): Promise<string> {
    const cached = passwordCache.get(password);
    if (cached) return cached;
    const hashed = await argon2Hash(password, ARGON2_OPTIONS);
    passwordCache.set(password, hashed);
    return hashed;
  }

  return {
    organisationId,

    async provisionAccount(options) {
      const roleSlugs = options.roleSlugs ?? [];
      const isPlatformOperator = options.isPlatformOperator ?? false;
      const isApplicantOnly =
        roleSlugs.length > 0 &&
        roleSlugs.every(
          (slug) => slug === 'applicant' || slug === 'applicant-representative',
        );
      const withPasskey = options.withPasskey ?? (!isApplicantOnly || isPlatformOperator);

      const userId = randomUUID();
      const suffix = userId.slice(0, 8);
      const email = `e2e-${options.label}-${suffix}@blakpath.local`;
      const password = `BlakPath-E2E-${options.label}-2027!`;
      const name = `E2E ${options.label} ${suffix}`;
      const passwordHash = await hashPassword(password);

      await sql`
        insert into users (id, name, email, email_verified, is_platform_operator)
        values (${userId}, ${name}, ${email}, true, ${isPlatformOperator})
      `;
      await sql`
        insert into accounts (id, user_id, provider_id, account_id, password)
        values (${randomUUID()}, ${userId}, 'credential', ${userId}, ${passwordHash})
      `;

      if (withPasskey) {
        await sql`
          insert into passkeys (id, user_id, name, credential_id, public_key, counter)
          values (
            ${randomUUID()},
            ${userId},
            'E2E bootstrap passkey',
            ${`e2e-passkey-${userId}`},
            'development-bootstrap-passkey',
            0
          )
        `;
      }

      let membershipId: string | null = null;
      if (roleSlugs.length > 0) {
        membershipId = randomUUID();
        await sql`
          insert into memberships (id, organisation_id, user_id, status)
          values (${membershipId}, ${organisationId}, ${userId}, 'active')
        `;
        for (const slug of roleSlugs) {
          const roleId = roleIdBySlug.get(slug);
          if (!roleId) {
            throw new Error(`System role "${slug}" not found in database.`);
          }
          await sql`
            insert into membership_roles (id, membership_id, role_id)
            values (${randomUUID()}, ${membershipId}, ${roleId})
          `;
        }
      }

      createdUserIds.push(userId);
      return {
        userId,
        membershipId,
        organisationId,
        email,
        password,
        name,
        roleSlugs,
        isPlatformOperator,
      };
    },

    async linkRepresentativeToSeededApplicant(representativeUserId) {
      const [applicant] = await sql<{ id: string }[]>`
        select id from users where email = 'applicant@blakpath.local' limit 1
      `;
      if (!applicant) {
        throw new Error('Seeded applicant@blakpath.local not found.');
      }
      const consentId = randomUUID();
      const repAuthId = randomUUID();
      const expiresAt = new Date(Date.now() + 7 * 24 * 60 * 60 * 1000);
      await sql`
        insert into consent_records (
          id, organisation_id, subject_user_id, purpose, method, status, granted_at, expires_at
        )
        values (
          ${consentId},
          ${organisationId},
          ${applicant.id},
          'representative-access',
          'online_portal',
          'granted',
          now(),
          ${expiresAt}
        )
      `;
      await sql`
        insert into representative_authorisations (
          id, organisation_id, subject_user_id, representative_user_id,
          purpose, status, granted_at, expires_at, consent_record_id
        )
        values (
          ${repAuthId},
          ${organisationId},
          ${applicant.id},
          ${representativeUserId},
          'Assist applicant with Confirmation of Aboriginality portal',
          'active',
          now(),
          ${expiresAt},
          ${consentId}
        )
      `;
      createdConsentIds.push(consentId);
      createdRepAuthIds.push(repAuthId);
    },

    async assignApplicationToUser({ applicationId, userId }) {
      const assignmentId = randomUUID();
      await sql`
        insert into application_assignments (
          id, organisation_id, application_id, assignee_user_id, role_context, assigned_at
        )
        values (
          ${assignmentId},
          ${organisationId},
          ${applicationId},
          ${userId},
          'e2e-role-assignment',
          now()
        )
      `;
      createdAssignmentIds.push(assignmentId);
    },

    async getSeededApplicantCaseId() {
      const [row] = await sql<{ id: string }[]>`
        select id from applications
        where organisation_id = ${organisationId} and reference = 'APP-OWN-CASE'
        limit 1
      `;
      if (!row) throw new Error('Seeded APP-OWN-CASE not found.');
      return row.id;
    },

    async getSeededOtherCaseId() {
      const [row] = await sql<{ id: string }[]>`
        select id from applications
        where organisation_id = ${organisationId} and reference = 'APP-OTHER-CASE'
        limit 1
      `;
      if (!row) throw new Error('Seeded APP-OTHER-CASE not found.');
      return row.id;
    },

    async cleanup() {
      try {
        if (createdAssignmentIds.length > 0) {
          await sql`
            delete from application_assignments
            where id = any(${createdAssignmentIds}::uuid[])
          `;
        }
        if (createdRepAuthIds.length > 0) {
          await sql`
            delete from representative_authorisations
            where id = any(${createdRepAuthIds}::uuid[])
          `;
        }
        if (createdConsentIds.length > 0) {
          await sql`
            update consent_records
            set status = 'revoked', revoked_at = now()
            where id = any(${createdConsentIds}::uuid[])
              and status = 'active'
          `;
        }
        if (createdUserIds.length > 0) {
          await sql`
            delete from break_glass_requests
            where requested_by_user_id = any(${createdUserIds}::uuid[])
          `;
          await sql`
            delete from sessions where user_id = any(${createdUserIds}::uuid[])
          `;
          await sql`
            delete from passkeys where user_id = any(${createdUserIds}::uuid[])
          `;
          await sql`
            delete from memberships where user_id = any(${createdUserIds}::uuid[])
          `;
          for (const userId of createdUserIds) {
            await sql`delete from users where id = ${userId}`.catch(() => undefined);
          }
        }
      } finally {
        await sql.end({ timeout: 5 });
      }
    },
  };
}

/**
 * Sign in a provisioned account through the real `/sign-in` UI and select the
 * development organisation when prompted.
 */
export async function signInAsRole(page: Page, account: RoleAccount): Promise<void> {
  await isolateSignInClient(page);
  await page.goto('/sign-in');
  await page.getByLabel('Email').fill(account.email);
  await page.getByLabel('Password').fill(account.password);
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await expect(page).toHaveURL(/\/(?:select-organisation|dashboard|portal)/, {
    timeout: 30_000,
  });

  if (account.roleSlugs.length === 0) {
    // Platform operator without tenant membership stays on /select-organisation
    // until navigating to /operator/break-glass or /operator/feature-flags.
    return;
  }

  if (/\/select-organisation/.test(page.url())) {
    const [selected] = await Promise.all([
      page.waitForResponse(
        (response) =>
          response.request().method() === 'POST' &&
          new URL(response.url()).pathname === '/api/organisations/active',
      ),
      page.getByRole('button', { name: /BlakPath Development Organisation/ }).click(),
    ]);
    expect(selected.ok()).toBe(true);
    await expect(page).toHaveURL(/\/(?:dashboard|portal)$/, { timeout: 30_000 });
  }
}
