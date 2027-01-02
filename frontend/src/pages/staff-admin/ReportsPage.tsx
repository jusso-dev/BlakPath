import { useEffect } from 'react';
import {
  TenantKeyUnavailable,
  type LockedKeyStatus,
} from '@/components/encryption/tenant-key-unavailable';
import { ForbiddenNotice } from '@/components/errors/forbidden-notice';
import { ServerErrorView } from '@/components/errors/server-error-view';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import {
  ReportsPanel,
  type ReportExportItem,
} from '@/components/staff-tools/reports-panel';
import { StaffToolFrame } from '@/components/staff-tools/staff-tool-frame';
import { usePageData, type ApiError } from '@/lib/api';

const description =
  'Request a spreadsheet of applications, decisions or certificates. Exports list human records. BlakPath does not score or decide identity.';

export interface ReportsPageData {
  items: readonly ReportExportItem[];
  canExport: boolean;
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

export function ReportsPage() {
  useEffect(() => {
    document.title = 'Reports — BlakPath';
  }, []);

  const { data, loading, error, reload } = usePageData<ReportsPageData>(
    '/api/page-data/reports',
  );

  if (loading && !data) {
    return <PageSkeleton label="Loading reports…" variant="list" />;
  }

  if (error?.kind === 'forbidden' || data?.denied) {
    return (
      <ForbiddenNotice title="You do not have access to reports">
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

  return (
    <StaffToolFrame title="Reports" description={description}>
      <ReportsPanel items={data.items ?? []} canExport={Boolean(data.canExport)} />
    </StaffToolFrame>
  );
}

export default ReportsPage;
