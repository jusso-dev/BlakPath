import { useEffect } from 'react';
import { Outlet, useNavigate } from 'react-router-dom';
import { SessionWatch } from '@/components/auth/session-watch';
import { ErrorPanel } from '@/components/errors/error-panel';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import { StaffShell, type StaffOrganisation } from '@/components/staff/staff-shell';
import { OrganisationUnavailable } from '@/components/tenancy/organisation-unavailable';
import { Button } from '@/components/ui/button';
import { usePageData } from '@/lib/api';
import { PageRefreshProvider } from '@/lib/next-navigation';

export interface KeyCustodyShellData {
  redirect?: string;
  unavailable?: boolean;
  canSwitch?: boolean;
  activeOrganisationId?: string;
  organisations?: StaffOrganisation[];
  tools?: Array<{ href: string; label: string }>;
  idleTimeoutMinutes?: number;
}

function KeyCustodyLayoutInner() {
  const navigate = useNavigate();
  const { data, loading, error, reload } = usePageData<KeyCustodyShellData>(
    '/api/page-data/shell/key-custody',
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

  if (error) {
    return (
      <main
        id="main-content"
        tabIndex={-1}
        className="mx-auto w-full max-w-3xl flex-1 px-4 py-8 sm:px-6"
      >
        <ErrorPanel
          status={error.status > 0 ? `Error ${error.status}` : 'Connection error'}
          title="We could not load encryption key settings"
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

  return (
    <div className="flex min-h-dvh flex-col">
      <StaffShell
        organisations={data.organisations ?? []}
        activeOrganisationId={data.activeOrganisationId}
        tools={data.tools ?? []}
      />
      <main id="main-content" tabIndex={-1} className="flex-1">
        <Outlet />
      </main>
      <SessionWatch idleTimeoutMinutes={data.idleTimeoutMinutes ?? 30} />
    </div>
  );
}

/**
 * Staff shell without the tenant-key lock so administrators can inspect and
 * restore encryption key health even while tenant records are locked.
 */
export function KeyCustodyLayout() {
  return (
    <PageRefreshProvider>
      <KeyCustodyLayoutInner />
    </PageRefreshProvider>
  );
}

export default KeyCustodyLayout;
