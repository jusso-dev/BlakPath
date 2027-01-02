import { and, desc, eq, gt, isNull, ne, or } from 'drizzle-orm';
import { alias } from 'drizzle-orm/pg-core';
import { z, ZodError } from 'zod';
import { consentRecords, representativeAuthorisations, users } from '@/db/schema';
import { currentScope } from '@/db/tenant-db';
import { expectRow } from '@/db/expect-row';
import { recordAudit } from '@/domains/audit/service';
import { assertKnownAccount } from '@/domains/consent/service';
import { requireTenantContext } from '@/lib/tenancy/context';
import { requireAny, subjectFromContext } from '@/lib/permissions/check';
import { AuthorizationError } from '@/lib/permissions/errors';
import { isApplicantOnlyRoleSet } from '@/lib/permissions/roles';
import {
  REPRESENTATIVE_ACCESS_PERMISSIONS,
  REPRESENTATIVE_LIST_PERMISSIONS,
} from './permissions';

/**
 * Representative access — consent-backed, time-boxed, revocable.
 *
 * A representative (parent, advocate) acts for a subject user. Activation
 * REQUIRES a live consent grant (`hasLiveConsent` semantics inlined here so
 * the check and the state change share one scope): granted status, unrevoked,
 * unexpired. Purpose is fixed to `representative-access`. No consent, no
 * access — the check runs on request AND on activation.
 */

export type RepresentativeRow = typeof representativeAuthorisations.$inferSelect;

const UUID_PATTERN = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

const requestSchema = z.object({
  subjectUserId: z.uuid(),
  representativeUserId: z.uuid(),
  purpose: z.string().trim().min(1).max(500),
  consentRecordId: z.uuid(),
  expiresAt: z.coerce.date().optional(),
});

async function liveConsent(
  scope: ReturnType<typeof currentScope>,
  consentRecordId: string,
  subjectUserId: string,
): Promise<boolean> {
  const now = new Date();
  const rows = await scope.db
    .select({ id: consentRecords.id })
    .from(consentRecords)
    .where(
      and(
        eq(consentRecords.organisationId, scope.organisationId),
        eq(consentRecords.id, consentRecordId),
        eq(consentRecords.subjectUserId, subjectUserId),
        eq(consentRecords.purpose, 'representative-access'),
        eq(consentRecords.status, 'granted'),
      ),
    )
    .limit(1);
  const row = rows[0];
  if (!row) return false;
  const full = await scope.db
    .select()
    .from(consentRecords)
    .where(
      and(
        eq(consentRecords.organisationId, scope.organisationId),
        eq(consentRecords.id, consentRecordId),
      ),
    )
    .limit(1);
  const record = full[0];
  if (!record || record.revokedAt) return false;
  if (record.expiresAt && record.expiresAt.getTime() <= now.getTime()) return false;
  return true;
}

/**
 * The representative must be known to this organisation. An unknown id and
 * another organisation's person get the same refusal, so neither is revealed.
 */
async function requireKnownRepresentative(
  representativeUserId: string,
  action: 'representative.requested' | 'representative.activated',
  resourceId: string | null,
): Promise<void> {
  try {
    await assertKnownAccount(representativeUserId);
  } catch (error) {
    if (error instanceof AuthorizationError) {
      await recordAudit({
        action,
        resourceType: 'representative_authorisation',
        resourceId,
        result: 'denied',
        reason: 'representative.unknown_account',
      });
    }
    throw error;
  }
}

