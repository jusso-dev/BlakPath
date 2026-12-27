import { and, asc, desc, eq, ilike, inArray, isNull, or, sql } from 'drizzle-orm';
import { db } from '@/db/client';
import { aiGovernanceApprovals, featureFlags, organisations } from '@/db/schema';
import { recordPlatformAudit } from '@/domains/audit/service';
import {
  FEATURE_FLAG_CATALOG,
  FEATURE_FLAG_KEYS,
  operatorCanSetFlag,
  type FeatureFlagKey,
} from './catalog';
import {
  FeatureFlagGovernanceError,
  FeatureFlagOrganisationNotFoundError,
} from './errors';
import {
  clearFeatureFlagOverrideSchema,
  setFeatureFlagSchema,
  type ClearFeatureFlagOverrideInput,
  type SetFeatureFlagInput,
} from './schemas';

/**
 * Platform-operator feature-flag management.
 *
 * Platform defaults (`organisation_id IS NULL`) and per-organisation overrides
 * are managed here and audited onto the platform audit chain (null organisation
 * id). Reads only touch flag rows, organisation directory metadata, and
 * approval presence — never tenant case data or PII.
 *
 * GOVERNANCE INVARIANT: `aiFeatures` can NEVER be enabled by a platform
 * operator. Only an organisation administrator with step-up authentication and
 * a recorded governance approval can opt in (`/api/settings/ai-features`).
 * Operators may inspect status and disable `aiFeatures` as a safety kill switch.
 */

export interface OperatorActor {
  readonly actorUserId: string;
  readonly sessionId: string;
  readonly correlationId: string;
  readonly requestId: string;
  readonly ipAddress?: string | undefined;
  readonly userAgent?: string | undefined;
}

export interface OperatorOrganisationSummary {
  readonly id: string;
  readonly legalName: string;
  readonly slug: string;
  readonly status: string;
  readonly hasAiGovernanceApproval: boolean;
}

export interface OperatorPlatformDefaultView {
  readonly key: FeatureFlagKey;
  readonly enabled: boolean;
  readonly hasStoredRow: boolean;
  readonly updatedAt: string | null;
}

export interface OperatorFeatureFlagOverrideView {
  readonly id: string;
  readonly key: FeatureFlagKey;
  readonly organisationId: string;
  readonly organisationName: string;
  readonly organisationSlug: string;
  readonly organisationStatus: string;
  readonly enabled: boolean;
  readonly hasAiGovernanceApproval: boolean;
  readonly updatedAt: string;
}

export interface ListOperatorFeatureFlagsOptions {
  readonly q?: string | null | undefined;
}

export interface OperatorFeatureFlagsSnapshot {
  readonly platformDefaults: readonly OperatorPlatformDefaultView[];
  readonly overrides: readonly OperatorFeatureFlagOverrideView[];
  readonly organisations: readonly OperatorOrganisationSummary[];
  readonly organisationsTruncated: boolean;
}

const KNOWN_KEYS = new Set<string>(FEATURE_FLAG_KEYS);
const ORG_LIST_LIMIT = 500;

function isFeatureFlagKey(value: string): value is FeatureFlagKey {
  return KNOWN_KEYS.has(value);
}

function escapeLike(value: string): string {
  return value.replaceAll('\\', '\\\\').replaceAll('%', '\\%').replaceAll('_', '\\_');
}

/**
 * Read current platform defaults, organisation overrides, and organisation
 * directory metadata for the platform operator console.
 */
