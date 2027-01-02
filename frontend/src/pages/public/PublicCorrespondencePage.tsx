import { useEffect } from 'react';
import { useParams } from 'react-router-dom';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import { usePageData } from '@/lib/api';

const PUBLIC_KEY_UNAVAILABLE_MESSAGE =
  "This page can't be shown right now. The organisation's encryption key is unavailable. Contact the organisation.";

export interface PublicCorrespondenceView {
  organisationName: string;
  subject: string;
  body: string;
  expiresAt: string;
  kind: string;
  certificateAvailable: boolean;
}

export interface PublicCorrespondencePageData {
  status?: 'ok' | 'invalid' | 'key_unavailable';
  letter?: PublicCorrespondenceView | null;
  message?: string | null;
}

/**
 * Applicant letter page. Rendered inside `MinimalPublicLayout`.
 *
 * The token is the only capability. The page shows the letter stored on the
 * case. It does not decide anything about the person.
 */
export function PublicCorrespondencePage() {
  const { token = '' } = useParams<{ token: string }>();

  const apiPath = token
    ? `/api/page-data/public-correspondence/${encodeURIComponent(token)}`
    : null;
  const { data, loading, error } = usePageData<PublicCorrespondencePageData>(apiPath, {
    skipRedirect: true,
  });

  const subject = data?.letter?.subject;
  useEffect(() => {
    document.title = subject ? `${subject} · BlakPath` : 'Correspondence · BlakPath';
  }, [subject]);

  if (loading) {
    return <PageSkeleton />;
  }

  const unavailable =
    data?.status === 'key_unavailable'
      ? (data.message ?? PUBLIC_KEY_UNAVAILABLE_MESSAGE)
      : error?.kind === 'key_unavailable'
        ? PUBLIC_KEY_UNAVAILABLE_MESSAGE
        : null;

  if (unavailable) {
    return (
      <article className="border-border bg-surface rounded-xl border p-6">
        <h1 className="text-xl font-semibold">This letter can&apos;t be shown</h1>
        <p className="text-muted-foreground mt-2 text-sm">{unavailable}</p>
      </article>
    );
  }

  const letter = data?.status === 'invalid' || error ? null : (data?.letter ?? null);

  if (!letter) {
    return (
      <article className="border-border bg-surface rounded-xl border p-6">
        <h1 className="text-xl font-semibold">This link is not valid</h1>
        <p className="text-muted-foreground mt-2 text-sm">
          It may have expired, or it may have been typed incorrectly. Contact the
          organisation that wrote to you if you still need the letter.
        </p>
      </article>
    );
  }

  const expires = new Date(letter.expiresAt).toLocaleDateString('en-AU', {
    dateStyle: 'long',
    timeZone: 'Australia/Sydney',
  });

  return (
    <article className="border-border bg-surface rounded-xl border p-6">
      <p className="text-muted-foreground text-sm">{letter.organisationName}</p>
      <h1 className="mt-2 text-2xl font-semibold tracking-tight">{letter.subject}</h1>
      <pre className="mt-6 text-sm whitespace-pre-wrap">{letter.body}</pre>
      {letter.kind === 'certificate' && letter.certificateAvailable ? (
        <p className="mt-6">
          <a
            className="text-primary font-semibold underline-offset-4 hover:underline"
            href={`/api/public/correspondence/${encodeURIComponent(token)}/certificate`}
          >
            Download certificate
          </a>
        </p>
      ) : null}
      {letter.kind === 'certificate' && !letter.certificateAvailable ? (
        <p className="text-muted-foreground mt-6 text-sm">
          The certificate is no longer available from this link.
        </p>
      ) : null}
      <p className="text-muted-foreground mt-8 text-sm">
        This link expires on {expires}. This letter records what people in the
        organisation decided to send. BlakPath does not determine Aboriginality.
      </p>
    </article>
  );
}

export default PublicCorrespondencePage;
