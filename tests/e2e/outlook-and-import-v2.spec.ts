import { request as playwrightRequest } from '@playwright/test';
import { expect, test } from './helpers/page';
import { expectNoWcagViolations } from './helpers/accessibility';
import { signInAndSelectOrganisation } from './helpers/auth';
import { expectNoPageErrors, watchForPageErrors } from './helpers/page-errors';

test('Outlook sync UI, WCAG 2.2 AA modal, CSRF guard, and webhook handshake', async ({
  page,
}, testInfo) => {
  test.setTimeout(120_000);
  const pageErrors = watchForPageErrors(page);

  await signInAndSelectOrganisation(page);
  await page.goto('/meetings');
  await expect(
    page.getByRole('heading', { name: 'Committee meetings', exact: true }),
  ).toBeVisible();

  await test.step('open Outlook sync dialog and verify WCAG 2.2 AA', async () => {
    const outlookButton = page.getByRole('button', { name: /Outlook sync/ });
    await expect(outlookButton).toBeVisible();
    await outlookButton.click();

    const dialog = page.getByRole('dialog', {
      name: 'Microsoft Outlook Calendar sync',
    });
    await expect(dialog).toBeVisible();
    await expect(dialog.getByText('Loading Outlook sync status…')).toBeHidden();

    // Dialog always presents the confidentiality commitment and either the
    // unconfigured notice or the disconnected Microsoft sign-in panel.
    await expect(dialog).toContainText(/keeping committee records confidential/i);
    await expect(dialog).toContainText(
      /Microsoft Outlook sync is not configured yet|Connect Microsoft Outlook/,
    );

    // Expanding the walkthrough verifies confidentiality guarantee copy and
    // keeps the open modal WCAG 2.2 AA compliant.
    const howItWorks = dialog.getByRole('button', { name: 'How it works' });
    await howItWorks.click();
    await expect(dialog).toContainText(/never leave BlakPath/i);
    await expectNoWcagViolations(page);

    await page.keyboard.press('Escape');
    await expect(dialog).toBeHidden();
  });

  await test.step('OAuth callback status and error banners', async () => {
    await page.goto('/meetings?outlook=connected');
    const connectedBanner = page.getByRole('status').filter({
      hasText: 'Microsoft Outlook connected',
    });
    await expect(connectedBanner).toBeVisible();
    await expect(connectedBanner).toContainText(/connected and syncing with BlakPath/i);

    await page.goto('/meetings?outlook=error&reason=access_denied');
    const errorBanner = page.getByRole('alert').filter({
      hasText: 'Could not connect Microsoft Outlook',
    });
    await expect(errorBanner).toBeVisible();
    await expect(errorBanner).toContainText(/Microsoft sign-in was cancelled/i);
  });

  await test.step('unauthenticated Graph webhook validation handshake', async () => {
    const baseURL = testInfo.project.use.baseURL;
    if (!baseURL) throw new Error('Playwright baseURL is required.');

    // Fresh API context without session cookies or Origin header — mirrors
    // Microsoft Graph calling the public webhook receiver.
    const anonContext = await playwrightRequest.newContext({
      baseURL,
      extraHTTPHeaders: {},
    });
    try {
      const handshake = await anonContext.post(
        '/api/calendar/outlook/webhook?validationToken=e2e-token-123',
      );
      expect(handshake.status()).toBe(200);
      expect(handshake.headers()['content-type']).toContain('text/plain');
      expect(await handshake.text()).toBe('e2e-token-123');
    } finally {
      await anonContext.dispose();
    }
  });

  await test.step('CSRF Origin guard blocks foreign-origin Outlook connect', async () => {
    const csrfBlocked = await page.request.post('/api/calendar/outlook/connect', {
      headers: {
        Origin: 'https://evil.example',
      },
      data: {},
    });
    expect(csrfBlocked.status()).toBe(403);
  });

  await test.step('meetings page surfaces 423 key-lock, 403 forbidden, and 500 errors cleanly', async () => {
    let stubbedStatus = 423;
    let stubbedBody: Record<string, unknown> = {
      code: 'TENANT_KEY_UNAVAILABLE',
      keyStatus: 'disabled',
      error: 'Tenant encryption key is unavailable.',
    };

    const handler = async (route: Parameters<Parameters<typeof page.route>[1]>[0]) => {
      await route.fulfill({
        status: stubbedStatus,
        contentType: 'application/json',
        body: JSON.stringify(stubbedBody),
      });
    };

    await page.route('**/api/page-data/meetings', handler);
    try {
      await page.goto('/meetings');
      await expect(page.getByRole('status')).toContainText('Records are locked');
      await expect(
        page.getByRole('heading', { name: 'Committee meetings', exact: true }),
      ).toHaveCount(0);

      stubbedStatus = 403;
      stubbedBody = { error: 'Forbidden' };
      await page.goto('/meetings');
      await expect(
        page.getByRole('heading', {
          name: 'You do not have access to committee meetings',
        }),
      ).toBeVisible();

      stubbedStatus = 500;
      stubbedBody = { error: 'Internal server error' };
      await page.goto('/meetings');
      await expect(
        page.getByRole('heading', { name: 'We could not load committee meetings' }),
      ).toBeVisible();
      await expect(page.getByRole('alert')).toContainText('Internal server error');
      await expectNoWcagViolations(page);
    } finally {
      await page.unroute('**/api/page-data/meetings', handler);
    }
  });

  expectNoPageErrors(pageErrors);
});

