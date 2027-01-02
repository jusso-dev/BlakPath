import type { Page } from '@playwright/test';
import { expect, test } from './helpers/page';
import { expectNoWcagViolations } from './helpers/accessibility';
import { signInAndSelectOrganisation } from './helpers/auth';
import { expectNoPageErrors, watchForPageErrors } from './helpers/page-errors';

function uniqueStamp(): string {
  return `${Date.now()}-${Math.floor(Math.random() * 100_000)}`;
}

function watchForConsoleErrors(page: Page): string[] {
  const errors: string[] = [];
  page.on('console', (message) => {
    if (message.type() === 'error') {
      errors.push(message.text());
    }
  });
  return errors;
}

async function createIsolatedApplication(
  page: Page,
  applicantName: string,
): Promise<{ id: string; reference: string }> {
  const response = await page.request.post('/api/applications', {
    data: {
      applicantName,
      priority: 'normal',
    },
  });
  expect(response.status()).toBe(201);
  const body = (await response.json()) as {
    application: { id: string; reference: string };
  };
  expect(body.application.id).toBeTruthy();
  expect(body.application.reference).toMatch(/^APP-/);
  return body.application;
}

test('Individual Rights (#46) — complaint OAIC notice, erasure confirmation, access subject bundle & WCAG 2.2 AA', async ({
  page,
}) => {
  test.setTimeout(120_000);
  const pageErrors = watchForPageErrors(page);

  await signInAndSelectOrganisation(page);
  const consoleErrors = watchForConsoleErrors(page);

  const stamp = uniqueStamp();
  const complaintName = `Complaint E2E ${stamp}`;
  const { reference: caseReference } = await createIsolatedApplication(
    page,
    `Rights E2E Applicant ${stamp}`,
  );

  await test.step('open /rights-requests and verify WCAG 2.2 AA', async () => {
    await page.goto('/rights-requests');
    await expect(
      page.getByRole('heading', { name: 'Rights requests', exact: true }),
    ).toBeVisible();
    await expectNoWcagViolations(page);
  });

  await test.step('log a complaint request and verify OAIC & state/territory regulator notice', async () => {
    await page.getByRole('button', { name: 'Log a new request', exact: true }).click();
    await expect(
      page.getByRole('heading', { name: 'Log a request', exact: true }),
    ).toBeVisible();

    await page.getByLabel(/^What is the person asking for\?/).selectOption('complaint');
    await expect(
      page.getByRole('status').filter({ hasText: 'If the person is not satisfied' }),
    ).toBeVisible();

    await page.getByRole('radio', { name: 'Someone with no record here' }).check();
    await page.getByLabel(/^Name of the person asking/).fill(complaintName);

    const [created] = await Promise.all([
      page.waitForResponse(
        (response) =>
          response.request().method() === 'POST' &&
          new URL(response.url()).pathname === '/api/rights-requests',
      ),
      page.getByRole('button', { name: 'Log request', exact: true }).click(),
    ]);
    expect(created.status()).toBe(201);

    const complaintDetail = page.getByRole('region', {
      name: `Privacy complaint: ${complaintName}`,
    });
    await expect(complaintDetail).toBeVisible();
    await expect(
      complaintDetail.getByRole('heading', {
        name: `Privacy complaint: ${complaintName}`,
      }),
    ).toBeVisible();

    const escalationNotice = complaintDetail
      .getByRole('status')
      .filter({ hasText: 'If the person is not satisfied' });
    await expect(escalationNotice).toBeVisible();
    await expect(escalationNotice).toContainText(
      'Office of the Australian Information Commissioner (OAIC)',
    );
    await expect(
      escalationNotice.getByRole('link', { name: 'oaic.gov.au' }),
    ).toHaveAttribute('href', 'https://www.oaic.gov.au');
    await expect(escalationNotice).toContainText('1300 363 992');
    await expect(escalationNotice).toContainText(/state or territory privacy regulator/i);

    await expectNoWcagViolations(page);

    await complaintDetail.getByRole('button', { name: 'Close details' }).click();
    await expect(complaintDetail).toBeHidden();
  });

  await test.step('log an erasure request, inspect non-modal inline confirmation, and cancel cleanly', async () => {
    await page.getByRole('button', { name: 'Log a new request', exact: true }).click();
    const typeSelect = page.getByLabel(/^What is the person asking for\?/);
    await expect(typeSelect.locator('option[value="erasure"]')).toHaveText(
      'Erasure / anonymisation of their information',
    );
    await typeSelect.selectOption('erasure');

    await page.getByLabel(/^Case reference/).fill(caseReference);
    await page.getByLabel(/^What they asked for/).fill(`Erasure E2E ${stamp}`);

    const [created] = await Promise.all([
      page.waitForResponse(
        (response) =>
          response.request().method() === 'POST' &&
          new URL(response.url()).pathname === '/api/rights-requests',
      ),
      page.getByRole('button', { name: 'Log request', exact: true }).click(),
    ]);
    expect(created.status()).toBe(201);

    const erasureDetail = page.getByRole('region', {
      name: `Erasure request: Case ${caseReference}`,
    });
    await expect(erasureDetail).toBeVisible();
    await expect(
      erasureDetail.getByRole('heading', { name: 'Guarded erasure' }),
    ).toBeVisible();

    const executeButton = erasureDetail.getByRole('button', { name: 'Execute erasure' });
    await expect(executeButton).toBeVisible();
    await executeButton.click();

    // Erasure confirmation is rendered inline (non-modal) inside the detail view.
    await expect(page.getByRole('dialog')).toHaveCount(0);
    const confirmRegion = erasureDetail.getByRole('region', {
      name: /permanently anonymises personal information/i,
    });
    await expect(confirmRegion).toBeVisible();
    await expect(confirmRegion).toContainText('Confirm erasure');
    await expect(confirmRegion).toContainText(
      /Official records \(decided cases, finalised decisions, or issued certificates\)/i,
    );
    await expect(confirmRegion).toContainText(/active legal hold/i);
    await expect(
      confirmRegion.getByRole('button', { name: 'Confirm and execute erasure' }),
    ).toBeVisible();

    await expectNoWcagViolations(page);

    await confirmRegion.getByRole('button', { name: 'Cancel', exact: true }).click();
    await expect(confirmRegion).toBeHidden();
    await expect(executeButton).toBeVisible();

    await erasureDetail.getByRole('button', { name: 'Close details' }).click();
    await expect(erasureDetail).toBeHidden();
  });

  await test.step('log an access request and verify APP 12 subject bundle controls', async () => {
    await page.getByRole('button', { name: 'Log a new request', exact: true }).click();
    await page.getByLabel(/^What is the person asking for\?/).selectOption('access');
    await page.getByLabel(/^Case reference/).fill(caseReference);
    await page.getByLabel(/^What they asked for/).fill(`Access bundle E2E ${stamp}`);

    const [created] = await Promise.all([
      page.waitForResponse(
        (response) =>
          response.request().method() === 'POST' &&
          new URL(response.url()).pathname === '/api/rights-requests',
      ),
      page.getByRole('button', { name: 'Log request', exact: true }).click(),
    ]);
    expect(created.status()).toBe(201);

    const accessDetail = page.getByRole('region', {
      name: `Access request: Case ${caseReference}`,
    });
    await expect(accessDetail).toBeVisible();

    const bundleSection = accessDetail.getByRole('region', {
      name: 'Subject access bundle (APP 12)',
    });
    await expect(bundleSection).toBeVisible();

    const deceasedNamesCheckbox = bundleSection.getByRole('checkbox', {
      name: /Include deceased relative names in family links/i,
    });
    await expect(deceasedNamesCheckbox).toBeVisible();
    await expect(deceasedNamesCheckbox).toBeEnabled();
    await expect(deceasedNamesCheckbox).not.toBeChecked();
    await deceasedNamesCheckbox.check();
    await expect(deceasedNamesCheckbox).toBeChecked();
    await deceasedNamesCheckbox.uncheck();
    await expect(deceasedNamesCheckbox).not.toBeChecked();

    const downloadButton = bundleSection.getByRole('button', {
      name: 'Download subject bundle (PDF)',
    });
    await expect(downloadButton).toBeVisible();
    await expect(downloadButton).toBeEnabled();

    await expectNoWcagViolations(page);
  });

  expect(consoleErrors).toEqual([]);
  expectNoPageErrors(pageErrors);
});

