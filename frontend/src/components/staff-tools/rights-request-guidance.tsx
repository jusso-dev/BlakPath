import Link from 'next/link';
import { Alert } from '@/components/ui/alert';
import type { RightsRequestDetail } from '@/domains/rights-requests/types';

const linkClass = 'text-primary underline underline-offset-4';

/** Plain-language escalation text matching APP 1 and #46. */
export function ComplaintGuidance() {
  return (
    <Alert tone="info" title="If the person is not satisfied">
      <p>
        They should raise the privacy complaint with your organisation first, so you have
        a chance to respond.
      </p>
      <p className="mt-2">
        If that does not resolve it, they may escalate to the Office of the Australian
        Information Commissioner (OAIC) at{' '}
        <a
          className={linkClass}
          href="https://www.oaic.gov.au"
          target="_blank"
          rel="noopener noreferrer"
        >
          oaic.gov.au
        </a>{' '}
        or on 1300 363 992. Depending on your organisation, a state or territory privacy
        regulator may apply instead.
      </p>
    </Alert>
  );
}

/** What the register does for each request type, and where staff act next. */
export function RequestGuidance({ request }: { request: RightsRequestDetail }) {
  switch (request.requestType) {
    case 'complaint':
      return <ComplaintGuidance />;
    case 'access':
      return (
        <Alert tone="info" title="Giving access (APP 12)">
          {request.applicationId || request.clientId ? (
            <p>
              Use “Download subject bundle (PDF)” below to compile the person’s APP 12
              personal information bundle
              {request.applicationId && request.applicationReference ? (
                <>
                  , or{' '}
                  <Link
                    className={linkClass}
                    href={`/applications/${request.applicationId}`}
                  >
                    open case {request.applicationReference}
                  </Link>
                </>
              ) : null}
              . Completing this request does not send anything automatically.
            </p>
          ) : (
            <p>
              There is no linked case or person record to export from. Completing this
              request does not send anything automatically.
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
    case 'erasure':
      return (
        <Alert tone="info" title="Erasing personal information">
          Executing erasure anonymises personal information on the linked draft case, its
          evidence metadata, form responses, and family links. Official records (decided
          cases, finalised decisions, or issued certificates) and any records under an
          active legal hold are always preserved and cannot be erased.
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
