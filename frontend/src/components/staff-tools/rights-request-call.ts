import type { RightsRequestDetail } from '@/domains/rights-requests/types';
import { withStepUp } from '@/lib/auth/step-up-flow';

export interface RightsErasureResult {
  readonly rightsRequestId: string;
  readonly applicationId: string;
  readonly anonymisedAt: string;
  readonly evidenceAnonymised: number;
  readonly formResponsesAnonymised: number;
  readonly familyLinksAnonymised: number;
}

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
    case 'ERASURE_BLOCKED_LEGAL_HOLD':
      return 'Erasure cannot proceed because an active legal hold applies to this record. Release the legal hold first, or record a refusal.';
    case 'ERASURE_BLOCKED_OFFICIAL_RECORD':
      return 'Erasure cannot proceed because this case is an official record (decided case, finalised decision, or issued certificate) and must be preserved.';
    case 'NO_LINKED_APPLICATION':
      return 'No application is linked to this request. Link an application before continuing.';
    default:
      break;
  }
  if (status === 401) {
    return 'Confirm it is you to complete this sensitive action. You stay signed in.';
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

/** Download an audited APP 12 subject access bundle PDF for a rights request. */
export async function downloadRightsRequestBundle(
  requestId: string,
  options?: {
    includeDeceasedNames?: boolean;
    reauthenticate?: () => Promise<boolean>;
  },
): Promise<{ filename: string }> {
  const query = options?.includeDeceasedNames ? '?includeDeceasedNames=true' : '';
  const url = `/api/rights-requests/${requestId}/bundle${query}`;
  const send = () => fetch(url);
  let response: Response;
  try {
    response = options?.reauthenticate
      ? await withStepUp(send, options.reauthenticate)
      : await send();
  } catch {
    throw new RightsRequestCallError(
      'The subject bundle could not be downloaded. Check your connection and try again.',
    );
  }
  if (!response.ok) {
    const payload = (await response.json().catch(() => null)) as {
      code?: unknown;
    } | null;
    const code = typeof payload?.code === 'string' ? payload.code : null;
    throw new RightsRequestCallError(
      messageFor(response.status, code),
      response.status,
      code,
    );
  }
  const blob = await response.blob();
  const disposition = response.headers.get('Content-Disposition') ?? '';
  const match = disposition.match(/filename="([^"]+)"/);
  const filename = match?.[1] ?? `subject-access-${requestId}.pdf`;

  if (typeof URL.createObjectURL === 'function') {
    const objectUrl = URL.createObjectURL(blob);
    try {
      const anchor = document.createElement('a');
      anchor.href = objectUrl;
      anchor.download = filename;
      document.body.appendChild(anchor);
      anchor.click();
      anchor.remove();
    } finally {
      if (typeof URL.revokeObjectURL === 'function') {
        URL.revokeObjectURL(objectUrl);
      }
    }
  }
  return { filename };
}

/** Execute guarded PII erasure for an open erasure rights request. */
export async function executeRightsRequestErasure(
  requestId: string,
  options?: {
    reauthenticate?: () => Promise<boolean>;
  },
): Promise<RightsErasureResult> {
  const url = `/api/rights-requests/${requestId}/erasure`;
  const send = () =>
    fetch(url, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
    });
  let response: Response;
  try {
    response = options?.reauthenticate
      ? await withStepUp(send, options.reauthenticate)
      : await send();
  } catch {
    throw new RightsRequestCallError(
      'Erasure could not be completed. Check your connection and try again.',
    );
  }
  const payload = (await response.json().catch(() => null)) as {
    code?: unknown;
    erasure?: RightsErasureResult;
  } | null;
  if (!response.ok || !payload?.erasure) {
    const code = typeof payload?.code === 'string' ? payload.code : null;
    throw new RightsRequestCallError(
      messageFor(response.status, code),
      response.status,
      code,
    );
  }
  return payload.erasure;
}

/** Move focus to the first control with an error, in the order given. */
export function focusFirstError(
  errors: Readonly<Record<string, string | undefined>>,
  controlIds: readonly (readonly [field: string, id: string])[],
): void {
  const first = controlIds.find(([field]) => errors[field]);
  if (first) document.getElementById(first[1])?.focus();
}
