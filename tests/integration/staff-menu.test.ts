import { randomUUID } from 'node:crypto';
import { afterAll, beforeAll, describe, expect, it } from 'vitest';
import {
  PRIMARY_LINKS,
  SETTINGS_LINKS,
  visibleLinks,
} from '@/lib/navigation/staff-tools';
import {
  APPLICANT_PORTAL_ROLE_SLUGS,
  permissionsForRole,
  SYSTEM_ROLES,
  type SystemRoleSlug,
} from '@/lib/permissions/roles';
import { requirePermission, subjectFromContext } from '@/lib/permissions/check';
import { requireTenantContext, type TenantContext } from '@/lib/tenancy/context';

/**
 * The menu against what each page loads, for every built-in staff role. Skipped
 * unless RUN_INTEGRATION=true.
 */
const integration = process.env.RUN_INTEGRATION === 'true' ? describe : describe.skip;

const staffRoles = (Object.keys(SYSTEM_ROLES) as SystemRoleSlug[]).filter(
  (slug) => !(APPLICANT_PORTAL_ROLE_SLUGS as readonly string[]).includes(slug),
);

integration('the staff menu', () => {
  const organisationId = randomUUID();
  let close: (() => Promise<void>) | undefined;
  let run: <T>(slug: SystemRoleSlug, work: () => Promise<T>) => Promise<T>;
  /** What each page reads, which is what refuses someone without access. */
  let pages: Record<string, () => Promise<unknown>>;

  beforeAll(async () => {
    const client = await import('@/db/client');
    close = () => client.sqlClient.end({ timeout: 5 });
    const schema = await import('@/db/schema');
    const { runWithTenantContext } = await import('@/lib/tenancy/context');
    const keys = await import('@/domains/organisation-keys');
    await client.db.insert(schema.organisations).values({
      id: organisationId,
      legalName: 'Staff Menu Organisation',
      slug: `menu-${organisationId.slice(0, 8)}`,
      status: 'active',
    });
    await keys.ensureOrganisationKey(organisationId);
    run = (slug, work) =>
      runWithTenantContext(
        {
          organisationId,
          userId: randomUUID(),
          membershipId: randomUUID(),
          permissions: new Set(permissionsForRole(slug)),
          roles: [slug],
          sessionId: randomUUID(),
          correlationId: randomUUID(),
          requestId: randomUUID(),
        } as unknown as TenantContext,
        work,
      );
    const [dashboard, teams, tasks, meetings, calendar, forms] = await Promise.all([
      import('@/domains/dashboard'),
      import('@/domains/teams'),
      import('@/domains/tasks'),
      import('@/domains/meetings'),
      import('@/domains/calendar'),
      import('@/domains/forms'),
    ]);
    const [memberships, settings, letters, certificates] = await Promise.all([
      import('@/domains/memberships'),
      import('@/domains/organisation-settings'),
      import('@/domains/correspondence'),
      import('@/domains/certificates/templates'),
    ]);
    pages = {
      '/dashboard': () => dashboard.getOrganisationStats(),
      '/clients': () => teams.listClients(),
      '/board': () => tasks.listBoardTasks(),
      // Shown to anyone who can read either half of it.
      '/meetings': () =>
        meetings.listMeetings().catch(() => calendar.listCalendarEvents()),
      '/forms': () => forms.listForms(),
      '/settings/teams': () => teams.listTeams().then(() => teams.listActiveStaff()),
      '/settings/people': () => memberships.listManagedMembers(),
      '/settings/organisation': () => settings.getOrganisationSettings(),
      '/settings/encryption-keys': () => keys.getKeyCustodyOverview(),
      // People who only send letters can read templates, but the page is for editing
      // them and asks for that itself.
      '/settings/correspondence': async () => {
        requirePermission(
          subjectFromContext(requireTenantContext()),
          'correspondence:manage-templates',
        );
        await letters.listTemplates();
      },
      '/settings/certificate': () => certificates.getCertificateTemplate(),
    };
  });
  afterAll(async () => close?.());

  it.each(staffRoles)(
    'offers a %s only pages that open, and all of them',
    async (slug) => {
      const links = [...PRIMARY_LINKS, ...SETTINGS_LINKS];
      const offered = visibleLinks(links, new Set(permissionsForRole(slug)))
        .map(({ href }) => href)
        .filter((href) => href in pages);
      const opens: string[] = [];
      for (const { href } of links) {
        const load = pages[href];
        if (!load) continue;
        const error = await run(slug, load).then(
          () => null,
          (reason: unknown) => reason,
        );
        if (!error) opens.push(href);
        else expect(error, href).toMatchObject({ name: 'AuthorizationError' });
      }
      expect(offered).toEqual(opens);
    },
  );
});
