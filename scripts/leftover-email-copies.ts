import 'dotenv/config';
import { parseArgs } from 'node:util';
import { z } from 'zod';
import { sqlClient } from '@/db/client';
import { clearLeftoverCopies, LEFTOVER_AFTER_DAYS } from '@/lib/email/leftover-copies';

/**
 * Operator command: count the saved copies of calendar emails sent before the
 * worker began deleting them, and delete them if asked.
 *
 * Counts only by default and changes nothing. `--delete` removes them for good:
 * there is no undo short of a database restore. Copies of case letters, and any
 * less than eight days old, are never touched. Prints ids and counts only.
 *
 *   pnpm email:leftover-copies [--delete] [--organisation <id>]
 */
async function main(): Promise<void> {
  const { values } = parseArgs({
    // pnpm passes its own `--` through to the script.
    args: process.argv.slice(2).filter((arg) => arg !== '--'),
    options: {
      delete: { type: 'boolean', default: false },
      organisation: { type: 'string' },
    },
  });
  const organisationId = z.uuid().optional().parse(values.organisation);

  const reports = await clearLeftoverCopies({
    remove: values.delete,
    ...(organisationId ? { organisationId } : {}),
  });
  for (const report of reports) console.info(JSON.stringify(report));
  console.info(
    JSON.stringify({
      mode: values.delete ? 'delete' : 'count',
      olderThanDays: LEFTOVER_AFTER_DAYS,
      found: reports.reduce((sum, report) => sum + report.found, 0),
      deleted: reports.reduce((sum, report) => sum + report.deleted, 0),
    }),
  );
}

main()
  .catch((error: unknown) => {
    console.error(
      error instanceof Error ? error.message : 'leftover email copies failed',
    );
    process.exitCode = 1;
  })
  .finally(async () => {
    await sqlClient.end({ timeout: 5 });
  });
