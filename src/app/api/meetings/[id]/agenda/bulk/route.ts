import { NextResponse } from 'next/server';
import { bulkAddAgendaItems, type BulkAddAgendaItemsInput } from '@/domains/meetings';
import { tenantHandler } from '@/lib/http/error-response';
import { withRequestTenant } from '@/lib/http/tenant-route';

/** Bulk-add applications in the active organisation to a committee meeting agenda. */
export const POST = tenantHandler(async function POST(
  request: Request,
  { params }: { params: Promise<{ id: string }> },
): Promise<Response> {
  const { id } = await params;
  const input = (await request.json().catch(() => null)) as BulkAddAgendaItemsInput;
  const result = await withRequestTenant(() => bulkAddAgendaItems(id, input));
  return NextResponse.json(result);
});
