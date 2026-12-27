'use client';

import { useEffect, useRef, useState } from 'react';
import {
  RightsRequestCallError,
  callRightsRequests,
  focusFirstError,
} from '@/components/staff-tools/rights-request-call';
import { ComplaintGuidance } from '@/components/staff-tools/rights-request-guidance';
import { nativeSelectClass } from '@/components/staff-tools/staff-tool-frame';
import { Alert } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import { Field } from '@/components/ui/field';
import { Input } from '@/components/ui/input';
import { Textarea } from '@/components/ui/textarea';
import {
  RESPONSE_TARGET_DAYS,
  defaultDueDate,
  formatCalendarDate,
  isCalendarDate,
} from '@/domains/rights-requests/due-date';
import type {
  RightsRequestClientOption,
  RightsRequestDetail,
} from '@/domains/rights-requests/types';
import {
  RIGHTS_REQUEST_LIMITS,
  RIGHTS_REQUEST_TYPES,
  RIGHTS_REQUEST_TYPE_OPTIONS,
  type RightsRequestType,
} from '@/domains/rights-requests/vocabulary';

const NO_CLIENT = 'none';

type FieldErrors = Partial<
  Record<'receivedOn' | 'applicationReference' | 'clientId' | 'requesterName', string>
>;

const FIELD_ORDER = [
  ['receivedOn', 'rights-received-on'],
  ['applicationReference', 'rights-case-reference'],
  ['clientId', 'rights-client'],
  ['requesterName', 'rights-requester-name'],
] as const;

