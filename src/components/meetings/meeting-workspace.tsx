'use client';

import { useRouter } from 'next/navigation';
import { useState } from 'react';
import {
  CaseGovernanceWorkspace,
  type CaseGovernanceWorkspaceProps,
} from '@/components/applications/case-governance-workspace';
import { MeetingDetailsForm } from '@/components/meetings/meeting-details-form';
import { Alert } from '@/components/ui/alert';
import { COMMITTEE_STATUSES } from '@/domains/applications/workflow';
import { Button } from '@/components/ui/button';
import { Label } from '@/components/ui/label';
import { PrintButton } from '@/components/ui/print-button';
import { Textarea } from '@/components/ui/textarea';
import { useHydrated } from '@/lib/hooks/use-hydrated';

interface PackDocument {
  id: string;
  fileName: string;
  status: string;
  classification: string | null;
}

interface MeetingConflict {
  id: string;
  applicationId: string;
  declaredByUserId: string;
  status: string;
  reason: string | null;
}

export interface MeetingWorkspaceProps {
  meeting: {
    id: string;
    title: string;
    scheduledStart: string;
    scheduledEnd: string | null;
    location: string | null;
    status: string;
    notes: string | null;
    minutes: string | null;
    minutesRecordedAt: string | null;
    quorumPresent: boolean | null;
    quorumNote: string | null;
    quorumAttestedAt: string | null;
  };
  packVisible: boolean;
  agenda: Array<{
    id: string;
    applicationId: string;
    reference: string;
    applicationStatus: string;
    notes: string | null;
    documents: PackDocument[];
    actorConflicted: boolean;
    conflicts: MeetingConflict[];
    decisions: CaseGovernanceWorkspaceProps['decisions'];
  }>;
  cases: Array<{ id: string; reference: string; status: string }>;
  roster: Array<{ userId: string; name: string }>;
  attendance: Array<{ userId: string; present: boolean; note: string | null }>;
  currentUserId: string;
  permissions: {
    /** Change its details, or cancel it. */
    cancel: boolean;
    agenda: boolean;
    declareConflict: boolean;
    recordRoll: boolean;
    selfAttendance: boolean;
    proposeDecision: boolean;
    vote: boolean;
    finaliseDecision: boolean;
  };
}

function memberName(
  roster: MeetingWorkspaceProps['roster'],
  userId: string,
  self: string,
) {
  if (userId === self) return 'You';
  return roster.find((member) => member.userId === userId)?.name ?? 'A member';
}

/** Minutes being written, or just saved while the page still holds the old ones. */
interface MinutesDraft {
  text: string;
  /** When the minutes this draft started from were saved. Null if there were none. */
  basedOn: string | null;
  /** Set once saved: the page's saved time then, so newer page data replaces this. */
  savedOver?: string | null;
}

/** ISO timestamps sort as text. */
function isNewer(time: string | null, than: string | null): boolean {
  return (time ?? '') > (than ?? '');
}

function isForCommittee(status: string): boolean {
  return (COMMITTEE_STATUSES as ReadonlySet<string>).has(status);
}

