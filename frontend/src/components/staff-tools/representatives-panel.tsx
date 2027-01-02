import {
  Ban,
  CalendarX2,
  Clock,
  FileCheck2,
  FileWarning,
  Shield,
  ShieldCheck,
} from 'lucide-react';
import Link from 'next/link';
import { useRouter } from 'next/navigation';
import { useState } from 'react';
import { Alert } from '@/components/ui/alert';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Field } from '@/components/ui/field';
import { Input } from '@/components/ui/input';
import { staffJson } from '@/components/staff-tools/request';
import { formatStaffDate, humanStatus } from '@/components/staff-tools/staff-tool-frame';

export interface RepresentativeItem {
  id: string;
  subjectUserId: string;
  representativeUserId: string;
  purpose: string;
  status: string;
  expiresAt: string | null;
  consentRecordId: string | null;
  grantedAt?: string | null;
  revokedAt?: string | null;
}

function isPastExpiry(expiresAt: string | null): boolean {
  if (!expiresAt) return false;
  const parsed = Date.parse(expiresAt);
  return !Number.isNaN(parsed) && parsed <= Date.now();
}

function authorityBadge(item: RepresentativeItem) {
  if (item.status === 'revoked') {
    return { label: 'Revoked', tone: 'destructive' as const, icon: Ban };
  }
  if (item.status === 'expired' || isPastExpiry(item.expiresAt)) {
    return { label: 'Expired', tone: 'neutral' as const, icon: CalendarX2 };
  }
  if (item.status === 'active') {
    return { label: 'Active authority', tone: 'success' as const, icon: ShieldCheck };
  }
  if (item.status === 'pending') {
    return { label: 'Pending activation', tone: 'warning' as const, icon: Clock };
  }
  return {
    label: humanStatus(item.status),
    tone: 'neutral' as const,
    icon: Shield,
  };
}

