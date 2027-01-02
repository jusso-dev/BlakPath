import { useEffect } from 'react';
import { useParams } from 'react-router-dom';
import Link from 'next/link';
import { ErrorPanel } from '@/components/errors/error-panel';
import { StartApplicationForm } from '@/components/portal/start-application-form';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import { Button } from '@/components/ui/button';
import { usePageData } from '@/lib/api';

export interface OrganisationApplyPageData {
  organisation: {
    id: string;
    name: string;
    organisationType: string | null;
    slug: string;
  } | null;
  signedIn: boolean;
}

export function OrganisationApplyPage() {
  const { slug } = useParams<{ slug: string }>();

  useEffect(() => {
    document.title = 'Start an application · BlakPath';
  }, []);

  const apiPath = slug
    ? `/api/page-data/organisations/${encodeURIComponent(slug)}/apply`
    : null;
  const { data, loading, error, reload } = usePageData<OrganisationApplyPageData>(
    apiPath,
    {
      skipRedirect: true,
    },
  );

  if (loading) {
    return (
      <main
        id="main-content"
        tabIndex={-1}
        className="mx-auto w-full max-w-3xl px-4 py-16 sm:px-6"
      >
        <PageSkeleton />
      </main>
    );
  }

  if (error && error.kind !== 'not_found') {
    return (
      <main
        id="main-content"
        tabIndex={-1}
        className="mx-auto w-full max-w-3xl px-4 py-16 sm:px-6"
      >
        <ErrorPanel
          status={error.status > 0 ? `Error ${error.status}` : 'Connection error'}
          title="We could not load this page"
          actions={
            <Button type="button" onClick={reload}>
              Try again
            </Button>
          }
        >
          <p>{error.message}</p>
        </ErrorPanel>
      </main>
    );
  }

  const organisation = data?.organisation ?? null;

  if (!organisation) {
    return (
      <main
        id="main-content"
        tabIndex={-1}
        className="mx-auto w-full max-w-3xl px-4 py-16 sm:px-6"
      >
        <h1 className="text-3xl font-semibold tracking-tight">
          Applications are not open
        </h1>
        <p className="text-muted-foreground mt-4 leading-7">
          This organisation is not taking applications through BlakPath at the moment.
        </p>
        <p className="mt-6">
          <Link
            href="/organisations"
            className="font-medium underline underline-offset-4"
          >
            Back to organisations
          </Link>
        </p>
      </main>
    );
  }

  const returnTo = `/organisations/${organisation.slug}/apply`;

  return (
    <main
      id="main-content"
      tabIndex={-1}
      className="mx-auto w-full max-w-3xl px-4 py-16 sm:px-6"
    >
      <h1 className="text-3xl font-semibold tracking-tight">Start an application</h1>
      <p className="mt-3 text-lg">{organisation.name}</p>
      <div className="text-muted-foreground mt-4 space-y-4 leading-7">
        <p>
          You can start an application with {organisation.name}. People at that
          organisation look at it. BlakPath does not decide the outcome, and it does not
          determine Aboriginality.
        </p>
        <p>
          If you do not have an account yet, ask the organisation to invite you. Accounts
          are invitation only.
        </p>
      </div>
      {data?.signedIn ? (
        <StartApplicationForm
          slug={organisation.slug}
          organisationName={organisation.name}
        />
      ) : (
        <div className="mt-8">
          <Button asChild>
            <Link href={`/sign-in?returnTo=${encodeURIComponent(returnTo)}`}>
              Sign in to start
            </Link>
          </Button>
        </div>
      )}
    </main>
  );
}

export default OrganisationApplyPage;
