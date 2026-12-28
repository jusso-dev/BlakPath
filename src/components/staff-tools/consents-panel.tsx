'use client';

import { FileCheck2, FileText } from 'lucide-react';
import { useState } from 'react';
import { Alert } from '@/components/ui/alert';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Field } from '@/components/ui/field';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Textarea } from '@/components/ui/textarea';
import { staffJson } from '@/components/staff-tools/request';
import { formatStaffDate, humanStatus } from '@/components/staff-tools/staff-tool-frame';
import { accountLabel, type PersonOption } from '@/components/staff-tools/person-option';
import {
  COMMON_CONSENT_PURPOSES,
  CONSENT_METHODS,
  CONSENT_METHOD_LABELS,
  GUARDIAN_RELATIONSHIPS,
  GUARDIAN_RELATIONSHIP_LABELS,
  consentMethodLabel,
  consentPurposeLabel,
  guardianRelationshipLabel,
  type ConsentMethod,
  type GuardianRelationship,
} from '@/domains/consent/methods';

interface ConsentPeople {
  accounts: readonly PersonOption[];
  clients: ReadonlyArray<{ id: string; displayName: string }>;
}

interface ConsentItem {
  id: string;
  subjectUserId?: string | null;
  clientId?: string | null;
  purpose: string;
  method?: string;
  witnessName?: string | null;
  guardianName?: string | null;
  guardianRelationship?: string | null;
  wordingVersion?: string | null;
  status: string;
  grantedAt: string;
  expiresAt: string | null;
  revokedAt: string | null;
  notes: string | null;
}

