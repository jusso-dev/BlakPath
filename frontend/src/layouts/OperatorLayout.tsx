import { useEffect } from 'react';
import { Outlet, useNavigate } from 'react-router-dom';
import Link from 'next/link';
import { SignOutButton } from '@/components/auth/sign-out-button';
import { ErrorPanel } from '@/components/errors/error-panel';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import { Button } from '@/components/ui/button';
import { usePageData } from '@/lib/api';
import { PageRefreshProvider } from '@/lib/next-navigation';

export interface OperatorShellData {
  redirect?: string;
  ok?: boolean;
  userId?: string;
}

function OperatorLayoutInner() {
  const navigate = useNavigate();
  const { data, loading, error, reload } = usePageData<OperatorShellData>(
    '/api/page-data/shell/operator',
  );

  const isForbidden = !loading && error?.kind === 'forbidden';

  useEffect(() => {
    if (isForbidden) {
      void navigate('/', { replace: true });
    }
  }, [isForbidden, navigate]);

  if (loading) {
    return (
      <div className="mx-auto flex min-h-dvh w-full max-w-3xl flex-col px-4 py-8 sm:px-6">
        <main id="main-content" tabIndex={-1}>
          <PageSkeleton />
        </main>
      </div>
    );
  }

  if (isForbidden) {
    return null;
  }

  if (error) {
    return (
      <div className="mx-auto flex min-h-dvh w-full max-w-3xl flex-col px-4 py-8 sm:px-6">
        <main id="main-content" tabIndex={-1}>
          <ErrorPanel
            status={error.status > 0 ? `Error ${error.status}` : 'Connection error'}
            title="We could not load the operator console"
            actions={
              <Button type="button" onClick={reload}>
                Try again
              </Button>
            }
          >
            <p>{error.message}</p>
          </ErrorPanel>
        </main>
      </div>
    );
  }

  if (!data) {
    return null;
  }

  return (
    <div className="mx-auto flex min-h-dvh w-full max-w-3xl flex-col px-4 py-8 sm:px-6">
      <header className="mb-8 flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-6">
          <Link
            href="/operator/break-glass"
            className="text-lg font-semibold tracking-tight"
          >
            <span className="text-primary">Blak</span>Path operator
          </Link>
          <nav
            aria-label="Operator navigation"
            className="flex items-center gap-4 text-sm"
          >
            <Link
              href="/operator/break-glass"
              className="text-muted-foreground hover:text-foreground underline-offset-4 hover:underline"
            >
              Emergency access
            </Link>
            <Link
              href="/operator/feature-flags"
              className="text-muted-foreground hover:text-foreground underline-offset-4 hover:underline"
            >
              Feature flags
            </Link>
          </nav>
        </div>
        <SignOutButton variant="outline" size="sm" />
      </header>
      <main id="main-content" tabIndex={-1}>
        <Outlet />
      </main>
    </div>
  );
}

/**
 * Platform-operator shell. Requires verified platform-operator status and
 * staff MFA; no organisation membership is required.
 */
export function OperatorLayout() {
  return (
    <PageRefreshProvider>
      <OperatorLayoutInner />
    </PageRefreshProvider>
  );
}

export default OperatorLayout;
