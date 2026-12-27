import type { NextRequest } from 'next/server';
import { NextResponse } from 'next/server';
import {
  buildApplicationSubjectBundle,
  renderSubjectBundlePdf,
  subjectBundleFilename,
  type SubjectBundleFormat,
} from '@/domains/applications';
import { requireRecentAuth } from '@/lib/auth/session';
import { STEP_UP_ROUTES } from '@/lib/auth/step-up-policy';
import { tenantHandler } from '@/lib/http/error-response';
import { withRequestTenant } from '@/lib/http/tenant-route';

/**
 * GET /api/applications/[id]/subject-bundle
 *
 * Exports an APP 12 Subject Access Bundle for a single application in either
 * JSON (`?format=json`, default) or printable A4 PDF (`?format=pdf`).
 *
 * Releasing applicant personal information requires a recent sign-in
 * (step-up), staff export/release permission plus case readability, and is
 * audited as `export.downloaded`. Deceased relative names are withheld by
 * default unless `?includeDeceasedNames=true` is explicitly supplied by a
 * caller with genealogy read permission.
 */
export const GET = tenantHandler(async function GET(
  request: NextRequest,
  { params }: { params: Promise<{ id: string }> },
): Promise<Response> {
  await requireRecentAuth(STEP_UP_ROUTES['GET /api/applications/[id]/subject-bundle']);

  const searchParams =
    'nextUrl' in request && request.nextUrl
      ? request.nextUrl.searchParams
      : new URL(request.url).searchParams;
  const rawFormat = searchParams.get('format') ?? 'json';
  if (rawFormat !== 'json' && rawFormat !== 'pdf') {
    return NextResponse.json(
      { error: 'Unsupported format. Use "json" or "pdf".' },
      { status: 400 },
    );
  }
  const format: SubjectBundleFormat = rawFormat;
  const includeDeceasedNames = searchParams.get('includeDeceasedNames') === 'true';

  const { id } = await params;
  const bundle = await withRequestTenant(() =>
    buildApplicationSubjectBundle(id, { format, includeDeceasedNames }),
  );
  const filename = subjectBundleFilename(bundle.application.reference, format);

  if (format === 'pdf') {
    const pdf = await renderSubjectBundlePdf(bundle);
    return new NextResponse(new Uint8Array(pdf), {
      status: 200,
      headers: {
        'Content-Type': 'application/pdf',
        'Content-Disposition': `attachment; filename="${filename}"`,
        'Cache-Control': 'no-store',
        'X-Content-Type-Options': 'nosniff',
      },
    });
  }

  return new NextResponse(JSON.stringify(bundle, null, 2), {
    status: 200,
    headers: {
      'Content-Type': 'application/json; charset=utf-8',
      'Content-Disposition': `attachment; filename="${filename}"`,
      'Cache-Control': 'no-store',
      'X-Content-Type-Options': 'nosniff',
    },
  });
});
