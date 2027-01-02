import { useEffect } from 'react';
import { StatDashboard } from '@/components/dashboard/stat-dashboard';
import { ErrorPanel } from '@/components/errors/error-panel';
import { ForbiddenNotice } from '@/components/errors/forbidden-notice';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import { Button } from '@/components/ui/button';
import type {
  ApplicationActivityPoint,
  AttentionItem,
  PipelineCounts,
} from '@/domains/dashboard';
import { usePageData } from '@/lib/api';

export interface DashboardPageData {
  counts: PipelineCounts;
  attention: AttentionItem[];
  applicationActivity: ApplicationActivityPoint[];
}

/**
 * Organisation stats dashboard.
 *
 * Loads the tenant's pipeline stats from `/api/page-data/dashboard` and renders
 * the reorderable widget grid. A role without reporting permission sees a 403
 * state.
 */
export function DashboardPage() {
  const { data, loading, error, reload } = usePageData<DashboardPageData>(
    '/api/page-data/dashboard',
  );

  useEffect(() => {
    document.title = 'Dashboard — BlakPath';
  }, []);

  if (loading && !data) {
    return <PageSkeleton label="Loading the dashboard…" variant="cards" />;
  }

  if (error) {
    if (error.kind === 'forbidden') {
      return (
        <ForbiddenNotice
          title="You do not have access to the organisation dashboard"
          backHref="/applications"
          backLabel="Go to applications"
        />
      );
    }

    return (
      <ErrorPanel
        status={error.status > 0 ? `Error ${error.status}` : 'Connection error'}
        title="We could not load the dashboard"
        actions={
          <Button type="button" onClick={reload}>
            Try again
          </Button>
        }
      >
        <p>{error.message}</p>
      </ErrorPanel>
    );
  }

  if (!data) return null;

  return (
    <div className="mx-auto w-full max-w-6xl px-4 py-8 sm:px-6">
      <h1 className="mb-6 text-2xl font-semibold tracking-tight">Dashboard</h1>
      <StatDashboard
        counts={data.counts}
        attention={data.attention}
        applicationActivity={data.applicationActivity}
      />
    </div>
  );
}

export default DashboardPage;
