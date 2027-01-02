import {
  and,
  asc,
  desc,
  eq,
  exists,
  inArray,
  isNull,
  or,
  sql,
  type SQL,
} from 'drizzle-orm';
import { uuidv7 } from 'uuidv7';
import type { Database } from '@/db/client';
import {
  beforeConditionalWrite,
  nextRowVersion,
  takeVersionText,
  versionedSelection,
  versionMatches,
} from '@/lib/concurrency/claim';
import { ConcurrencyConflictError } from '@/lib/concurrency/error';
import {
  applications,
  applicationAssignments,
  applicationNotes,
  applicationStatusHistory,
  clients,
  membershipRoles,
  organisations,
  memberships,
  roles,
  teamMemberships,
  users,
} from '@/db/schema';
import { currentScope } from '@/db/tenant-db';
import { expectRow } from '@/db/expect-row';
import { auditReason } from '@/domains/audit/hash';
import { recordAudit } from '@/domains/audit/service';
import { isActiveStaff } from '@/domains/memberships/staff';
import { requireTenantContext, type TenantContext } from '@/lib/tenancy/context';
import { ClientSafeError } from '@/lib/http/error-response';
import type { Permission } from '@/lib/permissions/catalog';
import {
  hasPermission,
  requireAny,
  requirePermission,
  subjectFromContext,
  type Subject,
} from '@/lib/permissions/check';
import { AuthorizationError } from '@/lib/permissions/errors';
import { notifyWorkflowEvent } from '@/domains/notifications/dispatch';
import { isPubliclyAcceptingApplications } from '@/domains/organisations/public-applications';
import { applicantMayActOnCase } from '@/lib/auth/landing';
import {
  APPLICANT_PORTAL_ROLE_SLUGS,
  isApplicantOnlyRoleSet,
} from '@/lib/permissions/roles';
import { applicationIntakeAuditMeta } from './audit-meta';
import { applicationSearchMac } from '@/lib/encryption/blind-index';
import {
  openApplicationRows,
  openNoteRows,
  sealApplicationFields,
  sealNoteBody,
} from '@/lib/encryption/tenant-fields';
import { decodeApplicationCursor, encodeApplicationCursor } from './cursor';
import { nobodyAssigned } from './nobody-assigned';
import { canReadApplication, readsAllApplications } from './policies';
import {
  addNoteSchema,
  assignApplicationSchema,
  bulkAssignApplicationsSchema,
  createApplicationSchema,
  listApplicationsSchema,
  pauseCommunicationsSchema,
  transitionApplicationSchema,
  updateIntakeSchema,
  type AddNoteInput,
  type AssignApplicationInput,
  type BulkAssignApplicationsInput,
  type CreateApplicationInput,
  type ListApplicationsInput,
  type PauseCommunicationsInput,
  type TransitionApplicationInput,
  type UpdateIntakeInput,
} from './schemas';
import {
  nextStatus,
  permissionsForAction,
  TRANSITIONS,
  type ApplicationAction,
  type ApplicationStatus,
  NOBODY_ASSIGNED,
  COMMITTEE_STATUSES,
  OPEN_STATUSES,
} from './workflow';

/**
 * Applications service — the tenant-scoped, permission-checked, audited write
 * and read path for application matters.
 *
 * Every function here follows the same shape:
 *   1. read the DB-verified TenantContext (never trust ids from input);
 *   2. gate on the relevant permission / read policy;
 *   3. act through a tenant scope so `organisation_id` is always applied;
 *   4. record an audit event on the tamper-evident trail.
 *
 * The workflow state machine (workflow.ts) is the single source of truth for
 * legal status transitions; this layer enforces WHO may act and records that
 * they did — it never makes a determination of Aboriginality.
 */

export type ApplicationRow = typeof applications.$inferSelect;
export type ApplicationAssignmentRow = typeof applicationAssignments.$inferSelect;
export type ApplicationNoteRow = typeof applicationNotes.$inferSelect;
export type ApplicationStatusHistoryRow = typeof applicationStatusHistory.$inferSelect;

/** Columns that may be patched on an application update. */
type ApplicationPatch = Partial<typeof applications.$inferInsert>;

/** The transaction handle drizzle passes to a `db.transaction(...)` callback. */
type DbTransaction = Parameters<Parameters<Database['transaction']>[0]>[0];
type DbExecutor = Database | DbTransaction;

/** A workflow write applied on a caller-supplied executor, before its audit. */
export interface AppliedApplicationTransition {
  readonly row: ApplicationRow;
  readonly from: ApplicationStatus;
  readonly to: ApplicationStatus;
  readonly note: string | null;
  /** The status-history row holding `note`; the audit reason points at it. */
  readonly statusHistoryId: string | null;
}

/** An application together with its active assignee ids (for read policy). */
export interface ApplicationDetail {
  readonly application: ApplicationRow;
  readonly assigneeUserIds: readonly string[];
}

/** Read model for the staff case workspace. */
export interface ApplicationCaseRecord extends ApplicationDetail {
  readonly assignments: readonly ApplicationAssignmentRow[];
  readonly statusHistory: readonly ApplicationStatusHistoryRow[];
  readonly notes: readonly ApplicationNoteRow[];
}

export interface ApplicationParticipant {
  readonly userId: string;
  readonly name: string;
  readonly email: string;
}

/** A staff member the register may offer in the assignee filter. */
export interface RegisterAssignee {
  readonly userId: string;
  readonly name: string;
}

export interface ApplicationListResult {
  readonly items: ApplicationRow[];
  readonly limit: number;
  readonly offset: number;
  readonly nextCursor: string | null;
}

export interface BulkAssignResult {
  readonly succeeded: readonly string[];
  readonly skipped: ReadonlyArray<{
    readonly id: string;
    readonly reason: 'unavailable';
  }>;
}

/** Raised when a tenant-scoped `externalReference` already exists on a live case. */
export class ExternalReferenceConflictError extends Error {
  readonly code = 'EXTERNAL_REFERENCE_CONFLICT' as const;

  constructor(cause?: unknown) {
    super('An application with this external reference already exists.', { cause });
    this.name = 'ExternalReferenceConflictError';
  }
}

function isExternalRefUniqueConstraintError(error: unknown): boolean {
  let current: unknown = error;
  for (let depth = 0; depth < 4 && current && typeof current === 'object'; depth += 1) {
    const record = current as {
      code?: unknown;
      constraint?: unknown;
      constraint_name?: unknown;
      cause?: unknown;
    };
    const constraint = record.constraint_name ?? record.constraint;
    if (
      record.code === '23505' &&
      constraint === 'applications_org_external_ref_unique'
    ) {
      return true;
    }
    current = record.cause;
  }
  return false;
}

