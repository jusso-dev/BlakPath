import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { TenantKeyUnavailableError } from '@/lib/encryption/errors';

const sessionMock = vi.hoisted(() => ({
  requireSession: vi.fn(),
  requireRecentAuth: vi.fn(),
}));
const headersMock = vi.hoisted(() => vi.fn(async () => new Headers()));
const withTenantMock = vi.hoisted(() => vi.fn());
const requireStaffMfaMock = vi.hoisted(() => vi.fn());

vi.mock('next/headers', () => ({ headers: headersMock }));
vi.mock('@/lib/auth/session', async () => {
  const actual = (await vi.importActual('@/lib/auth/session')) as Record<string, unknown>;
  return {
    ...actual,
    requireSession: sessionMock.requireSession,
    requireRecentAuth: sessionMock.requireRecentAuth,
  };
});
vi.mock('@/lib/tenancy/with-tenant', () => ({
  withTenant: withTenantMock,
}));
vi.mock('@/lib/auth/staff-policy', async () => {
  const actual = (await vi.importActual('@/lib/auth/staff-policy')) as Record<
    string,
    unknown
  >;
  return {
    ...actual,
    requireStaffMfa: requireStaffMfaMock,
  };
});
vi.mock('@/domains/evidence', () => ({
  getDownloadUrl: vi.fn(async () => ({
    url: 'https://storage.example/evidence/ev-1?sig=1',
  })),
}));
vi.mock('@/domains/certificates', () => ({
  getDownloadUrl: vi.fn(async () => ({
    url: 'https://storage.example/certificates/c-1?sig=1',
  })),
  getPreviewUrl: vi.fn(async () => ({
    url: 'https://storage.example/certificates/c-1-preview?sig=1',
  })),
}));
vi.mock('@/domains/correspondence', () => ({
  getPublicCertificateDownloadUrl: vi.fn(async (token: string) =>
    token === 'valid-token'
      ? 'https://storage.example/certificates/public-1?sig=1'
      : null,
  ),
}));
vi.mock('@/domains/reporting', () => ({
  getExportDownloadUrl: vi.fn(async () => ({
    url: 'https://storage.example/exports/exp-1?sig=1',
  })),
}));
vi.mock('@/domains/meetings', () => ({
  getMeetingPack: vi.fn(async () => ({ meetingId: 'm-1', items: [] })),
}));

import { __resetEnvCache } from '@/lib/env';
import { createMemoryCounterStore, setCounterStore } from '@/lib/http/counter-store';
import { withRequestTenant } from '@/lib/http/tenant-route';
import { config as proxyConfig } from '@/proxy';
import { GET as evidenceDownload } from '@/app/api/evidence/[id]/download/route';
import { GET as certificateDownload } from '@/app/api/certificates/[id]/download/route';
import { GET as certificatePreview } from '@/app/api/certificates/[id]/preview/route';
import { GET as publicCertificateDownload } from '@/app/api/public/correspondence/[token]/certificate/route';
import { GET as reportExportDownload } from '@/app/api/reports/exports/[id]/download/route';
import { GET as meetingPack } from '@/app/api/meetings/[id]/pack/route';

beforeEach(() => {
  setCounterStore(createMemoryCounterStore());
  sessionMock.requireSession.mockReset();
  sessionMock.requireRecentAuth.mockReset();
  headersMock.mockReset();
  headersMock.mockResolvedValue(new Headers());
  withTenantMock.mockReset();
  requireStaffMfaMock.mockReset();

  sessionMock.requireSession.mockResolvedValue({
    user: { id: 'applicant-1', email: 'applicant@example.com' },
    session: { id: 'sess-1', activeOrganisationId: 'org-1' },
  });
  sessionMock.requireRecentAuth.mockResolvedValue({
    user: { id: 'staff-1' },
    session: { id: 'sess-1', activeOrganisationId: 'org-1' },
  });
  withTenantMock.mockImplementation(
    async (
      _input: unknown,
      fn: (ctx: { organisationId: string; userId: string }) => unknown,
    ) => fn({ organisationId: 'org-1', userId: 'applicant-1' }),
  );
});

afterEach(() => {
  vi.unstubAllEnvs();
  __resetEnvCache();
  setCounterStore(undefined);
});

