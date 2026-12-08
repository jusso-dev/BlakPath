import { test, expect, type Page } from '@playwright/test';

const BASE_URL = process.env.BLAKPATH_E2E_URL || 'https://homelab.tail073805.ts.net:8461';

function env(name: string, fallback: string): string {
    return process.env[name] || fallback;
}

const CREDS = {
    adminEmail: env('BLAKPATH_E2E_ADMIN_EMAIL', 'admin@blakpath.local'),
    adminPassword: env('BLAKPATH_E2E_ADMIN_PASSWORD', 'blakpath-dev-admin-2026'),
    caseOfficerEmail: env('BLAKPATH_E2E_CASE_OFFICER_EMAIL', 'case-officer@blakpath.local'),
    caseOfficerPassword: env('BLAKPATH_E2E_CASE_OFFICER_PASSWORD', 'blakpath-dev-case-officer-2026'),
    unassignedEmail: env('BLAKPATH_E2E_UNASSIGNED_EMAIL', 'unassigned-officer@blakpath.local'),
    unassignedPassword: env('BLAKPATH_E2E_UNASSIGNED_PASSWORD', 'blakpath-dev-unassigned-2026'),
    mfaPendingEmail: env('BLAKPATH_E2E_MFA_PENDING_EMAIL', 'mfa-pending@blakpath.local'),
    mfaPendingPassword: env('BLAKPATH_E2E_MFA_PENDING_PASSWORD', 'blakpath-dev-mfa-2026'),
    applicantEmail: env('BLAKPATH_E2E_APPLICANT_EMAIL', 'applicant@blakpath.local'),
    applicantPassword: env('BLAKPATH_E2E_APPLICANT_PASSWORD', 'blakpath-dev-applicant-2026'),
    adminBEmail: env('BLAKPATH_E2E_ADMIN_B_EMAIL', 'admin-b@blakpath.local'),
    adminBPassword: env('BLAKPATH_E2E_ADMIN_B_PASSWORD', 'blakpath-dev-admin-b-2026'),
};

async function signIn(page: Page, email: string, password: string) {
    await page.goto('/sign-in');
    await page.getByLabel('Email address').fill(email);
    await page.getByLabel('Password').fill(password);
    await page.getByRole('button', { name: 'Sign in' }).click();
    await page.waitForLoadState('networkidle');
}

function trackPageErrors(page: Page): string[] {
    const errors: string[] = [];
    page.on('pageerror', (err) => errors.push(err.message));
    page.on('response', (res) => {
        if (res.status() >= 500) {
            errors.push(`HTTP ${res.status()} on ${res.url()}`);
        }
    });
    return errors;
}