export async function requestRepresentativeAccess(
  raw: z.input<typeof requestSchema>,
): Promise<RepresentativeRow> {
  const ctx = requireTenantContext();
  requireAny(subjectFromContext(ctx), REPRESENTATIVE_ACCESS_PERMISSIONS);
  const input = requestSchema.parse(raw);
  if (input.expiresAt && input.expiresAt.getTime() <= Date.now()) {
    throw new ZodError([
      {
        code: 'custom',
        path: ['expiresAt'],
        message: 'Expiry time must be in the future.',
      },
    ]);
  }
  if (input.subjectUserId === input.representativeUserId) {
    throw new AuthorizationError('POLICY_DENIED');
  }
  // Applicant portal accounts may only manage representative access for
  // themselves; staff act on a person's behalf.
  if (isApplicantOnlyRoleSet(ctx.roles) && input.subjectUserId !== ctx.userId) {
    await recordAudit({
      action: 'representative.requested',
      resourceType: 'representative_authorisation',
      resourceId: null,
      result: 'denied',
      reason: 'representative.subject_not_self',
    });
    throw new AuthorizationError('POLICY_DENIED');
  }
  const scope = currentScope();
  if (!(await liveConsent(scope, input.consentRecordId, input.subjectUserId))) {
    await recordAudit({
      action: 'representative.requested',
      resourceType: 'representative_authorisation',
      resourceId: null,
      result: 'denied',
      reason: 'representative.no_live_consent',
    });
    throw new AuthorizationError('POLICY_DENIED');
  }
  await requireKnownRepresentative(
    input.representativeUserId,
    'representative.requested',
    null,
  );
  return scope.db.transaction(async (tx) => {
    const inserted = await tx
      .insert(representativeAuthorisations)
      .values(
        scope.insertValues({
          subjectUserId: input.subjectUserId,
          representativeUserId: input.representativeUserId,
          purpose: input.purpose,
          status: 'pending',
          expiresAt: input.expiresAt ?? null,
          consentRecordId: input.consentRecordId,
        }),
      )
      .returning();
    const row = expectRow(inserted[0], 'representative authorisation');
    await recordAudit(
      {
        action: 'representative.requested',
        resourceType: 'representative_authorisation',
        resourceId: row.id,
        result: 'success',
      },
      tx,
    );
    return row;
  });
}

export async function activateRepresentativeAccess(
  id: string,
): Promise<RepresentativeRow> {
  const ctx = requireTenantContext();
  requireAny(subjectFromContext(ctx), REPRESENTATIVE_ACCESS_PERMISSIONS);
  if (!UUID_PATTERN.test(id)) throw new AuthorizationError('POLICY_DENIED');
  const scope = currentScope();
  const rows = await scope.db
    .select()
    .from(representativeAuthorisations)
    .where(
      scope.where(
        representativeAuthorisations.organisationId,
        eq(representativeAuthorisations.id, id),
      ),
    )
    .limit(1);
  const existing = scope.assertOwned(rows[0]);
  if (!existing || existing.status !== 'pending')
    throw new AuthorizationError('POLICY_DENIED');
  if (isApplicantOnlyRoleSet(ctx.roles) && existing.subjectUserId !== ctx.userId) {
    await recordAudit({
      action: 'representative.activated',
      resourceType: 'representative_authorisation',
      resourceId: id,
      result: 'denied',
      reason: 'representative.subject_not_self',
    });
    throw new AuthorizationError('POLICY_DENIED');
  }
  if (existing.expiresAt && existing.expiresAt.getTime() <= Date.now()) {
    await recordAudit({
      action: 'representative.activated',
      resourceType: 'representative_authorisation',
      resourceId: id,
      result: 'denied',
      reason: 'representative.expired',
    });
    throw new AuthorizationError('POLICY_DENIED');
  }
  if (!existing.consentRecordId) {
    await recordAudit({
      action: 'representative.activated',
      resourceType: 'representative_authorisation',
      resourceId: id,
      result: 'denied',
      reason: 'representative.consent_lapsed',
    });
    throw new AuthorizationError('POLICY_DENIED');
  }

  // Requests made before this was checked may name anyone.
  await requireKnownRepresentative(
    existing.representativeUserId,
    'representative.activated',
    id,
  );

  const consentRecordId = existing.consentRecordId;
  // Serialize against concurrent `withdrawConsent` using the same lock order
  // (consent_records -> representative_authorisations) so withdrawal and
  // activation cannot race or deadlock.
  const outcome = await scope.db.transaction(async (tx) => {
    const now = new Date();
    const consentRows = await tx
      .select({
        id: consentRecords.id,
        status: consentRecords.status,
        revokedAt: consentRecords.revokedAt,
        expiresAt: consentRecords.expiresAt,
      })
      .from(consentRecords)
      .where(
        and(
          eq(consentRecords.organisationId, scope.organisationId),
          eq(consentRecords.id, consentRecordId),
          eq(consentRecords.subjectUserId, existing.subjectUserId),
          eq(consentRecords.purpose, 'representative-access'),
          eq(consentRecords.status, 'granted'),
        ),
      )
      .for('update');
    const consent = consentRows[0];
    if (
      !consent ||
      consent.revokedAt ||
      (consent.expiresAt && consent.expiresAt.getTime() <= now.getTime())
    ) {
      return { kind: 'consent_lapsed' as const };
    }

    const updated = await tx
      .update(representativeAuthorisations)
      .set({ status: 'active', grantedAt: now })
      .where(
        scope.where(
          representativeAuthorisations.organisationId,
          eq(representativeAuthorisations.id, id),
          eq(representativeAuthorisations.status, 'pending'),
          or(
            isNull(representativeAuthorisations.expiresAt),
            gt(representativeAuthorisations.expiresAt, now),
          ),
        ),
      )
      .returning();
    const row = updated[0];
    if (!row) return { kind: 'not_pending' as const };

    await recordAudit(
      {
        action: 'representative.activated',
        resourceType: 'representative_authorisation',
        resourceId: id,
        result: 'success',
      },
      tx,
    );
    return { kind: 'activated' as const, row };
  });

  if (outcome.kind === 'consent_lapsed') {
    await recordAudit({
      action: 'representative.activated',
      resourceType: 'representative_authorisation',
      resourceId: id,
      result: 'denied',
      reason: 'representative.consent_lapsed',
    });
    throw new AuthorizationError('POLICY_DENIED');
  }
  if (outcome.kind !== 'activated') {
    throw new AuthorizationError('POLICY_DENIED');
  }
  return outcome.row;
}

