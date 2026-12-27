import type { NextRequest } from 'next/server';
import { NextResponse } from 'next/server';
import {
  createCustomRole,
  listOrganisationRoles,
  type CreateCustomRoleInput,
} from '@/domains/roles';
import { requireRecentAuth, STEP_UP_WINDOWS } from '@/lib/auth/session';
import { tenantHandler } from '@/lib/http/error-response';
import { withRequestTenant } from '@/lib/http/tenant-route';

/** GET /api/roles — list built-in and custom roles for the active organisation. */
export const GET = tenantHandler(async function GET(): Promise<Response> {
  const roles = await withRequestTenant(() => listOrganisationRoles());
  return NextResponse.json({ roles });
});

/** POST /api/roles — create a custom role within separation-of-duties rules. */
export const POST = tenantHandler(async function POST(
  request: NextRequest,
): Promise<Response> {
  await requireRecentAuth(STEP_UP_WINDOWS.privileged);
  const body = (await request.json().catch(() => null)) as CreateCustomRoleInput;
  const role = await withRequestTenant(() => createCustomRole(body));
  return NextResponse.json({ role }, { status: 201 });
});
