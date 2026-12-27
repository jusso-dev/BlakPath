'use client';

import { Ban, CheckCircle2, FileEdit, RefreshCw } from 'lucide-react';
import { useState, type FormEvent } from 'react';
import { useRouter } from 'next/navigation';
import { StepUpDialog, useStepUp } from '@/components/auth/step-up-dialog';
import { Alert } from '@/components/ui/alert';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Label } from '@/components/ui/label';
import { Textarea } from '@/components/ui/textarea';
import { readConflictMessage } from '@/lib/http/conflict-message';
import { useHydrated } from '@/lib/hooks/use-hydrated';
import { withStepUp } from '@/lib/auth/step-up-flow';

/**
 * Certificate management panel for an application (client).
 *
 * Generate a certificate from a finalised, confirmed decision, sign it (the
 * server enforces step-up), download the signed PDF, re-issue, or revoke it.
 * All actions hit the permission-checked, audited certificate routes; this
 * component uses accessible inline confirmations instead of browser dialogs.
 *
 * PRODUCT INVARIANT: a certificate attests a decision authorised humans made. No
 * control here determines Aboriginality.
 */

export interface PanelDecision {
  id: string;
  proposedOutcome: string;
  finalOutcome: string | null;
  status: string;
}

export interface PanelCertificate {
  id: string;
  reference: string;
  status: string;
  decisionId: string;
  revokedReason: string | null;
  /** Reference of the replacement, when this certificate was re-issued. */
  supersededByReference: string | null;
}

type ActiveCertificateAction =
  { kind: 'reissue'; id: string } | { kind: 'revoke'; id: string } | null;

function StatusBadge({ status }: { status: string }) {
  if (status === 'signed') {
    return (
      <Badge tone="success" icon={CheckCircle2}>
        Signed
      </Badge>
    );
  }
  if (status === 'revoked') {
    return (
      <Badge tone="destructive" icon={Ban}>
        Revoked
      </Badge>
    );
  }
  if (status === 'superseded') {
    return (
      <Badge tone="warning" icon={RefreshCw}>
        Superseded
      </Badge>
    );
  }
  return (
    <Badge tone="neutral" icon={FileEdit}>
      Draft
    </Badge>
  );
}

