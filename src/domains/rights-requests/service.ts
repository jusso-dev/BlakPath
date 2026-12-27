import {
  and,
  asc,
  count,
  desc,
  eq,
  exists,
  gte,
  inArray,
  isNull,
  lt,
  lte,
  or,
  sql,
} from 'drizzle-orm';
import type { SQL } from 'drizzle-orm';
import { uuidv7 } from 'uuidv7';
import {
  applicationAssignments,
  applications,
  clients,
  rightsRequests,
  teamMemberships,
} from '@/db/schema';
import { currentScope } from '@/db/tenant-db';
import { getApplication } from '@/domains/applications';
import { recordAudit } from '@/domains/audit/service';
import { lockAgainstDisposal } from '@/domains/retention/disposal-lock';
import {
  beforeConditionalWrite,
  nextRowVersion,
  versionMatches,
} from '@/lib/concurrency/claim';
import { ConcurrencyConflictError } from '@/lib/concurrency/error';
import { applicationSearchMac } from '@/lib/encryption/blind-index';
import {
  openRightsRequestNames,
  openRightsRequestRows,
  sealRightsRequestText,
} from '@/lib/encryption/tenant-fields';
import {
  hasPermission,
  requireAny,
  subjectFromContext,
  type Subject,
} from '@/lib/permissions/check';
import { AuthorizationError } from '@/lib/permissions/errors';
import { requireTenantContext } from '@/lib/tenancy/context';
import {
  DUE_SOON_DAYS,
  addCalendarDays,
  defaultDueDate,
  dueStateFor,
  todayCalendarDate,
} from './due-date';
import {
  RIGHTS_REQUEST_CASE_READ_PERMISSIONS,
  RIGHTS_REQUEST_PERMISSIONS,
} from './permissions';
import {
  createRightsRequestSchema,
  extendRightsRequestSchema,
  rightsRequestFiltersSchema,
  transitionRightsRequestSchema,
  type RightsRequestFilters,
} from './schemas';
import type {
  RightsRequestClientOption,
  RightsRequestDetail,
  RightsRequestListItem,
  RightsRequestRegister,
} from './types';
import type {
  ExtensionReason,
  RefusalReason,
  RightsRequestStatus,
  RightsRequestType,
} from './vocabulary';
import {
  OPEN_STATUSES,
  RightsRequestDueDateError,
  RightsRequestWorkflowError,
  assertTransition,
  isOpenStatus,
  nextStatuses,
} from './workflow';

/**
 * Rights-request register — tenant-scoped, permission-checked and audited (#46).
 *
 * Staff log a person's privacy request and move it to an outcome. The register
 * records what people did. It does not release, correct or erase anything, and
 * it never decides a request.
 *
 * A request is as visible as the record it is about: a linked case follows the
 * case read policy, a linked person record follows the client register, and an
 * unlinked request is seen by organisation-wide case readers and whoever logged
 * it. List, detail and update all use that one rule.
 */

type RightsRequestRow = typeof rightsRequests.$inferSelect;

const PAGE_SIZE = 200;
const CLIENT_OPTION_LIMIT = 500;
const UUID_PATTERN = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

function requireRegisterAccess(): Subject {
  const subject = subjectFromContext(requireTenantContext());
  requireAny(subject, RIGHTS_REQUEST_PERMISSIONS);
  requireAny(subject, RIGHTS_REQUEST_CASE_READ_PERMISSIONS);
  return subject;
}

/** Live clients the subject may read: the same rule as the client register. */
function readableClient(subject: Subject): SQL | null {
  if (hasPermission(subject, 'client:read-any')) return isNull(clients.deletedAt);
  if (!hasPermission(subject, 'client:read-assigned')) return null;
  return and(
    isNull(clients.deletedAt),
    or(eq(clients.linkedUserId, subject.userId), inClientTeam(subject)),
  ) as SQL;
}

function inClientTeam(subject: Subject): SQL {
  return exists(
    currentScope()
      .db.select({ one: teamMemberships.id })
      .from(teamMemberships)
      .where(
        and(
          eq(teamMemberships.organisationId, clients.organisationId),
          eq(teamMemberships.teamId, clients.assignedTeamId),
          eq(teamMemberships.userId, subject.userId),
        ),
      ),
  );
}

