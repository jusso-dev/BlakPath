import { useEffect } from 'react';
import { useNavigate } from 'react-router-dom';
import { SecuritySettings } from '@/components/auth/security-settings';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import { authClient } from '@/lib/auth/client';

/**
 * Staff second-factor enrolment.
 *
 * This page is outside the staff shell on purpose. The shell redirects here
 * when a staff account has no verified factor; hosting the form inside that
 * shell would redirect forever. The controls talk only to the auth API.
 */
export function MfaEnrolPage() {
  const navigate = useNavigate();
  const { data: session, isPending } = authClient.useSession();

  useEffect(() => {
    document.title = 'Enrol a second factor — BlakPath';
  }, []);

  useEffect(() => {
    if (!isPending && !session) {
      void navigate('/sign-in?returnTo=/mfa/enrol', { replace: true });
    }
  }, [isPending, session, navigate]);

  if (isPending) {
    return (
      <div className="bg-surface-muted flex min-h-dvh justify-center px-4 py-12">
        <main
          id="main-content"
          tabIndex={-1}
          className="border-border bg-surface w-full max-w-2xl rounded-xl border p-6 shadow-md sm:p-8"
        >
          <PageSkeleton />
        </main>
      </div>
    );
  }

  if (!session) {
    return null;
  }

  return (
    <div className="bg-surface-muted flex min-h-dvh justify-center px-4 py-12">
      <main
        id="main-content"
        tabIndex={-1}
        className="border-border bg-surface w-full max-w-2xl rounded-xl border p-6 shadow-md sm:p-8"
      >
        <p className="text-lg font-semibold tracking-tight">
          <span className="text-primary">Blak</span>Path
        </p>
        <h1 className="mt-8 text-2xl font-semibold tracking-tight">
          Enrol a second factor
        </h1>
        <p className="text-muted-foreground mt-2">
          Staff accounts need a passkey or a confirmed authenticator app before opening
          organisation records. Add one below, then return to your work.
        </p>
        <div className="mt-8">
          <SecuritySettings />
        </div>
      </main>
    </div>
  );
}

export default MfaEnrolPage;
