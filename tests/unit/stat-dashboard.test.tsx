import { render, screen, within } from '@testing-library/react';
import axe from 'axe-core';
import { describe, expect, it, vi } from 'vitest';
import { StatDashboard } from '@/components/dashboard/stat-dashboard';
import { deriveAttention, type PipelineCounts } from '@/domains/dashboard/attention';

vi.stubGlobal(
  'fetch',
  vi.fn(async () => new Response(JSON.stringify({ layout: null }))),
);

const COUNTS: PipelineCounts = {
  applicationsByStatus: {},
  evidencePendingScan: 0,
  evidenceInfected: 0,
  decisionsPending: 0,
  familyLinksPending: 0,
  reviewsInDraft: 0,
  meetingsUpcoming: 0,
  tasksByColumn: {},
  applicationsNobodyAssigned: 0,
  tasksOverdue: 3,
  rightsRequestsOverdue: 2,
  rightsRequestsDueSoon: 1,
};

describe('dashboard attention list', () => {
  it('links rights requests to the register and leaves other items as text', async () => {
    const { container } = render(
      <StatDashboard
        counts={COUNTS}
        attention={deriveAttention(COUNTS)}
        applicationActivity={[]}
      />,
    );
    const overdue = screen.getByRole('link', { name: 'Overdue rights requests' });
    expect(overdue.getAttribute('href')).toBe('/rights-requests?due=overdue');
    const dueSoon = screen.getByRole('link', { name: 'Rights requests due soon' });
    expect(dueSoon.getAttribute('href')).toBe('/rights-requests?due=due_soon');
    // A metric card uses the same words, so look inside the attention list.
    const list = overdue.closest('ul');
    if (!list) throw new Error('attention list not found');
    expect(within(list).getByText('Overdue tasks')).toBeTruthy();
    expect(within(list).queryByRole('link', { name: 'Overdue tasks' })).toBeNull();

    const results = await axe.run(container, {
      runOnly: ['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa'],
      rules: { 'color-contrast': { enabled: false } },
    });
    expect(results.violations.map((violation) => violation.id)).toEqual([]);
  });
});