/** Build a human-friendly per-organisation reference from a fresh id. */
function makeReference(id: string): string {
  // Year is presentational only; uniqueness is guaranteed by the id tail and
  // the (organisation_id, reference_bidx) unique index.
  const year = new Date().getUTCFullYear();
  const tail = id.replace(/-/g, '').slice(-6).toUpperCase();
  return `APP-${year}-${tail}`;
}

/** Predicate: application row, within tenant scope and not soft-deleted. */
function liveApplication(where: SQL): SQL {
  return and(where, isNull(applications.deletedAt)) as SQL;
}

const APPLICATION_UUID_PATTERN =
  /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

/**
 * Load a single application within scope plus the exact `version` text a
 * conditional update must match, or return null. One statement so status and
 * version cannot diverge between queries.
 */
async function loadApplicationClaimOn(
  executor: DbExecutor,
  id: string,
): Promise<{ row: ApplicationRow; versionText: string } | null> {
  if (!APPLICATION_UUID_PATTERN.test(id)) return null;
  const scope = currentScope();
  const rows = await executor
    .select(versionedSelection(applications))
    .from(applications)
    .where(
      liveApplication(scope.where(applications.organisationId, eq(applications.id, id))),
    )
    .limit(1);
  const owned = scope.assertOwned(rows[0]);
  if (!owned) return null;
  const split = takeVersionText(owned);
  if (!split) return null;
  const [opened] = await openApplicationRows(scope.organisationId, [
    split.record as ApplicationRow,
  ]);
  return opened ? { row: opened, versionText: split.versionText } : null;
}

/** Load a single application within scope, or return null. */
async function loadApplication(id: string): Promise<ApplicationRow | null> {
  const loaded = await loadApplicationClaimOn(currentScope().db, id);
  return loaded?.row ?? null;
}

/** Load the user ids with an ACTIVE assignment on an application. */
async function activeAssigneeIdsOn(
  executor: DbExecutor,
  applicationId: string,
): Promise<string[]> {
  const scope = currentScope();
  const rows = await executor
    .select({ assigneeUserId: applicationAssignments.assigneeUserId })
    .from(applicationAssignments)
    .where(
      scope.where(
        applicationAssignments.organisationId,
        eq(applicationAssignments.applicationId, applicationId),
        eq(applicationAssignments.status, 'active'),
      ),
    );
  return rows.map((r) => r.assigneeUserId);
}

async function activeAssigneeIds(applicationId: string): Promise<string[]> {
  return activeAssigneeIdsOn(currentScope().db, applicationId);
}

/** Client must already belong to the active tenant. Returns the owned id. */
async function resolveClientId(clientId: string): Promise<string> {
  const scope = currentScope();
  const [client] = await scope.db
    .select({ id: clients.id })
    .from(clients)
    .where(
      scope.where(
        clients.organisationId,
        eq(clients.id, clientId),
        isNull(clients.deletedAt),
      ),
    )
    .limit(1);
  if (!client) throw new AuthorizationError('POLICY_DENIED');
  return client.id;
}

/** Assignee must be an active member of the active tenant. */
async function assertActiveAssignee(userId: string): Promise<void> {
  const scope = currentScope();
  const [member] = await scope.db
    .select({ id: memberships.id })
    .from(memberships)
    .where(
      scope.where(
        memberships.organisationId,
        eq(memberships.userId, userId),
        eq(memberships.status, 'active'),
      ),
    )
    .limit(1);
  if (!member) throw new AuthorizationError('POLICY_DENIED');
}

/** Load user ids in the team owning the application's client, if any. */
async function clientTeamMemberIdsOn(
  executor: DbExecutor,
  clientId: string | null,
): Promise<string[]> {
  if (!clientId) return [];
  const scope = currentScope();
  const rows = await executor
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
        eq(clients.id, clientId),
        isNull(clients.deletedAt),
      ),
    );
  return [...new Set(rows.map((r) => r.userId))];
}

async function clientTeamMemberIds(application: ApplicationRow): Promise<string[]> {
  return clientTeamMemberIdsOn(currentScope().db, application.clientId);
}

/**
 * Non-PII check: may `subject` access this application under the contextual
 * read policy (read-any, read-own, active assignment, or client team)?
 * Actors with `application:read-any` short-circuit with zero extra queries.
 */
async function canAccessApplicationOn(
  executor: DbExecutor,
  subject: Subject,
  application: {
    id: string;
    applicantUserId: string | null;
    clientId: string | null;
  },
): Promise<boolean> {
  if (readsAllApplications(subject)) return true;
  if (
    hasPermission(subject, 'application:read-own') &&
    application.applicantUserId === subject.userId
  ) {
    return true;
  }
  if (!hasPermission(subject, 'application:read-assigned')) return false;
  const [assigneeUserIds, teamMemberUserIds] = await Promise.all([
    activeAssigneeIdsOn(executor, application.id),
    clientTeamMemberIdsOn(executor, application.clientId),
  ]);
  return canReadApplication(subject, {
    applicantUserId: application.applicantUserId,
    assigneeUserIds,
    teamMemberUserIds,
  });
}

/**
 * Verify that an application exists in the active tenant and the caller may
 * access it under the application read policy, without decrypting applicant
 * PII or logging a `viewed` event. Throws a non-leaking `POLICY_DENIED`.
 */
export async function assertCanAccessApplication(id: string): Promise<void> {
  const ctx = requireTenantContext();
  const subject = subjectFromContext(ctx);
  if (!APPLICATION_UUID_PATTERN.test(id)) {
    throw new AuthorizationError('POLICY_DENIED');
  }
  const scope = currentScope();
  const rows = await scope.db
    .select({
      id: applications.id,
      organisationId: applications.organisationId,
      applicantUserId: applications.applicantUserId,
      clientId: applications.clientId,
    })
    .from(applications)
    .where(
      liveApplication(scope.where(applications.organisationId, eq(applications.id, id))),
    )
    .limit(1);
  const owned = scope.assertOwned(rows[0]);
  if (!owned || !(await canAccessApplicationOn(scope.db, subject, owned))) {
    throw new AuthorizationError('POLICY_DENIED');
  }
}

/**
 * Fetch an application the actor is permitted to read. Throws a non-leaking
 * {@link AuthorizationError} when it does not exist OR the actor may not read
 * it — the two cases are deliberately indistinguishable to the caller.
 */
