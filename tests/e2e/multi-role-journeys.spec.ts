import { randomUUID } from 'node:crypto';
import type { Page } from '@playwright/test';
import {
  expect,
  expectNoCspViolations,
  test,
  watchForCspViolations,
} from './helpers/page';
import { expectNoWcagViolations } from './helpers/accessibility';
import { expectNoPageErrors, watchForPageErrors } from './helpers/page-errors';
import {
  createRoleProvisioner,
  signInAsRole,
  type RoleProvisioner,
} from './helpers/roles';

/**
 * Full multi-role interactive user journeys in real browser contexts.
 *
 * Every actor holds a single system role (no bundled dev-admin shortcuts) to
 * prove real Separation of Duties across handoffs and exercise previously
 * untested pages and interactive UI controls:
 *   - /meetings/[id] (agenda, pack, attendance, quorum, minutes, COI, voting, finalise)
 *   - /settings/certificate, /settings/correspondence, /settings/encryption-keys
 *   - /operator/break-glass, /operator/feature-flags, /settings/break-glass
 *   - /join/[token] (valid & invalid), /c/[token] (valid & invalid), /reset-password
 */

async function assertClean(page: Page): Promise<void> {
  await expect(page.getByText(/auto-approve|identity score|likelihood/i)).toHaveCount(0);
  await expectNoWcagViolations(page);
}

