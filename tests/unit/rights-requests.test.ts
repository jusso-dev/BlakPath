import { beforeEach, describe, expect, it, vi } from 'vitest';
import type { Permission } from '@/lib/permissions/catalog';
import { expectAuditedInTransaction, script, trackAudit } from './helpers/scripted-db';
import { ORG_ID, USER_ID, tenantContext } from './helpers/tenant';

const audit = vi.hoisted(() => ({
  recordAudit: vi.fn(async (_input: unknown, _tx?: unknown) => undefined),
}));

vi.mock('@/db/tenant-db', async () => {
  const { scriptedTenantModule } = await import('./helpers/scripted-db');
  const { ORG_ID: orgId } = await import('./helpers/tenant');
  return scriptedTenantModule(orgId);
});
// Waiting for a disposal needs real locks: see retention-sweep.test.ts.
const lockAgainstDisposal = vi.hoisted(() => vi.fn(async () => undefined));
vi.mock('@/domains/retention/disposal-lock', () => ({ lockAgainstDisposal }));

vi.mock('@/domains/audit/service', () => ({ recordAudit: audit.recordAudit }));

// Sealing itself is covered by tenant-fields and the integration test. Here it
// is a visible marker, so a plaintext write would show.
vi.mock('@/lib/encryption/tenant-fields', async (importOriginal) => ({
  ...(await importOriginal<Record<string, unknown>>()),
  sealRightsRequestText: async (
    _organisationId: string,
    _rowId: string,
    values: Record<string, string | null>,
  ) =>
    Object.fromEntries(
      Object.entries(values).map(([key, value]) => [key, value && `sealed:${key}`]),
    ),
  openRightsRequestRows: async (_organisationId: string, rows: readonly unknown[]) =>
    rows,
  openRightsRequestNames: async (_organisationId: string, rows: readonly unknown[]) =>
    rows,
}));

const {
  RIGHTS_REQUEST_CASE_READ_PERMISSIONS,
  RIGHTS_REQUEST_PERMISSIONS,
  RightsRequestDueDateError,
  RightsRequestWorkflowError,
  createRightsRequest,
  extendRightsRequest,
  listRightsRequests,
  pageFiltersSchema,
  transitionRightsRequest,
} = await import('@/domains/rights-requests');
const {
  addCalendarDays,
  calendarDaysBetween,
  defaultDueDate,
  dueStateFor,
  dueStateLabel,
  formatCalendarDate,
  isCalendarDate,
  todayCalendarDate,
} = await import('@/domains/rights-requests/due-date');
const { assertTransition, nextStatuses } =
  await import('@/domains/rights-requests/workflow');
const { RIGHTS_REQUEST_STATUSES } = await import('@/domains/rights-requests/vocabulary');
const { SUBJECT_BUNDLE_PERMISSIONS } =
  await import('@/domains/applications/subject-bundle');
const { errorResponse } = await import('@/lib/http/error-response');
const { STAFF_TOOL_LINKS, visibleStaffTools } =
  await import('@/lib/navigation/staff-tools');
const { SYSTEM_ROLE_SLUGS, permissionsForRole } = await import('@/lib/permissions/roles');
const { runWithTenantContext } = await import('@/lib/tenancy/context');

const ID = '00000000-0000-4000-8000-000000000001';
const VERSION = '2026-12-01 00:00:00.123456+00';
const STAFF: Permission[] = ['correspondence:send', 'application:read-any'];
const asStaff = <T>(fn: () => Promise<T>, permissions: Permission[] = STAFF) =>
  runWithTenantContext(tenantContext(permissions), fn);

function stored(overrides: Record<string, unknown> = {}) {
  return {
    row: {
      id: ID,
      organisationId: ORG_ID,
      requestType: 'access',
      status: 'in_progress',
      applicationId: null,
      clientId: null,
      requesterName: 'Fixture Person',
      requesterContact: null,
      notes: null,
      receivedOn: '2026-12-01',
      dueOn: '2099-01-10',
      originalDueOn: '2099-01-10',
      extensionReason: null,
      extensionNote: null,
      refusalReason: null,
      outcomeNote: null,
      closedAt: null,
      ...overrides,
    },
    versionText: VERSION,
    reference: null,
    clientName: null,
  };
}

