'use client';

import { useEffect, useLayoutEffect, useRef, useState, type ReactNode } from 'react';
import { RequestGuidance } from '@/components/staff-tools/rights-request-guidance';
import {
  RightsRequestCallError,
  callRightsRequests,
  focusFirstError,
} from '@/components/staff-tools/rights-request-call';
import {
  DueBadge,
  StatusBadge,
  subjectLabel,
} from '@/components/staff-tools/rights-request-labels';
import { nativeSelectClass } from '@/components/staff-tools/staff-tool-frame';
import { Alert } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import { Field } from '@/components/ui/field';
import { Input } from '@/components/ui/input';
import { Textarea } from '@/components/ui/textarea';
import {
  addCalendarDays,
  formatCalendarDate,
  isCalendarDate,
} from '@/domains/rights-requests/due-date';
import type { RightsRequestDetail } from '@/domains/rights-requests/types';
import {
  EXTENSION_REASONS,
  EXTENSION_REASON_LABELS,
  REFUSAL_REASONS,
  REFUSAL_REASON_LABELS,
  RIGHTS_REQUEST_LIMITS,
  RIGHTS_REQUEST_STATUS_LABELS,
  RIGHTS_REQUEST_TYPE_LABELS,
  type RightsRequestStatus,
} from '@/domains/rights-requests/vocabulary';

/** Sentinel for "nothing chosen"; an option value is never the empty string. */
const NOT_CHOSEN = 'none';

type Run = (path: string, body: Record<string, unknown>, success: string) => void;

function DetailRow({ term, children }: { term: string; children: ReactNode }) {
  return (
    <div className="grid gap-0.5 sm:grid-cols-[10rem_1fr] sm:gap-4">
      <dt className="text-muted-foreground text-sm">{term}</dt>
      <dd className="text-sm break-words whitespace-pre-wrap">{children}</dd>
    </div>
  );
}

function NoteField({
  id,
  label,
  value,
  error,
  required,
  onChange,
}: {
  id: string;
  label: string;
  value: string;
  error: string | undefined;
  required: boolean;
  onChange: (value: string) => void;
}) {
  return (
    <Field
      id={id}
      label={required ? label : `${label} (optional)`}
      required={required}
      error={error}
      description="Stored encrypted under the organisation’s key."
    >
      {(props) => (
        <Textarea
          {...props}
          value={value}
          maxLength={RIGHTS_REQUEST_LIMITS.note}
          onChange={(event) => onChange(event.target.value)}
        />
      )}
    </Field>
  );
}

function OutcomeForm({
  request,
  busy,
  run,
}: {
  request: RightsRequestDetail;
  busy: boolean;
  run: Run;
}) {
  const [outcome, setOutcome] = useState<RightsRequestStatus | null>(null);
  const [refusalReason, setRefusalReason] = useState(NOT_CHOSEN);
  const [note, setNote] = useState('');
  const [errors, setErrors] = useState<
    Partial<Record<'outcome' | 'refusalReason' | 'note', string>>
  >({});
  const noteRequired = outcome === 'refused' && refusalReason === 'other';

  function submit() {
    const found: typeof errors = {};
    if (!outcome) found.outcome = 'Choose an outcome.';
    if (outcome === 'refused' && refusalReason === NOT_CHOSEN) {
      found.refusalReason = 'Choose the reason for refusing.';
    }
    if (noteRequired && !note.trim()) found.note = 'Explain the reason.';
    setErrors(found);
    if (!outcome || Object.keys(found).length > 0) {
      focusFirstError(found, [
        ['outcome', `rights-outcome-${request.nextStatuses[0] ?? ''}`],
        ['refusalReason', 'rights-refusal-reason'],
        ['note', 'rights-outcome-note'],
      ]);
      return;
    }
    run(
      '/transition',
      {
        to: outcome,
        ...(outcome === 'refused' ? { refusalReason } : {}),
        ...(note.trim() ? { note: note.trim() } : {}),
      },
      `Outcome recorded: ${RIGHTS_REQUEST_STATUS_LABELS[outcome].toLowerCase()}.`,
    );
  }

  return (
    <form
      noValidate
      aria-labelledby="rights-outcome-heading"
      className="grid gap-4"
      onSubmit={(event) => {
        event.preventDefault();
        submit();
      }}
    >
      <h3 id="rights-outcome-heading" className="font-semibold">
        Record the outcome
      </h3>
      <fieldset
        className="grid gap-2"
        aria-describedby={errors.outcome ? 'rights-outcome-error' : undefined}
      >
        <legend className="text-sm font-medium">How did this request end?</legend>
        {request.nextStatuses.map((status) => (
          <label key={status} className="flex min-h-6 items-center gap-2 text-sm">
            <input
              id={`rights-outcome-${status}`}
              type="radio"
              name="rights-outcome"
              checked={outcome === status}
              onChange={() => {
                setOutcome(status);
                setErrors({});
              }}
            />
            <span>{RIGHTS_REQUEST_STATUS_LABELS[status]}</span>
          </label>
        ))}
        {errors.outcome ? (
          <p
            id="rights-outcome-error"
            role="alert"
            className="text-destructive text-sm font-medium"
          >
            {errors.outcome}
          </p>
        ) : null}
      </fieldset>
      {outcome === 'refused' ? (
        <Field
          id="rights-refusal-reason"
          label="Reason for refusing"
          required
          error={errors.refusalReason}
          description="Tell the person the reason, and how they can complain."
        >
          {(props) => (
            <select
              {...props}
              className={nativeSelectClass}
              value={refusalReason}
              onChange={(event) => setRefusalReason(event.target.value)}
            >
              <option value={NOT_CHOSEN}>Choose a reason</option>
              {REFUSAL_REASONS.map((reason) => (
                <option key={reason} value={reason}>
                  {REFUSAL_REASON_LABELS[reason]}
                </option>
              ))}
            </select>
          )}
        </Field>
      ) : null}
      <NoteField
        id="rights-outcome-note"
        label="Outcome note"
        value={note}
        error={errors.note}
        required={noteRequired}
        onChange={setNote}
      />
      <p className="text-muted-foreground text-sm">
        Recording an outcome closes the request. It cannot be reopened.
      </p>
      <Button type="submit" disabled={busy}>
        {busy ? 'Saving…' : 'Record outcome'}
      </Button>
    </form>
  );
}

