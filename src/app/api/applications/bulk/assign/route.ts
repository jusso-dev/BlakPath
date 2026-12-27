import { NextResponse } from 'next/server';
import {
  bulkAssignApplications,
  type BulkAssignApplicationsInput,
} from '@/domains/applications';
import { tenantHandler } from '@/lib/http/error-response';
import { withRequestTenant } from '@/lib/http/tenant-route';

/** Bulk-assign applications in the active organisation to one active worker. */
export const POST = tenantHandler(async function POST(
  request: Request,
): Promise<Response> {
  const input = (await request.json().catch(() => null)) as BulkAssignApplicationsInput;
  const result = await withRequestTenant(() => bulkAssignApplications(input));
  return NextResponse.json(result);
});
