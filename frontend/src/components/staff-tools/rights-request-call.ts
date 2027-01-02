import type { RightsRequestDetail } from '@/domains/rights-requests/types';

/** A failed register call, with the stable API code so a form can place the error. */
export class RightsRequestCallError extends Error {
  readonly status: number | null;
  readonly code: string | null;

  constructor(message: string, status: number | null = null, code: string | null = null) {
    super(message);
    this.name = 'RightsRequestCallError';
    this.status = status;
    this.code = code;
  }
}

function messageFor(status: number, code: string | null): string {
  switch (code) {
    case 'CONCURRENCY_CONFLICT':
      return 'Someone else updated this request while you had it open. The latest details are shown now. Check them, then try again.';
    case 'INVALID_TRANSITION':
      return 'That step is not available from the current status.';
    case 'DUE_DATE_NOT_LATER':
      return 'Choose a date after the current due date that has not already passed.';
    default:
      break;
  }
  if (status === 403) {
    return 'Your role does not allow that action, or the record is no longer available.';
  }
  if (status === 400) return 'Check the details and try again.';
  return 'That did not work. Refresh the page and try again.';
}

/**
 * Call the rights-request API. Messages are fixed phrases, never server text.
 * `staffJson` drops the error code, and these forms need it to tell a lost
 * race from a bad date.
 */
export async function callRightsRequests(
  path: string,
  body?: Record<string, unknown>,
): Promise<RightsRequestDetail> {
  let response: Response;
  try {
    response = await fetch(`/api/rights-requests${path}`, {
      ...(body
        ? {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify(body),
          }
        : {}),
    });
  } catch {
    throw new RightsRequestCallError(
      'That did not work. Check your connection and try again.',
    );
  }
  const payload = (await response.json().catch(() => null)) as {
    code?: unknown;
    rightsRequest?: RightsRequestDetail;
  } | null;
  if (!response.ok || !payload?.rightsRequest) {
    const code = typeof payload?.code === 'string' ? payload.code : null;
    throw new RightsRequestCallError(
      messageFor(response.status, code),
      response.status,
      code,
    );
  }
  return payload.rightsRequest;
}

/** Move focus to the first control with an error, in the order given. */
export function focusFirstError(
  errors: Readonly<Record<string, string | undefined>>,
  controlIds: readonly (readonly [field: string, id: string])[],
): void {
  const first = controlIds.find(([field]) => errors[field]);
  if (first) document.getElementById(first[1])?.focus();
}
