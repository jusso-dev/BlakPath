// @vitest-environment jsdom
import axe from 'axe-core';
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { RightsRequestsPanel } from '@/components/staff-tools/rights-requests-panel';
import type {
  RightsRequestDetail,
  RightsRequestListItem,
} from '@/domains/rights-requests/types';

const router = vi.hoisted(() => ({ push: vi.fn(), refresh: vi.fn() }));
vi.mock('next/navigation', () => ({ useRouter: () => router }));

const TODAY = '2026-12-27';
const CASE_ID = '00000000-0000-4000-8000-0000000000aa';
const CLIENT_ID = '00000000-0000-4000-8000-0000000000cc';

const item: RightsRequestListItem = {
  id: '00000000-0000-4000-8000-000000000001',
  requestType: 'access',
  status: 'in_progress',
  receivedOn: '2026-11-20',
  dueOn: '2026-12-20',
  due: { kind: 'overdue', days: 7 },
  applicationId: CASE_ID,
  applicationReference: 'APP-2026-1A2B3C',
  clientId: null,
  clientName: null,
  requesterName: null,
};

const detail: RightsRequestDetail = {
  ...item,
  version: 'v1',
  nextStatuses: ['completed', 'refused', 'withdrawn'],
  originalDueOn: '2026-12-20',
  requesterContact: 'fixture@example.test',
  notes: 'A copy of the intake record',
  extensionReason: null,
  extensionNote: null,
  refusalReason: null,
  outcomeNote: null,
  closedAt: null,
};

