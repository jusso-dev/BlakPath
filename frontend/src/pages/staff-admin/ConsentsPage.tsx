import { useEffect } from 'react';
import {
  TenantKeyUnavailable,
  type LockedKeyStatus,
} from '@/components/encryption/tenant-key-unavailable';
import { ForbiddenNotice } from '@/components/errors/forbidden-notice';
import { ServerErrorView } from '@/components/errors/server-error-view';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import { ConsentsPanel } from '@/components/staff-tools/consents-panel';
import { StaffToolFrame } from '@/components/staff-tools/staff-tool-frame';
import { usePageData, type ApiError } from '@/lib/api';

const description =
  'Record a person’s agreement for a stated purpose, and record when they withdraw it. BlakPath does not infer consent.';

export interface ConsentsPageData {
  canWrite: boolean;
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

export function ConsentsPage() {
  useEffect(() => {
    document.title = 'Consents — BlakPath';
  }, []);

  const { data, loading, error, reload } = usePageData<ConsentsPageData>(
    '/api/page-data/consents',
  );

  if (loading && !data) {
    return <PageSkeleton label="Loading consents…" variant="list" />;
  }

  if (error?.kind === 'forbidden' || data?.denied) {
    return (
      <ForbiddenNotice title="You do not have access to consents">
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
    <StaffToolFrame title="Consents" description={description}>
      <ConsentsPanel canWrite={Boolean(data.canWrite)} />
    </StaffToolFrame>
  );
}

export default ConsentsPage;
