import { beforeEach, describe, expect, it, vi } from 'vitest';
import { ZodError } from 'zod';
import { AuthorizationError } from '@/lib/permissions/errors';
import { runWithTenantContext } from '@/lib/tenancy/context';
import { ORG_ID, USER_ID, tenantContext } from './helpers/tenant';
import { script, scriptedDatabase, trackAudit } from './helpers/scripted-db';

const dbMock = vi.hoisted(() => ({
  db: null as Record<string, unknown> | null,
}));

const auditSpy = vi.hoisted(() => vi.fn());
const notifySpy = vi.hoisted(() => vi.fn());

vi.mock('@/db/tenant-db', () => {
  const scope = (organisationId: string) => ({
    organisationId,
    get db() {
      return dbMock.db;
    },
    where: (_col: unknown, ...extra: unknown[]) => extra,
    insertValues: <T extends Record<string, unknown>>(values: T) => ({
      ...values,
      organisationId,
    }),
    assertOwned: <T extends { organisationId: string }>(row: T | undefined) => {
      if (row && row.organisationId !== organisationId) {
        throw new Error('cross-tenant row');
      }
      return row;
    },
  });
  return {
    currentScope: () => scope(ORG_ID),
    scopeFor: (orgId: string) => scope(orgId),
  };
});

vi.mock('@/domains/audit/service', () => ({
  recordAudit: auditSpy,
}));

vi.mock('@/domains/notifications/dispatch', () => ({
  notifyWorkflowEvent: notifySpy,
}));

vi.mock('@/lib/encryption/tenant-fields', () => ({
  openApplicationRows: async (_orgId: string, rows: unknown[]) => rows,
  openNoteRows: async (_orgId: string, rows: unknown[]) => rows,
  sealApplicationFields: async (_orgId: string, _id: string, fields: unknown) => fields,
  sealNoteBody: async (_orgId: string, _id: string, body: string) => body,
  openMeetingRows: async (_orgId: string, rows: unknown[]) => rows,
  openAttendanceRows: async (_orgId: string, rows: unknown[]) => rows,
  openConflictRows: async (_orgId: string, rows: unknown[]) => rows,
  sealAttendanceNote: async (_orgId: string, _id: string, note: string | null) => note,
  sealConflictReason: async (_orgId: string, _id: string, reason: string | null) =>
    reason,
  sealMeetingText: async (_orgId: string, _id: string, text: string | null) => text,
}));

import {
  bulkAssignApplications,
  bulkAssignApplicationsSchema,
} from '@/domains/applications';
import {
  addAgendaItem,
  bulkAddAgendaItems,
  bulkAddAgendaItemsSchema,
} from '@/domains/meetings';

const ASSIGNEE_ID = '00000000-0000-4000-8000-000000000020';
const APP_1 = '00000000-0000-4000-8000-000000000101';
const APP_2 = '00000000-0000-4000-8000-000000000102';
const APP_MISSING = '00000000-0000-4000-8000-000000000199';
const MEETING_ID = '00000000-0000-4000-8000-000000000201';

describe('bulk action schemas', () => {
  it('bounds applicationIds to 1..50 valid UUIDs', () => {
    expect(() =>
      bulkAssignApplicationsSchema.parse({
        applicationIds: [],
        assigneeUserId: ASSIGNEE_ID,
      }),
    ).toThrow(ZodError);
    expect(() =>
      bulkAssignApplicationsSchema.parse({
        applicationIds: Array.from({ length: 51 }, () => APP_1),
        assigneeUserId: ASSIGNEE_ID,
      }),
    ).toThrow(ZodError);
    expect(() =>
      bulkAddAgendaItemsSchema.parse({
        applicationIds: ['not-a-uuid'],
      }),
    ).toThrow(ZodError);
    expect(
      bulkAddAgendaItemsSchema.parse({ applicationIds: [APP_1, APP_2] }).applicationIds,
    ).toEqual([APP_1, APP_2]);
  });
});

