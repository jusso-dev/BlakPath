'use client';

import Link from 'next/link';
import { useRouter } from 'next/navigation';
import { useRef, useState } from 'react';
import { Alert } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import { Field } from '@/components/ui/field';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { accountLabel, type PersonOption } from '@/components/staff-tools/person-option';
import { staffJson } from '@/components/staff-tools/request';
import { formatStaffDate, humanStatus } from '@/components/staff-tools/staff-tool-frame';
import { consentMethodLabel, consentPurposeLabel } from '@/domains/consent/methods';

export interface RepresentativeItem {
  id: string;
  subjectName: string;
  representativeName: string;
  purpose: string;
  status: string;
  expiresAt: string | null;
}

interface Grant {
  id: string;
  purpose: string;
  method?: string;
  status: string;
  grantedAt: string;
  expiresAt: string | null;
  revokedAt: string | null;
}

/** A live grant that can back a representative. The server checks again. */
function canBack(grant: Grant): boolean {
  return (
    grant.purpose === 'representative-access' &&
    grant.status === 'granted' &&
    grant.revokedAt === null &&
    (grant.expiresAt === null || new Date(grant.expiresAt).getTime() > Date.now())
  );
}

const selectClass = 'border-input bg-surface h-10 w-full rounded-md border px-3 text-sm';

export function RepresentativesPanel({
  items,
  people,
}: {
  items: readonly RepresentativeItem[];
  /** People staff can choose, on either side. */
  people: readonly PersonOption[];
}) {
  const router = useRouter();
  const [subjectUserId, setSubjectUserId] = useState('');
  const [representativeUserId, setRepresentativeUserId] = useState('');
  const [purpose, setPurpose] = useState('');
  const [consentRecordId, setConsentRecordId] = useState('');
  /** Live grants of the chosen person, or null until they are read. */
  const [grants, setGrants] = useState<readonly Grant[] | null>(null);
  /** Whose consents are wanted now, so a slow reply for an earlier choice is dropped. */
  const wanted = useRef('');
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

  /** Read the consents this person has given, and offer the newest that applies. */
  async function chooseSubject(userId: string) {
    wanted.current = userId;
    setSubjectUserId(userId);
    if (userId === representativeUserId) setRepresentativeUserId('');
    setGrants(null);
    setConsentRecordId('');
    setError(null);
    setMessage(null);
    if (!userId) return;
    try {
      const response = await fetch(`/api/consents?subject=${userId}`);
      if (!response.ok) throw new Error();
      const { consents } = (await response.json()) as { consents: Grant[] };
      if (wanted.current !== userId) return;
      const live = consents.filter(canBack).reverse();
      setGrants(live);
      setConsentRecordId(live[0]?.id ?? '');
    } catch {
      if (wanted.current !== userId) return;
      setError('Their consents could not be loaded. Choose the person again.');
      setSubjectUserId('');
    }
  }

  const checking = subjectUserId !== '' && grants === null;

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
                subjectUserId,
                representativeUserId,
                purpose: purpose.trim(),
                consentRecordId,
                ...(expiresAt
                  ? { expiresAt: new Date(`${expiresAt}T00:00:00`).toISOString() }
                  : {}),
              });
              setPurpose('');
              setRepresentativeUserId('');
            },
            'Representative access requested. It stays pending until you activate it.',
          );
        }}
      >
        <Field id="rep-subject" label="Person being represented" required>
          {(props) => (
            <select
              {...props}
              value={subjectUserId}
              disabled={busy !== null}
              onChange={(event) => void chooseSubject(event.target.value)}
              className={selectClass}
            >
              <option value="">Choose a person</option>
              {people.map((person) => (
                <option key={person.id} value={person.id}>
                  {accountLabel(person)}
                </option>
              ))}
            </select>
          )}
        </Field>
        {/* Always on the page, so a screen reader notices when its words change. */}
        <p
          role="status"
          className={checking ? 'text-muted-foreground text-sm' : 'sr-only'}
        >
          {checking ? 'Checking their agreement…' : ''}
        </p>
        {grants?.length === 0 ? (
          <Alert tone="warning" title="No current agreement found for this account">
            Record their agreement on the{' '}
            <Link href="/consents" className="underline underline-offset-4">
              Consents
            </Link>{' '}
            page first: choose this account, then “
            {consentPurposeLabel('representative-access')}”. Then choose them here again.
          </Alert>
        ) : null}
        {grants && grants.length > 0 ? (
          <Field id="rep-consent" label="Agreement it relies on" required>
            {(props) => (
              <select
                {...props}
                value={consentRecordId}
                disabled={busy !== null}
                onChange={(event) => setConsentRecordId(event.target.value)}
                className={selectClass}
              >
                {grants.map((grant) => (
                  <option key={grant.id} value={grant.id}>
                    {consentMethodLabel(grant.method)}, given{' '}
                    {formatStaffDate(grant.grantedAt)}
                    {grant.expiresAt ? `, until ${formatStaffDate(grant.expiresAt)}` : ''}
                  </option>
                ))}
              </select>
            )}
          </Field>
        ) : null}
        <Field
          id="rep-user"
          label="Representative"
          required
          description="They must already have an account with this organisation."
        >
          {(props) => (
            <select
              {...props}
              value={representativeUserId}
              disabled={busy !== null}
              onChange={(event) => setRepresentativeUserId(event.target.value)}
              className={selectClass}
            >
              <option value="">Choose a person</option>
              {people
                .filter((person) => person.id !== subjectUserId)
                .map((person) => (
                  <option key={person.id} value={person.id}>
                    {accountLabel(person)}
                  </option>
                ))}
            </select>
          )}
        </Field>
        <Field
          id="rep-purpose"
          label="Why this person may act"
          required
          description="Up to 500 characters. This does not replace the consent purpose."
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
        <div className="grid gap-2">
          <Label htmlFor="rep-expires">Access expires on (optional)</Label>
          <Input
            id="rep-expires"
            type="date"
            value={expiresAt}
            onChange={(event) => setExpiresAt(event.target.value)}
          />
        </div>
        <Button type="submit" disabled={busy !== null || !consentRecordId}>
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
        <h2 id="rep-list-heading" className="text-lg font-semibold">
          Authorisations
        </h2>
        {items.length === 0 ? (
          <p className="text-muted-foreground mt-2 text-sm">
            No representative authorisations yet.
          </p>
        ) : (
          <ul className="mt-3 grid gap-4">
            {items.map((item) => (
              <li key={item.id} className="border-border rounded-lg border p-4">
                <p className="font-medium">
                  {item.representativeName}, for {item.subjectName}
                </p>
                <p className="text-muted-foreground mt-1 text-sm">
                  {humanStatus(item.status)} · {item.purpose}
                </p>
                {item.expiresAt ? (
                  <p className="text-muted-foreground text-xs">
                    Expires {formatStaffDate(item.expiresAt)}
                  </p>
                ) : null}
                <div className="mt-3 flex flex-wrap gap-2">
                  {item.status === 'pending' ? (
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
                      {busy === `activate:${item.id}` ? 'Activating…' : 'Activate access'}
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
            ))}
          </ul>
        )}
      </section>
    </div>
  );
}
