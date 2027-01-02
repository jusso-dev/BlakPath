import { useEffect } from 'react';
import {
  TenantKeyUnavailable,
  type LockedKeyStatus,
} from '@/components/encryption/tenant-key-unavailable';
import { ForbiddenNotice } from '@/components/errors/forbidden-notice';
import { ServerErrorView } from '@/components/errors/server-error-view';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import { ImportsPanel } from '@/components/staff-tools/imports-panel';
import { StaffToolFrame } from '@/components/staff-tools/staff-tool-frame';
import { usePageData, type ApiError } from '@/lib/api';

const description =
  'Bring existing applications in as drafts. Each row is checked on its own. Importing does not submit, review or decide anything.';

export interface ImportsPageData {
  allowed?: boolean;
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

export function ImportsPage() {
  useEffect(() => {
    document.title = 'Imports — BlakPath';
  }, []);

  const { data, loading, error, reload } = usePageData<ImportsPageData>(
    '/api/page-data/imports',
  );

  if (loading && !data) {
    return <PageSkeleton label="Loading imports…" variant="list" />;
  }

  if (error?.kind === 'forbidden' || data?.denied || data?.allowed === false) {
    return (
      <ForbiddenNotice title="You do not have access to imports">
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
    <StaffToolFrame title="Imports" description={description}>
      <ImportsPanel />
    </StaffToolFrame>
  );
}

export default ImportsPage;
