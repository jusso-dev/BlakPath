import { createHash } from 'node:crypto';
import { and, asc, eq, exists, gt, inArray, isNull, ne, or, sql } from 'drizzle-orm';
import { z } from 'zod';
import { uuidv7 } from 'uuidv7';
import {
  applications,
  clients,
  consentRecords,
  membershipRoles,
  memberships,
  organisationSettings,
  representativeAuthorisations,
  roles,
  teamMemberships,
  users,
} from '@/db/schema';
import { currentScope } from '@/db/tenant-db';
import { expectRow } from '@/db/expect-row';
import { recordAudit } from '@/domains/audit/service';
import { listClientOptions } from '@/domains/teams/service';
import { requireTenantContext, type TenantContext } from '@/lib/tenancy/context';
import { hasAny, requireAny, subjectFromContext } from '@/lib/permissions/check';
import { AuthorizationError } from '@/lib/permissions/errors';
import {
  APPLICANT_PORTAL_ROLE_SLUGS,
  isApplicantOnlyRoleSet,
} from '@/lib/permissions/roles';
import {
  openConsentRows,
  sealConsentText,
  sealWordingSnapshot,
} from '@/lib/encryption/tenant-fields';
import { CONSENT_METHODS, GUARDIAN_RELATIONSHIPS, type ConsentMethod } from './methods';
import { CONSENT_READ_PERMISSIONS, CONSENT_WRITE_PERMISSIONS } from './permissions';

/**
 * Consent service — tenant-scoped, permission-checked, versioned, audited (#41, #50).
 *
 * Records explicit consent grants and withdrawals with collection method,
 * wording version/SHA-256 digest, and optional witness/guardian details.
 * Supports both portal user accounts (`subjectUserId`) and non-account client
 * person records (`clientId`). Withdrawing a consent atomically revokes any
 * pending or active `representative_authorisations` linked to that consent.
 * Grants are time-boxed and revocable, never inferred.
 */

export type ConsentRow = typeof consentRecords.$inferSelect;

const recordSchema = z
  .object({
    subjectUserId: z.uuid().optional(),
    clientId: z.uuid().optional(),
    purpose: z.string().trim().min(1).max(200),
    method: z.enum(CONSENT_METHODS).optional(),
    witnessName: z.string().trim().min(1).max(200).optional(),
    guardianName: z.string().trim().min(1).max(200).optional(),
    guardianRelationship: z.enum(GUARDIAN_RELATIONSHIPS).optional(),
    expiresAt: z.coerce.date().optional(),
    notes: z.string().trim().max(2000).optional(),
  })
  .superRefine((data, ctx) => {
    if (!data.subjectUserId && !data.clientId) {
      ctx.addIssue({
        code: 'custom',
        path: ['subjectUserId'],
        message: 'Provide either an account ID or a client record ID.',
      });
    }
    if (data.method === 'verbal_witnessed' && !data.witnessName) {
      ctx.addIssue({
        code: 'custom',
        path: ['witnessName'],
        message: 'Record the witness name for verbal consent.',
      });
    }
    if (data.method === 'guardian_representative') {
      if (!data.guardianName) {
        ctx.addIssue({
          code: 'custom',
          path: ['guardianName'],
          message: 'Record the parent, guardian or representative name.',
        });
      }
      if (!data.guardianRelationship) {
        ctx.addIssue({
          code: 'custom',
          path: ['guardianRelationship'],
          message: 'Select the guardian or representative relationship.',
        });
      }
    }
  });

function extractWordingMetadata(wording: unknown): {
  wordingVersion: string | null;
  wordingSha256: string | null;
} {
  if (wording === null || wording === undefined) {
    return { wordingVersion: null, wordingSha256: null };
  }
  if (typeof wording === 'object') {
    const record = wording as Record<string, unknown>;
    const rawVersion = record.version;
    const wordingVersion =
      typeof rawVersion === 'string' && rawVersion.trim().length > 0
        ? rawVersion.trim().slice(0, 40)
        : typeof rawVersion === 'number' && Number.isFinite(rawVersion)
          ? String(rawVersion)
          : null;
    if (typeof record.body === 'string') {
      // Match `hashConsentWording` canonical JSON digest so consent grants and
      // APP 5 public-form acknowledgements share identical wording hashes.
      const canonical = JSON.stringify({
        title: typeof record.title === 'string' ? record.title : null,
        version: wordingVersion,
        body: record.body,
      });
      return {
        wordingVersion,
        wordingSha256: createHash('sha256').update(canonical).digest('hex'),
      };
    }
    return {
      wordingVersion,
      wordingSha256: createHash('sha256').update(JSON.stringify(wording)).digest('hex'),
    };
  }
  return {
    wordingVersion: null,
    wordingSha256: createHash('sha256').update(JSON.stringify(wording)).digest('hex'),
  };
}

