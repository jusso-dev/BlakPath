import { randomUUID } from 'node:crypto';
import { asc, eq } from 'drizzle-orm';
import { db, sqlClient } from '@/db/client';
import { organisations } from '@/db/schema';
import { isOrganisationOperational } from '@/lib/tenancy/organisation-status';
import { runBackfillUntilDone } from './backfill';
import { plaintextResidueSql } from './verify';

/**
 * Operator view of the field-encryption backfill, one organisation at a time.
 *
 * A dry run only counts values that are not sealed under the tenant key.
 * Applying seals them and counts again, so the result is checked rather than
 * assumed. Reports carry organisation ids, column names and counts only.
 */

export type BackfillOutcome =
  /** Nothing to seal. */
  | 'clean'
  /** Dry run: unsealed values found. */
  | 'pending'
  /** Applied, and nothing unsealed is left. */
  | 'sealed'
  /** Applied, but some values are still unsealed. */
  | 'incomplete'
  /** Suspended or closed, so its key and records must not be touched. */
  | 'not_operational'
  /** The run stopped. The next organisation is still attempted. */
  | 'failed';

export interface OrganisationBackfillReport {
  readonly organisationId: string;
  readonly outcome: BackfillOutcome;
  readonly rowsSealed: number;
  /** Unsealed values left, by `table.column`. Empty when there are none. */
  readonly unsealed: Readonly<Record<string, number>>;
  readonly error?: string;
}

/** True while any organisation still holds a value that is not sealed. */
export function hasUnsealedValues(
  reports: readonly OrganisationBackfillReport[],
): boolean {
  return reports.some(
    (report) => report.outcome === 'failed' || Object.keys(report.unsealed).length > 0,
  );
}

async function countUnsealed(organisationId: string): Promise<Record<string, number>> {
  const rows = await sqlClient.unsafe<{ column_name: string; residue: number }[]>(
    plaintextResidueSql(organisationId),
  );
  return Object.fromEntries(
    rows
      .filter((row) => Number(row.residue) > 0)
      .map((row) => [row.column_name, Number(row.residue)]),
  );
}

async function reportFor(
  organisation: { id: string; operational: boolean },
  apply: boolean,
): Promise<OrganisationBackfillReport> {
  const organisationId = organisation.id;
  const unsealed = await countUnsealed(organisationId);
  const report = (
    outcome: BackfillOutcome,
    rowsSealed = 0,
    left = unsealed,
  ): OrganisationBackfillReport => ({
    organisationId,
    outcome,
    rowsSealed,
    unsealed: left,
  });

  if (Object.keys(unsealed).length === 0) return report('clean');
  if (!organisation.operational) return report('not_operational');
  if (!apply) return report('pending');

  try {
    const rowsSealed = await runBackfillUntilDone({
      organisationId,
      correlationId: randomUUID(),
    });
    const left = await countUnsealed(organisationId);
    const outcome = Object.keys(left).length === 0 ? 'sealed' : 'incomplete';
    return report(outcome, rowsSealed, left);
  } catch (error) {
    // The class name only: a driver message can quote the row it failed on.
    const name = error instanceof Error ? error.name : 'Error';
    return {
      ...report('failed', 0, await countUnsealed(organisationId)),
      error: name,
    };
  }
}

/** Report on every organisation, or on one. Throws when the one is unknown. */
export async function backfillOrganisations(options: {
  readonly apply: boolean;
  readonly organisationId?: string;
  readonly onReport?: (report: OrganisationBackfillReport) => void;
}): Promise<OrganisationBackfillReport[]> {
  const rows = await db
    .select({ id: organisations.id, status: organisations.status })
    .from(organisations)
    .where(
      options.organisationId ? eq(organisations.id, options.organisationId) : undefined,
    )
    .orderBy(asc(organisations.id));
  if (options.organisationId && rows.length === 0) {
    throw new Error('No organisation has that id.');
  }

  const reports: OrganisationBackfillReport[] = [];
  for (const row of rows) {
    const report = await reportFor(
      { id: row.id, operational: isOrganisationOperational(row.status) },
      options.apply,
    );
    reports.push(report);
    options.onReport?.(report);
  }
  return reports;
}
