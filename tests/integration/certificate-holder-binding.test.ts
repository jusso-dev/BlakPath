import { generateKeyPairSync, randomUUID } from 'node:crypto';
import { eq } from 'drizzle-orm';
import { afterAll, beforeAll, describe, expect, it, vi } from 'vitest';
import type * as ObjectStorage from '@/lib/storage/s3';
import type { TenantContext } from '@/lib/tenancy/context';

/**
 * The name and intake of an application are tenant ciphertext. A certificate
 * must be bound to the opened values, or the public holder check can never
 * match them. Skipped unless RUN_INTEGRATION=true with a migrated Postgres.
 */
const integration =
  process.env.RUN_INTEGRATION === 'true' ? describe.sequential : describe.skip;

// Rendering uploads the PDF; the binding does not depend on object storage.
vi.mock('@/lib/storage/s3', async (importOriginal) => ({
  ...(await importOriginal<typeof ObjectStorage>()),
  putObjectBytes: vi.fn(async () => undefined),
}));

const HOLDER = { name: 'Fixture Holder', dateOfBirth: '1980-02-29' };
const HOLDER_INTAKE = { dateOfBirth: HOLDER.dateOfBirth };

async function loadRuntime() {
  const [client, schema, tenancy, applications, certificates, keys, env] =
    await Promise.all([
      import('@/db/client'),
      import('@/db/schema'),
      import('@/lib/tenancy/context'),
      import('@/domains/applications'),
      import('@/domains/certificates'),
      import('@/domains/organisation-keys'),
      import('@/lib/env'),
    ]);
  return { ...client, schema, tenancy, applications, certificates, keys, env };
}

type Runtime = Awaited<ReturnType<typeof loadRuntime>>;

