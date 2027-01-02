import { useEffect } from 'react';
import { Link } from 'react-router-dom';
import {
  CertificateTemplateForm,
  type TemplateFormInitial,
} from '@/components/certificates/template-form';
import {
  TenantKeyUnavailable,
  type LockedKeyStatus,
} from '@/components/encryption/tenant-key-unavailable';
import { ForbiddenNotice } from '@/components/errors/forbidden-notice';
import { ServerErrorView } from '@/components/errors/server-error-view';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import { usePageData, type ApiError } from '@/lib/api';

export interface SettingsCertificatePageData {
  template?: TemplateFormInitial | null;
  initial?: TemplateFormInitial | null;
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

/**
 * Organisation-authored certificate layout. Publishing a change stores a new
 * version and an audit event. Only `tenant:configure` may open this page.
 */
export function SettingsCertificatePage() {
  useEffect(() => {
    document.title = 'Certificate template — BlakPath';
  }, []);

  const { data, loading, error, reload } = usePageData<SettingsCertificatePageData>(
    '/api/page-data/settings/certificate',
  );

  if (loading && !data) {
    return <PageSkeleton label="Loading certificate template…" variant="detail" />;
  }

  if (error?.kind === 'forbidden' || data?.denied) {
    return (
      <ForbiddenNotice title="You do not have access to certificate template settings">
        <p>Only organisation administrators can edit the certificate template.</p>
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

  const initial = data.template ?? data.initial ?? null;

  return (
    <div className="mx-auto w-full max-w-2xl px-4 py-8 sm:px-6">
      <p className="text-muted-foreground text-sm">
        <Link
          to="/settings/security"
          className="font-semibold underline-offset-4 hover:underline"
        >
          Settings
        </Link>
      </p>
      <h1 className="mt-4 text-2xl font-semibold tracking-tight">Certificate template</h1>
      <p className="text-muted-foreground mt-2 text-sm">
        Wording, logo and signatory are printed on each draft so staff can preview them
        before anyone signs. Publishing stores a new version. Certificates already signed
        keep the version they were issued with.
        {initial ? ` Current version: ${initial.version}.` : ' Nothing is published yet.'}
      </p>
      <CertificateTemplateForm initial={initial} />
    </div>
  );
}

export default SettingsCertificatePage;
