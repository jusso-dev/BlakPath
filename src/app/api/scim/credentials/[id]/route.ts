import { NextResponse } from 'next/server';
import { revokeScimCredential } from '@/domains/scim';
import { requireRecentAuth } from '@/lib/auth/session';
import { STEP_UP_ROUTES } from '@/lib/auth/step-up-policy';
import { withRequestTenant } from '@/lib/http/tenant-route';
import { tenantHandler } from '@/lib/http/error-response';

/** DELETE /api/scim/credentials/[id] — revoke a SCIM credential immediately. */
export const DELETE = tenantHandler(async function DELETE(
  _request: Request,
  { params }: { params: Promise<{ id: string }> },
): Promise<Response> {
  await requireRecentAuth(STEP_UP_ROUTES['DELETE /api/scim/credentials/[id]']);
  const { id } = await params;
  await withRequestTenant(() => revokeScimCredential(id));
  return NextResponse.json({ ok: true });
});