/**
 * Applicant portal accounts may only act on consent about themselves. Staff
 * record consent on a person's behalf; an applicant may not do that for
 * someone else or for an arbitrary client record.
 */
async function refuseForeignSubject(
  ctx: TenantContext,
  subjectUserId: string | null | undefined,
  action: 'consent.recorded' | 'consent.viewed' | 'consent.withdrawn',
  resourceId: string | null,
  hasClientId = false,
): Promise<void> {
  if (!isApplicantOnlyRoleSet(ctx.roles)) return;
  if (!hasClientId && subjectUserId === ctx.userId) return;
  await recordAudit({
    action,
    resourceType: 'consent',
    resourceId,
    result: 'denied',
    reason: 'consent.subject_not_self',
  });
  throw new AuthorizationError('POLICY_DENIED');
}

/**
 * The account must be known to this organisation: a member past or present, a
 * case applicant, or linked to a person record. An unknown id and another
 * organisation's person are refused alike.
 */
export async function assertKnownAccount(userId: string): Promise<void> {
  const scope = currentScope();
  const org = scope.organisationId;
  const [known] = await scope.db
    .select({ id: users.id })
    .from(users)
    .where(
      and(
        eq(users.id, userId),
        or(
          sql`exists (select 1 from ${memberships} where ${memberships.organisationId} = ${org} and ${memberships.userId} = ${users.id})`,
          sql`exists (select 1 from ${applications} where ${applications.organisationId} = ${org} and ${applications.applicantUserId} = ${users.id} and ${applications.deletedAt} is null)`,
          sql`exists (select 1 from ${clients} where ${clients.organisationId} = ${org} and ${clients.linkedUserId} = ${users.id} and ${clients.deletedAt} is null)`,
        ),
      ),
    )
    .limit(1);
  if (!known) throw new AuthorizationError('POLICY_DENIED');
}

export interface ConsentAccount {
  id: string;
  name: string;
  /** Only when someone else on the list has the same name. */
  email: string | null;
}

export interface ConsentPeople {
  accounts: ConsentAccount[];
  clients: Array<{ id: string; displayName: string }>;
}

/**
 * People a member of staff can choose by name when recording a consent or a
 * representative. Someone who reads every case, or assigns them, sees everyone
 * with an applicant account. Anyone else sees the applicants on their own cases,
 * and people registered as representatives if they do intake. Staff are left out
 * unless they have a case of their own.
 */
export async function listConsentPeople(): Promise<ConsentPeople> {
  const ctx = requireTenantContext();
  const subject = subjectFromContext(ctx);
  requireAny(subject, CONSENT_READ_PERMISSIONS);
  if (isApplicantOnlyRoleSet(ctx.roles)) throw new AuthorizationError('POLICY_DENIED');

  const scope = currentScope();
  const withRole = (slugs: readonly string[]) =>
    exists(
      scope.db
        .select({ one: memberships.id })
        .from(memberships)
        .innerJoin(membershipRoles, eq(membershipRoles.membershipId, memberships.id))
        .innerJoin(roles, eq(roles.id, membershipRoles.roleId))
        .where(
          scope.where(
            memberships.organisationId,
            eq(memberships.userId, users.id),
            inArray(roles.slug, [...slugs]),
          ),
        ),
    );
  const everyone = hasAny(subject, ['application:read-any', 'application:assign']);
  const onCase = exists(
    scope.db
      .select({ one: applications.id })
      .from(applications)
      .leftJoin(
        clients,
        and(
          eq(clients.id, applications.clientId),
          eq(clients.organisationId, applications.organisationId),
          isNull(clients.deletedAt),
        ),
      )
      .leftJoin(
        teamMemberships,
        and(
          eq(teamMemberships.teamId, clients.assignedTeamId),
          eq(teamMemberships.organisationId, clients.organisationId),
          eq(teamMemberships.userId, subject.userId),
        ),
      )
      .where(
        scope.where(
          applications.organisationId,
          eq(applications.applicantUserId, users.id),
          isNull(applications.deletedAt),
          everyone
            ? undefined
            : or(
                eq(applications.currentAssigneeUserId, subject.userId),
                eq(teamMemberships.userId, subject.userId),
              ),
        ),
      ),
  );
  const listed = everyone
    ? or(onCase, withRole(APPLICANT_PORTAL_ROLE_SLUGS))
    : hasAny(subject, ['application:update-intake'])
      ? or(onCase, withRole(['applicant-representative']))
      : onCase;
  const rows = await scope.db
    .select({ id: users.id, name: users.name, email: users.email })
    .from(users)
    .where(listed)
    .orderBy(asc(users.name), asc(users.id));

  const times = new Map<string, number>();
  for (const { name } of rows) times.set(name, (times.get(name) ?? 0) + 1);
  return {
    accounts: rows.map((row) => ({
      ...row,
      email: (times.get(row.name) ?? 0) > 1 ? row.email : null,
    })),
    clients: hasAny(subject, ['client:read-any', 'client:read-assigned'])
      ? await listClientOptions()
      : [],
  };
}

