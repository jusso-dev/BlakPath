// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { ApplicationCaseWorkspace } from '@/components/applications/application-case-workspace';

const navigation = vi.hoisted(() => ({ refresh: vi.fn(), push: vi.fn() }));

vi.mock('next/navigation', () => ({
  useRouter: () => navigation,
}));

const permissions = {
  updateIntake: true,
  assign: true,
  requestEvidence: true,
  downloadEvidence: true,
  addNote: true,
  uploadEvidence: true,
  classifyEvidence: true,
  uploadOnBehalf: true,
};

function workspace(
  overrides: Partial<Parameters<typeof ApplicationCaseWorkspace>[0]> = {},
) {
  return (
    <ApplicationCaseWorkspace
      applicationId="app-1"
      applicantName="Ada Jones"
      priority="normal"
      status="in_review"
      assignedToCurrentUser={false}
      availableActions={[{ value: 'submit_for_review', label: 'Submit for review' }]}
      evidence={[
        {
          id: 'ev-clean',
          fileName: 'birth-record.pdf',
          status: 'clean',
          classification: 'supplied',
          sizeBytes: 2048,
          createdAt: '2026-10-01T01:00:00.000Z',
          receiptChannel: 'post',
          receivedOn: '2026-09-30',
        },
        {
          id: 'ev-bad',
          fileName: 'scan.png',
          status: 'infected',
          classification: null,
          sizeBytes: 1024,
          createdAt: '2026-10-01T01:00:00.000Z',
          receiptChannel: null,
          receivedOn: null,
        },
      ]}
      evidenceRequests={[]}
      history={[
        {
          id: 'hist-1',
          action: 'transition',
          toStatus: 'in_review',
          note: 'Received at the counter',
          createdAt: '2026-10-01T01:00:00.000Z',
        },
      ]}
      notes={[]}
      permissions={permissions}
      {...overrides}
    />
  );
}

