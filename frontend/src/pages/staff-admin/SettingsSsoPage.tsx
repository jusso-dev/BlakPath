import { useEffect } from 'react';
import {
  TenantKeyUnavailable,
  type LockedKeyStatus,
} from '@/components/encryption/tenant-key-unavailable';
import { ForbiddenNotice } from '@/components/errors/forbidden-notice';
import { ServerErrorView } from '@/components/errors/server-error-view';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import { SsoPanel, type SsoProviderItem } from '@/components/staff-tools/sso-panel';
import { StaffToolFrame } from '@/components/staff-tools/staff-tool-frame';
import { usePageData, type ApiError } from '@/lib/api';

const description =
  'Connect your organisation’s sign-in for a verified email domain. This only controls how people sign in. It does not decide who is Aboriginal or Torres Strait Islander.';

export interface SettingsSsoPageData {
  items: readonly SsoProviderItem[];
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

export function SettingsSsoPage() {
  useEffect(() => {
    document.title = 'Single sign-on — BlakPath';
  }, []);

  const { data, loading, error, reload } = usePageData<SettingsSsoPageData>(
    '/api/page-data/settings/sso',
  );

  if (loading && !data) {
    return <PageSkeleton label="Loading single sign-on settings…" variant="list" />;
  }

  if (error?.kind === 'forbidden' || data?.denied) {
    return (
      <ForbiddenNotice title="You do not have access to single sign-on settings">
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
    <StaffToolFrame title="Single sign-on" description={description}>
      <SsoPanel items={data.items ?? []} />
    </StaffToolFrame>
  );
}

export default SettingsSsoPage;
