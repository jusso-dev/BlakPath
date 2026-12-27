// @vitest-environment jsdom
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { ApplicationCaseWorkspace } from '@/components/applications/application-case-workspace';
import { FamilyLinksPanel } from '@/components/applications/family-links-panel';
import { PrintButton } from '@/components/ui/print-button';

vi.mock('next/navigation', () => ({
  useRouter: () => ({ refresh: vi.fn(), push: vi.fn() }),
}));

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe('case and meeting print support', () => {
  it('defines @media print and @page rules in globals.css', () => {
    const css = readFileSync(join(process.cwd(), 'src/styles/globals.css'), 'utf8');
    expect(css).toContain('@media print');
    expect(css).toContain('@page');
    expect(css).toContain('break-after: avoid');
  });

  it('triggers window.print() from PrintButton and hides the trigger in print', () => {
    const printSpy = vi.spyOn(window, 'print').mockImplementation(() => undefined);
    render(<PrintButton label="Print case summary" />);
    const button = screen.getByRole('button', { name: 'Print case summary' });
    expect(button.className).toContain('print:hidden');
    fireEvent.click(button);
    expect(printSpy).toHaveBeenCalledTimes(1);
  });

  it('renders a print-only intake summary and marks mutation forms print:hidden', () => {
    render(
      <ApplicationCaseWorkspace
        applicationId="app-1"
        applicantName="Djalu Marika"
        priority="high"
        status="in_review"
        assignedToCurrentUser={false}
        clientId="client-1"
        clients={[{ id: 'client-1', displayName: 'Djalu Marika' }]}
        availableActions={[{ value: 'ready_for_committee', label: 'Ready' }]}
        evidence={[]}
        evidenceRequests={[]}
        history={[]}
        notes={[]}
        permissions={{
          updateIntake: true,
          assign: true,
          requestEvidence: true,
          downloadEvidence: true,
          addNote: true,
          uploadEvidence: true,
          classifyEvidence: true,
          uploadOnBehalf: false,
        }}
      />,
    );

    const printSummary = screen.getByTestId('print-intake-summary');
    expect(printSummary.className).toContain('print:grid');
    expect(printSummary.textContent).toContain('Djalu Marika');
    expect(printSummary.textContent).toContain('High');

    // Unsaved edits in the form must not alter the printed summary.
    fireEvent.change(screen.getByLabelText('Name as provided'), {
      target: { value: 'Unsaved Draft Name' },
    });
    expect(printSummary.textContent).toContain('Djalu Marika');
    expect(printSummary.textContent).not.toContain('Unsaved Draft Name');

    const linkForm = screen.getByRole('form', { name: 'Link client' });
    expect(linkForm.className).toContain('print:hidden');
  });

  it('keeps unrevealed deceased relative names out of the DOM for cultural safety when printing', () => {
    render(
      <FamilyLinksPanel
        applicationId="app-1"
        currentUserId="user-1"
        deceasedWarning="Please confirm before viewing."
        links={[
          {
            id: 'link-1',
            relationship: 'Grandmother',
            relativeName: 'Sensitive Passed Name',
            community: 'Yirrkala',
            notes: null,
            relativeDeceased: true,
            status: 'approved',
            requestedByUserId: 'user-2',
            decisionNote: null,
            createdAt: '2026-10-01T00:00:00.000Z',
          },
        ]}
        permissions={{ request: true, approve: true }}
      />,
    );

    // Must not appear in DOM (and therefore cannot appear in printed output) until revealed.
    expect(screen.queryByText('Sensitive Passed Name')).toBeNull();
    expect(screen.getByText('Please confirm before viewing.')).toBeTruthy();
    const revealButton = screen.getByRole('button', {
      name: 'Show recorded name for Grandmother',
    });
    expect(revealButton.className).toContain('print:hidden');
  });
});
