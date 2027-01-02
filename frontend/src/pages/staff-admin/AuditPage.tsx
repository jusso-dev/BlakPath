import { useEffect, useMemo } from 'react';
import { useSearchParams } from 'react-router-dom';
import {
  AuditLogScreen,
  type AuditLogFormValues,
} from '@/components/audit/audit-log-screen';
import {
  TenantKeyUnavailable,
  type LockedKeyStatus,
} from '@/components/encryption/tenant-key-unavailable';
import { ForbiddenNotice } from '@/components/errors/forbidden-notice';
import { ServerErrorView } from '@/components/errors/server-error-view';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import { AUDIT_LOG_PAGE_DEFAULT, type AuditLogPage } from '@/domains/audit';
import { usePageData, type ApiError } from '@/lib/api';

const FORWARDED_PARAMS = [
  'case',
  'user',
  'action',
  'from',
  'to',
  'breakGlass',
  'denials',
  'limit',
  'offset',
] as const;

export interface AuditPageData {
  page?: AuditLogPage;
  items?: AuditLogPage['items'];
  total?: number;
  limit?: number;
  offset?: number;
  filters?: AuditLogPage['filters'];
  invalid?: boolean;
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

function valuesFromSearchParams(params: URLSearchParams): AuditLogFormValues {
  return {
    caseId: params.get('case') ?? '',
    userId: params.get('user') ?? '',
    action: params.get('action') ?? '',
    from: params.get('from') ?? '',
    to: params.get('to') ?? '',
    breakGlass: params.get('breakGlass') === '1',
    denials: params.get('denials') === '1',
  };
}

function buildApiPath(params: URLSearchParams): string {
  const forwarded = new URLSearchParams();
  for (const key of FORWARDED_PARAMS) {
    const value = params.get(key);
    if (value) forwarded.set(key, value);
  }
  const query = forwarded.toString();
  return query ? `/api/page-data/audit?${query}` : '/api/page-data/audit';
}

function resolveAuditPage(
  data: AuditPageData,
  values: AuditLogFormValues,
): AuditLogPage | undefined {
  if (data.page) return data.page;
  if (!data.items) return undefined;
  return {
    items: data.items,
    total: data.total ?? data.items.length,
    limit: data.limit ?? AUDIT_LOG_PAGE_DEFAULT,
    offset: data.offset ?? 0,
    filters: data.filters ?? {
      ...(values.caseId ? { caseId: values.caseId } : {}),
      ...(values.userId ? { actorUserId: values.userId } : {}),
      ...(values.action ? { action: values.action } : {}),
      ...(values.from ? { fromInput: values.from } : {}),
      ...(values.to ? { toInput: values.to } : {}),
      breakGlass: values.breakGlass,
      denials: values.denials,
      limit: data.limit ?? AUDIT_LOG_PAGE_DEFAULT,
      offset: data.offset ?? 0,
    },
  };
}

export function AuditPage() {
  const [searchParams] = useSearchParams();

  useEffect(() => {
    document.title = 'Audit trail — BlakPath';
  }, []);

  const values = useMemo(() => valuesFromSearchParams(searchParams), [searchParams]);
  const apiPath = useMemo(() => buildApiPath(searchParams), [searchParams]);

  const { data, loading, error, reload } = usePageData<AuditPageData>(apiPath);

  if (loading && !data) {
    return <PageSkeleton label="Loading audit trail…" variant="list" />;
  }

  if (error?.kind === 'forbidden' || data?.denied) {
    return (
      <ForbiddenNotice title="You do not have access to the audit trail">
        <p>You do not have permission to view the audit trail.</p>
      </ForbiddenNotice>
    );
  }

  if (error?.kind === 'key_unavailable') {
    return <TenantKeyUnavailable status={keyStatusFromError(error)} />;
  }

  if (error?.status === 400 || data?.invalid) {
    return <AuditLogScreen values={values} invalid />;
  }

  if (error) {
    return <ServerErrorView error={error} retry={reload} />;
  }

  const page = data ? resolveAuditPage(data, values) : undefined;

  return <AuditLogScreen values={values} {...(page !== undefined ? { page } : {})} />;
}

export default AuditPage;
