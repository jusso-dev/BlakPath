import { render, screen } from '@testing-library/react';
import { createRef } from 'react';
import { MemoryRouter } from 'react-router-dom';
import { describe, expect, it } from 'vitest';
import Link, { resolveHref } from '@/lib/next-link';

describe('next/link shim', () => {
  it('resolves string and object hrefs with query and hash', () => {
    expect(resolveHref('/applications')).toBe('/applications');
    expect(
      resolveHref({
        pathname: '/applications',
        query: { status: 'in_review', tag: ['a', 'b'], ignored: undefined, nil: null },
        hash: 'summary',
      }),
    ).toBe('/applications?status=in_review&tag=a&tag=b#summary');
    expect(resolveHref({ pathname: '/audit', query: '?denials=1', hash: '#top' })).toBe(
      '/audit?denials=1#top',
    );
  });

  it('renders an internal RouterLink and strips Next-only props', () => {
    const ref = createRef<HTMLAnchorElement>();
    render(
      <MemoryRouter>
        <Link
          ref={ref}
          href={{ pathname: '/dashboard', query: { tab: 'work' } }}
          prefetch={false}
          shallow
          scroll={false}
          locale={false}
        >
          Dashboard
        </Link>
      </MemoryRouter>,
    );

    const anchor = screen.getByRole('link', { name: 'Dashboard' });
    expect(anchor).toHaveAttribute('href', '/dashboard?tab=work');
    expect(anchor).not.toHaveAttribute('prefetch');
    expect(anchor).not.toHaveAttribute('shallow');
    expect(anchor).not.toHaveAttribute('scroll');
    expect(anchor).not.toHaveAttribute('locale');
    expect(ref.current).toBe(anchor);
  });

  it('falls back to a plain anchor for external and /api download URLs', () => {
    render(
      <MemoryRouter>
        <Link href="/api/audit/export?denials=1" prefetch={false}>
          Export CSV
        </Link>
        <Link href="https://example.org/docs">External docs</Link>
      </MemoryRouter>,
    );

    expect(screen.getByRole('link', { name: 'Export CSV' })).toHaveAttribute(
      'href',
      '/api/audit/export?denials=1',
    );
    expect(screen.getByRole('link', { name: 'External docs' })).toHaveAttribute(
      'href',
      'https://example.org/docs',
    );
  });
});
