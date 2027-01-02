import * as Dialog from '@radix-ui/react-dialog';
import {
  AlertTriangle,
  BookOpen,
  Calendar,
  CalendarPlus,
  CheckCircle2,
  Clock3,
  ExternalLink,
  RefreshCw,
  ShieldCheck,
  Unlink,
  X,
  XCircle,
} from 'lucide-react';
import { useCallback, useEffect, useId, useMemo, useRef, useState } from 'react';

import { OutlookSyncWalkthrough } from '@/components/calendar/outlook-sync-walkthrough';
import { Alert } from '@/components/ui/alert';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { cn } from '@/lib/utils';

export type OutlookSyncDirection =
  'two_way' | 'blakpath_to_outlook' | 'outlook_to_blakpath';

export type OutlookConnectionStatus =
  'active' | 'reauth_required' | 'error' | 'disconnected';

export interface OutlookConnectionSummary {
  id: string;
  microsoftEmail: string;
  microsoftDisplayName?: string | null;
  outlookCalendarId: string;
  outlookCalendarName: string;
  syncDirection: OutlookSyncDirection;
  syncEvents: boolean;
  syncMeetings: boolean;
  includeOrgWideEvents: boolean;
  importPrivateAsBusy: boolean;
  status: OutlookConnectionStatus;
  webhookActive: boolean;
  subscriptionExpiresAt?: string | null;
  lastSyncedAt?: string | null;
  lastInboundAt?: string | null;
  lastOutboundAt?: string | null;
  lastError?: string | null;
  lastErrorAt?: string | null;
  syncedEventCount: number;
  syncedMeetingCount: number;
}

export interface OutlookCalendarOption {
  id: string;
  name: string;
  isDefaultCalendar?: boolean;
  canEdit?: boolean;
}

export interface OutlookSyncRunSummary {
  id: string;
  trigger: string;
  status: string;
  pushedCreated: number;
  pushedUpdated: number;
  pushedDeleted: number;
  pulledCreated: number;
  pulledUpdated: number;
  pulledDeleted: number;
  skippedCount: number;
  conflictCount: number;
  errorMessage?: string | null;
  startedAt: string;
  completedAt?: string | null;
}

export interface OutlookSyncStatusResponse {
  configured: boolean;
  disabledReason?: string;
  canConnect: boolean;
  connection: OutlookConnectionSummary | null;
  calendars?: OutlookCalendarOption[];
  calendarsError?: string;
  recentRuns: OutlookSyncRunSummary[];
}

export interface OutlookSyncDialogProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  /** Notifies the parent toolbar when connection status changes. */
  onStatusChange?: (status: OutlookConnectionStatus | null) => void;
  /** Notifies the parent calendar to refresh events after a sync completes. */
  onSynced?: () => void;
  /** Optional navigation handler for OAuth redirects (defaults to window.location.assign). */
  onRedirect?: (url: string) => void;
}

interface FeedbackMessage {
  tone: 'success' | 'destructive' | 'info' | 'warning';
  title?: string;
  text: string;
}

function isSafeRedirectUrl(url: unknown): url is string {
  return (
    typeof url === 'string' &&
    (url.startsWith('https://') || url.startsWith('http://') || url.startsWith('/'))
  );
}

async function readApiError(response: Response, fallback: string): Promise<string> {
  try {
    const body = (await response.json()) as { error?: unknown; message?: unknown };
    if (typeof body.error === 'string' && body.error.trim().length > 0) {
      return body.error;
    }
    if (typeof body.message === 'string' && body.message.trim().length > 0) {
      return body.message;
    }
  } catch {
    // Non-JSON error body; fall through to fallback message.
  }
  return fallback;
}

function formatAuTimestamp(iso: string | null | undefined): string {
  if (!iso) return 'Not synced yet';
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return 'Not synced yet';
  return date.toLocaleString('en-AU', {
    day: 'numeric',
    month: 'short',
    year: 'numeric',
    hour: 'numeric',
    minute: '2-digit',
  });
}

function connectionStatusBadge(status: OutlookConnectionStatus): {
  tone: 'success' | 'warning' | 'destructive' | 'neutral';
  icon: typeof CheckCircle2;
  label: string;
} {
  switch (status) {
    case 'active':
      return { tone: 'success', icon: CheckCircle2, label: 'Connected' };
    case 'reauth_required':
      return { tone: 'warning', icon: AlertTriangle, label: 'Reconnect required' };
    case 'error':
      return { tone: 'destructive', icon: XCircle, label: 'Sync error' };
    default:
      return { tone: 'neutral', icon: Unlink, label: 'Disconnected' };
  }
}

function runStatusBadge(status: string): {
  tone: 'success' | 'warning' | 'destructive' | 'info' | 'neutral';
  icon: typeof CheckCircle2;
  label: string;
} {
  switch (status) {
    case 'completed':
    case 'succeeded':
    case 'success':
      return { tone: 'success', icon: CheckCircle2, label: 'Completed' };
    case 'partial':
    case 'completed_with_warnings':
      return { tone: 'warning', icon: AlertTriangle, label: 'Partial' };
    case 'failed':
    case 'error':
      return { tone: 'destructive', icon: XCircle, label: 'Failed' };
    case 'running':
      return { tone: 'info', icon: RefreshCw, label: 'Running' };
    default:
      return { tone: 'neutral', icon: Clock3, label: status };
  }
}