beforeEach(() => {
  script.reset();
  audit.recordAudit.mockClear();
  trackAudit(audit.recordAudit);
});

describe('rights-request due dates', () => {
  it('adds 30 calendar days across both daylight-saving changes', () => {
    // Sydney clocks go forward on 4 October 2026 and back on 5 April 2026.
    expect(defaultDueDate('2026-09-20')).toBe('2026-10-20');
    expect(defaultDueDate('2026-03-20')).toBe('2026-04-19');
    expect(defaultDueDate('2026-12-27')).toBe('2027-01-26');
    expect(defaultDueDate('2028-01-30')).toBe('2028-02-29');
    expect(calendarDaysBetween('2026-09-20', '2026-10-20')).toBe(30);
    expect(calendarDaysBetween('2026-04-19', '2026-03-20')).toBe(-30);
  });

  it('takes today from the Sydney calendar, not UTC', () => {
    // 13:30 UTC is already the next day in Sydney during daylight saving.
    expect(todayCalendarDate(new Date('2026-12-27T13:30:00Z'))).toBe('2026-12-28');
    expect(todayCalendarDate(new Date('2026-06-27T13:30:00Z'))).toBe('2026-06-27');
  });

  it('refuses dates that do not exist', () => {
    expect(isCalendarDate('2026-02-28')).toBe(true);
    for (const value of ['2026-02-29', '2026-13-01', '2026-1-1', '', '27/12/2026']) {
      expect(isCalendarDate(value), value).toBe(false);
    }
    expect(() => addCalendarDays('2026-02-30', 1)).toThrow();
    expect(formatCalendarDate('2027-01-26')).toBe('26 January 2027');
  });

  it('flags an open request as due soon or overdue, in words', () => {
    const today = '2026-12-27';
    const label = (dueOn: string) =>
      dueStateLabel(dueStateFor({ status: 'received', dueOn }, today));
    expect(label('2026-12-26')).toBe('Overdue by 1 day');
    expect(label('2026-12-27')).toBe('Due today');
    expect(label('2027-01-03')).toBe('Due soon: 7 days left');
    expect(label('2027-01-04')).toBe('8 days left');
    for (const status of ['completed', 'refused', 'withdrawn'] as const) {
      expect(dueStateFor({ status, dueOn: '2020-01-01' }, today)).toEqual({
        kind: 'closed',
      });
    }
  });
});

describe('rights-request status flow', () => {
  it('allows only the documented moves', () => {
    const allowed = RIGHTS_REQUEST_STATUSES.flatMap((from) =>
      RIGHTS_REQUEST_STATUSES.filter((to) => nextStatuses(from).includes(to)).map(
        (to) => `${from}>${to}`,
      ),
    );
    expect(allowed).toEqual([
      'received>in_progress',
      'in_progress>completed',
      'in_progress>refused',
      'in_progress>withdrawn',
    ]);
    expect(() => assertTransition('received', 'completed')).toThrow(
      RightsRequestWorkflowError,
    );
    expect(() => assertTransition('completed', 'in_progress')).toThrow(
      RightsRequestWorkflowError,
    );
  });

  it('returns fixed errors the form can act on', async () => {
    const workflow = errorResponse(new RightsRequestWorkflowError());
    expect(workflow.status).toBe(409);
    await expect(workflow.json()).resolves.toMatchObject({ code: 'INVALID_TRANSITION' });
    const dueDate = errorResponse(new RightsRequestDueDateError());
    expect(dueDate.status).toBe(400);
    await expect(dueDate.json()).resolves.toMatchObject({ code: 'DUE_DATE_NOT_LATER' });
  });
});

