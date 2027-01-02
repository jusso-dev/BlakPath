import { randomUUID } from 'node:crypto';
import type { Browser, Page } from '@playwright/test';
import postgres from 'postgres';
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
  type RoleAccount,
  type RoleProvisioner,
} from './helpers/roles';

/**
 * End-to-end role-level access, navigation, UI, and WCAG 2.2 AA matrix covering
 * all 11 BlakPath system roles:
 *
 *   1. applicant
 *   2. applicant-representative
 *   3. intake-officer
 *   4. case-officer
 *   5. genealogy-officer
 *   6. elder-cultural-authority
 *   7. committee-member
 *   8. committee-chair
 *   9. records-officer
 *  10. organisation-admin (pure — proves Separation of Duties)
 *  11. platform-operator
 *
 * Every visit asserts:
 *   - zero uncaught page errors
 *   - zero CSP violations (enforced by ./helpers/page)
 *   - zero WCAG 2.2 AA axe-core violations
 *   - zero software identity-determination wording
 */

async function assertCleanPage(page: Page): Promise<void> {
  if (new URL(page.url()).pathname !== '/') {
    await expect(page.getByText(/auto-approve|identity score|likelihood/i)).toHaveCount(
      0,
    );
  }
  await expect(page.getByRole('heading', { name: /Something went wrong/i })).toHaveCount(
    0,
  );
  await expectNoWcagViolations(page);
}

async function expectAllowedRoute(
  page: Page,
  path: string,
  heading: string | RegExp,
): Promise<void> {
  await test.step(`allowed: ${path}`, async () => {
    const response = await page.goto(path);
    expect(response?.status() ?? 200, `${path} returned server error`).toBeLessThan(500);
    await expect(page.getByRole('heading', { name: heading }).first()).toBeVisible();
    await assertCleanPage(page);
  });
}

async function expectDeniedStaffRoute(page: Page, path: string): Promise<void> {
  await test.step(`denied: ${path}`, async () => {
    const response = await page.goto(path);
    expect(response?.status() ?? 200, `${path} returned server error`).toBeLessThan(500);
    // Staff pages render a clean access-refusal notice or redirect without 500s.
    // Match explicit refusal wording only (never a generic "permissions" heading).
    const deniedText = page.getByText(
      /do not have access|do not have permission|does not include this task|is not available to your role|cannot edit|only organisation administrators|application unavailable|access denied|not authorised/i,
    );
    const redirectedAway = !new URL(page.url()).pathname.startsWith(path);
    if (!redirectedAway) {
      await expect(deniedText.first()).toBeVisible();
    }
    await assertCleanPage(page);
  });
}

