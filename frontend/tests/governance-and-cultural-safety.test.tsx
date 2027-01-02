import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { afterEach, describe, expect, it, vi } from 'vitest';

import {
  FamilyLinksPanel,
  type FamilyLinkPanelItem,
} from '@/components/applications/family-links-panel';
import { RightsRequestDetailPanel } from '@/components/staff-tools/rights-request-detail';
import { RightsRequestForm } from '@/components/staff-tools/rights-request-form';
import type { RightsRequestDetail } from '@/domains/rights-requests/types';

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

function makeRightsDetail(
  overrides: Partial<RightsRequestDetail> = {},
): RightsRequestDetail {
  return {
    id: 'rr-1',
    requestType: 'access',
    status: 'in_progress',
    receivedOn: '2026-06-01',
    dueOn: '2026-07-01',
    due: { kind: 'on_track', days: 15 },
    applicationId: 'app-1',
    applicationReference: 'APP-2026-1001',
    clientId: null,
    clientName: null,
    requesterName: null,
    version: '2026-06-01T10:00:00.000000Z',
    nextStatuses: ['completed', 'refused', 'withdrawn'],
    originalDueOn: '2026-07-01',
    requesterContact: null,
    notes: 'Please provide a copy of my records.',
    extensionReason: null,
    extensionNote: null,
    refusalReason: null,
    outcomeNote: null,
    closedAt: null,
    ...overrides,
  };
}

function makeFamilyLink(
  overrides: Partial<FamilyLinkPanelItem> = {},
): FamilyLinkPanelItem {
  return {
    id: 'fl-1',
    relationship: 'Grandmother',
    relativeName: 'Aunty Ngarrindjeri Elder',
    community: 'Ngarrindjeri Nation',
    notes: 'Recorded in community ledger.',
    relativeDeceased: true,
    status: 'approved',
    requestedByUserId: 'user-other',
    decisionNote: 'Confirmed by genealogy officer.',
    createdAt: '2026-05-10T09:00:00Z',
    ...overrides,
  };
}

