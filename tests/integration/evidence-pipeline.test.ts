import { createHash, randomUUID } from 'node:crypto';
import { Readable } from 'node:stream';
import { eq } from 'drizzle-orm';
import { afterAll, beforeAll, beforeEach, describe, expect, it, vi } from 'vitest';
import type { TenantContext } from '@/lib/tenancy/context';

/**
 * A file's whole journey against real Postgres: upload, confirm, scan, accept,
 * download. Storage is an in-memory map and the virus scanner is scripted.
 * Skipped unless RUN_INTEGRATION=true.
 */
const integration =
  process.env.RUN_INTEGRATION === 'true' ? describe.sequential : describe.skip;

const scanner = vi.hoisted(() => ({
  scanStream: vi.fn(),
  queued: [] as string[],
}));
vi.mock('@/lib/scanning/clamav', () => ({ scanStream: scanner.scanStream }));
vi.mock('@/lib/queues/malware-scan', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  enqueueMalwareScan: async (job: { evidenceId: string }) => {
    scanner.queued.push(job.evidenceId);
  },
}));

const PDF = Buffer.from('%PDF-1.4\n1 0 obj\n<<>>\nendobj\ntrailer\n<<>>\n%%EOF\n');
const FILE = {
  fileName: 'supporting-record.pdf',
  contentType: 'application/pdf',
  sizeBytes: PDF.length,
};
const PERMISSIONS = [
  'application:create',
  'application:read-any',
  'evidence:upload-on-behalf',
  'evidence:download',
  'tenant:configure',
  'correspondence:send',
];

async function loadRuntime() {
  const client = await import('@/db/client');
  const schema = await import('@/db/schema');
  const tenancy = await import('@/lib/tenancy/context');
  const keys = await import('@/domains/organisation-keys');
  const applications = await import('@/domains/applications');
  const evidence = await import('@/domains/evidence/service');
  const forms = await import('@/domains/forms/service');
  const storage = await import('@/lib/storage/s3');
  return {
    ...client,
    schema,
    tenancy,
    keys,
    applications,
    evidence,
    forms,
    storage,
  };
}

interface StoredObject {
  body: Buffer;
  contentType: string;
}

/** Enough of S3 for this pipeline. Runs `onHead` and `onCopied` once each. */
function memoryStorage() {
  const objects = new Map<string, StoredObject>();
  const hooks: Record<'onHead' | 'onCopied', (() => Promise<void>) | null> = {
    onHead: null,
    onCopied: null,
  };
  const at = (bucket: unknown, key: unknown) => `${String(bucket)}/${String(key)}`;
  const etag = (object: StoredObject) =>
    `"${createHash('md5').update(object.body).digest('hex')}"`;
  const find = (location: string) => {
    const object = objects.get(location);
    if (!object) {
      throw Object.assign(new Error('missing'), { name: 'NoSuchKey' });
    }
    return object;
  };

  async function send(command: { constructor: { name: string }; input: object }) {
    const input = command.input as Record<string, unknown>;
    const location = at(input.Bucket, input.Key);
    switch (command.constructor.name) {
      case 'HeadObjectCommand': {
        const hook = hooks.onHead;
        hooks.onHead = null;
        // Answer from before the hook, as a slow request would.
        const object = find(location);
        await hook?.();
        return {
          ContentLength: object.body.length,
          ContentType: object.contentType,
          ETag: etag(object),
        };
      }
      case 'GetObjectCommand': {
        const object = find(location);
        expect(input.IfMatch).toBe(etag(object));
        return { Body: Readable.from([object.body]) };
      }
      case 'CopyObjectCommand': {
        const source = find(String(input.CopySource).slice(1));
        expect(input.CopySourceIfMatch).toBe(etag(source));
        objects.set(location, {
          body: source.body,
          contentType: String(input.ContentType),
        });
        const hook = hooks.onCopied;
        hooks.onCopied = null;
        await hook?.();
        return {};
      }
      case 'ListObjectVersionsCommand': {
        const key = String(input.Prefix);
        const found = objects.has(at(input.Bucket, key));
        return { Versions: found ? [{ Key: key, VersionId: 'v1' }] : [] };
      }
      case 'DeleteObjectsCommand': {
        const { Objects } = input.Delete as { Objects: { Key: string }[] };
        for (const { Key } of Objects) objects.delete(at(input.Bucket, Key));
        return {};
      }
      case 'DeleteObjectCommand':
        objects.delete(location);
        return {};
      default:
        throw new Error(`Unexpected storage call ${command.constructor.name}`);
    }
  }
  return { objects, hooks, at, send };
}