describe('bulkAssignApplications', () => {
  beforeEach(() => {
    script.reset();
    dbMock.db = scriptedDatabase();
    auditSpy.mockReset();
    trackAudit(auditSpy);
    notifySpy.mockReset();
    notifySpy.mockResolvedValue(undefined);
  });

  it('refuses callers without application:assign', async () => {
    await expect(
      runWithTenantContext(tenantContext(['application:read-any']), () =>
        bulkAssignApplications({
          applicationIds: [APP_1],
          assigneeUserId: ASSIGNEE_ID,
        }),
      ),
    ).rejects.toBeInstanceOf(AuthorizationError);
    expect(script.ops).toEqual([]);
  });

  it('refuses assigning to a user without an active membership in the tenant', async () => {
    // assertActiveAssignee returns no row
    script.results.push([]);

    await expect(
      runWithTenantContext(tenantContext(['application:assign']), () =>
        bulkAssignApplications({
          applicationIds: [APP_1],
          assigneeUserId: ASSIGNEE_ID,
        }),
      ),
    ).rejects.toBeInstanceOf(AuthorizationError);
    expect(script.ops).toEqual(['select']);
    expect(script.audits).toHaveLength(0);
  });

  it('assigns owned applications, audits each in transaction, notifies, and skips unavailable ids', async () => {
    // 1. assertActiveAssignee -> active member
    // 2. owned applications lookup -> APP_1 & APP_2 found (APP_MISSING omitted)
    // 3. prior active assignments -> APP_2 was already assigned (reassignment)
    // 4. release active assignments (update) -> []
    // 5. insert new assignments -> 2 rows
    // 6. update applications.currentAssigneeUserId -> []
    script.results.push(
      [{ id: 'mem-1' }],
      [
        { id: APP_1, organisationId: ORG_ID },
        { id: APP_2, organisationId: ORG_ID },
      ],
      [{ applicationId: APP_2 }],
      [],
      [
        { id: 'asgn-1', applicationId: APP_1, assigneeUserId: ASSIGNEE_ID },
        { id: 'asgn-2', applicationId: APP_2, assigneeUserId: ASSIGNEE_ID },
      ],
      [],
    );

    const result = await runWithTenantContext(tenantContext(['application:assign']), () =>
      bulkAssignApplications({
        applicationIds: [APP_1, APP_1, APP_2, APP_MISSING],
        assigneeUserId: ASSIGNEE_ID,
      }),
    );

    expect(result).toEqual({
      succeeded: [APP_1, APP_2],
      skipped: [{ id: APP_MISSING, reason: 'unavailable' }],
    });
    expect(script.audits).toHaveLength(2);
    expect(script.audits.map((a) => a.action)).toEqual([
      'assignment.assigned',
      'assignment.reassigned',
    ]);
    expect(script.audits.every((a) => a.inTransaction)).toBe(true);
    expect(notifySpy).toHaveBeenCalledTimes(2);
  });
});

