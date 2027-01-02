import { Outlet } from 'react-router-dom';
import { PageRefreshProvider } from '@/lib/next-navigation';

/**
 * Minimal tokenised public shell for `/form/:token` and `/c/:token`.
 *
 * A recipient arrives holding only a secret link and no session. There is no
 * navigation into staff or account pages — only the BlakPath wordmark and the
 * `<main>` landmark.
 */
export function MinimalPublicLayout() {
  return (
    <PageRefreshProvider>
      <div className="bg-muted flex min-h-dvh flex-col">
        <header className="border-border bg-surface border-b">
          <div className="mx-auto flex max-w-2xl items-center px-4 py-4 sm:px-6">
            <span className="text-foreground text-lg font-semibold tracking-tight">
              <span className="text-primary">Blak</span>Path
            </span>
          </div>
        </header>

        <main
          id="main-content"
          tabIndex={-1}
          className="mx-auto w-full max-w-2xl flex-1 px-4 py-8 sm:px-6 sm:py-12"
        >
          <Outlet />
        </main>
      </div>
    </PageRefreshProvider>
  );
}

export default MinimalPublicLayout;
