import { randomUUID } from 'node:crypto';
import { afterAll, beforeAll, describe, expect, it } from 'vitest';
import type { TenantContext } from '@/lib/tenancy/context';

/** Where notices lead. Skipped unless RUN_INTEGRATION=true. */
const integration = process.env.RUN_INTEGRATION === 'true' ? describe : describe.skip;

integration('links on notices', () => {
  const userId = randomUUID();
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
      notifications: await import('@/domains/notifications'),
    };
  }
  let runtime: Awaited<ReturnType<typeof load>>;
  const run = <T>(organisationId: string, work: () => Promise<T>) =>
    runtime.tenancy.runWithTenantContext(
      {
        organisationId,
        userId,
        membershipId: randomUUID(),
        permissions: new Set(['application:create']),
        roles: ['integration-tester'],
        sessionId: randomUUID(),
        correlationId: randomUUID(),
        requestId: randomUUID(),
      } as unknown as TenantContext,
      work,
    );

  /** An organisation with a case that has a decision open on it. */
  async function organisation() {
    const { applications, db, keys, schema } = runtime;
    const id = randomUUID();
    await db.insert(schema.organisations).values({
      id,
      legalName: 'Notice Links Organisation',
      slug: `notices-${id.slice(0, 8)}`,
      status: 'active',
    });
    await keys.ensureOrganisationKey(id);
    const { id: applicationId } = await run(id, () =>
      applications.createApplication({ applicantName: 'Someone' }),
    );
    const decisionId = randomUUID();
    await db.insert(schema.decisions).values({
      id: decisionId,
      organisationId: id,
      applicationId,
      proposedByUserId: userId,
      proposedOutcome: 'confirmed',
      rationale: 'Recorded by people.',
      status: 'proposed',
    } as typeof schema.decisions.$inferInsert);
    return { id, applicationId, decisionId };
  }

  beforeAll(async () => {
    runtime = await load();
    await runtime.db.insert(runtime.schema.users).values({
      id: userId,
      name: 'Member',
      email: `notices-${userId.slice(0, 8)}@example.test`,
      emailVerified: true,
    });
  });
  afterAll(async () => close?.());

  it('finds the case behind a decision, in this organisation only', async () => {
    const [mine, theirs] = [await organisation(), await organisation()];
    const { notifications, schema, db } = runtime;
    const about = (title: string, resourceType: string, resourceId: string) => ({
      organisationId: mine.id,
      userId,
      type: 'test',
      title,
      resourceType,
      resourceId,
    });
    await db
      .insert(schema.notifications)
      .values([
        about('Case', 'application', mine.applicationId),
        about('Vote', 'decision', mine.decisionId),
        about('Vote elsewhere', 'decision', theirs.decisionId),
        about('Evidence gone', 'evidence', randomUUID()),
      ]);
    const listed = await run(mine.id, () => notifications.listNotifications());
    expect(Object.fromEntries(listed.map(({ title, href }) => [title, href]))).toEqual({
      Case: `/applications/${mine.applicationId}`,
      Vote: `/applications/${mine.applicationId}#committee-heading`,
      'Vote elsewhere': null,
      'Evidence gone': null,
    });
  });
});