describe('withRequestTenant production MFA delegation', () => {
  it('delegates second-factor enforcement to withTenant in production so applicant routes are not blocked', async () => {
    vi.stubEnv('NODE_ENV', 'production');
    vi.stubEnv('APP_REGION', 'ap-southeast-2');
    vi.stubEnv('S3_REGION', 'ap-southeast-2');
    vi.stubEnv('APP_URL', 'https://app.blakpath.test');
    vi.stubEnv('BETTER_AUTH_URL', 'https://app.blakpath.test');
    vi.stubEnv(
      'DATABASE_URL',
      'postgres://blakpath_app:pw@db.internal:5432/blakpath?sslmode=verify-full',
    );
    vi.stubEnv('REDIS_URL', 'rediss://cache.internal:6379');
    vi.stubEnv('S3_ENDPOINT', undefined);
    vi.stubEnv('S3_ACCESS_KEY_ID', undefined);
    vi.stubEnv('S3_SECRET_ACCESS_KEY', undefined);
    vi.stubEnv(
      'S3_KMS_KEY_ID',
      'arn:aws:kms:ap-southeast-2:111111111111:key/aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee',
    );
    vi.stubEnv('S3_BUCKET_AUDIT_ANCHORS', 'blakpath-anchors');
    vi.stubEnv('AUDIT_ANCHOR_OBJECT_LOCK', 'true');
    vi.stubEnv(
      'AUDIT_ANCHOR_SIGNING_KEY_ID',
      'arn:aws:kms:ap-southeast-2:111111111111:key/bbbbbbbb-bbbb-4ccc-8ddd-eeeeeeeeeeee',
    );
    vi.stubEnv('COA_SIGNING_KEY_ID', 'alias/blakpath-coa-signing');
    vi.stubEnv('COA_SIGNING_LOCAL_KEY_PEM', undefined);
    vi.stubEnv('CLAMAV_HOST', 'clamav.blakpath.svc.cluster.local');
    vi.stubEnv('EMAIL_TRANSPORT', 'ses');
    vi.stubEnv('SMTP_USER', undefined);
    vi.stubEnv('SMTP_PASSWORD', undefined);
    vi.stubEnv('PAPERBOY_URL', undefined);
    vi.stubEnv('PAPERBOY_API_KEY', undefined);
    vi.stubEnv('SES_CONFIGURATION_SET', 'blakpath-prod');
    vi.stubEnv('SMTP_FROM', 'BlakPath <noreply@blakpath.au>');
    vi.stubEnv(
      'ORIGIN_VERIFY_SECRET',
      'prod-origin-verify-value-that-is-over-32-chars-long',
    );
    vi.stubEnv('BETTER_AUTH_SECRET', 'prod-auth-secret-value-that-is-over-32-chars-long');
    vi.stubEnv('ENCRYPTION_LOCAL_KEY', undefined);
    vi.stubEnv('KMS_ENDPOINT', undefined);
    vi.stubEnv(
      'PLATFORM_KMS_KEY_ARN',
      'arn:aws:kms:ap-southeast-2:111111111111:key/cccccccc-bbbb-4ccc-8ddd-eeeeeeeeeeee',
    );
    vi.stubEnv('OPERATOR_ONCALL_EMAIL', 'oncall@blakpath.au');
    vi.stubEnv('EMAIL_WEBHOOK_SECRET', 'prod-webhook-value-over-16-chars');
    vi.stubEnv(
      'EMAIL_SNS_TOPIC_ARN',
      'arn:aws:sns:ap-southeast-2:111111111111:email-events',
    );
    __resetEnvCache();

    const result = await withRequestTenant(async (ctx) => ({
      ok: true,
      org: ctx.organisationId,
    }));

    expect(result).toEqual({ ok: true, org: 'org-1' });
    // withTenant is the sole MFA enforcement point (exempting applicants and auditing staff denials).
    expect(requireStaffMfaMock).not.toHaveBeenCalled();
    expect(withTenantMock).toHaveBeenCalledWith(
      expect.objectContaining({
        userId: 'applicant-1',
        sessionId: 'sess-1',
        organisationId: 'org-1',
      }),
      expect.any(Function),
    );
  });
});

describe('TenantKeyUnavailableError RSC digest', () => {
  it('carries a stable digest so Next.js production error boundaries recognise it', () => {
    const err = new TenantKeyUnavailableError('org-1', 503);
    expect(err.code).toBe('TENANT_KEY_UNAVAILABLE');
    expect(err.digest).toBe('TENANT_KEY_UNAVAILABLE');
  });
});

