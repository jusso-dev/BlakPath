import 'dotenv/config';
import { parseArgs } from 'node:util';
import { z } from 'zod';
import { sqlClient } from '@/db/client';
import { checkKeyUsage } from '@/domains/organisation-keys/key-usage';

/**
 * Operator command: which key is everything of one organisation under?
 *
 * Run it after a key replacement, before disabling the old key. Read-only.
 * Prints ids and counts, never names or contents. Exits 1 unless every current
 * field and file is under the current key.
 *
 * It needs the storage access in infra/aws/key-replacement-access.example.yaml,
 * so run it from a worker container before that stack is deleted.
 *
 *   pnpm keys:check-usage --organisation <id>
 */
async function main(): Promise<void> {
  const { values } = parseArgs({
    // pnpm passes its own `--` through to the script.
    args: process.argv.slice(2).filter((arg) => arg !== '--'),
    options: { organisation: { type: 'string' } },
  });
  const id = z.uuid().safeParse(values.organisation);
  if (!id.success) {
    throw new Error('Usage: pnpm keys:check-usage --organisation <organisation id>');
  }

  const report = await checkKeyUsage(id.data);
  console.info(JSON.stringify(report, null, 2));
  if (!report.onlyCurrentKeyInUse) process.exitCode = 1;
}

main()
  .catch((error: unknown) => {
    console.error(error instanceof Error ? error.message : 'key usage check failed');
    process.exitCode = 1;
  })
  .finally(async () => {
    await sqlClient.end({ timeout: 5 });
  });