export async function getApplication(id: string): Promise<ApplicationDetail> {
  const ctx = requireTenantContext();
  const subject = subjectFromContext(ctx);

  const application = await loadApplication(id);
  const assigneeUserIds = application ? await activeAssigneeIds(id) : [];
  const teamMemberUserIds = application ? await clientTeamMemberIds(application) : [];

  const readable =
    application !== null &&
    canReadApplication(subject, {
      applicantUserId: application.applicantUserId,
      assigneeUserIds,
      teamMemberUserIds,
    });

  if (!application || !readable) {
    await recordAudit({
      action: 'application.viewed',
      resourceType: 'application',
      resourceId: id,
      result: 'denied',
      reason: 'application.not_readable',
    });
    // Same error whether missing or forbidden — never reveal which.
    throw new AuthorizationError('POLICY_DENIED');
  }

  await recordAudit({
    action: 'application.viewed',
    resourceType: 'application',
    resourceId: id,
    result: 'success',
  });

  return { application, assigneeUserIds };
}

/** Load the auditable case history after applying the normal application read policy. */
export async function getApplicationCaseRecord(
  id: string,
): Promise<ApplicationCaseRecord> {
  const detail = await getApplication(id);
  const scope = currentScope();
  const [assignments, statusHistory, notes] = await Promise.all([
    scope.db
      .select()
      .from(applicationAssignments)
      .where(
        scope.where(
          applicationAssignments.organisationId,
          eq(applicationAssignments.applicationId, id),
        ),
      )
      .orderBy(desc(applicationAssignments.assignedAt)),
    scope.db
      .select()
      .from(applicationStatusHistory)
      .where(
        scope.where(
          applicationStatusHistory.organisationId,
          eq(applicationStatusHistory.applicationId, id),
        ),
      )
      .orderBy(desc(applicationStatusHistory.createdAt)),
    scope.db
      .select()
      .from(applicationNotes)
      .where(
        scope.where(
          applicationNotes.organisationId,
          eq(applicationNotes.applicationId, id),
          isNull(applicationNotes.deletedAt),
        ),
      )
      .orderBy(desc(applicationNotes.createdAt)),
  ]);

  return {
    ...detail,
    assignments,
    statusHistory,
    notes: await openNoteRows(scope.organisationId, notes),
  };
}

/** List active applicant-role accounts that intake staff may link to a new case. */
export async function listApplicationParticipants(): Promise<ApplicationParticipant[]> {
  const ctx = requireTenantContext();
  const subject = subjectFromContext(ctx);
  requirePermission(subject, 'application:create');
  const hasApplicantRole = ctx.roles.some((slug) =>
    (APPLICANT_PORTAL_ROLE_SLUGS as readonly string[]).includes(slug),
  );
  if (
    isApplicantOnlyRoleSet(ctx.roles) ||
    (hasApplicantRole && !hasPermission(subject, 'application:update-intake'))
  ) {
    throw new AuthorizationError('POLICY_DENIED');
  }
  requireAny(subject, ['application:read-any', 'application:update-intake']);
  const scope = currentScope();
  return scope.db
    .selectDistinct({ userId: users.id, name: users.name, email: users.email })
    .from(memberships)
    .innerJoin(users, eq(users.id, memberships.userId))
    .innerJoin(membershipRoles, eq(membershipRoles.membershipId, memberships.id))
    .innerJoin(roles, eq(roles.id, membershipRoles.roleId))
    .where(
      scope.where(
        memberships.organisationId,
        eq(memberships.status, 'active'),
        eq(roles.slug, 'applicant'),
      ),
    )
    .orderBy(users.name);
}

/** Active staff the register can filter by. Requires `application:read-any`. */
export async function listRegisterAssignees(): Promise<RegisterAssignee[]> {
  const ctx = requireTenantContext();
  requirePermission(subjectFromContext(ctx), 'application:read-any');
  const scope = currentScope();
  return scope.db
    .select({ userId: users.id, name: users.name })
    .from(memberships)
    .innerJoin(users, eq(users.id, memberships.userId))
    .where(scope.where(memberships.organisationId, isActiveStaff()))
    .orderBy(users.name);
}

/** Create a new application in `draft`. Requires `application:create`. */
export async function createApplication(
  rawInput: CreateApplicationInput,
): Promise<ApplicationRow> {
  const ctx = requireTenantContext();
  requirePermission(subjectFromContext(ctx), 'application:create');

  const input = createApplicationSchema.parse(rawInput);
  const scope = currentScope();

  const applicantOnly = isApplicantOnlyRoleSet(ctx.roles);

  // Applicant accounts can start a matter only when the organisation has
  // opened public applications. Staff intake is unchanged when the flag is off.
  if (applicantOnly) {
    const [org] = await scope.db
      .select({
        status: organisations.status,
        publicApplicationsOpen: organisations.publicApplicationsOpen,
      })
      .from(organisations)
      .where(eq(organisations.id, scope.organisationId))
      .limit(1);
    if (!org || !isPubliclyAcceptingApplications(org)) {
      await recordAudit({
        action: 'application.created',
        resourceType: 'application',
        result: 'denied',
        reason: 'application.public_intake_closed',
      });
      throw new AuthorizationError('POLICY_DENIED');
    }
  }

  // Optional client and applicant user links must belong to this tenant, else
  // the matter could attach to another tenant's person record. Applicants
  // cannot attach a client or name a different person as the applicant.
  const clientId =
    !applicantOnly && input.clientId ? await resolveClientId(input.clientId) : null;
  if (!applicantOnly && input.applicantUserId && input.applicantUserId !== ctx.userId) {
    await assertActiveAssignee(input.applicantUserId);
  }

  const id = uuidv7();
  const reference = makeReference(id);
  const sealed = await sealApplicationFields(scope.organisationId, id, {
    applicantName: input.applicantName,
    intake: input.intake ?? null,
    reference,
  });
  const applicantName = sealed.applicantName;
  const referenceBidx = sealed.referenceBidx;
  const applicantNameBidx = sealed.applicantNameBidx;
  const applicantNameTokenBidx = sealed.applicantNameTokenBidx;
  if (!applicantName || !referenceBidx || !applicantNameBidx || !applicantNameTokenBidx) {
    throw new Error('Applicant fields were not sealed');
  }

  let stored: ApplicationRow;
  try {
    stored = await scope.db.transaction(async (tx) => {
      const inserted = await tx
        .insert(applications)
        .values(
          scope.insertValues({
            id,
            reference,
            externalReference: applicantOnly ? null : (input.externalReference ?? null),
            applicantName,
            applicantUserId: applicantOnly ? ctx.userId : (input.applicantUserId ?? null),
            clientId,
            priority: applicantOnly ? 'normal' : input.priority,
            intake: sealed.intake ?? null,
            referenceBidx,
            applicantNameBidx,
            applicantNameTokenBidx,
            createdByUserId: ctx.userId,
            status: 'draft',
          }),
        )
        .returning();
      const created = expectRow(inserted[0], 'application');

      await tx.insert(applicationStatusHistory).values(
        scope.insertValues({
          applicationId: id,
          fromStatus: null,
          toStatus: 'draft',
          action: 'create',
          actorUserId: ctx.userId,
        }),
      );

      await recordAudit(
        {
          action: 'application.created',
          resourceType: 'application',
          resourceId: id,
          result: 'success',
          after: {
            data: { reference, status: 'draft', priority: created.priority, clientId },
            allow: ['reference', 'status', 'priority', 'clientId'],
          },
        },
        tx,
      );
      return created;
    });
  } catch (error) {
    if (isExternalRefUniqueConstraintError(error)) {
      throw new ExternalReferenceConflictError(error);
    }
    throw error;
  }
  const [row] = await openApplicationRows(scope.organisationId, [stored]);
  return expectRow(row, 'application');
}

