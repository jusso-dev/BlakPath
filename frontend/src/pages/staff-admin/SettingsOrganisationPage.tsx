import { useEffect } from 'react';
import {
  TenantKeyUnavailable,
  type LockedKeyStatus,
} from '@/components/encryption/tenant-key-unavailable';
import { ForbiddenNotice } from '@/components/errors/forbidden-notice';
import { ServerErrorView } from '@/components/errors/server-error-view';
import {
  OrganisationSettingsEditor,
  type ReadinessChecklistView,
} from '@/components/settings/organisation-settings-editor';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import type {
  OrganisationDomainView,
  OrganisationSettingsView,
} from '@/domains/organisation-settings';
import { usePageData, type ApiError } from '@/lib/api';

export interface SettingsOrganisationPageData {
  organisationId: string;
  settings: OrganisationSettingsView;
  domains: OrganisationDomainView[];
  checklist: ReadinessChecklistView | null;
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

export function SettingsOrganisationPage() {
  useEffect(() => {
    document.title = 'Organisation settings — BlakPath';
  }, []);

  const { data, loading, error, reload } = usePageData<SettingsOrganisationPageData>(
    '/api/page-data/settings/organisation',
  );

  if (loading && !data) {
    return <PageSkeleton label="Loading organisation settings…" variant="detail" />;
  }

  if (error?.kind === 'forbidden' || data?.denied) {
    return (
      <ForbiddenNotice title="You do not have access to organisation settings">
        <p>Only organisation administrators can manage organisation settings.</p>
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
    <div className="mx-auto w-full max-w-3xl px-4 py-8 sm:px-6">
      <OrganisationSettingsEditor
        key={data.organisationId}
        organisationId={data.organisationId}
        initialSettings={data.settings}
        initialDomains={data.domains ?? []}
        initialChecklist={data.checklist ?? null}
      />
    </div>
  );
}

export default SettingsOrganisationPage;
