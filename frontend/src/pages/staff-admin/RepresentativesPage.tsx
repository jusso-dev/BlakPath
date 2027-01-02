import { useEffect } from 'react';
import {
  TenantKeyUnavailable,
  type LockedKeyStatus,
} from '@/components/encryption/tenant-key-unavailable';
import { ForbiddenNotice } from '@/components/errors/forbidden-notice';
import { ServerErrorView } from '@/components/errors/server-error-view';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import {
  RepresentativesPanel,
  type RepresentativeItem,
} from '@/components/staff-tools/representatives-panel';
import { StaffToolFrame } from '@/components/staff-tools/staff-tool-frame';
import { usePageData, type ApiError } from '@/lib/api';

const description =
  'Record that a person may act for someone else. Each authorisation stays pending until you activate it, and that needs a live consent grant. This is a record only: it does not let the representative open the person’s case in BlakPath.';

export interface RepresentativesPageData {
  items: readonly RepresentativeItem[];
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

export function RepresentativesPage() {
  useEffect(() => {
    document.title = 'Representatives — BlakPath';
  }, []);

  const { data, loading, error, reload } = usePageData<RepresentativesPageData>(
    '/api/page-data/representatives',
  );

  if (loading && !data) {
    return <PageSkeleton label="Loading representatives…" variant="list" />;
  }

  if (error?.kind === 'forbidden' || data?.denied) {
    return (
      <ForbiddenNotice title="You do not have access to representatives">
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
    <StaffToolFrame title="Representatives" description={description}>
      <RepresentativesPanel items={data.items ?? []} />
    </StaffToolFrame>
  );
}

export default RepresentativesPage;
