import { existsSync } from 'node:fs';
import { join } from 'node:path';
import { ESLint } from 'eslint';
import { beforeAll, describe, expect, it } from 'vitest';
import { RAW_DB_CLIENT_ALLOWLIST, RAW_DB_CLIENT_RULES } from '../../eslint.config.mjs';

/**
 * Guards the lint rule that keeps new domain code off the raw database client
 * (#72). Both linters use the repository's real ESLint config and run only the
 * guard rules, so the test stays quick.
 */
const guardRules = new Set(Object.keys(RAW_DB_CLIENT_RULES));
const allowlisted = RAW_DB_CLIENT_ALLOWLIST.flatMap((entry) => entry.files);
const newDomainFile = 'src/domains/example/service.ts';

const ruleFilter = ({ ruleId }: { ruleId: string }) => guardRules.has(ruleId);

function guardMessages(results: readonly ESLint.LintResult[]) {
  return results.flatMap((result) =>
    result.messages.filter((message) => message.ruleId && guardRules.has(message.ruleId)),
  );
}

describe('raw database client lint guard', () => {
  let configured: ESLint;
  /** The same config with the allowlist switched off. */
  let withoutAllowlist: ESLint;

  beforeAll(async () => {
    const cwd = process.cwd();
    configured = new ESLint({ cwd, ruleFilter });
    withoutAllowlist = new ESLint({
      cwd,
      ruleFilter,
      overrideConfig: {
        files: ['src/domains/**/*.{ts,tsx}'],
        rules: RAW_DB_CLIENT_RULES,
      },
    });
    // Loads eslint-config-next, which is slow the first time.
    await Promise.all([
      configured.calculateConfigForFile(newDomainFile),
      withoutAllowlist.calculateConfigForFile(newDomainFile),
    ]);
  }, 120_000);

  async function reportsFor(code: string, filePath: string) {
    return guardMessages(await configured.lintText(code, { filePath }));
  }

  it.each([
    ['a value import', "import { db } from '@/db/client';\nexport const x = db;\n"],
    [
      'a value import beside a type',
      "import { db, type Database } from '@/db/client';\nexport const x: Database = db;\n",
    ],
    [
      'the postgres.js client',
      "import { sqlClient } from '@/db/client';\nexport const x = sqlClient;\n",
    ],
    ['a barrel, if one is added', "import { db } from '@/db';\nexport const x = db;\n"],
    ['a relative path', "import { db } from '../../db/client';\nexport const x = db;\n"],
    ['a re-export', "export { db } from '@/db/client';\n"],
    ['a dynamic import', "export const load = () => import('@/db/client');\n"],
  ])('reports %s in a new domain file', async (_label, code) => {
    const messages = await reportsFor(code, newDomainFile);
    expect(messages).toHaveLength(1);
    expect(messages[0]?.severity).toBe(2);
    expect(messages[0]?.message).toContain('RAW_DB_CLIENT_ALLOWLIST');
  });

  it.each([
    [
      'a type-only import',
      "import type { Database } from '@/db/client';\nexport type D = Database;\n",
    ],
    [
      'an inline type import',
      "import { type Database } from '@/db/client';\nexport type D = Database;\n",
    ],
    [
      'the tenant scope',
      "import { currentScope } from '@/db/tenant-db';\nexport const x = currentScope;\n",
    ],
    ['the schema', "import { users } from '@/db/schema';\nexport const x = users;\n"],
  ])('allows %s in a new domain file', async (_label, code) => {
    expect(await reportsFor(code, newDomainFile)).toEqual([]);
  });

  it('leaves allowlisted files and code outside the domains alone', async () => {
    const code = "import { db } from '@/db/client';\nexport const x = db;\n";
    for (const filePath of [...allowlisted, 'src/lib/tenancy/example.ts']) {
      expect(await reportsFor(code, filePath), filePath).toEqual([]);
    }
  });

  it('gives every allowlist entry a reason and an existing file, once', () => {
    for (const entry of RAW_DB_CLIENT_ALLOWLIST) {
      expect(entry.reason.trim().length, entry.files.join(', ')).toBeGreaterThan(20);
      expect(entry.files.length, entry.reason).toBeGreaterThan(0);
    }
    expect(new Set(allowlisted).size).toBe(allowlisted.length);
    expect(allowlisted.filter((file) => !existsSync(join(process.cwd(), file)))).toEqual(
      [],
    );
  });

  it('has no allowlist entry that is no longer needed', async () => {
    const results = await withoutAllowlist.lintFiles(allowlisted);
    expect(results).toHaveLength(allowlisted.length);
    const stale = results
      .filter((result) => guardMessages([result]).length === 0)
      .map((result) => result.filePath);
    expect(stale, 'remove these from RAW_DB_CLIENT_ALLOWLIST').toEqual([]);
  }, 60_000);
});
