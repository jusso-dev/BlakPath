import type { NextRequest } from 'next/server';
import { NextResponse } from 'next/server';
import {
  clearOrganisationFeatureFlagOverride,
  listOperatorFeatureFlags,
  setOperatorFeatureFlag,
} from '@/domains/feature-flags';
import { clientIp } from '@/lib/http/client-ip';
import { tenantHandler } from '@/lib/http/error-response';
import {
  requirePlatformOperator,
  requirePlatformOperatorIdentity,
} from '@/lib/http/platform-route';
import { currentRequestIds } from '@/lib/observability/correlation';

/**
 * Platform-operator feature-flag administration.
 *
 * - GET: list platform defaults, per-organisation overrides, and org summaries.
 * - PUT: set a platform default or organisation override (requires step-up).
 *        `aiFeatures` cannot be enabled by an operator (403 AI_GOVERNANCE_REQUIRED).
 * - DELETE: clear a per-organisation override so the tenant falls back to default
 *           (requires step-up).
 */

function operatorActor(
  request: NextRequest,
  operator: { userId: string; sessionId: string },
) {
  const ids = currentRequestIds();
  return {
    actorUserId: operator.userId,
    sessionId: operator.sessionId,
    correlationId: ids?.correlationId ?? globalThis.crypto.randomUUID(),
    requestId: ids?.requestId ?? globalThis.crypto.randomUUID(),
    ipAddress: clientIp(request) ?? undefined,
    userAgent: request.headers.get('user-agent') ?? undefined,
  };
}

export const GET = tenantHandler(async function GET(
  request: NextRequest,
): Promise<Response> {
  await requirePlatformOperatorIdentity();
  const q = request.nextUrl.searchParams.get('q');
  const snapshot = await listOperatorFeatureFlags({ q });
  return NextResponse.json(snapshot);
});

export const PUT = tenantHandler(async function PUT(
  request: NextRequest,
): Promise<Response> {
  const operator = await requirePlatformOperator();
  const body = (await request.json().catch(() => null)) as Parameters<
    typeof setOperatorFeatureFlag
  >[0];
  const result = await setOperatorFeatureFlag(body, operatorActor(request, operator));
  const q = request.nextUrl.searchParams.get('q');
  const snapshot = await listOperatorFeatureFlags({ q });
  return NextResponse.json({ result, snapshot });
});

export const DELETE = tenantHandler(async function DELETE(
  request: NextRequest,
): Promise<Response> {
  const operator = await requirePlatformOperator();
  const body = (await request.json().catch(() => null)) as Parameters<
    typeof clearOrganisationFeatureFlagOverride
  >[0];
  const result = await clearOrganisationFeatureFlagOverride(
    body,
    operatorActor(request, operator),
  );
  const q = request.nextUrl.searchParams.get('q');
  const snapshot = await listOperatorFeatureFlags({ q });
  return NextResponse.json({ result, snapshot });
});