export function CertificatePanel({
  decisions,
  certificates,
}: {
  applicationId: string;
  decisions: PanelDecision[];
  certificates: PanelCertificate[];
}) {
  const router = useRouter();
  const stepUp = useStepUp();
  const hydrated = useHydrated();
  const [busy, setBusy] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [message, setMessage] = useState<string | null>(null);
  const [activeAction, setActiveAction] = useState<ActiveCertificateAction>(null);
  const [revokeReason, setRevokeReason] = useState('');
  const [revokeReasonError, setRevokeReasonError] = useState<string | null>(null);

  const liveDecisionIds = new Set(
    certificates
      .filter((c) => c.status === 'draft' || c.status === 'signed')
      .map((c) => c.decisionId),
  );
  const eligibleWithoutCert = decisions.filter(
    (d) =>
      d.status === 'finalised' &&
      d.finalOutcome === 'confirmed' &&
      !liveDecisionIds.has(d.id),
  );

  async function run(
    key: string,
    fn: () => Promise<Response>,
    successMessage: string,
  ): Promise<boolean> {
    setBusy(key);
    setError(null);
    setMessage(null);
    try {
      const res = await withStepUp(fn, () => stepUp.request());
      if (res.status === 401) {
        const data: { code?: string } = await res.json().catch(() => ({}));
        setError(
          data.code === 'STEP_UP_REQUIRED'
            ? 'Confirm it is you to continue. You stay signed in.'
            : 'Please sign in again.',
        );
        return false;
      }
      if (!res.ok) {
        const conflict = await readConflictMessage(res);
        setError(
          conflict ?? 'That action could not be completed. Check your permissions.',
        );
        return false;
      }
      setMessage(successMessage);
      router.refresh();
      return true;
    } catch {
      setError('Something went wrong. Try again.');
      return false;
    } finally {
      setBusy(null);
    }
  }

  const generate = (decisionId: string) =>
    run(
      `gen:${decisionId}`,
      () =>
        fetch('/api/certificates', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ decisionId }),
        }),
      'Draft certificate generated.',
    );

  const sign = (id: string) =>
    run(
      `sign:${id}`,
      () =>
        fetch(`/api/certificates/${id}/sign`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
        }),
      'Certificate signed.',
    );

  async function confirmReissue(id: string) {
    const ok = await run(
      `reissue:${id}`,
      () =>
        fetch(`/api/certificates/${id}/reissue`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
        }),
      'Certificate superseded and replacement draft created.',
    );
    if (ok) setActiveAction(null);
  }

  async function submitRevoke(event: FormEvent<HTMLFormElement>, id: string) {
    event.preventDefault();
    const trimmed = revokeReason.trim();
    if (!trimmed) {
      setRevokeReasonError('Enter a reason for revoking this certificate.');
      return;
    }
    setRevokeReasonError(null);
    const ok = await run(
      `revoke:${id}`,
      () =>
        fetch(`/api/certificates/${id}/revoke`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ reason: trimmed }),
        }),
      'Certificate revoked.',
    );
    if (ok) {
      setActiveAction(null);
      setRevokeReason('');
    }
  }

  return (
    <section aria-labelledby="certificates-heading" className="flex flex-col gap-4">
      <StepUpDialog open={stepUp.open} onFinish={stepUp.finish} />
      <h2 id="certificates-heading" className="text-lg font-semibold tracking-tight">
        Certificates
      </h2>
      <p className="text-muted-foreground text-sm print:hidden">
        Drafts use the organisation&apos;s published wording, logo and signatory.{' '}
        <a
          className="font-semibold underline-offset-4 hover:underline"
          href="/settings/certificate"
        >
          Edit the certificate template
        </a>
        .
      </p>
      {error ? (
        <Alert tone="destructive" role="alert" title="Certificate action not completed">
          {error}
        </Alert>
      ) : null}
      {message ? (
        <Alert tone="success" role="status">
          {message}
        </Alert>
      ) : null}

      {eligibleWithoutCert.length > 0 ? (
        <div className="border-border flex flex-col gap-2 rounded-lg border p-4 print:hidden">
          <p className="text-muted-foreground text-sm">
            A confirmed decision is ready. Generate a certificate from it.
          </p>
          {eligibleWithoutCert.map((d) => (
            <Button
              key={d.id}
              type="button"
              size="sm"
              disabled={!hydrated || busy !== null}
              onClick={() => void generate(d.id)}
            >
              {busy === `gen:${d.id}` ? 'Generating…' : 'Generate certificate'}
            </Button>
          ))}
        </div>
      ) : null}

      {certificates.length === 0 ? (
        <p className="text-muted-foreground text-sm">No certificates yet.</p>
      ) : (
        <ul className="flex flex-col gap-3">
          {certificates.map((c) => {
            const displayStatus = c.supersededByReference ? 'superseded' : c.status;
            const confirmingReissue =
              activeAction?.kind === 'reissue' && activeAction.id === c.id;
            const revokingThis =
              activeAction?.kind === 'revoke' && activeAction.id === c.id;
            return (
              <li
                key={c.id}
                className="border-border flex flex-col gap-3 rounded-lg border p-4"
              >
                <div className="flex flex-wrap items-center justify-between gap-3">
                  <div className="flex flex-col gap-1">
                    <span className="font-medium">{c.reference}</span>
                    <div className="w-fit">
                      <StatusBadge status={displayStatus} />
                    </div>
                    {c.supersededByReference ? (
                      <span className="text-muted-foreground text-xs">
                        Superseded by {c.supersededByReference}
                      </span>
                    ) : c.revokedReason ? (
                      <span className="text-muted-foreground text-xs">
                        Revoked: {c.revokedReason}
                      </span>
                    ) : null}
                  </div>
                  <div className="flex flex-wrap items-center gap-2 print:hidden">
                    {c.status === 'draft' ? (
                      <>
                        <Button asChild variant="outline" size="sm">
                          <a href={`/api/certificates/${c.id}/preview`}>Preview</a>
                        </Button>
                        <Button
                          type="button"
                          size="sm"
                          disabled={!hydrated || busy !== null}
                          onClick={() => void sign(c.id)}
                        >
                          {busy === `sign:${c.id}` ? 'Signing…' : 'Sign'}
                        </Button>
                      </>
                    ) : null}
                    {c.status === 'signed' ? (
                      <>
                        <Button asChild variant="outline" size="sm">
                          <a href={`/api/certificates/${c.id}/download`}>Download</a>
                        </Button>
                        <Button
                          type="button"
                          variant="outline"
                          size="sm"
                          disabled={!hydrated || busy !== null}
                          aria-expanded={confirmingReissue}
                          onClick={() => {
                            setError(null);
                            setRevokeReasonError(null);
                            setActiveAction(
                              confirmingReissue ? null : { kind: 'reissue', id: c.id },
                            );
                          }}
                        >
                          Re-issue
                        </Button>
                        <Button
                          type="button"
                          variant="destructive"
                          size="sm"
                          disabled={!hydrated || busy !== null}
                          aria-expanded={revokingThis}
                          onClick={() => {
                            setError(null);
                            setRevokeReason('');
                            setRevokeReasonError(null);
                            setActiveAction(
                              revokingThis ? null : { kind: 'revoke', id: c.id },
                            );
                          }}
                        >
                          Revoke
                        </Button>
                      </>
                    ) : null}
                  </div>
                </div>

                {confirmingReissue ? (
                  <div
                    role="region"
                    aria-label={`Confirm re-issue for ${c.reference}`}
                    className="border-border bg-surface-muted flex flex-col gap-3 rounded-md border p-3 print:hidden"
                  >
                    <p className="text-sm">
                      Re-issuing revokes <strong>{c.reference}</strong> now. Public
                      verification will show it as superseded, and a new draft will be
                      created for you to preview and sign.
                    </p>
                    <div className="flex flex-wrap gap-2">
                      <Button
                        type="button"
                        size="sm"
                        disabled={busy !== null}
                        onClick={() => void confirmReissue(c.id)}
                      >
                        {busy === `reissue:${c.id}` ? 'Re-issuing…' : 'Confirm re-issue'}
                      </Button>
                      <Button
                        type="button"
                        size="sm"
                        variant="ghost"
                        disabled={busy !== null}
                        onClick={() => setActiveAction(null)}
                      >
                        Cancel
                      </Button>
                    </div>
                  </div>
                ) : null}

                {revokingThis ? (
                  <form
                    onSubmit={(event) => void submitRevoke(event, c.id)}
                    noValidate
                    aria-label={`Revoke certificate ${c.reference}`}
                    className="border-border bg-surface-muted flex flex-col gap-3 rounded-md border p-3 print:hidden"
                  >
                    <div className="grid gap-1.5">
                      <Label htmlFor={`revoke-reason-${c.id}`} required>
                        Reason for revoking {c.reference}
                      </Label>
                      <Textarea
                        id={`revoke-reason-${c.id}`}
                        rows={2}
                        maxLength={2000}
                        value={revokeReason}
                        disabled={busy !== null}
                        aria-invalid={revokeReasonError ? true : undefined}
                        aria-describedby={
                          revokeReasonError ? `revoke-reason-error-${c.id}` : undefined
                        }
                        onChange={(event) => {
                          setRevokeReason(event.target.value);
                          if (revokeReasonError) setRevokeReasonError(null);
                        }}
                      />
                      {revokeReasonError ? (
                        <p
                          id={`revoke-reason-error-${c.id}`}
                          role="alert"
                          className="text-destructive text-xs font-medium"
                        >
                          {revokeReasonError}
                        </p>
                      ) : null}
                    </div>
                    <div className="flex flex-wrap gap-2">
                      <Button
                        type="submit"
                        size="sm"
                        variant="destructive"
                        disabled={busy !== null}
                      >
                        {busy === `revoke:${c.id}` ? 'Revoking…' : 'Confirm revoke'}
                      </Button>
                      <Button
                        type="button"
                        size="sm"
                        variant="ghost"
                        disabled={busy !== null}
                        onClick={() => {
                          setActiveAction(null);
                          setRevokeReason('');
                          setRevokeReasonError(null);
                        }}
                      >
                        Cancel
                      </Button>
                    </div>
                  </form>
                ) : null}
              </li>
            );
          })}
        </ul>
      )}
    </section>
  );
}
