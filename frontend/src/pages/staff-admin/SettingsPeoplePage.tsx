import { useEffect, useMemo } from 'react';
import {
  TenantKeyUnavailable,
  type LockedKeyStatus,
} from '@/components/encryption/tenant-key-unavailable';
import { ForbiddenNotice } from '@/components/errors/forbidden-notice';
import { ServerErrorView } from '@/components/errors/server-error-view';
import { CustomRoleEditor } from '@/components/settings/custom-role-editor';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import {
  MemberManagement,
  type EmailSuppression,
  type MembershipInvitationView,
  type MemberView,
  type RoleView,
} from '@/components/tenancy/member-management';
import type { OrganisationRoleView } from '@/domains/roles/service';
import { usePageData, type ApiError } from '@/lib/api';

export interface MembershipInvitationDto {
  id: string;
  email: string;
  status: 'pending' | 'accepted' | 'revoked' | 'expired';
  roleId: string;
  roleName: string;
  expiresAt: string | Date;
  lastSentAt: string | Date;
  emailSuppression: EmailSuppression;
}

export interface SettingsPeoplePageData {
  members: MemberView[];
  roles: RoleView[];
  invitations: MembershipInvitationDto[];
  organisationRoles: OrganisationRoleView[];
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

function toDate(value: string | Date): Date {
  return value instanceof Date ? value : new Date(value);
}

export function SettingsPeoplePage() {
  useEffect(() => {
    document.title = 'People and access — BlakPath';
  }, []);

  const { data, loading, error, reload } = usePageData<SettingsPeoplePageData>(
    '/api/page-data/settings/people',
  );

  const invitations = useMemo<MembershipInvitationView[]>(() => {
    if (!data?.invitations) return [];
    return data.invitations.map((invitation) => ({
      ...invitation,
      expiresAt: toDate(invitation.expiresAt),
      lastSentAt: toDate(invitation.lastSentAt),
    }));
  }, [data?.invitations]);

  if (loading && !data) {
    return <PageSkeleton label="Loading people and access…" variant="list" />;
  }

  if (error?.kind === 'forbidden' || data?.denied) {
    return (
      <ForbiddenNotice title="You do not have access to staff settings">
        <p>Only organisation administrators can manage staff access.</p>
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
    <div className="mx-auto flex w-full max-w-6xl flex-col gap-10 px-4 py-8 sm:px-6">
      <MemberManagement
        members={data.members ?? []}
        roles={data.roles ?? []}
        invitations={invitations}
      />
      <CustomRoleEditor roles={data.organisationRoles ?? []} />
    </div>
  );
}

export default SettingsPeoplePage;
