import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { MemoryRouter, useLocation } from 'react-router-dom';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { MeetingCalendar } from '@/components/calendar/meeting-calendar';
import {
  OutlookSyncDialog,
  type OutlookConnectionSummary,
  type OutlookSyncRunSummary,
  type OutlookSyncStatusResponse,
} from '@/components/calendar/outlook-sync-dialog';

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

function makeConnection(
  overrides: Partial<OutlookConnectionSummary> = {},
): OutlookConnectionSummary {
  return {
    id: 'conn-1',
    microsoftEmail: 'maya.patel@organisation.org.au',
    microsoftDisplayName: 'Maya Patel',
    outlookCalendarId: 'cal-default',
    outlookCalendarName: 'Calendar',
    syncDirection: 'two_way',
    syncEvents: true,
    syncMeetings: true,
    includeOrgWideEvents: false,
    importPrivateAsBusy: true,
    status: 'active',
    webhookActive: true,
    subscriptionExpiresAt: '2027-01-05T10:00:00Z',
    lastSyncedAt: '2027-01-02T10:30:00Z',
    lastInboundAt: '2027-01-02T10:30:00Z',
    lastOutboundAt: '2027-01-02T10:29:00Z',
    lastError: null,
    lastErrorAt: null,
    syncedEventCount: 12,
    syncedMeetingCount: 4,
    ...overrides,
  };
}

function makeRun(overrides: Partial<OutlookSyncRunSummary> = {}): OutlookSyncRunSummary {
  return {
    id: 'run-1',
    trigger: 'manual',
    status: 'completed',
    pushedCreated: 2,
    pushedUpdated: 1,
    pushedDeleted: 0,
    pulledCreated: 1,
    pulledUpdated: 0,
    pulledDeleted: 0,
    skippedCount: 0,
    conflictCount: 0,
    errorMessage: null,
    startedAt: '2027-01-02T10:30:00Z',
    completedAt: '2027-01-02T10:30:02Z',
    ...overrides,
  };
}

function LocationSearchProbe() {
  const location = useLocation();
  return <output data-testid="location-search">{location.search}</output>;
}