export async function listOperatorFeatureFlags(
  options?: ListOperatorFeatureFlagsOptions,
): Promise<OperatorFeatureFlagsSnapshot> {
  const query = options?.q?.trim() ?? '';
  const orgQuery = db
    .select({
      id: organisations.id,
      legalName: organisations.legalName,
      slug: organisations.slug,
      status: organisations.status,
    })
    .from(organisations);

  const filteredOrgQuery = query
    ? orgQuery.where(
        or(
          ilike(organisations.legalName, `%${escapeLike(query)}%`),
          ilike(organisations.slug, `%${escapeLike(query)}%`),
        ),
      )
    : orgQuery;

  const [orgRowsRaw, flagRows, approvalRows] = await Promise.all([
    filteredOrgQuery.orderBy(asc(organisations.legalName)).limit(ORG_LIST_LIMIT + 1),
    db
      .select({
        id: featureFlags.id,
        organisationId: featureFlags.organisationId,
        key: featureFlags.key,
        enabled: featureFlags.enabled,
        updatedAt: featureFlags.updatedAt,
      })
      .from(featureFlags)
      .where(inArray(featureFlags.key, [...FEATURE_FLAG_KEYS]))
      .orderBy(desc(featureFlags.updatedAt)),
    db
      .selectDistinct({ organisationId: aiGovernanceApprovals.organisationId })
      .from(aiGovernanceApprovals),
  ]);

  const organisationsTruncated = orgRowsRaw.length > ORG_LIST_LIMIT;
  const orgRows = organisationsTruncated
    ? orgRowsRaw.slice(0, ORG_LIST_LIMIT)
    : orgRowsRaw;

  const approvedOrgs = new Set(approvalRows.map((row) => row.organisationId));
  const orgById = new Map(orgRows.map((org) => [org.id, org]));

  // Ensure active overrides are never hidden when organisations exceed the
  // picker page cap or when the operator filters the organisation dropdown.
  const missingOverrideOrgIds = [
    ...new Set(
      flagRows
        .map((row) => row.organisationId)
        .filter((id): id is string => id !== null && !orgById.has(id)),
    ),
  ];
  if (missingOverrideOrgIds.length > 0) {
    const extraOrgs = await db
      .select({
        id: organisations.id,
        legalName: organisations.legalName,
        slug: organisations.slug,
        status: organisations.status,
      })
      .from(organisations)
      .where(inArray(organisations.id, missingOverrideOrgIds));
    for (const org of extraOrgs) {
      orgById.set(org.id, org);
    }
  }

  const platformRowByKey = new Map<
    FeatureFlagKey,
    { enabled: boolean; updatedAt: Date }
  >();
  const overrides: OperatorFeatureFlagOverrideView[] = [];

  for (const row of flagRows) {
    if (!isFeatureFlagKey(row.key)) continue;
    if (row.organisationId === null) {
      if (!platformRowByKey.has(row.key)) {
        platformRowByKey.set(row.key, {
          enabled: row.enabled,
          updatedAt: row.updatedAt,
        });
      }
      continue;
    }
    const org = orgById.get(row.organisationId);
    if (!org) continue;
    overrides.push({
      id: row.id,
      key: row.key,
      organisationId: row.organisationId,
      organisationName: org.legalName,
      organisationSlug: org.slug,
      organisationStatus: org.status,
      enabled: row.enabled,
      hasAiGovernanceApproval: approvedOrgs.has(row.organisationId),
      updatedAt: row.updatedAt.toISOString(),
    });
  }

  overrides.sort((a, b) => {
    const byOrg = a.organisationName.localeCompare(b.organisationName);
    return byOrg !== 0 ? byOrg : a.key.localeCompare(b.key);
  });

  const platformDefaults: OperatorPlatformDefaultView[] = FEATURE_FLAG_CATALOG.map(
    (def) => {
      const stored = platformRowByKey.get(def.key);
      return {
        key: def.key,
        enabled: stored ? stored.enabled : def.defaultEnabled,
        hasStoredRow: Boolean(stored),
        updatedAt: stored ? stored.updatedAt.toISOString() : null,
      };
    },
  );

  const orgSummaries: OperatorOrganisationSummary[] = orgRows.map((org) => ({
    id: org.id,
    legalName: org.legalName,
    slug: org.slug,
    status: org.status,
    hasAiGovernanceApproval: approvedOrgs.has(org.id),
  }));

  return {
    platformDefaults,
    overrides,
    organisations: orgSummaries,
    organisationsTruncated,
  };
}

/**
 * Set a platform default (`organisationId: null`) or an organisation override.
 * Refuses enabling `aiFeatures` and records a denied platform audit entry.
 */