beforeEach(() => {
  navigation.refresh.mockClear();
  vi.stubGlobal('fetch', vi.fn());
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('application case workspace', () => {
  it('shows supplied details, a human stage, and only a clean download', () => {
    render(workspace());

    expect(screen.getByLabelText('Name as provided')).toHaveProperty(
      'value',
      'Ada Jones',
    );
    expect(screen.getByText(/do not assess or determine Aboriginality/i)).toBeTruthy();
    expect(screen.getAllByText('In Review').length).toBeGreaterThan(0);
    expect(screen.getByText('birth-record.pdf')).toBeTruthy();
    expect(screen.getByText('Scan clean')).toBeTruthy();
    expect(screen.getByText('Infected')).toBeTruthy();
    // A file staff received for the applicant says how and when, once.
    expect(screen.getAllByText(/Received by post on/)).toHaveLength(1);
    // Only the clean file offers a download.
    expect(screen.getAllByRole('button', { name: /^download$/i })).toHaveLength(1);
  });

  it('requests a download for the clean file only and reports a refusal', async () => {
    const fetchMock = vi.mocked(fetch);
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 403 }));
    render(workspace());

    fireEvent.click(screen.getByRole('button', { name: /^download$/i }));
    expect(await screen.findByText('That file could not be downloaded.')).toBeTruthy();
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(fetchMock).toHaveBeenCalledWith(
      '/api/evidence/ev-clean/download',
      expect.objectContaining({ headers: { Accept: 'application/json' } }),
    );
  });

  it('hides intake editing when the person cannot update intake', () => {
    render(workspace({ permissions: { ...permissions, updateIntake: false } }));
    expect(screen.queryByLabelText('Name as provided')).toBeNull();
    expect(screen.getByText('Ada Jones')).toBeTruthy();
  });

  describe('editing intake details', () => {
    const nameBox = () => screen.getByLabelText<HTMLInputElement>('Name as provided');
    const priorityBox = () =>
      screen.getByLabelText<HTMLSelectElement>('Handling priority');
    const change = (box: HTMLElement, value: string) =>
      fireEvent.change(box, { target: { value } });
    const save = () =>
      fireEvent.click(screen.getByRole('button', { name: 'Save details' }));
    const sent = () => {
      const [, init] = vi.mocked(fetch).mock.calls.at(-1) ?? [];
      return JSON.parse(String(init?.body)) as unknown;
    };

    it('sends only what the person changed, and reports a refusal', async () => {
      const fetchMock = vi.mocked(fetch);
      fetchMock.mockResolvedValueOnce(new Response(null, { status: 403 }));
      render(workspace());

      change(priorityBox(), 'high');
      save();
      expect(await screen.findByText(/do not have permission/i)).toBeTruthy();
      expect(priorityBox().value).toBe('high');

      fetchMock.mockResolvedValueOnce(new Response('{}', { status: 200 }));
      save();
      expect(await screen.findByText('Intake details saved.')).toBeTruthy();
      expect(sent()).toEqual({
        operation: 'update_intake',
        priority: 'high',
        expected: { priority: 'normal' },
      });
      expect(navigation.refresh).toHaveBeenCalled();
    });

    it('sends nothing when nothing changed', () => {
      render(workspace());
      save();
      expect(screen.getByText('No changes to save.')).toBeTruthy();
      expect(fetch).not.toHaveBeenCalled();
    });

    it('shows a colleague’s change in a field the person has not touched', async () => {
      vi.mocked(fetch).mockResolvedValue(new Response('{}', { status: 200 }));
      const { rerender } = render(workspace());
      change(priorityBox(), 'high');
      rerender(workspace({ applicantName: 'Ada Yunupiŋu' }));
      expect(nameBox().value).toBe('Ada Yunupiŋu');
      expect(priorityBox().value).toBe('high');
      save();
      expect(await screen.findByText('Intake details saved.')).toBeTruthy();
      expect(sent()).not.toHaveProperty('applicantName');
    });

    it('keeps the saved value on screen, then follows later changes', async () => {
      vi.mocked(fetch).mockResolvedValue(new Response('{}', { status: 200 }));
      const { rerender } = render(workspace());
      change(nameBox(), 'Ada Marika ');
      save();
      expect(await screen.findByText('Intake details saved.')).toBeTruthy();
      expect(nameBox().value).toBe('Ada Marika');
      rerender(workspace({ applicantName: 'Ada Marika' }));
      rerender(workspace({ applicantName: 'Ada Marika-Jones' }));
      expect(nameBox().value).toBe('Ada Marika-Jones');

      change(nameBox(), 'Ada M Jones');
      save();
      await screen.findByText('Intake details saved.');
      expect(sent()).toMatchObject({ expected: { applicantName: 'Ada Marika-Jones' } });
    });

    it('shows the latest details when someone else saved first', async () => {
      vi.mocked(fetch).mockResolvedValue(new Response('{}', { status: 409 }));
      const { rerender } = render(workspace());
      change(nameBox(), 'Ada Marika');
      // The page refreshes for another reason while the person is typing.
      rerender(workspace({ applicantName: 'Ada Yunupiŋu' }));
      expect(nameBox().value).toBe('Ada Marika');
      save();
      expect(await screen.findByText(/your change was not saved/i)).toBeTruthy();
      expect(sent()).toMatchObject({ expected: { applicantName: 'Ada Jones' } });
      expect(nameBox().value).toBe('Ada Yunupiŋu');
      expect(navigation.refresh).toHaveBeenCalled();
    });
  });

  it('records the next step the person chose', async () => {
    const fetchMock = vi.mocked(fetch);
    fetchMock.mockResolvedValue(new Response('{}', { status: 200 }));
    render(workspace());

    fireEvent.click(screen.getByRole('button', { name: 'Record next step' }));
    expect(await screen.findByText('Case stage updated.')).toBeTruthy();
    expect(fetchMock).toHaveBeenCalledWith(
      '/api/applications/app-1',
      expect.objectContaining({
        method: 'PATCH',
        body: JSON.stringify({
          operation: 'transition',
          action: 'submit_for_review',
        }),
      }),
    );
  });

  it('gates downloads behind the configured cultural-safety warning for deceased-person evidence', async () => {
    const fetchMock = vi.mocked(fetch);
    fetchMock.mockResolvedValueOnce(
      new Response(
        JSON.stringify({ evidence: { id: 'ev-clean', containsDeceasedPerson: false } }),
        {
          status: 200,
          headers: { 'content-type': 'application/json' },
        },
      ),
    );

    render(
      workspace({
        deceasedWarning: 'Custom warning: this file may show a passed Elder.',
        evidence: [
          {
            id: 'ev-clean',
            fileName: 'family-photo.jpg',
            status: 'clean',
            classification: 'Family photograph',
            containsDeceasedPerson: true,
            sizeBytes: 2048,
            createdAt: '2026-10-01T01:00:00.000Z',
            receiptChannel: null,
            receivedOn: null,
          },
        ],
      }),
    );

    // Warning shown, download hidden until staff explicitly acknowledge
    expect(screen.getByText('Contains deceased person')).toBeTruthy();
    expect(
      screen.getByText('Custom warning: this file may show a passed Elder.'),
    ).toBeTruthy();
    expect(screen.queryByRole('button', { name: /^download$/i })).toBeNull();

    fireEvent.click(
      screen.getByRole('button', { name: 'Continue to download family-photo.jpg' }),
    );
    expect(screen.getByRole('button', { name: /^download$/i })).toBeTruthy();

    // Toggling the cultural-safety checkbox saves without requiring a new label
    const checkboxes = screen.getAllByRole('checkbox');
    const itemCheckbox = checkboxes.find((box) => box.id === 'deceased-flag-ev-clean')!;
    fireEvent.click(itemCheckbox);
    fireEvent.click(screen.getByRole('button', { name: 'Save classification' }));
    expect(
      await screen.findByText('Cultural-safety warning updated for family-photo.jpg.'),
    ).toBeTruthy();
    expect(fetchMock).toHaveBeenCalledWith(
      '/api/evidence/ev-clean/classification',
      expect.objectContaining({
        method: 'POST',
        body: JSON.stringify({ containsDeceasedPerson: false }),
      }),
    );
  });

  it('exports an APP 12 subject access bundle and only forwards deceased-name opt-in when checked', async () => {
    const fetchMock = vi.mocked(fetch);
    const createObjectUrl = vi.fn(() => 'blob:subject-bundle');
    const revokeObjectUrl = vi.fn();
    vi.stubGlobal('URL', {
      ...URL,
      createObjectURL: createObjectUrl,
      revokeObjectURL: revokeObjectUrl,
    });
    const clickSpy = vi
      .spyOn(HTMLAnchorElement.prototype, 'click')
      .mockImplementation(() => {});

    fetchMock.mockResolvedValueOnce(
      new Response('{"schemaVersion":"1.0"}', {
        status: 200,
        headers: {
          'Content-Type': 'application/json; charset=utf-8',
          'Content-Disposition': 'attachment; filename="subject-access-APP-1.json"',
        },
      }),
    );
    fetchMock.mockResolvedValueOnce(
      new Response(new Uint8Array([0x25, 0x50, 0x44, 0x46]), {
        status: 200,
        headers: {
          'Content-Type': 'application/pdf',
          'Content-Disposition': 'attachment; filename="subject-access-APP-1.pdf"',
        },
      }),
    );

    render(
      workspace({
        permissions: {
          ...permissions,
          exportSubjectBundle: true,
          readFamilyLinks: true,
        },
      }),
    );

    fireEvent.click(screen.getByRole('button', { name: 'Download JSON bundle' }));
    expect(
      await screen.findByText(/Subject access bundle \(JSON\) downloaded/i),
    ).toBeTruthy();
    expect(fetchMock).toHaveBeenCalledWith(
      '/api/applications/app-1/subject-bundle?format=json',
    );

    const optIn = screen.getByLabelText(
      /Include deceased relative names in family links/i,
    );
    fireEvent.click(optIn);
    fireEvent.click(screen.getByRole('button', { name: 'Download PDF bundle' }));
    expect(
      await screen.findByText(/Subject access bundle \(PDF\) downloaded/i),
    ).toBeTruthy();
    expect(fetchMock).toHaveBeenLastCalledWith(
      '/api/applications/app-1/subject-bundle?format=pdf&includeDeceasedNames=true',
    );
    expect(revokeObjectUrl).toHaveBeenCalledWith('blob:subject-bundle');
    clickSpy.mockRestore();
  });

  it('does not call a case unlinked when the viewer cannot open the record', () => {
    const clients = [{ id: 'client-2', displayName: 'Someone Else' }];
    const { rerender } = render(workspace({ clientId: 'client-1', clients }));
    const chosen = () =>
      screen.getByLabelText<HTMLSelectElement>('Client record').selectedOptions[0]?.text;
    expect(chosen()).toBe('Linked to a client record you cannot open');
    rerender(workspace({ clientId: 'client-2', clients }));
    expect(chosen()).toBe('Someone Else');
    rerender(workspace({ clientId: null, clients }));
    expect(chosen()).toBe('Not linked yet');
  });
});