const INTAKE_CHANGED =
  'Someone else changed this case while you were editing. Refresh and try again.';

/**
 * Update intake details. Requires `application:update-intake`. Refused when a
 * field in `expected` has changed since the person read it, so an old page cannot
 * put back a value someone else has corrected.
 */
export async function updateIntake(
  id: string,
  rawInput: UpdateIntakeInput,
): Promise<ApplicationRow> {
  const ctx = requireTenantContext();
  const subject = subjectFromContext(ctx);
  requirePermission(subject, 'application:update-intake');

  const input = updateIntakeSchema.parse(rawInput);
  const scope = currentScope();
  const loaded = await loadApplicationClaimOn(scope.db, id);
  if (!loaded) throw new AuthorizationError('POLICY_DENIED');
  const existing = loaded.row;
  if (!(await canAccessApplicationOn(scope.db, subject, existing))) {
    throw new AuthorizationError('POLICY_DENIED');
  }
  const { expected = {} } = input;
  if (
    (expected.applicantName !== undefined &&
      expected.applicantName !== existing.applicantName) ||
    (expected.priority !== undefined && expected.priority !== existing.priority) ||
    (expected.clientId !== undefined && expected.clientId !== existing.clientId)
  ) {
    throw new ConcurrencyConflictError(INTAKE_CHANGED);
  }

  const sealed = await sealApplicationFields(scope.organisationId, id, {
    ...(input.applicantName !== undefined ? { applicantName: input.applicantName } : {}),
    ...(input.intake !== undefined ? { intake: input.intake } : {}),
  });
  const patch: ApplicationPatch = {};
  if (input.applicantName !== undefined) {
    const applicantName = sealed.applicantName;
    const applicantNameBidx = sealed.applicantNameBidx;
    const applicantNameTokenBidx = sealed.applicantNameTokenBidx;
    if (!applicantName || !applicantNameBidx || !applicantNameTokenBidx) {
      throw new Error('Applicant name was not sealed');
    }
    patch.applicantName = applicantName;
    patch.applicantNameBidx = applicantNameBidx;
    patch.applicantNameTokenBidx = applicantNameTokenBidx;
  }
  if (input.priority !== undefined) patch.priority = input.priority;
  if (input.intake !== undefined) patch.intake = sealed.intake ?? null;
  if (input.clientId !== undefined) {
    patch.clientId = await resolveClientId(input.clientId);
  }

  const changed: string[] = [];
  if (
    input.applicantName !== undefined &&
    input.applicantName !== existing.applicantName
  ) {
    changed.push('applicantName');
  }
  if (input.priority !== undefined && input.priority !== existing.priority) {
    changed.push('priority');
  }
  if (input.intake !== undefined) changed.push('intake');
  if (input.clientId !== undefined && patch.clientId !== existing.clientId) {
    changed.push('clientId');
  }

  await beforeConditionalWrite();
  const stored = await scope.db.transaction(async (tx) => {
    const updated = await tx
      .update(applications)
      .set({ ...patch, version: nextRowVersion() })
      .where(
        liveApplication(
          scope.where(
            applications.organisationId,
            eq(applications.id, id),
            versionMatches(applications.version, loaded.versionText),
          ),
        ),
      )
      .returning();
    const saved = updated[0];
    if (!saved) throw new ConcurrencyConflictError(INTAKE_CHANGED);

    const intakeAudit = applicationIntakeAuditMeta({
      beforePriority: existing.priority,
      afterPriority: saved.priority,
      changed,
    });

    await recordAudit(
      {
        action: 'application.updated',
        resourceType: 'application',
        resourceId: id,
        result: 'success',
        before: intakeAudit.before,
        after: intakeAudit.after,
      },
      tx,
    );
    return saved;
  });
  const [row] = await openApplicationRows(scope.organisationId, [stored]);
  return expectRow(row, 'application');
}

/** Assign (or reassign) an application to a worker. Requires `application:assign`. */
export async function assignApplication(
  id: string,
  rawInput: AssignApplicationInput,
): Promise<ApplicationAssignmentRow> {
  const ctx = requireTenantContext();
  requirePermission(subjectFromContext(ctx), 'application:assign');

  const input = assignApplicationSchema.parse(rawInput);
  const existing = await loadApplication(id);
  if (!existing) throw new AuthorizationError('POLICY_DENIED');
  await assertActiveAssignee(input.assigneeUserId);

  const scope = currentScope();

  const assignment = await scope.db.transaction(async (tx) => {
    // Serialize concurrent assignments on the application row so READ COMMITTED
    // callers cannot leave two active assignment rows for the same case.
    const locked = await tx
      .select({ id: applications.id })
      .from(applications)
      .where(
        liveApplication(
          scope.where(applications.organisationId, eq(applications.id, id)),
        ),
      )
      .for('update');
    if (locked.length === 0) throw new AuthorizationError('POLICY_DENIED');

    // Release any current active assignments — history is preserved, not edited.
    const released = await tx
      .update(applicationAssignments)
      .set({ status: 'released', releasedAt: new Date() })
      .where(
        and(
          eq(applicationAssignments.organisationId, scope.organisationId),
          eq(applicationAssignments.applicationId, id),
          eq(applicationAssignments.status, 'active'),
        ),
      )
      .returning({ id: applicationAssignments.id });
    const isReassignment = released.length > 0;

    const insertedAssignment = await tx
      .insert(applicationAssignments)
      .values(
        scope.insertValues({
          applicationId: id,
          assigneeUserId: input.assigneeUserId,
          assignedByUserId: ctx.userId,
          roleContext: input.roleContext ?? null,
          status: 'active',
        }),
      )
      .returning();
    const assignment = expectRow(insertedAssignment[0], 'assignment');

    await tx
      .update(applications)
      .set({ currentAssigneeUserId: input.assigneeUserId })
      .where(
        and(
          eq(applications.organisationId, scope.organisationId),
          eq(applications.id, id),
        ),
      );

    await recordAudit(
      {
        action: isReassignment ? 'assignment.reassigned' : 'assignment.assigned',
        resourceType: 'assignment',
        resourceId: assignment.id,
        result: 'success',
        after: {
          data: { applicationId: id, assigneeUserId: input.assigneeUserId },
          allow: ['applicationId', 'assigneeUserId'],
        },
      },
      tx,
    );

    return assignment;
  });

  await notifyWorkflowEvent({
    organisationId: ctx.organisationId,
    correlationId: ctx.correlationId,
    event: {
      kind: 'assignment',
      applicationId: id,
      assigneeUserId: input.assigneeUserId,
      actorUserId: ctx.userId,
    },
  });

  return assignment;
}

