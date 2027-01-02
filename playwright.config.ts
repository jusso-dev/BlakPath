/* eslint-disable no-restricted-properties -- Playwright config runs before app env loading. */
import { generateKeyPairSync } from 'node:crypto';
import { existsSync, readFileSync } from 'node:fs';
import path from 'node:path';
import { parse as parseDotenv } from 'dotenv';
import { defineConfig, devices } from '@playwright/test';
import { E2E_ORIGIN_VERIFY_SECRET } from './tests/e2e/helpers/origin-verify';

const port = Number(process.env.PLAYWRIGHT_PORT ?? 3000);
const baseURL = `http://localhost:${port}`;

// `production` serves an existing `next build` output with `next start`
// (CI builds first). Default `dev` keeps `next dev` for local work.
const serverMode = process.env.PLAYWRIGHT_SERVER ?? 'dev';
if (serverMode !== 'dev' && serverMode !== 'production') {
  throw new Error(`PLAYWRIGHT_SERVER must be "dev" or "production", got "${serverMode}"`);
}
const serverCommand = serverMode === 'production' ? 'next start' : 'next dev';

function readDotenvValues(nodeEnv: string): Record<string, string> {
  // Mirror Next.js dotenv loading order (highest precedence first).
  const files = [
    `.env.${nodeEnv}.local`,
    ...(nodeEnv === 'test' ? [] : ['.env.local']),
    `.env.${nodeEnv}`,
    '.env',
  ];
  const merged: Record<string, string> = {};
  for (const name of files) {
    const filePath = path.join(process.cwd(), name);
    if (!existsSync(filePath)) continue;
    const parsed = parseDotenv(readFileSync(filePath, 'utf8'));
    for (const [key, value] of Object.entries(parsed)) {
      if (!(key in merged)) merged[key] = value;
    }
  }
  return merged;
}

function webServerEnv(): Record<string, string> {
  const env: Record<string, string> = {};
  for (const [key, value] of Object.entries(process.env)) {
    if (value !== undefined) env[key] = value;
  }
  env.ORIGIN_VERIFY_SECRET = E2E_ORIGIN_VERIFY_SECRET;
  const effectiveNodeEnv =
    env.NODE_ENV ?? (serverMode === 'production' ? 'production' : 'development');
  const dotenvValues = readDotenvValues(effectiveNodeEnv);
  const hasSigningKey = Boolean(
    env.COA_SIGNING_KEY_ID ||
    env.COA_SIGNING_LOCAL_KEY_PEM ||
    dotenvValues.COA_SIGNING_KEY_ID ||
    dotenvValues.COA_SIGNING_LOCAL_KEY_PEM,
  );
  if (effectiveNodeEnv !== 'production' && !hasSigningKey) {
    const { privateKey } = generateKeyPairSync('ec', { namedCurve: 'prime256v1' });
    env.COA_SIGNING_LOCAL_KEY_PEM = privateKey.export({
      type: 'pkcs8',
      format: 'pem',
    }) as string;
  }
  return env;
}

export default defineConfig({
  testDir: './tests/e2e',
  timeout: 30_000,
  expect: { timeout: 10_000 },
  workers: 1,
  retries: process.env.CI ? 1 : 0,
  use: {
    baseURL,
    // APIRequestContext does not send Origin. Browser fetch() does. Cookie
    // mutations require the application origin.
    extraHTTPHeaders: {
      Origin: baseURL,
    },
    trace: 'retain-on-failure',
    screenshot: 'only-on-failure',
  },
  projects: [{ name: 'chromium', use: { ...devices['Desktop Chrome'] } }],
  webServer: {
    command: `pnpm exec ${serverCommand} --port ${port}`,
    url: baseURL,
    reuseExistingServer: !process.env.CI,
    timeout: 120_000,
    env: webServerEnv(),
  },
});
