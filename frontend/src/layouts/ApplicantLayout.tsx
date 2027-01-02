import { useEffect } from 'react';
import { Outlet, useNavigate } from 'react-router-dom';
import Link from 'next/link';
import { SignOutButton } from '@/components/auth/sign-out-button';
import { ErrorPanel } from '@/components/errors/error-panel';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import { OrganisationUnavailable } from '@/components/tenancy/organisation-unavailable';
import { Button } from '@/components/ui/button';
import { usePageData } from '@/lib/api';
import { PageRefreshProvider } from '@/lib/next-navigation';

export interface ApplicantOrganisation {
  organisationId: string;
  organisationName: string;
  slug?: string;
}

export interface ApplicantShellData {
  redirect?: string;
  unavailable?: boolean;
  canSwitch?: boolean;
  activeOrganisationId?: string;
  current?: ApplicantOrganisation;
  organisations?: ApplicantOrganisation[];
}

function ApplicantLayoutInner() {
  const navigate = useNavigate();
  const { data, loading, error, reload } = usePageData<ApplicantShellData>(
    '/api/page-data/shell/applicant',
    { returnTo: '/portal' },
  );

  const organisations = data?.organisations ?? [];
  const current =
    data?.current ??
    organisations.find((org) => org.organisationId === data?.activeOrganisationId);

  const needsOrgSelection =
    !loading && !error && Boolean(data) && !data?.unavailable && !current;

  useEffect(() => {
    if (needsOrgSelection) {
      void navigate('/select-organisation', { replace: true });
    }
  }, [needsOrgSelection, navigate]);

  if (loading) {
    return (
      <div className="flex min-h-dvh flex-col">
        <main
          id="main-content"
          tabIndex={-1}
          className="mx-auto w-full max-w-3xl flex-1 px-4 py-8 sm:px-6"
        >
          <PageSkeleton />
        </main>
      </div>
    );
  }

  if (error?.kind === 'organisation_unavailable' || data?.unavailable) {
    const canSwitch = Boolean(
      data?.canSwitch ??
      (error?.data as { canSwitch?: boolean } | null | undefined)?.canSwitch ??
      organisations.length > 0,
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
          title="We could not load your portal"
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

  if (!current) {
    return null;
  }

  return (
    <div className="flex min-h-dvh flex-col">
      <header className="border-border bg-surface border-b">
        <div className="mx-auto flex max-w-3xl items-center justify-between gap-3 px-4 py-4 sm:px-6">
          <div>
            <Link href="/portal" className="text-lg font-semibold tracking-tight">
              <span className="text-primary">Blak</span>Path
            </Link>
            <p className="text-muted-foreground text-sm">{current.organisationName}</p>
          </div>
          <div className="flex items-center gap-2">
            {organisations.length > 1 ? (
              <Link
                href="/select-organisation?choose=1"
                className="text-sm font-medium underline underline-offset-4"
              >
                Choose another organisation
              </Link>
            ) : null}
            <SignOutButton />
          </div>
        </div>
        <nav
          aria-label="Your application"
          className="mx-auto max-w-3xl px-4 pb-3 sm:px-6"
        >
          <Link
            href="/portal"
            className="text-sm font-semibold underline-offset-4 hover:underline"
          >
            Your applications
          </Link>
        </nav>
      </header>
      <main
        id="main-content"
        tabIndex={-1}
        className="mx-auto w-full max-w-3xl flex-1 px-4 py-8 sm:px-6"
      >
        <Outlet />
      </main>
    </div>
  );
}

/**
 * Applicant shell. Deliberately separate from the staff shell: navigation here
 * renders only "Your application" without "Primary navigation" or staff links.
 */
export function ApplicantLayout() {
  return (
    <PageRefreshProvider>
      <ApplicantLayoutInner />
    </PageRefreshProvider>
  );
}

export default ApplicantLayout;
