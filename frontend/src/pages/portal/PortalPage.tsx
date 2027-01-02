import { useEffect } from 'react';
import Link from 'next/link';
import { ErrorPanel } from '@/components/errors/error-panel';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import { Alert } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import { usePageData } from '@/lib/api';

const PUBLIC_KEY_UNAVAILABLE_MESSAGE =
  "This page can't be shown right now. The organisation's encryption key is unavailable. Contact the organisation.";

export interface ApplicantPortalSummary {
  id: string;
  reference: string;
  applicantName: string;
  statusLabel: string;
}

export interface PortalPageData {
  applications: ApplicantPortalSummary[] | null;
}

export function PortalPage() {
  useEffect(() => {
    document.title = 'Your applications · BlakPath';
  }, []);

  const { data, loading, error, reload } = usePageData<PortalPageData>(
    '/api/page-data/portal',
    { returnTo: '/portal' },
  );

  if (loading) {
    return <PageSkeleton />;
  }

  if (error?.kind === 'key_unavailable') {
    return (
      <>
        <h1 className="text-2xl font-semibold tracking-tight">Your applications</h1>
        <div className="mt-6">
          <Alert tone="warning" role="status" title="Records are unavailable">
            {PUBLIC_KEY_UNAVAILABLE_MESSAGE}
          </Alert>
        </div>
      </>
    );
  }

  if (error && error.kind !== 'forbidden') {
    return (
      <ErrorPanel
        status={error.status > 0 ? `Error ${error.status}` : 'Connection error'}
        title="We could not load your applications"
        actions={
          <Button type="button" onClick={reload}>
            Try again
          </Button>
        }
      >
        <p>{error.message}</p>
      </ErrorPanel>
    );
  }

  const applications = error?.kind === 'forbidden' ? null : (data?.applications ?? null);

  return (
    <>
      <h1 className="text-2xl font-semibold tracking-tight">Your applications</h1>
      <p className="text-muted-foreground mt-2 max-w-2xl">
        These are applications linked to your account with this organisation. The status
        is what a person there recorded. BlakPath does not estimate timing or predict an
        outcome.
      </p>

      {applications === null ? (
        <p className="mt-8">
          This page is for people with an application on their own account. Your account
          does not include that access.
        </p>
      ) : applications.length === 0 ? (
        <div className="mt-8">
          <p>You do not have an application with this organisation yet.</p>
          <p className="mt-3">
            <Link
              href="/organisations"
              className="font-medium underline underline-offset-4"
            >
              Find an organisation
            </Link>
          </p>
        </div>
      ) : (
        <ul className="mt-8 flex flex-col gap-3">
          {applications.map((application) => (
            <li key={application.id} className="border-border rounded-lg border p-4">
              <Link
                href={`/portal/${application.id}`}
                className="font-semibold underline-offset-4 hover:underline"
              >
                {application.reference}
                <span className="mt-1 block text-sm font-normal">
                  {application.applicantName}
                </span>
                <span className="text-muted-foreground mt-1 block text-sm font-normal">
                  {application.statusLabel}
                </span>
              </Link>
            </li>
          ))}
        </ul>
      )}
    </>
  );
}

export default PortalPage;
