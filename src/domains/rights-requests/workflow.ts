import type { RightsRequestStatus } from './vocabulary';

/**
 * Rights-request status flow: pure, and moved only by a person.
 *
 * received → in_progress → completed | refused | withdrawn. The last three are
 * final. No timer, job or rule moves a request, and nothing here decides one.
 */

const NEXT_STATUSES: Record<RightsRequestStatus, readonly RightsRequestStatus[]> = {
  received: ['in_progress'],
  in_progress: ['completed', 'refused', 'withdrawn'],
  completed: [],
  refused: [],
  withdrawn: [],
};

/** Statuses that still need a response, so they can be due soon or overdue. */
export const OPEN_STATUSES = [
  'received',
  'in_progress',
] as const satisfies readonly RightsRequestStatus[];

export function isOpenStatus(status: RightsRequestStatus): boolean {
  return (OPEN_STATUSES as readonly RightsRequestStatus[]).includes(status);
}

export function nextStatuses(from: RightsRequestStatus): readonly RightsRequestStatus[] {
  return NEXT_STATUSES[from];
}

/** The move is not legal from the request's current status. */
export class RightsRequestWorkflowError extends Error {
  readonly code = 'INVALID_TRANSITION' as const;
  constructor() {
    super('That step is not available from the current status.');
    this.name = 'RightsRequestWorkflowError';
  }
}

export function assertTransition(
  from: RightsRequestStatus,
  to: RightsRequestStatus,
): void {
  if (!NEXT_STATUSES[from].includes(to)) throw new RightsRequestWorkflowError();
}

/** An extension must move the due date later, to a day that has not passed. */
export class RightsRequestDueDateError extends Error {
  readonly code = 'DUE_DATE_NOT_LATER' as const;
  constructor() {
    super('Choose a date after the current due date that has not already passed.');
    this.name = 'RightsRequestDueDateError';
  }
}
