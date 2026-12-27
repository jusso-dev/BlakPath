import type { NextRequest } from 'next/server';
import { NextResponse } from 'next/server';
import {
  deleteCustomRole,
  updateCustomRole,
  type UpdateCustomRoleInput,
} from '@/domains/roles';
import { requireRecentAuth, STEP_UP_WINDOWS } from '@/lib/auth/session';
import { tenantHandler } from '@/lib/http/error-response';
import { withRequestTenant } from '@/lib/http/tenant-route';

/** PATCH /api/roles/[id] — update a custom role within separation-of-duties rules. */
export const PATCH = tenantHandler(async function PATCH(
  request: NextRequest,
  { params }: { params: Promise<{ id: string }> },
): Promise<Response> {
  await requireRecentAuth(STEP_UP_WINDOWS.privileged);
  const { id } = await params;
  const body = (await request.json().catch(() => null)) as UpdateCustomRoleInput;
  const role = await withRequestTenant(() => updateCustomRole(id, body));
  return NextResponse.json({ role });
});

/** DELETE /api/roles/[id] — delete an unused custom role. */
export const DELETE = tenantHandler(async function DELETE(
  _request: NextRequest,
  { params }: { params: Promise<{ id: string }> },
): Promise<Response> {
  await requireRecentAuth(STEP_UP_WINDOWS.privileged);
  const { id } = await params;
  await withRequestTenant(() => deleteCustomRole(id));
  return NextResponse.json({ ok: true });
});
