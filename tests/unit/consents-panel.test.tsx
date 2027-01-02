// @vitest-environment jsdom
import axe from 'axe-core';
import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { ConsentsPanel } from '@/components/staff-tools/consents-panel';

beforeEach(() => {
  vi.stubGlobal('fetch', vi.fn());
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('ConsentsPanel (Consent Ledger v2)', () => {
  it('supports recording guardian consent for a non-account client and passes WCAG 2.2 AA axe checks', async () => {
    const fetchMock = vi.mocked(fetch);
    const clientId = '00000000-0000-4000-8000-0000000000cc';
    fetchMock
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ consent: { id: 'c-1' } }), {
          status: 201,
          headers: { 'Content-Type': 'application/json' },
        }),
      )
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            consents: [
              {
                id: 'c-1',
                clientId,
                purpose: 'evidence-handling',
                method: 'guardian_representative',
                guardianName: 'Aunty May',
                guardianRelationship: 'legal_guardian',
                wordingVersion: '2026-12',
                status: 'granted',
                grantedAt: '2026-12-27T00:00:00.000Z',
                expiresAt: null,
                revokedAt: null,
                notes: null,
              },
            ],
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        ),
      );

    const { container } = render(
      <ConsentsPanel
        canWrite
        people={{ accounts: [], clients: [{ id: clientId, displayName: 'Kylie' }] }}
      />,
    );

    const save = screen.getByRole<HTMLButtonElement>('button', {
      name: 'Record consent',
    });
    expect(save.disabled).toBe(true);
    fireEvent.change(screen.getByLabelText(/^Person/), {
      target: { value: `client:${clientId}` },
    });
    expect(save.textContent).toBe('Record consent for Kylie');
    expect(screen.getByText('This will not back a representative')).toBeTruthy();
    fireEvent.change(screen.getByLabelText(/^What they agreed to/), {
      target: { value: 'evidence-handling' },
    });
    fireEvent.change(screen.getByLabelText('How consent was given'), {
      target: { value: 'guardian_representative' },
    });
    fireEvent.change(screen.getByLabelText(/Parent, guardian or representative name/i), {
      target: { value: 'Aunty May' },
    });
    fireEvent.change(screen.getByLabelText('Relationship'), {
      target: { value: 'legal_guardian' },
    });

    fireEvent.click(save);

    expect(await screen.findByText('Consent recorded for Kylie.')).toBeTruthy();
    expect(screen.getByText(/^Handling their evidence · Granted/)).toBeTruthy();
    expect(screen.getByText(/Wording v2026-12/)).toBeTruthy();
    expect(screen.getByText(/Given by Aunty May \(Legal guardian\)/)).toBeTruthy();
    expect(fetchMock).toHaveBeenNthCalledWith(
      1,
      '/api/consents',
      expect.objectContaining({
        method: 'POST',
        body: JSON.stringify({
          clientId,
          purpose: 'evidence-handling',
          method: 'guardian_representative',
          guardianName: 'Aunty May',
          guardianRelationship: 'legal_guardian',
        }),
      }),
    );
    expect(fetchMock).toHaveBeenNthCalledWith(
      2,
      `/api/consents?client=${encodeURIComponent(clientId)}`,
    );

    const results = await axe.run(container, {
      runOnly: { type: 'tag', values: ['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa'] },
    });
    expect(results.violations).toEqual([]);
  });
});
