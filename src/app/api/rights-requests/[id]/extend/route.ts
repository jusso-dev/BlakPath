import { NextResponse } from 'next/server';
import { extendRightsRequest } from '@/domains/rights-requests';
import { tenantHandler } from '@/lib/http/error-response';
import { withRequestTenant } from '@/lib/http/tenant-route';

/** POST /api/rights-requests/[id]/extend — move the due date later, with a reason. */
export const POST = tenantHandler(async function POST(
  request: Request,
  { params }: { params: Promise<{ id: string }> },
): Promise<Response> {
  const { id } = await params;
  const body: unknown = await request.json().catch(() => null);
  const rightsRequest = await withRequestTenant(() => extendRightsRequest(id, body));
  return NextResponse.json({ rightsRequest });
});
