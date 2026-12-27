// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import axe from 'axe-core';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { OperatorFeatureFlagsAdmin } from '@/components/operator/feature-flags-admin';
import type { OperatorFeatureFlagsSnapshot } from '@/domains/feature-flags/service';

vi.mock('next/navigation', () => ({
  useRouter: () => ({ refresh: vi.fn(), push: vi.fn(), replace: vi.fn() }),
}));

const ORG_A = '00000000-0000-4000-8000-000000000010';

const INITIAL_SNAPSHOT: OperatorFeatureFlagsSnapshot = {
  platformDefaults: [
    {
      key: 'calendar-resource-hard-block',
      enabled: false,
      hasStoredRow: false,
      updatedAt: null,
    },
    {
      key: 'aiFeatures',
      enabled: false,
      hasStoredRow: false,
      updatedAt: null,
    },
  ],
  overrides: [
    {
      id: 'ff-ai-1',
      key: 'aiFeatures',
      organisationId: ORG_A,
      organisationName: 'Awabakal Land Council',
      organisationSlug: 'awabakal',
      organisationStatus: 'active',
      enabled: true,
      hasAiGovernanceApproval: true,
      updatedAt: '2026-11-01T00:00:00.000Z',
    },
  ],
  organisations: [
    {
      id: ORG_A,
      legalName: 'Awabakal Land Council',
      slug: 'awabakal',
      status: 'active',
      hasAiGovernanceApproval: true,
    },
  ],
  organisationsTruncated: false,
};

beforeEach(() => {
  vi.stubGlobal('fetch', vi.fn());
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('OperatorFeatureFlagsAdmin', () => {
  it('passes WCAG 2.2 AA axe checks and prevents enabling aiFeatures', async () => {
    const { container } = render(
      <OperatorFeatureFlagsAdmin initial={INITIAL_SNAPSHOT} />,
    );

    // Platform default for aiFeatures shows "Tenant opt-in only" with no enable button
    expect(screen.getByText('Tenant opt-in only')).toBeTruthy();
    expect(screen.getByText('Governance approval recorded')).toBeTruthy();

    // Selecting aiFeatures in the override form removes the "Enabled" option
    fireEvent.change(screen.getByLabelText('Feature flag'), {
      target: { value: 'aiFeatures' },
    });
    const stateSelect = screen.getByLabelText('Override state') as HTMLSelectElement;
    expect(Array.from(stateSelect.options).map((o) => o.value)).toEqual(['false']);

    const results = await axe.run(container, {
      runOnly: { type: 'tag', values: ['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa'] },
    });
    expect(results.violations).toEqual([]);
  });

  it('toggles platform default and uses kill-switch / clear override actions', async () => {
    const fetchMock = vi.mocked(fetch);
    const afterEnableDefault: OperatorFeatureFlagsSnapshot = {
      ...INITIAL_SNAPSHOT,
      platformDefaults: [
        {
          key: 'calendar-resource-hard-block',
          enabled: true,
          hasStoredRow: true,
          updatedAt: '2026-11-02T00:00:00.000Z',
        },
        INITIAL_SNAPSHOT.platformDefaults[1]!,
      ],
    };
    const afterClear: OperatorFeatureFlagsSnapshot = {
      ...afterEnableDefault,
      overrides: [],
    };

    fetchMock
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            result: {
              key: 'calendar-resource-hard-block',
              organisationId: null,
              enabled: true,
              changed: true,
            },
            snapshot: afterEnableDefault,
          }),
          { status: 200, headers: { 'content-type': 'application/json' } },
        ),
      )
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            result: { key: 'aiFeatures', organisationId: ORG_A, cleared: true },
            snapshot: afterClear,
          }),
          { status: 200, headers: { 'content-type': 'application/json' } },
        ),
      );

    render(<OperatorFeatureFlagsAdmin initial={INITIAL_SNAPSHOT} />);

    fireEvent.click(screen.getByRole('button', { name: 'Enable default' }));
    expect(
      await screen.findByText(
        'Platform default for Calendar resource hard-block set to enabled.',
      ),
    ).toBeTruthy();
    expect(fetchMock).toHaveBeenCalledWith(
      '/api/admin/feature-flags',
      expect.objectContaining({ method: 'PUT' }),
    );

    fireEvent.click(screen.getByRole('button', { name: 'Clear override' }));
    expect(
      await screen.findByText(
        'Cleared External AI / MCP tools override for Awabakal Land Council.',
      ),
    ).toBeTruthy();
    expect(fetchMock).toHaveBeenLastCalledWith(
      '/api/admin/feature-flags',
      expect.objectContaining({ method: 'DELETE' }),
    );
  });

  it('supports platform-wide aiFeatures emergency disable, lifting it, and filtering organisations', async () => {
    const fetchMock = vi.mocked(fetch);
    const emergencyDisabledSnapshot: OperatorFeatureFlagsSnapshot = {
      ...INITIAL_SNAPSHOT,
      platformDefaults: [
        INITIAL_SNAPSHOT.platformDefaults[0]!,
        {
          key: 'aiFeatures',
          enabled: false,
          hasStoredRow: true,
          updatedAt: '2026-11-03T00:00:00.000Z',
        },
      ],
    };

    fetchMock
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            result: {
              key: 'aiFeatures',
              organisationId: null,
              enabled: false,
              changed: true,
            },
            snapshot: emergencyDisabledSnapshot,
          }),
          { status: 200, headers: { 'content-type': 'application/json' } },
        ),
      )
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            result: { key: 'aiFeatures', organisationId: null, cleared: true },
            snapshot: INITIAL_SNAPSHOT,
          }),
          { status: 200, headers: { 'content-type': 'application/json' } },
        ),
      )
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({ ...INITIAL_SNAPSHOT, organisationsTruncated: true }),
          { status: 200, headers: { 'content-type': 'application/json' } },
        ),
      );

    render(<OperatorFeatureFlagsAdmin initial={INITIAL_SNAPSHOT} />);

    fireEvent.click(screen.getByRole('button', { name: 'Emergency disable all' }));
    expect(await screen.findByText('Emergency disabled platform-wide')).toBeTruthy();

    fireEvent.click(screen.getByRole('button', { name: 'Lift emergency disable' }));
    expect(await screen.findByText('Tenant opt-in only')).toBeTruthy();
    expect(fetchMock).toHaveBeenNthCalledWith(
      2,
      '/api/admin/feature-flags',
      expect.objectContaining({
        method: 'DELETE',
        body: JSON.stringify({ key: 'aiFeatures', organisationId: null }),
      }),
    );

    fireEvent.change(screen.getByLabelText('Filter organisations'), {
      target: { value: 'Awabakal' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Filter' }));
    expect(
      await screen.findByText(/Showing the first 500 matching organisations/),
    ).toBeTruthy();
    expect(fetchMock).toHaveBeenLastCalledWith('/api/admin/feature-flags?q=Awabakal');
  });
});