export async function setOperatorFeatureFlag(
  raw: SetFeatureFlagInput,
  actor: OperatorActor,
): Promise<{
  readonly key: FeatureFlagKey;
  readonly organisationId: string | null;
  readonly enabled: boolean;
  readonly changed: boolean;
}> {
  const input = setFeatureFlagSchema.parse(raw);
  const scope = input.organisationId ? 'organisation' : 'platform';

  if (!operatorCanSetFlag(input.key, input.organisationId, input.enabled)) {
    await recordPlatformAudit({
      action: 'admin.feature_flag_changed',
      resourceType: 'feature_flag',
      resourceId: input.key,
      result: 'denied',
      reason: 'ai_features.governance_required',
      actorUserId: actor.actorUserId,
      actingRole: 'platform-operator',
      sessionId: actor.sessionId,
      correlationId: actor.correlationId,
      requestId: actor.requestId,
      ipAddress: actor.ipAddress ?? null,
      userAgent: actor.userAgent ?? null,
      after: {
        data: {
          key: input.key,
          scope,
          organisationId: input.organisationId,
          enabled: input.enabled,
        },
        allow: ['key', 'scope', 'organisationId', 'enabled'],
      },
    });
    throw new FeatureFlagGovernanceError();
  }

  if (input.organisationId !== null) {
    const orgId = input.organisationId;
    const [org] = await db
      .select({ id: organisations.id })
      .from(organisations)
      .where(eq(organisations.id, orgId))
      .limit(1);
    if (!org) throw new FeatureFlagOrganisationNotFoundError();

    const lockName = `feature-flag:org:${orgId}:${input.key}`;
    const changed = await db.transaction(async (tx) => {
      await tx.execute(sql`select pg_advisory_xact_lock(hashtext(${lockName}))`);
      const existing = await tx
        .select({ id: featureFlags.id, enabled: featureFlags.enabled })
        .from(featureFlags)
        .where(
          and(eq(featureFlags.organisationId, orgId), eq(featureFlags.key, input.key)),
        )
        .limit(1);
      const current = existing[0];
      if (current && current.enabled === input.enabled) {
        return false;
      }

      const now = new Date();
      await tx
        .insert(featureFlags)
        .values({
          organisationId: orgId,
          key: input.key,
          enabled: input.enabled,
        })
        .onConflictDoUpdate({
          target: [featureFlags.organisationId, featureFlags.key],
          set: { enabled: input.enabled, updatedAt: now },
        });

      await recordPlatformAudit(
        {
          action: 'admin.feature_flag_changed',
          resourceType: 'feature_flag',
          resourceId: input.key,
          result: 'success',
          reason: 'feature_flag.tenant_override_updated',
          actorUserId: actor.actorUserId,
          actingRole: 'platform-operator',
          sessionId: actor.sessionId,
          correlationId: actor.correlationId,
          requestId: actor.requestId,
          ipAddress: actor.ipAddress ?? null,
          userAgent: actor.userAgent ?? null,
          before: {
            data: {
              key: input.key,
              scope,
              organisationId: orgId,
              overridePresent: Boolean(current),
              enabled: current ? current.enabled : null,
            },
            allow: ['key', 'scope', 'organisationId', 'overridePresent', 'enabled'],
          },
          after: {
            data: {
              key: input.key,
              scope,
              organisationId: orgId,
              overridePresent: true,
              enabled: input.enabled,
            },
            allow: ['key', 'scope', 'organisationId', 'overridePresent', 'enabled'],
          },
        },
        tx,
      );
      return true;
    });

    return {
      key: input.key,
      organisationId: orgId,
      enabled: input.enabled,
      changed,
    };
  }

  // Platform default (organisation_id IS NULL): Postgres does not treat NULLs
  // as equal in a standard unique index, so serialise per key with a
  // transaction-scoped advisory lock and update-or-insert explicitly.
  const lockName = `feature-flag:platform:${input.key}`;
  const changed = await db.transaction(async (tx) => {
    await tx.execute(sql`select pg_advisory_xact_lock(hashtext(${lockName}))`);
    const existing = await tx
      .select({ id: featureFlags.id, enabled: featureFlags.enabled })
      .from(featureFlags)
      .where(and(isNull(featureFlags.organisationId), eq(featureFlags.key, input.key)))
      .orderBy(desc(featureFlags.updatedAt));

    const current = existing[0];
    if (existing.length === 1 && current && current.enabled === input.enabled) {
      return false;
    }

    const now = new Date();
    if (existing.length > 0 && current) {
      await tx
        .update(featureFlags)
        .set({ enabled: input.enabled, updatedAt: now })
        .where(eq(featureFlags.id, current.id));
      const duplicateIds = existing.slice(1).map((row) => row.id);
      if (duplicateIds.length > 0) {
        await tx
          .delete(featureFlags)
          .where(
            and(
              isNull(featureFlags.organisationId),
              eq(featureFlags.key, input.key),
              inArray(featureFlags.id, duplicateIds),
            ),
          );
      }
    } else {
      await tx.insert(featureFlags).values({
        organisationId: null,
        key: input.key,
        enabled: input.enabled,
      });
    }

    await recordPlatformAudit(
      {
        action: 'admin.feature_flag_changed',
        resourceType: 'feature_flag',
        resourceId: input.key,
        result: 'success',
        reason: 'feature_flag.platform_default_updated',
        actorUserId: actor.actorUserId,
        actingRole: 'platform-operator',
        sessionId: actor.sessionId,
        correlationId: actor.correlationId,
        requestId: actor.requestId,
        ipAddress: actor.ipAddress ?? null,
        userAgent: actor.userAgent ?? null,
        before: {
          data: {
            key: input.key,
            scope,
            organisationId: null,
            overridePresent: Boolean(current),
            enabled: current ? current.enabled : null,
          },
          allow: ['key', 'scope', 'organisationId', 'overridePresent', 'enabled'],
        },
        after: {
          data: {
            key: input.key,
            scope,
            organisationId: null,
            overridePresent: true,
            enabled: input.enabled,
          },
          allow: ['key', 'scope', 'organisationId', 'overridePresent', 'enabled'],
        },
      },
      tx,
    );
    return true;
  });

  return {
    key: input.key,
    organisationId: null,
    enabled: input.enabled,
    changed,
  };
}

