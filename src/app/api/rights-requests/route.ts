import type { NextRequest } from 'next/server';
import { NextResponse } from 'next/server';
import {
  createRightsRequest,
  listRightsRequests,
  type RightsRequestFilters,
} from '@/domains/rights-requests';
import { tenantHandler } from '@/lib/http/error-response';
import { withRequestTenant } from '@/lib/http/tenant-route';

/** GET /api/rights-requests?type=&status=&due= — register. POST — log a request. */
export const GET = tenantHandler(async function GET(
  request: NextRequest,
): Promise<Response> {
  const params = new URL(request.url).searchParams;
  // The service validates these; an unknown value is refused.
  const filters = {
    type: params.get('type') ?? undefined,
    status: params.get('status') ?? undefined,
    due: params.get('due') ?? undefined,
  } as RightsRequestFilters;
  const register = await withRequestTenant(() => listRightsRequests(filters));
  return NextResponse.json(register);
});

export const POST = tenantHandler(async function POST(
  request: NextRequest,
): Promise<Response> {
  const body: unknown = await request.json().catch(() => null);
  const rightsRequest = await withRequestTenant(() => createRightsRequest(body));
  return NextResponse.json({ rightsRequest }, { status: 201 });
});
