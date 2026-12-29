import { NextResponse } from 'next/server';
import {
  cancelMeeting,
  getMeeting,
  updateMeeting,
  type UpdateMeetingInput,
} from '@/domains/meetings';
import { tenantHandler } from '@/lib/http/error-response';
import { withRequestTenant } from '@/lib/http/tenant-route';

/** GET /api/meetings/[id] — one meeting the actor may read. Not the pack. */
export const GET = tenantHandler(async function GET(
  _request: Request,
  { params }: { params: Promise<{ id: string }> },
): Promise<Response> {
  const { id } = await params;
  const meeting = await withRequestTenant(() => getMeeting(id));
  return NextResponse.json({ meeting });
});

/** DELETE /api/meetings/[id] — cancel the meeting. The record is kept. */
export const DELETE = tenantHandler(async function DELETE(
  _request: Request,
  { params }: { params: Promise<{ id: string }> },
): Promise<Response> {
  const { id } = await params;
  const result = await withRequestTenant(() => cancelMeeting(id));
  return NextResponse.json(result);
});

/** PATCH /api/meetings/[id] — change the title, time or place. */
export const PATCH = tenantHandler(async function PATCH(
  request: Request,
  { params }: { params: Promise<{ id: string }> },
): Promise<Response> {
  const { id } = await params;
  const input = (await request.json()) as UpdateMeetingInput;
  const meeting = await withRequestTenant(() => updateMeeting(id, input));
  return NextResponse.json({ meeting });
});
