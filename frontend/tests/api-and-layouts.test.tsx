import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  ApplicantLayout,
  AuthLayout,
  KeyCustodyLayout,
  MinimalPublicLayout,
  OperatorLayout,
  PublicLayout,
  StaffLayout,
} from '@/layouts';
import { ApiError, fetchPageData, usePageData } from '@/lib/api';
import { PageRefreshProvider, useRouter } from '@/lib/next-navigation';

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe('api.ts fetchPageData & usePageData', () => {
  it('classifies 401, 403 STAFF_MFA_REQUIRED, 423/503 key unavailable, and 428 step-up', async () => {
    vi.spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(jsonResponse({ error: 'Unauthenticated' }, 401))
      .mockResolvedValueOnce(jsonResponse({ code: 'STAFF_MFA_REQUIRED' }, 403))
      .mockResolvedValueOnce(
        jsonResponse({ code: 'TENANT_KEY_UNAVAILABLE', keyStatus: 'disabled' }, 423),
      )
      .mockResolvedValueOnce(jsonResponse({ code: 'STEP_UP_REQUIRED' }, 428));

    await expect(fetchPageData('/api/page-data/test')).rejects.toMatchObject({
      kind: 'unauthorized',
      status: 401,
    } satisfies Partial<ApiError>);

    await expect(fetchPageData('/api/page-data/test')).rejects.toMatchObject({
      kind: 'mfa_required',
      status: 403,
      code: 'STAFF_MFA_REQUIRED',
    } satisfies Partial<ApiError>);

    await expect(fetchPageData('/api/page-data/test')).rejects.toMatchObject({
      kind: 'key_unavailable',
      status: 423,
    } satisfies Partial<ApiError>);

    await expect(fetchPageData('/api/page-data/test')).rejects.toMatchObject({
      kind: 'step_up_required',
      status: 428,
    } satisfies Partial<ApiError>);
  });

  it('re-fetches live data automatically when a child calls router.refresh()', async () => {
    const fetchMock = vi
      .spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(jsonResponse({ count: 1 }))
      .mockResolvedValueOnce(jsonResponse({ count: 2 }));

    function Page() {
      const { data, loading } = usePageData<{ count: number }>('/api/page-data/counter');
      const router = useRouter();
      if (loading) return <p>Loading</p>;
      return (
        <div>
          <p data-testid="count">{data?.count}</p>
          <button type="button" onClick={() => router.refresh()}>
            Reload
          </button>
        </div>
      );
    }

    render(
      <MemoryRouter>
        <PageRefreshProvider>
          <Page />
        </PageRefreshProvider>
      </MemoryRouter>,
    );

    await waitFor(() => expect(screen.getByTestId('count')).toHaveTextContent('1'));
    fireEvent.click(screen.getByRole('button', { name: 'Reload' }));
    await waitFor(() => expect(screen.getByTestId('count')).toHaveTextContent('2'));
    expect(fetchMock).toHaveBeenCalledTimes(2);
  });
});