/** The case read policy (`applications/policies.ts`) as a predicate on the linked case. */
function aboutReadableCase(subject: Subject): SQL {
  const scope = currentScope();
  if (hasPermission(subject, 'application:read-any')) {
    return sql`${rightsRequests.applicationId} is not null`;
  }
  const assigned = exists(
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
  );
  const team = exists(
    scope.db
      .select({ one: clients.id })
      .from(clients)
      .where(
        and(
          eq(clients.organisationId, applications.organisationId),
          eq(clients.id, applications.clientId),
          isNull(clients.deletedAt),
          inClientTeam(subject),
        ),
      ),
  );
  const own = hasPermission(subject, 'application:read-own')
    ? eq(applications.applicantUserId, subject.userId)
    : undefined;
  return exists(
    scope.db
      .select({ one: applications.id })
      .from(applications)
      .where(
        and(
          eq(applications.organisationId, rightsRequests.organisationId),
          eq(applications.id, rightsRequests.applicationId),
          isNull(applications.deletedAt),
          or(assigned, team, own),
        ),
      ),
  );
}

/** A linked person record, when no case is linked: follows the client register. */
function aboutReadableClient(subject: Subject): SQL | undefined {
  // Organisation-wide readers keep the request in view after a record is removed.
  if (hasPermission(subject, 'client:read-any')) {
    return sql`${rightsRequests.clientId} is not null`;
  }
  const readable = readableClient(subject);
  if (!readable) return undefined;
  return exists(
    currentScope()
      .db.select({ one: clients.id })
      .from(clients)
      .where(
        and(
          eq(clients.organisationId, rightsRequests.organisationId),
          eq(clients.id, rightsRequests.clientId),
          readable,
        ),
      ),
  );
}

function visibleTo(subject: Subject): SQL {
  const aboutClient = aboutReadableClient(subject);
  const unlinked = and(
    isNull(rightsRequests.applicationId),
    isNull(rightsRequests.clientId),
    hasPermission(subject, 'application:read-any')
      ? undefined
      : eq(rightsRequests.recordedByUserId, subject.userId),
  );
  return or(
    aboutReadableCase(subject),
    aboutClient && and(isNull(rightsRequests.applicationId), aboutClient),
    unlinked,
  ) as SQL;
}

/** Joined labels. A removed case or person record contributes no label. */
const linkedCase = and(
  eq(applications.id, rightsRequests.applicationId),
  eq(applications.organisationId, rightsRequests.organisationId),
  isNull(applications.deletedAt),
);
const linkedClient = and(
  eq(clients.id, rightsRequests.clientId),
  eq(clients.organisationId, rightsRequests.organisationId),
  isNull(clients.deletedAt),
);

/** The columns a list row needs. The name is sealed until the page is opened. */
type ListColumns = Pick<
  RightsRequestRow,
  | 'id'
  | 'requestType'
  | 'status'
  | 'receivedOn'
  | 'dueOn'
  | 'applicationId'
  | 'clientId'
  | 'requesterName'
>;

function toListItem(
  row: ListColumns,
  labels: { reference: string | null; clientName: string | null },
  subject: Subject,
  today: string,
): RightsRequestListItem {
  const status = row.status as RightsRequestStatus;
  // Reading a case does not by itself allow reading the client register.
  const mayNameClient =
    row.applicationId === null || hasPermission(subject, 'client:read-any');
  return {
    id: row.id,
    requestType: row.requestType as RightsRequestType,
    status,
    receivedOn: row.receivedOn,
    dueOn: row.dueOn,
    due: dueStateFor({ status, dueOn: row.dueOn }, today),
    applicationId: row.applicationId,
    applicationReference: labels.reference,
    clientId: row.clientId,
    clientName: mayNameClient ? labels.clientName : null,
    requesterName: row.requesterName,
  };
}

interface LoadedRequest {
  readonly row: RightsRequestRow;
  readonly versionText: string;
  readonly reference: string | null;
  readonly clientName: string | null;
}

/** Load a request the subject may see. Missing and forbidden look the same. */
async function loadVisible(subject: Subject, id: string): Promise<LoadedRequest> {
  if (!UUID_PATTERN.test(id)) throw new AuthorizationError('POLICY_DENIED');
  const scope = currentScope();
  const [found] = await scope.db
    .select({
      row: rightsRequests,
      versionText: sql<string>`${rightsRequests.version}::text`,
      reference: applications.reference,
      clientName: clients.displayName,
    })
    .from(rightsRequests)
    .leftJoin(applications, linkedCase)
    .leftJoin(clients, linkedClient)
    .where(
      scope.where(
        rightsRequests.organisationId,
        eq(rightsRequests.id, id),
        visibleTo(subject),
      ),
    )
    .limit(1);
  if (!found) throw new AuthorizationError('POLICY_DENIED');
  scope.assertOwned(found.row);
  return found;
}