describe('sensitive download and pack routes set Cache-Control: no-store', () => {
  it('marks evidence download JSON and redirect responses no-store', async () => {
    const redirectRes = await evidenceDownload(
      new Request('https://app.test/api/evidence/ev-1/download'),
      { params: Promise.resolve({ id: 'ev-1' }) },
    );
    expect(redirectRes.status).toBe(302);
    expect(redirectRes.headers.get('cache-control')).toBe('no-store');
    expect(redirectRes.headers.get('location')).toBe(
      'https://storage.example/evidence/ev-1?sig=1',
    );

    const jsonRes = await evidenceDownload(
      new Request('https://app.test/api/evidence/ev-1/download', {
        headers: { accept: 'application/json' },
      }),
      { params: Promise.resolve({ id: 'ev-1' }) },
    );
    expect(jsonRes.status).toBe(200);
    expect(jsonRes.headers.get('cache-control')).toBe('no-store');
    await expect(jsonRes.json()).resolves.toEqual({
      url: 'https://storage.example/evidence/ev-1?sig=1',
    });
  });

  it('marks certificate download and preview redirects no-store', async () => {
    const dl = await certificateDownload(
      new Request('https://app.test/api/certificates/c-1/download'),
      { params: Promise.resolve({ id: 'c-1' }) },
    );
    expect(dl.status).toBe(307);
    expect(dl.headers.get('cache-control')).toBe('no-store');

    const preview = await certificatePreview(
      new Request('https://app.test/api/certificates/c-1/preview'),
      { params: Promise.resolve({ id: 'c-1' }) },
    );
    expect(preview.status).toBe(307);
    expect(preview.headers.get('cache-control')).toBe('no-store');
  });

  it('marks public correspondence certificate download responses no-store', async () => {
    const ok = await publicCertificateDownload(
      new Request('https://app.test/api/public/correspondence/valid-token/certificate'),
      { params: Promise.resolve({ token: 'valid-token' }) },
    );
    expect(ok.status).toBe(307);
    expect(ok.headers.get('cache-control')).toBe('no-store');

    const missing = await publicCertificateDownload(
      new Request('https://app.test/api/public/correspondence/missing-token/certificate'),
      { params: Promise.resolve({ token: 'missing-token' }) },
    );
    expect(missing.status).toBe(404);
    expect(missing.headers.get('cache-control')).toBe('no-store');
  });

  it('marks report export download and confidential meeting pack responses no-store', async () => {
    const exportRedirect = await reportExportDownload(
      new Request('https://app.test/api/reports/exports/exp-1/download'),
      { params: Promise.resolve({ id: 'exp-1' }) },
    );
    expect(exportRedirect.status).toBe(307);
    expect(exportRedirect.headers.get('cache-control')).toBe('no-store');

    const exportJson = await reportExportDownload(
      new Request('https://app.test/api/reports/exports/exp-1/download', {
        headers: { accept: 'application/json' },
      }),
      { params: Promise.resolve({ id: 'exp-1' }) },
    );
    expect(exportJson.status).toBe(200);
    expect(exportJson.headers.get('cache-control')).toBe('no-store');

    const pack = await meetingPack(
      new Request('https://app.test/api/meetings/m-1/pack'),
      { params: Promise.resolve({ id: 'm-1' }) },
    );
    expect(pack.status).toBe(200);
    expect(pack.headers.get('cache-control')).toBe('no-store');
  });
});

describe('proxy matcher', () => {
  const matcher = new RegExp(`^${proxyConfig.matcher[0]}$`);

  it('runs proxy on image-suffixed dynamic paths and probe-prefixed paths', () => {
    for (const path of [
      '/verify/code.png',
      '/form/token.svg',
      '/c/letter.ico',
      '/api/applications/123.png',
      '/api/health/extra',
      '/api/ready-check',
      '/dashboard',
    ]) {
      expect(matcher.test(path), `expected proxy to run on ${path}`).toBe(true);
    }
  });

  it('excludes Next static assets, favicon, and exact probe endpoints', () => {
    for (const path of [
      '/_next/static/chunks/app.js',
      '/_next/image',
      '/_next/image/test',
      '/favicon.ico',
      '/api/health',
      '/api/ready',
      '/api/live',
    ]) {
      expect(matcher.test(path), `expected proxy to skip ${path}`).toBe(false);
    }
  });
});