test('Cultural Safety (#48) — family-link deceased flag, cultural warning banner, Show/Hide toggle & WCAG 2.2 AA', async ({
  page,
}) => {
  test.setTimeout(120_000);
  const pageErrors = watchForPageErrors(page);

  await signInAndSelectOrganisation(page);
  const consoleErrors = watchForConsoleErrors(page);

  const stamp = uniqueStamp();
  const { id: applicationId, reference: applicationReference } =
    await createIsolatedApplication(page, `Cultural Safety E2E ${stamp}`);

  const relationship = `Grandmother ${stamp}`;
  const relativeName = `Aunty Marlow ${stamp}`;
  const community = `Biripi Country ${stamp}`;
  const notes = `Cultural safety verification note ${stamp}`;

  const linkRes = await page.request.post(
    `/api/applications/${applicationId}/family-links`,
    {
      data: {
        relationship,
        relativeName,
        community,
        notes,
        relativeDeceased: true,
      },
    },
  );
  expect(linkRes.status()).toBe(201);
  const linkBody = (await linkRes.json()) as {
    link: { id: string; relativeDeceased: boolean };
  };
  expect(linkBody.link.relativeDeceased).toBe(true);
  const linkId = linkBody.link.id;

  await page.goto(`/applications/${applicationId}`);
  await expect(
    page.getByRole('heading', { name: applicationReference, exact: true }),
  ).toBeVisible();

  const familyLinksSection = page.getByRole('region', { name: 'Family links' });
  await expect(familyLinksSection).toBeVisible();

  const linkItem = familyLinksSection
    .getByRole('listitem')
    .filter({ has: page.getByRole('heading', { name: relationship, exact: true }) });
  await expect(linkItem).toBeVisible();

  const culturalNotice = linkItem
    .getByRole('status')
    .filter({ hasText: 'Cultural safety notice' });
  const showDetailsButton = linkItem.getByRole('button', {
    name: `Show details for ${relationship}`,
  });
  const hideDetailsButton = linkItem.getByRole('button', {
    name: `Hide details for ${relationship}`,
  });

  await test.step('deceased details stay hidden behind the cultural safety notice by default', async () => {
    await expect(linkItem.getByText('Deceased', { exact: true })).toBeVisible();
    await expect(
      linkItem.getByText('Relative is deceased', { exact: true }),
    ).toBeVisible();
    await expect(culturalNotice).toBeVisible();
    await expect(culturalNotice).toContainText(/passed/i);

    await expect(linkItem.getByText(relativeName)).toHaveCount(0);
    await expect(linkItem.getByText(community)).toHaveCount(0);
    await expect(linkItem.getByText(notes)).toHaveCount(0);

    await expect(showDetailsButton).toBeVisible();
    await expect(showDetailsButton).toHaveText(/Show details/);
    await expect(showDetailsButton).toHaveAttribute('aria-expanded', 'false');

    await expectNoWcagViolations(page);
  });

  await test.step('Show details reveals deceased record and Hide details conceals it again', async () => {
    await showDetailsButton.click();

    await expect(linkItem.getByText(relativeName)).toBeVisible();
    await expect(linkItem.getByText(community)).toBeVisible();
    await expect(linkItem.getByText(notes)).toBeVisible();
    await expect(hideDetailsButton).toBeVisible();
    await expect(hideDetailsButton).toHaveText(/Hide details/);
    await expect(hideDetailsButton).toHaveAttribute('aria-expanded', 'true');

    await expectNoWcagViolations(page);

    await hideDetailsButton.click();

    await expect(linkItem.getByText(relativeName)).toHaveCount(0);
    await expect(linkItem.getByText(community)).toHaveCount(0);
    await expect(linkItem.getByText(notes)).toHaveCount(0);
    await expect(culturalNotice).toBeVisible();
    await expect(showDetailsButton).toBeVisible();
    await expect(showDetailsButton).toHaveAttribute('aria-expanded', 'false');
  });

  await test.step('staff set_deceased toggle round-trip persists and stays WCAG 2.2 AA compliant', async () => {
    const removeDeceasedButton = linkItem.getByRole('button', {
      name: `Remove deceased flag for ${relationship}`,
    });
    await expect(removeDeceasedButton).toBeVisible();
    await expect(removeDeceasedButton).toHaveText(/Remove deceased flag/);

    const [removedResponse] = await Promise.all([
      page.waitForResponse(
        (response) =>
          response.request().method() === 'PATCH' &&
          new URL(response.url()).pathname ===
            `/api/applications/${applicationId}/family-links/${linkId}`,
      ),
      removeDeceasedButton.click(),
    ]);
    expect(removedResponse.status()).toBe(200);

    await expect(
      familyLinksSection
        .getByRole('status')
        .filter({ hasText: 'Deceased flag removed.' }),
    ).toBeVisible();
    await expect(culturalNotice).toHaveCount(0);
    await expect(linkItem.getByText(relativeName)).toBeVisible();
    await expect(linkItem.getByText(community)).toBeVisible();

    const markDeceasedButton = linkItem.getByRole('button', {
      name: `Mark ${relationship} as deceased`,
    });
    await expect(markDeceasedButton).toBeVisible();
    await expect(markDeceasedButton).toHaveText(/Mark as deceased/);

    const [markedResponse] = await Promise.all([
      page.waitForResponse(
        (response) =>
          response.request().method() === 'PATCH' &&
          new URL(response.url()).pathname ===
            `/api/applications/${applicationId}/family-links/${linkId}`,
      ),
      markDeceasedButton.click(),
    ]);
    expect(markedResponse.status()).toBe(200);

    await expect(
      familyLinksSection.getByRole('status').filter({
        hasText:
          'Marked as deceased. Recorded details are now hidden behind the cultural safety warning.',
      }),
    ).toBeVisible();
    await expect(culturalNotice).toBeVisible();
    await expect(linkItem.getByText(relativeName)).toHaveCount(0);
    await expect(showDetailsButton).toHaveAttribute('aria-expanded', 'false');
    await expect(removeDeceasedButton).toBeVisible();

    // Reload to prove the deceased flag persisted server-side and hides details on load.
    await page.reload();
    await expect(
      page.getByRole('heading', { name: applicationReference, exact: true }),
    ).toBeVisible();
    await expect(culturalNotice).toBeVisible();
    await expect(linkItem.getByText(relativeName)).toHaveCount(0);
    await expect(showDetailsButton).toHaveAttribute('aria-expanded', 'false');

    await expectNoWcagViolations(page);
  });

  expect(consoleErrors).toEqual([]);
  expectNoPageErrors(pageErrors);
});
