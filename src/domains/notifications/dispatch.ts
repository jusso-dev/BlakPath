import { and, eq, inArray, isNotNull, isNull, lt } from 'drizzle-orm';
import {
  applicationAssignments,
  applications,
  clients,
  conflictDeclarations,
  evidenceRequests,
  membershipRoles,
  memberships,
  rolePermissions,
  teamMemberships,
} from '@/db/schema';
import { scopeFor } from '@/db/tenant-db';
import { isPermission } from '@/lib/permissions/catalog';
import { logger } from '@/lib/observability/logger';
import { createNotification } from './service';
import {
  isOverdueEvidenceRequest,
  planMeetingNotifications,
  planTaskAssignedNotification,
  planWorkflowNotifications,
  type CaseAudience,
  type MeetingChange,
  type PlannedNotification,
  type StaffMember,
  type WorkflowEvent,
  type WorkflowNotice,
} from './workflow';

/**
 * Deliver staff workflow notifications.
 *
 * Loads the tenant's active members (with their permission grants and email
 * preference) and the case's assignee and team, then records one in-app notice
 * per planned recipient. Email delivery stays inside `createNotification`, which
 * honours the same preference. A failure here is logged and swallowed: losing a
 * notice must not roll back the human act that caused it, and must not change
 * a fail-secure evidence outcome.
 *
 * Safe to call from a request (after the write commits) and from the worker.
 */

export interface NotifyWorkflowInput {
  readonly organisationId: string;
  readonly correlationId: string;
  readonly event: WorkflowNotice;
}

async function loadStaff(organisationId: string): Promise<StaffMember[]> {
  const scope = scopeFor(organisationId);
  const rows = await scope.db
    .select({
      userId: memberships.userId,
      permissionKey: rolePermissions.permissionKey,
      emailNotifications: memberships.emailNotifications,
    })
    .from(memberships)
    .innerJoin(membershipRoles, eq(membershipRoles.membershipId, memberships.id))
    .innerJoin(rolePermissions, eq(rolePermissions.roleId, membershipRoles.roleId))
    .where(
      and(
        eq(memberships.organisationId, organisationId),
        eq(memberships.status, 'active'),
      ),
    );

  const byUser = new Map<
    string,
    { permissions: Set<string>; emailNotifications: boolean }
  >();
  for (const row of rows) {
    const existing = byUser.get(row.userId) ?? {
      permissions: new Set<string>(),
      emailNotifications: row.emailNotifications,
    };
    if (isPermission(row.permissionKey)) existing.permissions.add(row.permissionKey);
    existing.emailNotifications = row.emailNotifications;
    byUser.set(row.userId, existing);
  }

  return [...byUser.entries()].map(([userId, value]) => ({
    userId,
    permissions: value.permissions,
    emailNotifications: value.emailNotifications,
  }));
}

interface LoadedCaseAudience {
  readonly audience: CaseAudience;
  readonly communicationsPaused: boolean;
}

async function loadCaseAudience(
  organisationId: string,
  applicationId: string,
): Promise<LoadedCaseAudience | null> {
  const scope = scopeFor(organisationId);
  const applicationRows = await scope.db
    .select({
      applicantUserId: applications.applicantUserId,
      clientId: applications.clientId,
      currentAssigneeUserId: applications.currentAssigneeUserId,
      communicationsPausedAt: applications.communicationsPausedAt,
    })
    .from(applications)
    .where(
      scope.where(
        applications.organisationId,
        eq(applications.id, applicationId),
        isNull(applications.deletedAt),
      ),
    )
    .limit(1);
  const application = applicationRows[0];
  if (!application) return null;
  if (application.communicationsPausedAt != null) {
    return {
      audience: {
        applicantUserId: application.applicantUserId,
        assigneeUserIds: [],
        teamMemberUserIds: [],
      },
      communicationsPaused: true,
    };
  }

  const assigneeRows = await scope.db
    .select({ userId: applicationAssignments.assigneeUserId })
    .from(applicationAssignments)
    .where(
      scope.where(
        applicationAssignments.organisationId,
        eq(applicationAssignments.applicationId, applicationId),
        eq(applicationAssignments.status, 'active'),
      ),
    );

  let teamMemberUserIds: string[] = [];
  if (application.clientId) {
    const teamRows = await scope.db
      .select({ userId: teamMemberships.userId })
      .from(clients)
      .innerJoin(
        teamMemberships,
        and(
          eq(teamMemberships.teamId, clients.assignedTeamId),
          eq(teamMemberships.organisationId, clients.organisationId),
        ),
      )
      .where(
        scope.where(
          clients.organisationId,
          eq(clients.id, application.clientId),
          isNull(clients.deletedAt),
        ),
      );
    teamMemberUserIds = [...new Set(teamRows.map((row) => row.userId))];
  }

  const assigneeUserIds = [
    ...new Set([
      ...assigneeRows.map((row) => row.userId),
      ...(application.currentAssigneeUserId ? [application.currentAssigneeUserId] : []),
    ]),
  ];

  return {
    audience: {
      applicantUserId: application.applicantUserId,
      assigneeUserIds,
      teamMemberUserIds,
    },
    communicationsPaused: false,
  };
}