describe('Individual Rights UI (#46)', () => {
  const originalFetch = globalThis.fetch;

  afterEach(() => {
    globalThis.fetch = originalFetch;
    vi.restoreAllMocks();
  });

  it('offers erasure in request-type dropdown and shows OAIC escalation notice for complaints', async () => {
    const created = makeRightsDetail({
      id: 'rr-erasure-new',
      requestType: 'erasure',
      status: 'received',
      nextStatuses: ['in_progress'],
    });
    const fetchMock = vi.fn(async () => jsonResponse({ rightsRequest: created }, 201));
    globalThis.fetch = fetchMock as typeof fetch;

    const onCreated = vi.fn();
    render(
      <MemoryRouter>
        <RightsRequestForm clients={[]} today="2026-06-15" onCreated={onCreated} />
      </MemoryRouter>,
    );

    const typeSelect = screen.getByLabelText(/What is the person asking for/i);
    expect(screen.getByRole('option', { name: /Erasure/i })).toBeInTheDocument();

    // Selecting complaint shows OAIC + state/territory privacy regulator escalation notice.
    fireEvent.change(typeSelect, { target: { value: 'complaint' } });
    expect(
      screen.getByText(/Office of the Australian Information Commissioner \(OAIC\)/i),
    ).toBeInTheDocument();
    expect(screen.getByText(/oaic\.gov\.au/i)).toBeInTheDocument();
    expect(screen.getByText(/1300 363 992/)).toBeInTheDocument();
    expect(screen.getByText(/state or territory privacy regulator/i)).toBeInTheDocument();

    // Selecting erasure and submitting posts requestType: 'erasure'.
    fireEvent.change(typeSelect, { target: { value: 'erasure' } });
    fireEvent.change(screen.getByLabelText(/Case reference/i), {
      target: { value: 'APP-2026-1001' },
    });
    fireEvent.click(screen.getByRole('button', { name: /Log request/i }));

    await waitFor(() => expect(onCreated).toHaveBeenCalledWith(created));
    expect(fetchMock).toHaveBeenCalledWith(
      '/api/rights-requests',
      expect.objectContaining({
        method: 'POST',
        body: expect.stringContaining('"requestType":"erasure"'),
      }),
    );
  });

  it('displays OAIC and state regulator escalation guidance on complaint detail view', () => {
    render(
      <MemoryRouter>
        <RightsRequestDetailPanel
          request={makeRightsDetail({ requestType: 'complaint' })}
          today="2026-06-15"
          notice={null}
          onChanged={vi.fn()}
          onClose={vi.fn()}
        />
      </MemoryRouter>,
    );

    expect(
      screen.getByText(/Office of the Australian Information Commissioner \(OAIC\)/i),
    ).toBeInTheDocument();
    expect(screen.getByRole('link', { name: /oaic\.gov\.au/i })).toHaveAttribute(
      'href',
      'https://www.oaic.gov.au',
    );
    expect(screen.getByText(/1300 363 992/)).toBeInTheDocument();
    expect(screen.getByText(/state or territory privacy regulator/i)).toBeInTheDocument();
  });

  it('triggers subject bundle PDF download and surfaces bundle errors in role="alert"', async () => {
    const pdfBlob = new Blob(['%PDF-1.4 test'], { type: 'application/pdf' });
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(
        new Response(pdfBlob, {
          status: 200,
          headers: {
            'Content-Type': 'application/pdf',
            'Content-Disposition':
              'attachment; filename="subject-access-APP-2026-1001.pdf"',
          },
        }),
      )
      .mockResolvedValueOnce(
        jsonResponse({ code: 'NO_LINKED_APPLICATION', error: 'No application' }, 409),
      );
    globalThis.fetch = fetchMock as typeof fetch;

    const originalCreateObjectURL = URL.createObjectURL;
    const originalRevokeObjectURL = URL.revokeObjectURL;
    const createObjectURLMock = vi.fn(() => 'blob:mock-pdf');
    const revokeObjectURLMock = vi.fn();
    Object.defineProperty(URL, 'createObjectURL', {
      configurable: true,
      writable: true,
      value: createObjectURLMock,
    });
    Object.defineProperty(URL, 'revokeObjectURL', {
      configurable: true,
      writable: true,
      value: revokeObjectURLMock,
    });
    const clickSpy = vi
      .spyOn(HTMLAnchorElement.prototype, 'click')
      .mockImplementation(() => undefined);

    try {
      render(
        <MemoryRouter>
          <RightsRequestDetailPanel
            request={makeRightsDetail({ id: 'rr-access-1', requestType: 'access' })}
            today="2026-06-15"
            notice={null}
            onChanged={vi.fn()}
            onClose={vi.fn()}
          />
        </MemoryRouter>,
      );

      const downloadBtn = screen.getByRole('button', {
        name: /Download subject bundle \(PDF\)/i,
      });
      fireEvent.click(downloadBtn);

      await waitFor(() =>
        expect(
          screen.getByText(/subject-access-APP-2026-1001\.pdf.*downloaded/i),
        ).toBeInTheDocument(),
      );
      expect(fetchMock).toHaveBeenNthCalledWith(
        1,
        '/api/rights-requests/rr-access-1/bundle',
      );
      expect(createObjectURLMock).toHaveBeenCalled();
      expect(clickSpy).toHaveBeenCalled();
      expect(revokeObjectURLMock).toHaveBeenCalledWith('blob:mock-pdf');

      // Second click with includeDeceasedNames checked surfaces 409 error in role="alert".
      fireEvent.click(screen.getByLabelText(/Include deceased relative names/i));
      fireEvent.click(downloadBtn);

      const alert = await screen.findByRole('alert');
      expect(alert).toHaveTextContent(/No application is linked to this request/i);
      expect(fetchMock).toHaveBeenNthCalledWith(
        2,
        '/api/rights-requests/rr-access-1/bundle?includeDeceasedNames=true',
      );
    } finally {
      Object.defineProperty(URL, 'createObjectURL', {
        configurable: true,
        writable: true,
        value: originalCreateObjectURL,
      });
      Object.defineProperty(URL, 'revokeObjectURL', {
        configurable: true,
        writable: true,
        value: originalRevokeObjectURL,
      });
    }
  });

  it('requires inline confirmation before executing erasure and surfaces legal-hold refusal and success', async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(
        jsonResponse({ code: 'ERASURE_BLOCKED_LEGAL_HOLD', error: 'Blocked' }, 409),
      )
      .mockResolvedValueOnce(
        jsonResponse({
          erasure: {
            rightsRequestId: 'rr-erasure-1',
            applicationId: 'app-1',
            anonymisedAt: '2026-06-15T10:00:00Z',
            evidenceAnonymised: 2,
            formResponsesAnonymised: 1,
            familyLinksAnonymised: 1,
          },
        }),
      );
    globalThis.fetch = fetchMock as typeof fetch;

    render(
      <MemoryRouter>
        <RightsRequestDetailPanel
          request={makeRightsDetail({ id: 'rr-erasure-1', requestType: 'erasure' })}
          today="2026-06-15"
          notice={null}
          onChanged={vi.fn()}
          onClose={vi.fn()}
        />
      </MemoryRouter>,
    );

    // Clicking Execute erasure opens inline non-modal confirmation without firing fetch yet.
    fireEvent.click(screen.getByRole('button', { name: /^Execute erasure$/i }));
    expect(fetchMock).not.toHaveBeenCalled();
    expect(screen.getByText(/Confirm erasure/i)).toBeInTheDocument();
    expect(
      screen.getByText(
        /Official records \(decided cases, finalised decisions, or issued certificates\) and any rows under an active legal hold are preserved/i,
      ),
    ).toBeInTheDocument();

    // Confirm triggers POST /api/rights-requests/{id}/erasure -> legal hold refusal surfaced cleanly.
    fireEvent.click(screen.getByRole('button', { name: /Confirm and execute erasure/i }));
    const alert = await screen.findByRole('alert');
    expect(alert).toHaveTextContent(/active legal hold applies to this record/i);
    expect(fetchMock).toHaveBeenNthCalledWith(
      1,
      '/api/rights-requests/rr-erasure-1/erasure',
      expect.objectContaining({ method: 'POST' }),
    );

    // Second confirmation succeeds and reports anonymisation counts.
    fireEvent.click(screen.getByRole('button', { name: /^Execute erasure$/i }));
    fireEvent.click(screen.getByRole('button', { name: /Confirm and execute erasure/i }));
    await waitFor(() =>
      expect(
        screen.getByText(/2 evidence, 1 form responses, 1 family links/i),
      ).toBeInTheDocument(),
    );
  });
});

