import type { NextRequest } from 'next/server';
import { NextResponse } from 'next/server';
import { z } from 'zod';
import { withRequestTenant } from '@/lib/http/tenant-route';
import { listConsents, listConsentsForClient, recordConsent } from '@/domains/consent';
import { ClientSafeError, tenantHandler } from '@/lib/http/error-response';

const uuidSchema = z.uuid();

/** GET /api/consents?subject= | ?client= — list. POST — record grant. */
export const GET = tenantHandler(async function GET(
  request: NextRequest,
): Promise<Response> {
  const params = new URL(request.url).searchParams;
  const subject = params.get('subject');
  const client = params.get('client');
  if ((subject && client) || (!subject && !client)) {
    throw new ClientSafeError(400, 'VALIDATION_ERROR', 'Invalid request');
  }
  if (subject) {
    if (!uuidSchema.safeParse(subject).success) {
      throw new ClientSafeError(400, 'VALIDATION_ERROR', 'Invalid request');
    }
    const rows = await withRequestTenant(() => listConsents(subject));
    return NextResponse.json({ consents: rows });
  }
  if (!client || !uuidSchema.safeParse(client).success) {
    throw new ClientSafeError(400, 'VALIDATION_ERROR', 'Invalid request');
  }
  const rows = await withRequestTenant(() => listConsentsForClient(client));
  return NextResponse.json({ consents: rows });
});

export const POST = tenantHandler(async function POST(
  request: NextRequest,
): Promise<Response> {
  const body: unknown = await request.json().catch(() => null);
  const row = await withRequestTenant(() =>
    recordConsent(body as Parameters<typeof recordConsent>[0]),
  );
  return NextResponse.json({ consent: row }, { status: 201 });
});
