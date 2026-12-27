import type { NextRequest } from 'next/server';
import { NextResponse } from 'next/server';
import { withRequestTenant } from '@/lib/http/tenant-route';
import { removeReminder } from '@/domains/calendar';
import { tenantHandler } from '@/lib/http/error-response';

/** DELETE /api/calendar/events/[id]/reminders/[reminderId] — remove reminder. */
export const DELETE = tenantHandler(async function DELETE(
  _request: NextRequest,
  { params }: { params: Promise<{ id: string; reminderId: string }> },
): Promise<Response> {
  const { id, reminderId } = await params;
  await withRequestTenant(() => removeReminder(id, reminderId));
  return NextResponse.json({ deleted: true });
});