describe('Cultural Safety Family Links UI (#48)', () => {
  const originalFetch = globalThis.fetch;

  afterEach(() => {
    globalThis.fetch = originalFetch;
    vi.restoreAllMocks();
  });

  it('gates deceased relative details behind the configured warning banner with Show/Hide toggle', () => {
    const customWarning =
      'Cultural protocol warning: this record names a community Elder who has passed.';
    render(
      <MemoryRouter>
        <FamilyLinksPanel
          applicationId="app-48"
          currentUserId="user-1"
          deceasedWarning={customWarning}
          links={[makeFamilyLink()]}
          permissions={{ request: false, approve: false }}
        />
      </MemoryRouter>,
    );

    // Warning banner is visible and deceased person's name/notes stay out of the DOM.
    expect(screen.getByText('Cultural safety notice')).toBeInTheDocument();
    expect(screen.getByText(customWarning)).toBeInTheDocument();
    expect(screen.queryByText('Aunty Ngarrindjeri Elder')).toBeNull();
    expect(screen.queryByText('Ngarrindjeri Nation')).toBeNull();

    // Unauthorised user does not see the deceased-flag toggle button.
    expect(screen.queryByRole('button', { name: /Remove deceased flag/i })).toBeNull();

    // Reveal details with Show details button.
    const showBtn = screen.getByRole('button', {
      name: /Show details for Grandmother/i,
    });
    expect(showBtn).toHaveAttribute('aria-expanded', 'false');
    fireEvent.click(showBtn);

    expect(screen.getByText('Aunty Ngarrindjeri Elder')).toBeInTheDocument();
    expect(screen.getByText('Ngarrindjeri Nation')).toBeInTheDocument();
    expect(screen.getByText('Recorded in community ledger.')).toBeInTheDocument();

    // Hide details returns to warning banner and removes name from DOM again.
    const hideBtn = screen.getByRole('button', {
      name: /Hide details for Grandmother/i,
    });
    expect(hideBtn).toHaveAttribute('aria-expanded', 'true');
    fireEvent.click(hideBtn);

    expect(screen.queryByText('Aunty Ngarrindjeri Elder')).toBeNull();
    expect(screen.getByText(customWarning)).toBeInTheDocument();
  });

  it('lets authorised staff toggle relativeDeceased via PATCH set_deceased and updates warning state', async () => {
    const customWarning =
      'Configured cultural safety notice before displaying deceased details.';
    const livingLink = makeFamilyLink({
      id: 'fl-toggle',
      relationship: 'Uncle',
      relativeName: 'Uncle Charlie',
      relativeDeceased: false,
    });
    const markedDeceasedLink: FamilyLinkPanelItem = {
      ...livingLink,
      relativeDeceased: true,
    };

    const fetchMock = vi.fn(async () => jsonResponse({ link: markedDeceasedLink }));
    globalThis.fetch = fetchMock as typeof fetch;

    render(
      <MemoryRouter>
        <FamilyLinksPanel
          applicationId="app-48"
          currentUserId="user-1"
          deceasedWarning={customWarning}
          links={[livingLink]}
          permissions={{ request: true, approve: false }}
        />
      </MemoryRouter>,
    );

    // Living relative's name is visible immediately.
    expect(screen.getByText('Uncle Charlie')).toBeInTheDocument();

    // Authorised staff marks relative as deceased.
    fireEvent.click(screen.getByRole('button', { name: /Mark Uncle as deceased/i }));

    await waitFor(() => expect(screen.getByText(customWarning)).toBeInTheDocument());
    expect(screen.queryByText('Uncle Charlie')).toBeNull();
    expect(fetchMock).toHaveBeenCalledWith(
      '/api/applications/app-48/family-links/fl-toggle',
      expect.objectContaining({
        method: 'PATCH',
        body: JSON.stringify({ operation: 'set_deceased', relativeDeceased: true }),
      }),
    );
  });
});
