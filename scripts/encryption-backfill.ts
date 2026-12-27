import 'dotenv/config';
import { parseArgs } from 'node:util';
import { z } from 'zod';
import { sqlClient } from '@/db/client';
import {
  backfillOrganisations,
  hasUnsealedValues,
} from '@/lib/encryption/backfill-operator';

/**
 * Operator command: seal stored values that predate field encryption, or that
 * were written before their column joined the encryption inventory.
 *
 * Dry run by default: counts unsealed values and changes nothing. `--apply`
 * seals them under each organisation's key, then counts again. Safe to repeat.
 * Rows are locked in batches of 50 while they are sealed, so an edit to one of
 * them waits briefly. Prints ids, column names and counts only. Exits 1 while
 * any value is still unsealed.
 *
 *   pnpm encryption:backfill [--apply] [--organisation <id>]
 */
async function main(): Promise<void> {
  const { values } = parseArgs({
    // pnpm passes its own `--` through to the script.
    args: process.argv.slice(2).filter((arg) => arg !== '--'),
    options: {
      apply: { type: 'boolean', default: false },
      organisation: { type: 'string' },
    },
  });
  const organisationId = z.uuid().optional().parse(values.organisation);

  const reports = await backfillOrganisations({
    apply: values.apply,
    ...(organisationId ? { organisationId } : {}),
    onReport: (report) => console.info(JSON.stringify(report)),
  });

  const unsealed = hasUnsealedValues(reports);
  console.info(
    JSON.stringify({
      mode: values.apply ? 'apply' : 'dry-run',
      organisations: reports.length,
      rowsSealed: reports.reduce((sum, report) => sum + report.rowsSealed, 0),
      allSealed: !unsealed,
    }),
  );
  if (unsealed) process.exitCode = 1;
}

main()
  .catch((error: unknown) => {
    console.error(error instanceof Error ? error.message : 'encryption backfill failed');
    process.exitCode = 1;
  })
  .finally(async () => {
    await sqlClient.end({ timeout: 5 });
  });
