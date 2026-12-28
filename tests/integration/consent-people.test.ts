import { randomUUID } from 'node:crypto';
import { afterAll, beforeAll, describe, expect, it } from 'vitest';
import type { TenantContext } from '@/lib/tenancy/context';

/** Who staff can choose by name. Skipped unless RUN_INTEGRATION=true. */
const integration = process.env.RUN_INTEGRATION === 'true' ? describe : describe.skip;

integration('choosing people by name', () => {
  const organisationId = randomUUID();
  const people: Record<string, string> = {};
  let close: (() => Promise<void>) | undefined;

  async function load() {
    const client = await import('@/db/client');
    close = () => client.sqlClient.end({ timeout: 5 });
    return {
      db: client.db,
      schema: await import('@/db/schema'),
      tenancy: await import('@/lib/tenancy/context'),
      keys: await import('@/domains/organisation-keys'),
      applications: await import('@/domains/applications'),
      consent: await import('@/domains/consent'),
      representatives: await import('@/domains/representatives'),
    };
  }
  let runtime: Awaited<ReturnType<typeof load>>;
  const run = <T>(work: () => Promise<T>, permissions: string[], role = 'tester') =>
    runtime.tenancy.runWithTenantContext(
      {
        organisationId,
        userId: people.Officer,
        membershipId: randomUUID(),
        permissions: new Set(permissions),
        roles: [role],
        sessionId: randomUUID(),
        correlationId: randomUUID(),
        requestId: randomUUID(),
      } as unknown as TenantContext,
      work,
    );
  async function member(key: string, slug: string, name = key) {
    const { db, schema } = runtime;
    const [id, membershipId, roleId] = [randomUUID(), randomUUID(), randomUUID()];
    people[key] = id;
    await db
      .insert(schema.users)
      .values({ id, name, email: `${key}-${id}@example.test`, emailVerified: true });
    await db
      .insert(schema.memberships)
      .values({ id: membershipId, organisationId, userId: id, status: 'active' });
    await db
      .insert(schema.roles)
      .values({ id: roleId, organisationId, slug: `${slug}`, name: key })
      .onConflictDoNothing();
    const [role] = await db.query.roles.findMany({
      where: (roles, { and, eq }) =>
        and(eq(roles.organisationId, organisationId), eq(roles.slug, slug)),
    });
    await db.insert(schema.membershipRoles).values({ membershipId, roleId: role!.id });
  }

  beforeAll(async () => {
    runtime = await load();
    const { db, schema } = runtime;
    await db.insert(schema.organisations).values({
      id: organisationId,
      legalName: 'Choose People Organisation',
      slug: `people-${organisationId.slice(0, 8)}`,
      status: 'active',
    });
    await runtime.keys.ensureOrganisationKey(organisationId);
    await member('Officer', 'case-officer');
    await member('Assigned', 'applicant');
    await member('Same1', 'applicant', 'Same');
    await member('Same2', 'applicant', 'Same');
    await member('Rep', 'applicant-representative');
    const { id } = await run(
      () =>
        runtime.applications.createApplication({
          applicantName: 'Assigned',
          applicantUserId: people.Assigned,
        }),
      ['application:create', 'application:read-any'],
    );
    const { eq } = await import('drizzle-orm');
    await db
      .update(schema.applications)
      .set({ currentAssigneeUserId: people.Officer })
      .where(eq(schema.applications.id, id));
  });
  afterAll(async () => close?.());

  it('lists only the people that member of staff may see, and never staff', async () => {
    const names = async (permissions: string[]) =>
      (await run(() => runtime.consent.listConsentPeople(), permissions)).accounts.map(
        ({ name, email }) => [name, email !== null],
      );
    // An address is shown only to tell two people with one name apart.
    const everyone = [
      ['Assigned', false],
      ['Rep', false],
      ['Same', true],
      ['Same', true],
    ];
    expect(await names(['application:read-any'])).toEqual(everyone);
    expect(await names(['application:assign'])).toEqual(everyone);
    expect(await names(['application:read-assigned'])).toEqual([['Assigned', false]]);
    expect(
      await names(['application:read-assigned', 'application:update-intake']),
    ).toEqual([
      ['Assigned', false],
      ['Rep', false],
    ]);
    await expect(
      run(() => runtime.consent.listConsentPeople(), ['application:create'], 'applicant'),
    ).rejects.toMatchObject({ code: 'POLICY_DENIED' });
  });

  it('names both people on an authorisation', async () => {
    const staff = ['application:update-intake', 'application:assign'];
    const consent = await run(
      () =>
        runtime.consent.recordConsent({
          subjectUserId: people.Assigned!,
          purpose: 'representative-access',
        }),
      staff,
    );
    await run(
      () =>
        runtime.representatives.requestRepresentativeAccess({
          subjectUserId: people.Assigned!,
          representativeUserId: people.Rep!,
          purpose: 'Parent',
          consentRecordId: consent.id,
        }),
      staff,
    );
    const [row] = await run(
      () => runtime.representatives.listRepresentativeAuthorisations(),
      staff,
    );
    expect(row).toMatchObject({
      subjectName: 'Assigned',
      representativeName: 'Rep',
      status: 'pending',
    });
  });
});