/**
 * Bulk-assign (or reassign) up to 50 applications to one active organisation
 * worker. Administrative batch helper only — never decides or transitions cases.
 * Each assigned case receives its own assignment row and audit entry.
 */
export async function bulkAssignApplications(
  rawInput: BulkAssignApplicationsInput,
): Promise<BulkAssignResult> {
  const ctx = requireTenantContext();
  requirePermission(subjectFromContext(ctx), 'application:assign');

  const input = bulkAssignApplicationsSchema.parse(rawInput);
  await assertActiveAssignee(input.assigneeUserId);

  const uniqueIds = [...new Set(input.applicationIds)];
  const scope = currentScope();

  const { foundIds, skipped } = await scope.db.transaction(async (tx) => {
    // Lock target applications in deterministic id order to serialize
    // concurrent assignments without deadlocking overlapping batches.
    const lockedRows = await tx
      .select({ id: applications.id, organisationId: applications.organisationId })
      .from(applications)
      .where(
        liveApplication(
          scope.where(applications.organisationId, inArray(applications.id, uniqueIds)),
        ),
      )
      .orderBy(asc(applications.id))
      .for('update');
    const foundSet = new Set<string>();
    for (const row of lockedRows) {
      const owned = scope.assertOwned(row);
      if (owned) foundSet.add(owned.id);
    }

    const foundIds = uniqueIds.filter((id) => foundSet.has(id));
    const skipped = uniqueIds
      .filter((id) => !foundSet.has(id))
      .map((id) => ({ id, reason: 'unavailable' as const }));

    if (foundIds.length === 0) {
      return { foundIds, skipped };
    }

    const released = await tx
      .update(applicationAssignments)
      .set({ status: 'released', releasedAt: new Date() })
      .where(
        and(
          eq(applicationAssignments.organisationId, scope.organisationId),
          inArray(applicationAssignments.applicationId, foundIds),
          eq(applicationAssignments.status, 'active'),
        ),
      )
      .returning({ applicationId: applicationAssignments.applicationId });
    const priorSet = new Set(released.map((row) => row.applicationId));

    const insertedAssignments = await tx
      .insert(applicationAssignments)
      .values(
        foundIds.map((applicationId) =>
          scope.insertValues({
            applicationId,
            assigneeUserId: input.assigneeUserId,
            assignedByUserId: ctx.userId,
            roleContext: input.roleContext ?? null,
            status: 'active' as const,
          }),
        ),
      )
      .returning();

    await tx
      .update(applications)
      .set({ currentAssigneeUserId: input.assigneeUserId })
      .where(
        and(
          eq(applications.organisationId, scope.organisationId),
          inArray(applications.id, foundIds),
        ),
      );

    for (const assignment of insertedAssignments) {
      const isReassignment = priorSet.has(assignment.applicationId);
      await recordAudit(
        {
          action: isReassignment ? 'assignment.reassigned' : 'assignment.assigned',
          resourceType: 'assignment',
          resourceId: assignment.id,
          result: 'success',
          after: {
            data: {
              applicationId: assignment.applicationId,
              assigneeUserId: input.assigneeUserId,
            },
            allow: ['applicationId', 'assigneeUserId'],
          },
        },
        tx,
      );
    }

    return { foundIds, skipped };
  });

  for (const applicationId of foundIds) {
    await notifyWorkflowEvent({
      organisationId: ctx.organisationId,
      correlationId: ctx.correlationId,
      event: {
        kind: 'assignment',
        applicationId,
        assigneeUserId: input.assigneeUserId,
        actorUserId: ctx.userId,
      },
    });
  }

  return { succeeded: foundIds, skipped };
}

/** An applicant-only actor tried to move a matter they are not named on. */
class ApplicantNotOwnerError extends AuthorizationError {
  constructor() {
    super('POLICY_DENIED');
  }
}

/**
 * Write a workflow transition on `executor` without auditing.
 *
 * Callers that already hold a transaction (finalising a decision) pass that
 * transaction so the case move commits or rolls back with their own write.
 * Throws {@link ApplicationWorkflowError} when the move is illegal from the
 * status read inside this call.
 */
const OWN_ONLY_TRANSITION_PERMISSIONS: ReadonlySet<Permission> = new Set([
  'application:read-own',
  'evidence:upload-own',
]);

/**
 * Transition permissions that authorise organisation-wide committee or
 * records lifecycle actions rather than case-assigned officer work.
 */
const ORG_WIDE_TRANSITION_PERMISSIONS: ReadonlySet<Permission> = new Set([
  'meeting:agenda-manage',
  'meeting:create',
  'decision:finalise',
  'retention:manage',
]);