async function loadConflictedUserIds(
  organisationId: string,
  applicationId: string,
): Promise<string[]> {
  const scope = scopeFor(organisationId);
  const rows = await scope.db
    .select({ userId: conflictDeclarations.declaredByUserId })
    .from(conflictDeclarations)
    .where(
      scope.where(
        conflictDeclarations.organisationId,
        eq(conflictDeclarations.applicationId, applicationId),
        inArray(conflictDeclarations.status, ['declared', 'recused']),
      ),
    );
  return [...new Set(rows.map((row) => row.userId))];
}

async function deliver(
  organisationId: string,
  correlationId: string,
  planned: readonly PlannedNotification[],
  dedupeKey?: (item: PlannedNotification) => string,
): Promise<number> {
  let sent = 0;
  for (const item of planned) {
    try {
      await createNotification(
        {
          organisationId,
          userId: item.userId,
          type: item.type,
          title: item.title,
          body: item.body,
          resourceType: item.resourceType,
          resourceId: item.resourceId,
          ...(dedupeKey ? { dedupeKey: dedupeKey(item) } : {}),
        },
        correlationId,
      );
      sent += 1;
    } catch (err) {
      logger.error(
        { err, organisationId, type: item.type },
        'failed to create workflow notification',
      );
    }
  }
  return sent;
}

/** Record in-app notices for one workflow event. Returns how many were stored. */
export async function notifyWorkflowEvent(input: NotifyWorkflowInput): Promise<number> {
  const { organisationId, correlationId, event } = input;
  try {
    const loaded = await loadCaseAudience(organisationId, event.applicationId);
    if (!loaded) return 0;
    if (loaded.communicationsPaused) {
      logger.debug(
        { organisationId, applicationId: event.applicationId, kind: event.kind },
        'workflow notification suppressed while case communications are paused',
      );
      return 0;
    }
    const staff = await loadStaff(organisationId);
    const resolved: WorkflowEvent =
      event.kind === 'vote_open'
        ? {
            ...event,
            conflictedUserIds: await loadConflictedUserIds(
              organisationId,
              event.applicationId,
            ),
          }
        : event;
    const planned = planWorkflowNotifications(resolved, staff, loaded.audience);
    return await deliver(organisationId, correlationId, planned);
  } catch (err) {
    logger.error(
      { err, organisationId, kind: event.kind },
      'workflow notification failed',
    );
    return 0;
  }
}

/**
 * Tell the committee about a cancelled or changed meeting. Returns how many were
 * told. Never throws: the change has already been made.
 */
export async function notifyMeetingChange(input: {
  readonly organisationId: string;
  readonly correlationId: string;
  readonly change: MeetingChange;
}): Promise<number> {
  const { organisationId, correlationId, change } = input;
  try {
    const planned = planMeetingNotifications(change, await loadStaff(organisationId));
    return await deliver(organisationId, correlationId, planned);
  } catch (err) {
    logger.error(
      { err, organisationId, kind: change.kind },
      'meeting notification failed',
    );
    return 0;
  }
}

