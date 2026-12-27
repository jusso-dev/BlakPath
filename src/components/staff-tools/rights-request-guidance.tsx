import Link from 'next/link';
import { Alert } from '@/components/ui/alert';
import type { RightsRequestDetail } from '@/domains/rights-requests/types';

const linkClass = 'text-primary underline underline-offset-4';

/** Plain escalation text. General information only, with no invented contacts. */
export function ComplaintGuidance() {
  return (
    <Alert tone="info" title="If the person is not satisfied">
      <p>
        They should raise the complaint with your organisation first, so you have a chance
        to respond.
      </p>
      <p className="mt-2">
        If that does not resolve it, they may be able to complain to the Office of the
        Australian Information Commissioner (OAIC). Depending on your organisation, a
        state or territory privacy regulator may apply instead.
      </p>
    </Alert>
  );
}

/** What the register does not do for each request type, and where staff do it. */
export function RequestGuidance({ request }: { request: RightsRequestDetail }) {
  switch (request.requestType) {
    case 'complaint':
      return <ComplaintGuidance />;
    case 'access':
      return (
        <Alert tone="info" title="Giving access">
          {request.applicationId && request.applicationReference ? (
            <p>
              <Link className={linkClass} href={`/applications/${request.applicationId}`}>
                Open case {request.applicationReference}
              </Link>{' '}
              and use “Individual rights export (APP 12)” to prepare the person’s
              information. Completing this request does not send anything.
            </p>
          ) : (
            <p>
              There is no case here to export from. Completing this request does not send
              anything.
            </p>
          )}
        </Alert>
      );
    case 'correction':
      return (
        <Alert tone="info" title="Making a correction">
          Completing this request does not change any record. Correct the case or person
          record itself, then record the outcome here.
        </Alert>
      );
    case 'consent_withdrawal':
      return (
        <Alert tone="info" title="Withdrawing consent">
          Completing this request does not withdraw a consent.{' '}
          <Link className={linkClass} href="/consents">
            Withdraw it under Consents
          </Link>
          , then record the outcome here.
        </Alert>
      );
    default: {
      const unreachable: never = request.requestType;
      return unreachable;
    }
  }
}