export async function applyApplicationTransition(
  executor: DbExecutor,
  id: string,
  action: ApplicationAction,
  rawInput: TransitionApplicationInput = {},
): Promise<AppliedApplicationTransition> {
  const ctx = requireTenantContext();
  const subject: Subject = subjectFromContext(ctx);
  const allowedPermissions = permissionsForAction(action);
  requireAny(subject, allowedPermissions);

  const input = transitionApplicationSchema.parse(rawInput);
  const loaded = await loadApplicationClaimOn(executor, id);
  if (!loaded) throw new AuthorizationError('POLICY_DENIED');
  const existing = loaded.row;

  // Applicant-only accounts, and mixed staff+applicant accounts acting only
  // under an own-case permission (or applicant-granted application:create),
  // cannot move someone else's matter. The caller audits the refusal after
  // rollback.
  const hasApplicantRole = ctx.roles.some((slug) =>
    (APPLICANT_PORTAL_ROLE_SLUGS as readonly string[]).includes(slug),
  );
  const hasStaffActionPermission = allowedPermissions.some((perm) => {
    if (OWN_ONLY_TRANSITION_PERMISSIONS.has(perm)) return false;
    if (
      perm === 'application:create' &&
      hasApplicantRole &&
      !hasPermission(subject, 'application:update-intake')
    ) {
      return false;
    }
    return hasPermission(subject, perm);
  });
  const hasOrgWideActionPermission = allowedPermissions.some(
    (perm) => ORG_WIDE_TRANSITION_PERMISSIONS.has(perm) && hasPermission(subject, perm),
  );
  if (
    !applicantMayActOnCase(ctx.roles, ctx.userId, existing.applicantUserId) ||
    (!hasStaffActionPermission && existing.applicantUserId !== ctx.userId)
  ) {
    throw new ApplicantNotOwnerError();
  }
  if (
    hasStaffActionPermission &&
    !hasOrgWideActionPermission &&
    !(await canAccessApplicationOn(executor, subject, existing))
  ) {
    throw new AuthorizationError('POLICY_DENIED');
  }

  const from = existing.status as ApplicationStatus;
  const to = nextStatus(action, from);

  const scope = currentScope();
  const now = new Date();
  const patch: ApplicationPatch = { status: to };
  if (action === 'submit') patch.submittedAt = now;
  if (action === 'record_decision') patch.decidedAt = now;
  if (action === 'withdraw') {
    patch.withdrawnAt = now;
    patch.withdrawnReason = input.note ?? null;
  }
  if (action === 'close') patch.closedAt = now;

  const note = input.note ?? null;
  // Both racers pass the in-memory check. Only the update whose status and
  // version still match the read may write; the loser throws and rolls back
  // the caller's transaction, so status history cannot gain a second row for
  // the same move.
  await beforeConditionalWrite();
  const updated = await executor
    .update(applications)
    .set({ ...patch, version: nextRowVersion() })
    .where(
      scope.where(
        applications.organisationId,
        eq(applications.id, id),
        eq(applications.status, from),
        versionMatches(applications.version, loaded.versionText),
      ),
    )
    .returning();
  if (updated.length === 0) {
    throw new ConcurrencyConflictError(
      'This application changed while you were working. Refresh and try again.',
    );
  }

  const history = await executor
    .insert(applicationStatusHistory)
    .values(
      scope.insertValues({
        applicationId: id,
        fromStatus: from,
        toStatus: to,
        action,
        actorUserId: ctx.userId,
        note,
      }),
    )
    .returning({ id: applicationStatusHistory.id });
  const statusHistoryId = history[0]?.id ?? null;

  return { row: expectRow(updated[0], 'application'), from, to, note, statusHistoryId };
}

/** Audit a transition inside the transaction that wrote it. */
export async function recordApplicationTransitionAudit(
  action: ApplicationAction,
  applied: AppliedApplicationTransition,
  tx: DbTransaction,
): Promise<void> {
  // The note text stays on application_status_history (mutable). The trail
  // records the code and, when a note was written, that row's id.
  const reason =
    applied.note && applied.statusHistoryId
      ? auditReason('application.transition_note', applied.statusHistoryId)
      : null;

  await recordAudit(
    {
      action: TRANSITIONS[action].audit,
      resourceType: 'application',
      resourceId: applied.row.id,
      result: 'success',
      reason,
      before: { data: { status: applied.from }, allow: ['status'] },
      after: {
        data: {
          status: applied.to,
          action,
          ...(applied.statusHistoryId
            ? { statusHistoryId: applied.statusHistoryId }
            : {}),
        },
        allow: ['status', 'action', 'statusHistoryId'],
      },
    },
    tx,
  );
}

/**
 * Apply a workflow transition. The action is authorised by ANY of the
 * permissions the workflow declares for it, and the move must be legal from the
 * application's current status (else the workflow throws).
 */
export async function transitionApplication(
  id: string,
  action: ApplicationAction,
  rawInput: TransitionApplicationInput = {},
): Promise<ApplicationRow> {
  let applied: AppliedApplicationTransition;
  try {
    applied = await currentScope().db.transaction(async (tx) => {
      const result = await applyApplicationTransition(tx, id, action, rawInput);
      await recordApplicationTransitionAudit(action, result, tx);
      return result;
    });
  } catch (error) {
    if (!(error instanceof ApplicantNotOwnerError)) throw error;
    await recordAudit({
      action: TRANSITIONS[action].audit,
      resourceType: 'application',
      resourceId: id,
      result: 'denied',
      reason: 'application.applicant_not_owner',
    });
    throw error;
  }
  if (applied.to === 'in_review') {
    const ctx = requireTenantContext();
    await notifyWorkflowEvent({
      organisationId: ctx.organisationId,
      correlationId: ctx.correlationId,
      event: {
        kind: 'review_needed',
        applicationId: id,
        actorUserId: ctx.userId,
      },
    });
  }
  const [opened] = await openApplicationRows(applied.row.organisationId, [applied.row]);
  return expectRow(opened, 'application');
}

/**
 * The cases the actor may read. Mirrors `canReadApplication` in `policies.ts`:
 * every ground requires its corresponding permission (`application:read-any`,
 * `application:read-assigned`, or `application:read-own`). Actors holding none
 * of those permissions receive no rows and trigger no decryption.
 */
function readableByActor(): SQL | undefined {
  const ctx = requireTenantContext();
  const subject = subjectFromContext(ctx);
  const scope = currentScope();
  if (isApplicantOnlyRoleSet(ctx.roles)) {
    return hasPermission(subject, 'application:read-own')
      ? eq(applications.applicantUserId, subject.userId)
      : sql`false`;
  }
  if (readsAllApplications(subject)) return undefined;
  const grounds: SQL[] = [];
  if (hasPermission(subject, 'application:read-own')) {
    grounds.push(eq(applications.applicantUserId, subject.userId));
  }
  if (hasPermission(subject, 'application:read-assigned')) {
    grounds.push(
      eq(applications.currentAssigneeUserId, subject.userId),
      exists(
        scope.db
          .select({ one: applicationAssignments.id })
          .from(applicationAssignments)
          .where(
            and(
              eq(applicationAssignments.organisationId, applications.organisationId),
              eq(applicationAssignments.applicationId, applications.id),
              eq(applicationAssignments.assigneeUserId, subject.userId),
              eq(applicationAssignments.status, 'active'),
            ),
          ),
      ),
      exists(
        scope.db
          .select({ one: clients.id })
          .from(clients)
          .innerJoin(
            teamMemberships,
            and(
              eq(teamMemberships.teamId, clients.assignedTeamId),
              eq(teamMemberships.organisationId, clients.organisationId),
            ),
          )
          .where(
            and(
              eq(clients.organisationId, applications.organisationId),
              eq(clients.id, applications.clientId),
              isNull(clients.deletedAt),
              eq(teamMemberships.userId, subject.userId),
            ),
          ),
      ),
    );
  }
  if (grounds.length === 0) return sql`false`;
  return grounds.length === 1 ? grounds[0] : or(...grounds);
}