describe('rights-request access', () => {
  it('uses the subject-bundle permissions, so only staff who may release information', () => {
    expect(RIGHTS_REQUEST_PERMISSIONS).toEqual(SUBJECT_BUNDLE_PERMISSIONS);
    const link = STAFF_TOOL_LINKS.find((item) => item.href === '/rights-requests');
    expect(link?.anyOf).toEqual(RIGHTS_REQUEST_PERMISSIONS);
    const roles = SYSTEM_ROLE_SLUGS.filter((slug) =>
      visibleStaffTools(new Set(permissionsForRole(slug))).some(
        (item) => item.href === '/rights-requests',
      ),
    );
    expect(roles).toEqual([
      'intake-officer',
      'case-officer',
      'committee-chair',
      'records-officer',
    ]);
    // Every role shown the link also passes the service's second check.
    for (const slug of roles) {
      const held = permissionsForRole(slug);
      expect(RIGHTS_REQUEST_CASE_READ_PERMISSIONS.some((key) => held.includes(key))).toBe(
        true,
      );
    }
  });

  it('needs both a release permission and a case read before touching the database', async () => {
    const holders: Permission[][] = [
      [],
      ['correspondence:send'],
      ['application:read-any'],
      ['application:create', 'application:read-own'],
    ];
    for (const permissions of holders) {
      for (const call of [
        () => createRightsRequest(null),
        () => listRightsRequests(),
        () => transitionRightsRequest(ID, null),
        () => extendRightsRequest(ID, null),
      ]) {
        await expect(asStaff<unknown>(call, permissions)).rejects.toMatchObject({
          code: 'PERMISSION_DENIED',
        });
      }
    }
    expect(script.ops).toEqual([]);
  });
});