function ExtendForm({
  request,
  today,
  busy,
  run,
}: {
  request: RightsRequestDetail;
  today: string;
  busy: boolean;
  run: Run;
}) {
  const [dueOn, setDueOn] = useState('');
  const [reason, setReason] = useState(NOT_CHOSEN);
  const [note, setNote] = useState('');
  const [errors, setErrors] = useState<
    Partial<Record<'dueOn' | 'reason' | 'note', string>>
  >({});
  const dayAfterDue = addCalendarDays(request.dueOn, 1);
  const earliest = dayAfterDue > today ? dayAfterDue : today;
  const noteRequired = reason === 'other';

  function submit() {
    const found: typeof errors = {};
    if (!isCalendarDate(dueOn)) {
      found.dueOn = 'Enter the new due date.';
    } else if (dueOn < earliest) {
      found.dueOn = `Choose ${formatCalendarDate(earliest)} or later.`;
    }
    if (reason === NOT_CHOSEN) found.reason = 'Choose a reason for the extension.';
    if (noteRequired && !note.trim()) found.note = 'Explain the reason.';
    setErrors(found);
    if (Object.keys(found).length > 0) {
      focusFirstError(found, [
        ['dueOn', 'rights-new-due'],
        ['reason', 'rights-extension-reason'],
        ['note', 'rights-extension-note'],
      ]);
      return;
    }
    run(
      '/extend',
      { dueOn, reason, ...(note.trim() ? { note: note.trim() } : {}) },
      `Due date extended to ${formatCalendarDate(dueOn)}.`,
    );
  }

  return (
    <form
      noValidate
      aria-labelledby="rights-extend-heading"
      className="grid gap-4"
      onSubmit={(event) => {
        event.preventDefault();
        submit();
      }}
    >
      <h3 id="rights-extend-heading" className="font-semibold">
        Extend the due date
      </h3>
      <Field
        id="rights-new-due"
        label="New due date"
        required
        error={errors.dueOn}
        description={`Currently ${formatCalendarDate(request.dueOn)}. Let the person know about the delay.`}
      >
        {(props) => (
          <Input
            {...props}
            type="date"
            min={earliest}
            value={dueOn}
            onChange={(event) => setDueOn(event.target.value)}
          />
        )}
      </Field>
      <Field
        id="rights-extension-reason"
        label="Reason for the extension"
        required
        error={errors.reason}
      >
        {(props) => (
          <select
            {...props}
            className={nativeSelectClass}
            value={reason}
            onChange={(event) => setReason(event.target.value)}
          >
            <option value={NOT_CHOSEN}>Choose a reason</option>
            {EXTENSION_REASONS.map((value) => (
              <option key={value} value={value}>
                {EXTENSION_REASON_LABELS[value]}
              </option>
            ))}
          </select>
        )}
      </Field>
      <NoteField
        id="rights-extension-note"
        label="Extension note"
        value={note}
        error={errors.note}
        required={noteRequired}
        onChange={setNote}
      />
      <Button type="submit" variant="outline" disabled={busy}>
        {busy ? 'Saving…' : 'Extend due date'}
      </Button>
    </form>
  );
}

/**
 * One request, with the steps a person may take next. Focus moves to the
 * heading when a request opens or changes, because the control that was just
 * used may no longer exist.
 */
