// @vitest-environment jsdom
import axe from 'axe-core';
import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { SendApplication } from '@/components/portal/send-application';

const navigation = vi.hoisted(() => ({ refresh: vi.fn() }));
vi.mock('next/navigation', () => ({ useRouter: () => navigation }));

beforeEach(() => {
  navigation.refresh.mockClear();
  vi.stubGlobal('fetch', vi.fn());
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});
const send = () =>
  fireEvent.click(screen.getByRole('button', { name: 'Send to the organisation' }));

describe('sending an application', () => {
  it('sends it, then says so even after the page refreshes', async () => {
    const { container, rerender } = render(
      <SendApplication applicationId="app-1" canSend />,
    );
    const { violations } = await axe.run(container, {
      runOnly: { type: 'tag', values: ['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa'] },
    });
    expect(violations).toEqual([]);
    vi.mocked(fetch).mockResolvedValueOnce(Response.json({ application: {} }));
    send();
    const sent = await screen.findByRole('status');
    expect(vi.mocked(fetch).mock.calls[0]?.[0]).toBe('/api/applications/app-1');
    expect(JSON.parse(String(vi.mocked(fetch).mock.calls[0]?.[1]?.body))).toEqual({
      operation: 'transition',
      action: 'submit',
    });
    expect(navigation.refresh).toHaveBeenCalledTimes(1);
    rerender(<SendApplication applicationId="app-1" canSend={false} />);
    expect(screen.getByRole('status').textContent).toBe(sent.textContent);
    expect(document.activeElement?.contains(sent)).toBe(true);
  });

  it('keeps the button when it could not be sent, and is hidden once sent before', async () => {
    const { container, unmount } = render(
      <SendApplication applicationId="app-1" canSend />,
    );
    vi.mocked(fetch).mockResolvedValueOnce(Response.json({}, { status: 409 }));
    send();
    expect((await screen.findByRole('alert')).textContent).toMatch(/was not sent/);
    expect(container.querySelector('button')).toBeTruthy();
    unmount();
    const later = render(<SendApplication applicationId="app-1" canSend={false} />);
    expect(later.container.innerHTML).toBe('');
  });
});
