import { expect, test } from '@playwright/test';
import { signInAndSelectOrganisation } from '../e2e/helpers/auth';

test('a restored tenant can sign in and read authorised clean evidence', async ({
  page,
}) => {
  await signInAndSelectOrganisation(page);
  await page.goto('/applications');
  await page.getByLabel('Search applications').fill('Live stack applicant');
  await page
    .getByRole('link', { name: /Live stack applicant/ })
    .first()
    .click();

  await expect(page.getByText('Scan clean', { exact: true })).toBeVisible();
  const download = page.getByRole('button', { name: 'Download' });
  await expect(download).toBeVisible();

  const [downloadResponse] = await Promise.all([
    page.waitForResponse(
      (res) =>
        /\/api\/evidence\/[^/]+\/download/.test(res.url()) &&
        res.request().method() === 'GET',
    ),
    download.click(),
  ]);
  expect(downloadResponse.ok()).toBe(true);

  const contentType = downloadResponse.headers()['content-type'] ?? '';
  if (contentType.includes('application/json')) {
    const payload = (await downloadResponse.json()) as { url?: string };
    expect(payload.url).toBeTruthy();
    const objectResponse = await fetch(payload.url!);
    expect(objectResponse.ok).toBe(true);
    expect((await objectResponse.arrayBuffer()).byteLength).toBeGreaterThan(0);
  } else {
    expect(downloadResponse.headers()['content-disposition']).toContain('attachment');
    expect((await downloadResponse.body()).byteLength).toBeGreaterThan(0);
  }
});
