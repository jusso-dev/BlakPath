import type { Metadata } from 'next';
import { RightsRequestsPanel } from '@/components/staff-tools/rights-requests-panel';
import {
  StaffToolFrame,
  ToolUnavailable,
} from '@/components/staff-tools/staff-tool-frame';
import {
  listRightsRequestClients,
  listRightsRequests,
  pageFiltersSchema,
} from '@/domains/rights-requests';
import { todayCalendarDate } from '@/domains/rights-requests/due-date';
import { loadToolPage } from '@/lib/staff/load-tool-page';

export const metadata: Metadata = { title: 'Rights requests — BlakPath' };

const description =
  'Log a person’s privacy request, track it to its due date, and record the outcome. People make every decision here.';

export default async function RightsRequestsPage({
  searchParams,
}: {
  searchParams: Promise<Record<string, string | string[] | undefined>>;
}) {
  const filters = pageFiltersSchema.parse(await searchParams);
  const loaded = await loadToolPage('/rights-requests', async () => {
    const [register, clients] = await Promise.all([
      listRightsRequests(filters),
      listRightsRequestClients(),
    ]);
    return { register, clients };
  });

  return (
    <StaffToolFrame title="Rights requests" description={description}>
      {loaded.kind === 'ready' ? (
        <RightsRequestsPanel
          items={loaded.data.register.items}
          truncated={loaded.data.register.truncated}
          filters={filters}
          clients={loaded.data.clients}
          today={todayCalendarDate()}
        />
      ) : (
        <ToolUnavailable kind={loaded.kind} />
      )}
    </StaffToolFrame>
  );
}
