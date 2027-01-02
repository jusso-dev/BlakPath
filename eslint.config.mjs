import nextCoreWebVitals from 'eslint-config-next/core-web-vitals';
import nextTypescript from 'eslint-config-next/typescript';
import prettier from 'eslint-config-prettier';

const RAW_DB_CLIENT_MESSAGE =
  'Domain code reads and writes tenant data through currentScope() or scopeFor() in src/db/tenant-db.ts, not the raw client. A type-only import is fine. If this file must work outside a tenant, add it to RAW_DB_CLIENT_ALLOWLIST in eslint.config.mjs with a reason.';

/** `@/db/client`, a future `@/db` barrel, and the relative spellings of both. */
const RAW_DB_CLIENT_SPECIFIER =
  '^(@/|(\\.\\.?/)+(src/)?)db(/(client|index))?(\\.[jt]s)?$';

/**
 * Stops a new domain file reaching for the raw database client (#72).
 * `import type` stays allowed; `import('@/db/client')` does not.
 *
 * @type {import('eslint').Linter.RulesRecord}
 */
export const RAW_DB_CLIENT_RULES = {
  '@typescript-eslint/no-restricted-imports': [
    'error',
    {
      patterns: [
        {
          regex: RAW_DB_CLIENT_SPECIFIER,
          allowTypeImports: true,
          message: RAW_DB_CLIENT_MESSAGE,
        },
      ],
    },
  ],
  'no-restricted-syntax': [
    'error',
    {
      selector: `ImportExpression[source.value=/${RAW_DB_CLIENT_SPECIFIER.replaceAll('/', '\\u002F')}/]`,
      message: RAW_DB_CLIENT_MESSAGE,
    },
  ],
};

/**
 * Domain files that may import the raw client, and why. A unit test fails when
 * an entry is no longer needed, so remove the entry with the import.
 *
 * "By hand" marks tenant-owned queries that write their own organisation_id
 * predicate instead of using a scope. They are the next candidates to move.
 */
export const RAW_DB_CLIENT_ALLOWLIST = [
  {
    reason: 'Audit chain: appends and verifies tenant and platform (null) chains.',
    files: ['src/domains/audit/service.ts', 'src/domains/audit/verify.ts'],
  },
  {
    reason: 'Resolves the tenant from a hashed API key, before a context exists.',
    files: ['src/domains/api-keys/resolve.ts'],
  },
  {
    reason: 'Resolves the tenant from a SCIM bearer token; queries scoped by hand.',
    files: ['src/domains/scim/service.ts'],
  },
  {
    reason: 'Routes federated sign-in to a tenant, before a session exists.',
    files: ['src/domains/sso/sign-in.ts'],
  },
  {
    reason: 'Writes the active organisation onto the auth session row.',
    files: ['src/domains/tenancy-selection/service.ts'],
  },
  {
    reason: 'Operators act on a tenant they do not belong to; scoped by hand.',
    files: ['src/domains/break-glass/service.ts'],
  },
  {
    reason: 'Operator flag console: platform defaults and overrides across tenants.',
    files: ['src/domains/feature-flags/service.ts'],
  },
  {
    reason: 'Operator onboarding creates tenants, so none is active yet.',
    files: [
      'src/domains/onboarding/service.ts',
      'src/domains/memberships/first-admin.ts',
    ],
  },
  {
    reason: 'The organisations table is the tenant boundary and has no tenant column.',
    files: [
      'src/domains/organisations/directory.ts',
      'src/domains/organisations/service.ts',
    ],
  },
  {
    reason: 'Key custody runs for the platform and worker, keyed by organisation id.',
    files: [
      'src/domains/organisation-keys/activation.ts',
      'src/domains/organisation-keys/crypto-shred.ts',
      'src/domains/organisation-keys/custody.ts',
      'src/domains/organisation-keys/health.ts',
      'src/domains/organisation-keys/rewrap-job.ts',
      'src/domains/organisation-keys/rewrap-stores.ts',
      'src/domains/organisation-keys/service.ts',
    ],
  },
  {
    reason: 'Email suppressions are platform-wide: a dead address is dead everywhere.',
    files: ['src/domains/email/service.ts'],
  },
  {
    reason: 'Seal public keys are platform-wide and have no tenant column.',
    files: ['src/domains/certificates/signing-keys.ts'],
  },
  {
    reason: 'Public certificate check looks up by verification code, with no session.',
    files: ['src/domains/certificates/service.ts'],
  },
  {
    reason: 'Applicant link resolves the tenant from a letter token, with no session.',
    files: ['src/domains/correspondence/service.ts'],
  },
  {
    reason: 'Public form link resolves the tenant from an invitation token.',
    files: ['src/domains/forms/service.ts'],
  },
  {
    reason: 'Public form reads consent wording for the organisation its token named.',
    files: ['src/domains/organisation-settings/service.ts'],
  },
  {
    reason: 'Reads users and accepts invitations by token; staff paths scoped by hand.',
    files: ['src/domains/memberships/service.ts'],
  },
];

/**
 * Flat ESLint config. eslint-config-next 16 ships native flat-config arrays
 * (`./core-web-vitals`, `./typescript`), so they are spread directly — using
 * FlatCompat here triggers a circular-structure crash in the config validator.
 */
const config = [
  {
    ignores: [
      '.next/**',
      'dist/**',
      'node_modules/**',
      'coverage/**',
      'src/db/migrations/**',
      'playwright-report/**',
      'test-results/**',
      'next-env.d.ts',
      'frontend/**',
      'backend/**',
    ],
  },
  ...nextCoreWebVitals,
  ...nextTypescript,
  prettier,
  {
    rules: {
      // Read configuration from src/lib/env.ts, never process.env directly.
      'no-restricted-properties': [
        'error',
        {
          object: 'process',
          property: 'env',
          message: 'Read configuration from src/lib/env.ts, not process.env.',
        },
      ],
      '@typescript-eslint/no-unused-vars': [
        'error',
        { argsIgnorePattern: '^_', varsIgnorePattern: '^_' },
      ],
      '@typescript-eslint/no-explicit-any': 'error',
      '@typescript-eslint/consistent-type-imports': 'error',
    },
  },
  {
    // Infrastructure entrypoints legitimately read process.env directly
    // (they run before / outside the validated env is available).
    files: [
      'src/lib/env.ts',
      'src/db/migrate.ts',
      'drizzle.config.ts',
      'src/instrumentation.ts',
      'tests/**',
    ],
    rules: { 'no-restricted-properties': 'off' },
  },
  {
    files: ['src/domains/**/*.{ts,tsx}'],
    ignores: RAW_DB_CLIENT_ALLOWLIST.flatMap((entry) => entry.files),
    rules: RAW_DB_CLIENT_RULES,
  },
];

export default config;
