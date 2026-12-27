import type { NextRequest } from 'next/server';
import { NextResponse } from 'next/server';
import { withRequestTenant } from '@/lib/http/tenant-route';
import {
  listRepresentativeAuthorisations,
  requestRepresentativeAccess,
} from '@/domains/representatives';
import { tenantHandler } from '@/lib/http/error-response';

/** GET /api/representatives — list authorisations in the active organisation. */
export const GET = tenantHandler(async function GET(): Promise<Response> {
  const authorisations = await withRequestTenant(() =>
    listRepresentativeAuthorisations(),
  );
  return NextResponse.json({ authorisations });
});

/** POST /api/representatives — request access (live consent required). */
export const POST = tenantHandler(async function POST(
  request: NextRequest,
): Promise<Response> {
  const body: unknown = await request.json().catch(() => null);
  const row = await withRequestTenant(() =>
    requestRepresentativeAccess(
      body as Parameters<typeof requestRepresentativeAccess>[0],
    ),
  );
  return NextResponse.json({ authorisation: row }, { status: 201 });
});
