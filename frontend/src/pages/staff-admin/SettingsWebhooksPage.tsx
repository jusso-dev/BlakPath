import { useEffect } from 'react';
import {
  TenantKeyUnavailable,
  type LockedKeyStatus,
} from '@/components/encryption/tenant-key-unavailable';
import { ForbiddenNotice } from '@/components/errors/forbidden-notice';
import { ServerErrorView } from '@/components/errors/server-error-view';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import { StaffToolFrame } from '@/components/staff-tools/staff-tool-frame';
import {
  WebhooksPanel,
  type WebhookEndpointItem,
} from '@/components/staff-tools/webhooks-panel';
import { usePageData, type ApiError } from '@/lib/api';

const description =
  'Tell another system when human work moves forward. Notices carry record ids, not personal stories. The signing secret, shown once when an endpoint is added, lets the receiver check that a notice came from BlakPath.';

export interface SettingsWebhooksPageData {
  items: readonly WebhookEndpointItem[];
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

export function SettingsWebhooksPage() {
  useEffect(() => {
    document.title = 'Webhooks — BlakPath';
  }, []);

  const { data, loading, error, reload } = usePageData<SettingsWebhooksPageData>(
    '/api/page-data/settings/webhooks',
  );

  if (loading && !data) {
    return <PageSkeleton label="Loading webhooks…" variant="list" />;
  }

  if (error?.kind === 'forbidden' || data?.denied) {
    return (
      <ForbiddenNotice title="You do not have access to webhook settings">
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
    <StaffToolFrame title="Webhooks" description={description}>
      <WebhooksPanel items={data.items ?? []} />
    </StaffToolFrame>
  );
}

export default SettingsWebhooksPage;