async function toDetail(
  loaded: LoadedRequest,
  subject: Subject,
): Promise<RightsRequestDetail> {
  const [row] = await openRightsRequestRows(currentScope().organisationId, [loaded.row]);
  if (!row) throw new AuthorizationError('POLICY_DENIED');
  return {
    ...toListItem(row, loaded, subject, todayCalendarDate()),
    version: loaded.versionText,
    nextStatuses: nextStatuses(row.status as RightsRequestStatus),
    originalDueOn: row.originalDueOn,
    requesterContact: row.requesterContact,
    notes: row.notes,
    extensionReason: row.extensionReason as ExtensionReason | null,
    extensionNote: row.extensionNote,
    refusalReason: row.refusalReason as RefusalReason | null,
    outcomeNote: row.outcomeNote,
    closedAt: row.closedAt?.toISOString() ?? null,
  };
}

/** Resolve the linked case. `getApplication` checks tenant and case readability. */
async function readableApplicationId(input: {
  applicationId?: string | undefined;
  applicationReference?: string | undefined;
}): Promise<string | null> {
  let id = input.applicationId ?? null;
  if (input.applicationReference) {
    const scope = currentScope();
    const mac = await applicationSearchMac(
      scope.organisationId,
      input.applicationReference,
    );
    const [match] = mac
      ? await scope.db
          .select({ id: applications.id })
          .from(applications)
          .where(
            scope.where(
              applications.organisationId,
              eq(applications.referenceBidx, mac),
              isNull(applications.deletedAt),
            ),
          )
          .limit(1)
      : [];
    // An unknown reference is refused the same way as an unreadable case.
    if (!match) throw new AuthorizationError('POLICY_DENIED');
    id = match.id;
  }
  if (id === null) return null;
  const { application } = await getApplication(id);
  return application.id;
}

async function assertReadableClient(subject: Subject, clientId: string): Promise<void> {
  const readable = readableClient(subject);
  if (!readable) throw new AuthorizationError('POLICY_DENIED');
  const scope = currentScope();
  const [client] = await scope.db
    .select({ id: clients.id })
    .from(clients)
    .where(scope.where(clients.organisationId, eq(clients.id, clientId), readable))
    .limit(1);
  if (!client) throw new AuthorizationError('POLICY_DENIED');
}

/** Log a request. The due date starts at the default response target. */
export async function createRightsRequest(raw: unknown): Promise<RightsRequestDetail> {
  const subject = requireRegisterAccess();
  const input = createRightsRequestSchema.parse(raw);
  const applicationId = await readableApplicationId(input);
  const clientId = input.clientId ?? null;
  if (clientId) await assertReadableClient(subject, clientId);

  const scope = currentScope();
  const id = uuidv7();
  const dueOn = defaultDueDate(input.receivedOn);
  const sealed = await sealRightsRequestText(scope.organisationId, id, {
    requesterName: input.requesterName ?? null,
    requesterContact: input.requesterContact ?? null,
    notes: input.notes ?? null,
  });

  await scope.db.transaction(async (tx) => {
    // Retention may be disposing of this case. Wait for it, then make sure
    // there is still a record to answer the request from.
    await lockAgainstDisposal(tx, scope.organisationId);
    if (applicationId) {
      const live = await tx
        .select({ id: applications.id })
        .from(applications)
        .where(
          scope.where(
            applications.organisationId,
            eq(applications.id, applicationId),
            isNull(applications.deletedAt),
          ),
        )
        .limit(1);
      if (live.length === 0) throw new AuthorizationError('POLICY_DENIED');
    }
    await tx.insert(rightsRequests).values(
      scope.insertValues({
        ...sealed,
        id,
        requestType: input.requestType,
        applicationId,
        clientId,
        receivedOn: input.receivedOn,
        dueOn,
        originalDueOn: dueOn,
        recordedByUserId: subject.userId,
      }),
    );
    await recordAudit(
      {
        action: 'rights_request.recorded',
        resourceType: 'rights_request',
        resourceId: id,
        result: 'success',
        after: {
          data: {
            requestType: input.requestType,
            receivedOn: input.receivedOn,
            dueOn,
            applicationId,
            clientId,
          },
          allow: ['requestType', 'receivedOn', 'dueOn', 'applicationId', 'clientId'],
        },
      },
      tx,
    );
  });
  return toDetail(await loadVisible(subject, id), subject);
}

