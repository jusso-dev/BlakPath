/* eslint-disable no-restricted-properties -- Playwright config runs before app env loading. */
import { generateKeyPairSync } from 'node:crypto';
import { existsSync, readFileSync } from 'node:fs';
import path from 'node:path';
import { parse as parseDotenv } from 'dotenv';
import { defineConfig, devices } from '@playwright/test';
import { E2E_ORIGIN_VERIFY_SECRET } from './tests/e2e/helpers/origin-verify';

const port = Number(process.env.BLAKPATH_LIVE_WEB_PORT ?? 3018);
const baseURL = process.env.LIVE_BASE_URL ?? `http://localhost:${port}`;
const serverCommand =
  "bash -c 'test -f frontend/dist/index.html || pnpm --dir frontend build; test -x backend/bin/blakpath-server || (cd backend && go build -o bin/blakpath-server ./cmd/server); exec ./backend/bin/blakpath-server'";

function readDotenvValues(nodeEnv: string): Record<string, string> {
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
  env.PORT = String(port);
  env.FRONTEND_DIST_DIR = path.resolve(process.cwd(), 'frontend/dist');
  if (!env.ORIGIN_VERIFY_SECRET) {
    env.ORIGIN_VERIFY_SECRET = E2E_ORIGIN_VERIFY_SECRET;
  }
  const effectiveNodeEnv = env.NODE_ENV ?? 'development';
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
  testDir: './tests/live',
  testMatch: process.env.LIVE_TEST_MATCH ?? 'full-stack.spec.ts',
  timeout: 240_000,
  expect: { timeout: 30_000 },
  workers: 1,
  retries: 0,
  use: {
    baseURL,
    extraHTTPHeaders: {
      Origin: baseURL,
    },
    trace: 'retain-on-failure',
    screenshot: 'only-on-failure',
  },
  projects: [{ name: 'chromium', use: { ...devices['Desktop Chrome'] } }],
  webServer: {
    command: serverCommand,
    url: `${baseURL}/api/live`,
    reuseExistingServer: false,
    timeout: 120_000,
    env: webServerEnv(),
  },
});
