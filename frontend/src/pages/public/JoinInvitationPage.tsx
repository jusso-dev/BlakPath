import { useEffect } from 'react';
import { useParams } from 'react-router-dom';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import { MembershipInvitationAcceptance } from '@/components/tenancy/membership-invitation-acceptance';
import type { MembershipInvitationPreview } from '@/domains/memberships';
import { usePageData } from '@/lib/api';

export interface JoinInvitationPageData {
  preview: MembershipInvitationPreview | null;
  signedIn: boolean;
  signedInEmail: string | null;
  emailVerified: boolean;
}

export function JoinInvitationPage() {
  const { token = '' } = useParams<{ token: string }>();

  useEffect(() => {
    document.title = 'Organisation invitation — BlakPath';
  }, []);

  const apiPath = token ? `/api/page-data/join/${encodeURIComponent(token)}` : null;
  const { data, loading, error } = usePageData<JoinInvitationPageData>(apiPath, {
    skipRedirect: true,
  });

  if (loading) {
    return (
      <main
        id="main-content"
        tabIndex={-1}
        className="bg-surface-muted flex min-h-dvh items-center justify-center px-4 py-12"
      >
        <div className="w-full max-w-xl">
          <PageSkeleton />
        </div>
      </main>
    );
  }

  return (
    <main
      id="main-content"
      tabIndex={-1}
      className="bg-surface-muted flex min-h-dvh items-center justify-center px-4 py-12"
    >
      <div className="w-full max-w-xl">
        <p className="mb-6 text-lg font-semibold tracking-tight">
          <span className="text-primary">Blak</span>Path
        </p>
        <MembershipInvitationAcceptance
          token={token}
          preview={error ? null : (data?.preview ?? null)}
          signedIn={Boolean(data?.signedIn)}
          signedInEmail={data?.signedInEmail ?? null}
          emailVerified={Boolean(data?.emailVerified)}
        />
      </div>
    </main>
  );
}

export default JoinInvitationPage;
