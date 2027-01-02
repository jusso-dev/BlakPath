import { mkdirSync } from 'node:fs';
import { resolve } from 'node:path';
import { chromium, type Page } from '@playwright/test';

const environment = (
  globalThis as { process?: { env?: Record<string, string | undefined> } }
).process?.env;

const baseUrl = environment?.SCREENSHOT_URL ?? 'http://localhost:3000';
const email = environment?.SCREENSHOT_EMAIL ?? 'admin@blakpath.local';
const password = environment?.SCREENSHOT_PASSWORD ?? 'blakpath-dev-admin-2026';
const shotsDir = resolve('docs/screenshots');

function pageUrl(pathname: string): string {
  return new URL(pathname, `${baseUrl.replace(/\/$/, '')}/`).toString();
}

function output(fileName: string): string {
  return resolve(shotsDir, fileName);
}

async function waitForPageSettled(page: Page): Promise<void> {
  await page.waitForLoadState('networkidle').catch(() => {});
  // Wait briefly for fonts and SVG charts to paint cleanly.
  await page.waitForTimeout(350);
}

async function capture(
  page: Page,
  pathname: string,
  ready: () => Promise<void>,
  fileName: string,
): Promise<void> {
  await page.goto(pageUrl(pathname), { waitUntil: 'domcontentloaded' });
  await ready();
  await waitForPageSettled(page);
  await page.screenshot({ path: output(fileName), fullPage: true });
}

async function main() {
  mkdirSync(shotsDir, { recursive: true });

  const browser = await chromium.launch({ headless: true });
  try {
    const page = await browser.newPage({
      viewport: { width: 1440, height: 1100 },
      deviceScaleFactor: 1,
    });

    await capture(
      page,
      '/',
      async () => {
        await page
          .getByRole('heading', {
            name: 'Community-controlled confirmation, with a clearer path for everyone.',
          })
          .waitFor();
      },
      'landing-page.png',
    );

    await capture(
      page,
      '/sign-in',
      async () => {
        await page.getByLabel('Email').waitFor();
        await page.getByLabel('Password').waitFor();
        await page.getByRole('button', { name: 'Sign in', exact: true }).waitFor();
      },
      'sign-in.png',
    );

    await page.getByLabel('Email').fill(email);
    await page.getByLabel('Password').fill(password);
    await page.getByRole('button', { name: 'Sign in', exact: true }).click();
    await page.waitForURL((url) => !url.pathname.startsWith('/sign-in'), {
      timeout: 15_000,
    });

    const memberships = await page.evaluate(async () => {
      const response = await fetch('/api/organisations', { credentials: 'include' });
      if (!response.ok) {
        throw new Error(`GET /api/organisations failed with ${response.status}`);
      }
      return (await response.json()) as {
        organisations: Array<{ organisationId: string; slug?: string }>;
      };
    });

    const organisationId =
      memberships.organisations.find((org) => org.slug === 'dev-org')?.organisationId ??
      memberships.organisations[0]?.organisationId;
    if (!organisationId) {
      throw new Error('No organisations were returned for the signed-in user.');
    }

    await capture(
      page,
      '/select-organisation',
      async () => {
        await page.getByRole('heading', { name: 'Choose an organisation' }).waitFor();
      },
      'organisation-picker.png',
    );

    // Select the active organisation through the Go backend API.
    await page.evaluate(async (orgId) => {
      const response = await fetch('/api/organisations/active', {
        method: 'POST',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ organisationId: orgId }),
      });
      if (!response.ok) {
        throw new Error(`POST /api/organisations/active failed with ${response.status}`);
      }
    }, organisationId);

    await capture(
      page,
      '/dashboard',
      async () => {
        await page.getByRole('heading', { name: 'Dashboard', exact: true }).waitFor();
        await page.getByRole('button', { name: 'Reset section order' }).waitFor();
      },
      'dashboard.png',
    );

    await capture(
      page,
      '/applications',
      async () => {
        await page.getByRole('heading', { name: 'Applications', exact: true }).waitFor();
      },
      'applications.png',
    );

    await capture(
      page,
      '/board',
      async () => {
        await page.getByRole('heading', { name: 'Work board', exact: true }).waitFor();
        await page.getByRole('button', { name: 'Add task' }).waitFor();
      },
      'work-board.png',
    );

    await capture(
      page,
      '/forms',
      async () => {
        await page.getByRole('heading', { name: 'Forms', exact: true }).waitFor();
        await page.getByRole('button', { name: 'Create a form' }).waitFor();
      },
      'forms.png',
    );

    await capture(
      page,
      '/meetings',
      async () => {
        await page
          .getByRole('heading', { name: 'Committee meetings', exact: true })
          .waitFor();
      },
      'meetings.png',
    );

    await capture(
      page,
      '/settings/security',
      async () => {
        await page
          .getByRole('heading', { name: 'Account security', exact: true })
          .waitFor();
        await page
          .getByRole('heading', { name: 'Two-step verification', exact: true })
          .waitFor();
        await page.getByRole('heading', { name: 'Passkeys', exact: true }).waitFor();
      },
      'account-security.png',
    );

    await capture(
      page,
      '/rights-requests',
      async () => {
        await page
          .getByRole('heading', { name: 'Rights requests', exact: true })
          .waitFor();
        await page.getByRole('heading', { name: 'Requests', exact: true }).waitFor();
        await page.getByRole('button', { name: 'Log a new request' }).waitFor();
      },
      'rights-requests.png',
    );

    await capture(
      page,
      '/imports',
      async () => {
        await page.getByRole('heading', { name: 'Imports', exact: true }).waitFor();
        await page.getByRole('button', { name: 'Check import', exact: true }).waitFor();
      },
      'imports.png',
    );
  } finally {
    await browser.close();
  }
}

void main();
