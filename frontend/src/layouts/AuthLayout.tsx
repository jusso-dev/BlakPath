import { Outlet } from 'react-router-dom';
import { PageRefreshProvider } from '@/lib/next-navigation';

/**
 * Minimal, centred, accessible shell for sign-in, password reset, and
 * verification flows. The `<main>` landmark is the skip-link target.
 */
export function AuthLayout() {
  return (
    <PageRefreshProvider>
      <div className="bg-surface-muted flex min-h-dvh flex-col items-center justify-center px-4 py-12">
        <main
          id="main-content"
          tabIndex={-1}
          className="border-border bg-surface w-full max-w-md rounded-xl border p-6 shadow-md sm:p-8"
        >
          <h1 className="text-xl font-semibold tracking-tight">
            <span className="text-primary">Blak</span>Path
          </h1>
          <Outlet />
        </main>
      </div>
    </PageRefreshProvider>
  );
}

export default AuthLayout;