test('Legacy import v2 dry-run, idempotent re-run, legacy certificate verification, and representatives badges', async ({
  page,
}) => {
  test.setTimeout(120_000);
  const pageErrors = watchForPageErrors(page);

  await signInAndSelectOrganisation(page);

  const stamp = `${Date.now()}-${Math.floor(Math.random() * 100_000)}`;
  const applicantName = `Legacy Import E2E ${stamp}`;
  const externalReference = `LEGACY-EXT-${stamp}`;
  const legacyCertificateNumber = `LEGACY-CERT-${stamp}`;
  const legacyIssuedAt = '2019-06-15';
  const legacyIssuedBy = 'Biripi Local Aboriginal Land Council';

  const row = {
    applicantName,
    priority: 'normal',
    externalReference,
    historicalStatus: 'approved',
    legacyCertificateNumber,
    legacyIssuedAt,
    legacyIssuedBy,
  };

  await test.step('dry-run preview validates row and writes nothing', async () => {
    const dryRunRes = await page.request.post('/api/imports/applications', {
      data: {
        dryRun: true,
        rows: [row],
      },
    });
    expect(dryRunRes.status()).toBe(201);
    const dryRunBody = (await dryRunRes.json()) as {
      dryRun: boolean;
      total: number;
      created: number;
      skipped: number;
      failures: unknown[];
    };
    expect(dryRunBody).toEqual({
      dryRun: true,
      total: 1,
      created: 0,
      skipped: 0,
      failures: [],
    });

    const listAfterDryRun = await page.request.get(
      `/api/applications?q=${encodeURIComponent(applicantName)}`,
    );
    expect(listAfterDryRun.status()).toBe(200);
    const dryListBody = (await listAfterDryRun.json()) as {
      items?: Array<{ id: string; externalReference?: string | null }>;
      applications?: Array<{ id: string; externalReference?: string | null }>;
    };
    const matching = (dryListBody.items ?? dryListBody.applications ?? []).filter(
      (item) => item.externalReference === externalReference,
    );
    expect(matching).toHaveLength(0);
  });

  await test.step('commit import and prove idempotent re-run creates zero duplicates', async () => {
    const commitRes = await page.request.post('/api/imports/applications', {
      data: {
        dryRun: false,
        rows: [row],
      },
    });
    expect(commitRes.status()).toBe(201);
    const commitBody = (await commitRes.json()) as {
      dryRun: boolean;
      total: number;
      created: number;
      skipped: number;
      failures: unknown[];
    };
    expect(commitBody).toEqual({
      dryRun: false,
      total: 1,
      created: 1,
      skipped: 0,
      failures: [],
    });

    const rerunRes = await page.request.post('/api/imports/applications', {
      data: {
        dryRun: false,
        rows: [row],
      },
    });
    expect(rerunRes.status()).toBe(201);
    const rerunBody = (await rerunRes.json()) as {
      dryRun: boolean;
      total: number;
      created: number;
      skipped: number;
      failures: unknown[];
    };
    expect(rerunBody).toEqual({
      dryRun: false,
      total: 1,
      created: 0,
      skipped: 1,
      failures: [],
    });
  });

  await test.step('verify imported legacy certificate provenance', async () => {
    const appsRes = await page.request.get(
      `/api/page-data/applications?q=${encodeURIComponent(applicantName)}`,
    );
    expect(appsRes.status()).toBe(200);
    const appsBody = (await appsRes.json()) as {
      applications: Array<{
        id: string;
        applicantName: string;
        status: string;
      }>;
    };
    const matchedApps = appsBody.applications.filter(
      (app) => app.applicantName === applicantName,
    );
    expect(matchedApps).toHaveLength(1);
    const importedApp = matchedApps[0]!;
    expect(importedApp.status).toBe('decided');

    const certsRes = await page.request.get(
      `/api/certificates?applicationId=${encodeURIComponent(importedApp.id)}`,
    );
    expect(certsRes.status()).toBe(200);
    const certsBody = (await certsRes.json()) as {
      items: Array<{
        id: string;
        reference: string;
        status: string;
        payloadVersion: string;
        verificationCode: string;
      }>;
    };
    expect(certsBody.items).toHaveLength(1);
    const cert = certsBody.items[0]!;
    expect(cert.reference).toBe(legacyCertificateNumber);
    expect(cert.status).toBe('signed');
    expect(cert.payloadVersion).toBe('legacy');
    expect(cert.verificationCode).toBeTruthy();

    const verifyRes = await page.request.get(
      `/api/page-data/verify/${encodeURIComponent(cert.verificationCode)}`,
    );
    expect(verifyRes.status()).toBe(200);
    const verifyBody = (await verifyRes.json()) as {
      status: string;
      verification?: {
        valid: boolean;
        reference: string;
        status: string;
        issuedBeforeBlakPath?: boolean;
        provenanceNote?: string;
      };
    };
    expect(verifyBody.status).toBe('ok');
    expect(verifyBody.verification).toMatchObject({
      valid: true,
      reference: legacyCertificateNumber,
      status: 'signed',
      issuedBeforeBlakPath: true,
    });
    expect(verifyBody.verification?.provenanceNote).toMatch(/Issued before BlakPath/i);
  });

  await test.step('/imports UI renders cleanly and meets WCAG 2.2 AA', async () => {
    await page.goto('/imports');
    await expect(
      page.getByRole('heading', { name: 'Imports', exact: true }),
    ).toBeVisible();
    await expect(page.getByLabel('Upload CSV or text file (optional)')).toBeVisible();
    await expect(page.getByLabel('Applications to import')).toBeVisible();
    await expect(page.getByRole('button', { name: 'Check import' })).toBeVisible();
    await expectNoWcagViolations(page);
  });

  await test.step('/representatives UI renders authority status/expiry badges and meets WCAG 2.2 AA', async () => {
    // Seed a real representative authorisation with an expiry date so the
    // authority status, consent link, and expiry labels render on the page.
    const meetingsMetaRes = await page.request.get('/api/page-data/meetings');
    expect(meetingsMetaRes.status()).toBe(200);
    const meetingsMeta = (await meetingsMetaRes.json()) as {
      currentUserId: string;
      staffOptions: Array<{ userId: string; name: string }>;
    };
    const otherUser = meetingsMeta.staffOptions.find(
      (option) => option.userId !== meetingsMeta.currentUserId,
    );
    expect(otherUser).toBeDefined();

    const consentRes = await page.request.post('/api/consents', {
      data: {
        subjectUserId: otherUser!.userId,
        purpose: 'representative-access',
        method: 'verbal_witnessed',
        witnessName: 'Elder Witness E2E',
      },
    });
    expect(consentRes.status()).toBe(201);
    const consentBody = (await consentRes.json()) as {
      consent: { id: string };
    };

    const futureExpiry = new Date(Date.now() + 90 * 24 * 60 * 60 * 1000).toISOString();
    const createdPurpose = `E2E guardian support ${stamp}`;
    const repRes = await page.request.post('/api/representatives', {
      data: {
        subjectUserId: otherUser!.userId,
        representativeUserId: meetingsMeta.currentUserId,
        purpose: createdPurpose,
        consentRecordId: consentBody.consent.id,
        expiresAt: futureExpiry,
      },
    });
    expect(repRes.status()).toBe(201);
    const repBody = (await repRes.json()) as {
      authorisation: { id: string };
    };

    const activateRes = await page.request.patch(
      `/api/representatives/${repBody.authorisation.id}`,
      {
        data: { operation: 'activate' },
      },
    );
    expect(activateRes.status()).toBe(200);

    await page.goto('/representatives');
    await expect(
      page.getByRole('heading', { name: 'Representatives', exact: true }),
    ).toBeVisible();
    await expect(page.getByLabel('Authority expires on (optional)')).toBeVisible();
    await expect(
      page.getByRole('heading', { name: 'Authorisations', exact: true }),
    ).toBeVisible();

    const item = page.getByRole('listitem').filter({ hasText: createdPurpose });
    await expect(item).toBeVisible();
    await expect(item).toContainText('Active authority');
    await expect(item).toContainText('Consent linked');
    await expect(item).toContainText('Authority expiry');
    await expect(item).toContainText(/Expires on /);

    await expectNoWcagViolations(page);
  });

  expectNoPageErrors(pageErrors);
});
