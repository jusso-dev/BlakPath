import { redirect } from 'next/navigation';
import {
  ApplicationRegister,
  type RegisterApplication,
  type RegisterAssignee,
  type RegisterClient,
  type RegisterExportRequest,
  type RegisterMeeting,
  type RegisterParticipant,
} from '@/components/applications/application-register';
import { ForbiddenNotice } from '@/components/errors/forbidden-notice';
import { APPLICATION_STATUSES } from '@/domains/applications/workflow';
import {
  listApplicationParticipants,
  listApplications,
  listRegisterAssignees,
} from '@/domains/applications';
import { listApplicationsSchema } from '@/domains/applications/schemas';
import { listMeetings } from '@/domains/meetings';
import { listExports, readStoredExportFilters } from '@/domains/reporting';
import { listActiveStaff, listClientOptions } from '@/domains/teams';
import {
  isTenantKeyUnavailable,
  TENANT_KEY_UNAVAILABLE_MESSAGE,
} from '@/lib/encryption/errors';
import { handlePageError } from '@/lib/http/page-errors';
import { withRequestTenant } from '@/lib/http/tenant-route';
import {
  APPLICANT_PORTAL_ROLE_SLUGS,
  isApplicantOnlyRoleSet,
} from '@/lib/permissions/roles';

function first(value: string | string[] | undefined): string {
  return (Array.isArray(value) ? value[0] : value) ?? '';
}

export default async function ApplicationsPage({
  searchParams,
}: {
  searchParams: Promise<Record<string, string | string[] | undefined>>;
}) {
  const params = await searchParams;
  const raw = {
    q: first(params.q),
    status: first(params.status),
    assignee: first(params.assignee),
    cursor: first(params.cursor),
  };
  const parsed = listApplicationsSchema.safeParse({
    limit: 25,
    q: raw.q || undefined,
    status: raw.status || undefined,
    assigneeUserId: raw.assignee || undefined,
    cursor: raw.cursor || undefined,
  });
  if (!parsed.success) redirect('/applications');

  let applications: RegisterApplication[] = [];
  let participants: RegisterParticipant[] = [];
  let clients: RegisterClient[] = [];
  let assignees: RegisterAssignee[] = [];
  let meetings: RegisterMeeting[] = [];
  let exports: RegisterExportRequest[] = [];
  let canCreate = false;
  let canExport = false;
  let canAssign = false;
  let canManageAgenda = false;
  let currentUserId = '';
  let nextCursor: string | null = null;
  let forbidden = false;
  let locked = false;

  try {
    const loaded = await withRequestTenant(async (ctx) => {
      const mayCreate = ctx.permissions.has('application:create');
      const hasApplicantRole = ctx.roles.some((slug) =>
        (APPLICANT_PORTAL_ROLE_SLUGS as readonly string[]).includes(slug),
      );
      const mayListParticipants =
        mayCreate &&
        !isApplicantOnlyRoleSet(ctx.roles) &&
        (!hasApplicantRole || ctx.permissions.has('application:update-intake')) &&
        (ctx.permissions.has('application:read-any') ||
          ctx.permissions.has('application:update-intake'));
      const mayExport = ctx.permissions.has('report:export');
      const mayAssign = ctx.permissions.has('application:assign');
      const mayManageAgenda = ctx.permissions.has('meeting:agenda-manage');
      const mayListAssignees = ctx.permissions.has('application:read-any');
      const mayListClients =
        ctx.permissions.has('client:read-any') ||
        ctx.permissions.has('client:read-assigned');
      const [
        listed,
        linkedApplicants,
        assigneeRows,
        exportRows,
        clientRows,
        meetingRows,
      ] = await Promise.all([
        listApplications(parsed.data),
        mayListParticipants ? listApplicationParticipants() : Promise.resolve([]),
        mayListAssignees
          ? listRegisterAssignees()
          : mayAssign
            ? listActiveStaff().then((rows) =>
                rows.map((r) => ({ userId: r.userId, name: r.name })),
              )
            : Promise.resolve([]),
        mayExport ? listExports() : Promise.resolve([]),
        mayCreate && mayListClients ? listClientOptions() : Promise.resolve([]),
        mayManageAgenda ? listMeetings() : Promise.resolve([]),
      ]);
      return {
        listed,
        linkedApplicants,
        assigneeRows,
        exportRows,
        clientRows,
        meetingRows,
        mayCreate,
        mayExport,
        mayAssign,
        mayManageAgenda,
        userId: ctx.userId,
      };
    });
    participants = loaded.linkedApplicants;
    assignees = loaded.assigneeRows;
    clients = loaded.clientRows.map((client) => ({
      id: client.id,
      displayName: client.displayName,
    }));
    meetings = loaded.meetingRows
      .filter((meeting) => meeting.status !== 'cancelled')
      .map((meeting) => ({
        id: meeting.id,
        title: meeting.title,
        scheduledStart: meeting.scheduledStart.toISOString(),
      }));
    canCreate = loaded.mayCreate;
    canExport = loaded.mayExport;
    canAssign = loaded.mayAssign;
    canManageAgenda = loaded.mayManageAgenda;
    currentUserId = loaded.userId;
    nextCursor = loaded.listed.nextCursor;
    applications = loaded.listed.items.map((application) => ({
      id: application.id,
      reference: application.reference,
      applicantName: application.applicantName,
      status: application.status,
      priority: application.priority,
      createdAt: application.createdAt.toISOString(),
    }));
    exports = loaded.exportRows
      .filter((row) => row.type === 'applications')
      .slice(0, 6)
      .map((row) => {
        let filters: {
          status?: string | undefined;
          from?: string | undefined;
          to?: string | undefined;
        } = {};
        try {
          filters = readStoredExportFilters(row.params);
        } catch {
          filters = {};
        }
        return {
          id: row.id,
          status: row.status,
          createdAt: row.createdAt.toISOString(),
          rowCount: row.rowCount,
          from: filters.from ?? null,
          to: filters.to ?? null,
          applicationStatus: filters.status ?? null,
        };
      });
  } catch (error) {
    if (isTenantKeyUnavailable(error)) {
      locked = true;
    } else {
      await handlePageError(error);
      forbidden = true;
    }
  }

  if (locked) {
    return (
      <p className="text-muted-foreground mx-auto w-full max-w-6xl px-4 py-8 sm:px-6">
        {TENANT_KEY_UNAVAILABLE_MESSAGE}
      </p>
    );
  }

  if (forbidden) {
    return (
      <ForbiddenNotice title="You do not have access to applications">
        <p>
          Your role in this organisation does not include the application register. If you
          need access, ask an organisation administrator.
        </p>
      </ForbiddenNotice>
    );
  }

  return (
    <div className="mx-auto w-full max-w-6xl px-4 py-8 sm:px-6">
      <ApplicationRegister
        applications={applications}
        participants={participants}
        clients={clients}
        assignees={assignees}
        meetings={meetings}
        exports={exports}
        statuses={APPLICATION_STATUSES}
        filters={{
          q: parsed.data.q ?? '',
          status: parsed.data.status ?? '',
          assignee: parsed.data.assigneeUserId ?? '',
          cursor: parsed.data.cursor ?? '',
        }}
        nextCursor={nextCursor}
        currentUserId={currentUserId}
        canCreate={canCreate}
        canExport={canExport}
        canAssign={canAssign}
        canManageAgenda={canManageAgenda}
      />
    </div>
  );
}
