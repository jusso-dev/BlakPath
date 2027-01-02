'use client';

import Link from 'next/link';
import { useMemo, useState } from 'react';
import { useRouter } from 'next/navigation';
import { StepUpDialog, useStepUp } from '@/components/auth/step-up-dialog';
import { staffDownload, staffJson } from '@/components/staff-tools/request';
import { Alert } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { NOBODY_ASSIGNED } from '@/domains/applications/workflow';
import { useHydrated } from '@/lib/hooks/use-hydrated';

export interface RegisterApplication {
  id: string;
  reference: string;
  applicantName: string;
  status: string;
  priority: string;
  createdAt: string;
}

export interface RegisterParticipant {
  userId: string;
  name: string;
  email: string;
}

export interface RegisterClient {
  id: string;
  displayName: string;
}

export interface RegisterAssignee {
  userId: string;
  name: string;
}

export interface RegisterMeeting {
  id: string;
  title: string;
  scheduledStart: string;
}

export interface RegisterFilters {
  q: string;
  status: string;
  assignee: string;
  cursor: string;
}

export interface RegisterExportRequest {
  id: string;
  status: string;
  createdAt: string;
  rowCount: number | null;
  from: string | null;
  to: string | null;
  applicationStatus: string | null;
}

function registerHref(filters: RegisterFilters, cursor?: string): string {
  const params = new URLSearchParams();
  if (filters.q) params.set('q', filters.q);
  if (filters.status) params.set('status', filters.status);
  if (filters.assignee) params.set('assignee', filters.assignee);
  if (cursor) params.set('cursor', cursor);
  const query = params.toString();
  return query ? `/applications?${query}` : '/applications';
}

function label(value: string): string {
  return value.replaceAll('_', ' ').replace(/\b\w/g, (letter) => letter.toUpperCase());
}