describe('Layout wrappers', () => {
  it('renders PublicLayout, AuthLayout, and MinimalPublicLayout with main landmark', () => {
    const { unmount } = render(
      <MemoryRouter initialEntries={['/']}>
        <Routes>
          <Route element={<PublicLayout />}>
            <Route path="/" element={<p>Public body</p>} />
          </Route>
        </Routes>
      </MemoryRouter>,
    );
    expect(screen.getByRole('main')).toHaveAttribute('id', 'main-content');
    expect(screen.getByText('Public body')).toBeInTheDocument();
    unmount();

    const { unmount: unmountAuth } = render(
      <MemoryRouter initialEntries={['/sign-in']}>
        <Routes>
          <Route element={<AuthLayout />}>
            <Route path="/sign-in" element={<p>Auth form</p>} />
          </Route>
        </Routes>
      </MemoryRouter>,
    );
    expect(screen.getByRole('heading', { level: 1 })).toHaveTextContent('BlakPath');
    expect(screen.getByText('Auth form')).toBeInTheDocument();
    unmountAuth();

    render(
      <MemoryRouter initialEntries={['/form/abc']}>
        <Routes>
          <Route element={<MinimalPublicLayout />}>
            <Route path="/form/:token" element={<p>Public form</p>} />
          </Route>
        </Routes>
      </MemoryRouter>,
    );
    expect(screen.getByText('Public form')).toBeInTheDocument();
    expect(screen.queryByRole('navigation')).toBeNull();
  });

  it('renders ApplicantLayout with "Your application" nav and no Primary navigation', async () => {
    vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      jsonResponse({
        activeOrganisationId: 'org-1',
        organisations: [{ organisationId: 'org-1', organisationName: 'Demo Corp' }],
      }),
    );

    render(
      <MemoryRouter initialEntries={['/portal']}>
        <Routes>
          <Route element={<ApplicantLayout />}>
            <Route path="/portal" element={<p>Portal content</p>} />
          </Route>
        </Routes>
      </MemoryRouter>,
    );

    await waitFor(() => expect(screen.getByText('Portal content')).toBeInTheDocument());
    expect(
      screen.getByRole('navigation', { name: 'Your application' }),
    ).toBeInTheDocument();
    expect(screen.queryByRole('navigation', { name: 'Primary navigation' })).toBeNull();
  });

  it('enforces key lock in StaffLayout but allows KeyCustodyLayout through', async () => {
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url =
        typeof input === 'string' ? input : input instanceof URL ? input.href : input.url;
      if (url.includes('/api/page-data/shell/staff')) {
        return jsonResponse({
          activeOrganisationId: 'org-1',
          organisations: [
            { organisationId: 'org-1', organisationName: 'Demo Corp', slug: 'demo' },
          ],
          tools: [],
          locked: 'disabled',
          idleTimeoutMinutes: 30,
        });
      }
      if (url.includes('/api/page-data/shell/key-custody')) {
        return jsonResponse({
          activeOrganisationId: 'org-1',
          organisations: [
            { organisationId: 'org-1', organisationName: 'Demo Corp', slug: 'demo' },
          ],
          tools: [],
          idleTimeoutMinutes: 30,
        });
      }
      return jsonResponse({ unreadCount: 0, items: [] });
    });

    const { unmount } = render(
      <MemoryRouter initialEntries={['/dashboard']}>
        <Routes>
          <Route element={<StaffLayout />}>
            <Route path="/dashboard" element={<p>Secret staff page</p>} />
          </Route>
        </Routes>
      </MemoryRouter>,
    );

    await waitFor(() =>
      expect(screen.queryByText('Secret staff page')).not.toBeInTheDocument(),
    );
    await waitFor(() =>
      expect(screen.getByRole('link', { name: /encryption key/i })).toBeInTheDocument(),
    );
    unmount();

    render(
      <MemoryRouter initialEntries={['/settings/encryption-keys']}>
        <Routes>
          <Route element={<KeyCustodyLayout />}>
            <Route path="/settings/encryption-keys" element={<p>Key custody screen</p>} />
          </Route>
        </Routes>
      </MemoryRouter>,
    );

    await waitFor(() =>
      expect(screen.getByText('Key custody screen')).toBeInTheDocument(),
    );
  });

  it('renders OperatorLayout navigation and redirects on STAFF_MFA_REQUIRED', async () => {
    vi.spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(jsonResponse({ ok: true }))
      .mockResolvedValueOnce(jsonResponse({ code: 'STAFF_MFA_REQUIRED' }, 403));

    const { unmount } = render(
      <MemoryRouter initialEntries={['/operator/break-glass']}>
        <Routes>
          <Route element={<OperatorLayout />}>
            <Route path="/operator/break-glass" element={<p>Operator console</p>} />
          </Route>
        </Routes>
      </MemoryRouter>,
    );

    await waitFor(() => expect(screen.getByText('Operator console')).toBeInTheDocument());
    expect(
      screen.getByRole('navigation', { name: 'Operator navigation' }),
    ).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Feature flags' })).toHaveAttribute(
      'href',
      '/operator/feature-flags',
    );
    unmount();

    render(
      <MemoryRouter initialEntries={['/operator/break-glass']}>
        <Routes>
          <Route element={<OperatorLayout />}>
            <Route path="/operator/break-glass" element={<p>Operator console</p>} />
          </Route>
          <Route path="/mfa/enrol" element={<p>MFA enrolment screen</p>} />
        </Routes>
      </MemoryRouter>,
    );

    await waitFor(() =>
      expect(screen.getByText('MFA enrolment screen')).toBeInTheDocument(),
    );
  });
});
