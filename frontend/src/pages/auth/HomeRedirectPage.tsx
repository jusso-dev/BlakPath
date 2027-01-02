import { useEffect } from 'react';
import { useNavigate } from 'react-router-dom';
import { ErrorPanel } from '@/components/errors/error-panel';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import { Button } from '@/components/ui/button';
import { usePageData } from '@/lib/api';

export interface HomeRedirectPageData {
  redirectTo?: string;
  redirect?: string;
}

/**
 * Post-sign-in router. Applicant-only memberships go to the portal. Everyone
 * else goes to the staff dashboard (or organisation selection when none is
 * active).
 */
export function HomeRedirectPage() {
  const navigate = useNavigate();

  useEffect(() => {
    document.title = 'Redirecting · BlakPath';
  }, []);

  const { data, loading, error, reload } =
    usePageData<HomeRedirectPageData>('/api/page-data/home');

  const target = data?.redirectTo ?? data?.redirect ?? null;

  useEffect(() => {
    if (target && target.startsWith('/')) {
      void navigate(target, { replace: true });
    }
  }, [target, navigate]);

  if (loading || target) {
    return (
      <main
        id="main-content"
        tabIndex={-1}
        className="mx-auto w-full max-w-3xl px-4 py-16 sm:px-6"
      >
        <PageSkeleton label="Signing you in…" />
      </main>
    );
  }

  if (error) {
    return (
      <main
        id="main-content"
        tabIndex={-1}
        className="mx-auto w-full max-w-3xl px-4 py-16 sm:px-6"
      >
        <ErrorPanel
          status={error.status > 0 ? `Error ${error.status}` : 'Connection error'}
          title="We could not open your workspace"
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

  return null;
}

export default HomeRedirectPage;