export function MeetingWorkspace({
  meeting,
  packVisible,
  agenda,
  cases,
  roster,
  attendance,
  currentUserId,
  permissions,
}: MeetingWorkspaceProps) {
  const router = useRouter();
  const hydrated = useHydrated();
  const [busy, setBusy] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [message, setMessage] = useState<string | null>(null);
  const [chosenCaseId, setChosenCaseId] = useState('');
  const [confirmCancel, setConfirmCancel] = useState(false);
  const [changing, setChanging] = useState(false);
  const cancelled = meeting.status === 'cancelled';
  const [draft, setDraft] = useState<MinutesDraft | null>(null);
  const saved = draft?.savedOver !== undefined;
  const minutesDraft =
    saved && draft.savedOver !== meeting.minutesRecordedAt ? null : draft;
  const minutes = minutesDraft?.text ?? meeting.minutes ?? '';
  /** Someone else saved minutes after this person began writing. */
  const minutesOvertaken =
    minutesDraft !== null &&
    !saved &&
    isNewer(meeting.minutesRecordedAt, minutesDraft.basedOn);
  const [quorum, setQuorum] = useState<'yes' | 'no' | ''>(
    meeting.quorumPresent === null ? '' : meeting.quorumPresent ? 'yes' : 'no',
  );
  const [quorumNote, setQuorumNote] = useState(meeting.quorumNote ?? '');
  const [conflictReason, setConflictReason] = useState('');

  const onAgenda = new Set(agenda.map((item) => item.applicationId));
  const availableCases = cases.filter((item) => !onAgenda.has(item.id));
  // The case chosen last may be on the agenda by now, so use the one on show.
  const caseToAdd =
    availableCases.find((item) => item.id === chosenCaseId) ?? availableCases[0];
  const caseGroups = [
    {
      label: 'Ready for the committee',
      cases: availableCases.filter((item) => isForCommittee(item.status)),
    },
    {
      label: 'Other open cases',
      cases: availableCases.filter((item) => !isForCommittee(item.status)),
    },
  ].filter((group) => group.cases.length > 0);

  async function send(
    key: string,
    url: string,
    method: 'POST' | 'DELETE',
    body: Record<string, unknown> | null,
    success: string,
    on: { saved?: (data: unknown) => void; conflict?: string } = {},
  ) {
    setBusy(key);
    setError(null);
    setMessage(null);
    try {
      const response = await fetch(url, {
        method,
        // The mutation guard needs the JSON content type even without a body.
        headers: { 'Content-Type': 'application/json' },
        ...(body ? { body: JSON.stringify(body) } : {}),
      });
      if (response.status === 409 && on.conflict) {
        setError(on.conflict);
        router.refresh();
        return;
      }
      if (!response.ok) {
        setError(
          response.status === 403
            ? 'Your role does not allow that, or the record is no longer available.'
            : 'That could not be saved. Refresh the meeting and try again.',
        );
        return;
      }
      on.saved?.(await response.json().catch(() => null));
      setMessage(success);
      router.refresh();
    } catch {
      setError('That could not be saved. Check your connection and try again.');
    } finally {
      setBusy(null);
    }
  }

  /** The change was saved, but a case it affects could not be moved. */
  function warnIfCasesWereLeft(data: unknown) {
    const left = (data as { casesNotReturned?: number } | null)?.casesNotReturned ?? 0;
    if (left === 0) return;
    setError(
      `${left} ${left === 1 ? 'case is' : 'cases are'} still marked as in committee. Put ${left === 1 ? 'it' : 'them'} on another agenda so ${left === 1 ? 'it is' : 'they are'} not missed.`,
    );
  }

  function saveMinutes() {
    const basedOn = minutesDraft?.basedOn ?? null;
    const savedOver = meeting.minutesRecordedAt;
    void send(
      'minutes',
      `/api/meetings/${meeting.id}/minutes`,
      'POST',
      // Newer minutes are on screen by now, so replacing them is a choice.
      { minutes, seenRecordedAt: isNewer(basedOn, savedOver) ? basedOn : savedOver },
      'Minutes recorded.',
      {
        saved: (data) => {
          const time = (data as { meeting?: { minutesRecordedAt?: unknown } } | null)
            ?.meeting?.minutesRecordedAt;
          setDraft({
            text: minutes.trim(),
            basedOn: typeof time === 'string' ? time : savedOver,
            savedOver,
          });
        },
        conflict:
          'Someone else saved minutes after you opened this page, so yours were not saved. Your text is still in the box, and the saved minutes are shown above it.',
      },
    );
  }

  return (
    <div className="flex flex-col gap-10">
      <header>
        <div className="flex flex-wrap items-end justify-between gap-3">
          <div>
            <p className="text-muted-foreground text-sm font-medium">Committee meeting</p>
            <h1 className="mt-1 text-3xl font-semibold tracking-tight">
              {meeting.title}
            </h1>
          </div>
          <div className="flex flex-wrap gap-2 print:hidden">
            {permissions.cancel && !cancelled && !changing ? (
              <Button
                type="button"
                variant="outline"
                disabled={!hydrated || busy !== null}
                onClick={() => {
                  setMessage(null);
                  setChanging(true);
                }}
              >
                Change details
              </Button>
            ) : null}
            {permissions.cancel && !cancelled && !confirmCancel ? (
              <Button
                type="button"
                variant="outline"
                disabled={!hydrated || busy !== null}
                onClick={() => setConfirmCancel(true)}
              >
                Cancel meeting
              </Button>
            ) : null}
            <PrintButton label="Print meeting summary" />
          </div>
        </div>
        <p className="text-muted-foreground mt-2 text-sm">
          {new Date(meeting.scheduledStart).toLocaleString('en-AU')}
          {meeting.scheduledEnd
            ? ` – ${new Date(meeting.scheduledEnd).toLocaleString('en-AU')}`
            : ''}
          {meeting.location ? ` · ${meeting.location}` : ''} · {meeting.status}
        </p>
        {meeting.notes ? (
          <p className="mt-3 whitespace-pre-wrap">{meeting.notes}</p>
        ) : null}
      </header>

      {cancelled ? (
        <Alert tone="warning" title="This meeting is cancelled">
          Its cases need another meeting. The agenda below is kept as a record.
        </Alert>
      ) : null}
      {changing && !cancelled ? (
        <MeetingDetailsForm
          meetingId={meeting.id}
          saved={{
            title: meeting.title,
            scheduledStart: meeting.scheduledStart,
            scheduledEnd: meeting.scheduledEnd,
            location: meeting.location,
          }}
          onDone={(saved) => {
            setChanging(false);
            if (saved) {
              setError(null);
              setMessage(saved);
            }
          }}
        />
      ) : null}
      {confirmCancel && !cancelled ? (
        <section
          aria-labelledby="cancel-meeting-heading"
          className="border-border flex flex-col gap-3 rounded-lg border p-4 print:hidden"
        >
          <h2 id="cancel-meeting-heading" className="font-semibold">
            Cancel this meeting?
          </h2>
          <p className="text-sm">
            It stays on the calendar, marked as cancelled, and this cannot be undone. Its
            cases go back to being ready for the committee, unless they are on another
            meeting or have a vote open. Committee members get a notice.
          </p>
          <div className="flex flex-wrap gap-2">
            <Button
              type="button"
              variant="destructive"
              disabled={!hydrated || busy !== null}
              onClick={() =>
                void send(
                  'cancel-meeting',
                  `/api/meetings/${meeting.id}`,
                  'DELETE',
                  null,
                  'Meeting cancelled.',
                  {
                    saved: (data) => {
                      setConfirmCancel(false);
                      warnIfCasesWereLeft(data);
                    },
                    conflict:
                      'This meeting has minutes or a recorded outcome, so it cannot be cancelled.',
                  },
                )
              }
            >
              {busy === 'cancel-meeting' ? 'Cancelling…' : 'Yes, cancel the meeting'}
            </Button>
            <Button
              type="button"
              variant="ghost"
              disabled={busy !== null}
              onClick={() => setConfirmCancel(false)}
            >
              Keep the meeting
            </Button>
          </div>
        </section>
      ) : null}

      {error ? (
        <Alert tone="destructive" role="alert" title="Not saved">
          {error}
        </Alert>
      ) : null}
      {message ? (
        <Alert tone="success" title="Recorded">
          {message}
        </Alert>
      ) : null}

      <section aria-labelledby="agenda-heading" className="flex flex-col gap-4">
        <h2 id="agenda-heading" className="text-xl font-semibold">
          Agenda
        </h2>
        {permissions.agenda && !cancelled && availableCases.length > 0 ? (
          <form
            className="flex flex-wrap items-end gap-3 print:hidden"
            onSubmit={(event) => {
              event.preventDefault();
              void send(
                'add-agenda',
                `/api/meetings/${meeting.id}/agenda`,
                'POST',
                { applicationId: caseToAdd?.id },
                'Case added to the agenda.',
              );
            }}
          >
            <div>
              <Label htmlFor="agenda-case">Add a case</Label>
              <select
                id="agenda-case"
                value={caseToAdd?.id ?? ''}
                onChange={(event) => setChosenCaseId(event.target.value)}
                disabled={!hydrated}
                className="border-input bg-surface mt-2 h-10 rounded-md border px-3 text-sm"
              >
                {caseGroups.map((group) => (
                  <optgroup key={group.label} label={group.label}>
                    {group.cases.map((item) => (
                      <option key={item.id} value={item.id}>
                        {item.reference} ({item.status.replaceAll('_', ' ')})
                      </option>
                    ))}
                  </optgroup>
                ))}
              </select>
            </div>
            <Button type="submit" disabled={!hydrated || busy !== null || !caseToAdd}>
              {busy === 'add-agenda' ? 'Adding…' : 'Add to agenda'}
            </Button>
          </form>
        ) : null}
        {agenda.length === 0 ? (
          <p className="text-muted-foreground text-sm">No cases on this agenda yet.</p>
        ) : (
          <ol className="flex flex-col gap-8">
            {agenda.map((item, index) => {
              const activeConflict = item.conflicts.some(
                (conflict) =>
                  conflict.declaredByUserId === currentUserId &&
                  (conflict.status === 'declared' || conflict.status === 'recused'),
              );
              return (
                <li key={item.id} className="border-border rounded-xl border p-4">
                  <div className="flex flex-wrap items-baseline justify-between gap-2">
                    <h3 className="text-lg font-semibold">
                      {index + 1}. {item.reference}
                    </h3>
                    <span className="text-muted-foreground text-sm">
                      {item.applicationStatus.replaceAll('_', ' ')}
                    </span>
                  </div>
                  {item.notes ? <p className="mt-2 text-sm">{item.notes}</p> : null}
                  {packVisible ? (
                    <div className="mt-3">
                      <p className="text-sm font-semibold">Pack documents</p>
                      {item.documents.length === 0 ? (
                        <p className="text-muted-foreground mt-1 text-sm">
                          No documents on the case record.
                        </p>
                      ) : (
                        <ul className="mt-1 text-sm">
                          {item.documents.map((document) => (
                            <li key={document.id}>
                              {document.fileName} — {document.status}
                              {document.classification
                                ? ` · ${document.classification}`
                                : ''}
                            </li>
                          ))}
                        </ul>
                      )}
                    </div>
                  ) : null}

                  <div className="mt-4">
                    <p className="text-sm font-semibold">Conflicts</p>
                    {item.conflicts.length === 0 ? (
                      <p className="text-muted-foreground mt-1 text-sm">
                        No conflict recorded for this case.
                      </p>
                    ) : (
                      <ul className="mt-1 text-sm">
                        {item.conflicts.map((conflict) => (
                          <li
                            key={conflict.id}
                            className="flex flex-wrap items-center gap-2 py-1"
                          >
                            <span>
                              {memberName(
                                roster,
                                conflict.declaredByUserId,
                                currentUserId,
                              )}{' '}
                              — {conflict.status}
                              {conflict.reason ? `: ${conflict.reason}` : ''}
                            </span>
                            {permissions.agenda && conflict.status === 'declared' ? (
                              conflict.declaredByUserId === currentUserId ? (
                                <span className="text-muted-foreground text-xs print:hidden">
                                  Another committee member must clear this conflict.
                                </span>
                              ) : (
                                <Button
                                  type="button"
                                  size="sm"
                                  variant="outline"
                                  className="print:hidden"
                                  disabled={!hydrated || busy !== null}
                                  onClick={() =>
                                    void send(
                                      `clear:${conflict.id}`,
                                      `/api/conflicts/${conflict.id}/clear`,
                                      'POST',
                                      {},
                                      'Conflict cleared.',
                                    )
                                  }
                                >
                                  Clear conflict
                                </Button>
                              )
                            ) : null}
                          </li>
                        ))}
                      </ul>
                    )}
                    {permissions.declareConflict && !activeConflict ? (
                      <form
                        className="mt-3 flex flex-wrap items-end gap-3 print:hidden"
                        onSubmit={(event) => {
                          event.preventDefault();
                          void send(
                            `declare:${item.applicationId}`,
                            `/api/meetings/${meeting.id}/conflicts`,
                            'POST',
                            {
                              applicationId: item.applicationId,
                              ...(conflictReason.trim()
                                ? { reason: conflictReason.trim() }
                                : {}),
                            },
                            'Conflict declared. You cannot vote or record the outcome, and any vote you already cast on an open decision is not counted.',
                          );
                        }}
                      >
                        <div className="min-w-48 flex-1">
                          <Label htmlFor={`conflict-${item.id}`}>
                            Declare your conflict (optional reason)
                          </Label>
                          <input
                            id={`conflict-${item.id}`}
                            value={conflictReason}
                            onChange={(event) => setConflictReason(event.target.value)}
                            maxLength={2000}
                            className="border-input bg-surface mt-2 h-10 w-full rounded-md border px-3 text-sm"
                          />
                        </div>
                        <Button
                          type="submit"
                          variant="outline"
                          disabled={!hydrated || busy !== null}
                        >
                          Declare conflict
                        </Button>
                      </form>
                    ) : null}
                  </div>

                  <div className="mt-6">
                    <CaseGovernanceWorkspace
                      applicationId={item.applicationId}
                      applicationStatus={item.applicationStatus}
                      reviews={[]}
                      decisions={item.decisions}
                      permissions={{
                        createReview: false,
                        finaliseReview: false,
                        proposeDecision: permissions.proposeDecision,
                        vote: permissions.vote,
                        finaliseDecision: permissions.finaliseDecision,
                      }}
                      actorConflicted={item.actorConflicted || activeConflict}
                      lockedMeetingId={meeting.id}
                      hideReviews
                    />
                  </div>

                  {permissions.agenda && !cancelled ? (
                    <Button
                      type="button"
                      variant="ghost"
                      className="mt-2 print:hidden"
                      disabled={!hydrated || busy !== null}
                      onClick={() =>
                        void send(
                          `remove:${item.id}`,
                          `/api/meetings/${meeting.id}/agenda/${item.id}`,
                          'DELETE',
                          null,
                          'Case removed from the agenda.',
                          { saved: warnIfCasesWereLeft },
                        )
                      }
                    >
                      Remove from agenda
                    </Button>
                  ) : null}
                </li>
              );
            })}
          </ol>
        )}
      </section>

      <section aria-labelledby="attendance-heading" className="flex flex-col gap-3">
        <h2 id="attendance-heading" className="text-xl font-semibold">
          Attendance
        </h2>
        <p className="text-muted-foreground text-sm">
          A person records who was present. This list is not counted, and it does not
          decide quorum.
        </p>
        <ul className="divide-border divide-y">
          {roster.map((member) => {
            const recorded = attendance.find((row) => row.userId === member.userId);
            const canRecord =
              permissions.recordRoll ||
              (permissions.selfAttendance && member.userId === currentUserId);
            return (
              <li key={member.userId} className="flex flex-wrap items-center gap-3 py-2">
                <span className="min-w-40 font-medium">{member.name}</span>
                <span className="text-muted-foreground text-sm">
                  {recorded
                    ? recorded.present
                      ? 'Recorded present'
                      : 'Recorded absent'
                    : 'Not yet recorded'}
                </span>
                {canRecord ? (
                  <span className="flex gap-2 print:hidden">
                    <Button
                      type="button"
                      size="sm"
                      variant="outline"
                      disabled={!hydrated || busy !== null}
                      onClick={() =>
                        void send(
                          `attend:${member.userId}:yes`,
                          `/api/meetings/${meeting.id}/attendance`,
                          'POST',
                          { userId: member.userId, present: true },
                          'Attendance recorded.',
                        )
                      }
                    >
                      Present
                    </Button>
                    <Button
                      type="button"
                      size="sm"
                      variant="outline"
                      disabled={!hydrated || busy !== null}
                      onClick={() =>
                        void send(
                          `attend:${member.userId}:no`,
                          `/api/meetings/${meeting.id}/attendance`,
                          'POST',
                          { userId: member.userId, present: false },
                          'Attendance recorded.',
                        )
                      }
                    >
                      Absent
                    </Button>
                  </span>
                ) : null}
              </li>
            );
          })}
        </ul>
      </section>

      {permissions.recordRoll && !cancelled ? (
        <section aria-labelledby="quorum-heading" className="flex flex-col gap-3">
          <h2 id="quorum-heading" className="text-xl font-semibold">
            Quorum
          </h2>
          <p className="text-muted-foreground text-sm">
            Attest whether quorum was present. BlakPath does not calculate this from the
            attendance list.
          </p>
          {meeting.quorumAttestedAt ? (
            <p className="text-sm">
              Last attestation:{' '}
              {meeting.quorumPresent ? 'quorum was present' : 'quorum was not present'} at{' '}
              {new Date(meeting.quorumAttestedAt).toLocaleString('en-AU')}.
            </p>
          ) : (
            <p className="text-muted-foreground text-sm">Quorum has not been attested.</p>
          )}
          {meeting.quorumNote ? (
            <p className="hidden text-sm whitespace-pre-wrap print:block">
              Quorum note: {meeting.quorumNote}
            </p>
          ) : null}
          <form
            className="grid gap-3 print:hidden"
            onSubmit={(event) => {
              event.preventDefault();
              if (quorum !== 'yes' && quorum !== 'no') return;
              void send(
                'quorum',
                `/api/meetings/${meeting.id}/quorum`,
                'POST',
                {
                  present: quorum === 'yes',
                  ...(quorumNote.trim() ? { note: quorumNote.trim() } : {}),
                  seenRecordedAt: meeting.quorumAttestedAt,
                },
                'Quorum attestation recorded.',
                {
                  conflict:
                    'Someone else recorded quorum after you opened this page, so yours was not recorded. Their attestation is shown under Quorum. Check it, and record yours again if it should replace theirs.',
                },
              );
            }}
          >
            <fieldset className="grid gap-2">
              <legend className="text-sm font-semibold">Your attestation</legend>
              <label className="flex items-center gap-2 text-sm">
                <input
                  type="radio"
                  name="quorum"
                  value="yes"
                  checked={quorum === 'yes'}
                  onChange={() => setQuorum('yes')}
                />
                Quorum was present
              </label>
              <label className="flex items-center gap-2 text-sm">
                <input
                  type="radio"
                  name="quorum"
                  value="no"
                  checked={quorum === 'no'}
                  onChange={() => setQuorum('no')}
                />
                Quorum was not present
              </label>
            </fieldset>
            <div>
              <Label htmlFor="quorum-note">Note (optional)</Label>
              <Textarea
                id="quorum-note"
                className="mt-2"
                value={quorumNote}
                onChange={(event) => setQuorumNote(event.target.value)}
                maxLength={2000}
              />
            </div>
            <Button
              type="submit"
              disabled={!hydrated || busy !== null || quorum === ''}
              className="w-fit"
            >
              {busy === 'quorum' ? 'Recording…' : 'Record quorum attestation'}
            </Button>
          </form>
        </section>
      ) : null}

      <section aria-labelledby="minutes-heading" className="flex flex-col gap-3">
        <h2 id="minutes-heading" className="text-xl font-semibold">
          Minutes
        </h2>
        {permissions.recordRoll && !cancelled ? (
          <>
            <form
              className="grid gap-3 print:hidden"
              onSubmit={(event) => {
                event.preventDefault();
                saveMinutes();
              }}
            >
              {minutesOvertaken ? (
                <Alert tone="warning" title="Someone else has saved minutes">
                  <p>
                    They were saved while you were writing. Your text is still in the box
                    below and is not saved. The saved minutes are:
                  </p>
                  <blockquote className="my-3 border-l-2 pl-3 whitespace-pre-wrap">
                    {meeting.minutes}
                  </blockquote>
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    onClick={() => setDraft(null)}
                  >
                    Discard mine and keep these
                  </Button>
                </Alert>
              ) : null}
              <Label htmlFor="minutes">Minutes written by a person</Label>
              <Textarea
                id="minutes"
                value={minutes}
                onChange={(event) =>
                  setDraft({
                    text: event.target.value,
                    basedOn: minutesDraft
                      ? minutesDraft.basedOn
                      : meeting.minutesRecordedAt,
                  })
                }
                maxLength={20000}
                rows={8}
                required
              />
              <Button
                type="submit"
                disabled={!hydrated || busy !== null || minutes.trim().length === 0}
                className="w-fit"
              >
                {busy === 'minutes'
                  ? 'Saving…'
                  : minutesOvertaken
                    ? 'Replace the saved minutes with mine'
                    : 'Save minutes'}
              </Button>
            </form>
            <p className="hidden text-sm whitespace-pre-wrap print:block">
              {meeting.minutes ?? 'Minutes have not been recorded.'}
            </p>
          </>
        ) : (
          <p className="text-sm whitespace-pre-wrap">
            {meeting.minutes ?? 'Minutes have not been recorded.'}
          </p>
        )}
      </section>

      {packVisible ? (
        <p className="text-muted-foreground text-xs">
          Opening this meeting pack is recorded in the audit trail.
        </p>
      ) : (
        <Alert tone="info" title="Meeting pack">
          You can work with the agenda your role allows. The confidential pack, including
          document names, is limited to people with meeting pack access.
        </Alert>
      )}
    </div>
  );
}
