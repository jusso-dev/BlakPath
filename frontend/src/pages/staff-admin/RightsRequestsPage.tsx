import { useEffect, useMemo } from 'react';
import { useSearchParams } from 'react-router-dom';
import {
  TenantKeyUnavailable,
  type LockedKeyStatus,
} from '@/components/encryption/tenant-key-unavailable';
import { ForbiddenNotice } from '@/components/errors/forbidden-notice';
import { ServerErrorView } from '@/components/errors/server-error-view';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import { RightsRequestsPanel } from '@/components/staff-tools/rights-requests-panel';
import { StaffToolFrame } from '@/components/staff-tools/staff-tool-frame';
import { todayCalendarDate } from '@/domains/rights-requests/due-date';
import {
  pageFiltersSchema,
  type RightsRequestFilters,
} from '@/domains/rights-requests/schemas';
import type {
  RightsRequestClientOption,
  RightsRequestListItem,
} from '@/domains/rights-requests/types';
import { usePageData, type ApiError } from '@/lib/api';

const description =
  'Log a person’s privacy request, track it to its due date, and record the outcome. People make every decision here.';

export interface RightsRequestsPageData {
  items?: readonly RightsRequestListItem[];
  truncated?: boolean;
  register?: {
    items: readonly RightsRequestListItem[];
    truncated: boolean;
  };
  filters?: RightsRequestFilters;
  clients: readonly RightsRequestClientOption[];
  today?: string;
  denied?: boolean;
}

function keyStatusFromError(error: ApiError): LockedKeyStatus {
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

export function RightsRequestsPage() {
  const [searchParams] = useSearchParams();

  useEffect(() => {
    document.title = 'Rights requests — BlakPath';
  }, []);

  const filters = useMemo(
    () =>
      pageFiltersSchema.parse({
        type: searchParams.get('type') ?? undefined,
        status: searchParams.get('status') ?? undefined,
        due: searchParams.get('due') ?? undefined,
      }),
    [searchParams],
  );

  const apiPath = useMemo(() => {
    const query = searchParams.toString();
    return query
      ? `/api/page-data/rights-requests?${query}`
      : '/api/page-data/rights-requests';
  }, [searchParams]);

  const { data, loading, error, reload } = usePageData<RightsRequestsPageData>(apiPath);

  if (loading && !data) {
    return <PageSkeleton label="Loading rights requests…" variant="list" />;
  }

  if (error?.kind === 'forbidden' || data?.denied) {
    return (
      <ForbiddenNotice title="You do not have access to rights requests">
        <p>Your role does not include this task.</p>
      </ForbiddenNotice>
    );
  }

  if (error?.kind === 'key_unavailable') {
    return <TenantKeyUnavailable status={keyStatusFromError(error)} />;
  }

  if (error) {
    return <ServerErrorView error={error} retry={reload} />;
  }

  if (!data) {
    return null;
  }

  const items = data.register?.items ?? data.items ?? [];
  const truncated = data.register?.truncated ?? data.truncated ?? false;

  return (
    <StaffToolFrame title="Rights requests" description={description}>
      <RightsRequestsPanel
        items={items}
        truncated={truncated}
        filters={data.filters ?? filters}
        clients={data.clients ?? []}
        today={data.today ?? todayCalendarDate()}
      />
    </StaffToolFrame>
  );
}

export default RightsRequestsPage;
