import { useEffect } from 'react';
import {
  TenantKeyUnavailable,
  type LockedKeyStatus,
} from '@/components/encryption/tenant-key-unavailable';
import { ForbiddenNotice } from '@/components/errors/forbidden-notice';
import { ServerErrorView } from '@/components/errors/server-error-view';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import { TeamManagement } from '@/components/teams/team-management';
import type {
  GroupMemberView,
  GroupRow,
  StaffOption,
  TeamMemberView,
  TeamRow,
} from '@/domains/teams';
import { usePageData, type ApiError } from '@/lib/api';

export interface SettingsTeamsPageData {
  teams: Pick<TeamRow, 'id' | 'slug' | 'name'>[];
  groups: Pick<GroupRow, 'id' | 'slug' | 'name'>[];
  teamMembers: TeamMemberView[];
  groupMembers: GroupMemberView[];
  staff: StaffOption[];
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

export function SettingsTeamsPage() {
  useEffect(() => {
    document.title = 'Teams — BlakPath';
  }, []);

  const { data, loading, error, reload } = usePageData<SettingsTeamsPageData>(
    '/api/page-data/settings/teams',
  );

  if (loading && !data) {
    return <PageSkeleton label="Loading team settings…" variant="list" />;
  }

  if (error?.kind === 'forbidden' || data?.denied) {
    return (
      <ForbiddenNotice title="You do not have access to team settings">
        <p>Only organisation administrators can manage teams.</p>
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
    <div className="mx-auto w-full max-w-6xl px-4 py-8 sm:px-6">
      <TeamManagement
        initialTeams={data.teams ?? []}
        initialGroups={data.groups ?? []}
        teamMembers={data.teamMembers ?? []}
        groupMembers={data.groupMembers ?? []}
        staff={data.staff ?? []}
      />
    </div>
  );
}

export default SettingsTeamsPage;