integration('certificate holder binding', () => {
  let runtime: Runtime;
  let context: TenantContext;
  const organisationId = randomUUID();
  const userId = randomUUID();
  const suffix = randomUUID().slice(0, 8);

  beforeAll(async () => {
    const { privateKey } = generateKeyPairSync('rsa', { modulusLength: 2048 });
    vi.stubEnv(
      'COA_SIGNING_LOCAL_KEY_PEM',
      privateKey.export({ type: 'pkcs8', format: 'pem' }).toString(),
    );
    runtime = await loadRuntime();
    runtime.env.__resetEnvCache();
    const { db, schema } = runtime;
    await db.insert(schema.users).values({
      id: userId,
      name: 'Holder Binding Officer',
      email: `holder-binding-${suffix}@example.test`,
      emailVerified: true,
    });
    await db.insert(schema.organisations).values({
      id: organisationId,
      legalName: 'Holder Binding Organisation',
      slug: `holder-binding-${suffix}`,
      status: 'active',
    });
    await runtime.keys.ensureOrganisationKey(organisationId);
    const membershipId = randomUUID();
    await db
      .insert(schema.memberships)
      .values({ id: membershipId, organisationId, userId, status: 'active' });
    await db.insert(schema.certificateTemplates).values({
      organisationId,
      templateVersion: 1,
      wording: 'Fixture certificate wording.',
      signatoryName: 'Fixture Chair',
      signatoryRole: 'Chair',
      contentHash: 'd'.repeat(64),
    });
    context = {
      organisationId,
      userId,
      membershipId,
      permissions: new Set([
        'application:create',
        'application:read-any',
        'certificate:generate',
        'certificate:sign',
        'certificate:revoke',
      ]),
      roles: ['integration-tester'],
      sessionId: randomUUID(),
      correlationId: randomUUID(),
      requestId: randomUUID(),
    };
  });

  afterAll(async () => {
    vi.unstubAllEnvs();
    await runtime?.sqlClient.end({ timeout: 5 });
  });

  /** A decided case whose name and intake were sealed by the real write path. */
  async function decidedCase(intake: Record<string, string> = HOLDER_INTAKE) {
    const { db, schema, tenancy, applications } = runtime;
    const application = await tenancy.runWithTenantContext(context, () =>
      applications.createApplication({
        applicantName: HOLDER.name,
        intake,
      }),
    );
    await db
      .update(schema.applications)
      .set({ status: 'decided' })
      .where(eq(schema.applications.id, application.id));
    const [stored] = await db
      .select({
        name: schema.applications.applicantName,
        intake: schema.applications.intake,
      })
      .from(schema.applications)
      .where(eq(schema.applications.id, application.id));
    // Without this the test could pass on plaintext rows.
    expect(stored?.name).not.toContain(HOLDER.name);
    expect(JSON.stringify(stored?.intake)).not.toContain(HOLDER.dateOfBirth);

    const decisionId = randomUUID();
    await db.insert(schema.decisions).values({
      id: decisionId,
      organisationId,
      applicationId: application.id,
      proposedOutcome: 'confirmed',
      finalOutcome: 'confirmed',
      status: 'finalised',
      finalisedAt: new Date(),
    });
    return { applicationId: application.id, decisionId };
  }

  function check(code: string, body: { name: string; dateOfBirth?: string }) {
    // A fresh address per call, so the public rate limit stays out of the way.
    return runtime.certificates.checkCertificateHolder({
      code,
      body,
      ipAddress: `test-${randomUUID()}`,
    });
  }

  async function expectHolderCheck(code: string) {
    expect(await check(code, { name: HOLDER.name })).toBe('match');
    expect(await check(code, HOLDER)).toBe('match');
    expect(await check(code, { name: HOLDER.name, dateOfBirth: '1981-01-01' })).toBe(
      'no_match',
    );
    expect(await check(code, { name: 'Someone Else' })).toBe('no_match');
  }

  it('binds the opened name and date of birth to a new and a reissued certificate', async () => {
    const { tenancy, certificates } = runtime;
    const { decisionId } = await decidedCase();
    const draft = await tenancy.runWithTenantContext(context, () =>
      certificates.generateCertificate({ decisionId }),
    );
    expect(draft.holderDobHash).toMatch(/^[0-9a-f]{64}$/);
    await tenancy.runWithTenantContext(context, () =>
      certificates.signCertificate(draft.id),
    );
    await expectHolderCheck(draft.verificationCode);

    const reissued = await tenancy.runWithTenantContext(context, () =>
      certificates.reissueCertificate(draft.id),
    );
    expect(reissued.holderDobHash).toMatch(/^[0-9a-f]{64}$/);
    expect(reissued.supersedesCertificateId).toBe(draft.id);
    const [superseded] = await runtime.db
      .select({
        status: runtime.schema.certificates.status,
        by: runtime.schema.certificates.supersededByCertificateId,
      })
      .from(runtime.schema.certificates)
      .where(eq(runtime.schema.certificates.id, draft.id));
    expect(superseded).toEqual({ status: 'revoked', by: reissued.id });
    await tenancy.runWithTenantContext(context, () =>
      certificates.signCertificate(reissued.id),
    );
    await expectHolderCheck(reissued.verificationCode);
  });

  it('binds the opened details when signing a draft that has no stored binding', async () => {
    const { db, schema, tenancy, certificates } = runtime;
    const { applicationId, decisionId } = await decidedCase();
    const id = randomUUID();
    const verificationCode = randomUUID().replace(/-/g, '');
    await db.insert(schema.certificates).values({
      id,
      organisationId,
      applicationId,
      decisionId,
      reference: `CERT-LEGACY-${id.slice(0, 8)}`,
      verificationCode,
      status: 'draft',
      sha256: 'a'.repeat(64),
    });
    await tenancy.runWithTenantContext(context, () => certificates.signCertificate(id));
    await expectHolderCheck(verificationCode);
  });

  it('says the date was not checked when none is sealed', async () => {
    const { tenancy, certificates } = runtime;
    const { decisionId } = await decidedCase({ contactPreference: 'phone' });
    const draft = await tenancy.runWithTenantContext(context, () =>
      certificates.generateCertificate({ decisionId }),
    );
    expect(draft.holderDobHash).toBeNull();
    await tenancy.runWithTenantContext(context, () =>
      certificates.signCertificate(draft.id),
    );
    const code = draft.verificationCode;
    expect(await check(code, { name: HOLDER.name })).toBe('match');
    expect(await check(code, HOLDER)).toBe('match_name_only');
    expect(await check(code, { ...HOLDER, name: 'Someone Else' })).toBe('no_match');
  });
});