export function RightsRequestDetailPanel({
  request,
  today,
  notice,
  onChanged,
  onClose,
}: {
  request: RightsRequestDetail;
  today: string;
  /** Confirmation of the change that produced this view. */
  notice: string | null;
  onChanged: (updated: RightsRequestDetail, notice: string | null) => void;
  onClose: () => void;
}) {
  const headingRef = useRef<HTMLHeadingElement>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const errorRef = useRef<HTMLDivElement>(null);

  // The submit button is disabled while saving, which drops keyboard focus.
  useEffect(() => {
    if (error) errorRef.current?.focus();
  }, [error]);

  // Before paint, so it cannot take focus back from a field someone has reached.
  useLayoutEffect(() => {
    headingRef.current?.focus();
  }, [request.id, request.version]);

  const run: Run = (path, body, success) => {
    void (async () => {
      setBusy(true);
      setError(null);
      try {
        const updated = await callRightsRequests(`/${request.id}${path}`, {
          ...body,
          version: request.version,
        });
        onChanged(updated, success);
      } catch (caught) {
        setError(caught instanceof Error ? caught.message : 'That could not be saved.');
        if (
          caught instanceof RightsRequestCallError &&
          caught.code === 'CONCURRENCY_CONFLICT'
        ) {
          // Show what the other person saved before anyone tries again.
          const latest = await callRightsRequests(`/${request.id}`).catch(() => null);
          if (latest) onChanged(latest, null);
        }
      } finally {
        setBusy(false);
      }
    })();
  };

  const open = request.nextStatuses.length > 0;
  const extended = request.originalDueOn !== request.dueOn;

  return (
    <section
      aria-labelledby="rights-detail-heading"
      className="border-border grid gap-6 rounded-lg border p-4 sm:p-6"
    >
      <div className="grid gap-3">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <h2
            id="rights-detail-heading"
            ref={headingRef}
            tabIndex={-1}
            className="min-w-0 text-lg font-semibold break-words"
          >
            {RIGHTS_REQUEST_TYPE_LABELS[request.requestType]}: {subjectLabel(request)}
          </h2>
          <Button type="button" size="sm" variant="outline" onClick={onClose}>
            Close details
          </Button>
        </div>
        <div className="flex flex-wrap gap-2">
          <StatusBadge status={request.status} />
          <DueBadge due={request.due} />
        </div>
      </div>

      {error ? (
        <Alert
          ref={errorRef}
          tabIndex={-1}
          role="alert"
          tone="destructive"
          title="Request not updated"
        >
          {error}
        </Alert>
      ) : null}
      {notice && !error ? <Alert tone="success">{notice}</Alert> : null}

      <dl className="grid gap-3">
        <DetailRow term="Received">{formatCalendarDate(request.receivedOn)}</DetailRow>
        <DetailRow term="Due">
          {formatCalendarDate(request.dueOn)}
          {extended
            ? ` (extended from ${formatCalendarDate(request.originalDueOn)})`
            : ''}
        </DetailRow>
        {request.extensionReason ? (
          <DetailRow term="Extension reason">
            {EXTENSION_REASON_LABELS[request.extensionReason]}
          </DetailRow>
        ) : null}
        {request.extensionNote ? (
          <DetailRow term="Extension note">{request.extensionNote}</DetailRow>
        ) : null}
        {request.applicationReference && request.clientName ? (
          <DetailRow term="Person record">{request.clientName}</DetailRow>
        ) : null}
        {request.requesterContact ? (
          <DetailRow term="How to reach them">{request.requesterContact}</DetailRow>
        ) : null}
        {request.notes ? (
          <DetailRow term="What they asked for">{request.notes}</DetailRow>
        ) : null}
        {request.refusalReason ? (
          <DetailRow term="Reason for refusing">
            {REFUSAL_REASON_LABELS[request.refusalReason]}
          </DetailRow>
        ) : null}
        {request.outcomeNote ? (
          <DetailRow term="Outcome note">{request.outcomeNote}</DetailRow>
        ) : null}
      </dl>

      <RequestGuidance request={request} />

      {request.status === 'received' ? (
        <div className="grid justify-items-start gap-2">
          <Button
            type="button"
            disabled={busy}
            onClick={() =>
              run('/transition', { to: 'in_progress' }, 'Request marked as in progress.')
            }
          >
            {busy ? 'Saving…' : 'Start work on this request'}
          </Button>
          <p className="text-muted-foreground text-sm">
            You can record an outcome once the request is in progress.
          </p>
        </div>
      ) : null}
      {request.status === 'in_progress' ? (
        <OutcomeForm
          key={`outcome-${request.version}`}
          request={request}
          busy={busy}
          run={run}
        />
      ) : null}
      {open ? (
        <ExtendForm
          key={`extend-${request.version}`}
          request={request}
          today={today}
          busy={busy}
          run={run}
        />
      ) : null}
    </section>
  );
}
