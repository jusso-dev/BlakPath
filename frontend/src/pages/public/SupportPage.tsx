import { useEffect } from 'react';
import Link from 'next/link';
import { Button } from '@/components/ui/button';

export function SupportPage() {
  useEffect(() => {
    document.title = 'Support · BlakPath';
  }, []);

  return (
    <main
      id="main-content"
      tabIndex={-1}
      className="mx-auto w-full max-w-3xl px-4 py-16 sm:px-6"
    >
      <h1 className="text-3xl font-semibold tracking-tight">Support</h1>
      <div className="text-muted-foreground mt-6 space-y-6 leading-7">
        <section aria-labelledby="support-applicants" className="space-y-2">
          <h2 id="support-applicants" className="text-foreground text-lg font-semibold">
            Applicants and community members
          </h2>
          <p>
            For questions about an application, supporting evidence, a Sorry Business
            communication pause, or a certificate, contact the organisation managing the
            matter. They are the authorised people who explain their process and make
            decisions.
          </p>
          <p>
            You can look up participating organisations at{' '}
            <Link
              href="/organisations"
              className="text-primary underline underline-offset-4"
            >
              Find an organisation
            </Link>{' '}
            or check a certificate code at{' '}
            <Link href="/verify" className="text-primary underline underline-offset-4">
              Verify a certificate
            </Link>
            .
          </p>
        </section>

        <section aria-labelledby="support-staff" className="space-y-2">
          <h2 id="support-staff" className="text-foreground text-lg font-semibold">
            Organisation staff and committee members
          </h2>
          <p>
            Sign in to view your organisation&rsquo;s applications, meetings, and
            notifications. Never send sensitive documents, identity records, or
            credentials through an unverified channel.
          </p>
          <p>
            For encryption key controls or urgent key revocation steps, review{' '}
            <Link
              href="/key-custody"
              className="text-primary underline underline-offset-4"
            >
              Key custody
            </Link>
            . For privacy, accessibility, or usage questions, see{' '}
            <Link href="/privacy" className="text-primary underline underline-offset-4">
              Privacy
            </Link>
            ,{' '}
            <Link
              href="/accessibility"
              className="text-primary underline underline-offset-4"
            >
              Accessibility
            </Link>
            , and{' '}
            <Link href="/terms" className="text-primary underline underline-offset-4">
              Terms of use
            </Link>
            .
          </p>
        </section>
      </div>
      <Button asChild className="mt-8">
        <Link href="/sign-in">Staff sign in</Link>
      </Button>
    </main>
  );
}

export default SupportPage;