function reply(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

function show(
  items: readonly RightsRequestListItem[] = [item],
  filters: Parameters<typeof RightsRequestsPanel>[0]['filters'] = {},
) {
  return render(
    <RightsRequestsPanel
      items={items}
      truncated={false}
      filters={filters}
      clients={[{ id: CLIENT_ID, displayName: 'Fixture Client' }]}
      today={TODAY}
    />,
  );
}

async function expectAccessible(container: Element) {
  const results = await axe.run(container, {
    runOnly: { type: 'tag', values: ['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa'] },
  });
  expect(results.violations).toEqual([]);
}

/** Body of the nth fetch call. */
function sent(index: number): unknown {
  const init = vi.mocked(fetch).mock.calls[index]?.[1];
  return JSON.parse(String(init?.body));
}

const button = (name: string | RegExp) => screen.getByRole('button', { name });
const type = (label: string | RegExp, value: string) =>
  fireEvent.change(screen.getByLabelText(label), { target: { value } });

async function openDetail() {
  vi.mocked(fetch).mockResolvedValueOnce(reply({ rightsRequest: detail }));
  fireEvent.click(button('Open Access request: Case APP-2026-1A2B3C'));
  return screen.findByRole('heading', { name: 'Access request: Case APP-2026-1A2B3C' });
}

beforeEach(() => {
  vi.stubGlobal('fetch', vi.fn());
  router.push.mockClear();
  router.refresh.mockClear();
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('rights request register', () => {
  it('names the status and lateness in words, and does not call 30 days the law', async () => {
    const { container } = show();
    const list = screen.getByRole('list');
    expect(within(list).getByText('Overdue by 7 days')).toBeTruthy();
    expect(within(list).getByText('In progress')).toBeTruthy();
    expect(screen.getByText(/not a legal deadline for every organisation/)).toBeTruthy();
    await expectAccessible(container);
  });

  it('puts filters in the address and clears them without losing focus', () => {
    show([], { type: 'complaint' });
    expect(screen.getByText('No requests match those filters.')).toBeTruthy();
    type('Status', 'open');
    type('Due date', 'overdue');
    fireEvent.click(button('Apply filters'));
    expect(router.push).toHaveBeenLastCalledWith(
      '/rights-requests?type=complaint&status=open&due=overdue',
      { scroll: false },
    );
    fireEvent.click(button('Clear filters'));
    expect(router.push).toHaveBeenLastCalledWith('/rights-requests', { scroll: false });
    expect(document.activeElement).toBe(
      screen.getByRole('heading', { name: 'Requests' }),
    );
  });
});

describe('logging a request', () => {
  it('ties errors to their fields and moves focus to the first one', async () => {
    const { container } = show();
    fireEvent.click(button('Log a new request'));
    type(/^Date received/, '2027-01-01');
    fireEvent.click(button('Log request'));

    const received = screen.getByLabelText(/^Date received/);
    expect(document.activeElement).toBe(received);
    expect(received.getAttribute('aria-invalid')).toBe('true');
    const described = (received.getAttribute('aria-describedby') ?? '').split(' ');
    expect(
      described.map((id) => document.getElementById(id)?.textContent).join(' '),
    ).toContain('The date received cannot be in the future.');
    expect(
      screen.getByText('Enter a case reference or choose a person record.'),
    ).toBeTruthy();
    expect(fetch).not.toHaveBeenCalled();
    await expectAccessible(container);
  });

  it('logs a complaint from someone with no record, with escalation text', async () => {
    show();
    fireEvent.click(button('Log a new request'));
    type(/What is the person asking for/, 'complaint');
    expect(screen.getByText(/with your organisation first/)).toBeTruthy();
    expect(screen.getByText(/Australian Information Commissioner \(OAIC\)/)).toBeTruthy();
    expect(screen.getByText(/state or territory privacy regulator/)).toBeTruthy();

    fireEvent.click(screen.getByLabelText('Someone with no record here'));
    type(/^Date received/, '2026-12-20');
    expect(screen.getByText(/19 January 2027, 30 calendar days later/)).toBeTruthy();
    type(/Name of the person asking/, ' Fixture Person ');
    vi.mocked(fetch).mockResolvedValueOnce(
      reply(
        {
          rightsRequest: {
            ...detail,
            requestType: 'complaint',
            applicationId: null,
            applicationReference: null,
            requesterName: 'Fixture Person',
            dueOn: '2027-01-19',
            originalDueOn: '2027-01-19',
          },
        },
        201,
      ),
    );
    fireEvent.click(button('Log request'));

    const heading = await screen.findByRole('heading', {
      name: 'Privacy complaint: Fixture Person',
    });
    await waitFor(() => expect(document.activeElement).toBe(heading));
    expect(screen.getByText('Request logged. Due 19 January 2027.')).toBeTruthy();
    expect(sent(0)).toEqual({
      requestType: 'complaint',
      receivedOn: '2026-12-20',
      requesterName: 'Fixture Person',
    });
    expect(router.refresh).toHaveBeenCalled();
  });

  it('puts a refused link on the case field and keeps what was typed', async () => {
    show();
    fireEvent.click(button('Log a new request'));
    type(/^Case reference/, 'APP-OTHER');
    vi.mocked(fetch).mockResolvedValueOnce(reply({ code: 'FORBIDDEN' }, 403));
    fireEvent.click(button('Log request'));
    expect(await screen.findByText(/That case could not be linked/)).toBeTruthy();
    const field = screen.getByLabelText(/^Case reference/) as HTMLInputElement;
    expect(field.value).toBe('APP-OTHER');
    expect(document.activeElement).toBe(field);
  });
});

describe('updating a request', () => {
  it('opens the request, links to the case export, and returns focus on close', async () => {
    const { container } = show();
    const heading = await openDetail();
    await waitFor(() => expect(document.activeElement).toBe(heading));
    expect(
      screen
        .getByRole('link', { name: 'Open case APP-2026-1A2B3C' })
        .getAttribute('href'),
    ).toBe(`/applications/${CASE_ID}`);
    expect(screen.getByText('fixture@example.test')).toBeTruthy();
    await expectAccessible(container);

    fireEvent.click(button('Close details'));
    expect(document.activeElement).toBe(
      button('Open Access request: Case APP-2026-1A2B3C'),
    );
  });

  it('will not refuse a request without a reason', async () => {
    const { container } = show();
    await openDetail();
    fireEvent.click(button('Record outcome'));
    expect(screen.getByText('Choose an outcome.')).toBeTruthy();
    expect(document.activeElement).toBe(screen.getByLabelText('Completed'));

    fireEvent.click(screen.getByLabelText('Refused'));
    fireEvent.click(button('Record outcome'));
    expect(screen.getByText('Choose the reason for refusing.')).toBeTruthy();
    expect(document.activeElement).toBe(screen.getByLabelText(/Reason for refusing/));
    expect(fetch).toHaveBeenCalledTimes(1);
    await expectAccessible(container);

    type(/Reason for refusing/, 'information_not_held');
    vi.mocked(fetch).mockResolvedValueOnce(
      reply({
        rightsRequest: {
          ...detail,
          version: 'v2',
          status: 'refused',
          due: { kind: 'closed' },
          nextStatuses: [],
          refusalReason: 'information_not_held',
        },
      }),
    );
    fireEvent.click(button('Record outcome'));
    expect(await screen.findByText('Outcome recorded: refused.')).toBeTruthy();
    expect(screen.getByText('We do not hold the information')).toBeTruthy();
    expect(screen.queryByRole('button', { name: 'Record outcome' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Extend due date' })).toBeNull();
    expect(sent(1)).toEqual({
      to: 'refused',
      refusalReason: 'information_not_held',
      version: 'v1',
    });
  });

  it('extends the due date with a reason', async () => {
    show();
    await openDetail();
    type(/^New due date/, '2026-12-26');
    fireEvent.click(button('Extend due date'));
    expect(screen.getByText('Choose 27 December 2026 or later.')).toBeTruthy();
    expect(screen.getByText('Choose a reason for the extension.')).toBeTruthy();

    type(/^New due date/, '2027-01-20');
    type(/Reason for the extension/, 'cultural_protocol');
    vi.mocked(fetch).mockResolvedValueOnce(
      reply({
        rightsRequest: {
          ...detail,
          version: 'v2',
          dueOn: '2027-01-20',
          due: { kind: 'on_track', days: 24 },
          extensionReason: 'cultural_protocol',
        },
      }),
    );
    fireEvent.click(button('Extend due date'));
    expect(await screen.findByText('Due date extended to 20 January 2027.')).toBeTruthy();
    expect(screen.getByText(/extended from 20 December 2026/)).toBeTruthy();
    expect(sent(1)).toEqual({
      dueOn: '2027-01-20',
      reason: 'cultural_protocol',
      version: 'v1',
    });
  });

  it('shows what someone else saved instead of overwriting it', async () => {
    show();
    await openDetail();
    fireEvent.click(screen.getByLabelText('Completed'));
    vi.mocked(fetch)
      .mockResolvedValueOnce(reply({ code: 'CONCURRENCY_CONFLICT' }, 409))
      .mockResolvedValueOnce(
        reply({
          rightsRequest: {
            ...detail,
            version: 'v2',
            status: 'withdrawn',
            due: { kind: 'closed' },
            nextStatuses: [],
          },
        }),
      );
    fireEvent.click(button('Record outcome'));
    expect(await screen.findByText(/Someone else updated this request/)).toBeTruthy();
    const panel = screen.getByRole('region', { name: /^Access request/ });
    expect(await within(panel).findByText('Withdrawn by the person')).toBeTruthy();
    expect(screen.queryByRole('button', { name: 'Record outcome' })).toBeNull();
  });
});
