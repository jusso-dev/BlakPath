import { inArray, isNull } from 'drizzle-orm';
import { z, ZodError } from 'zod';
import { applications } from '@/db/schema';
import {
  ExternalReferenceConflictError,
  createApplication,
} from '@/domains/applications/service';
import { createApplicationSchema } from '@/domains/applications/schemas';
import { recordAudit } from '@/domains/audit/service';
import { requireTenantContext } from '@/lib/tenancy/context';
import {
  hasPermission,
  requirePermission,
  subjectFromContext,
} from '@/lib/permissions/check';
import { AuthorizationError } from '@/lib/permissions/errors';
import {
  APPLICANT_PORTAL_ROLE_SLUGS,
  isApplicantOnlyRoleSet,
} from '@/lib/permissions/roles';
import { currentScope } from '@/db/tenant-db';

/**
 * Legacy bulk import — tenant-scoped, permission-checked, audited, and
 * idempotent when rows supply an `externalReference`.
 *
 * Imports land as `draft` matters through the normal `createApplication`
 * path, so every record is validated, tenant-bound, and individually audited.
 * Nothing here transitions, decides, or finalises — imported matters enter at
 * intake states only. Each API call caps at 100 rows; larger CSV migrations
 * stream sequentially in 100-row batches from the Imports workspace. `dryRun`
 * validates every row and checks existing `externalReference` matches without
 * writing.
 */

const importRowSchema = createApplicationSchema;
const importBatchSchema = z.object({
  rows: z.array(importRowSchema).min(1).max(100),
  dryRun: z.boolean().optional(),
});

export interface ImportResult {
  dryRun: boolean;
  total: number;
  created: number;
  /** Present when rows include `externalReference` values checked for idempotency. */
  skipped?: number;
  failures: { index: number; error: string }[];
}

function clientSafeRowError(error: unknown): string {
  if (error instanceof ZodError) return 'Row contains invalid fields.';
  if (error instanceof AuthorizationError) return 'Not permitted for this row.';
  return 'Could not import this row.';
}

function isExternalRefUniqueViolation(error: unknown): boolean {
  if (error instanceof ExternalReferenceConflictError) return true;
  let current: unknown = error;
  for (let depth = 0; depth < 4 && current && typeof current === 'object'; depth += 1) {
    const record = current as {
      code?: unknown;
      constraint?: unknown;
      constraint_name?: unknown;
      cause?: unknown;
    };
    const constraint = record.constraint_name ?? record.constraint;
    if (
      record.code === '23505' &&
      constraint === 'applications_org_external_ref_unique'
    ) {
      return true;
    }
    current = record.cause;
  }
  return false;
}

export async function runApplicationImport(raw: unknown): Promise<ImportResult> {
  const ctx = requireTenantContext();
  const subject = subjectFromContext(ctx);
  requirePermission(subject, 'application:create');
  const hasApplicantRole = ctx.roles.some((slug) =>
    (APPLICANT_PORTAL_ROLE_SLUGS as readonly string[]).includes(slug),
  );
  if (
    isApplicantOnlyRoleSet(ctx.roles) ||
    (hasApplicantRole && !hasPermission(subject, 'application:update-intake'))
  ) {
    throw new AuthorizationError('POLICY_DENIED');
  }
  const input = importBatchSchema.parse(raw);
  const scope = currentScope();

  const externalRefs = [
    ...new Set(
      input.rows
        .map((row) => row.externalReference)
        .filter(
          (value): value is string => typeof value === 'string' && value.length > 0,
        ),
    ),
  ];
  const hasExternalRefs = externalRefs.length > 0;
  const seenRefs = new Set<string>();

  if (hasExternalRefs) {
    const existingRows = await scope.db
      .select({ externalReference: applications.externalReference })
      .from(applications)
      .where(
        scope.where(
          applications.organisationId,
          inArray(applications.externalReference, externalRefs),
          isNull(applications.deletedAt),
        ),
      );
    for (const existing of existingRows) {
      if (existing.externalReference) seenRefs.add(existing.externalReference);
    }
  }

  const failures: ImportResult['failures'] = [];
  let created = 0;
  let skipped = 0;

  if (!input.dryRun) {
    for (let i = 0; i < input.rows.length; i += 1) {
      const row = input.rows[i]!;
      if (row.externalReference && seenRefs.has(row.externalReference)) {
        skipped += 1;
        continue;
      }
      try {
        await createApplication(row);
        created += 1;
        if (row.externalReference) seenRefs.add(row.externalReference);
      } catch (error) {
        if (row.externalReference && isExternalRefUniqueViolation(error)) {
          seenRefs.add(row.externalReference);
          skipped += 1;
          continue;
        }
        failures.push({
          index: i,
          error: clientSafeRowError(error),
        });
      }
    }
  } else {
    // Dry run: validate only and count idempotent skips without writing.
    input.rows.forEach((row, i) => {
      try {
        createApplicationSchema.parse(row);
        if (row.externalReference) {
          if (seenRefs.has(row.externalReference)) {
            skipped += 1;
          } else {
            seenRefs.add(row.externalReference);
          }
        }
      } catch (error) {
        failures.push({
          index: i,
          error: clientSafeRowError(error),
        });
      }
    });
  }

  const auditData: Record<string, unknown> = {
    created,
    total: input.rows.length,
    ...(hasExternalRefs ? { skipped } : {}),
  };
  const auditAllow = hasExternalRefs
    ? (['created', 'skipped', 'total'] as const)
    : (['created', 'total'] as const);

  await recordAudit({
    action: 'import.completed',
    resourceType: 'import',
    resourceId: null,
    result: failures.length > 0 ? 'failure' : 'success',
    reason: input.dryRun ? 'import.dry_run' : 'import.committed',
    after: {
      data: auditData,
      allow: [...auditAllow],
    },
  });

  return {
    dryRun: input.dryRun ?? false,
    total: input.rows.length,
    created,
    ...(hasExternalRefs ? { skipped } : {}),
    failures,
  };
}