test.describe('BlakPath Laravel-Rust E2E Suite', () => {
    test('1. Health endpoints, security headers, and public journeys', async ({ page, request }) => {
        const errors = trackPageErrors(page);

        const up = await request.get(`${BASE_URL}/up`);
        expect(up.status()).toBe(200);
        const live = await request.get(`${BASE_URL}/api/live`);
        expect(live.status()).toBe(200);
        const ready = await request.get(`${BASE_URL}/api/ready`);
        expect(ready.status()).toBe(200);

        const homeRes = await page.goto('/');
        expect(homeRes?.headers()['x-content-type-options']).toBe('nosniff');
        expect(homeRes?.headers()['x-frame-options']).toBe('DENY');
        await expect(
            page.getByRole('heading', { name: 'The software facilitates. Community decides.' }),
        ).toBeVisible();

        for (const path of ['/accessibility', '/privacy', '/key-custody', '/support', '/sign-up']) {
            await page.goto(path);
            await expect(page.locator('h1')).toBeVisible();
        }

        await page.goto('/organisations');
        await expect(page.getByText('BlakPath Development Organisation')).toBeVisible();
        await expect(page.getByText('Closed Directory Organisation')).toHaveCount(0);

        // Closed & unknown organisations must show identical generic notice
        await page.goto('/organisations/closed-org/apply');
        await expect(page.getByRole('heading', { name: 'Applications are not open' })).toBeVisible();
        await page.goto('/organisations/does-not-exist/apply');
        await expect(page.getByRole('heading', { name: 'Applications are not open' })).toBeVisible();

        // Unknown certificate verification
        await page.goto('/verify');
        await page.getByLabel('Verification code').fill('UNKNOWN-CODE-999');
        await page.getByRole('button', { name: 'Verify certificate' }).click();
        await expect(page.getByText('Certificate not found')).toBeVisible();

        expect(errors).toEqual([]);
    });

    test('2. Auth boundaries, MFA gate, and applicant portal isolation', async ({ browser }) => {
        // Anonymous guard + wrong password
        const ctx1 = await browser.newContext();
        const page1 = await ctx1.newPage();
        await page1.goto('/dashboard');
        await expect(page1).toHaveURL(/\/sign-in/);
        await signIn(page1, CREDS.adminEmail, 'definitely-wrong-password');
        await expect(page1.getByText(/didn't match/i)).toBeVisible();
        await ctx1.close();

        // Staff without second factor -> /mfa/enrol
        const ctx2 = await browser.newContext();
        const page2 = await ctx2.newPage();
        await signIn(page2, CREDS.mfaPendingEmail, CREDS.mfaPendingPassword);
        await expect(page2).toHaveURL(/\/mfa\/enrol/);
        await expect(page2.getByRole('heading', { name: 'Enrol a second factor' })).toBeVisible();
        await ctx2.close();

        // Applicant-only isolation -> /portal only, never sees staff nav or internal notes
        const ctx3 = await browser.newContext();
        const page3 = await ctx3.newPage();
        const errors = trackPageErrors(page3);
        await signIn(page3, CREDS.applicantEmail, CREDS.applicantPassword);
        await expect(page3).toHaveURL(/\/portal/);
        await expect(page3.getByRole('navigation', { name: 'Primary navigation' })).toHaveCount(0);
        await expect(page3.getByText('APP-OWN-CASE')).toBeVisible();
        await expect(page3.getByText('APP-OTHER-CASE')).toHaveCount(0);

        await page3.getByRole('link', { name: 'Open application' }).first().click();
        await expect(page3.getByText('Thank you for starting your application.')).toBeVisible();
        await expect(page3.getByText('Internal staff note')).toHaveCount(0);

        // Attempting /dashboard bounces back to /portal
        await page3.goto('/dashboard');
        await expect(page3).toHaveURL(/\/portal/);
        expect(errors).toEqual([]);
        await ctx3.close();
    });

    test('3. Multi-tenant and team isolation enforcement', async ({ browser }) => {
        // Team member sees APP-E2E-TEAM
        const ctxCo = await browser.newContext();
        const pageCo = await ctxCo.newPage();
        await signIn(pageCo, CREDS.caseOfficerEmail, CREDS.caseOfficerPassword);
        await pageCo.goto('/applications');
        await expect(pageCo.getByText('APP-E2E-TEAM')).toBeVisible();
        await expect(pageCo.getByText('APP-E2E-B')).toHaveCount(0);
        await ctxCo.close();

        // Unassigned officer does NOT see APP-E2E-TEAM
        const ctxUn = await browser.newContext();
        const pageUn = await ctxUn.newPage();
        await signIn(pageUn, CREDS.unassignedEmail, CREDS.unassignedPassword);
        await pageUn.goto('/applications');
        await expect(pageUn.getByText('APP-E2E-TEAM')).toHaveCount(0);
        await ctxUn.close();

        // Second council admin sees APP-E2E-B and NOT dev-org cases
        const ctxB = await browser.newContext();
        const pageB = await ctxB.newPage();
        await signIn(pageB, CREDS.adminBEmail, CREDS.adminBPassword);
        await pageB.goto('/applications');
        await expect(pageB.getByText('APP-E2E-B')).toBeVisible();
        await expect(pageB.getByText('APP-OWN-CASE')).toHaveCount(0);
        await ctxB.close();
    });

    test('4. Full CoA lifecycle, certificate seal, public verification & revocation', async ({
        browser,
    }) => {
        const ctx = await browser.newContext();
        const page = await ctx.newPage();
        const errors = trackPageErrors(page);

        await signIn(page, CREDS.adminEmail, CREDS.adminPassword);
        await expect(page).toHaveURL(/\/dashboard/);
        await expect(page.getByRole('heading', { name: 'Workspace dashboard' })).toBeVisible();

        // Verify zero automated determination/scoring UI exists
        const bodyText = (await page.locator('body').innerText()).toLowerCase();
        expect(bodyText).not.toContain('auto-approve');
        expect(bodyText).not.toContain('eligibility score');

        // Create a fresh E2E application
        const uniqueName = `Tahlia E2E ${Date.now()}`;
        await page.goto('/applications');
        await page.getByLabel('Applicant full name').fill(uniqueName);
        await page.getByRole('button', { name: 'Create draft' }).click();
        await expect(page).toHaveURL(/\/applications\/[0-9a-f-]+/);
        await expect(page.getByRole('heading', { name: uniqueName })).toBeVisible();

        // Assign to me & advance stages
        await page.getByRole('button', { name: 'Assign to me' }).click();
        await page.waitForLoadState('networkidle');
        for (const label of [
            'Submit application',
            'Begin intake review',
            'Start case review',
            'Mark ready for committee',
            'Place in committee sitting',
        ]) {
            await page.getByRole('button', { name: label }).click();
            await page.waitForLoadState('networkidle');
        }

        // Add note, evidence request, draft review -> finalise review
        await page.getByLabel('Case note').fill('Verified community connection with local Elders.');
        await page.getByRole('button', { name: 'Add note' }).click();
        await page.waitForLoadState('networkidle');

        await page.getByLabel('Draft review notes').fill('Human assessment complete; ready for sitting.');
        await page.getByRole('button', { name: 'Save draft review' }).click();
        await page.waitForLoadState('networkidle');
        await page.getByRole('button', { name: 'Finalise review' }).click();
        await page.waitForLoadState('networkidle');

        // Propose committee decision -> vote -> finalise confirmed outcome
        await page.getByRole('button', { name: 'Propose decision' }).click();
        await page.waitForLoadState('networkidle');
        await page.getByRole('button', { name: 'Vote for' }).click();
        await page.waitForLoadState('networkidle');
        await page.getByRole('button', { name: 'Finalise decision' }).click();
        await page.waitForLoadState('networkidle');

        // Generate & cryptographically seal certificate
        await page.getByRole('button', { name: 'Generate certificate' }).click();
        await page.waitForLoadState('networkidle');
        await page.getByRole('button', { name: 'Sign and seal certificate' }).click();
        await page.waitForLoadState('networkidle');

        const verifyLink = page.getByRole('link', { name: 'Public verify page' }).first();
        const verifyHref = await verifyLink.getAttribute('href');
        expect(verifyHref).toBeTruthy();

        // Check PDF download returns a real PDF
        const pdfHref = await page.getByRole('link', { name: 'Download PDF' }).first().getAttribute('href');
        const pdfRes = await ctx.request.get(`${BASE_URL}${pdfHref}`);
        expect(pdfRes.status()).toBe(200);
        expect(pdfRes.headers()['content-type']).toContain('application/pdf');
        const pdfBuf = await pdfRes.body();
        expect(pdfBuf.subarray(0, 5).toString('utf8')).toBe('%PDF-');

        // Public unauthenticated verification + holder name check
        const pubCtx = await browser.newContext();
        const pubPage = await pubCtx.newPage();
        await pubPage.goto(`${BASE_URL}${verifyHref}`);
        await expect(pubPage.getByText('Valid & sealed')).toBeVisible();
        await pubPage.getByLabel('Printed holder name').fill(uniqueName);
        await pubPage.getByRole('button', { name: 'Check name' }).click();
        await expect(pubPage.getByText(/matches the sealed certificate/i)).toBeVisible();
        await pubPage.getByLabel('Printed holder name').fill('Wrong Holder Name');
        await pubPage.getByRole('button', { name: 'Check name' }).click();
        await expect(pubPage.getByText(/does not match/i)).toBeVisible();

        // Revoke certificate and confirm public verify reflects revocation
        await Promise.all([
            page.waitForResponse(
                (res) => res.url().includes('/revoke') && res.request().method() === 'POST',
            ),
            page.getByRole('button', { name: 'Revoke' }).first().click(),
        ]);
        await expect(page.getByText(/revoked/i).first()).toBeVisible();
        await pubPage.reload();
        await expect(pubPage.getByText('Revoked', { exact: true }).first()).toBeVisible();

        await pubCtx.close();
        expect(errors).toEqual([]);
        await ctx.close();
    });

    test('5. Board, Meetings + ICS, Single-Use Public Form, Audit Chain & Settings', async ({
        browser,
    }) => {
        const ctx = await browser.newContext();
        const page = await ctx.newPage();
        const errors = trackPageErrors(page);

        await signIn(page, CREDS.adminEmail, CREDS.adminPassword);

        // Work board: add task and move to Done
        const taskTitle = `E2E Task ${Date.now()}`;
        await page.goto('/board');
        await page.getByLabel('Task title').fill(taskTitle);
        await page.getByRole('button', { name: 'Add task' }).click();
        await expect(page.getByText(taskTitle)).toBeVisible();
        await Promise.all([
            page.waitForResponse(
                (res) => res.url().includes('/tasks/') && res.request().method() === 'POST',
            ),
            page.getByLabel(`Move ${taskTitle}`).selectOption('done'),
        ]);
        await page.reload();
        await expect(page.getByLabel(`Move ${taskTitle}`)).toHaveValue('done');

        // Meetings & ICS export
        const meetingTitle = `E2E Sitting ${Date.now()}`;
        await page.goto('/meetings');
        await page.getByLabel('Meeting title').fill(meetingTitle);
        await page.getByRole('button', { name: 'Schedule meeting' }).click();
        await expect(page).toHaveURL(/\/meetings\/[0-9a-f-]+/);
        await page.getByRole('button', { name: 'Attest quorum present' }).click();
        await page.waitForLoadState('networkidle');
        await expect(page.getByText('Quorum confirmed')).toBeVisible();

        const icsRes = await ctx.request.get(`${BASE_URL}/calendar/meetings.ics`);
        expect(icsRes.status()).toBe(200);
        expect(await icsRes.text()).toContain('BEGIN:VCALENDAR');

        // Single-use public form lifecycle
        const formTitle = `E2E Intake Form ${Date.now()}`;
        await page.goto('/forms');
        await page.getByLabel('Form title').fill(formTitle);
        await page.getByRole('button', { name: 'Create form' }).click();
        await expect(page).toHaveURL(/\/forms\/[0-9a-f-]+/);
        await page.getByRole('button', { name: 'Publish form' }).click();
        await page.waitForLoadState('networkidle');
        await page.getByRole('button', { name: 'Create invitation link' }).click();
        await page.waitForLoadState('networkidle');

        const shareUrlText = await page.locator('p.font-mono.text-primary').first().innerText();
        const sharePath = new URL(shareUrlText.trim()).pathname;

        const pubCtx = await browser.newContext();
        const pubPage = await pubCtx.newPage();
        await pubPage.goto(`${BASE_URL}${sharePath}`);
        await pubPage.getByLabel('Your name').fill('E2E Form Respondent');
        await pubPage.locator('#field-full_name').fill('E2E Form Respondent');
        await pubPage.locator('#field-community').fill('Bundjalung Community');
        await pubPage.getByRole('button', { name: 'Submit response' }).click();
        await expect(pubPage.getByRole('heading', { name: 'Thank you for your response' })).toBeVisible();

        // Revisiting single-use link must show closed/inactive
        await pubPage.goto(`${BASE_URL}${sharePath}`);
        await expect(pubPage.getByRole('heading', { name: 'This form link is no longer active' })).toBeVisible();
        await pubCtx.close();

        // Audit trail hash-chain verification + key health check + settings pages
        await page.goto('/audit');
        await expect(page.getByText('Hash chain verified intact')).toBeVisible();

        await page.goto('/settings/encryption-keys');
        await page.getByRole('button', { name: 'Run key health check' }).click();
        await expect(page.getByText('Encryption key health check passed.')).toBeVisible();

        for (const p of [
            '/clients',
            '/consents',
            '/representatives',
            '/reports',
            '/settings/security',
            '/settings/organisation',
            '/settings/people',
            '/settings/teams',
            '/settings/certificate',
            '/settings/correspondence',
            '/settings/api-keys',
            '/settings/webhooks',
            '/settings/sso',
            '/settings/retention',
            '/settings/break-glass',
        ]) {
            await page.goto(p);
            await expect(page.locator('h1')).toBeVisible();
        }

        // Sign out invalidates session
        await page.getByRole('button', { name: 'Sign out' }).click();
        await expect(page).toHaveURL(/\/sign-in/);
        await page.goto('/dashboard');
        await expect(page).toHaveURL(/\/sign-in/);

        expect(errors).toEqual([]);
        await ctx.close();
    });
});
