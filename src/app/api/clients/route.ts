import type { NextRequest } from 'next/server';
import { NextResponse } from 'next/server';
import { withRequestTenant } from '@/lib/http/tenant-route';
import { createClient, listClients, type CreateClientInput } from '@/domains/teams';
import { tenantHandler } from '@/lib/http/error-response';

/**
 * GET /api/clients — one page of tenant clients by name, with `?q=` and `?page=`.
 * POST — register client.
 */
export const GET = tenantHandler(async function GET(
  request: NextRequest,
): Promise<Response> {
  const { searchParams } = new URL(request.url);
  const found = await withRequestTenant(() =>
    listClients({
      q: searchParams.get('q') ?? undefined,
      page: searchParams.get('page') ?? undefined,
    }),
  );
  return NextResponse.json(found);
});

export const POST = tenantHandler(async function POST(
  request: NextRequest,
): Promise<Response> {
  const body = (await request.json()) as CreateClientInput;
  const row = await withRequestTenant(() => createClient(body));
  return NextResponse.json({ client: row }, { status: 201 });
});
