// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { ImportsPanel } from '@/components/staff-tools/imports-panel';

beforeEach(() => {
  vi.stubGlobal('fetch', vi.fn());
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('ImportsPanel partial batch failure recovery', () => {
  it('retains confirmed counts from completed batches when a later batch fails', async () => {
    const fetchMock = vi.mocked(fetch);
    fetchMock
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            dryRun: false,
            total: 100,
            created: 100,
            failures: [],
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        ),
      )
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ error: 'Temporary server outage' }), {
          status: 503,
          headers: { 'Content-Type': 'application/json' },
        }),
      );

    render(<ImportsPanel />);

    const lines = Array.from({ length: 120 }, (_, i) => `Applicant ${i + 1}`).join('\n');
    fireEvent.change(screen.getByLabelText('Applications to import'), {
      target: { value: lines },
    });
    // Uncheck dry run to run commit batches
    fireEvent.click(screen.getByLabelText('Check only, do not create applications'));
    fireEvent.click(screen.getByRole('button', { name: 'Import applications' }));

    expect(
      await screen.findByText(/Stopped at batch 2 of 2 \(rows 101–120\)/i),
    ).toBeTruthy();
    expect(screen.getByText(/Rows 1–100 were already processed/i)).toBeTruthy();
    expect(screen.getByText(/Created 100 of 100 applications as drafts\./i)).toBeTruthy();
  });
});
