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

describe('ImportsPanel file encoding', () => {
  const choose = (bytes: Uint8Array<ArrayBuffer>) =>
    fireEvent.change(screen.getByLabelText('Upload CSV or text file (optional)'), {
      target: { files: [new File([bytes], 'register.csv', { type: 'text/csv' })] },
    });
  const rows = () =>
    screen.getByLabelText<HTMLTextAreaElement>('Applications to import').value;

  it('loads a UTF-8 file and refuses one that would damage names', async () => {
    render(<ImportsPanel />);
    choose(new TextEncoder().encode('Yolŋu Marika,high'));
    expect(await screen.findByText(/Loaded register\.csv/)).toBeTruthy();
    expect(rows()).toBe('Yolŋu Marika,high');

    // "José" as Excel's plain CSV option saves it.
    choose(new Uint8Array([0x4a, 0x6f, 0x73, 0xe9]));
    expect(await screen.findByText(/not saved as UTF-8/)).toBeTruthy();
    expect(rows()).toBe('Yolŋu Marika,high');
    expect(fetch).not.toHaveBeenCalled();
  });
});