integration('evidence pipeline', () => {
  let runtime: Awaited<ReturnType<typeof loadRuntime>>;
  let context: TenantContext;
  let applicationId: string;
  let store: ReturnType<typeof memoryStorage>;
  const organisationId = randomUUID();
  const userId = randomUUID();
  const suffix = organisationId.slice(0, 8);

  const asStaff = <T>(fn: () => Promise<T>) =>
    runtime.tenancy.runWithTenantContext(context, fn);

  beforeAll(async () => {
    runtime = await loadRuntime();
    const { db, schema } = runtime;
    await db.insert(schema.users).values({
      id: userId,
      name: 'Evidence Officer',
      email: `evidence-pipeline-${suffix}@example.test`,
      emailVerified: true,
    });
    await db.insert(schema.organisations).values({
      id: organisationId,
      legalName: 'Evidence Pipeline Organisation',
      slug: `evidence-pipeline-${suffix}`,
      status: 'active',
    });
    await runtime.keys.ensureOrganisationKey(organisationId);
    const membershipId = randomUUID();
    await db
      .insert(schema.memberships)
      .values({ id: membershipId, organisationId, userId, status: 'active' });
    context = {
      organisationId,
      userId,
      membershipId,
      permissions: new Set(PERMISSIONS),
      roles: ['integration-tester'],
      sessionId: randomUUID(),
      correlationId: randomUUID(),
      requestId: randomUUID(),
    };
    const application = await asStaff(() =>
      runtime.applications.createApplication({ applicantName: 'Fixture Applicant' }),
    );
    applicationId = application.id;
  });

  beforeEach(() => {
    store = memoryStorage();
    vi.spyOn(runtime.storage.s3, 'send').mockImplementation(store.send as never);
    scanner.queued.length = 0;
    scanner.scanStream.mockReset();
    scanner.scanStream.mockImplementation(async (body: AsyncIterable<Uint8Array>) => {
      const chunks: Uint8Array[] = [];
      for await (const chunk of body) chunks.push(chunk);
      expect(Buffer.concat(chunks)).toEqual(PDF);
      return { clean: true };
    });
  });

  afterAll(async () => {
    vi.restoreAllMocks();
    if (runtime) {
      const { db, schema } = runtime;
      await db
        .delete(schema.organisations)
        .where(eq(schema.organisations.id, organisationId));
      await db.delete(schema.users).where(eq(schema.users.id, userId));
      await runtime.sqlClient.end({ timeout: 5 });
    }
  });

  async function stored(evidenceId: string) {
    const [row] = await runtime.db
      .select()
      .from(runtime.schema.evidence)
      .where(eq(runtime.schema.evidence.id, evidenceId));
    if (!row) throw new Error('evidence missing');
    return row;
  }

  /** What the browser does with the presigned URL. */
  async function putBytes(evidenceId: string): Promise<string> {
    const key = (await stored(evidenceId)).quarantineKey ?? '';
    store.objects.set(store.at(runtime.storage.QUARANTINE_BUCKET, key), {
      body: PDF,
      contentType: FILE.contentType,
    });
    return key;
  }

  const scan = (evidenceId: string) =>
    runtime.evidence.processEvidenceScan({
      organisationId,
      evidenceId,
      correlationId: randomUUID(),
    });

  async function staffUpload(): Promise<{ id: string; key: string }> {
    const { evidence } = await asStaff(() =>
      runtime.evidence.requestUpload(applicationId, {
        ...FILE,
        receiptChannel: 'post',
        receivedOn: '2026-12-01',
      }),
    );
    return { id: evidence.id, key: await putBytes(evidence.id) };
  }

  it('takes a staff upload from quarantine to a download link', async () => {
    const { id, key } = await staffUpload();
    await expect(asStaff(() => runtime.evidence.getDownloadUrl(id))).rejects.toThrow();

    await asStaff(() => runtime.evidence.completeUpload(id));
    expect(scanner.queued).toEqual([id]);
    await scan(id);

    expect(await stored(id)).toMatchObject({
      status: 'clean',
      evidenceKey: key,
      detectedContentType: 'application/pdf',
      sha256: createHash('sha256').update(PDF).digest('hex'),
    });
    expect([...store.objects.keys()]).toEqual([
      store.at(runtime.storage.EVIDENCE_BUCKET, key),
    ]);
    const { url } = await asStaff(() => runtime.evidence.getDownloadUrl(id));
    expect(new URL(url).pathname.endsWith(key)).toBe(true);
  });

  it('removes an infected file and never serves it', async () => {
    const { id } = await staffUpload();
    await asStaff(() => runtime.evidence.completeUpload(id));
    scanner.scanStream.mockImplementation(async (body: Readable) => {
      body.resume?.();
      return { clean: false, signature: 'Eicar-Test-Signature' };
    });
    await scan(id);

    expect(await stored(id)).toMatchObject({ status: 'infected', evidenceKey: null });
    expect(store.objects.size).toBe(0);
    await expect(asStaff(() => runtime.evidence.getDownloadUrl(id))).rejects.toThrow();
  });

  it('does not reopen a scanned file when two confirmations overlap', async () => {
    const { id } = await staffUpload();
    // The first call is still checking storage while the second one finishes and
    // the file is scanned.
    store.hooks.onHead = async () => {
      await asStaff(() => runtime.evidence.completeUpload(id));
      await scan(id);
    };
    const late = await asStaff(() => runtime.evidence.completeUpload(id));
    expect(late.status).toBe('clean');
    expect((await stored(id)).status).toBe('clean');
    expect(scanner.queued).toEqual([id]);
  });

  it.each([
    {
      disposal: 'anonymised',
      patch: { quarantineKey: null, evidenceKey: null, anonymisedAt: new Date() },
    },
    { disposal: 'destroyed', patch: { deletedAt: new Date() } },
  ])('does not bring back a file $disposal during its scan', async ({ patch }) => {
    const { schema, db } = runtime;
    const { id } = await staffUpload();
    await asStaff(() => runtime.evidence.completeUpload(id));
    // Retention disposes of the record after the scanned copy is stored and
    // before the result is written.
    store.hooks.onCopied = async () => {
      await db.update(schema.evidence).set(patch).where(eq(schema.evidence.id, id));
    };
    await scan(id);

    expect(await stored(id)).toMatchObject({
      status: 'quarantined',
      evidenceKey: null,
      sha256: null,
    });
    expect([...store.objects.keys()]).toEqual([]);
    const audits = await db
      .select({ action: schema.auditEvents.action })
      .from(schema.auditEvents)
      .where(eq(schema.auditEvents.resourceId, id));
    expect(audits.map((row) => row.action)).not.toContain('evidence.scan_clean');
  });

  it('keeps the file when the same scan finishes twice', async () => {
    const { id, key } = await staffUpload();
    await asStaff(() => runtime.evidence.completeUpload(id));
    const { schema, db } = runtime;
    store.hooks.onCopied = async () => {
      await db
        .update(schema.evidence)
        .set({ status: 'clean', evidenceKey: key })
        .where(eq(schema.evidence.id, id));
    };
    await scan(id);
    expect(await stored(id)).toMatchObject({ status: 'clean', evidenceKey: key });
    expect([...store.objects.keys()]).toEqual([
      store.at(runtime.storage.EVIDENCE_BUCKET, key),
    ]);
  });

  it('takes a public form file to the case staff open from the response', async () => {
    const { forms, evidence } = runtime;
    const form = await asStaff(() => forms.createForm({ title: 'Supporting records' }));
    await asStaff(() =>
      forms.updateForm(form.id, {
        fields: [
          {
            id: randomUUID(),
            key: 'record',
            type: 'file',
            label: 'Supporting record',
            required: true,
          },
        ],
      }),
    );
    await asStaff(() => forms.publishForm(form.id));
    const { token, invitation } = await asStaff(() =>
      forms.createInvitation(form.id, { recipientName: 'Fixture Person' }),
    );

    const { evidenceId } = await forms.requestPublicFileUpload(token, {
      ...FILE,
      fieldKey: 'record',
    });
    const key = await putBytes(evidenceId);
    // No case yet, so the file is filed under the invitation.
    expect(key).toBe(`${organisationId}/forms/${invitation.id}/evidence/${evidenceId}`);
    await forms.completePublicFileUpload(token, evidenceId);
    expect(scanner.queued).toEqual([evidenceId]);
    await scan(evidenceId);
    expect(await stored(evidenceId)).toMatchObject({
      status: 'clean',
      applicationId: null,
    });

    await forms.submitPublicResponse(token, { record: evidenceId });
    const [response] = await asStaff(() => forms.listResponses(form.id));
    if (!response) throw new Error('response missing');
    const opened = await asStaff(() =>
      forms.createCaseFromResponse(form.id, response.id),
    );

    const files = await asStaff(() => evidence.listForApplication(opened.applicationId));
    expect(files.map((file) => file.id)).toEqual([evidenceId]);
    const { url } = await asStaff(() => evidence.getDownloadUrl(evidenceId));
    expect(new URL(url).pathname.endsWith(key)).toBe(true);
  });
});
