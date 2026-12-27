import { NextResponse } from 'next/server';
import { z } from 'zod';
import { withdrawConsent } from '@/domains/consent';
import { withRequestTenant } from '@/lib/http/tenant-route';
import { ClientSafeError, tenantHandler } from '@/lib/http/error-response';

const uuidSchema = z.uuid();

/** DELETE /api/consents/[id] — record that a person withdrew a grant. */
export const DELETE = tenantHandler(async function DELETE(
  _request: Request,
  { params }: { params: Promise<{ id: string }> },
): Promise<Response> {
  const { id } = await params;
  if (!uuidSchema.safeParse(id).success) {
    throw new ClientSafeError(400, 'VALIDATION_ERROR', 'Invalid request');
  }
  await withRequestTenant(() => withdrawConsent(id));
  return NextResponse.json({ ok: true });
});
