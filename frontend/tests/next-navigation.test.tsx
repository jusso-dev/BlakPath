import { act, fireEvent, render, screen } from '@testing-library/react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { describe, expect, it, vi } from 'vitest';
import {
  PageRefreshProvider,
  RedirectError,
  redirect,
  useParams,
  usePathname,
  useRegisterPageRefresh,
  useRouter,
  useSearchParams,
} from '@/lib/next-navigation';

function Probe({ onReload }: { onReload: () => void }) {
  const router = useRouter();
  const pathname = usePathname();
  const searchParams = useSearchParams();
  const params = useParams<{ id: string }>();

  useRegisterPageRefresh(onReload);

  return (
    <div>
      <p data-testid="pathname">{pathname}</p>
      <p data-testid="query">{searchParams.get('tab') ?? ''}</p>
      <p data-testid="param">{params.id ?? ''}</p>
      <button type="button" onClick={() => router.refresh()}>
        Refresh
      </button>
      <button type="button" onClick={() => router.push('/cases/99?tab=votes')}>
        Go next
      </button>
      <button type="button" onClick={() => router.replace('/cases/42?tab=notes')}>
        Replace route
      </button>
    </div>
  );
}

describe('next/navigation shim', () => {
  it('exposes pathname, searchParams, params, and triggers PageRefreshContext callbacks on router.refresh()', () => {
    const outerRefresh = vi.fn();
    const innerRefresh = vi.fn();

    render(
      <MemoryRouter initialEntries={['/cases/12?tab=overview']}>
        <PageRefreshProvider onRefresh={outerRefresh}>
          <PageRefreshProvider>
            <Routes>
              <Route path="/cases/:id" element={<Probe onReload={innerRefresh} />} />
            </Routes>
          </PageRefreshProvider>
        </PageRefreshProvider>
      </MemoryRouter>,
    );

    expect(screen.getByTestId('pathname')).toHaveTextContent('/cases/12');
    expect(screen.getByTestId('query')).toHaveTextContent('overview');
    expect(screen.getByTestId('param')).toHaveTextContent('12');

    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }));
    expect(innerRefresh).toHaveBeenCalledTimes(1);
    expect(outerRefresh).toHaveBeenCalledTimes(1);

    act(() => {
      fireEvent.click(screen.getByRole('button', { name: 'Go next' }));
    });
    expect(screen.getByTestId('pathname')).toHaveTextContent('/cases/99');
    expect(screen.getByTestId('query')).toHaveTextContent('votes');
    expect(screen.getByTestId('param')).toHaveTextContent('99');

    act(() => {
      fireEvent.click(screen.getByRole('button', { name: 'Replace route' }));
    });
    expect(screen.getByTestId('pathname')).toHaveTextContent('/cases/42');
    expect(screen.getByTestId('query')).toHaveTextContent('notes');
  });

  it('throws RedirectError from redirect()', () => {
    expect(() => redirect('/sign-in')).toThrow(RedirectError);
  });
});
