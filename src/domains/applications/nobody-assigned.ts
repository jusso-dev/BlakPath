import { and, inArray, sql, type SQL } from 'drizzle-orm';
import { applications, clients, memberships, teamMemberships } from '@/db/schema';
import { ACTIVE_STATUSES } from './workflow';

/** Being worked on: past the applicant's own draft and not yet decided or ended. */
const OPEN_STATUSES = [...ACTIVE_STATUSES].filter((status) => status !== 'draft');

/**
 * Open cases with nobody to look after them: no assignee, or one who has left or
 * is suspended, and no active member in the person's team. A case keeps its
 * assignee when they leave, so that staff decide who takes it on.
 *
 * Every subquery is tied to the case's own organisation. The caller still scopes
 * the cases themselves.
 */
export function nobodyAssigned(): SQL | undefined {
  return and(
    inArray(applications.status, OPEN_STATUSES),
    sql`not exists (
      select 1 from ${memberships}
      where ${memberships.organisationId} = ${applications.organisationId}
        and ${memberships.userId} = ${applications.currentAssigneeUserId}
        and ${memberships.status} = 'active'
    )`,
    sql`not exists (
      select 1 from ${clients}
      inner join ${teamMemberships}
        on ${teamMemberships.organisationId} = ${clients.organisationId}
        and ${teamMemberships.teamId} = ${clients.assignedTeamId}
      inner join ${memberships}
        on ${memberships.organisationId} = ${teamMemberships.organisationId}
        and ${memberships.userId} = ${teamMemberships.userId}
        and ${memberships.status} = 'active'
      where ${clients.organisationId} = ${applications.organisationId}
        and ${clients.id} = ${applications.clientId}
        and ${clients.deletedAt} is null
    )`,
  );
}
