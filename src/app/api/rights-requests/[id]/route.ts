import { NextResponse } from 'next/server';
import { getRightsRequest } from '@/domains/rights-requests';
import { tenantHandler } from '@/lib/http/error-response';
import { withRequestTenant } from '@/lib/http/tenant-route';

/** GET /api/rights-requests/[id] — one request, with contact details and notes. */
export const GET = tenantHandler(async function GET(
  _request: Request,
  { params }: { params: Promise<{ id: string }> },
): Promise<Response> {
  const { id } = await params;
  const rightsRequest = await withRequestTenant(() => getRightsRequest(id));
  return NextResponse.json({ rightsRequest });
});