/**
 * Refuse an update built on an older copy. The conditional write below still
 * decides a true race; this catches a page left open while someone else saved.
 */
function assertCurrent(loaded: LoadedRequest, version: string): void {
  if (loaded.versionText !== version) throw new ConcurrencyConflictError();
}

/** Move a request to its next status. A person does this; nothing else can. */
export async function transitionRightsRequest(
  id: string,
  raw: unknown,
): Promise<RightsRequestDetail> {
  const subject = requireRegisterAccess();
  const input = transitionRightsRequestSchema.parse(raw);
  const loaded = await loadVisible(subject, id);
  assertCurrent(loaded, input.version);
  const from = loaded.row.status as RightsRequestStatus;
  assertTransition(from, input.to);

  const scope = currentScope();
  const refusalReason = input.to === 'refused' ? input.refusalReason : null;
  const note = input.to === 'in_progress' ? undefined : input.note;
  const outcome = note
    ? await sealRightsRequestText(scope.organisationId, id, { outcomeNote: note })
    : {};
  const closing = isOpenStatus(input.to)
    ? {}
    : { closedAt: new Date(), closedByUserId: subject.userId };

  await beforeConditionalWrite();
  await scope.db.transaction(async (tx) => {
    const updated = await tx
      .update(rightsRequests)
      .set({
        ...outcome,
        ...closing,
        status: input.to,
        refusalReason,
        version: nextRowVersion(),
      })
      .where(
        scope.where(
          rightsRequests.organisationId,
          eq(rightsRequests.id, id),
          eq(rightsRequests.status, from),
          versionMatches(rightsRequests.version, loaded.versionText),
        ),
      )
      .returning({ id: rightsRequests.id });
    if (updated.length === 0) throw new ConcurrencyConflictError();
    await recordAudit(
      {
        action: 'rights_request.status_changed',
        resourceType: 'rights_request',
        resourceId: id,
        result: 'success',
        before: { data: { status: from }, allow: ['status'] },
        after: {
          data: { status: input.to, refusalReason },
          allow: ['status', 'refusalReason'],
        },
      },
      tx,
    );
  });
  return toDetail(await loadVisible(subject, id), subject);
}

/** Move an open request's due date later, with a recorded reason. */
export async function extendRightsRequest(
  id: string,
  raw: unknown,
): Promise<RightsRequestDetail> {
  const subject = requireRegisterAccess();
  const input = extendRightsRequestSchema.parse(raw);
  const loaded = await loadVisible(subject, id);
  assertCurrent(loaded, input.version);
  const status = loaded.row.status as RightsRequestStatus;
  if (!isOpenStatus(status)) throw new RightsRequestWorkflowError();
  if (input.dueOn <= loaded.row.dueOn || input.dueOn < todayCalendarDate()) {
    throw new RightsRequestDueDateError();
  }

  const scope = currentScope();
  // The note belongs to this extension, so an earlier one does not linger.
  const { extensionNote = null } = input.note
    ? await sealRightsRequestText(scope.organisationId, id, { extensionNote: input.note })
    : {};

  await beforeConditionalWrite();
  await scope.db.transaction(async (tx) => {
    const updated = await tx
      .update(rightsRequests)
      .set({
        dueOn: input.dueOn,
        extensionReason: input.reason,
        extensionNote,
        version: nextRowVersion(),
      })
      .where(
        scope.where(
          rightsRequests.organisationId,
          eq(rightsRequests.id, id),
          eq(rightsRequests.status, status),
          versionMatches(rightsRequests.version, loaded.versionText),
        ),
      )
      .returning({ id: rightsRequests.id });
    if (updated.length === 0) throw new ConcurrencyConflictError();
    await recordAudit(
      {
        action: 'rights_request.extended',
        resourceType: 'rights_request',
        resourceId: id,
        result: 'success',
        before: { data: { dueOn: loaded.row.dueOn }, allow: ['dueOn'] },
        after: {
          data: { dueOn: input.dueOn, extensionReason: input.reason },
          allow: ['dueOn', 'extensionReason'],
        },
      },
      tx,
    );
  });
  return toDetail(await loadVisible(subject, id), subject);
}

