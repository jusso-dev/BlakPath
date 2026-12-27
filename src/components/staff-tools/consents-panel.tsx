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
import {
  COMMON_CONSENT_PURPOSES,
  CONSENT_METHODS,
  CONSENT_METHOD_LABELS,
  GUARDIAN_RELATIONSHIPS,
  GUARDIAN_RELATIONSHIP_LABELS,
  consentMethodLabel,
  guardianRelationshipLabel,
  type ConsentMethod,
  type GuardianRelationship,
} from '@/domains/consent/methods';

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

type TargetKind = 'subject' | 'client';

export function ConsentsPanel({ canWrite }: { canWrite: boolean }) {
  const [targetKind, setTargetKind] = useState<TargetKind>('subject');
  const [targetId, setTargetId] = useState('');
  const [purpose, setPurpose] = useState('representative-access');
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

  async function load(kind: TargetKind, id: string) {
    const queryKey = kind === 'subject' ? 'subject' : 'client';
    const response = await fetch(`/api/consents?${queryKey}=${encodeURIComponent(id)}`);
    if (!response.ok) {
      throw new Error(
        response.status === 403
          ? 'Your role does not allow that action, or the record is no longer available.'
          : kind === 'subject'
            ? 'Those consents could not be loaded. Check the account ID and try again.'
            : 'Those consents could not be loaded. Check the client record ID and try again.',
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
            await load(targetKind, targetId.trim());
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
        <fieldset className="grid gap-2">
          <legend className="text-sm font-medium">Person record type</legend>
          <div className="flex flex-wrap gap-4 text-sm">
            <label className="flex items-center gap-2">
              <input
                type="radio"
                name="consent-target-kind"
                checked={targetKind === 'subject'}
                onChange={() => {
                  setTargetKind('subject');
                  setLoaded(false);
                  setItems([]);
                }}
              />
              <span>Portal account ID</span>
            </label>
            <label className="flex items-center gap-2">
              <input
                type="radio"
                name="consent-target-kind"
                checked={targetKind === 'client'}
                onChange={() => {
                  setTargetKind('client');
                  setLoaded(false);
                  setItems([]);
                }}
              />
              <span>Client record ID (no portal account)</span>
            </label>
          </div>
        </fieldset>
        <Field
          id="consent-subject"
          label={
            targetKind === 'subject'
              ? 'Account ID of the person'
              : 'Client record ID of the person'
          }
          required
          description="Consent is looked up for one person at a time. Agreement is never inferred."
        >
          {(props) => (
            <Input
              {...props}
              value={targetId}
              autoComplete="off"
              spellCheck={false}
              onChange={(event) => setTargetId(event.target.value)}
            />
          )}
        </Field>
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
                ...(targetKind === 'subject'
                  ? { subjectUserId: targetId.trim() }
                  : { clientId: targetId.trim() }),
                purpose: purpose.trim(),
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
              setMessage('Consent recorded.');
              await load(targetKind, targetId.trim());
            } catch (caught) {
              setError(
                caught instanceof Error ? caught.message : 'That could not be saved.',
              );
            } finally {
              setBusy(null);
            }
          }}
        >
          <h2 className="text-lg font-semibold">Record a grant</h2>
          <Field
            id="consent-purpose"
            label="Purpose"
            required
            description="Use representative-access when this grant will back a representative. Other purposes (for example evidence-handling or inter-organisation-sharing) are stored exactly as written."
          >
            {(props) => (
              <>
                <Input
                  {...props}
                  list="consent-common-purposes"
                  value={purpose}
                  maxLength={200}
                  onChange={(event) => setPurpose(event.target.value)}
                />
                <datalist id="consent-common-purposes">
                  {COMMON_CONSENT_PURPOSES.map((value) => (
                    <option key={value} value={value} />
                  ))}
                </datalist>
              </>
            )}
          </Field>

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
          <Button type="submit" disabled={busy !== null}>
            {busy === 'record' ? 'Recording…' : 'Record consent'}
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
            Enter a person’s account ID or client record ID and choose Show consents.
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
                      {item.purpose} · {humanStatus(item.status)}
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
                  <p className="text-muted-foreground text-xs break-all">
                    Record {item.id}
                  </p>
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
                              await load(targetKind, targetId.trim());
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
                        {busy === item.id ? 'Withdrawing…' : `Withdraw ${item.purpose}`}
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