export interface AgendaCase {
  id: string;
  reference: string;
  status: ApplicationStatus;
}

/**
 * Every open case the actor may put on a meeting's agenda: those ready for the
 * committee first, then the longest waiting. Never cut short, because the case
 * left out would be the one that has waited longest. Decided and ended cases can
 * still be added from the register. Requires `meeting:agenda-manage`.
 */
export async function listAgendaCases(): Promise<AgendaCase[]> {
  const ctx = requireTenantContext();
  requirePermission(subjectFromContext(ctx), 'meeting:agenda-manage');
  const scope = currentScope();
  return scope.db
    .select({
      id: applications.id,
      reference: applications.reference,
      status: applications.status,
    })
    .from(applications)
    .where(
      scope.where(
        applications.organisationId,
        isNull(applications.deletedAt),
        inArray(applications.status, OPEN_STATUSES),
        readableByActor(),
      ),
    )
    .orderBy(
      desc(inArray(applications.status, [...COMMITTEE_STATUSES])),
      asc(applications.createdAt),
      asc(applications.id),
    );
}

/**
 * List applications within the tenant. Actors with `application:read-any` see
 * every application; everyone else sees only applications admitted by their
 * held read permissions (`application:read-assigned` or `application:read-own`).
 *
 * Text search is an equality lookup on the tenant blind index (reference, full
 * name, or one whole name word), then a keyset page on `(created_at, id)`
 * descending. Results stay in record order. Search does not rank or score a
 * person.
 */
export async function listApplications(
  rawInput: ListApplicationsInput = {},
): Promise<ApplicationListResult> {
  requireTenantContext();
  const input = listApplicationsSchema.parse(rawInput);
  const scope = currentScope();
  const position = input.cursor ? decodeApplicationCursor(input.cursor) : null;
  if (input.cursor && !position) {
    throw new ClientSafeError(400, 'VALIDATION_ERROR', 'Invalid page cursor.');
  }

  const filters: Array<SQL | undefined> = [isNull(applications.deletedAt)];
  if (input.status) filters.push(eq(applications.status, input.status));
  if (input.assigneeUserId === NOBODY_ASSIGNED) {
    filters.push(nobodyAssigned());
  } else if (input.assigneeUserId) {
    filters.push(eq(applications.currentAssigneeUserId, input.assigneeUserId));
  }
  if (input.applicantUserId) {
    filters.push(eq(applications.applicantUserId, input.applicantUserId));
  }
  if (position) {
    // Row comparison at Postgres precision: created_at is microseconds, so
    // the cursor carries the exact text value rather than a JS Date.
    filters.push(
      sql`(${applications.createdAt}, ${applications.id}) < (${position.createdAt}::timestamptz, ${position.id}::uuid)`,
    );
  }
  if (input.q) {
    const mac = await applicationSearchMac(scope.organisationId, input.q);
    if (mac) {
      filters.push(
        or(
          eq(applications.referenceBidx, mac),
          eq(applications.applicantNameBidx, mac),
          sql`${mac} = ANY(${applications.applicantNameTokenBidx})`,
        ),
      );
    }
  }

  filters.push(readableByActor());

  const offset = position ? 0 : input.offset;
  const rows = await scope.db
    .select({
      row: applications,
      cursorAt: sql<string>`to_char(${applications.createdAt} AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')`,
    })
    .from(applications)
    .where(scope.where(applications.organisationId, ...filters))
    .orderBy(desc(applications.createdAt), desc(applications.id))
    .limit(input.limit + 1)
    .offset(offset);

  const hasMore = rows.length > input.limit;
  const page = hasMore ? rows.slice(0, input.limit) : rows;
  const last = page.at(-1);
  const nextCursor =
    hasMore && last
      ? encodeApplicationCursor({ createdAt: last.cursorAt, id: last.row.id })
      : null;

  return {
    items: await openApplicationRows(
      scope.organisationId,
      page.map((entry) => entry.row),
    ),
    limit: input.limit,
    offset,
    nextCursor,
  };
}

/**
 * Add a note to an application. Requires a read capability on applications —
 * staff who can see the matter may annotate it.
 */
export async function addNote(
  id: string,
  rawInput: AddNoteInput,
): Promise<ApplicationNoteRow> {
  const ctx = requireTenantContext();
  const subject = subjectFromContext(ctx);
  requireAny(subject, [
    'application:read-any',
    'application:read-assigned',
    'application:update-intake',
  ]);

  const input = addNoteSchema.parse(rawInput);
  const scope = currentScope();
  const existing = await loadApplication(id);
  if (!existing || !(await canAccessApplicationOn(scope.db, subject, existing))) {
    throw new AuthorizationError('POLICY_DENIED');
  }
  const noteId = uuidv7();
  const body = await sealNoteBody(scope.organisationId, noteId, input.body);
  const stored = await scope.db.transaction(async (tx) => {
    const insertedNote = await tx
      .insert(applicationNotes)
      .values(
        scope.insertValues({
          id: noteId,
          applicationId: id,
          authorUserId: ctx.userId,
          body,
          visibility: input.visibility,
        }),
      )
      .returning();
    const created = expectRow(insertedNote[0], 'note');

    await recordAudit(
      {
        action: 'record.created',
        resourceType: 'record',
        resourceId: created.id,
        result: 'success',
        after: {
          data: { applicationId: id, visibility: input.visibility },
          allow: ['applicationId', 'visibility'],
        },
      },
      tx,
    );
    return created;
  });
  const [note] = await openNoteRows(scope.organisationId, [stored]);
  return expectRow(note, 'note');
}

const COMMUNICATIONS_PAUSE_PERMISSIONS = [
  'application:update-intake',
  'application:assign',
] as const;

