// @vitest-environment jsdom
import axe from 'axe-core';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { NotificationBell } from '@/components/notifications/notification-bell';
import { noticeHref } from '@/domains/notifications/links';

const notice = (id: string, title: string, href: string | null) => ({
  id,
  type: 'workflow.assigned',
  title,
  body: null,
  href,
  readAt: null,
  createdAt: '2026-12-28T00:00:00.000Z',
});

beforeEach(() => {
  vi.stubGlobal('fetch', vi.fn());
  vi.mocked(fetch).mockImplementation(async (_url, init) =>
    Response.json(
      init?.method === 'PATCH'
        ? { marked: 1 }
        : {
            notifications: [
              notice('n-1', 'A case was assigned to you', '/applications/case-1'),
              notice('n-2', 'An upload could not be accepted', null),
            ],
            unreadCount: 2,
          },
    ),
  );
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('notices', () => {
  it('opens the page a notice is about, marks it read and closes the panel', async () => {
    const { container } = render(<NotificationBell />);
    fireEvent.click(await screen.findByRole('button', { name: /2 unread/ }));
    const link = await screen.findByRole('link', { name: 'A case was assigned to you' });
    expect(link.getAttribute('href')).toBe('/applications/case-1');
    expect(screen.queryByRole('link', { name: /upload could not/ })).toBeNull();
    const { violations } = await axe.run(container, {
      runOnly: { type: 'tag', values: ['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa'] },
    });
    expect(violations).toEqual([]);

    // jsdom cannot follow a link, so stop there once the page has handled it.
    link.addEventListener('click', (event) => event.preventDefault());
    fireEvent.click(link);
    await waitFor(() =>
      expect(fetch).toHaveBeenCalledWith(
        '/api/notifications',
        expect.objectContaining({ method: 'PATCH', body: JSON.stringify({ id: 'n-1' }) }),
      ),
    );
    expect(screen.queryByRole('region', { name: 'Notifications' })).toBeNull();
    expect(await screen.findByRole('button', { name: /1 unread/ })).toBeTruthy();
  });

  it.each([
    ['application', '/applications/r'],
    ['evidence', '/applications/case#evidence-heading'],
    ['evidence_request', '/applications/case#evidence-heading'],
    ['decision', '/applications/case#committee-heading'],
    ['meeting', '/meetings/r'],
    ['calendar_event', '/meetings'],
    ['task', '/board'],
    ['break_glass_request', '/settings/break-glass'],
    ['organisation_key', '/settings/encryption-keys'],
    ['something_else', null],
  ])('sends a notice about %s to %s', (resourceType, href) => {
    expect(noticeHref({ resourceType, resourceId: 'r', applicationId: 'case' })).toBe(
      href,
    );
  });

  it('has no link when the record is gone', () => {
    expect(
      noticeHref({ resourceType: 'decision', resourceId: 'r', applicationId: null }),
    ).toBeNull();
  });
});
