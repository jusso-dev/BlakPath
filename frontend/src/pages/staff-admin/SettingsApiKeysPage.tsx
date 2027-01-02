import { useEffect } from 'react';
import {
  TenantKeyUnavailable,
  type LockedKeyStatus,
} from '@/components/encryption/tenant-key-unavailable';
import { ForbiddenNotice } from '@/components/errors/forbidden-notice';
import { ServerErrorView } from '@/components/errors/server-error-view';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import {
  ApiKeysPanel,
  type ApiKeyListItem,
  type ApiKeyScopeOption,
} from '@/components/staff-tools/api-keys-panel';
import { StaffToolFrame } from '@/components/staff-tools/staff-tool-frame';
import { usePageData, type ApiError } from '@/lib/api';

const description =
  'Create a key for a system that acts with a subset of your permissions. The secret is shown once. Revoking a key stops it immediately.';

export interface SettingsApiKeysPageData {
  items: readonly ApiKeyListItem[];
  scopes: readonly ApiKeyScopeOption[];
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

export function SettingsApiKeysPage() {
  useEffect(() => {
    document.title = 'API keys — BlakPath';
  }, []);

  const { data, loading, error, reload } = usePageData<SettingsApiKeysPageData>(
    '/api/page-data/settings/api-keys',
  );

  if (loading && !data) {
    return <PageSkeleton label="Loading API keys…" variant="list" />;
  }

  if (error?.kind === 'forbidden' || data?.denied) {
    return (
      <ForbiddenNotice title="You do not have access to API keys">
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
    <StaffToolFrame title="API keys" description={description}>
      <ApiKeysPanel items={data.items ?? []} scopes={data.scopes ?? []} />
    </StaffToolFrame>
  );
}

export default SettingsApiKeysPage;
