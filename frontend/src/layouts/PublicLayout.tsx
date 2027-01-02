import { Outlet } from 'react-router-dom';
import { SiteFooter } from '@/components/site-footer';
import { SiteHeader } from '@/components/site-header';
import { PageRefreshProvider } from '@/lib/next-navigation';

/**
 * Public shell: header navigation and footer wrap public marketing and
 * self-service pages. The `<main>` landmark is the skip-link target.
 */
export function PublicLayout() {
  return (
    <PageRefreshProvider>
      <div className="flex min-h-dvh flex-col">
        <SiteHeader />
        <main id="main-content" tabIndex={-1} className="flex-1">
          <Outlet />
        </main>
        <SiteFooter />
      </div>
    </PageRefreshProvider>
  );
}

export default PublicLayout;
