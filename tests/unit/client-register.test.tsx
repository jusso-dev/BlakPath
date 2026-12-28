// @vitest-environment jsdom
import axe from 'axe-core';
import { cleanup, render, screen } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { ClientRegister } from '@/components/teams/client-register';
import type { ClientRow } from '@/domains/teams';

vi.mock('next/navigation', () => ({ useRouter: () => ({ refresh: vi.fn() }) }));
afterEach(cleanup);

const person: ClientRow = {
  id: 'client-1',
  organisationId: 'org-1',
  displayName: 'Zara Yunupiŋu',
  contactEmail: null,
  contactPhone: null,
  linkedUserId: null,
  assignedTeamId: null,
  notes: null,
  createdAt: new Date(0),
  updatedAt: new Date(0),
  deletedAt: null,
};
const href = (name: string) => screen.getByRole('link', { name }).getAttribute('href');

describe('ClientRegister', () => {
  it('says how many people there are and links to the other pages', async () => {
    const { container } = render(
      <ClientRegister
        initial={[person]}
        search="yunu & co"
        total={250}
        page={2}
        pages={3}
        teams={[]}
        canAssign={false}
      />,
    );
    expect(
      screen.getByText('250 clients matching “yunu & co”, page 2 of 3'),
    ).toBeTruthy();
    expect(href('Previous page')).toBe('/clients?q=yunu+%26+co');
    expect(href('Next page')).toBe('/clients?q=yunu+%26+co&page=3');
    expect(href('Show everyone')).toBe('/clients');
    expect(screen.getByLabelText<HTMLInputElement>('Search by name').value).toBe(
      'yunu & co',
    );
    const results = await axe.run(container, {
      runOnly: { type: 'tag', values: ['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa'] },
    });
    expect(results.violations).toEqual([]);
  });

  it('tells an empty search apart from an empty register', () => {
    const register = (search: string) => (
      <ClientRegister
        initial={[]}
        search={search}
        total={0}
        teams={[]}
        canAssign={false}
      />
    );
    const { rerender } = render(register('nobody'));
    expect(screen.getByText('No client has that name.')).toBeTruthy();
    expect(screen.queryByRole('navigation')).toBeNull();
    rerender(register(''));
    expect(screen.getByText('No clients yet.')).toBeTruthy();
    expect(screen.getByText('0 clients')).toBeTruthy();
  });
});
