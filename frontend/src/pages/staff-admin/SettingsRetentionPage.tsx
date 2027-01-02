import { useEffect } from 'react';
import {
  TenantKeyUnavailable,
  type LockedKeyStatus,
} from '@/components/encryption/tenant-key-unavailable';
import { ForbiddenNotice } from '@/components/errors/forbidden-notice';
import { ServerErrorView } from '@/components/errors/server-error-view';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import {
  RetentionPanel,
  type LegalHoldItem,
  type RetentionPolicyItem,
} from '@/components/staff-tools/retention-panel';
import { StaffToolFrame } from '@/components/staff-tools/staff-tool-frame';
import { usePageData, type ApiError } from '@/lib/api';

const description =
  'Say how long a class of record is kept, and place a hold when a record must stay. Retention manages record life. It never scores or decides a person’s identity. The audit trail is not a retention target.';

export interface SettingsRetentionPageData {
  policies: readonly RetentionPolicyItem[];
  holds: readonly LegalHoldItem[];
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

export function SettingsRetentionPage() {
  useEffect(() => {
    document.title = 'Retention — BlakPath';
  }, []);

  const { data, loading, error, reload } = usePageData<SettingsRetentionPageData>(
    '/api/page-data/settings/retention',
  );

  if (loading && !data) {
    return <PageSkeleton label="Loading retention settings…" variant="list" />;
  }

  if (error?.kind === 'forbidden' || data?.denied) {
    return (
      <ForbiddenNotice title="You do not have access to retention settings">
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
    <StaffToolFrame title="Retention" description={description}>
      <RetentionPanel policies={data.policies ?? []} holds={data.holds ?? []} />
    </StaffToolFrame>
  );
}

export default SettingsRetentionPage;
