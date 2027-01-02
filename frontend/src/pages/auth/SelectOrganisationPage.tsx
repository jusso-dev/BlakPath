import { Building2 } from 'lucide-react';
import { useEffect } from 'react';
import { useNavigate, useSearchParams } from 'react-router-dom';
import Link from 'next/link';
import { ErrorPanel } from '@/components/errors/error-panel';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import {
  OrganisationPicker,
  type PickerOrganisation,
} from '@/components/tenancy/organisation-picker';
import { OrganisationUnavailable } from '@/components/tenancy/organisation-unavailable';
import { Alert } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import { usePageData } from '@/lib/api';
import { POST_SIGN_IN_PATH } from '@/lib/auth/landing';
import { safeReturnTo, signInPath } from '@/lib/auth/return-to';

export interface SelectOrganisationPageData {
  signedIn?: boolean;
  organisations: PickerOrganisation[];
  activeOrganisationId: string | null;
  hasUnavailableMembership?: boolean;
  unavailable?: boolean;
}

/**
 * A pre-tenant route, intentionally outside the guarded staff route group.
 * `returnTo` (the page a fresh or expired session was heading for) is
 * validated, then used as the destination once an organisation is chosen.
 * `choose=1` shows the picker even when an organisation is already active.
 */
export function SelectOrganisationPage() {
  const navigate = useNavigate();
  const [searchParams] = useSearchParams();
  const choose = searchParams.get('choose');
  const returnTo = safeReturnTo(searchParams.get('returnTo'), POST_SIGN_IN_PATH);

  useEffect(() => {
    document.title = 'Choose an organisation — BlakPath';
  }, []);

  const { data, loading, error, reload } = usePageData<SelectOrganisationPageData>(
    '/api/page-data/select-organisation',
    { skipRedirect: true },
  );

  const organisations = data?.organisations ?? [];
  const activeOrganisationId = data?.activeOrganisationId ?? null;
  const isSignedOut =
    !loading && (error?.kind === 'unauthorized' || data?.signedIn === false);
  const isMfaRequired = !loading && error?.kind === 'mfa_required';

  const shouldRedirectToReturn =
    !loading &&
    !error &&
    !isSignedOut &&
    choose !== '1' &&
    Boolean(activeOrganisationId) &&
    organisations.some((org) => org.organisationId === activeOrganisationId);

  useEffect(() => {
    if (isMfaRequired) {
      void navigate('/mfa/enrol', { replace: true });
      return;
    }
    if (shouldRedirectToReturn) {
      void navigate(returnTo, { replace: true });
    }
  }, [isMfaRequired, shouldRedirectToReturn, navigate, returnTo]);

  if (loading || shouldRedirectToReturn || isMfaRequired) {
    return (
      <div className="bg-surface-muted flex min-h-dvh items-center justify-center px-4 py-12">
        <main
          id="main-content"
          tabIndex={-1}
          className="border-border bg-surface w-full max-w-xl rounded-xl border p-6 shadow-md sm:p-8"
        >
          <PageSkeleton />
        </main>
      </div>
    );
  }

  if (isSignedOut) {
    return (
      <div className="bg-surface-muted flex min-h-dvh items-center justify-center px-4 py-12">
        <main
          id="main-content"
          tabIndex={-1}
          className="border-border bg-surface w-full max-w-xl rounded-xl border p-6 shadow-md sm:p-8"
        >
          <Alert tone="info" title="Please sign in">
            <p>You need to sign in before choosing an organisation.</p>
            <div className="mt-4">
              <Button asChild variant="primary" size="sm">
                <Link href={signInPath(returnTo)}>Sign in</Link>
              </Button>
            </div>
          </Alert>
        </main>
      </div>
    );
  }

  if (
    error?.kind === 'organisation_unavailable' ||
    data?.unavailable ||
    (organisations.length === 0 && Boolean(data?.hasUnavailableMembership))
  ) {
    return <OrganisationUnavailable />;
  }

  if (error) {
    return (
      <div className="bg-surface-muted flex min-h-dvh items-center justify-center px-4 py-12">
        <main
          id="main-content"
          tabIndex={-1}
          className="border-border bg-surface w-full max-w-xl rounded-xl border p-6 shadow-md sm:p-8"
        >
          <ErrorPanel
            status={error.status > 0 ? `Error ${error.status}` : 'Connection error'}
            title="We could not load your organisations"
            actions={
              <Button type="button" onClick={reload}>
                Try again
              </Button>
            }
          >
            <p>{error.message}</p>
          </ErrorPanel>
        </main>
      </div>
    );
  }

  return (
    <div className="bg-surface-muted flex min-h-dvh items-center justify-center px-4 py-12">
      <main
        id="main-content"
        tabIndex={-1}
        className="border-border bg-surface w-full max-w-xl rounded-xl border p-6 shadow-md sm:p-8"
      >
        <p className="text-lg font-semibold tracking-tight">
          <span className="text-primary">Blak</span>Path
        </p>
        <h1 className="mt-8 text-2xl font-semibold tracking-tight">
          Choose an organisation
        </h1>
        <p className="text-muted-foreground mt-2">
          Pick the organisation you&apos;re working with today. You can switch at any
          time.
        </p>

        <div className="mt-8">
          {organisations.length === 0 ? (
            <Alert tone="info" title="No organisations yet">
              <div className="flex items-start gap-3">
                <Building2
                  className="text-muted-foreground mt-0.5 size-5 shrink-0"
                  aria-hidden="true"
                />
                <p>
                  You&apos;re not a member of an organisation yet. Ask an administrator to
                  send you an invitation.
                </p>
              </div>
            </Alert>
          ) : (
            <OrganisationPicker
              organisations={organisations.map((org) => ({
                organisationId: org.organisationId,
                organisationName: org.organisationName,
                slug: org.slug,
              }))}
              activeOrganisationId={activeOrganisationId}
              returnTo={returnTo}
            />
          )}
        </div>
      </main>
    </div>
  );
}

export default SelectOrganisationPage;