/** Non-PII communication-pause state returned by pause/resume operations. */
export interface ApplicationCommunicationPauseState {
  readonly id: string;
  readonly communicationsPausedAt: Date | null;
  readonly communicationsPausedByUserId: string | null;
  readonly communicationsPauseReason: string | null;
}

/**
 * Pause outbound correspondence and automated reminders on an application
 * (for example, during Sorry Business). Records a closed coded reason and
 * audits transactionally without storing free-text bereavement details or
 * returning decrypted applicant PII.
 */
export async function pauseApplicationCommunications(
  id: string,
  rawInput: PauseCommunicationsInput = {},
): Promise<ApplicationCommunicationPauseState> {
  const ctx = requireTenantContext();
  const subject = subjectFromContext(ctx);
  requireAny(subject, COMMUNICATIONS_PAUSE_PERMISSIONS);
  if (!APPLICATION_UUID_PATTERN.test(id)) throw new AuthorizationError('POLICY_DENIED');

  const input = pauseCommunicationsSchema.parse(rawInput);
  const scope = currentScope();
  return scope.db.transaction(async (tx) => {
    const rows = await tx
      .select({
        id: applications.id,
        applicantUserId: applications.applicantUserId,
        clientId: applications.clientId,
        communicationsPausedAt: applications.communicationsPausedAt,
        communicationsPausedByUserId: applications.communicationsPausedByUserId,
        communicationsPauseReason: applications.communicationsPauseReason,
      })
      .from(applications)
      .where(
        liveApplication(
          scope.where(applications.organisationId, eq(applications.id, id)),
        ),
      )
      .for('update');
    const existing = rows[0];
    if (!existing || !(await canAccessApplicationOn(tx, subject, existing))) {
      throw new AuthorizationError('POLICY_DENIED');
    }

    if (
      existing.communicationsPausedAt != null &&
      existing.communicationsPauseReason === input.reason
    ) {
      return {
        id: existing.id,
        communicationsPausedAt: existing.communicationsPausedAt,
        communicationsPausedByUserId: existing.communicationsPausedByUserId,
        communicationsPauseReason: existing.communicationsPauseReason,
      };
    }

    const pausedAt = existing.communicationsPausedAt ?? new Date();
    const updated = await tx
      .update(applications)
      .set({
        communicationsPausedAt: pausedAt,
        communicationsPausedByUserId: ctx.userId,
        communicationsPauseReason: input.reason,
      })
      .where(
        liveApplication(
          scope.where(applications.organisationId, eq(applications.id, id)),
        ),
      )
      .returning({
        id: applications.id,
        communicationsPausedAt: applications.communicationsPausedAt,
        communicationsPausedByUserId: applications.communicationsPausedByUserId,
        communicationsPauseReason: applications.communicationsPauseReason,
      });
    const saved = expectRow(updated[0], 'application');

    await recordAudit(
      {
        action: 'application.updated',
        resourceType: 'application',
        resourceId: id,
        result: 'success',
        reason: 'communications.paused',
        before: {
          data: {
            communicationsPaused: existing.communicationsPausedAt != null,
            communicationsPauseReason: existing.communicationsPauseReason ?? null,
          },
          allow: ['communicationsPaused', 'communicationsPauseReason'],
        },
        after: {
          data: {
            communicationsPaused: true,
            communicationsPauseReason: input.reason,
          },
          allow: ['communicationsPaused', 'communicationsPauseReason'],
        },
      },
      tx,
    );
    return {
      id: saved.id,
      communicationsPausedAt: saved.communicationsPausedAt,
      communicationsPausedByUserId: saved.communicationsPausedByUserId,
      communicationsPauseReason: saved.communicationsPauseReason,
    };
  });
}

/** Resume outbound correspondence and automated reminders on an application. */
export async function resumeApplicationCommunications(
  id: string,
): Promise<ApplicationCommunicationPauseState> {
  const ctx = requireTenantContext();
  const subject = subjectFromContext(ctx);
  requireAny(subject, COMMUNICATIONS_PAUSE_PERMISSIONS);
  if (!APPLICATION_UUID_PATTERN.test(id)) throw new AuthorizationError('POLICY_DENIED');

  const scope = currentScope();
  return scope.db.transaction(async (tx) => {
    const rows = await tx
      .select({
        id: applications.id,
        applicantUserId: applications.applicantUserId,
        clientId: applications.clientId,
        communicationsPausedAt: applications.communicationsPausedAt,
        communicationsPausedByUserId: applications.communicationsPausedByUserId,
        communicationsPauseReason: applications.communicationsPauseReason,
      })
      .from(applications)
      .where(
        liveApplication(
          scope.where(applications.organisationId, eq(applications.id, id)),
        ),
      )
      .for('update');
    const existing = rows[0];
    if (!existing || !(await canAccessApplicationOn(tx, subject, existing))) {
      throw new AuthorizationError('POLICY_DENIED');
    }

    if (existing.communicationsPausedAt == null) {
      return {
        id: existing.id,
        communicationsPausedAt: null,
        communicationsPausedByUserId: null,
        communicationsPauseReason: null,
      };
    }

    const updated = await tx
      .update(applications)
      .set({
        communicationsPausedAt: null,
        communicationsPausedByUserId: null,
        communicationsPauseReason: null,
      })
      .where(
        liveApplication(
          scope.where(applications.organisationId, eq(applications.id, id)),
        ),
      )
      .returning({
        id: applications.id,
        communicationsPausedAt: applications.communicationsPausedAt,
        communicationsPausedByUserId: applications.communicationsPausedByUserId,
        communicationsPauseReason: applications.communicationsPauseReason,
      });
    const saved = expectRow(updated[0], 'application');

    await recordAudit(
      {
        action: 'application.updated',
        resourceType: 'application',
        resourceId: id,
        result: 'success',
        reason: 'communications.resumed',
        before: {
          data: {
            communicationsPaused: true,
            communicationsPauseReason: existing.communicationsPauseReason ?? null,
          },
          allow: ['communicationsPaused', 'communicationsPauseReason'],
        },
        after: {
          data: {
            communicationsPaused: false,
            communicationsPauseReason: null,
          },
          allow: ['communicationsPaused', 'communicationsPauseReason'],
        },
      },
      tx,
    );
    return {
      id: saved.id,
      communicationsPausedAt: saved.communicationsPausedAt,
      communicationsPausedByUserId: saved.communicationsPausedByUserId,
      communicationsPauseReason: saved.communicationsPauseReason,
    };
  });
}

/** Re-export the context type for callers that thread it explicitly. */
export type { TenantContext };