describe('OutlookSyncDialog', () => {
  const originalFetch = globalThis.fetch;

  afterEach(() => {
    globalThis.fetch = originalFetch;
    vi.restoreAllMocks();
  });

  it('renders unconfigured state with Entra ID setup guidance and .ics fallback', async () => {
    const statusPayload: OutlookSyncStatusResponse = {
      configured: false,
      disabledReason: 'Microsoft Entra ID client credentials are not configured.',
      canConnect: false,
      connection: null,
      recentRuns: [],
    };
    const fetchMock = vi.fn(async () => jsonResponse(statusPayload));
    globalThis.fetch = fetchMock as typeof fetch;

    const stylesBefore = document.querySelectorAll('style').length;

    render(<OutlookSyncDialog open onOpenChange={vi.fn()} />);

    expect(
      await screen.findByText('Microsoft Outlook sync is not configured yet'),
    ).toBeInTheDocument();
    expect(
      screen.getByText('Microsoft Entra ID client credentials are not configured.'),
    ).toBeInTheDocument();
    expect(screen.getByText(/Download calendar file/i)).toBeInTheDocument();
    expect(
      screen.queryByRole('button', { name: /Connect Microsoft Outlook/i }),
    ).toBeNull();
    expect(document.querySelectorAll('style').length).toBe(stylesBefore);
  });

  it('renders load error and retries fetching status', async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(jsonResponse({ error: 'Service temporarily down' }, 503))
      .mockResolvedValueOnce(
        jsonResponse({
          configured: true,
          canConnect: true,
          connection: null,
          recentRuns: [],
        } satisfies OutlookSyncStatusResponse),
      );
    globalThis.fetch = fetchMock as typeof fetch;

    render(<OutlookSyncDialog open onOpenChange={vi.fn()} />);

    expect(
      await screen.findByText('Could not load Outlook sync status'),
    ).toBeInTheDocument();
    expect(screen.getByText('Service temporarily down')).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: 'Try again' }));

    expect(
      await screen.findByRole('button', { name: /Connect Microsoft Outlook/i }),
    ).toBeInTheDocument();
    expect(fetchMock).toHaveBeenCalledTimes(2);
  });

  it('shows confidentiality guarantee when disconnected and redirects on connect', async () => {
    const redirectSpy = vi.fn();
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.startsWith('/api/calendar/outlook?')) {
        return jsonResponse({
          configured: true,
          canConnect: true,
          connection: null,
          recentRuns: [],
        } satisfies OutlookSyncStatusResponse);
      }
      if (url === '/api/calendar/outlook/connect' && init?.method === 'POST') {
        expect(init.headers).toMatchObject({ 'Content-Type': 'application/json' });
        expect(init.body).toBe('{}');
        return jsonResponse({
          authorizeUrl:
            'https://login.microsoftonline.com/common/oauth2/v2.0/authorize?state=abc',
        });
      }
      throw new Error(`Unexpected fetch: ${url}`);
    });
    globalThis.fetch = fetchMock as typeof fetch;

    render(<OutlookSyncDialog open onOpenChange={vi.fn()} onRedirect={redirectSpy} />);

    expect(await screen.findByText('Confidentiality guarantee')).toBeInTheDocument();
    expect(
      screen.getByText(/Committee minutes, confidential meeting notes, committee packs/i),
    ).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: /Connect Microsoft Outlook/i }));

    await waitFor(() => {
      expect(redirectSpy).toHaveBeenCalledWith(
        'https://login.microsoftonline.com/common/oauth2/v2.0/authorize?state=abc',
      );
    });
  });

  it('supports connected actions: sync now, full resync, settings save, create calendar, walkthrough toggle, and two-step disconnect', async () => {
    const onSynced = vi.fn();
    const onStatusChange = vi.fn();
    const initialConnection = makeConnection();
    const statusPayload: OutlookSyncStatusResponse = {
      configured: true,
      canConnect: true,
      connection: initialConnection,
      calendars: [
        { id: 'cal-default', name: 'Calendar', isDefaultCalendar: true, canEdit: true },
        { id: 'cal-work', name: 'Committee Sittings', canEdit: true },
      ],
      recentRuns: [makeRun()],
    };

    const requests: Array<{
      url: string;
      method: string;
      body?: string;
      contentType?: string;
    }> = [];

    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const method = init?.method ?? 'GET';
      const headers = new Headers(init?.headers);
      requests.push({
        url,
        method,
        body: typeof init?.body === 'string' ? init.body : undefined,
        contentType: headers.get('Content-Type') ?? undefined,
      });

      if (url.startsWith('/api/calendar/outlook?')) {
        return jsonResponse(statusPayload);
      }

      if (url === '/api/calendar/outlook/sync' && method === 'POST') {
        const parsed = JSON.parse(String(init?.body ?? '{}')) as { fullResync: boolean };
        return jsonResponse({
          run: makeRun({
            id: parsed.fullResync ? 'run-full' : 'run-inc',
            trigger: parsed.fullResync ? 'full_resync' : 'manual',
            pushedCreated: parsed.fullResync ? 5 : 1,
            pushedUpdated: 0,
            pulledCreated: 2,
          }),
          connection: makeConnection({ syncedEventCount: 14 }),
        });
      }

      if (url === '/api/calendar/outlook/calendars' && method === 'POST') {
        const parsed = JSON.parse(String(init?.body ?? '{}')) as { name: string };
        return jsonResponse({
          calendar: { id: 'cal-blakpath', name: parsed.name, canEdit: true },
          connection: makeConnection({
            outlookCalendarId: 'cal-blakpath',
            outlookCalendarName: parsed.name,
          }),
        });
      }

      if (url === '/api/calendar/outlook' && method === 'PATCH') {
        const parsed = JSON.parse(
          String(init?.body ?? '{}'),
        ) as Partial<OutlookConnectionSummary>;
        return jsonResponse({
          connection: makeConnection(parsed),
        });
      }

      if (url === '/api/calendar/outlook' && method === 'DELETE') {
        return jsonResponse({ ok: true });
      }

      throw new Error(`Unexpected fetch: ${method} ${url}`);
    });
    globalThis.fetch = fetchMock as typeof fetch;

    render(
      <OutlookSyncDialog
        open
        onOpenChange={vi.fn()}
        onSynced={onSynced}
        onStatusChange={onStatusChange}
      />,
    );

    // Status header & webhook label
    expect(await screen.findByText('Maya Patel')).toBeInTheDocument();
    expect(screen.getByText('maya.patel@organisation.org.au')).toBeInTheDocument();
    expect(screen.getByText('Connected')).toBeInTheDocument();
    expect(screen.getByText('Live updates active (webhook)')).toBeInTheDocument();

    // Sync now
    fireEvent.click(screen.getByRole('button', { name: 'Sync now' }));
    expect(await screen.findByText('Sync complete')).toBeInTheDocument();
    expect(onSynced).toHaveBeenCalledTimes(1);

    // Full resync
    fireEvent.click(screen.getByRole('button', { name: 'Full resync' }));
    expect(await screen.findByText('Full resync complete')).toBeInTheDocument();
    expect(onSynced).toHaveBeenCalledTimes(2);

    const syncCalls = requests.filter((r) => r.url === '/api/calendar/outlook/sync');
    expect(syncCalls).toHaveLength(2);
    expect(JSON.parse(syncCalls[0]!.body!)).toEqual({ fullResync: false });
    expect(JSON.parse(syncCalls[1]!.body!)).toEqual({ fullResync: true });
    expect(syncCalls[0]!.contentType).toBe('application/json');

    // Create dedicated BlakPath calendar
    fireEvent.click(
      screen.getByRole('button', { name: /Create dedicated BlakPath calendar/i }),
    );
    const nameInput = screen.getByLabelText('New calendar name');
    fireEvent.change(nameInput, { target: { value: 'BlakPath Grants' } });
    fireEvent.click(screen.getByRole('button', { name: 'Create calendar' }));
    expect(await screen.findByText('Dedicated calendar created')).toBeInTheDocument();

    const createCalCall = requests.find(
      (r) => r.url === '/api/calendar/outlook/calendars' && r.method === 'POST',
    );
    expect(createCalCall?.contentType).toBe('application/json');
    expect(JSON.parse(createCalCall!.body!)).toEqual({ name: 'BlakPath Grants' });

    // Save settings
    fireEvent.change(screen.getByLabelText('Sync direction'), {
      target: { value: 'blakpath_to_outlook' },
    });
    fireEvent.click(screen.getByLabelText(/Include organisation-wide events/i));
    fireEvent.click(screen.getByLabelText(/Import private Outlook items/i));
    fireEvent.click(screen.getByRole('button', { name: 'Save settings' }));
    expect(await screen.findByText('Settings saved')).toBeInTheDocument();

    const patchCall = requests.find(
      (r) => r.url === '/api/calendar/outlook' && r.method === 'PATCH',
    );
    expect(patchCall?.contentType).toBe('application/json');
    expect(JSON.parse(patchCall!.body!)).toEqual({
      outlookCalendarId: 'cal-blakpath',
      outlookCalendarName: 'BlakPath Grants',
      syncDirection: 'blakpath_to_outlook',
      syncEvents: true,
      syncMeetings: true,
      includeOrgWideEvents: true,
      importPrivateAsBusy: false,
    });

    // Walkthrough toggle
    expect(
      screen.queryByRole('region', {
        name: 'How Microsoft Outlook calendar sync works',
      }),
    ).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: /How it works/i }));
    expect(
      screen.getByRole('region', {
        name: 'How Microsoft Outlook calendar sync works',
      }),
    ).toBeInTheDocument();
    expect(
      screen.getByText(/Deleting or cancelling a synced committee meeting in Outlook/i),
    ).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: 'Hide how it works guide' }));
    expect(
      screen.queryByRole('region', {
        name: 'How Microsoft Outlook calendar sync works',
      }),
    ).toBeNull();

    // Two-step disconnect
    fireEvent.click(screen.getByRole('button', { name: /Disconnect Outlook/i }));
    expect(screen.getByText('Disconnect Microsoft Outlook?')).toBeInTheDocument();
    expect(
      requests.some((r) => r.url === '/api/calendar/outlook' && r.method === 'DELETE'),
    ).toBe(false);

    fireEvent.click(screen.getByRole('button', { name: 'Confirm disconnect' }));
    expect(await screen.findByText('Outlook disconnected')).toBeInTheDocument();

    const deleteCall = requests.find(
      (r) => r.url === '/api/calendar/outlook' && r.method === 'DELETE',
    );
    expect(deleteCall?.contentType).toBe('application/json');
    expect(deleteCall?.body).toBe('{}');
    expect(onStatusChange).toHaveBeenLastCalledWith(null);
  });

  it('renders reauth_required state with Reconnect Outlook CTA and disables sync actions', async () => {
    const redirectSpy = vi.fn();
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.startsWith('/api/calendar/outlook?')) {
        return jsonResponse({
          configured: true,
          canConnect: true,
          connection: makeConnection({
            status: 'reauth_required',
            webhookActive: false,
            lastError: 'Refresh token was revoked by tenant policy.',
          }),
          calendars: [{ id: 'cal-default', name: 'Calendar', canEdit: true }],
          recentRuns: [],
        } satisfies OutlookSyncStatusResponse);
      }
      if (url === '/api/calendar/outlook/connect' && init?.method === 'POST') {
        expect(init.body).toBe('{}');
        return jsonResponse({
          authorizeUrl:
            'https://login.microsoftonline.com/common/oauth2/v2.0/authorize?prompt=consent',
        });
      }
      throw new Error(`Unexpected fetch: ${url}`);
    });
    globalThis.fetch = fetchMock as typeof fetch;

    render(<OutlookSyncDialog open onOpenChange={vi.fn()} onRedirect={redirectSpy} />);

    expect(await screen.findByText('Reconnect required')).toBeInTheDocument();
    expect(screen.getByText('Automatic sync every 10 minutes')).toBeInTheDocument();
    expect(
      screen.getByText('Refresh token was revoked by tenant policy.'),
    ).toBeInTheDocument();

    expect(screen.getByRole('button', { name: 'Sync now' })).toBeDisabled();
    expect(screen.getByRole('button', { name: 'Full resync' })).toBeDisabled();

    fireEvent.click(screen.getByRole('button', { name: /Reconnect Outlook/i }));
    await waitFor(() => {
      expect(redirectSpy).toHaveBeenCalledWith(
        'https://login.microsoftonline.com/common/oauth2/v2.0/authorize?prompt=consent',
      );
    });
  });
});