/**
 * Remove a per-organisation override (so the tenant falls back to the platform
 * default) or remove a stored platform default row (for example, lifting a
 * platform-wide `aiFeatures` emergency disable back to tenant opt-in).
 * Audited on the platform chain when a row is actually removed.
 */
export async function clearOrganisationFeatureFlagOverride(
  raw: ClearFeatureFlagOverrideInput,
  actor: OperatorActor,
): Promise<{
  readonly key: FeatureFlagKey;
  readonly organisationId: string | null;
  readonly cleared: boolean;
}> {
  const input = clearFeatureFlagOverrideSchema.parse(raw);

  if (input.organisationId === null) {
    const lockName = `feature-flag:platform:${input.key}`;
    const cleared = await db.transaction(async (tx) => {
      await tx.execute(sql`select pg_advisory_xact_lock(hashtext(${lockName}))`);
      const deleted = await tx
        .delete(featureFlags)
        .where(and(isNull(featureFlags.organisationId), eq(featureFlags.key, input.key)))
        .returning({ id: featureFlags.id, enabled: featureFlags.enabled });

      const removed = deleted[0];
      if (!removed) return false;

      await recordPlatformAudit(
        {
          action: 'admin.feature_flag_changed',
          resourceType: 'feature_flag',
          resourceId: input.key,
          result: 'success',
          reason: 'feature_flag.platform_default_cleared',
          actorUserId: actor.actorUserId,
          actingRole: 'platform-operator',
          sessionId: actor.sessionId,
          correlationId: actor.correlationId,
          requestId: actor.requestId,
          ipAddress: actor.ipAddress ?? null,
          userAgent: actor.userAgent ?? null,
          before: {
            data: {
              key: input.key,
              scope: 'platform',
              organisationId: null,
              overridePresent: true,
              enabled: removed.enabled,
            },
            allow: ['key', 'scope', 'organisationId', 'overridePresent', 'enabled'],
          },
          after: {
            data: {
              key: input.key,
              scope: 'platform',
              organisationId: null,
              overridePresent: false,
              enabled: null,
            },
            allow: ['key', 'scope', 'organisationId', 'overridePresent', 'enabled'],
          },
        },
        tx,
      );
      return true;
    });

    return {
      key: input.key,
      organisationId: null,
      cleared,
    };
  }

  const orgId = input.organisationId;
  const [org] = await db
    .select({ id: organisations.id })
    .from(organisations)
    .where(eq(organisations.id, orgId))
    .limit(1);
  if (!org) throw new FeatureFlagOrganisationNotFoundError();

  const lockName = `feature-flag:org:${orgId}:${input.key}`;
  const cleared = await db.transaction(async (tx) => {
    await tx.execute(sql`select pg_advisory_xact_lock(hashtext(${lockName}))`);
    const deleted = await tx
      .delete(featureFlags)
      .where(and(eq(featureFlags.organisationId, orgId), eq(featureFlags.key, input.key)))
      .returning({ id: featureFlags.id, enabled: featureFlags.enabled });

    const removed = deleted[0];
    if (!removed) return false;

    await recordPlatformAudit(
      {
        action: 'admin.feature_flag_changed',
        resourceType: 'feature_flag',
        resourceId: input.key,
        result: 'success',
        reason: 'feature_flag.override_cleared',
        actorUserId: actor.actorUserId,
        actingRole: 'platform-operator',
        sessionId: actor.sessionId,
        correlationId: actor.correlationId,
        requestId: actor.requestId,
        ipAddress: actor.ipAddress ?? null,
        userAgent: actor.userAgent ?? null,
        before: {
          data: {
            key: input.key,
            scope: 'organisation',
            organisationId: orgId,
            overridePresent: true,
            enabled: removed.enabled,
          },
          allow: ['key', 'scope', 'organisationId', 'overridePresent', 'enabled'],
        },
        after: {
          data: {
            key: input.key,
            scope: 'organisation',
            organisationId: orgId,
            overridePresent: false,
            enabled: null,
          },
          allow: ['key', 'scope', 'organisationId', 'overridePresent', 'enabled'],
        },
      },
      tx,
    );
    return true;
  });

  return {
    key: input.key,
    organisationId: orgId,
    cleared,
  };
}