export async function getRightsRequest(id: string): Promise<RightsRequestDetail> {
  const subject = requireRegisterAccess();
  return toDetail(await loadVisible(subject, id), subject);
}

const isOpen = inArray(rightsRequests.status, [...OPEN_STATUSES]);

function filterConditions(
  filters: RightsRequestFilters,
  today: string,
): Array<SQL | undefined> {
  return [
    filters.type ? eq(rightsRequests.requestType, filters.type) : undefined,
    filters.status === 'open'
      ? isOpen
      : filters.status
        ? eq(rightsRequests.status, filters.status)
        : undefined,
    filters.due === 'overdue' ? and(isOpen, lt(rightsRequests.dueOn, today)) : undefined,
    filters.due === 'due_soon'
      ? and(
          isOpen,
          gte(rightsRequests.dueOn, today),
          lte(rightsRequests.dueOn, addCalendarDays(today, DUE_SOON_DAYS)),
        )
      : undefined,
  ];
}

/** Requests the actor may see: open ones first by due date, then recently closed. */
export async function listRightsRequests(
  raw: RightsRequestFilters = {},
): Promise<RightsRequestRegister> {
  const subject = requireRegisterAccess();
  const filters = rightsRequestFiltersSchema.parse(raw);
  const scope = currentScope();
  const today = todayCalendarDate();
  const rows = await scope.db
    .select({
      id: rightsRequests.id,
      requestType: rightsRequests.requestType,
      status: rightsRequests.status,
      receivedOn: rightsRequests.receivedOn,
      dueOn: rightsRequests.dueOn,
      applicationId: rightsRequests.applicationId,
      clientId: rightsRequests.clientId,
      requesterName: rightsRequests.requesterName,
      reference: applications.reference,
      clientName: clients.displayName,
    })
    .from(rightsRequests)
    .leftJoin(applications, linkedCase)
    .leftJoin(clients, linkedClient)
    .where(
      scope.where(
        rightsRequests.organisationId,
        visibleTo(subject),
        ...filterConditions(filters, today),
      ),
    )
    .orderBy(
      desc(isOpen),
      asc(sql`case when ${isOpen} then ${rightsRequests.dueOn} end`),
      desc(rightsRequests.closedAt),
      asc(rightsRequests.id),
    )
    .limit(PAGE_SIZE + 1);

  const page = await openRightsRequestNames(
    scope.organisationId,
    rows.slice(0, PAGE_SIZE),
  );
  return {
    items: page.map((row) => toListItem(row, row, subject, today)),
    truncated: rows.length > PAGE_SIZE,
  };
}

/**
 * Open requests that are overdue or due soon, for the dashboard. Counts only
 * what the register would show this person, and nothing for someone who cannot
 * use it, so the dashboard never hints at a request they may not see.
 */
export async function countRightsRequestsDue(): Promise<{
  overdue: number;
  dueSoon: number;
}> {
  const subject = subjectFromContext(requireTenantContext());
  const mayUseRegister =
    RIGHTS_REQUEST_PERMISSIONS.some((key) => hasPermission(subject, key)) &&
    RIGHTS_REQUEST_CASE_READ_PERMISSIONS.some((key) => hasPermission(subject, key));
  if (!mayUseRegister) return { overdue: 0, dueSoon: 0 };

  const scope = currentScope();
  const today = todayCalendarDate();
  const countWhere = async (due: RightsRequestFilters['due']): Promise<number> => {
    const [row] = await scope.db
      .select({ n: count() })
      .from(rightsRequests)
      .where(
        scope.where(
          rightsRequests.organisationId,
          visibleTo(subject),
          ...filterConditions({ due }, today),
        ),
      );
    return Number(row?.n ?? 0);
  };
  const [overdue, dueSoon] = await Promise.all([
    countWhere('overdue'),
    countWhere('due_soon'),
  ]);
  return { overdue, dueSoon };
}

/** People the actor may link a request to. Names only; contact details stay sealed. */
export async function listRightsRequestClients(): Promise<RightsRequestClientOption[]> {
  const subject = requireRegisterAccess();
  const readable = readableClient(subject);
  if (!readable) return [];
  const scope = currentScope();
  return scope.db
    .select({ id: clients.id, displayName: clients.displayName })
    .from(clients)
    .where(scope.where(clients.organisationId, readable))
    .orderBy(asc(clients.displayName))
    .limit(CLIENT_OPTION_LIMIT);
}