/** Log a request. The person is a linked record, or a name when there is none. */
export function RightsRequestForm({
  clients,
  today,
  onCreated,
}: {
  clients: readonly RightsRequestClientOption[];
  today: string;
  onCreated: (created: RightsRequestDetail) => void;
}) {
  const [requestType, setRequestType] = useState<RightsRequestType>('access');
  const [receivedOn, setReceivedOn] = useState(today);
  const [hasRecord, setHasRecord] = useState(true);
  const [reference, setReference] = useState('');
  const [clientId, setClientId] = useState(NO_CLIENT);
  const [requesterName, setRequesterName] = useState('');
  const [requesterContact, setRequesterContact] = useState('');
  const [notes, setNotes] = useState('');
  const [errors, setErrors] = useState<FieldErrors>({});
  const [formError, setFormError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const formErrorRef = useRef<HTMLDivElement>(null);

  // The submit button is disabled while saving, which drops keyboard focus.
  useEffect(() => {
    if (formError) formErrorRef.current?.focus();
  }, [formError]);

  const linksCase = hasRecord && reference.trim() !== '';
  const linksClient = hasRecord && clientId !== NO_CLIENT;

  function fail(found: FieldErrors) {
    setErrors(found);
    focusFirstError(found, FIELD_ORDER);
  }

  function validate(): FieldErrors {
    const found: FieldErrors = {};
    if (!isCalendarDate(receivedOn)) {
      found.receivedOn = 'Enter the date the request was received.';
    } else if (receivedOn > today) {
      found.receivedOn = 'The date received cannot be in the future.';
    }
    if (hasRecord && !linksCase && !linksClient) {
      found.applicationReference =
        clients.length > 0
          ? 'Enter a case reference or choose a person record.'
          : 'Enter a case reference.';
    }
    if (!hasRecord && !requesterName.trim()) {
      found.requesterName = 'Enter the name of the person asking.';
    }
    return found;
  }

  async function submit() {
    setFormError(null);
    const found = validate();
    if (Object.keys(found).length > 0) {
      fail(found);
      return;
    }
    setErrors({});
    setBusy(true);
    try {
      onCreated(
        await callRightsRequests('', {
          requestType,
          receivedOn,
          ...(linksCase ? { applicationReference: reference.trim() } : {}),
          ...(linksClient ? { clientId } : {}),
          ...(hasRecord ? {} : { requesterName: requesterName.trim() }),
          ...(requesterContact.trim()
            ? { requesterContact: requesterContact.trim() }
            : {}),
          ...(notes.trim() ? { notes: notes.trim() } : {}),
        }),
      );
    } catch (caught) {
      const refused = caught instanceof RightsRequestCallError && caught.status === 403;
      // The server does not say which link it refused, or why.
      if (refused && linksCase) {
        fail({
          applicationReference:
            'That case could not be linked. Check the reference, and that you can open the case yourself.',
        });
      } else if (refused && linksClient) {
        fail({ clientId: 'That person record could not be linked. Choose another.' });
      } else {
        setFormError(
          caught instanceof Error ? caught.message : 'That could not be saved.',
        );
      }
    } finally {
      setBusy(false);
    }
  }

  return (
    <form
      noValidate
      aria-labelledby="rights-form-heading"
      className="grid gap-4"
      onSubmit={(event) => {
        event.preventDefault();
        void submit();
      }}
    >
      <h2 id="rights-form-heading" className="text-lg font-semibold">
        Log a request
      </h2>
      {formError ? (
        <Alert
          ref={formErrorRef}
          tabIndex={-1}
          role="alert"
          tone="destructive"
          title="Request not logged"
        >
          {formError}
        </Alert>
      ) : null}

      <Field id="rights-type" label="What is the person asking for?" required>
        {(props) => (
          <select
            {...props}
            className={nativeSelectClass}
            value={requestType}
            onChange={(event) => setRequestType(event.target.value as RightsRequestType)}
          >
            {RIGHTS_REQUEST_TYPES.map((value) => (
              <option key={value} value={value}>
                {RIGHTS_REQUEST_TYPE_OPTIONS[value]}
              </option>
            ))}
          </select>
        )}
      </Field>
      {requestType === 'complaint' ? <ComplaintGuidance /> : null}

      <Field
        id="rights-received-on"
        label="Date received"
        required
        error={errors.receivedOn}
        description={
          isCalendarDate(receivedOn)
            ? `Default response target: ${formatCalendarDate(defaultDueDate(receivedOn))}, ${RESPONSE_TARGET_DAYS} calendar days later.`
            : `The default response target is ${RESPONSE_TARGET_DAYS} calendar days later.`
        }
      >
        {(props) => (
          <Input
            {...props}
            type="date"
            max={today}
            value={receivedOn}
            onChange={(event) => setReceivedOn(event.target.value)}
          />
        )}
      </Field>

      <fieldset className="grid gap-2">
        <legend className="text-sm font-medium">Who is the request about?</legend>
        <div className="flex flex-wrap gap-4 text-sm">
          <label className="flex min-h-6 items-center gap-2">
            <input
              type="radio"
              name="rights-subject"
              checked={hasRecord}
              onChange={() => {
                setHasRecord(true);
                setErrors({});
              }}
            />
            <span>Someone with a case or person record</span>
          </label>
          <label className="flex min-h-6 items-center gap-2">
            <input
              type="radio"
              name="rights-subject"
              checked={!hasRecord}
              onChange={() => {
                setHasRecord(false);
                setErrors({});
              }}
            />
            <span>Someone with no record here</span>
          </label>
        </div>
      </fieldset>

      {hasRecord ? (
        <>
          <Field
            id="rights-case-reference"
            label="Case reference"
            error={errors.applicationReference}
            description="As shown on the case, for example APP-2026-1A2B3C. You can only link a case you can open."
          >
            {(props) => (
              <Input
                {...props}
                value={reference}
                maxLength={120}
                autoComplete="off"
                spellCheck={false}
                onChange={(event) => setReference(event.target.value)}
              />
            )}
          </Field>
          {clients.length > 0 ? (
            <Field
              id="rights-client"
              label="Person record"
              error={errors.clientId}
              description="Use this as well as, or instead of, a case."
            >
              {(props) => (
                <select
                  {...props}
                  className={nativeSelectClass}
                  value={clientId}
                  onChange={(event) => setClientId(event.target.value)}
                >
                  <option value={NO_CLIENT}>No person record</option>
                  {clients.map((client) => (
                    <option key={client.id} value={client.id}>
                      {client.displayName}
                    </option>
                  ))}
                </select>
              )}
            </Field>
          ) : null}
        </>
      ) : (
        <Field
          id="rights-requester-name"
          label="Name of the person asking"
          required
          error={errors.requesterName}
          description="Stored encrypted under the organisation’s key."
        >
          {(props) => (
            <Input
              {...props}
              value={requesterName}
              maxLength={RIGHTS_REQUEST_LIMITS.requesterName}
              autoComplete="off"
              onChange={(event) => setRequesterName(event.target.value)}
            />
          )}
        </Field>
      )}

      <Field
        id="rights-contact"
        label="How to reach them about this request (optional)"
        description="Stored encrypted under the organisation’s key."
      >
        {(props) => (
          <Input
            {...props}
            value={requesterContact}
            maxLength={RIGHTS_REQUEST_LIMITS.requesterContact}
            autoComplete="off"
            onChange={(event) => setRequesterContact(event.target.value)}
          />
        )}
      </Field>
      <Field
        id="rights-notes"
        label="What they asked for (optional)"
        description="Keep to what is needed to answer the request. Stored encrypted."
      >
        {(props) => (
          <Textarea
            {...props}
            value={notes}
            maxLength={RIGHTS_REQUEST_LIMITS.note}
            onChange={(event) => setNotes(event.target.value)}
          />
        )}
      </Field>
      <Button type="submit" disabled={busy}>
        {busy ? 'Logging…' : 'Log request'}
      </Button>
    </form>
  );
}
