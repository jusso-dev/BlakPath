// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import axe from 'axe-core';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { CustomRoleEditor } from '@/components/settings/custom-role-editor';
import type { OrganisationRoleView } from '@/domains/roles';

const navigation = vi.hoisted(() => ({ refresh: vi.fn(), push: vi.fn() }));

vi.mock('next/navigation', () => ({
  useRouter: () => navigation,
}));

const ROLES: OrganisationRoleView[] = [
  {
    id: '00000000-0000-4000-8000-000000000501',
    slug: 'community-liaison',
    name: 'Community Liaison',
    description: 'Helps applicants stay informed.',
    isSystem: false,
    permissions: ['application:read-assigned', 'correspondence:send'],
    memberCount: 0,
  },
  {
    id: '00000000-0000-4000-8000-000000000502',
    slug: 'organisation-admin',
    name: 'Organisation Administrator',
    description: 'Administers people and configuration.',
    isSystem: true,
    permissions: ['membership:manage', 'tenant:configure'],
    memberCount: 2,
  },
];

beforeEach(() => {
  navigation.refresh.mockClear();
  vi.stubGlobal('fetch', vi.fn());
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('CustomRoleEditor UI', () => {
  it('shows live separation-of-duties warnings, passes axe WCAG 2.2 AA, and creates a valid custom role', async () => {
    const fetchMock = vi.mocked(fetch);
    fetchMock.mockResolvedValueOnce(
      new Response(
        JSON.stringify({
          role: {
            id: '00000000-0000-4000-8000-000000000503',
            slug: 'elder-liaison',
            name: 'Elder Liaison',
            description: null,
            isSystem: false,
            permissions: ['application:read-assigned'],
            memberCount: 0,
          },
        }),
        { status: 201, headers: { 'content-type': 'application/json' } },
      ),
    );

    const { container } = render(<CustomRoleEditor roles={ROLES} />);

    expect(screen.getByText('Community Liaison')).toBeTruthy();
    expect(screen.getByText('Built-in system roles (1 read-only)')).toBeTruthy();

    fireEvent.click(screen.getByRole('button', { name: 'New custom role' }));
    fireEvent.change(screen.getByLabelText('Role name'), {
      target: { value: 'Elder Liaison' },
    });
    expect((screen.getByLabelText('Role identifier') as HTMLInputElement).value).toBe(
      'elder-liaison',
    );

    // Selecting conflicting permissions surfaces the SoD alert and disables submit
    fireEvent.click(screen.getByLabelText(/membership:manage/));
    fireEvent.click(screen.getByLabelText(/decision:finalise/));
    expect(screen.getByText('Separation-of-duties conflict')).toBeTruthy();
    expect(
      (screen.getByRole('button', { name: 'Create custom role' }) as HTMLButtonElement)
        .disabled,
    ).toBe(true);

    // Check WCAG 2.2 AA accessibility with form and alert open
    const results = await axe.run(container, {
      runOnly: { type: 'tag', values: ['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa'] },
    });
    expect(results.violations).toEqual([]);

    // Resolve conflict and submit
    fireEvent.click(screen.getByLabelText(/membership:manage/));
    fireEvent.click(screen.getByLabelText(/decision:finalise/));
    fireEvent.click(screen.getByLabelText(/application:read-assigned/));
    fireEvent.click(screen.getByRole('button', { name: 'Create custom role' }));

    expect(await screen.findByText('Created custom role "Elder Liaison".')).toBeTruthy();
    expect(fetchMock).toHaveBeenCalledWith(
      '/api/roles',
      expect.objectContaining({ method: 'POST' }),
    );
    expect(navigation.refresh).toHaveBeenCalled();
  });

  it('confirms and deletes an unused custom role', async () => {
    const fetchMock = vi.mocked(fetch);
    fetchMock.mockResolvedValueOnce(
      new Response(JSON.stringify({ ok: true }), {
        status: 200,
        headers: { 'content-type': 'application/json' },
      }),
    );

    render(<CustomRoleEditor roles={ROLES} />);
    fireEvent.click(screen.getByRole('button', { name: 'Delete' }));
    fireEvent.click(screen.getByRole('button', { name: 'Confirm delete' }));

    expect(
      await screen.findByText('Deleted custom role "Community Liaison".'),
    ).toBeTruthy();
    expect(fetchMock).toHaveBeenCalledWith(
      `/api/roles/${ROLES[0]!.id}`,
      expect.objectContaining({ method: 'DELETE' }),
    );
    expect(navigation.refresh).toHaveBeenCalled();
  });
});
