import { useEffect, useMemo } from 'react';
import { useSearchParams } from 'react-router-dom';
import {
  ApplicationRegister,
  type RegisterApplication,
  type RegisterAssignee,
  type RegisterClient,
  type RegisterExportRequest,
  type RegisterFilters,
  type RegisterMeeting,
  type RegisterParticipant,
} from '@/components/applications/application-register';
import { ErrorPanel } from '@/components/errors/error-panel';
import { ForbiddenNotice } from '@/components/errors/forbidden-notice';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import { Button } from '@/components/ui/button';
import { APPLICATION_STATUSES } from '@/domains/applications/workflow';
import { usePageData } from '@/lib/api';
import { TENANT_KEY_UNAVAILABLE_MESSAGE } from '@/lib/encryption/errors';

export interface ApplicationsPageData {
  applications: RegisterApplication[];
  participants: RegisterParticipant[];
  clients: RegisterClient[];
  assignees: RegisterAssignee[];
  meetings?: RegisterMeeting[];
  exports: RegisterExportRequest[];
  statuses?: readonly string[];
  filters?: RegisterFilters;
  nextCursor: string | null;
  currentUserId: string;
  canCreate: boolean;
  canExport: boolean;
  canAssign?: boolean;
  canManageAgenda?: boolean;
}

/**
 * Staff application register.
 *
 * Forwards `q`, `status`, `assignee`, and `cursor` query parameters to
 * `/api/page-data/applications`.
 */
export function ApplicationsPage() {
  const [searchParams] = useSearchParams();
  const q = searchParams.get('q') ?? '';
  const status = searchParams.get('status') ?? '';
  const assignee = searchParams.get('assignee') ?? '';
  const cursor = searchParams.get('cursor') ?? '';

  const apiPath = useMemo(() => {
    const params = new URLSearchParams();
    if (q) params.set('q', q);
    if (status) params.set('status', status);
    if (assignee) params.set('assignee', assignee);
    if (cursor) params.set('cursor', cursor);
    const qs = params.toString();
    return qs ? `/api/page-data/applications?${qs}` : '/api/page-data/applications';
  }, [q, status, assignee, cursor]);

  const { data, loading, error, reload } = usePageData<ApplicationsPageData>(apiPath);

  useEffect(() => {
    document.title = 'Applications — BlakPath';
  }, []);

  if (loading && !data) {
    return <PageSkeleton />;
  }

  if (error) {
    if (error.kind === 'key_unavailable') {
      return (
        <p className="text-muted-foreground mx-auto w-full max-w-6xl px-4 py-8 sm:px-6">
          {TENANT_KEY_UNAVAILABLE_MESSAGE}
        </p>
      );
    }

    if (error.kind === 'forbidden') {
      return (
        <ForbiddenNotice title="You do not have access to applications">
          <p>
            Your role in this organisation does not include the application register. If
            you need access, ask an organisation administrator.
          </p>
        </ForbiddenNotice>
      );
    }

    return (
      <ErrorPanel
        status={error.status > 0 ? `Error ${error.status}` : 'Connection error'}
        title="We could not load applications"
        actions={
          <Button type="button" onClick={reload}>
            Try again
          </Button>
        }
      >
        <p>{error.message}</p>
      </ErrorPanel>
    );
  }

  if (!data) return null;

  return (
    <div className="mx-auto w-full max-w-6xl px-4 py-8 sm:px-6">
      <ApplicationRegister
        applications={data.applications}
        participants={data.participants}
        clients={data.clients}
        assignees={data.assignees}
        meetings={data.meetings ?? []}
        exports={data.exports}
        statuses={data.statuses ?? APPLICATION_STATUSES}
        filters={data.filters ?? { q, status, assignee, cursor }}
        nextCursor={data.nextCursor}
        currentUserId={data.currentUserId}
        canCreate={data.canCreate}
        canExport={data.canExport}
        canAssign={data.canAssign ?? false}
        canManageAgenda={data.canManageAgenda ?? false}
      />
    </div>
  );
}

export default ApplicationsPage;