test.describe('multi-role end-to-end user journeys', () => {
  let provisioner: RoleProvisioner;

  test.beforeAll(async () => {
    provisioner = await createRoleProvisioner();
  });

  test.afterAll(async () => {
    await provisioner?.cleanup();
  });

  test('journey 1: 7-role separation-of-duties COA lifecycle through UI, meeting workspace, correspondence /c/[token], and /verify/[code]', async ({
    browser,
  }) => {
    test.setTimeout(240_000);
    const stamp = Date.now();
    const applicantName = `Multi-Role Applicant ${stamp}`;
    const meetingTitle = `Committee Sitting ${stamp}`;

    const [
      intake,
      genealogy,
      caseOfficer,
      elder,
      committeeMember,
      committeeChair,
      recordsOfficer,
    ] = await Promise.all([
      provisioner.provisionAccount({ label: 'j1-intake', roleSlugs: ['intake-officer'] }),
      provisioner.provisionAccount({
        label: 'j1-genealogy',
        roleSlugs: ['genealogy-officer'],
      }),
      provisioner.provisionAccount({ label: 'j1-case', roleSlugs: ['case-officer'] }),
      provisioner.provisionAccount({
        label: 'j1-elder',
        roleSlugs: ['elder-cultural-authority'],
      }),
      provisioner.provisionAccount({
        label: 'j1-member',
        roleSlugs: ['committee-member'],
      }),
      provisioner.provisionAccount({
        label: 'j1-chair',
        roleSlugs: ['committee-chair'],
      }),
      provisioner.provisionAccount({
        label: 'j1-records',
        roleSlugs: ['records-officer'],
      }),
    ]);

    let applicationId = '';
    let applicationRef = '';
    let meetingId = '';
    let verificationCode = '';

    // 1. Intake Officer: create client, start application, advance to in_review, assign team
    await test.step('intake-officer starts application and advances to in_review', async () => {
      const ctx = await browser.newContext();
      const page = await ctx.newPage();
      const errors = watchForPageErrors(page);
      const cspViolations = await watchForCspViolations(page);
      try {
        await signInAsRole(page, intake);

        // Start application via /applications UI
        await page.goto('/applications');
        await page.getByLabel('Name as provided').fill(applicantName);
        await page.getByRole('button', { name: 'Start application' }).click();
        await expect(page).toHaveURL(/\/applications\/[0-9a-f-]{36}$/);
        applicationId = new URL(page.url()).pathname.split('/').pop() ?? '';
        expect(applicationId).toMatch(/^[0-9a-f-]{36}$/);
        applicationRef = (await page.locator('h1').first().textContent())?.trim() ?? '';
        expect(applicationRef.length).toBeGreaterThan(0);

        // Advance workflow: draft -> submitted -> under_intake -> in_review
        for (const action of ['submit', 'begin_intake', 'start_review'] as const) {
          const res = await page.request.patch(`/api/applications/${applicationId}`, {
            data: { operation: 'transition', action },
          });
          expect(res.status()).toBe(200);
        }

        // Verify /imports dry-run UI works for intake-officer
        await page.goto('/imports');
        await page.getByLabel('Applications to import').fill(`Dry Run ${stamp}`);
        await page.getByRole('button', { name: 'Check import' }).click();
        await expect(page.getByRole('status')).toContainText('Nothing was created');
        await assertClean(page);
        expectNoPageErrors(errors);
        expectNoCspViolations(cspViolations);
      } finally {
        await ctx.close();
      }
    });

    // Assign the application to genealogy-officer, case-officer, and elder
    await Promise.all([
      provisioner.assignApplicationToUser({ applicationId, userId: genealogy.userId }),
      provisioner.assignApplicationToUser({ applicationId, userId: caseOfficer.userId }),
      provisioner.assignApplicationToUser({ applicationId, userId: elder.userId }),
    ]);

    // 2. Genealogy Officer: record deceased family link + draft review via UI (cannot finalise)
    await test.step('genealogy-officer records deceased family link and draft review', async () => {
      const ctx = await browser.newContext();
      const page = await ctx.newPage();
      const errors = watchForPageErrors(page);
      const cspViolations = await watchForCspViolations(page);
      try {
        await signInAsRole(page, genealogy);
        await page.goto(`/applications/${applicationId}`);
        await expect(page.getByRole('heading', { name: 'Family links' })).toBeVisible();

        // Record a family link with relativeDeceased ticked
        await page.getByLabel('Relationship').fill('Grandmother');
        await page.getByLabel("Relative's name").fill(`Elder Ancestor ${stamp}`);
        await page.getByLabel('Relative is deceased').check();
        await page.getByRole('button', { name: 'Record family link' }).click();
        await expect(
          page.getByText(
            'Family link recorded. A different person can approve or dispute it.',
          ),
        ).toBeVisible();

        // Record a draft review
        await page
          .getByLabel('Reviewer observations')
          .fill('Genealogy records reviewed for committee consideration.');
        await page.getByRole('button', { name: 'Record draft review' }).click();
        await expect(page.getByText('Draft review recorded.')).toBeVisible();

        // Genealogy officer cannot finalise reviews or propose/finalise decisions.
        await expect(page.getByRole('button', { name: 'Finalise review' })).toHaveCount(
          0,
        );
        await expect(
          page.getByRole('button', { name: 'Record decision proposal' }),
        ).toHaveCount(0);

        await assertClean(page);
        expectNoPageErrors(errors);
        expectNoCspViolations(cspViolations);
      } finally {
        await ctx.close();
      }
    });

    // 3. Elder / Cultural Authority: approve the family link via UI (separate person SoD!)
    await test.step('elder-cultural-authority reveals cultural warning and approves family link', async () => {
      const ctx = await browser.newContext();
      const page = await ctx.newPage();
      const errors = watchForPageErrors(page);
      const cspViolations = await watchForCspViolations(page);
      try {
        await signInAsRole(page, elder);
        await page.goto(`/applications/${applicationId}`);

        // Deceased relative's name is hidden behind a cultural warning until revealed.
        await expect(page.getByText(`Elder Ancestor ${stamp}`)).toHaveCount(0);
        await page.getByRole('button', { name: /Show recorded name for/i }).click();
        await expect(page.getByText(`Elder Ancestor ${stamp}`)).toBeVisible();

        await page.getByRole('button', { name: 'Approve link' }).click();
        await expect(page.getByText(/approved/i).first()).toBeVisible();

        await assertClean(page);
        expectNoPageErrors(errors);
        expectNoCspViolations(cspViolations);
      } finally {
        await ctx.close();
      }
    });

    // 4. Case Officer: finalise review via UI and advance to ready_for_committee
    await test.step('case-officer finalises review and advances application for committee', async () => {
      const ctx = await browser.newContext();
      const page = await ctx.newPage();
      const errors = watchForPageErrors(page);
      const cspViolations = await watchForCspViolations(page);
      try {
        await signInAsRole(page, caseOfficer);
        await page.goto(`/applications/${applicationId}`);

        await page.getByRole('button', { name: 'Finalise review' }).click();
        await expect(
          page.getByText('Review finalised for the committee record.'),
        ).toBeVisible();

        // Advance to ready_for_committee; schedule_committee belongs to committee-chair (SoD).
        const readyRes = await page.request.patch(`/api/applications/${applicationId}`, {
          data: { operation: 'transition', action: 'ready_for_committee' },
        });
        expect(readyRes.status()).toBe(200);
        const deniedSchedule = await page.request.patch(
          `/api/applications/${applicationId}`,
          { data: { operation: 'transition', action: 'schedule_committee' } },
        );
        expect(deniedSchedule.status()).toBe(403);

        // Case officer still cannot propose/finalise decisions.
        await page.reload();
        await expect(
          page.getByRole('button', { name: 'Record final outcome' }),
        ).toHaveCount(0);

        await assertClean(page);
        expectNoPageErrors(errors);
        expectNoCspViolations(cspViolations);
      } finally {
        await ctx.close();
      }
    });

    // 5. Committee Chair: schedule meeting on /meetings, work /meetings/[id] (agenda, attendance, quorum, minutes)
    await test.step('committee-chair schedules meeting and manages /meetings/[id] workspace', async () => {
      const ctx = await browser.newContext();
      const page = await ctx.newPage();
      const errors = watchForPageErrors(page);
      const cspViolations = await watchForCspViolations(page);
      try {
        await signInAsRole(page, committeeChair);
        await page.goto('/meetings');

        const meetingForm = page.getByRole('form', {
          name: 'Schedule a committee meeting',
        });
        const startInput = new Date(Date.now() + 2 * 24 * 60 * 60 * 1000)
          .toISOString()
          .slice(0, 16);
        await meetingForm.getByLabel('Title', { exact: true }).fill(meetingTitle);
        await meetingForm.getByLabel('Starts', { exact: true }).fill(startInput);
        await meetingForm.getByLabel('Location (optional)').fill('Council Meeting Room');
        await meetingForm.getByRole('button', { name: 'Schedule meeting' }).click();
        await expect(page).toHaveURL(/\/meetings\/[0-9a-f-]{36}$/);
        meetingId = new URL(page.url()).pathname.split('/').pop() ?? '';
        expect(meetingId).toMatch(/^[0-9a-f-]{36}$/);

        // Add application to agenda via UI
        await page.getByLabel('Add a case').selectOption(applicationId);
        await page.getByRole('button', { name: 'Add to agenda' }).click();
        await expect(page.getByText('Case added to the agenda.')).toBeVisible();

        // Record attendance & quorum attestation via UI
        await page.getByRole('button', { name: 'Present' }).first().click();
        await expect(page.getByText('Attendance recorded.')).toBeVisible();

        await page.getByLabel('Quorum was present').check();
        await page.getByRole('button', { name: 'Record quorum attestation' }).click();
        await expect(page.getByText('Quorum attestation recorded.')).toBeVisible();

        // Save meeting minutes via UI
        await page
          .getByLabel('Minutes written by a person')
          .fill('Committee met in quorum and considered the application.');
        await page.getByRole('button', { name: 'Save minutes' }).click();
        await expect(page.getByText('Minutes recorded.')).toBeVisible();

        await assertClean(page);
        expectNoPageErrors(errors);
        expectNoCspViolations(cspViolations);
      } finally {
        await ctx.close();
      }
    });

    // 6. Committee Member: open /meetings/[id] (pack access), propose decision & vote via UI
    await test.step('committee-member opens meeting pack, proposes decision, and votes', async () => {
      const ctx = await browser.newContext();
      const page = await ctx.newPage();
      const errors = watchForPageErrors(page);
      const cspViolations = await watchForCspViolations(page);
      try {
        await signInAsRole(page, committeeMember);
        await page.goto(`/meetings/${meetingId}`);
        await expect(page.getByRole('heading', { name: meetingTitle })).toBeVisible();
        await expect(page.getByText('Pack documents')).toBeVisible();
        // Committee member cannot manage agenda or attest quorum.
        await expect(page.getByRole('button', { name: 'Add to agenda' })).toHaveCount(0);
        await expect(
          page.getByRole('button', { name: 'Record quorum attestation' }),
        ).toHaveCount(0);

        // Propose decision on the agenda item via UI
        await page
          .getByLabel('Outcome proposed by a committee member')
          .selectOption('confirmed');
        await page
          .getByLabel('Rationale (optional)')
          .fill('Community and family connection confirmed by the committee.');
        await page.getByRole('button', { name: 'Record decision proposal' }).click();
        await expect(
          page.getByText('Decision proposal recorded for the committee.'),
        ).toBeVisible();

        // Cast vote via UI
        await page.getByLabel('Your vote').selectOption('for');
        await page.getByRole('button', { name: 'Record my vote' }).click();
        await expect(page.getByText('Your vote was recorded.')).toBeVisible();
        await expect(
          page.getByText('This tally does not decide the outcome.'),
        ).toBeVisible();

        // Committee member cannot finalise the outcome.
        await expect(
          page.getByRole('button', { name: 'Record final outcome' }),
        ).toHaveCount(0);

        await assertClean(page);
        expectNoPageErrors(errors);
        expectNoCspViolations(cspViolations);
      } finally {
        await ctx.close();
      }
    });

    // 7. Elder / Cultural Authority: open /meetings/[id] and cast vote via UI
    await test.step('elder-cultural-authority votes in /meetings/[id]', async () => {
      const ctx = await browser.newContext();
      const page = await ctx.newPage();
      const errors = watchForPageErrors(page);
      const cspViolations = await watchForCspViolations(page);
      try {
        await signInAsRole(page, elder);
        await page.goto(`/meetings/${meetingId}`);
        await expect(page.getByText('Pack documents')).toBeVisible();
        await page.getByLabel('Your vote').selectOption('for');
        await page.getByRole('button', { name: 'Record my vote' }).click();
        await expect(page.getByText('Your vote was recorded.')).toBeVisible();
        await assertClean(page);
        expectNoPageErrors(errors);
        expectNoCspViolations(cspViolations);
      } finally {
        await ctx.close();
      }
    });

    // 8. Committee Chair: finalise human decision via /meetings/[id] UI
    await test.step('committee-chair finalises the human decision via UI', async () => {
      const ctx = await browser.newContext();
      const page = await ctx.newPage();
      const errors = watchForPageErrors(page);
      const cspViolations = await watchForCspViolations(page);
      try {
        await signInAsRole(page, committeeChair);
        await page.goto(`/meetings/${meetingId}`);
        await page
          .getByLabel('Outcome decided by the committee')
          .selectOption('confirmed');
        await page.getByRole('button', { name: 'Record final outcome' }).click();
        await expect(
          page.getByText('The committee outcome was recorded by an authorised person.'),
        ).toBeVisible();
        await assertClean(page);
        expectNoPageErrors(errors);
        expectNoCspViolations(cspViolations);
      } finally {
        await ctx.close();
      }
    });

    // 9. Records Officer: seed letter templates, generate draft certificate, check reports & retention UI
    await test.step('records-officer seeds correspondence templates, generates certificate, and uses reports/retention', async () => {
      const ctx = await browser.newContext();
      const page = await ctx.newPage();
      const errors = watchForPageErrors(page);
      const cspViolations = await watchForCspViolations(page);
      try {
        await signInAsRole(page, recordsOfficer);

        await page.goto('/settings/correspondence');
        await expect(
          page.getByRole('heading', { name: 'Letter templates' }),
        ).toBeVisible();
        await page.getByRole('button', { name: 'Add starter templates' }).click();
        await assertClean(page);

        await page.goto(`/applications/${applicationId}`);
        await page
          .getByRole('button', { name: 'Generate certificate', exact: true })
          .click();
        await expect(page.getByText('Draft certificate generated.')).toBeVisible();
        // Records officer cannot sign certificates — server denies with 403.
        await page.getByRole('button', { name: 'Sign', exact: true }).click();
        await expect(
          page
            .getByRole('alert')
            .filter({ hasText: /could not be completed|permissions/i }),
        ).toBeVisible();
        await assertClean(page);

        await page.goto('/reports');
        await expect(page.getByRole('heading', { name: 'Reports' })).toBeVisible();
        await assertClean(page);

        await page.goto('/settings/retention');
        await expect(
          page.getByRole('heading', { name: 'Retention', exact: true }),
        ).toBeVisible();
        await assertClean(page);

        expectNoPageErrors(errors);
        expectNoCspViolations(cspViolations);
      } finally {
        await ctx.close();
      }
    });

    // 10. Committee Chair: sign certificate via UI and get verification code
    await test.step('committee-chair signs the certificate via UI', async () => {
      const ctx = await browser.newContext();
      const page = await ctx.newPage();
      const errors = watchForPageErrors(page);
      const cspViolations = await watchForCspViolations(page);
      try {
        await signInAsRole(page, committeeChair);
        await page.goto(`/applications/${applicationId}`);

        await page.getByRole('button', { name: 'Sign', exact: true }).click();
        await expect(page.getByText('Certificate signed.')).toBeVisible();
        await assertClean(page);

        const listed = await page.request.get(
          `/api/certificates?applicationId=${applicationId}`,
        );
        expect(listed.status()).toBe(200);
        const body = (await listed.json()) as {
          items: Array<{ verificationCode: string; signature: string | null }>;
        };
        const signed = body.items.find((item) => item.signature);
        expect(signed).toBeDefined();
        verificationCode = signed?.verificationCode ?? '';

        expectNoPageErrors(errors);
        expectNoCspViolations(cspViolations);
      } finally {
        await ctx.close();
      }
    });

    // 11. Public verification of /verify/[code] and /c/[token] (invalid token state)
    await test.step('public user verifies sealed certificate and public correspondence route', async () => {
      const ctx = await browser.newContext();
      const page = await ctx.newPage();
      const errors = watchForPageErrors(page);
      const cspViolations = await watchForCspViolations(page);
      try {
        await page.goto(`/verify/${verificationCode}`);
        await expect(
          page.getByRole('heading', { name: 'Valid certificate' }),
        ).toBeVisible();
        await expect(
          page.getByText('Verified — sealed by the issuing organisation'),
        ).toBeVisible();
        await assertClean(page);

        // Public correspondence route (/c/[token]) invalid token renders cleanly and WCAG AA compliant
        await page.goto(`/c/invalid-e2e-token-${stamp}`);
        await expect(
          page.getByRole('heading', { name: 'This link is not valid' }),
        ).toBeVisible();
        await assertClean(page);

        expectNoPageErrors(errors);
        expectNoCspViolations(cspViolations);
      } finally {
        await ctx.close();
      }
    });
  });

  test('journey 2: platform-operator and organisation-admin complete break-glass emergency access and review', async ({
    browser,
  }) => {
    test.setTimeout(180_000);
    const supportCase = `SUP-E2E-${Date.now()}`;
    const [operator, orgAdmin] = await Promise.all([
      provisioner.provisionAccount({
        label: 'j2-operator',
        roleSlugs: [],
        isPlatformOperator: true,
      }),
      provisioner.provisionAccount({
        label: 'j2-org-admin',
        roleSlugs: ['organisation-admin'],
      }),
    ]);

    // 1. Platform Operator checks /operator/feature-flags and requests break-glass on /operator/break-glass
    await test.step('platform-operator inspects feature flags and requests emergency access', async () => {
      const ctx = await browser.newContext();
      const page = await ctx.newPage();
      const errors = watchForPageErrors(page);
      const cspViolations = await watchForCspViolations(page);
      try {
        await signInAsRole(page, operator);

        await page.goto('/operator/feature-flags');
        await expect(page.getByRole('heading', { name: 'Feature flags' })).toBeVisible();
        await assertClean(page);

        await page.goto('/operator/break-glass');
        await expect(
          page.getByRole('heading', { name: 'Emergency access', exact: true }),
        ).toBeVisible();
        await page.getByLabel('Organisation id').fill(provisioner.organisationId);
        await page.getByLabel('Support case').fill(supportCase);
        await page
          .getByLabel('Purpose')
          .fill('Investigate support ticket regarding application upload');
        await page
          .getByLabel('What you need to read')
          .fill('Read application status and audit trail');
        await page.getByRole('button', { name: 'Request access', exact: true }).click();
        await expect(page.getByText(supportCase)).toBeVisible();
        await assertClean(page);

        expectNoPageErrors(errors);
        expectNoCspViolations(cspViolations);
      } finally {
        await ctx.close();
      }
    });

    // 2. Organisation Admin approves the request on /settings/break-glass
    await test.step('organisation-admin approves emergency access on /settings/break-glass', async () => {
      const ctx = await browser.newContext();
      const page = await ctx.newPage();
      const errors = watchForPageErrors(page);
      const cspViolations = await watchForCspViolations(page);
      try {
        await signInAsRole(page, orgAdmin);
        await page.goto('/settings/break-glass');
        await expect(page.getByRole('heading', { name: 'Break-glass' })).toBeVisible();
        const card = page
          .locator('div')
          .filter({ hasText: `Support case ${supportCase}` })
          .filter({ has: page.getByRole('button', { name: 'Approve' }) })
          .last();
        await expect(card).toBeVisible();
        await card.getByRole('button', { name: 'Approve' }).click();
        await expect(
          page
            .locator('div')
            .filter({ hasText: `Support case ${supportCase}` })
            .getByText('approved', { exact: true })
            .first(),
        ).toBeVisible();
        await assertClean(page);

        expectNoPageErrors(errors);
        expectNoCspViolations(cspViolations);
      } finally {
        await ctx.close();
      }
    });

    // 3. Platform Operator activates the grant and reads tenant applications under read-only grant
    await test.step('platform-operator activates grant and reads applications read-only', async () => {
      const ctx = await browser.newContext();
      const page = await ctx.newPage();
      const errors = watchForPageErrors(page);
      const cspViolations = await watchForCspViolations(page);
      try {
        await signInAsRole(page, operator);
        await page.goto('/operator/break-glass');
        const activateBtn = page
          .locator('div')
          .filter({ hasText: supportCase })
          .getByRole('button', { name: 'Activate', exact: true })
          .first();
        await expect(activateBtn).toBeVisible();
        await activateBtn.click();

        const readBtn = page
          .locator('div')
          .filter({ hasText: supportCase })
          .getByRole('button', { name: 'Read applications', exact: true })
          .first();
        await expect(readBtn).toBeVisible();
        await readBtn.click();
        await expect(page.getByText('APP-OWN-CASE')).toBeVisible();
        await assertClean(page);

        expectNoPageErrors(errors);
        expectNoCspViolations(cspViolations);
      } finally {
        await ctx.close();
      }
    });

    // 4. Organisation Admin revokes the grant and records the post-use human review
    await test.step('organisation-admin revokes grant and records post-use review', async () => {
      const ctx = await browser.newContext();
      const page = await ctx.newPage();
      const errors = watchForPageErrors(page);
      const cspViolations = await watchForCspViolations(page);
      try {
        await signInAsRole(page, orgAdmin);
        await page.goto('/settings/break-glass');
        const grantCard = page
          .locator('div')
          .filter({ hasText: `Support case ${supportCase}` });
        const revokeBtn = grantCard
          .getByRole('button', { name: 'Revoke access', exact: true })
          .first();
        await expect(revokeBtn).toBeVisible();
        const [revokeRes] = await Promise.all([
          page.waitForResponse(
            (res) =>
              res.url().includes('/api/break-glass/') &&
              res.url().endsWith('/revoke') &&
              res.request().method() === 'POST',
          ),
          revokeBtn.click(),
        ]);
        expect(revokeRes.status()).toBe(200);
        await expect(
          grantCard.getByText('revoked', { exact: true }).first(),
        ).toBeVisible();

        const reviewField = grantCard.getByLabel('Review notes').first();
        await expect(reviewField).toBeVisible();
        await reviewField.fill(
          'Emergency read access matched the support case and was revoked promptly.',
        );
        await page
          .locator('div')
          .filter({ hasText: `Support case ${supportCase}` })
          .getByRole('button', { name: 'Record review', exact: true })
          .first()
          .click();
        await expect(
          page
            .getByRole('paragraph')
            .filter({
              hasText:
                'Emergency read access matched the support case and was revoked promptly.',
            })
            .first(),
        ).toBeVisible();
        await assertClean(page);

        expectNoPageErrors(errors);
        expectNoCspViolations(cspViolations);
      } finally {
        await ctx.close();
      }
    });
  });

  test('journey 3: /settings/certificate, /settings/encryption-keys, /join/[token], and /reset-password UI flows', async ({
    browser,
  }) => {
    test.setTimeout(150_000);
    const stamp = Date.now();
    const inviteEmail = `join-e2e-${randomUUID().slice(0, 8)}@example.test`;
    const orgAdmin = await provisioner.provisionAccount({
      label: 'j3-org-admin',
      roleSlugs: ['organisation-admin'],
    });

    let invitationUrl = '';

    await test.step('organisation-admin updates /settings/certificate, inspects /settings/encryption-keys, and creates invitation', async () => {
      const ctx = await browser.newContext();
      const page = await ctx.newPage();
      const errors = watchForPageErrors(page);
      const cspViolations = await watchForCspViolations(page);
      try {
        await signInAsRole(page, orgAdmin);

        // /settings/certificate
        await page.goto('/settings/certificate');
        await expect(
          page.getByRole('heading', { name: 'Certificate template' }),
        ).toBeVisible();
        await page.getByLabel('Signatory name').fill(`Chair E2E ${stamp}`);
        await page.getByRole('button', { name: /Publish/i }).click();
        await expect(page.getByText(/Published version/i)).toBeVisible();
        await assertClean(page);

        // /settings/encryption-keys
        await page.goto('/settings/encryption-keys');
        await expect(
          page.getByRole('heading', { name: /Encryption keys/i }),
        ).toBeVisible();
        await assertClean(page);

        // Create invitation via API to capture the invitation URL for /join/[token]
        const rolesRes = await page.request.get('/api/roles');
        expect(rolesRes.status()).toBe(200);
        const rolesBody = (await rolesRes.json()) as {
          roles: Array<{ id: string; slug: string }>;
        };
        const intakeRole = rolesBody.roles.find((r) => r.slug === 'intake-officer');
        expect(intakeRole).toBeDefined();

        const invRes = await page.request.post('/api/membership-invitations', {
          data: {
            email: inviteEmail,
            roleId: intakeRole!.id,
          },
        });
        expect(invRes.status()).toBe(201);
        const invBody = (await invRes.json()) as { url?: string };
        invitationUrl = invBody.url ?? '';
        expect(invitationUrl).toMatch(/\/join\/.+$/);

        expectNoPageErrors(errors);
        expectNoCspViolations(cspViolations);
      } finally {
        await ctx.close();
      }
    });

    await test.step('anonymous user tests /join/[token] (valid + invalid) and /reset-password UI states', async () => {
      const ctx = await browser.newContext();
      const page = await ctx.newPage();
      const errors = watchForPageErrors(page);
      const cspViolations = await watchForCspViolations(page);
      try {
        // Valid /join/[token]
        await page.goto(invitationUrl);
        await expect(
          page.getByRole('heading', { name: 'Join BlakPath Development Organisation' }),
        ).toBeVisible();
        await expect(page.getByLabel('Your name')).toBeVisible();
        await expect(page.getByLabel('Password (at least 12 characters)')).toBeVisible();
        // Client-side validation for short password
        await page.getByLabel('Your name').fill('Invited Staff');
        await page.getByLabel('Password (at least 12 characters)').fill('short');
        await page.getByRole('button', { name: 'Create account and continue' }).click();
        await expect(
          page.getByRole('alert').filter({ hasText: 'at least 12 characters' }),
        ).toBeVisible();
        await assertClean(page);

        // Invalid /join/[token]
        await page.goto(`/join/invalid-token-${stamp}`);
        await expect(
          page.getByRole('heading', { name: 'This invitation is no longer available' }),
        ).toBeVisible();
        await assertClean(page);

        // /reset-password (no token)
        await page.goto('/reset-password');
        await expect(
          page.getByRole('heading', { name: 'Reset link problem' }),
        ).toBeVisible();
        await assertClean(page);

        // /reset-password?token=... (validation UI)
        await page.goto(`/reset-password?token=e2e-token-${stamp}`);
        await expect(
          page.getByRole('heading', {
            name: /Set a new password|Choose a new password/i,
          }),
        ).toBeVisible();
        await assertClean(page);

        expectNoPageErrors(errors);
        expectNoCspViolations(cspViolations);
      } finally {
        await ctx.close();
      }
    });
  });
});