describe('meeting agenda ownership and bulkAddAgendaItems', () => {
  beforeEach(() => {
    script.reset();
    dbMock.db = scriptedDatabase();
    auditSpy.mockReset();
    trackAudit(auditSpy);
  });

  it('refuses addAgendaItem when the application does not belong to the active tenant', async () => {
    // 1. loadMeeting -> found, 2. ownedApp -> empty
    script.results.push(
      [
        {
          id: MEETING_ID,
          organisationId: ORG_ID,
          title: 'Monthly Sitting',
          status: 'scheduled',
          scheduledStart: new Date('2026-11-01T00:00:00.000Z'),
        },
      ],
      [],
    );

    await expect(
      runWithTenantContext(tenantContext(['meeting:agenda-manage']), () =>
        addAgendaItem(MEETING_ID, { applicationId: APP_MISSING }),
      ),
    ).rejects.toBeInstanceOf(AuthorizationError);
    expect(script.ops).toEqual(['select', 'select']);
    expect(script.audits).toHaveLength(0);
  });

  it('refuses bulkAddAgendaItems on a cancelled or malformed meeting id', async () => {
    await expect(
      runWithTenantContext(tenantContext(['meeting:agenda-manage']), () =>
        bulkAddAgendaItems('not-a-uuid', { applicationIds: [APP_1] }),
      ),
    ).rejects.toBeInstanceOf(AuthorizationError);
    expect(script.ops).toEqual([]);

    script.results.push([
      {
        id: MEETING_ID,
        organisationId: ORG_ID,
        title: 'Cancelled Sitting',
        status: 'cancelled',
        scheduledStart: new Date('2026-11-01T00:00:00.000Z'),
      },
    ]);
    await expect(
      runWithTenantContext(tenantContext(['meeting:agenda-manage']), () =>
        bulkAddAgendaItems(MEETING_ID, { applicationIds: [APP_1] }),
      ),
    ).rejects.toBeInstanceOf(AuthorizationError);
  });

  it('adds eligible applications, skips existing and unavailable ones, and audits each addition', async () => {
    // 1. loadMeeting -> scheduled meeting
    // 2. ownedApps -> APP_1 & APP_2
    // 3. existing agenda items -> APP_2 already on agenda
    // 4. last agenda position -> [{ position: 2 }]
    // 5. insert agenda items -> [APP_1 row]
    // 6. best-effort transitionApplication(APP_1) -> loadApplicationClaimOn sees draft (throws ApplicationWorkflowError, swallowed)
    script.results.push(
      [
        {
          id: MEETING_ID,
          organisationId: ORG_ID,
          title: 'Committee Sitting',
          status: 'scheduled',
          scheduledStart: new Date('2026-11-01T00:00:00.000Z'),
        },
      ],
      [
        { id: APP_1, organisationId: ORG_ID, status: 'draft' },
        { id: APP_2, organisationId: ORG_ID, status: 'in_committee' },
      ],
      [{ applicationId: APP_2 }],
      [{ position: 2 }],
      [{ id: 'item-1', meetingId: MEETING_ID, applicationId: APP_1, position: 3 }],
      [
        {
          id: APP_1,
          organisationId: ORG_ID,
          applicantUserId: USER_ID,
          status: 'draft',
          versionText: '2026-10-01 00:00:00+00',
        },
      ],
    );

    const result = await runWithTenantContext(
      tenantContext(['meeting:agenda-manage']),
      () =>
        bulkAddAgendaItems(MEETING_ID, {
          applicationIds: [APP_1, APP_2, APP_MISSING, APP_1],
        }),
    );

    expect(result).toEqual({
      succeeded: [APP_1],
      skipped: [
        { id: APP_MISSING, reason: 'unavailable' },
        { id: APP_2, reason: 'already_on_agenda' },
      ],
      schedulingPending: [],
    });
    expect(script.audits).toHaveLength(1);
    expect(script.audits[0]?.action).toBe('meeting.agenda_changed');
    expect(script.audits[0]?.inTransaction).toBe(true);
  });

  it('keeps committed additions and processes remaining transitions when one transition throws, then recovers on retry', async () => {
    const meetingRow = {
      id: MEETING_ID,
      organisationId: ORG_ID,
      title: 'Committee Sitting',
      status: 'scheduled',
      scheduledStart: new Date('2026-11-01T00:00:00.000Z'),
    };
    // First attempt: APP_1 & APP_2 both insert cleanly.
    // APP_1's transition hits a cross-tenant/unexpected error during read (simulated via bad org row),
    // while APP_2's transition still runs and completes!
    script.results.push(
      [meetingRow],
      [
        { id: APP_1, organisationId: ORG_ID, status: 'ready_for_committee' },
        { id: APP_2, organisationId: ORG_ID, status: 'ready_for_committee' },
      ],
      [],
      [],
      [
        { id: 'item-1', meetingId: MEETING_ID, applicationId: APP_1, position: 0 },
        { id: 'item-2', meetingId: MEETING_ID, applicationId: APP_2, position: 1 },
      ],
      // APP_1 transition read throws an unexpected error (caught & recorded in schedulingPending)
      [{ id: APP_1, organisationId: '00000000-0000-4000-8000-000000000999' }],
      // APP_2 transition read sees draft (handled cleanly, proves loop continued after APP_1 threw)
      [
        {
          id: APP_2,
          organisationId: ORG_ID,
          applicantUserId: USER_ID,
          status: 'draft',
          versionText: '2026-10-01 00:00:00+00',
        },
      ],
    );

    const first = await runWithTenantContext(
      tenantContext(['meeting:agenda-manage']),
      () =>
        bulkAddAgendaItems(MEETING_ID, {
          applicationIds: [APP_1, APP_2],
        }),
    );

    expect(first).toEqual({
      succeeded: [APP_1, APP_2],
      skipped: [],
      schedulingPending: [APP_1],
    });
    expect(script.audits).toHaveLength(2);

    // Retry for APP_1: already on agenda, still ready_for_committee -> finishes scheduling transition!
    script.reset();
    script.results.push(
      [meetingRow],
      [{ id: APP_1, organisationId: ORG_ID, status: 'ready_for_committee' }],
      [{ applicationId: APP_1 }],
      // transitionApplication(APP_1, 'schedule_committee'):
      // 1. loadApplicationClaimOn -> ready_for_committee
      // 2. update applications -> in_committee
      // 3. insert applicationStatusHistory -> [{ id: 'hist-1' }]
      [
        {
          id: APP_1,
          organisationId: ORG_ID,
          applicantUserId: USER_ID,
          status: 'ready_for_committee',
          versionText: '2026-10-01 00:00:00+00',
        },
      ],
      [
        {
          id: APP_1,
          organisationId: ORG_ID,
          applicantUserId: USER_ID,
          status: 'in_committee',
        },
      ],
      [{ id: 'hist-1' }],
    );

    const retry = await runWithTenantContext(
      tenantContext(['meeting:agenda-manage']),
      () =>
        bulkAddAgendaItems(MEETING_ID, {
          applicationIds: [APP_1],
        }),
    );

    expect(retry).toEqual({
      succeeded: [],
      skipped: [{ id: APP_1, reason: 'already_on_agenda' }],
      schedulingPending: [],
    });
    expect(script.audits).toHaveLength(1);
    expect(script.audits[0]?.action).toBe('workflow.transitioned');
    expect(script.audits[0]?.inTransaction).toBe(true);
  });
});