export async function revokeRepresentativeAccess(id: string): Promise<RepresentativeRow> {
  const ctx = requireTenantContext();
  requireAny(subjectFromContext(ctx), REPRESENTATIVE_ACCESS_PERMISSIONS);
  if (!UUID_PATTERN.test(id)) throw new AuthorizationError('POLICY_DENIED');
  const scope = currentScope();
  if (isApplicantOnlyRoleSet(ctx.roles)) {
    const owner = await scope.db
      .select({ subjectUserId: representativeAuthorisations.subjectUserId })
      .from(representativeAuthorisations)
      .where(
        scope.where(
          representativeAuthorisations.organisationId,
          eq(representativeAuthorisations.id, id),
        ),
      )
      .limit(1);
    // A missing row is refused the same way as a foreign one.
    if (owner[0]?.subjectUserId !== ctx.userId) {
      await recordAudit({
        action: 'representative.revoked',
        resourceType: 'representative_authorisation',
        resourceId: id,
        result: 'denied',
        reason: 'representative.subject_not_self',
      });
      throw new AuthorizationError('POLICY_DENIED');
    }
  }
  return scope.db.transaction(async (tx) => {
    const updated = await tx
      .update(representativeAuthorisations)
      .set({ status: 'revoked', revokedAt: new Date() })
      .where(
        scope.where(
          representativeAuthorisations.organisationId,
          eq(representativeAuthorisations.id, id),
          ne(representativeAuthorisations.status, 'revoked'),
        ),
      )
      .returning();
    const row = updated[0];
    if (!row) {
      // Already revoked: the date access ended must not move.
      const [earlier] = await tx
        .select()
        .from(representativeAuthorisations)
        .where(
          scope.where(
            representativeAuthorisations.organisationId,
            eq(representativeAuthorisations.id, id),
          ),
        )
        .limit(1);
      if (!earlier) throw new AuthorizationError('POLICY_DENIED');
      return earlier;
    }
    await recordAudit(
      {
        action: 'representative.revoked',
        resourceType: 'representative_authorisation',
        resourceId: id,
        result: 'success',
      },
      tx,
    );
    return row;
  });
}

/** An authorisation with the names of both people, so nobody approves an id. */
export interface NamedRepresentative extends RepresentativeRow {
  subjectName: string;
  representativeName: string;
}

/** List representative authorisations in the active organisation. */
export async function listRepresentativeAuthorisations(): Promise<NamedRepresentative[]> {
  const ctx = requireTenantContext();
  requireAny(subjectFromContext(ctx), REPRESENTATIVE_LIST_PERMISSIONS);
  const scope = currentScope();
  const subjects = alias(users, 'subjects');
  const representatives = alias(users, 'representatives');
  const rows = await scope.db
    .select({
      row: representativeAuthorisations,
      subjectName: subjects.name,
      representativeName: representatives.name,
    })
    .from(representativeAuthorisations)
    .innerJoin(subjects, eq(subjects.id, representativeAuthorisations.subjectUserId))
    .innerJoin(
      representatives,
      eq(representatives.id, representativeAuthorisations.representativeUserId),
    )
    .where(scope.where(representativeAuthorisations.organisationId))
    .orderBy(desc(representativeAuthorisations.createdAt));
  return rows.map(({ row, ...names }) => ({ ...row, ...names }));
}
