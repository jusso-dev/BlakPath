import { useEffect } from 'react';
import {
  TenantBreakGlass,
  type BreakGlassListItem,
} from '@/components/break-glass/tenant-break-glass';
import {
  TenantKeyUnavailable,
  type LockedKeyStatus,
} from '@/components/encryption/tenant-key-unavailable';
import { ForbiddenNotice } from '@/components/errors/forbidden-notice';
import { ServerErrorView } from '@/components/errors/server-error-view';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import { StaffToolFrame } from '@/components/staff-tools/staff-tool-frame';
import { usePageData, type ApiError } from '@/lib/api';

const description =
  'Emergency read access for a named support case. Approving it does not decide Aboriginality. After access starts, record a review within 5 business days.';

export interface SettingsBreakGlassPageData {
  items: BreakGlassListItem[];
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

export function SettingsBreakGlassPage() {
  useEffect(() => {
    document.title = 'Break-glass — BlakPath';
  }, []);

  const { data, loading, error, reload } = usePageData<SettingsBreakGlassPageData>(
    '/api/page-data/settings/break-glass',
  );

  if (loading && !data) {
    return <PageSkeleton label="Loading break-glass requests…" variant="list" />;
  }

  if (error?.kind === 'forbidden' || data?.denied) {
    return (
      <ForbiddenNotice title="You do not have access to break-glass settings">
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
    <StaffToolFrame title="Break-glass" description={description}>
      <TenantBreakGlass initialItems={data.items ?? []} />
    </StaffToolFrame>
  );
}

export default SettingsBreakGlassPage;