export function RepresentativesPanel({
  items,
}: {
  items: readonly RepresentativeItem[];
}) {
  const router = useRouter();
  const [subjectUserId, setSubjectUserId] = useState('');
  const [representativeUserId, setRepresentativeUserId] = useState('');
  const [purpose, setPurpose] = useState('');
  const [consentRecordId, setConsentRecordId] = useState('');
  const [expiresAt, setExpiresAt] = useState('');
  const [busy, setBusy] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [message, setMessage] = useState<string | null>(null);

  async function run(key: string, task: () => Promise<void>, success: string) {
    setBusy(key);
    setError(null);
    setMessage(null);
    try {
      await task();
      setMessage(success);
      router.refresh();
    } catch (caught) {
      setError(caught instanceof Error ? caught.message : 'That could not be saved.');
    } finally {
      setBusy(null);
    }
  }

  return (
    <div className="grid gap-8">
      <form
        className="grid gap-4"
        onSubmit={(event) => {
          event.preventDefault();
          void run(
            'request',
            async () => {
              await staffJson('/api/representatives', 'POST', {
                subjectUserId: subjectUserId.trim(),
                representativeUserId: representativeUserId.trim(),
                purpose: purpose.trim(),
                consentRecordId: consentRecordId.trim(),
                ...(expiresAt
                  ? { expiresAt: new Date(`${expiresAt}T00:00:00`).toISOString() }
                  : {}),
              });
              setPurpose('');
              setConsentRecordId('');
              setExpiresAt('');
            },
            'Representative access requested. It stays pending until you activate it.',
          );
        }}
      >
        <Field
          id="rep-subject"
          label="Account ID of the person being represented"
          required
          description="Access is refused unless a live, unexpired consent grant with purpose representative-access exists for this person."
        >
          {(props) => (
            <Input
              {...props}
              value={subjectUserId}
              autoComplete="off"
              spellCheck={false}
              onChange={(event) => setSubjectUserId(event.target.value)}
            />
          )}
        </Field>
        <Field
          id="rep-user"
          label="Account ID of the representative or guardian"
          required
          description="They must already have an account with this organisation."
        >
          {(props) => (
            <Input
              {...props}
              value={representativeUserId}
              autoComplete="off"
              spellCheck={false}
              onChange={(event) => setRepresentativeUserId(event.target.value)}
            />
          )}
        </Field>
        <Field
          id="rep-purpose"
          label="Why this person may act"
          required
          description="Up to 500 characters, for example parent or legal guardian supporting an application. This does not replace the consent purpose."
        >
          {(props) => (
            <Input
              {...props}
              value={purpose}
              maxLength={500}
              onChange={(event) => setPurpose(event.target.value)}
            />
          )}
        </Field>
        <Field
          id="rep-consent"
          label="Consent record ID"
          required
          description="Copy this from the Consents screen after the representative-access grant is recorded. Withdrawing that consent automatically revokes this authority."
        >
          {(props) => (
            <Input
              {...props}
              value={consentRecordId}
              autoComplete="off"
              spellCheck={false}
              onChange={(event) => setConsentRecordId(event.target.value)}
            />
          )}
        </Field>
        <Field
          id="rep-expires"
          label="Authority expires on (optional)"
          description="Leave blank if this authority stays in place until revoked or the linked consent is withdrawn. Must be a future date."
        >
          {(props) => (
            <Input
              {...props}
              type="date"
              value={expiresAt}
              onChange={(event) => setExpiresAt(event.target.value)}
            />
          )}
        </Field>
        <Button type="submit" disabled={busy !== null}>
          {busy === 'request' ? 'Requesting…' : 'Request representative access'}
        </Button>
      </form>

      {error ? (
        <Alert role="alert" tone="destructive" title="Representative access not updated">
          {error}
        </Alert>
      ) : null}
      {message ? <Alert tone="success">{message}</Alert> : null}

      <section aria-labelledby="rep-list-heading">
        <div className="flex flex-wrap items-baseline justify-between gap-2">
          <h2 id="rep-list-heading" className="text-lg font-semibold">
            Authorisations
          </h2>
          <Link
            href="/consents"
            className="text-primary text-sm font-medium underline underline-offset-4"
          >
            Review consent records
          </Link>
        </div>
        {items.length === 0 ? (
          <p className="text-muted-foreground mt-2 text-sm">
            No representative authorisations yet.
          </p>
        ) : (
          <ul className="mt-3 grid gap-4">
            {items.map((item) => {
              const expired = item.status === 'expired' || isPastExpiry(item.expiresAt);
              const badge = authorityBadge(item);
              return (
                <li key={item.id} className="border-border rounded-lg border p-4">
                  <div className="flex flex-wrap items-center gap-2">
                    <Badge tone={badge.tone} icon={badge.icon}>
                      {badge.label}
                    </Badge>
                    {item.consentRecordId ? (
                      <Badge tone="info" icon={FileCheck2}>
                        Consent linked
                      </Badge>
                    ) : (
                      <Badge tone="warning" icon={FileWarning}>
                        No consent linked
                      </Badge>
                    )}
                  </div>
                  <p className="mt-2 text-sm font-medium">{item.purpose}</p>
                  <dl className="mt-3 grid gap-1.5 text-xs sm:grid-cols-2">
                    <div>
                      <dt className="text-muted-foreground font-medium">
                        Person represented
                      </dt>
                      <dd className="font-mono break-all">{item.subjectUserId}</dd>
                    </div>
                    <div>
                      <dt className="text-muted-foreground font-medium">
                        Representative or guardian
                      </dt>
                      <dd className="font-mono break-all">{item.representativeUserId}</dd>
                    </div>
                    <div>
                      <dt className="text-muted-foreground font-medium">
                        Linked consent record
                      </dt>
                      <dd className="font-mono break-all">
                        {item.consentRecordId ?? 'None recorded'}
                      </dd>
                    </div>
                    <div>
                      <dt className="text-muted-foreground font-medium">
                        Authority expiry
                      </dt>
                      <dd>
                        {item.expiresAt
                          ? expired
                            ? `Expired on ${formatStaffDate(item.expiresAt)}`
                            : `Expires on ${formatStaffDate(item.expiresAt)}`
                          : 'No expiry date set'}
                      </dd>
                    </div>
                  </dl>
                  <div className="mt-4 flex flex-wrap gap-2 print:hidden">
                    {item.status === 'pending' && !expired ? (
                      <Button
                        type="button"
                        size="sm"
                        disabled={busy !== null}
                        onClick={() => {
                          void run(
                            `activate:${item.id}`,
                            () =>
                              staffJson(`/api/representatives/${item.id}`, 'PATCH', {
                                operation: 'activate',
                              }),
                            'Representative access activated.',
                          );
                        }}
                      >
                        {busy === `activate:${item.id}`
                          ? 'Activating…'
                          : 'Activate access'}
                      </Button>
                    ) : null}
                    {item.status === 'revoked' || item.status === 'expired' ? null : (
                      <Button
                        type="button"
                        size="sm"
                        variant="outline"
                        disabled={busy !== null}
                        onClick={() => {
                          void run(
                            `revoke:${item.id}`,
                            () =>
                              staffJson(`/api/representatives/${item.id}`, 'PATCH', {
                                operation: 'revoke',
                              }),
                            'Representative access revoked.',
                          );
                        }}
                      >
                        {busy === `revoke:${item.id}` ? 'Revoking…' : 'Revoke access'}
                      </Button>
                    )}
                  </div>
                </li>
              );
            })}
          </ul>
        )}
      </section>
    </div>
  );
}
