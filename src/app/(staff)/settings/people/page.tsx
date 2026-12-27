import { ForbiddenNotice } from '@/components/errors/forbidden-notice';
import { CustomRoleEditor } from '@/components/settings/custom-role-editor';
import {
  MemberManagement,
  type MembershipInvitationView,
  type MemberView,
  type RoleView,
} from '@/components/tenancy/member-management';
import {
  listAssignableRoles,
  listManagedMembers,
  listMembershipInvitations,
} from '@/domains/memberships';
import { listOrganisationRoles, type OrganisationRoleView } from '@/domains/roles';
import { handlePageError } from '@/lib/http/page-errors';
import { withRequestTenant } from '@/lib/http/tenant-route';

export default async function PeopleSettingsPage() {
  let members: MemberView[] = [];
  let roles: RoleView[] = [];
  let invitations: MembershipInvitationView[] = [];
  let organisationRoles: OrganisationRoleView[] = [];
  let denied = false;
  try {
    [members, roles, invitations, organisationRoles] = await withRequestTenant(async () =>
      Promise.all([
        listManagedMembers(),
        listAssignableRoles(),
        listMembershipInvitations(),
        listOrganisationRoles(),
      ]),
    );
  } catch (error) {
    await handlePageError(error);
    denied = true;
  }
  if (denied)
    return (
      <ForbiddenNotice title="You do not have access to staff settings">
        <p>Only organisation administrators can manage staff access.</p>
      </ForbiddenNotice>
    );
  return (
    <div className="mx-auto flex w-full max-w-6xl flex-col gap-10 px-4 py-8 sm:px-6">
      <MemberManagement members={members} roles={roles} invitations={invitations} />
      <CustomRoleEditor roles={organisationRoles} />
    </div>
  );
}