export function ConsentsPanel({
  canWrite,
  people,
}: {
  canWrite: boolean;
  people: ConsentPeople;
}) {
  /** `subject:<account id>` or `client:<record id>`. */
  const [person, setPerson] = useState('');
  const [purposeChoice, setPurposeChoice] = useState<string>('representative-access');
  /** Typed when none of the listed purposes fits. */
  const [otherPurpose, setOtherPurpose] = useState('');
  const [method, setMethod] = useState<ConsentMethod>('signed_form');
  const [witnessName, setWitnessName] = useState('');
  const [guardianName, setGuardianName] = useState('');
  const [guardianRelationship, setGuardianRelationship] =
    useState<GuardianRelationship>('parent');
  const [expiresAt, setExpiresAt] = useState('');
  const [notes, setNotes] = useState('');
  const [items, setItems] = useState<readonly ConsentItem[]>([]);
  const [loaded, setLoaded] = useState(false);
  const [busy, setBusy] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [message, setMessage] = useState<string | null>(null);

  const [kind, id] = person.split(':');
  const account = people.accounts.find((candidate) => candidate.id === id);
  const personName = account
    ? accountLabel(account)
    : people.clients.find((candidate) => candidate.id === id)?.displayName;

  async function load() {
    const response = await fetch(`/api/consents?${kind}=${id}`);
    if (!response.ok) {
      throw new Error(
        response.status === 403
          ? 'Your role does not allow that action, or the record is no longer available.'
          : 'Those consents could not be loaded. Please try again.',
      );
    }
    const body = (await response.json()) as { consents: ConsentItem[] };
    setItems(body.consents);
    setLoaded(true);
  }

  return (
    <div className="grid gap-8">
      <form
        className="grid gap-4"
        onSubmit={async (event) => {
          event.preventDefault();
          setBusy('lookup');
          setError(null);
          setMessage(null);
          try {
            await load();
          } catch (caught) {
            setError(
              caught instanceof Error
                ? caught.message
                : 'Those consents could not be loaded.',
            );
          } finally {
            setBusy(null);
          }
        }}
      >
        <Field
          id="consent-subject"
          label="Person"
          required
          description="Consent is looked up for one person at a time. Agreement is never inferred."
        >
          {(props) => (
            <select
              {...props}
              value={person}
              disabled={busy !== null}
              onChange={(event) => {
                setPerson(event.target.value);
                setLoaded(false);
                setItems([]);
                setMessage(null);
                setError(null);
              }}
              className="border-input bg-surface h-10 w-full rounded-md border px-3 text-sm"
            >
              <option value="">Choose a person</option>
              {people.accounts.length > 0 ? (
                <optgroup label="People with an applicant account">
                  {people.accounts.map((account) => (
                    <option key={account.id} value={`subject:${account.id}`}>
                      {accountLabel(account)}
                    </option>
                  ))}
                </optgroup>
              ) : null}
              {people.clients.length > 0 ? (
                <optgroup label="Client records">
                  {people.clients.map((client) => (
                    <option key={client.id} value={`client:${client.id}`}>
                      {client.displayName}
                    </option>
                  ))}
                </optgroup>
              ) : null}
            </select>
          )}
        </Field>
        {people.accounts.length + people.clients.length === 0 ? (
          <p className="text-muted-foreground text-sm">
            There is nobody to choose yet. You can choose people on the cases and client
            records you can see.
          </p>
        ) : null}
        <Button type="submit" variant="outline" disabled={busy !== null}>
          {busy === 'lookup' ? 'Loading…' : 'Show consents'}
        </Button>
      </form>

      {canWrite ? (
        <form
          className="grid gap-4"
          onSubmit={async (event) => {
            event.preventDefault();
            setBusy('record');
            setError(null);
            setMessage(null);
            try {
              await staffJson('/api/consents', 'POST', {
                ...(kind === 'client' ? { clientId: id } : { subjectUserId: id }),
                purpose: purposeChoice === 'other' ? otherPurpose.trim() : purposeChoice,
                method,
                ...(method === 'verbal_witnessed' && witnessName.trim()
                  ? { witnessName: witnessName.trim() }
                  : {}),
                ...(method === 'guardian_representative'
                  ? {
                      guardianName: guardianName.trim(),
                      guardianRelationship,
                    }
                  : {}),
                ...(expiresAt
                  ? { expiresAt: new Date(`${expiresAt}T00:00:00`).toISOString() }
                  : {}),
                ...(notes.trim() ? { notes: notes.trim() } : {}),
              });
              setNotes('');
              setWitnessName('');
              setGuardianName('');
              setExpiresAt('');
              setMessage(`Consent recorded for ${personName}.`);
              await load();
            } catch (caught) {
              setError(
                caught instanceof Error ? caught.message : 'That could not be saved.',
              );
            } finally {
              setBusy(null);
            }
          }}
        >
          <h2 className="text-lg font-semibold">Record consent</h2>
          <Field id="consent-purpose" label="What they agreed to" required>
            {(props) => (
              <select
                {...props}
                value={purposeChoice}
                disabled={busy !== null}
                onChange={(event) => setPurposeChoice(event.target.value)}
                className="border-input bg-surface h-10 w-full rounded-md border px-3 text-sm"
              >
                {COMMON_CONSENT_PURPOSES.map((value) => (
                  <option key={value} value={value}>
                    {consentPurposeLabel(value)}
                  </option>
                ))}
                <option value="other">Something else</option>
              </select>
            )}
          </Field>
          {purposeChoice === 'other' ? (
            <Field
              id="consent-other-purpose"
              label="Describe it"
              required
              description="Stored exactly as written."
            >
              {(props) => (
                <Input
                  {...props}
                  value={otherPurpose}
                  maxLength={200}
                  onChange={(event) => setOtherPurpose(event.target.value)}
                />
              )}
            </Field>
          ) : null}
          {kind === 'client' && purposeChoice === 'representative-access' ? (
            <Alert tone="warning" title="This will not back a representative">
              A representative can only be recorded for someone with an applicant account.
              Choose their account in the list above, if they have one.
            </Alert>
          ) : null}

          <div className="grid gap-2">
            <Label htmlFor="consent-method">How consent was given</Label>
            <select
              id="consent-method"
              value={method}
              disabled={busy !== null}
              onChange={(event) => setMethod(event.target.value as ConsentMethod)}
              className="border-input bg-surface h-10 rounded-md border px-3 text-sm"
            >
              {CONSENT_METHODS.map((value) => (
                <option key={value} value={value}>
                  {CONSENT_METHOD_LABELS[value]}
                </option>
              ))}
            </select>
          </div>

          {method === 'verbal_witnessed' ? (
            <Field
              id="consent-witness-name"
              label="Witness name"
              required
              description="Required for verbal consent. Stored encrypted under the organisation’s key."
            >
              {(props) => (
                <Input
                  {...props}
                  value={witnessName}
                  maxLength={200}
                  onChange={(event) => setWitnessName(event.target.value)}
                />
              )}
            </Field>
          ) : null}

          {method === 'guardian_representative' ? (
            <div className="grid gap-4 sm:grid-cols-2">
              <Field
                id="consent-guardian-name"
                label="Parent, guardian or representative name"
                required
                description="Stored encrypted under the organisation’s key."
              >
                {(props) => (
                  <Input
                    {...props}
                    value={guardianName}
                    maxLength={200}
                    onChange={(event) => setGuardianName(event.target.value)}
                  />
                )}
              </Field>
              <div className="grid gap-2 self-start">
                <Label htmlFor="consent-guardian-relationship">Relationship</Label>
                <select
                  id="consent-guardian-relationship"
                  value={guardianRelationship}
                  disabled={busy !== null}
                  onChange={(event) =>
                    setGuardianRelationship(event.target.value as GuardianRelationship)
                  }
                  className="border-input bg-surface h-10 rounded-md border px-3 text-sm"
                >
                  {GUARDIAN_RELATIONSHIPS.map((value) => (
                    <option key={value} value={value}>
                      {GUARDIAN_RELATIONSHIP_LABELS[value]}
                    </option>
                  ))}
                </select>
              </div>
            </div>
          ) : null}

          <div className="grid gap-2">
            <Label htmlFor="consent-expires">Expires on (optional)</Label>
            <Input
              id="consent-expires"
              type="date"
              value={expiresAt}
              onChange={(event) => setExpiresAt(event.target.value)}
            />
          </div>
          <div className="grid gap-2">
            <Label htmlFor="consent-notes">Notes (optional)</Label>
            <Textarea
              id="consent-notes"
              value={notes}
              maxLength={2000}
              onChange={(event) => setNotes(event.target.value)}
            />
          </div>
          {person ? null : (
            <p className="text-muted-foreground text-sm">
              Choose the person at the top of the page first.
            </p>
          )}
          <Button type="submit" disabled={busy !== null || !person}>
            {busy === 'record'
              ? 'Recording…'
              : personName
                ? `Record consent for ${personName}`
                : 'Record consent'}
          </Button>
        </form>
      ) : null}

      {error ? (
        <Alert role="alert" tone="destructive" title="Consent not updated">
          {error}
        </Alert>
      ) : null}
      {message ? <Alert tone="success">{message}</Alert> : null}

      <section aria-labelledby="consent-list-heading">
        <h2 id="consent-list-heading" className="text-lg font-semibold">
          Recorded consents
        </h2>
        <p className="text-muted-foreground mt-1 text-xs">
          Withdrawing a consent immediately revokes any pending or active representative
          authorisations backed by that grant.
        </p>
        {!loaded ? (
          <p className="text-muted-foreground mt-2 text-sm">
            Choose a person, then Show consents.
          </p>
        ) : items.length === 0 ? (
          <p className="text-muted-foreground mt-2 text-sm">
            No consents recorded for that person.
          </p>
        ) : (
          <ul className="divide-border mt-3 divide-y">
            {items.map((item) => {
              const relationshipText = guardianRelationshipLabel(
                item.guardianRelationship,
              );
              return (
                <li key={item.id} className="flex flex-col gap-2 py-3">
                  <div className="flex flex-wrap items-center gap-2">
                    <p className="text-sm font-medium">
                      {consentPurposeLabel(item.purpose)} · {humanStatus(item.status)}
                    </p>
                    <Badge tone="neutral" icon={FileCheck2}>
                      {consentMethodLabel(item.method)}
                    </Badge>
                    {item.wordingVersion ? (
                      <Badge tone="info" icon={FileText}>
                        Wording v{item.wordingVersion}
                      </Badge>
                    ) : null}
                  </div>
                  <p className="text-muted-foreground text-xs">
                    Granted {formatStaffDate(item.grantedAt)}
                    {item.expiresAt
                      ? ` · expires ${formatStaffDate(item.expiresAt)}`
                      : ''}
                    {item.revokedAt
                      ? ` · withdrawn ${formatStaffDate(item.revokedAt)}`
                      : ''}
                  </p>
                  {item.witnessName ? (
                    <p className="text-xs">Witness: {item.witnessName}</p>
                  ) : null}
                  {item.guardianName ? (
                    <p className="text-xs">
                      Given by {item.guardianName}
                      {relationshipText ? ` (${relationshipText})` : ''}
                    </p>
                  ) : null}
                  {item.notes ? <p className="text-sm">{item.notes}</p> : null}
                  {canWrite && item.status === 'granted' && !item.revokedAt ? (
                    <div>
                      <Button
                        type="button"
                        size="sm"
                        variant="outline"
                        disabled={busy !== null}
                        onClick={() => {
                          void (async () => {
                            setBusy(item.id);
                            setError(null);
                            setMessage(null);
                            try {
                              await staffJson(`/api/consents/${item.id}`, 'DELETE');
                              setMessage(
                                'Consent withdrawn and any linked representative authorisations revoked.',
                              );
                              await load();
                            } catch (caught) {
                              setError(
                                caught instanceof Error
                                  ? caught.message
                                  : 'That could not be saved.',
                              );
                            } finally {
                              setBusy(null);
                            }
                          })();
                        }}
                      >
                        {busy === item.id
                          ? 'Withdrawing…'
                          : `Withdraw: ${consentPurposeLabel(item.purpose)}`}
                      </Button>
                    </div>
                  ) : null}
                </li>
              );
            })}
          </ul>
        )}
      </section>
    </div>
  );
}