function formatTrigger(trigger: string): string {
  switch (trigger) {
    case 'manual':
      return 'Manual sync';
    case 'full_resync':
      return 'Full resync';
    case 'webhook':
      return 'Live webhook';
    case 'poll':
    case 'scheduled':
      return 'Scheduled check';
    case 'initial':
      return 'Initial sync';
    default:
      return trigger.replace(/_/g, ' ');
  }
}

function summariseRun(run: OutlookSyncRunSummary): string {
  const pushedTotal = run.pushedCreated + run.pushedUpdated + run.pushedDeleted;
  const pulledTotal = run.pulledCreated + run.pulledUpdated + run.pulledDeleted;
  const parts: string[] = [];

  if (pushedTotal > 0) {
    parts.push(
      `To Outlook: ${run.pushedCreated} added, ${run.pushedUpdated} updated, ${run.pushedDeleted} removed`,
    );
  }
  if (pulledTotal > 0) {
    parts.push(
      `From Outlook: ${run.pulledCreated} added, ${run.pulledUpdated} updated, ${run.pulledDeleted} removed`,
    );
  }
  if (parts.length === 0) {
    parts.push('Everything already up to date');
  }
  if (run.skippedCount > 0) {
    parts.push(`${run.skippedCount} skipped`);
  }
  if (run.conflictCount > 0) {
    parts.push(
      `${run.conflictCount} ${run.conflictCount === 1 ? 'conflict' : 'conflicts'}`,
    );
  }
  return `${parts.join(' · ')}.`;
}

/**
 * Accessible Radix Dialog for managing bilateral 2-way Microsoft Outlook
 * Calendar sync from the BlakPath meetings calendar.
 */