/** Tell someone a task was given to them. Never throws: it is already theirs. */
export async function notifyTaskAssigned(input: {
  readonly organisationId: string;
  readonly correlationId: string;
  readonly taskId: string;
  readonly assigneeUserId: string;
}): Promise<number> {
  const { organisationId, correlationId, taskId, assigneeUserId } = input;
  try {
    const staff = await loadStaff(organisationId);
    const planned = planTaskAssignedNotification(taskId, assigneeUserId, staff);
    return await deliver(organisationId, correlationId, planned);
  } catch (err) {
    logger.error({ err, organisationId, taskId }, 'task notification failed');
    return 0;
  }
}

/**
 * Tell the requester and the current assignee, when they can still read the
 * case, that an evidence request is past its due date.
 *
 * Deliver first, then mark the request notified. Each notice carries the dedupe
 * key `evidence-overdue:<requestId>:<userId>`, so a sweep that crashes or fails
 * part-way re-runs without a second notice or email, and a request is only
 * marked once every planned recipient has their notice. (Marking first would
 * lose the notice for good if delivery then failed.)
 */
export async function processOverdueEvidenceSweep(input: {
  organisationId: string;
  correlationId: string;
  now?: Date;
}): Promise<{ notified: number }> {
  const { organisationId, correlationId } = input;
  const now = input.now ?? new Date();
  const scope = scopeFor(organisationId);

  const due = await scope.db
    .select({
      id: evidenceRequests.id,
      applicationId: evidenceRequests.applicationId,
      requestedByUserId: evidenceRequests.requestedByUserId,
      status: evidenceRequests.status,
      dueAt: evidenceRequests.dueAt,
      fulfilledAt: evidenceRequests.fulfilledAt,
      cancelledAt: evidenceRequests.cancelledAt,
      overdueNotifiedAt: evidenceRequests.overdueNotifiedAt,
    })
    .from(evidenceRequests)
    .innerJoin(
      applications,
      and(
        eq(applications.id, evidenceRequests.applicationId),
        eq(applications.organisationId, organisationId),
      ),
    )
    .where(
      and(
        eq(evidenceRequests.organisationId, organisationId),
        eq(evidenceRequests.status, 'open'),
        isNull(evidenceRequests.overdueNotifiedAt),
        isNull(evidenceRequests.fulfilledAt),
        isNull(evidenceRequests.cancelledAt),
        isNotNull(evidenceRequests.dueAt),
        lt(evidenceRequests.dueAt, now),
        isNull(applications.deletedAt),
        isNull(applications.communicationsPausedAt),
      ),
    )
    .limit(200);

  const pending = due.filter((request) => isOverdueEvidenceRequest(request, now));
  if (pending.length === 0) return { notified: 0 };

  const staff = await loadStaff(organisationId);
  const audiences = new Map<string, LoadedCaseAudience | null>();
  let notified = 0;

  for (const request of pending) {
    try {
      let loaded = audiences.get(request.applicationId);
      if (loaded === undefined) {
        loaded = await loadCaseAudience(organisationId, request.applicationId);
        audiences.set(request.applicationId, loaded);
      }

      if (loaded?.communicationsPaused) {
        logger.debug(
          { organisationId, applicationId: request.applicationId, requestId: request.id },
          'overdue evidence reminder suppressed while case communications are paused',
        );
        continue;
      }

      const planned = loaded
        ? planWorkflowNotifications(
            {
              kind: 'evidence_overdue',
              applicationId: request.applicationId,
              requestId: request.id,
              requestedByUserId: request.requestedByUserId,
            },
            staff,
            loaded.audience,
          )
        : [];
      const sent = await deliver(
        organisationId,
        correlationId,
        planned,
        (item) => `evidence-overdue:${request.id}:${item.userId}`,
      );
      // A failed recipient leaves the request unmarked for the next sweep.
      if (sent < planned.length) continue;

      const claimed = await scope.db
        .update(evidenceRequests)
        .set({ overdueNotifiedAt: now })
        .where(
          and(
            eq(evidenceRequests.organisationId, organisationId),
            eq(evidenceRequests.id, request.id),
            isNull(evidenceRequests.overdueNotifiedAt),
          ),
        )
        .returning({ id: evidenceRequests.id });
      if (claimed.length > 0) notified += sent;
    } catch (err) {
      logger.error(
        { err, organisationId, requestId: request.id },
        'overdue evidence notification failed',
      );
    }
  }

  return { notified };
}