describe('rights-request writes', () => {
  const named = {
    requestType: 'complaint',
    receivedOn: '2026-12-01',
    requesterName: 'Fixture Person',
  };

  it('seals what the person told us and audits codes, dates and ids only', async () => {
    script.results.push([], [stored({ status: 'received' })]);
    await asStaff(() =>
      createRightsRequest({
        ...named,
        requesterContact: 'fixture@example.test',
        notes: 'Fixture free text',
      }),
    );
    expect(script.writes[0]?.payload).toMatchObject({
      organisationId: ORG_ID,
      recordedByUserId: USER_ID,
      requestType: 'complaint',
      receivedOn: '2026-12-01',
      dueOn: '2026-12-31',
      originalDueOn: '2026-12-31',
      requesterName: 'sealed:requesterName',
      requesterContact: 'sealed:requesterContact',
      notes: 'sealed:notes',
    });
    expectAuditedInTransaction('rights_request.recorded');
    expect(JSON.stringify(audit.recordAudit.mock.calls)).not.toMatch(
      /Fixture|example\.test|sealed/,
    );
  });

  it('refuses a request with no person, a future date, or a name beside a link', async () => {
    const { requesterName: _name, ...nobody } = named;
    for (const input of [
      nobody,
      { ...named, receivedOn: '2999-01-01' },
      { ...named, receivedOn: '2026-02-30' },
      { ...named, clientId: ID },
      { ...nobody, applicationId: ID, applicationReference: 'APP-1' },
      { ...named, organisationId: ID },
      { ...named, dueOn: '2027-06-01' },
    ]) {
      await expect(asStaff(() => createRightsRequest(input))).rejects.toMatchObject({
        name: 'ZodError',
      });
    }
    expect(script.ops).toEqual([]);
  });

  it('needs a coded reason to refuse, and a note when the reason is "other"', async () => {
    for (const input of [
      { version: VERSION, to: 'refused' },
      { version: VERSION, to: 'refused', refusalReason: 'because' },
      { version: VERSION, to: 'refused', refusalReason: 'other' },
      { version: VERSION, to: 'completed', refusalReason: 'other' },
      { version: VERSION, to: 'received' },
      { to: 'completed' },
    ]) {
      await expect(
        asStaff(() => transitionRightsRequest(ID, input)),
      ).rejects.toMatchObject({ name: 'ZodError' });
    }
    expect(script.ops).toEqual([]);

    script.results.push([stored()], [{ id: ID }], [stored({ status: 'refused' })]);
    await asStaff(() =>
      transitionRightsRequest(ID, {
        version: VERSION,
        to: 'refused',
        refusalReason: 'other',
        note: 'Fixture free text',
      }),
    );
    expect(script.writes[0]?.payload).toMatchObject({
      status: 'refused',
      refusalReason: 'other',
      outcomeNote: 'sealed:outcomeNote',
      closedByUserId: USER_ID,
    });
    expectAuditedInTransaction('rights_request.status_changed');
    expect(audit.recordAudit).toHaveBeenCalledWith(
      expect.objectContaining({
        after: {
          data: { status: 'refused', refusalReason: 'other' },
          allow: ['status', 'refusalReason'],
        },
      }),
      expect.anything(),
    );
    expect(JSON.stringify(audit.recordAudit.mock.calls)).not.toContain('Fixture');
  });

  it('writes nothing for a skipped step, a stale page or a lost race', async () => {
    script.results.push([stored({ status: 'received' })]);
    await expect(
      asStaff(() => transitionRightsRequest(ID, { version: VERSION, to: 'completed' })),
    ).rejects.toBeInstanceOf(RightsRequestWorkflowError);

    script.results.push([stored()]);
    await expect(
      asStaff(() => transitionRightsRequest(ID, { version: 'older', to: 'completed' })),
    ).rejects.toMatchObject({ code: 'CONCURRENCY_CONFLICT' });
    expect(script.writes).toEqual([]);

    // The conditional update matched no row.
    script.results.push([stored()], []);
    await expect(
      asStaff(() => transitionRightsRequest(ID, { version: VERSION, to: 'completed' })),
    ).rejects.toMatchObject({ code: 'CONCURRENCY_CONFLICT' });
    expect(audit.recordAudit).not.toHaveBeenCalled();
  });

  it('extends only an open request, only to a later date, with a reason', async () => {
    const extension = { version: VERSION, reason: 'large_search' };
    for (const input of [
      { version: VERSION, dueOn: '2099-02-10' },
      { ...extension, dueOn: '2099-02-31' },
      { ...extension, dueOn: '2099-02-10', reason: 'other' },
    ]) {
      await expect(asStaff(() => extendRightsRequest(ID, input))).rejects.toMatchObject({
        name: 'ZodError',
      });
    }
    script.results.push([stored()]);
    await expect(
      asStaff(() => extendRightsRequest(ID, { ...extension, dueOn: '2099-01-10' })),
    ).rejects.toBeInstanceOf(RightsRequestDueDateError);
    // Later than the old due date, but already past.
    script.results.push([stored({ dueOn: '2026-01-10' })]);
    await expect(
      asStaff(() => extendRightsRequest(ID, { ...extension, dueOn: '2026-01-11' })),
    ).rejects.toBeInstanceOf(RightsRequestDueDateError);
    script.results.push([stored({ status: 'completed' })]);
    await expect(
      asStaff(() => extendRightsRequest(ID, { ...extension, dueOn: '2099-02-10' })),
    ).rejects.toBeInstanceOf(RightsRequestWorkflowError);
    expect(script.writes).toEqual([]);

    script.results.push([stored()], [{ id: ID }], [stored({ dueOn: '2099-02-10' })]);
    await asStaff(() => extendRightsRequest(ID, { ...extension, dueOn: '2099-02-10' }));
    expect(script.writes[0]?.payload).toMatchObject({
      dueOn: '2099-02-10',
      extensionReason: 'large_search',
      extensionNote: null,
    });
    expect(script.writes[0]?.payload).not.toHaveProperty('originalDueOn');
    expectAuditedInTransaction('rights_request.extended');
  });
});

describe('rights-request filters', () => {
  it('ignores a mistyped page address but refuses a bad API filter', async () => {
    expect(
      pageFiltersSchema.parse({ type: 'access', status: 'all', due: ['x'], extra: '1' }),
    ).toEqual({ type: 'access' });
    await expect(
      asStaff(() => listRightsRequests({ status: 'nonsense' } as never)),
    ).rejects.toMatchObject({ name: 'ZodError' });
  });
});