export function OutlookSyncDialog({
  open,
  onOpenChange,
  onStatusChange,
  onSynced,
  onRedirect,
}: OutlookSyncDialogProps) {
  const calendarSelectId = useId();
  const newCalendarInputId = useId();
  const directionSelectId = useId();

  const [data, setData] = useState<OutlookSyncStatusResponse | null>(null);
  const [loading, setLoading] = useState(false);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [feedback, setFeedback] = useState<FeedbackMessage | null>(null);
  const [showWalkthrough, setShowWalkthrough] = useState(false);

  // Settings form state mirroring the active connection.
  const [selectedCalendarId, setSelectedCalendarId] = useState('');
  const [syncDirection, setSyncDirection] = useState<OutlookSyncDirection>('two_way');
  const [syncEvents, setSyncEvents] = useState(true);
  const [syncMeetings, setSyncMeetings] = useState(true);
  const [includeOrgWideEvents, setIncludeOrgWideEvents] = useState(false);
  const [importPrivateAsBusy, setImportPrivateAsBusy] = useState(true);

  // Inline "Create dedicated BlakPath calendar" form state.
  const [showCreateCalendar, setShowCreateCalendar] = useState(false);
  const [newCalendarName, setNewCalendarName] = useState('BlakPath');
  const [creatingCalendar, setCreatingCalendar] = useState(false);

  // Action busy flags.
  const [connecting, setConnecting] = useState(false);
  const [syncingMode, setSyncingMode] = useState<'none' | 'incremental' | 'full'>('none');
  const [savingSettings, setSavingSettings] = useState(false);
  const [confirmingDisconnect, setConfirmingDisconnect] = useState(false);
  const [disconnecting, setDisconnecting] = useState(false);

  const requestSeqRef = useRef(0);
  const onStatusChangeRef = useRef(onStatusChange);
  onStatusChangeRef.current = onStatusChange;

  const hydrateFormFromConnection = useCallback(
    (connection: OutlookConnectionSummary | null) => {
      if (!connection) return;
      setSelectedCalendarId(connection.outlookCalendarId);
      setSyncDirection(connection.syncDirection);
      setSyncEvents(connection.syncEvents);
      setSyncMeetings(connection.syncMeetings);
      setIncludeOrgWideEvents(connection.includeOrgWideEvents);
      setImportPrivateAsBusy(connection.importPrivateAsBusy);
    },
    [],
  );

  const loadStatus = useCallback(
    async (options?: { preserveFeedback?: boolean }) => {
      const seq = ++requestSeqRef.current;
      setLoading(true);
      setLoadError(null);
      if (!options?.preserveFeedback) {
        setFeedback(null);
      }

      try {
        const res = await fetch('/api/calendar/outlook?includeCalendars=true', {
          method: 'GET',
          credentials: 'same-origin',
          headers: { Accept: 'application/json' },
        });
        if (seq !== requestSeqRef.current) return;

        if (!res.ok) {
          const message = await readApiError(
            res,
            'We could not load your Microsoft Outlook sync status.',
          );
          setLoadError(message);
          setLoading(false);
          return;
        }

        const payload = (await res.json()) as OutlookSyncStatusResponse;
        if (seq !== requestSeqRef.current) return;

        setData(payload);
        hydrateFormFromConnection(payload.connection);
        onStatusChangeRef.current?.(
          payload.connection ? payload.connection.status : null,
        );
        setLoading(false);
      } catch {
        if (seq !== requestSeqRef.current) return;
        setLoadError(
          'We could not reach the service to check Microsoft Outlook sync. Check your connection and try again.',
        );
        setLoading(false);
      }
    },
    [hydrateFormFromConnection],
  );

  useEffect(() => {
    if (!open) {
      setConfirmingDisconnect(false);
      setShowCreateCalendar(false);
      return;
    }
    void loadStatus();
  }, [open, loadStatus]);

  // Lock page scrolling with a Tailwind utility class instead of Radix's
  // default modal RemoveScroll, which injects a nonceless <style> element and
  // trips BlakPath's strict style-src-elem CSP.
  useEffect(() => {
    if (!open) return;
    document.body.classList.add('overflow-hidden');
    return () => {
      document.body.classList.remove('overflow-hidden');
    };
  }, [open]);

  const calendarOptions = useMemo(() => {
    const list = [...(data?.calendars ?? [])];
    const conn = data?.connection;
    if (
      conn &&
      conn.outlookCalendarId &&
      !list.some((cal) => cal.id === conn.outlookCalendarId)
    ) {
      list.unshift({
        id: conn.outlookCalendarId,
        name: conn.outlookCalendarName || 'Selected Outlook calendar',
        canEdit: true,
      });
    }
    return list;
  }, [data?.calendars, data?.connection]);

  async function handleConnect() {
    setConnecting(true);
    setFeedback(null);
    try {
      const res = await fetch('/api/calendar/outlook/connect', {
        method: 'POST',
        credentials: 'same-origin',
        headers: {
          'Content-Type': 'application/json',
          Accept: 'application/json',
        },
        body: JSON.stringify({}),
      });
      if (!res.ok) {
        const message = await readApiError(
          res,
          'Could not start Microsoft sign-in. Please try again.',
        );
        setFeedback({ tone: 'destructive', title: 'Could not connect', text: message });
        setConnecting(false);
        return;
      }

      const payload = (await res.json()) as { authorizeUrl?: unknown };
      if (!isSafeRedirectUrl(payload.authorizeUrl)) {
        setFeedback({
          tone: 'destructive',
          title: 'Could not connect',
          text: 'The server returned an invalid Microsoft sign-in address.',
        });
        setConnecting(false);
        return;
      }

      if (onRedirect) {
        onRedirect(payload.authorizeUrl);
        setConnecting(false);
      } else {
        window.location.assign(payload.authorizeUrl);
      }
    } catch {
      setFeedback({
        tone: 'destructive',
        title: 'Could not connect',
        text: 'We could not reach the service to start Microsoft sign-in.',
      });
      setConnecting(false);
    }
  }

  async function handleSync(fullResync: boolean) {
    setSyncingMode(fullResync ? 'full' : 'incremental');
    setFeedback(null);
    try {
      const res = await fetch('/api/calendar/outlook/sync', {
        method: 'POST',
        credentials: 'same-origin',
        headers: {
          'Content-Type': 'application/json',
          Accept: 'application/json',
        },
        body: JSON.stringify({ fullResync }),
      });

      if (!res.ok) {
        const message = await readApiError(
          res,
          fullResync
            ? 'Full resync did not complete. Please try again.'
            : 'Sync did not complete. Please try again.',
        );
        setFeedback({ tone: 'destructive', title: 'Sync failed', text: message });
        setSyncingMode('none');
        return;
      }

      const payload = (await res.json()) as {
        run?: OutlookSyncRunSummary;
        connection?: OutlookConnectionSummary;
      };

      setData((prev) => {
        if (!prev) return prev;
        const nextConnection = payload.connection ?? prev.connection;
        const nextRuns = payload.run
          ? [payload.run, ...prev.recentRuns.filter((r) => r.id !== payload.run?.id)]
          : prev.recentRuns;
        return {
          ...prev,
          connection: nextConnection,
          recentRuns: nextRuns,
        };
      });

      if (payload.connection) {
        hydrateFormFromConnection(payload.connection);
        onStatusChangeRef.current?.(payload.connection.status);
      }

      setFeedback({
        tone: 'success',
        title: fullResync ? 'Full resync complete' : 'Sync complete',
        text: payload.run
          ? summariseRun(payload.run)
          : 'Your Outlook calendar is up to date.',
      });
      onSynced?.();
    } catch {
      setFeedback({
        tone: 'destructive',
        title: 'Sync failed',
        text: 'We could not reach the service while syncing with Outlook.',
      });
    } finally {
      setSyncingMode('none');
    }
  }

  async function handleSaveSettings(event: React.FormEvent) {
    event.preventDefault();
    if (!data?.connection) return;

    setSavingSettings(true);
    setFeedback(null);

    const chosenCalendar = calendarOptions.find((cal) => cal.id === selectedCalendarId);
    const outlookCalendarName =
      chosenCalendar?.name ?? data.connection.outlookCalendarName;

    try {
      const res = await fetch('/api/calendar/outlook', {
        method: 'PATCH',
        credentials: 'same-origin',
        headers: {
          'Content-Type': 'application/json',
          Accept: 'application/json',
        },
        body: JSON.stringify({
          outlookCalendarId: selectedCalendarId || data.connection.outlookCalendarId,
          outlookCalendarName,
          syncDirection,
          syncEvents,
          syncMeetings,
          includeOrgWideEvents,
          importPrivateAsBusy,
        }),
      });

      if (!res.ok) {
        const message = await readApiError(
          res,
          'Could not save your Outlook sync settings.',
        );
        setFeedback({ tone: 'destructive', title: 'Could not save', text: message });
        setSavingSettings(false);
        return;
      }

      const payload = (await res.json()) as { connection?: OutlookConnectionSummary };
      if (payload.connection) {
        setData((prev) =>
          prev ? { ...prev, connection: payload.connection ?? null } : prev,
        );
        hydrateFormFromConnection(payload.connection);
        onStatusChangeRef.current?.(payload.connection.status);
      }

      setFeedback({
        tone: 'success',
        title: 'Settings saved',
        text: 'Your Microsoft Outlook sync preferences have been updated.',
      });
    } catch {
      setFeedback({
        tone: 'destructive',
        title: 'Could not save',
        text: 'We could not reach the service to save your settings.',
      });
    } finally {
      setSavingSettings(false);
    }
  }

  async function handleCreateCalendar(event: React.FormEvent) {
    event.preventDefault();
    const trimmed = newCalendarName.trim();
    if (!trimmed) {
      setFeedback({
        tone: 'warning',
        title: 'Calendar name required',
        text: 'Enter a name for the new Outlook calendar.',
      });
      return;
    }

    setCreatingCalendar(true);
    setFeedback(null);
    try {
      const res = await fetch('/api/calendar/outlook/calendars', {
        method: 'POST',
        credentials: 'same-origin',
        headers: {
          'Content-Type': 'application/json',
          Accept: 'application/json',
        },
        body: JSON.stringify({ name: trimmed }),
      });

      if (!res.ok) {
        const message = await readApiError(
          res,
          'Could not create a dedicated Outlook calendar.',
        );
        setFeedback({
          tone: 'destructive',
          title: 'Could not create calendar',
          text: message,
        });
        setCreatingCalendar(false);
        return;
      }

      const payload = (await res.json()) as {
        calendar?: OutlookCalendarOption;
        connection?: OutlookConnectionSummary;
      };

      setData((prev) => {
        if (!prev) return prev;
        const existing = prev.calendars ?? [];
        const nextCalendars =
          payload.calendar && !existing.some((c) => c.id === payload.calendar?.id)
            ? [...existing, payload.calendar]
            : existing;
        return {
          ...prev,
          calendars: nextCalendars,
          calendarsError: undefined,
          connection: payload.connection ?? prev.connection,
        };
      });

      if (payload.connection) {
        hydrateFormFromConnection(payload.connection);
        onStatusChangeRef.current?.(payload.connection.status);
      } else if (payload.calendar) {
        setSelectedCalendarId(payload.calendar.id);
      }

      setShowCreateCalendar(false);
      setNewCalendarName('BlakPath');
      setFeedback({
        tone: 'success',
        title: 'Dedicated calendar created',
        text: `Created "${payload.calendar?.name ?? trimmed}" in Outlook and selected it for syncing.`,
      });
    } catch {
      setFeedback({
        tone: 'destructive',
        title: 'Could not create calendar',
        text: 'We could not reach the service to create the Outlook calendar.',
      });
    } finally {
      setCreatingCalendar(false);
    }
  }

  async function handleDisconnect() {
    setDisconnecting(true);
    setFeedback(null);
    try {
      const res = await fetch('/api/calendar/outlook', {
        method: 'DELETE',
        credentials: 'same-origin',
        headers: {
          'Content-Type': 'application/json',
          Accept: 'application/json',
        },
        body: JSON.stringify({}),
      });

      if (!res.ok) {
        const message = await readApiError(
          res,
          'Could not disconnect Microsoft Outlook.',
        );
        setFeedback({
          tone: 'destructive',
          title: 'Could not disconnect',
          text: message,
        });
        setDisconnecting(false);
        return;
      }

      setData((prev) =>
        prev
          ? {
              ...prev,
              connection: null,
              calendars: undefined,
              calendarsError: undefined,
              recentRuns: [],
            }
          : prev,
      );
      setConfirmingDisconnect(false);
      onStatusChangeRef.current?.(null);
      setFeedback({
        tone: 'info',
        title: 'Outlook disconnected',
        text: 'Syncing with Microsoft Outlook has been stopped. Existing BlakPath meetings and events were not deleted.',
      });
    } catch {
      setFeedback({
        tone: 'destructive',
        title: 'Could not disconnect',
        text: 'We could not reach the service to disconnect Microsoft Outlook.',
      });
    } finally {
      setDisconnecting(false);
    }
  }

  const connection = data?.connection ?? null;
  const isBusy =
    connecting ||
    syncingMode !== 'none' ||
    savingSettings ||
    creatingCalendar ||
    disconnecting;

  return (
    <Dialog.Root open={open} onOpenChange={onOpenChange} modal={false}>
      <Dialog.Portal>
        <div
          aria-hidden="true"
          className="bg-charcoal/50 fixed inset-0 z-50"
          onClick={() => onOpenChange(false)}
        />
        <Dialog.Content
          aria-modal="true"
          className="border-border bg-surface fixed top-1/2 left-1/2 z-50 flex max-h-[90vh] w-[calc(100%-2rem)] max-w-2xl -translate-x-1/2 -translate-y-1/2 flex-col overflow-hidden rounded-xl border shadow-lg focus:outline-none"
        >
          <div className="border-border flex items-start justify-between gap-4 border-b px-6 py-4">
            <div className="min-w-0">
              <Dialog.Title className="text-foreground flex items-center gap-2 text-lg font-semibold tracking-tight">
                <Calendar className="text-primary size-5 shrink-0" aria-hidden="true" />
                <span>Microsoft Outlook Calendar sync</span>
              </Dialog.Title>
              <Dialog.Description className="text-muted-foreground mt-1 text-sm">
                Keep your BlakPath calendar and Microsoft Outlook in step while keeping
                committee records confidential.
              </Dialog.Description>
            </div>

            <div className="flex shrink-0 items-center gap-1.5">
              <Button
                type="button"
                variant="outline"
                size="sm"
                aria-expanded={showWalkthrough}
                aria-controls="outlook-sync-walkthrough"
                onClick={() => setShowWalkthrough((prev) => !prev)}
              >
                <BookOpen className="size-4" aria-hidden="true" />
                <span>How it works</span>
              </Button>
              <Dialog.Close asChild>
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  aria-label="Close Outlook sync dialog"
                  className="h-9 w-9 p-0"
                >
                  <X className="size-4" aria-hidden="true" />
                </Button>
              </Dialog.Close>
            </div>
          </div>

          <div className="flex-1 space-y-5 overflow-y-auto px-6 py-5">
            {showWalkthrough ? (
              <OutlookSyncWalkthrough onClose={() => setShowWalkthrough(false)} />
            ) : null}

            {feedback ? (
              <Alert
                tone={feedback.tone}
                role={feedback.tone === 'destructive' ? 'alert' : 'status'}
                title={feedback.title}
              >
                <p>{feedback.text}</p>
              </Alert>
            ) : null}

            {loading && !data ? (
              <div
                role="status"
                className="text-muted-foreground flex items-center gap-2 py-8 text-sm"
              >
                <RefreshCw className="size-4 animate-spin" aria-hidden="true" />
                <span>Loading Outlook sync status…</span>
              </div>
            ) : loadError && !data ? (
              <Alert
                tone="destructive"
                role="alert"
                title="Could not load Outlook sync status"
              >
                <p>{loadError}</p>
                <div className="mt-3">
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    onClick={() => void loadStatus()}
                  >
                    Try again
                  </Button>
                </div>
              </Alert>
            ) : data && !data.configured ? (
              <div className="space-y-4">
                <Alert
                  tone="info"
                  role="status"
                  title="Microsoft Outlook sync is not configured yet"
                >
                  <p>
                    {data.disabledReason ||
                      'An organisation administrator needs to configure Microsoft Entra ID credentials for Outlook calendar sync before staff can connect.'}
                  </p>
                  <p className="mt-2">
                    In the meantime, you can continue using{' '}
                    <strong>Download calendar file</strong> (.ics) and{' '}
                    <strong>Add calendar file</strong> in the calendar toolbar.
                  </p>
                </Alert>
              </div>
            ) : data && !connection ? (
              <div className="space-y-4">
                <div className="border-border bg-surface-muted/40 space-y-3 rounded-lg border p-4">
                  <h3 className="text-foreground text-sm font-semibold">
                    Two-way sync with your Microsoft 365 calendar
                  </h3>
                  <p className="text-muted-foreground text-sm leading-relaxed">
                    Connect your Microsoft Outlook work account to automatically share
                    upcoming committee sittings and general calendar events between
                    BlakPath and Outlook. After connecting, you can choose an existing
                    calendar or create a dedicated <strong>BlakPath</strong> calendar in
                    Outlook.
                  </p>
                </div>

                <Alert tone="info" role="status" title="Confidentiality guarantee">
                  <p>
                    Committee minutes, confidential meeting notes, committee packs, and
                    applicant details <strong>never leave BlakPath</strong>. Only basic
                    scheduling details (title, date and time, location, and general event
                    notes) are synced to Outlook.
                  </p>
                </Alert>

                {!data.canConnect ? (
                  <Alert tone="warning" role="status" title="Permission required">
                    <p>
                      Your account does not currently have permission to connect Microsoft
                      Outlook calendar sync.
                    </p>
                  </Alert>
                ) : null}

                <div className="flex flex-wrap items-center justify-between gap-3 pt-1">
                  <Button
                    type="button"
                    disabled={connecting || !data.canConnect}
                    onClick={() => void handleConnect()}
                  >
                    <ExternalLink className="size-4" aria-hidden="true" />
                    <span>
                      {connecting
                        ? 'Redirecting to Microsoft…'
                        : 'Connect Microsoft Outlook'}
                    </span>
                  </Button>
                  <p className="text-muted-foreground text-xs">
                    Uses Microsoft sign-in. BlakPath never stores your password.
                  </p>
                </div>
              </div>
            ) : connection ? (
              <div className="space-y-5">
                {/* Account status header */}
                {(() => {
                  const statusInfo = connectionStatusBadge(connection.status);
                  return (
                    <div className="border-border bg-surface-muted/40 rounded-lg border p-4">
                      <div className="flex flex-wrap items-start justify-between gap-3">
                        <div className="min-w-0">
                          <p className="text-foreground truncate text-sm font-semibold">
                            {connection.microsoftDisplayName || connection.microsoftEmail}
                          </p>
                          {connection.microsoftDisplayName ? (
                            <p className="text-muted-foreground truncate text-xs">
                              {connection.microsoftEmail}
                            </p>
                          ) : null}
                          <p className="text-muted-foreground mt-1.5 text-xs">
                            Calendar:{' '}
                            <span className="text-foreground font-medium">
                              {connection.outlookCalendarName}
                            </span>
                          </p>
                        </div>

                        <div className="flex flex-col items-end gap-1.5">
                          <Badge tone={statusInfo.tone} icon={statusInfo.icon}>
                            {statusInfo.label}
                          </Badge>
                          <span className="text-muted-foreground text-xs">
                            {connection.webhookActive
                              ? 'Live updates active (webhook)'
                              : 'Automatic sync every 10 minutes'}
                          </span>
                        </div>
                      </div>

                      <div className="border-border/70 text-muted-foreground mt-3 flex flex-wrap items-center gap-x-4 gap-y-1 border-t pt-3 text-xs">
                        <span>
                          Last synced:{' '}
                          <strong className="text-foreground font-medium">
                            {formatAuTimestamp(connection.lastSyncedAt)}
                          </strong>
                        </span>
                        <span>
                          {connection.syncedEventCount}{' '}
                          {connection.syncedEventCount === 1
                            ? 'calendar event'
                            : 'calendar events'}
                        </span>
                        <span>
                          {connection.syncedMeetingCount}{' '}
                          {connection.syncedMeetingCount === 1
                            ? 'committee meeting'
                            : 'committee meetings'}
                        </span>
                      </div>
                    </div>
                  );
                })()}

                {/* Reauth CTA */}
                {connection.status === 'reauth_required' ? (
                  <Alert
                    tone="warning"
                    role="alert"
                    title="Microsoft sign-in needs to be refreshed"
                  >
                    <p>
                      {connection.lastError ||
                        'Your Microsoft session expired or access was revoked. Reconnect to resume syncing without losing your settings.'}
                    </p>
                    <div className="mt-3">
                      <Button
                        type="button"
                        size="sm"
                        disabled={connecting}
                        onClick={() => void handleConnect()}
                      >
                        <ExternalLink className="size-4" aria-hidden="true" />
                        <span>
                          {connecting ? 'Redirecting to Microsoft…' : 'Reconnect Outlook'}
                        </span>
                      </Button>
                    </div>
                  </Alert>
                ) : null}

                {/* Error details when status === 'error' */}
                {connection.status === 'error' && connection.lastError ? (
                  <Alert
                    tone="destructive"
                    role="alert"
                    title="Last sync encountered an error"
                  >
                    <p>{connection.lastError}</p>
                    {connection.lastErrorAt ? (
                      <p className="text-muted-foreground mt-1 text-xs">
                        Recorded {formatAuTimestamp(connection.lastErrorAt)}
                      </p>
                    ) : null}
                  </Alert>
                ) : null}

                {/* Immediate sync triggers */}
                <div className="flex flex-wrap items-center gap-2">
                  <Button
                    type="button"
                    size="sm"
                    disabled={isBusy || connection.status === 'reauth_required'}
                    onClick={() => void handleSync(false)}
                  >
                    <RefreshCw
                      className={cn(
                        'size-4',
                        syncingMode === 'incremental' && 'animate-spin',
                      )}
                      aria-hidden="true"
                    />
                    <span>{syncingMode === 'incremental' ? 'Syncing…' : 'Sync now'}</span>
                  </Button>

                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    disabled={isBusy || connection.status === 'reauth_required'}
                    onClick={() => void handleSync(true)}
                  >
                    <RefreshCw
                      className={cn('size-4', syncingMode === 'full' && 'animate-spin')}
                      aria-hidden="true"
                    />
                    <span>
                      {syncingMode === 'full' ? 'Running full resync…' : 'Full resync'}
                    </span>
                  </Button>
                </div>

                {/* Calendar picker + inline dedicated calendar creation */}
                <div className="border-border space-y-3 rounded-lg border p-4">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <Label htmlFor={calendarSelectId}>Outlook calendar</Label>
                    <Button
                      type="button"
                      variant="ghost"
                      size="sm"
                      disabled={isBusy || connection.status === 'reauth_required'}
                      onClick={() => setShowCreateCalendar((prev) => !prev)}
                      className="h-8 px-2 text-xs"
                    >
                      <CalendarPlus className="size-3.5" aria-hidden="true" />
                      <span>Create dedicated BlakPath calendar</span>
                    </Button>
                  </div>

                  <select
                    id={calendarSelectId}
                    value={selectedCalendarId}
                    disabled={isBusy}
                    onChange={(e) => setSelectedCalendarId(e.target.value)}
                    className="border-input bg-surface text-foreground focus-visible:ring-ring flex h-11 w-full rounded-md border px-3 py-2 text-sm focus-visible:ring-2 focus-visible:outline-none disabled:cursor-not-allowed disabled:opacity-60"
                  >
                    {calendarOptions.map((cal) => {
                      const suffix = [
                        cal.isDefaultCalendar ? 'Default' : null,
                        cal.canEdit === false ? 'Read-only' : null,
                      ]
                        .filter(Boolean)
                        .join(', ');
                      return (
                        <option
                          key={cal.id}
                          value={cal.id}
                          disabled={
                            cal.canEdit === false && cal.id !== selectedCalendarId
                          }
                        >
                          {suffix ? `${cal.name} (${suffix})` : cal.name}
                        </option>
                      );
                    })}
                  </select>

                  {data?.calendarsError ? (
                    <p className="text-status-warning text-xs">
                      Could not refresh your full Outlook calendar list:{' '}
                      {data.calendarsError}
                    </p>
                  ) : null}

                  {showCreateCalendar ? (
                    <form
                      onSubmit={(e) => void handleCreateCalendar(e)}
                      className="border-border bg-surface-muted/50 mt-2 space-y-3 rounded-md border p-3"
                    >
                      <div className="space-y-1">
                        <Label htmlFor={newCalendarInputId}>New calendar name</Label>
                        <Input
                          id={newCalendarInputId}
                          value={newCalendarName}
                          onChange={(e) => setNewCalendarName(e.target.value)}
                          placeholder="BlakPath"
                          maxLength={100}
                          disabled={creatingCalendar}
                        />
                      </div>
                      <div className="flex flex-wrap items-center gap-2">
                        <Button
                          type="submit"
                          size="sm"
                          disabled={creatingCalendar || !newCalendarName.trim()}
                        >
                          {creatingCalendar ? 'Creating…' : 'Create calendar'}
                        </Button>
                        <Button
                          type="button"
                          variant="outline"
                          size="sm"
                          disabled={creatingCalendar}
                          onClick={() => {
                            setShowCreateCalendar(false);
                            setNewCalendarName('BlakPath');
                          }}
                        >
                          Cancel
                        </Button>
                      </div>
                    </form>
                  ) : null}
                </div>

                {/* Sync direction and scope settings */}
                <form
                  onSubmit={(e) => void handleSaveSettings(e)}
                  className="border-border space-y-4 rounded-lg border p-4"
                >
                  <div className="space-y-1.5">
                    <Label htmlFor={directionSelectId}>Sync direction</Label>
                    <select
                      id={directionSelectId}
                      value={syncDirection}
                      disabled={isBusy}
                      onChange={(e) =>
                        setSyncDirection(e.target.value as OutlookSyncDirection)
                      }
                      className="border-input bg-surface text-foreground focus-visible:ring-ring flex h-11 w-full rounded-md border px-3 py-2 text-sm focus-visible:ring-2 focus-visible:outline-none disabled:cursor-not-allowed disabled:opacity-60"
                    >
                      <option value="two_way">Two-way sync (BlakPath ↔ Outlook)</option>
                      <option value="blakpath_to_outlook">
                        BlakPath to Outlook only
                      </option>
                      <option value="outlook_to_blakpath">
                        Outlook to BlakPath only
                      </option>
                    </select>
                  </div>

                  <fieldset className="space-y-2.5">
                    <legend className="text-foreground text-sm font-medium">
                      What to sync
                    </legend>

                    <label className="flex items-start gap-2.5 text-sm">
                      <input
                        type="checkbox"
                        className="mt-1 size-4 shrink-0"
                        checked={syncEvents}
                        disabled={isBusy}
                        onChange={(e) => setSyncEvents(e.target.checked)}
                      />
                      <span>
                        <span className="text-foreground block font-medium">
                          Sync calendar events
                        </span>
                        <span className="text-muted-foreground block text-xs">
                          Include general calendar events such as workshops, site visits,
                          and intake clinics.
                        </span>
                      </span>
                    </label>

                    <label className="flex items-start gap-2.5 text-sm">
                      <input
                        type="checkbox"
                        className="mt-1 size-4 shrink-0"
                        checked={syncMeetings}
                        disabled={isBusy}
                        onChange={(e) => setSyncMeetings(e.target.checked)}
                      />
                      <span>
                        <span className="text-foreground block font-medium">
                          Sync committee meetings
                        </span>
                        <span className="text-muted-foreground block text-xs">
                          Shares title, time, and location only. Committee minutes, notes,
                          and packs stay strictly inside BlakPath.
                        </span>
                      </span>
                    </label>

                    <label className="flex items-start gap-2.5 text-sm">
                      <input
                        type="checkbox"
                        className="mt-1 size-4 shrink-0"
                        checked={includeOrgWideEvents}
                        disabled={isBusy}
                        onChange={(e) => setIncludeOrgWideEvents(e.target.checked)}
                      />
                      <span>
                        <span className="text-foreground block font-medium">
                          Include organisation-wide events
                        </span>
                        <span className="text-muted-foreground block text-xs">
                          Sync all organisation calendar events, not only events you
                          created or attend.
                        </span>
                      </span>
                    </label>

                    <label className="flex items-start gap-2.5 text-sm">
                      <input
                        type="checkbox"
                        className="mt-1 size-4 shrink-0"
                        checked={importPrivateAsBusy}
                        disabled={isBusy}
                        onChange={(e) => setImportPrivateAsBusy(e.target.checked)}
                      />
                      <span>
                        <span className="text-foreground block font-medium">
                          Import private Outlook items as &ldquo;Busy (Outlook)&rdquo;
                        </span>
                        <span className="text-muted-foreground block text-xs">
                          Keeps the title, location, and body of appointments marked
                          Private in Outlook hidden inside BlakPath.
                        </span>
                      </span>
                    </label>
                  </fieldset>

                  <div className="flex items-center justify-between gap-3 pt-1">
                    <Button type="submit" size="sm" disabled={isBusy}>
                      {savingSettings ? 'Saving…' : 'Save settings'}
                    </Button>
                    <span className="text-muted-foreground inline-flex items-center gap-1.5 text-xs">
                      <ShieldCheck
                        className="text-status-success size-3.5 shrink-0"
                        aria-hidden="true"
                      />
                      <span>Committee minutes &amp; packs never leave BlakPath</span>
                    </span>
                  </div>
                </form>

                {/* Recent sync runs */}
                <section aria-label="Recent sync runs" className="space-y-2">
                  <h3 className="text-foreground text-sm font-semibold">
                    Recent sync runs
                  </h3>
                  {data && data.recentRuns.length > 0 ? (
                    <ul className="border-border divide-border divide-y rounded-lg border">
                      {data.recentRuns.slice(0, 8).map((run) => {
                        const badge = runStatusBadge(run.status);
                        return (
                          <li key={run.id} className="space-y-1 p-3 text-xs">
                            <div className="flex flex-wrap items-center justify-between gap-2">
                              <span className="text-foreground font-medium">
                                {formatTrigger(run.trigger)}
                              </span>
                              <div className="flex items-center gap-2">
                                <span className="text-muted-foreground">
                                  {formatAuTimestamp(run.startedAt)}
                                </span>
                                <Badge tone={badge.tone} icon={badge.icon}>
                                  {badge.label}
                                </Badge>
                              </div>
                            </div>
                            <p className="text-muted-foreground">{summariseRun(run)}</p>
                            {run.errorMessage ? (
                              <p className="text-status-destructive">
                                {run.errorMessage}
                              </p>
                            ) : null}
                          </li>
                        );
                      })}
                    </ul>
                  ) : (
                    <p className="border-border text-muted-foreground rounded-lg border p-3 text-xs">
                      No sync runs recorded yet.
                    </p>
                  )}
                </section>

                {/* Switch account & two-step disconnect */}
                <div className="border-border space-y-3 border-t pt-4">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      disabled={isBusy}
                      onClick={() => void handleConnect()}
                    >
                      <ExternalLink className="size-4" aria-hidden="true" />
                      <span>Switch Microsoft account</span>
                    </Button>

                    {!confirmingDisconnect ? (
                      <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        disabled={isBusy}
                        onClick={() => setConfirmingDisconnect(true)}
                      >
                        <Unlink className="size-4" aria-hidden="true" />
                        <span>Disconnect Outlook</span>
                      </Button>
                    ) : null}
                  </div>

                  {confirmingDisconnect ? (
                    <Alert
                      tone="warning"
                      role="alert"
                      title="Disconnect Microsoft Outlook?"
                    >
                      <p>
                        This stops syncing between BlakPath and{' '}
                        <strong>{connection.microsoftEmail}</strong>. Existing committee
                        meetings and calendar events in BlakPath will not be deleted.
                      </p>
                      <div className="mt-3 flex flex-wrap items-center gap-2">
                        <Button
                          type="button"
                          variant="destructive"
                          size="sm"
                          disabled={disconnecting}
                          onClick={() => void handleDisconnect()}
                        >
                          {disconnecting ? 'Disconnecting…' : 'Confirm disconnect'}
                        </Button>
                        <Button
                          type="button"
                          variant="outline"
                          size="sm"
                          disabled={disconnecting}
                          onClick={() => setConfirmingDisconnect(false)}
                        >
                          Cancel
                        </Button>
                      </div>
                    </Alert>
                  ) : null}
                </div>
              </div>
            ) : null}
          </div>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  );
}