async function assertTenantClient(clientId: string): Promise<void> {
  const scope = currentScope();
  const rows = await scope.db
    .select({ id: clients.id })
    .from(clients)
    .where(
      scope.where(
        clients.organisationId,
        eq(clients.id, clientId),
        isNull(clients.deletedAt),
      ),
    )
    .limit(1);
  if (!rows[0]) throw new AuthorizationError('POLICY_DENIED');
}

export async function recordConsent(
  raw: z.input<typeof recordSchema>,
): Promise<ConsentRow> {
  const ctx = requireTenantContext();
  requireAny(subjectFromContext(ctx), CONSENT_WRITE_PERMISSIONS);
  const input = recordSchema.parse(raw);
  await refuseForeignSubject(
    ctx,
    input.subjectUserId,
    'consent.recorded',
    null,
    input.clientId !== undefined,
  );
  if (input.subjectUserId && input.subjectUserId !== ctx.userId) {
    await assertKnownAccount(input.subjectUserId);
  }
  if (input.clientId) {
    await assertTenantClient(input.clientId);
  }
  const scope = currentScope();
  const wordingRows = await scope.db
    .select({ consentWording: organisationSettings.consentWording })
    .from(organisationSettings)
    .where(eq(organisationSettings.organisationId, scope.organisationId))
    .limit(1);
  const wording = wordingRows[0]?.consentWording ?? null;
  const { wordingVersion, wordingSha256 } = extractWordingMetadata(wording);
  const method: ConsentMethod =
    input.method ??
    (isApplicantOnlyRoleSet(ctx.roles) ? 'online_portal' : 'staff_recorded');

  const id = uuidv7();
  const wordingSnapshot = await sealWordingSnapshot(scope.organisationId, id, wording);
  const sealed = await sealConsentText(scope.organisationId, id, {
    witnessName: input.witnessName ?? null,
    guardianName: input.guardianName ?? null,
    notes: input.notes ?? null,
  });

  const stored = await scope.db.transaction(async (tx) => {
    const inserted = await tx
      .insert(consentRecords)
      .values(
        scope.insertValues({
          id,
          subjectUserId: input.subjectUserId ?? null,
          clientId: input.clientId ?? null,
          recordedByUserId: ctx.userId,
          purpose: input.purpose,
          method,
          witnessName: sealed.witnessName,
          guardianName: sealed.guardianName,
          guardianRelationship: input.guardianRelationship ?? null,
          status: 'granted',
          expiresAt: input.expiresAt ?? null,
          notes: sealed.notes,
          wordingVersion,
          wordingSha256,
          wordingSnapshot,
        }),
      )
      .returning();
    const created = expectRow(inserted[0], 'consent record');
    await recordAudit(
      {
        action: 'consent.recorded',
        resourceType: 'consent',
        resourceId: created.id,
        result: 'success',
        after: {
          data: {
            method,
            wordingVersion,
            wordingSha256,
            guardianRelationship: input.guardianRelationship ?? null,
            hasClient: input.clientId !== undefined,
          },
          allow: [
            'method',
            'wordingVersion',
            'wordingSha256',
            'guardianRelationship',
            'hasClient',
          ],
        },
      },
      tx,
    );
    return created;
  });
  const [row] = await openConsentRows(scope.organisationId, [stored]);
  return expectRow(row, 'consent record');
}