describe('MeetingCalendar Outlook sync integration', () => {
  const originalFetch = globalThis.fetch;

  afterEach(() => {
    globalThis.fetch = originalFetch;
    vi.restoreAllMocks();
  });

  it('shows connected status indicator dot and handles ?outlook=connected banner cleanup', async () => {
    const onReload = vi.fn();
    globalThis.fetch = vi.fn(async () =>
      jsonResponse({
        configured: true,
        canConnect: true,
        connection: makeConnection({ status: 'active' }),
        recentRuns: [],
      } satisfies OutlookSyncStatusResponse),
    ) as typeof fetch;

    render(
      <MemoryRouter initialEntries={['/meetings?outlook=connected&view=month']}>
        <LocationSearchProbe />
        <MeetingCalendar events={[]} onReload={onReload} />
      </MemoryRouter>,
    );

    expect(await screen.findByText('Microsoft Outlook connected')).toBeInTheDocument();
    expect(
      await screen.findByRole('button', { name: /Outlook sync \(connected\)/i }),
    ).toBeInTheDocument();
    expect(screen.getByTestId('location-search')).toHaveTextContent('?view=month');
    expect(onReload).toHaveBeenCalled();
  });

  it('handles ?outlook=error&reason=access_denied alert and fails silently on status fetch error', async () => {
    globalThis.fetch = vi.fn(async () =>
      jsonResponse({ error: 'Unauthorized' }, 401),
    ) as typeof fetch;

    render(
      <MemoryRouter initialEntries={['/meetings?outlook=error&reason=access_denied']}>
        <LocationSearchProbe />
        <MeetingCalendar events={[]} />
      </MemoryRouter>,
    );

    const alert = await screen.findByRole('alert');
    expect(alert).toHaveTextContent('Could not connect Microsoft Outlook');
    expect(alert).toHaveTextContent(
      'Microsoft sign-in was cancelled before calendar access was granted.',
    );
    expect(screen.getByTestId('location-search')).toHaveTextContent('');
    expect(screen.getByRole('button', { name: 'Outlook sync' })).toBeInTheDocument();
  });
});
