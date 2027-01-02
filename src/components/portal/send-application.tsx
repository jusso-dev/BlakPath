'use client';

import { useRouter } from 'next/navigation';
import { useEffect, useRef, useState } from 'react';
import { Alert } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import { useHydrated } from '@/lib/hooks/use-hydrated';

/**
 * Send a started application to the organisation. Until then nobody there is
 * working on it, so this has to be plain and easy to find. Stays on the page
 * after sending to say that it worked.
 */
export function SendApplication({
  applicationId,
  canSend,
}: {
  applicationId: string;
  /** Started and not yet sent. */
  canSend: boolean;
}) {
  const router = useRouter();
  const [sent, setSent] = useState(false);
  const [pending, setPending] = useState(false);
  const hydrated = useHydrated();
  const [error, setError] = useState<string | null>(null);
  const confirmation = useRef<HTMLDivElement>(null);

  // The button that had the keyboard is gone once it has been sent.
  useEffect(() => {
    if (sent) confirmation.current?.focus();
  }, [sent]);

  async function send() {
    setPending(true);
    setError(null);
    try {
      const response = await fetch(`/api/applications/${applicationId}`, {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ operation: 'transition', action: 'submit' }),
      });
      if (!response.ok) {
        setError('Your application was not sent. Refresh the page and try again.');
        return;
      }
      setSent(true);
      router.refresh();
    } catch {
      setError('Your application was not sent. Check your connection and try again.');
    } finally {
      setPending(false);
    }
  }

  if (sent) {
    return (
      <div ref={confirmation} tabIndex={-1} className="mt-6 outline-none">
        <Alert tone="success" role="status" title="Application sent">
          The organisation has your application now. You can come back here to see what
          they record, and to send documents.
        </Alert>
      </div>
    );
  }
  if (!canSend) return null;

  return (
    <section
      className="border-primary mt-6 rounded-lg border-2 p-4"
      aria-labelledby="send-application"
    >
      <h2 id="send-application" className="text-lg font-semibold">
        Send your application
      </h2>
      <p className="mt-2">
        You have started this application, but the organisation has not been told about it
        yet. Send it when you are ready.
      </p>
      <p className="text-muted-foreground mt-2 text-sm">
        You do not need every document first. You can still send documents afterwards.
      </p>
      {error ? (
        <Alert tone="destructive" role="alert" title="Not sent" className="mt-3">
          {error}
        </Alert>
      ) : null}
      <Button
        type="button"
        className="mt-4"
        disabled={!hydrated || pending}
        onClick={() => void send()}
      >
        {pending ? 'Sending…' : 'Send to the organisation'}
      </Button>
    </section>
  );
}