export async function withdrawConsent(id: string): Promise<ConsentRow> {
  const ctx = requireTenantContext();
  requireAny(subjectFromContext(ctx), CONSENT_WRITE_PERMISSIONS);
  const scope = currentScope();
  if (isApplicantOnlyRoleSet(ctx.roles)) {
    const owner = await scope.db
      .select({ subjectUserId: consentRecords.subjectUserId })
      .from(consentRecords)
      .where(scope.where(consentRecords.organisationId, eq(consentRecords.id, id)))
      .limit(1);
    // A missing row is refused the same way as a foreign one.
    await refuseForeignSubject(ctx, owner[0]?.subjectUserId, 'consent.withdrawn', id);
  }
  const now = new Date();
  const stored = await scope.db.transaction(async (tx) => {
    const updated = await tx
      .update(consentRecords)
      .set({ status: 'withdrawn', revokedAt: now })
      .where(
        scope.where(
          consentRecords.organisationId,
          eq(consentRecords.id, id),
          ne(consentRecords.status, 'withdrawn'),
        ),
      )
      .returning();
    const withdrawn = updated[0];
    if (!withdrawn) {
      // Already withdrawn: the date the person withdrew must not move.
      const [earlier] = await tx
        .select()
        .from(consentRecords)
        .where(scope.where(consentRecords.organisationId, eq(consentRecords.id, id)))
        .limit(1);
      if (!earlier) throw new AuthorizationError('POLICY_DENIED');
      return earlier;
    }

    // Downstream effect (#41): withdrawing a consent immediately revokes any
    // pending or active representative authorisations backed by that grant.
    const revokedReps = await tx
      .update(representativeAuthorisations)
      .set({ status: 'revoked', revokedAt: now })
      .where(
        and(
          eq(representativeAuthorisations.organisationId, scope.organisationId),
          eq(representativeAuthorisations.consentRecordId, id),
          inArray(representativeAuthorisations.status, ['pending', 'active']),
        ),
      )
      .returning({ id: representativeAuthorisations.id });

    await recordAudit(
      {
        action: 'consent.withdrawn',
        resourceType: 'consent',
        resourceId: id,
        result: 'success',
        after: {
          data: { revokedRepresentativeCount: revokedReps.length },
          allow: ['revokedRepresentativeCount'],
        },
      },
      tx,
    );

    for (const rep of revokedReps) {
      await recordAudit(
        {
          action: 'representative.revoked',
          resourceType: 'representative_authorisation',
          resourceId: rep.id,
          result: 'success',
          reason: 'consent.withdrawn',
        },
        tx,
      );
    }

    return withdrawn;
  });
  const [row] = await openConsentRows(scope.organisationId, [stored]);
  return expectRow(row, 'consent record');
}

export async function listConsents(subjectUserId: string): Promise<ConsentRow[]> {
  const ctx = requireTenantContext();
  requireAny(subjectFromContext(ctx), CONSENT_READ_PERMISSIONS);
  await refuseForeignSubject(ctx, subjectUserId, 'consent.viewed', null);
  const scope = currentScope();
  const rows = await scope.db
    .select()
    .from(consentRecords)
    .where(
      scope.where(
        consentRecords.organisationId,
        eq(consentRecords.subjectUserId, subjectUserId),
      ),
    )
    .orderBy(asc(consentRecords.grantedAt));
  return openConsentRows(scope.organisationId, rows);
}

/** List consent grants recorded against a non-account client person record (staff only). */
export async function listConsentsForClient(clientId: string): Promise<ConsentRow[]> {
  const ctx = requireTenantContext();
  requireAny(subjectFromContext(ctx), CONSENT_READ_PERMISSIONS);
  await refuseForeignSubject(ctx, null, 'consent.viewed', null, true);
  await assertTenantClient(clientId);
  const scope = currentScope();
  const rows = await scope.db
    .select()
    .from(consentRecords)
    .where(
      scope.where(consentRecords.organisationId, eq(consentRecords.clientId, clientId)),
    )
    .orderBy(asc(consentRecords.grantedAt));
  return openConsentRows(scope.organisationId, rows);
}

/** True when a live (granted, unexpired, unrevoked) grant exists. */
export async function hasLiveConsent(
  subjectUserId: string,
  purpose: string,
): Promise<boolean> {
  const ctx = requireTenantContext();
  requireAny(subjectFromContext(ctx), CONSENT_READ_PERMISSIONS);
  const scope = currentScope();
  const now = new Date();
  const rows = await scope.db
    .select({ id: consentRecords.id })
    .from(consentRecords)
    .where(
      scope.where(
        consentRecords.organisationId,
        eq(consentRecords.subjectUserId, subjectUserId),
        eq(consentRecords.purpose, purpose),
        eq(consentRecords.status, 'granted'),
        isNull(consentRecords.revokedAt),
        or(isNull(consentRecords.expiresAt), gt(consentRecords.expiresAt, now)),
      ),
    )
    .limit(1);
  return rows.length > 0;
}
