import { useEffect } from 'react';
import { Outlet, useNavigate } from 'react-router-dom';
import { SessionWatch } from '@/components/auth/session-watch';
import { TenantKeyUnavailable } from '@/components/encryption/tenant-key-unavailable';
import { ErrorPanel } from '@/components/errors/error-panel';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import { StaffShell, type StaffOrganisation } from '@/components/staff/staff-shell';
import { OrganisationUnavailable } from '@/components/tenancy/organisation-unavailable';
import { Button } from '@/components/ui/button';
import type { OrganisationKeyStatus } from '@/domains/organisation-keys';
import { usePageData, type ApiError } from '@/lib/api';
import { PageRefreshProvider } from '@/lib/next-navigation';

export interface StaffShellData {
  redirect?: string;
  unavailable?: boolean;
  canSwitch?: boolean;
  activeOrganisationId?: string;
  organisations?: StaffOrganisation[];
  tools?: Array<{ href: string; label: string }>;
  locked?: OrganisationKeyStatus | null;
  keyLockedStatus?: OrganisationKeyStatus | null;
  idleTimeoutMinutes?: number;
}

function keyStatusFromError(error: ApiError): Exclude<OrganisationKeyStatus, 'active'> {
  const payload = error.data as
    { keyStatus?: unknown; status?: unknown } | null | undefined;
  const candidate = payload?.keyStatus ?? payload?.status;
  if (
    candidate === 'disabled' ||
    candidate === 'pending_deletion' ||
    candidate === 'pending_validation' ||
    candidate === 'unavailable'
  ) {
    return candidate;
  }
  return 'unavailable';
}

function StaffLayoutInner() {
  const navigate = useNavigate();
  const { data, loading, error, reload } = usePageData<StaffShellData>(
    '/api/page-data/shell/staff',
  );

  const needsOrgSelection =
    !loading &&
    !error &&
    Boolean(data) &&
    !data?.unavailable &&
    !data?.activeOrganisationId;

  useEffect(() => {
    if (needsOrgSelection) {
      void navigate('/select-organisation', { replace: true });
    }
  }, [needsOrgSelection, navigate]);

  if (loading) {
    return (
      <div className="flex min-h-dvh flex-col">
        <main id="main-content" tabIndex={-1} className="flex-1">
          <PageSkeleton />
        </main>
      </div>
    );
  }

  if (error?.kind === 'organisation_unavailable' || data?.unavailable) {
    const canSwitch = Boolean(
      data?.canSwitch ??
      (error?.data as { canSwitch?: boolean } | null | undefined)?.canSwitch,
    );
    return <OrganisationUnavailable canSwitch={canSwitch} />;
  }

  if (error?.kind === 'key_unavailable') {
    return (
      <div className="flex min-h-dvh flex-col">
        <main id="main-content" tabIndex={-1} className="flex-1">
          <TenantKeyUnavailable status={keyStatusFromError(error)} />
        </main>
      </div>
    );
  }

  if (error) {
    return (
      <main
        id="main-content"
        tabIndex={-1}
        className="mx-auto w-full max-w-3xl flex-1 px-4 py-8 sm:px-6"
      >
        <ErrorPanel
          status={error.status > 0 ? `Error ${error.status}` : 'Connection error'}
          title="We could not load your workspace"
          actions={
            <Button type="button" onClick={reload}>
              Try again
            </Button>
          }
        >
          <p>{error.message}</p>
        </ErrorPanel>
      </main>
    );
  }

  if (!data?.activeOrganisationId) {
    return null;
  }

  const locked = data.locked ?? data.keyLockedStatus ?? null;

  return (
    <div className="flex min-h-dvh flex-col">
      <StaffShell
        organisations={data.organisations ?? []}
        activeOrganisationId={data.activeOrganisationId}
        tools={data.tools ?? []}
      />
      <main id="main-content" tabIndex={-1} className="flex-1">
        {locked && locked !== 'active' ? (
          <TenantKeyUnavailable status={locked} />
        ) : (
          <Outlet />
        )}
      </main>
      <SessionWatch idleTimeoutMinutes={data.idleTimeoutMinutes ?? 30} />
    </div>
  );
}

/**
 * Authenticated staff shell. Enforces session, active organisation membership,
 * staff MFA policy, and tenant encryption key status before rendering routes.
 */
export function StaffLayout() {
  return (
    <PageRefreshProvider>
      <StaffLayoutInner />
    </PageRefreshProvider>
  );
}

export default StaffLayout;
