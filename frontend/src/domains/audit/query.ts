import type { AuditResult } from './events';

/**
 * Pure client-safe audit log query helpers and types.
 * Zero server or database imports.
 */

export const AUDIT_LOG_PAGE_DEFAULT = 50;
export const AUDIT_LOG_PAGE_MAX = 100;
export const AUDIT_EXPORT_MAX_ROWS = 5000;

export const AUDIT_MONTHLY_REVIEW_CHECKS = [
  {
    id: 'denials',
    title: 'Permission denials',
    body: 'Filter the month to denials. Each row is a recorded refusal. Follow up anything unexplained with the person involved. The log does not decide whether someone is Aboriginal.',
  },
  {
    id: 'break-glass',
    title: 'Break-glass',
    body: 'Filter break-glass events. Every activation needs a human review once the access window ends. This screen does not approve or close break-glass by itself.',
  },
  {
    id: 'exports',
    title: 'Exports',
    body: 'Filter the actions export.downloaded and audit.exported. Confirm each bulk take of records was expected.',
  },
  {
    id: 'cases',
    title: 'Case sample',
    body: 'Pick cases the organisation worked on and filter by case id. Check that views and changes match the file. Outcomes stay human acts.',
  },
  {
    id: 'administrators',
    title: 'Administrators',
    body: 'Filter by each organisation administrator. Confirm the actions match their role.',
  },
  {
    id: 'integrity',
    title: 'Chain integrity',
    body: 'Look for audit.chain_verified or audit.divergence_detected in the month. A divergence is an incident. Do not edit audit rows.',
  },
  {
    id: 'record',
    title: 'Record the review',
    body: 'Record who completed this month’s checklist, whether it raised findings, and how many. Follow-up detail stays outside the audit log, which holds no free text. That acknowledgement is itself an audit event.',
  },
  {
    id: 'operators',
    title: 'Operator access is separate',
    body: 'AWS, database and cluster access is not in this tenant log. Operators review that access quarterly under the privileged-access process. This checklist does not replace it.',
  },
] as const;

export interface AuditLogFilters {
  readonly caseId?: string;
  readonly actorUserId?: string;
  readonly action?: string;
  readonly from?: Date | string;
  readonly to?: Date | string;
  readonly fromInput?: string;
  readonly toInput?: string;
  readonly breakGlass: boolean;
  readonly denials: boolean;
  readonly limit: number;
  readonly offset: number;
}

export interface AuditLogEntry {
  readonly id: string;
  readonly timestamp: string;
  readonly actorUserId: string | null;
  readonly actorName: string | null;
  readonly actingRole: string | null;
  readonly action: string;
  readonly resourceType: string;
  readonly resourceId: string | null;
  readonly result: AuditResult;
  readonly reason: string | null;
}

export interface AuditLogPage {
  readonly items: readonly AuditLogEntry[];
  readonly total: number;
  readonly limit: number;
  readonly offset: number;
  readonly filters: AuditLogFilters;
}

export function toAuditQueryString(
  filters: Pick<
    AuditLogFilters,
    | 'caseId'
    | 'actorUserId'
    | 'action'
    | 'fromInput'
    | 'toInput'
    | 'breakGlass'
    | 'denials'
    | 'limit'
    | 'offset'
  >,
  options?: { readonly includePaging?: boolean },
): string {
  const params = new URLSearchParams();
  if (filters.caseId) params.set('case', filters.caseId);
  if (filters.actorUserId) params.set('user', filters.actorUserId);
  if (filters.action) params.set('action', filters.action);
  if (filters.fromInput) params.set('from', filters.fromInput);
  if (filters.toInput) params.set('to', filters.toInput);
  if (filters.breakGlass) params.set('breakGlass', '1');
  if (filters.denials) params.set('denials', '1');
  if (options?.includePaging) {
    if (filters.offset > 0) params.set('offset', String(filters.offset));
    if (filters.limit !== AUDIT_LOG_PAGE_DEFAULT) {
      params.set('limit', String(filters.limit));
    }
  }
  return params.toString();
}
