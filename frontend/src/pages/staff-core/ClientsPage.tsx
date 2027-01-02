import { useEffect, useMemo } from 'react';
import { useSearchParams } from 'react-router-dom';
import { ErrorPanel } from '@/components/errors/error-panel';
import { ForbiddenNotice } from '@/components/errors/forbidden-notice';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import { ClientRegister } from '@/components/teams/client-register';
import { Button } from '@/components/ui/button';
import type { ClientRow } from '@/domains/teams';
import { usePageData } from '@/lib/api';

export interface ClientsPageData {
  clients: ClientRow[];
  search?: string;
  total: number;
  page: number;
  pages: number;
  teams: Array<{ id: string; name: string }>;
  canAssign: boolean;
}

/**
 * Tenant client register.
 *
 * Forwards `q` and `page` query parameters to `/api/page-data/clients`.
 */
export function ClientsPage() {
  const [searchParams] = useSearchParams();
  const q = (searchParams.get('q') ?? '').trim().slice(0, 200);
  const pageParam = searchParams.get('page') ?? '';

  const apiPath = useMemo(() => {
    const params = new URLSearchParams();
    if (q) params.set('q', q);
    if (pageParam) params.set('page', pageParam);
    const qs = params.toString();
    return qs ? `/api/page-data/clients?${qs}` : '/api/page-data/clients';
  }, [q, pageParam]);

  const { data, loading, error, reload } = usePageData<ClientsPageData>(apiPath);

  useEffect(() => {
    document.title = 'Clients — BlakPath';
  }, []);

  if (loading && !data) {
    return <PageSkeleton />;
  }

  if (error) {
    if (error.kind === 'forbidden') {
      return <ForbiddenNotice title="You do not have access to clients" />;
    }

    return (
      <ErrorPanel
        status={error.status > 0 ? `Error ${error.status}` : 'Connection error'}
        title="We could not load clients"
        actions={
          <Button type="button" onClick={reload}>
            Try again
          </Button>
        }
      >
        <p>{error.message}</p>
      </ErrorPanel>
    );
  }

  if (!data) return null;

  return (
    <div className="mx-auto w-full max-w-6xl px-4 py-8 sm:px-6">
      <ClientRegister
        initial={data.clients}
        search={data.search ?? q}
        total={data.total}
        page={data.page}
        pages={data.pages}
        teams={data.teams}
        canAssign={data.canAssign}
      />
    </div>
  );
}

export default ClientsPage;