test.describe('all 11 system roles — page access, UI controls, and WCAG 2.2 AA', () => {
  let provisioner: RoleProvisioner;
  let ownCaseId: string;
  let otherCaseId: string;
  const createdConsentIds: string[] = [];
  const createdRepAuthIds: string[] = [];

  async function linkRepresentativeAppendOnly(
    organisationId: string,
    representativeUserId: string,
  ): Promise<void> {
    const databaseUrl =
      process.env.DATABASE_URL ??
      'postgres://blakpath:blakpath@localhost:5432/blakpath_test';
    const sql = postgres(databaseUrl, { max: 1 });
    try {
      const [applicant] = await sql<{ id: string }[]>`
        select id from users where email = 'applicant@blakpath.local' limit 1
      `;
      if (!applicant) {
        throw new Error('Seeded applicant@blakpath.local not found.');
      }
      const consentId = randomUUID();
      const repAuthId = randomUUID();
      const expiresAt = new Date(Date.now() + 7 * 24 * 60 * 60 * 1000);
      await sql`
        insert into consent_records (
          id, organisation_id, subject_user_id, purpose, method, status, granted_at, expires_at
        )
        values (
          ${consentId},
          ${organisationId},
          ${applicant.id},
          'representative-access',
          'online_portal',
          'granted',
          now(),
          ${expiresAt}
        )
      `;
      await sql`
        insert into representative_authorisations (
          id, organisation_id, subject_user_id, representative_user_id,
          purpose, status, granted_at, expires_at, consent_record_id
        )
        values (
          ${repAuthId},
          ${organisationId},
          ${applicant.id},
          ${representativeUserId},
          'Assist applicant with Confirmation of Aboriginality portal',
          'active',
          now(),
          ${expiresAt},
          ${consentId}
        )
      `;
      createdConsentIds.push(consentId);
      createdRepAuthIds.push(repAuthId);
    } finally {
      await sql.end({ timeout: 5 });
    }
  }

  test.beforeAll(async () => {
    provisioner = await createRoleProvisioner();
    ownCaseId = await provisioner.getSeededApplicantCaseId();
    otherCaseId = await provisioner.getSeededOtherCaseId();
  });

  test.afterAll(async () => {
    if (createdRepAuthIds.length > 0 || createdConsentIds.length > 0) {
      const databaseUrl =
        process.env.DATABASE_URL ??
        'postgres://blakpath:blakpath@localhost:5432/blakpath_test';
      const sql = postgres(databaseUrl, { max: 1 });
      try {
        if (createdRepAuthIds.length > 0) {
          await sql`
            delete from representative_authorisations
            where id = any(${createdRepAuthIds}::uuid[])
          `;
        }
        // consent_records is append-only (rejects direct DELETE while the
        // organisation exists), so revoke test consents cleanly instead.
        if (createdConsentIds.length > 0) {
          await sql`
            update consent_records
            set status = 'revoked', revoked_at = now()
            where id = any(${createdConsentIds}::uuid[])
          `;
        }
      } finally {
        await sql.end({ timeout: 5 });
      }
    }
    await provisioner?.cleanup();
  });

  async function withRolePage(
    browser: Browser,
    account: RoleAccount,
    fn: (page: Page) => Promise<void>,
  ): Promise<void> {
    const context = await browser.newContext();
    const page = await context.newPage();
    const pageErrors = watchForPageErrors(page);
    const cspViolations = await watchForCspViolations(page);
    try {
      await signInAsRole(page, account);
      await fn(page);
      expectNoPageErrors(pageErrors);
      expectNoCspViolations(cspViolations);
    } finally {
      await context.close();
    }
  }

  test('roles 1–2: applicant and applicant-representative stay in the portal and never see the staff shell', async ({
    browser,
  }) => {
    test.setTimeout(120_000);
    const applicant = await provisioner.provisionAccount({
      label: 'matrix-applicant',
      roleSlugs: ['applicant'],
    });
    const representative = await provisioner.provisionAccount({
      label: 'matrix-representative',
      roleSlugs: ['applicant-representative'],
    });
    await linkRepresentativeAppendOnly(provisioner.organisationId, representative.userId);

    // 1. Applicant (fresh account with no cases yet)
    await withRolePage(browser, applicant, async (page) => {
      await expect(page).toHaveURL(/\/portal$/);
      await expect(
        page.getByRole('navigation', { name: 'Primary navigation' }),
      ).toHaveCount(0);
      await expect(
        page.getByRole('navigation', { name: 'Your application' }),
      ).toBeVisible();
      await assertCleanPage(page);

      await page.goto('/home');
      await expect(page).toHaveURL(/\/portal$/);

      // Cannot open another person's case or any staff/operator page.
      for (const blocked of [
        '/dashboard',
        '/applications',
        '/clients',
        '/board',
        '/meetings',
        '/forms',
        '/reports',
        '/imports',
        '/consents',
        '/representatives',
        '/rights-requests',
        '/audit',
        '/settings/people',
        '/settings/organisation',
        '/settings/encryption-keys',
        '/operator/break-glass',
        '/operator/feature-flags',
      ]) {
        await page.goto(blocked);
        await expect(page).not.toHaveURL(new RegExp(`${blocked}$`));
        await expect(
          page.getByRole('navigation', { name: 'Primary navigation' }),
        ).toHaveCount(0);
      }

      await expectAllowedRoute(page, '/account/security', 'Enrol a second factor');
      await expectAllowedRoute(
        page,
        '/organisations/dev-org/apply',
        'Start an application',
      );
    });

    // 2. Applicant Representative — portal-only shell, starts and views an application
    await withRolePage(browser, representative, async (page) => {
      await expect(page).toHaveURL(/\/portal$/);
      await expect(
        page.getByRole('navigation', { name: 'Primary navigation' }),
      ).toHaveCount(0);
      await expect(
        page.getByRole('navigation', { name: 'Your application' }),
      ).toBeVisible();
      await expect(page.getByText('APP-OTHER-CASE')).toHaveCount(0);
      await assertCleanPage(page);

      // Start an application through the public organisation apply page.
      await expectAllowedRoute(
        page,
        '/organisations/dev-org/apply',
        'Start an application',
      );
      const repApplicantName = `Represented Person ${Date.now()}`;
      await page.getByLabel('Your name').fill(repApplicantName);
      await page.getByLabel(/BlakPath does not determine Aboriginality/i).check();
      await page.getByRole('button', { name: 'Start application' }).click();
      await expect(page).toHaveURL(/\/portal\/[0-9a-f-]+$/);
      await expect(
        page.getByRole('navigation', { name: 'Primary navigation' }),
      ).toHaveCount(0);
      await assertCleanPage(page);

      // Blocked from unrepresented applicant case and staff/operator pages.
      await page.goto(`/portal/${otherCaseId}`);
      await expect(page.getByText('Someone Else')).toHaveCount(0);
      await assertCleanPage(page);

      for (const blocked of ['/dashboard', '/applications', '/operator/break-glass']) {
        await page.goto(blocked);
        await expect(page).not.toHaveURL(new RegExp(`${blocked}$`));
      }
      await expectAllowedRoute(page, '/account/security', 'Enrol a second factor');
    });
  });

  test('roles 3–5: intake-officer, case-officer, and genealogy-officer journeys and boundaries', async ({
    browser,
  }) => {
    test.setTimeout(180_000);
    const intake = await provisioner.provisionAccount({
      label: 'matrix-intake',
      roleSlugs: ['intake-officer'],
    });
    const caseOfficer = await provisioner.provisionAccount({
      label: 'matrix-case',
      roleSlugs: ['case-officer'],
    });
    const genealogy = await provisioner.provisionAccount({
      label: 'matrix-genealogy',
      roleSlugs: ['genealogy-officer'],
    });
    await provisioner.assignApplicationToUser({
      applicationId: ownCaseId,
      userId: caseOfficer.userId,
    });
    await provisioner.assignApplicationToUser({
      applicationId: ownCaseId,
      userId: genealogy.userId,
    });

    // 3. Intake Officer
    await withRolePage(browser, intake, async (page) => {
      await expectAllowedRoute(page, '/dashboard', 'Dashboard');
      await expectAllowedRoute(page, '/applications', 'Applications');
      await expect(page.getByLabel('Name as provided')).toBeVisible();
      await expect(page.getByRole('button', { name: 'Start application' })).toBeVisible();
      await expectAllowedRoute(page, `/applications/${ownCaseId}`, /APP-OWN-CASE/);
      await expectAllowedRoute(page, '/clients', 'Clients');
      await expectAllowedRoute(page, '/board', 'Work board');
      await expectAllowedRoute(page, '/meetings', /Committee meetings/i);
      await expectAllowedRoute(page, '/forms', 'Forms');
      await expectAllowedRoute(page, '/imports', 'Imports');
      await expect(page.getByRole('button', { name: 'Check import' })).toBeVisible();
      await expectAllowedRoute(page, '/consents', 'Consents');
      await expectAllowedRoute(page, '/representatives', 'Representatives');
      await expect(page.getByLabel('Authority expires on (optional)')).toBeVisible();
      await expectAllowedRoute(page, '/rights-requests', 'Rights requests');
      await expectAllowedRoute(page, '/notifications', 'Notifications');
      await expectAllowedRoute(page, '/settings/security', 'Account security');

      // Denied admin, audit, retention, reporting, certificate/correspondence templates, operator
      for (const denied of [
        '/reports',
        '/audit',
        '/audit/review',
        '/settings/people',
        '/settings/teams',
        '/settings/organisation',
        '/settings/api-keys',
        '/settings/webhooks',
        '/settings/sso',
        '/settings/retention',
        '/settings/certificate',
        '/settings/correspondence',
        '/settings/break-glass',
        '/settings/encryption-keys',
        '/operator/break-glass',
        '/operator/feature-flags',
      ]) {
        await expectDeniedStaffRoute(page, denied);
      }
    });

    // 4. Case Officer (assigned-scoped)
    await withRolePage(browser, caseOfficer, async (page) => {
      await expectAllowedRoute(page, '/applications', 'Applications');
      await expect(page.getByRole('button', { name: 'Start application' })).toHaveCount(
        0,
      );
      await expectAllowedRoute(page, `/applications/${ownCaseId}`, /APP-OWN-CASE/);
      // Unassigned case is refused.
      await page.goto(`/applications/${otherCaseId}`);
      await expect(
        page.getByRole('heading', { name: 'Application unavailable' }),
      ).toBeVisible();
      await assertCleanPage(page);

      await expectAllowedRoute(page, '/clients', 'Clients');
      await expectAllowedRoute(page, '/board', 'Work board');
      await expectAllowedRoute(page, '/meetings', /Committee meetings/i);
      await expectAllowedRoute(page, '/forms', 'Forms');
      await expectAllowedRoute(page, '/consents', 'Consents');
      await expectAllowedRoute(page, '/representatives', 'Representatives');
      await expect(page.getByLabel('Authority expires on (optional)')).toBeVisible();
      await expectAllowedRoute(page, '/rights-requests', 'Rights requests');
      await expectAllowedRoute(page, '/notifications', 'Notifications');
      await expectAllowedRoute(page, '/settings/security', 'Account security');

      for (const denied of [
        '/dashboard',
        '/imports',
        '/reports',
        '/audit',
        '/settings/people',
        '/settings/teams',
        '/settings/organisation',
        '/settings/retention',
        '/settings/certificate',
        '/settings/break-glass',
        '/operator/break-glass',
      ]) {
        await expectDeniedStaffRoute(page, denied);
      }
    });

    // 5. Genealogy Officer (assigned-scoped research, no intake/decision/admin)
    await withRolePage(browser, genealogy, async (page) => {
      await expectAllowedRoute(page, '/applications', 'Applications');
      await expect(page.getByRole('button', { name: 'Start application' })).toHaveCount(
        0,
      );
      await expectAllowedRoute(page, `/applications/${ownCaseId}`, /APP-OWN-CASE/);
      await page.goto(`/applications/${otherCaseId}`);
      await expect(
        page.getByRole('heading', { name: 'Application unavailable' }),
      ).toBeVisible();
      await assertCleanPage(page);

      await expectAllowedRoute(page, '/consents', 'Consents');
      await expectAllowedRoute(page, '/notifications', 'Notifications');
      await expectAllowedRoute(page, '/settings/security', 'Account security');

      for (const denied of [
        '/dashboard',
        '/clients',
        '/forms',
        '/imports',
        '/meetings',
        '/reports',
        '/representatives',
        '/rights-requests',
        '/audit',
        '/settings/people',
        '/settings/teams',
        '/settings/organisation',
        '/settings/retention',
        '/settings/break-glass',
        '/operator/break-glass',
      ]) {
        await expectDeniedStaffRoute(page, denied);
      }
    });
  });

  test('roles 6–8: elder-cultural-authority, committee-member, and committee-chair journeys and boundaries', async ({
    browser,
  }) => {
    test.setTimeout(180_000);
    const elder = await provisioner.provisionAccount({
      label: 'matrix-elder',
      roleSlugs: ['elder-cultural-authority'],
    });
    const member = await provisioner.provisionAccount({
      label: 'matrix-committee-member',
      roleSlugs: ['committee-member'],
    });
    const chair = await provisioner.provisionAccount({
      label: 'matrix-committee-chair',
      roleSlugs: ['committee-chair'],
    });
    await provisioner.assignApplicationToUser({
      applicationId: ownCaseId,
      userId: elder.userId,
    });

    // 6. Elder / Cultural Authority
    await withRolePage(browser, elder, async (page) => {
      await expectAllowedRoute(page, '/applications', 'Applications');
      await expectAllowedRoute(page, `/applications/${ownCaseId}`, /APP-OWN-CASE/);
      await expectAllowedRoute(page, '/meetings', /Committee meetings/i);
      // Elder cannot import or schedule meetings.
      await expect(page.getByRole('button', { name: 'Add calendar file' })).toHaveCount(
        0,
      );
      await expectAllowedRoute(page, '/consents', 'Consents');
      await expectAllowedRoute(page, '/notifications', 'Notifications');
      await expectAllowedRoute(page, '/settings/security', 'Account security');

      for (const denied of [
        '/dashboard',
        '/clients',
        '/forms',
        '/imports',
        '/reports',
        '/representatives',
        '/audit',
        '/settings/people',
        '/settings/teams',
        '/settings/organisation',
        '/settings/retention',
        '/settings/certificate',
        '/settings/correspondence',
        '/settings/break-glass',
        '/operator/break-glass',
      ]) {
        await expectDeniedStaffRoute(page, denied);
      }
    });

    // 7. Committee Member
    await withRolePage(browser, member, async (page) => {
      await expectAllowedRoute(page, '/dashboard', 'Dashboard');
      await expectAllowedRoute(page, '/applications', 'Applications');
      await expectAllowedRoute(page, `/applications/${ownCaseId}`, /APP-OWN-CASE/);
      await expectAllowedRoute(page, '/meetings', /Committee meetings/i);
      await expect(page.getByRole('button', { name: 'Add calendar file' })).toHaveCount(
        0,
      );
      await expectAllowedRoute(page, '/forms', 'Forms');
      await expectAllowedRoute(page, '/consents', 'Consents');
      await expectAllowedRoute(page, '/notifications', 'Notifications');
      await expectAllowedRoute(page, '/settings/security', 'Account security');

      for (const denied of [
        '/clients',
        '/imports',
        '/reports',
        '/representatives',
        '/rights-requests',
        '/audit',
        '/settings/people',
        '/settings/teams',
        '/settings/organisation',
        '/settings/retention',
        '/settings/certificate',
        '/settings/correspondence',
        '/settings/break-glass',
        '/operator/break-glass',
      ]) {
        await expectDeniedStaffRoute(page, denied);
      }
    });

    // 8. Committee Chair
    await withRolePage(browser, chair, async (page) => {
      await expectAllowedRoute(page, '/dashboard', 'Dashboard');
      await expectAllowedRoute(page, '/applications', 'Applications');
      await expectAllowedRoute(page, `/applications/${ownCaseId}`, /APP-OWN-CASE/);
      await expectAllowedRoute(page, '/meetings', /Committee meetings/i);
      await expect(page.getByRole('button', { name: 'Add calendar file' })).toBeVisible();
      await expect(page.getByRole('button', { name: /Outlook sync/ })).toBeVisible();
      await expectAllowedRoute(page, '/forms', 'Forms');
      await expectAllowedRoute(page, '/consents', 'Consents');
      await expectAllowedRoute(page, '/rights-requests', 'Rights requests');
      await expectAllowedRoute(page, '/notifications', 'Notifications');
      await expectAllowedRoute(page, '/settings/security', 'Account security');

      for (const denied of [
        '/clients',
        '/imports',
        '/reports',
        '/representatives',
        '/audit',
        '/settings/people',
        '/settings/teams',
        '/settings/organisation',
        '/settings/api-keys',
        '/settings/webhooks',
        '/settings/sso',
        '/settings/retention',
        '/settings/certificate',
        '/settings/correspondence',
        '/settings/break-glass',
        '/settings/encryption-keys',
        '/operator/break-glass',
      ]) {
        await expectDeniedStaffRoute(page, denied);
      }
    });
  });

  test('roles 9–11: records-officer, pure organisation-admin (SoD), and platform-operator journeys and boundaries', async ({
    browser,
  }) => {
    test.setTimeout(180_000);
    const records = await provisioner.provisionAccount({
      label: 'matrix-records',
      roleSlugs: ['records-officer'],
    });
    const orgAdmin = await provisioner.provisionAccount({
      label: 'matrix-org-admin',
      roleSlugs: ['organisation-admin'],
    });
    const operator = await provisioner.provisionAccount({
      label: 'matrix-operator',
      roleSlugs: [],
      isPlatformOperator: true,
    });

    // 9. Records Officer
    await withRolePage(browser, records, async (page) => {
      await expectAllowedRoute(page, '/dashboard', 'Dashboard');
      await expectAllowedRoute(page, '/applications', 'Applications');
      await expectAllowedRoute(page, `/applications/${ownCaseId}`, /APP-OWN-CASE/);
      await expectAllowedRoute(page, '/clients', 'Clients');
      await expectAllowedRoute(page, '/meetings', /Committee meetings/i);
      await expect(page.getByRole('button', { name: 'Add calendar file' })).toHaveCount(
        0,
      );
      await expectAllowedRoute(page, '/forms', 'Forms');
      await expectAllowedRoute(page, '/reports', 'Reports');
      await expectAllowedRoute(page, '/consents', 'Consents');
      await expectAllowedRoute(page, '/rights-requests', 'Rights requests');
      await expectAllowedRoute(page, '/settings/retention', 'Retention');
      await expectAllowedRoute(page, '/settings/correspondence', 'Letter templates');
      await expectAllowedRoute(page, '/notifications', 'Notifications');
      await expectAllowedRoute(page, '/settings/security', 'Account security');

      for (const denied of [
        '/imports',
        '/representatives',
        '/audit',
        '/settings/people',
        '/settings/teams',
        '/settings/organisation',
        '/settings/api-keys',
        '/settings/webhooks',
        '/settings/sso',
        '/settings/certificate',
        '/settings/break-glass',
        '/settings/encryption-keys',
        '/operator/break-glass',
      ]) {
        await expectDeniedStaffRoute(page, denied);
      }
    });

    // 10. Pure Organisation Administrator (Separation of Duties proof!)
    await withRolePage(browser, orgAdmin, async (page) => {
      await expectAllowedRoute(page, '/dashboard', 'Dashboard');
      await expectAllowedRoute(page, '/settings/people', /People|Members|Staff/);
      await expectAllowedRoute(page, '/settings/teams', /Teams/);
      await expectAllowedRoute(page, '/settings/organisation', 'Organisation settings');
      await expectAllowedRoute(page, '/settings/api-keys', 'API keys');
      await expectAllowedRoute(page, '/settings/webhooks', 'Webhooks');
      await expectAllowedRoute(page, '/settings/sso', 'Single sign-on');
      await expectAllowedRoute(page, '/settings/certificate', 'Certificate template');
      await expectAllowedRoute(page, '/settings/correspondence', 'Letter templates');
      await expectAllowedRoute(page, '/settings/encryption-keys', /Encryption keys/);
      await expectAllowedRoute(page, '/settings/break-glass', 'Break-glass');
      await expectAllowedRoute(page, '/audit', /audit/i);
      await expectAllowedRoute(page, '/audit/review', /audit/i);
      await expectAllowedRoute(page, '/clients', 'Clients');
      await expectAllowedRoute(page, '/meetings', /Committee meetings/i);
      await expect(page.getByRole('button', { name: 'Add calendar file' })).toHaveCount(
        0,
      );
      await expectAllowedRoute(page, '/reports', 'Reports');
      await expectAllowedRoute(page, '/notifications', 'Notifications');
      await expectAllowedRoute(page, '/settings/security', 'Account security');

      // Separation of Duties: pure organisation-admin holds NO application,
      // evidence, decision, certificate, or retention permissions.
      await page.goto('/applications');
      await expect(page.getByText('APP-OWN-CASE')).toHaveCount(0);
      await expect(page.getByText('APP-OTHER-CASE')).toHaveCount(0);
      await expect(page.getByRole('button', { name: 'Start application' })).toHaveCount(
        0,
      );
      await assertCleanPage(page);

      for (const denied of [
        `/applications/${ownCaseId}`,
        '/forms',
        '/imports',
        '/consents',
        '/representatives',
        '/rights-requests',
        '/settings/retention',
        '/operator/break-glass',
        '/operator/feature-flags',
      ]) {
        await expectDeniedStaffRoute(page, denied);
      }
    });

    // 11. Platform Operator (no tenant membership; break-glass & feature flags only)
    await withRolePage(browser, operator, async (page) => {
      await expectAllowedRoute(page, '/operator/break-glass', 'Emergency access');
      await expect(page.getByLabel('Organisation id')).toBeVisible();
      await expect(page.getByLabel('Support case')).toBeVisible();
      await expectAllowedRoute(page, '/operator/feature-flags', 'Feature flags');

      // Cannot enter tenant staff screens without an active membership.
      for (const blocked of ['/dashboard', '/applications', '/settings/people']) {
        await page.goto(blocked);
        await expect(page).toHaveURL(/\/select-organisation/);
      }
    });
  });
});
