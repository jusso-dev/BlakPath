import { NextResponse } from 'next/server';
import { transitionRightsRequest } from '@/domains/rights-requests';
import { tenantHandler } from '@/lib/http/error-response';
import { withRequestTenant } from '@/lib/http/tenant-route';

/** POST /api/rights-requests/[id]/transition — a person moves the request on. */
export const POST = tenantHandler(async function POST(
  request: Request,
  { params }: { params: Promise<{ id: string }> },
): Promise<Response> {
  const { id } = await params;
  const body: unknown = await request.json().catch(() => null);
  const rightsRequest = await withRequestTenant(() => transitionRightsRequest(id, body));
  return NextResponse.json({ rightsRequest });
});
