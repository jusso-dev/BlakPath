import { redirect } from 'next/navigation';
import { StatDashboard } from '@/components/dashboard/stat-dashboard';
import { handlePageError } from '@/lib/http/page-errors';
import { withRequestTenant } from '@/lib/http/tenant-route';
import { staffHome } from '@/lib/navigation/staff-tools';
import { getOrganisationStats } from '@/domains/dashboard';
import type {
  ApplicationActivityPoint,
  AttentionItem,
  PipelineCounts,
} from '@/domains/dashboard';

/**
 * Organisation stats dashboard (RSC).
 *
 * Loads the tenant's pipeline stats inside a DB-verified tenant context and
 * renders the reorderable widget grid. An expired session or missing
 * organisation redirects; a role without the reporting permission goes to the
 * first page in their menu; anything else surfaces as the 500 error page.
 */
export default async function DashboardPage() {
  let data: {
    counts: PipelineCounts;
    attention: AttentionItem[];
    applicationActivity: ApplicationActivityPoint[];
  };
  try {
    data = await withRequestTenant(() => getOrganisationStats());
  } catch (error) {
    await handlePageError(error);
    // Everyone lands here after signing in, and not every role has these figures.
    // Send them to the first page they do have, not to an error.
    redirect(await withRequestTenant((ctx) => staffHome(ctx.permissions)));
  }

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
