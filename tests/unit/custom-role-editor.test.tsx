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
    revision: 'r1',
  },
  {
    id: '00000000-0000-4000-8000-000000000502',
    slug: 'organisation-admin',
    name: 'Organisation Administrator',
    description: 'Administers people and configuration.',
    isSystem: true,
    permissions: ['membership:manage', 'tenant:configure'],
    memberCount: 2,
    revision: 's1',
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

  it('normalises digit-leading and truncated role identifiers and shows actionable conflict messages', async () => {
    const fetchMock = vi.mocked(fetch);
    fetchMock.mockResolvedValueOnce(
      new Response(
        JSON.stringify({
          code: 'ROLE_IN_USE',
          error: 'Role in use',
        }),
        { status: 409, headers: { 'content-type': 'application/json' } },
      ),
    );

    render(<CustomRoleEditor roles={ROLES} />);

    // Actionable 409 error when deleting a role referenced by invitations
    fireEvent.click(screen.getByRole('button', { name: 'Delete' }));
    fireEvent.click(screen.getByRole('button', { name: 'Confirm delete' }));
    expect(
      await screen.findByText(
        'This role cannot be deleted while it is assigned to members or referenced by organisation invitations.',
      ),
    ).toBeTruthy();

    // Auto-generated slug prefixes digits and strips trailing hyphens on truncation
    fireEvent.click(screen.getByRole('button', { name: 'New custom role' }));
    fireEvent.change(screen.getByLabelText('Role name'), {
      target: { value: '24 Hour Intake Coordinator' },
    });
    expect((screen.getByLabelText('Role identifier') as HTMLInputElement).value).toBe(
      'role-24-hour-intake-coordinator',
    );

    fireEvent.change(screen.getByLabelText('Role identifier'), {
      target: { value: 'bad-slug-' },
    });
    fireEvent.click(screen.getByLabelText(/application:read-assigned/));
    fireEvent.click(screen.getByRole('button', { name: 'Create custom role' }));
    expect(
      screen.getByText(
        /Role identifier must be 3–50 lowercase letters, numbers, or hyphens/,
      ),
    ).toBeTruthy();
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });

  describe('when someone else has changed the role', () => {
    const [mine] = ROLES;
    if (!mine) throw new Error('Expected a role.');
    const theirs: OrganisationRoleView = {
      ...mine,
      name: 'Liaison',
      permissions: ['application:read-assigned', 'meeting:create'],
      revision: 'r2',
    };
    const reply = (body: unknown, status = 200) =>
      vi.mocked(fetch).mockResolvedValueOnce(
        new Response(JSON.stringify(body), {
          status,
          headers: { 'content-type': 'application/json' },
        }),
      );
    const sent = (call: number) =>
      JSON.parse(String(vi.mocked(fetch).mock.calls[call]?.[1]?.body)) as unknown;
    const press = (name: string) => fireEvent.click(screen.getByRole('button', { name }));
    const roleName = () => screen.getByLabelText<HTMLInputElement>('Role name');

    /** Edit the name, save, and be refused. */
    function saveAndBeRefused(roles: OrganisationRoleView[]) {
      const view = render(<CustomRoleEditor roles={ROLES} />);
      press('Edit');
      fireEvent.change(roleName(), { target: { value: 'My name' } });
      reply({ code: 'CONCURRENCY_CONFLICT', error: 'Changed.' }, 409);
      reply({ roles });
      press('Save role changes');
      return view;
    }

    it('keeps the edits, shows what differs, and replaces it only when asked', async () => {
      const { container } = saveAndBeRefused([theirs]);
      const saved = await screen.findByRole('region', { name: 'Saved role' });
      expect(sent(0)).toMatchObject({ name: 'My name', seenRevision: 'r1' });
      expect(roleName().value).toBe('My name');
      expect(saved.textContent).toContain('yours would add: correspondence:send');
      expect(saved.textContent).toContain('yours would remove: meeting:create');
      const results = await axe.run(container, {
        runOnly: { type: 'tag', values: ['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa'] },
      });
      expect(results.violations).toEqual([]);

      reply({ role: { ...mine, revision: 'r3' } });
      press('Replace the saved role with mine');
      expect(await screen.findByText('Updated custom role "My name".')).toBeTruthy();
      expect(sent(2)).toMatchObject({
        permissions: mine.permissions,
        seenRevision: 'r2',
      });
    });

    it('can take the saved role instead', async () => {
      saveAndBeRefused([theirs]);
      await screen.findByRole('region', { name: 'Saved role' });
      press('Discard mine and use this one');
      expect(roleName().value).toBe('Liaison');
      expect(screen.getByLabelText<HTMLInputElement>(/meeting:create/).checked).toBe(
        true,
      );
      expect(screen.queryByRole('region', { name: 'Saved role' })).toBeNull();
      reply({ role: theirs });
      press('Save role changes');
      expect(await screen.findByText('Updated custom role "Liaison".')).toBeTruthy();

      // Cancelling after a discard still refreshes the list, which is out of date.
      cleanup();
      saveAndBeRefused([theirs]);
      await screen.findByRole('region', { name: 'Saved role' });
      press('Discard mine and use this one');
      navigation.refresh.mockClear();
      press('Cancel');
      expect(navigation.refresh).toHaveBeenCalledTimes(1);
      expect(sent(2)).toMatchObject({ seenRevision: 'r2' });
    });

    it('says so when the role has been deleted', async () => {
      saveAndBeRefused([]);
      expect(await screen.findByText('Someone else has deleted this role.')).toBeTruthy();
      expect(roleName().value).toBe('My name');
      navigation.refresh.mockClear();

      // The server refuses a save to a missing role without saying why.
      cleanup();
      render(<CustomRoleEditor roles={ROLES} />);
      press('Edit');
      reply({ code: 'FORBIDDEN' }, 403);
      reply({ roles: [] });
      press('Save role changes');
      expect(await screen.findByText('Someone else has deleted this role.')).toBeTruthy();
      reply({ code: 'FORBIDDEN' }, 403);
      reply({ roles: ROLES });
      press('Save role changes');
      expect(
        await screen.findByText(/Your role does not allow that action/),
      ).toBeTruthy();
    });

    it('says so when the newer role cannot be loaded, and tries again', async () => {
      render(<CustomRoleEditor roles={ROLES} />);
      press('Edit');
      reply({ code: 'CONCURRENCY_CONFLICT' }, 409);
      reply({}, 503);
      press('Save role changes');
      expect(await screen.findByText(/newer role could not be loaded/)).toBeTruthy();
      reply({ code: 'CONCURRENCY_CONFLICT' }, 409);
      reply({ roles: [theirs] });
      press('Save role changes');
      expect(await screen.findByRole('region', { name: 'Saved role' })).toBeTruthy();
      expect(screen.queryByText(/newer role could not be loaded/)).toBeNull();
    });
  });
});