/** A deliberately plain register: find a case, then take the next safe action. */
export function ApplicationRegister({
  applications,
  participants,
  clients,
  assignees,
  meetings = [],
  exports,
  statuses,
  filters,
  nextCursor,
  currentUserId,
  canCreate,
  canExport,
  canAssign = false,
  canManageAgenda = false,
}: {
  applications: RegisterApplication[];
  participants: RegisterParticipant[];
  clients: RegisterClient[];
  assignees: RegisterAssignee[];
  meetings?: RegisterMeeting[] | undefined;
  exports: RegisterExportRequest[];
  statuses: readonly string[];
  filters: RegisterFilters;
  nextCursor: string | null;
  currentUserId: string;
  canCreate: boolean;
  canExport: boolean;
  canAssign?: boolean | undefined;
  canManageAgenda?: boolean | undefined;
}) {
  const router = useRouter();
  const [name, setName] = useState('');
  const [priority, setPriority] = useState('normal');
  const [applicantUserId, setApplicantUserId] = useState('');
  const [clientId, setClientId] = useState('');
  const [busy, setBusy] = useState(false);
  const hydrated = useHydrated();
  const stepUp = useStepUp();
  const [error, setError] = useState<string | null>(null);
  const [exportBusy, setExportBusy] = useState(false);
  const [exportError, setExportError] = useState<string | null>(null);
  const [exportMessage, setExportMessage] = useState<string | null>(null);
  const [selectedIds, setSelectedIds] = useState<string[]>([]);
  const [bulkAssigneeId, setBulkAssigneeId] = useState('');
  const [bulkMeetingId, setBulkMeetingId] = useState('');
  const [bulkBusy, setBulkBusy] = useState(false);
  const [bulkError, setBulkError] = useState<string | null>(null);
  const [bulkMessage, setBulkMessage] = useState<string | null>(null);

  const assigneeOptions =
    assignees.length > 0
      ? assignees
      : currentUserId
        ? [{ userId: currentUserId, name: 'Assigned to me' }]
        : [];
  const filtered = applications;
  const hasFilters = Boolean(
    filters.q || filters.status || filters.assignee || filters.cursor,
  );
  const canBulkAct = (canAssign || canManageAgenda) && filtered.length > 0;
  const visibleIdSet = useMemo(() => new Set(filtered.map((a) => a.id)), [filtered]);
  const selectedVisibleIds = useMemo(
    () => selectedIds.filter((id) => visibleIdSet.has(id)),
    [selectedIds, visibleIdSet],
  );
  const selectedVisibleSet = useMemo(
    () => new Set(selectedVisibleIds),
    [selectedVisibleIds],
  );
  const allVisibleSelected =
    filtered.length > 0 && selectedVisibleIds.length === filtered.length;

  function toggleRowSelection(id: string) {
    setSelectedIds((current) => {
      const cleaned = current.filter((item) => visibleIdSet.has(item));
      return cleaned.includes(id)
        ? cleaned.filter((item) => item !== id)
        : [...cleaned, id];
    });
  }

  function toggleAllVisible() {
    if (allVisibleSelected) {
      setSelectedIds([]);
      return;
    }
    setSelectedIds(filtered.map((item) => item.id));
  }

  async function onBulkAssign() {
    if (bulkBusy || selectedVisibleIds.length === 0) return;
    if (!bulkAssigneeId) {
      setBulkError('Choose a staff member to assign the selected cases to.');
      return;
    }
    setBulkBusy(true);
    setBulkError(null);
    setBulkMessage(null);
    try {
      const response = await fetch('/api/applications/bulk/assign', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          applicationIds: selectedVisibleIds,
          assigneeUserId: bulkAssigneeId,
        }),
      });
      if (!response.ok) {
        setBulkError(
          response.status === 403
            ? 'You do not have permission to assign applications.'
            : 'We could not assign those applications. Please try again.',
        );
        return;
      }
      const data = (await response.json()) as {
        succeeded: string[];
        skipped: Array<{ id: string; reason: string }>;
      };
      const done = data.succeeded.length;
      const skipped = data.skipped.length;
      setSelectedIds([]);
      setBulkMessage(
        skipped > 0
          ? `Assigned ${done} ${done === 1 ? 'application' : 'applications'}; ${skipped} unavailable.`
          : `Assigned ${done} ${done === 1 ? 'application' : 'applications'}.`,
      );
      router.refresh();
    } catch {
      setBulkError(
        'We could not assign those applications. Check your connection and try again.',
      );
    } finally {
      setBulkBusy(false);
    }
  }

  async function onBulkAddToAgenda() {
    if (bulkBusy || selectedVisibleIds.length === 0) return;
    if (!bulkMeetingId) {
      setBulkError('Choose a committee meeting to add the selected cases to.');
      return;
    }
    setBulkBusy(true);
    setBulkError(null);
    setBulkMessage(null);
    try {
      const response = await fetch(`/api/meetings/${bulkMeetingId}/agenda/bulk`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ applicationIds: selectedVisibleIds }),
      });
      if (!response.ok) {
        setBulkError(
          response.status === 403
            ? 'You do not have permission to update that meeting agenda.'
            : 'We could not add those applications to the agenda. Please try again.',
        );
        return;
      }
      const data = (await response.json()) as {
        succeeded: string[];
        skipped: Array<{ id: string; reason: 'already_on_agenda' | 'unavailable' }>;
        schedulingPending?: string[];
      };
      const done = data.succeeded.length;
      const already = data.skipped.filter((s) => s.reason === 'already_on_agenda').length;
      const unavailable = data.skipped.filter((s) => s.reason === 'unavailable').length;
      const pendingIds = data.schedulingPending ?? [];
      const pending = pendingIds.length;
      const notes: string[] = [];
      if (already > 0) notes.push(`${already} already on agenda`);
      if (unavailable > 0) notes.push(`${unavailable} unavailable`);
      if (pending > 0) {
        notes.push(
          `${pending} still ${pending === 1 ? 'needs' : 'need'} committee status update — retry to finish`,
        );
      }
      setSelectedIds(pending > 0 ? pendingIds : []);
      setBulkMessage(
        notes.length > 0
          ? `Added ${done} ${done === 1 ? 'application' : 'applications'} to the meeting agenda (${notes.join(', ')}).`
          : `Added ${done} ${done === 1 ? 'application' : 'applications'} to the meeting agenda.`,
      );
      router.refresh();
    } catch {
      setBulkError(
        'We could not add those applications to the agenda. Check your connection and try again.',
      );
    } finally {
      setBulkBusy(false);
    }
  }

  async function create(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!name.trim() || busy) return;
    setBusy(true);
    setError(null);
    try {
      const response = await fetch('/api/applications', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          applicantName: name,
          priority,
          applicantUserId: applicantUserId || undefined,
          clientId: clientId || undefined,
        }),
      });
      if (!response.ok) {
        setError(
          response.status === 403
            ? 'You do not have access to start an application.'
            : 'We could not start that application. Please try again.',
        );
        return;
      }
      const data = (await response.json()) as { application: { id: string } };
      router.push(`/applications/${data.application.id}`);
      router.refresh();
    } catch {
      setError(
        'We could not start that application. Check your connection and try again.',
      );
    } finally {
      setBusy(false);
    }
  }

  async function download(id: string) {
    if (exportBusy) return;
    setExportBusy(true);
    setExportError(null);
    try {
      await staffDownload(`/api/reports/exports/${id}/download`, () => stepUp.request());
    } catch (caught) {
      setExportError(
        caught instanceof Error ? caught.message : 'That file could not be downloaded.',
      );
    } finally {
      setExportBusy(false);
    }
  }

  async function requestExport(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (exportBusy) return;
    setExportBusy(true);
    setExportError(null);
    setExportMessage(null);
    const form = new FormData(event.currentTarget);
    const status = String(form.get('status') ?? '');
    const from = String(form.get('from') ?? '');
    const to = String(form.get('to') ?? '');
    try {
      await staffJson(
        '/api/reports/exports',
        'POST',
        {
          type: 'applications',
          ...(status ? { status } : {}),
          ...(from ? { from } : {}),
          ...(to ? { to } : {}),
        },
        () => stepUp.request(),
      );
      setExportMessage('Export requested. The file will appear below when it is ready.');
      router.refresh();
    } catch (caught) {
      setExportError(
        caught instanceof Error ? caught.message : 'We could not start that export.',
      );
    } finally {
      setExportBusy(false);
    }
  }

  return (
    <div className="flex flex-col gap-8">
      <StepUpDialog open={stepUp.open} onFinish={stepUp.finish} />
      <section className="grid gap-6 lg:grid-cols-[minmax(0,1fr)_22rem]">
        <div>
          <p className="text-muted-foreground text-sm font-medium">Case register</p>
          <h1 className="mt-1 text-3xl font-semibold tracking-tight">Applications</h1>
          <p className="text-muted-foreground mt-2 max-w-2xl">
            {canCreate
              ? 'Find an existing matter or start a new record.'
              : 'Find an existing matter.'}{' '}
            BlakPath records the work your organisation does, it never makes a
            determination about a person.
          </p>
        </div>
        {canCreate ? (
          <Card>
            <CardHeader>
              <CardTitle className="text-base">Start an application</CardTitle>
            </CardHeader>
            <CardContent>
              <form className="flex flex-col gap-4" onSubmit={create}>
                <div className="grid gap-2">
                  <Label htmlFor="applicant-name">Name as provided</Label>
                  <Input
                    id="applicant-name"
                    value={name}
                    onChange={(event) => setName(event.target.value)}
                    maxLength={200}
                    required
                  />
                </div>
                <div className="grid gap-2">
                  <Label htmlFor="applicant-account">Applicant account (optional)</Label>
                  <select
                    id="applicant-account"
                    value={applicantUserId}
                    disabled={!hydrated}
                    onChange={(event) => setApplicantUserId(event.target.value)}
                    className="border-input bg-surface h-10 rounded-md border px-3 text-sm"
                  >
                    <option value="">Not linked yet</option>
                    {participants.map((participant) => (
                      <option key={participant.userId} value={participant.userId}>
                        {participant.name} ({participant.email})
                      </option>
                    ))}
                  </select>
                  <p className="text-muted-foreground text-xs">
                    Linking lets the applicant view this case and upload their own
                    evidence.
                  </p>
                </div>
                <div className="grid gap-2">
                  <Label htmlFor="application-client">Client record (optional)</Label>
                  <select
                    id="application-client"
                    value={clientId}
                    disabled={!hydrated}
                    onChange={(event) => setClientId(event.target.value)}
                    className="border-input bg-surface h-10 rounded-md border px-3 text-sm"
                  >
                    <option value="">Not linked yet</option>
                    {clients.map((client) => (
                      <option key={client.id} value={client.id}>
                        {client.displayName}
                      </option>
                    ))}
                  </select>
                  <p className="text-muted-foreground text-xs">
                    Linking lets the client&apos;s team read this case. It records a human
                    choice and does not assess identity.
                  </p>
                </div>
                <div className="grid gap-2">
                  <Label htmlFor="application-priority">Handling priority</Label>
                  <select
                    id="application-priority"
                    value={priority}
                    disabled={!hydrated}
                    onChange={(event) => setPriority(event.target.value)}
                    className="border-input bg-surface h-10 rounded-md border px-3 text-sm"
                  >
                    <option value="normal">Normal</option>
                    <option value="high">High</option>
                    <option value="low">Low</option>
                  </select>
                </div>
                <Button type="submit" disabled={!hydrated || busy}>
                  {busy ? 'Starting…' : 'Start application'}
                </Button>
              </form>
            </CardContent>
          </Card>
        ) : null}
      </section>

      {error ? (
        <Alert tone="destructive" title="We couldn’t start the application">
          {error}
        </Alert>
      ) : null}

      <section
        aria-labelledby="application-register-heading"
        className="flex flex-col gap-4"
      >
        <div className="flex flex-col justify-between gap-3 sm:flex-row sm:items-end">
          <div>
            <h2 id="application-register-heading" className="text-lg font-semibold">
              Your visible applications
            </h2>
            <p className="text-muted-foreground text-sm">
              Results are limited to cases you are allowed to view.
            </p>
          </div>
          <div className="flex w-full flex-col gap-3 sm:max-w-xl">
            <form method="get" action="/applications">
              <Label htmlFor="application-search" className="sr-only">
                Search applications
              </Label>
              <Input
                id="application-search"
                name="q"
                defaultValue={filters.q}
                maxLength={200}
                placeholder="Search by name or reference"
              />
              {filters.status ? (
                <input type="hidden" name="status" value={filters.status} />
              ) : null}
              {filters.assignee ? (
                <input type="hidden" name="assignee" value={filters.assignee} />
              ) : null}
              <p className="text-muted-foreground mt-1 text-xs">
                Matches a full reference, a full name, or one whole word of a name.
              </p>
            </form>
            <form
              method="get"
              action="/applications"
              className="flex flex-col gap-3 sm:flex-row"
            >
              {filters.q ? <input type="hidden" name="q" value={filters.q} /> : null}
              <div className="grid flex-1 gap-1">
                <Label htmlFor="application-status">Status</Label>
                <select
                  id="application-status"
                  name="status"
                  defaultValue={filters.status}
                  className="border-input bg-surface h-10 rounded-md border px-3 text-sm"
                >
                  <option value="">Any status</option>
                  {statuses.map((status) => (
                    <option key={status} value={status}>
                      {label(status)}
                    </option>
                  ))}
                </select>
              </div>
              <div className="grid flex-1 gap-1">
                <Label htmlFor="application-assignee">Assignee</Label>
                <select
                  id="application-assignee"
                  name="assignee"
                  defaultValue={filters.assignee}
                  className="border-input bg-surface h-10 rounded-md border px-3 text-sm"
                >
                  <option value="">Anyone</option>
                  {assignees.length > 0 ? (
                    <option value={NOBODY_ASSIGNED}>
                      Nobody, or someone who has left
                    </option>
                  ) : null}
                  {assigneeOptions.map((person) => (
                    <option key={person.userId} value={person.userId}>
                      {person.name}
                    </option>
                  ))}
                </select>
              </div>
              <div className="flex items-end">
                <Button type="submit" variant="secondary">
                  Apply
                </Button>
              </div>
            </form>
          </div>
        </div>

        {bulkError ? (
          <Alert tone="destructive" role="alert" title="Bulk action did not complete">
            {bulkError}
          </Alert>
        ) : null}
        {bulkMessage ? (
          <Alert role="status" title="Bulk action completed">
            {bulkMessage}
          </Alert>
        ) : null}

        {canBulkAct ? (
          <div className="border-border bg-surface-muted/40 flex flex-col gap-3 rounded-lg border p-3">
            <div className="flex flex-wrap items-center justify-between gap-3">
              <label className="inline-flex items-center gap-2 text-sm font-medium">
                <input
                  type="checkbox"
                  checked={allVisibleSelected}
                  disabled={!hydrated || bulkBusy}
                  onChange={toggleAllVisible}
                  className="border-input text-primary focus-visible:ring-ring size-6 rounded"
                />
                Select all visible ({filtered.length})
              </label>
              {selectedVisibleIds.length > 0 ? (
                <div className="flex items-center gap-3 text-sm">
                  <span className="font-medium">
                    {selectedVisibleIds.length} selected
                  </span>
                  <Button
                    type="button"
                    size="sm"
                    variant="ghost"
                    disabled={bulkBusy}
                    onClick={() => setSelectedIds([])}
                  >
                    Clear selection
                  </Button>
                </div>
              ) : null}
            </div>

            {selectedVisibleIds.length > 0 ? (
              <div
                role="region"
                aria-label="Bulk actions"
                className="border-border flex flex-col gap-3 border-t pt-3"
              >
                <div className="flex flex-wrap items-end gap-4">
                  {canAssign ? (
                    <div className="flex flex-wrap items-end gap-2">
                      <div className="grid gap-1">
                        <Label htmlFor="bulk-assign-worker">Assign selected to</Label>
                        <select
                          id="bulk-assign-worker"
                          value={bulkAssigneeId}
                          disabled={!hydrated || bulkBusy}
                          onChange={(event) => setBulkAssigneeId(event.target.value)}
                          className="border-input bg-surface h-9 rounded-md border px-3 text-sm"
                        >
                          <option value="">Choose staff member…</option>
                          {assigneeOptions.map((person) => (
                            <option key={person.userId} value={person.userId}>
                              {person.name}
                            </option>
                          ))}
                        </select>
                      </div>
                      <Button
                        type="button"
                        size="sm"
                        variant="secondary"
                        disabled={!hydrated || bulkBusy}
                        onClick={() => void onBulkAssign()}
                      >
                        {bulkBusy ? 'Working…' : 'Assign selected'}
                      </Button>
                    </div>
                  ) : null}

                  {canManageAgenda ? (
                    <div className="flex flex-wrap items-end gap-2">
                      <div className="grid gap-1">
                        <Label htmlFor="bulk-agenda-meeting">
                          Add selected to meeting agenda
                        </Label>
                        <select
                          id="bulk-agenda-meeting"
                          value={bulkMeetingId}
                          disabled={!hydrated || bulkBusy || meetings.length === 0}
                          onChange={(event) => setBulkMeetingId(event.target.value)}
                          className="border-input bg-surface h-9 rounded-md border px-3 text-sm"
                        >
                          <option value="">
                            {meetings.length === 0
                              ? 'No scheduled meetings'
                              : 'Choose meeting…'}
                          </option>
                          {meetings.map((meeting) => (
                            <option key={meeting.id} value={meeting.id}>
                              {meeting.title} (
                              {hydrated
                                ? new Date(meeting.scheduledStart).toLocaleDateString(
                                    'en-AU',
                                  )
                                : meeting.scheduledStart.slice(0, 10)}
                              )
                            </option>
                          ))}
                        </select>
                      </div>
                      <Button
                        type="button"
                        size="sm"
                        variant="secondary"
                        disabled={!hydrated || bulkBusy || meetings.length === 0}
                        onClick={() => void onBulkAddToAgenda()}
                      >
                        {bulkBusy ? 'Working…' : 'Add to agenda'}
                      </Button>
                    </div>
                  ) : null}
                </div>
                <p className="text-muted-foreground text-xs">
                  Bulk actions only assign staff or schedule committee review. Decisions
                  remain individual recorded human acts.
                </p>
              </div>
            ) : null}
          </div>
        ) : null}

        {filtered.length === 0 ? (
          <Card>
            <CardContent className="text-muted-foreground py-8 text-sm">
              {hasFilters
                ? 'No applications match this search.'
                : canCreate
                  ? 'No applications yet. Start a new application when someone has asked your organisation for support.'
                  : 'There are no applications for you to see yet. They appear here when someone gives you one.'}
            </CardContent>
          </Card>
        ) : (
          <ul className="border-border divide-border divide-y overflow-hidden rounded-lg border">
            {filtered.map((application) => (
              <li key={application.id} className="flex items-stretch">
                {canBulkAct ? (
                  <div className="flex items-center pl-4">
                    <input
                      type="checkbox"
                      aria-label={`Select ${application.applicantName} (${application.reference})`}
                      checked={selectedVisibleSet.has(application.id)}
                      disabled={!hydrated || bulkBusy}
                      onChange={() => toggleRowSelection(application.id)}
                      className="border-input text-primary focus-visible:ring-ring size-6 rounded"
                    />
                  </div>
                ) : null}
                <Link
                  href={`/applications/${application.id}`}
                  className="hover:bg-surface-muted focus-visible:ring-ring flex flex-1 flex-col gap-2 px-4 py-4 transition-colors focus-visible:ring-2 focus-visible:outline-none focus-visible:ring-inset sm:flex-row sm:items-center sm:justify-between"
                >
                  <span>
                    <span className="block font-semibold">
                      {application.applicantName}
                    </span>
                    <span className="text-muted-foreground text-sm">
                      {application.reference}
                    </span>
                  </span>
                  <span className="text-muted-foreground text-sm sm:text-right">
                    <span className="text-foreground block font-medium">
                      {label(application.status)}
                    </span>
                    <span>{label(application.priority)} priority</span>
                  </span>
                </Link>
              </li>
            ))}
          </ul>
        )}

        {filters.cursor || nextCursor ? (
          <nav aria-label="Application pages" className="flex gap-4 text-sm">
            {filters.cursor ? (
              <Link href={registerHref(filters)} className="text-primary underline">
                First page
              </Link>
            ) : null}
            {nextCursor ? (
              <Link
                href={registerHref(filters, nextCursor)}
                className="text-primary underline"
              >
                Next page
              </Link>
            ) : null}
          </nav>
        ) : null}
      </section>

      {canExport ? (
        <section
          aria-labelledby="application-export-heading"
          className="flex flex-col gap-4"
        >
          <div>
            <h2 id="application-export-heading" className="text-lg font-semibold">
              Export applications
            </h2>
            <p className="text-muted-foreground text-sm">
              Download a CSV of applications in a date range and status. Empty dates
              include every day. The file lists records your organisation holds.
            </p>
          </div>
          {exportError ? (
            <Alert tone="destructive" title="We couldn’t start the export">
              {exportError}
            </Alert>
          ) : null}
          {exportMessage ? <Alert title="Export requested">{exportMessage}</Alert> : null}
          <form
            className="flex flex-col gap-4 sm:flex-row sm:items-end"
            onSubmit={requestExport}
          >
            <div className="grid gap-1">
              <Label htmlFor="export-from">From</Label>
              <Input id="export-from" name="from" type="date" />
            </div>
            <div className="grid gap-1">
              <Label htmlFor="export-to">To</Label>
              <Input id="export-to" name="to" type="date" />
            </div>
            <div className="grid gap-1">
              <Label htmlFor="export-status">Status</Label>
              <select
                id="export-status"
                name="status"
                defaultValue={filters.status}
                className="border-input bg-surface h-10 rounded-md border px-3 text-sm"
              >
                <option value="">Any status</option>
                {statuses.map((status) => (
                  <option key={status} value={status}>
                    {label(status)}
                  </option>
                ))}
              </select>
            </div>
            <Button type="submit" variant="secondary" disabled={!hydrated || exportBusy}>
              {exportBusy ? 'Requesting…' : 'Export CSV'}
            </Button>
          </form>
          {exports.length > 0 ? (
            <ul className="text-muted-foreground flex flex-col gap-2 text-sm">
              {exports.map((request) => (
                <li key={request.id} className="flex flex-wrap items-baseline gap-x-3">
                  <span className="text-foreground font-medium">
                    {label(request.status)}
                  </span>
                  <span>
                    {request.applicationStatus
                      ? label(request.applicationStatus)
                      : 'Any status'}
                    {request.from || request.to
                      ? `, ${request.from ?? '…'} to ${request.to ?? '…'}`
                      : ''}
                  </span>
                  {request.rowCount !== null ? (
                    <span>{request.rowCount} rows</span>
                  ) : null}
                  {request.status === 'ready' ? (
                    <button
                      type="button"
                      className="text-primary underline disabled:opacity-60"
                      disabled={!hydrated || exportBusy}
                      onClick={() => void download(request.id)}
                    >
                      Download
                    </button>
                  ) : null}
                </li>
              ))}
            </ul>
          ) : null}
        </section>
      ) : null}
    </div>
  );
}
