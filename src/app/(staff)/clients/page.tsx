import { ForbiddenNotice } from '@/components/errors/forbidden-notice';
import { ClientRegister } from '@/components/teams/client-register';
import { listClients, listTeamOptions, type ClientPage } from '@/domains/teams';
import { handlePageError } from '@/lib/http/page-errors';
import { withRequestTenant } from '@/lib/http/tenant-route';

function first(value: string | string[] | undefined): string {
  return (Array.isArray(value) ? value[0] : value) ?? '';
}

export default async function ClientsPage({
  searchParams,
}: {
  searchParams: Promise<Record<string, string | string[] | undefined>>;
}) {
  const params = await searchParams;
  const q = first(params.q).trim().slice(0, 200);
  let found: ClientPage | null = null;
  let teams: Array<{ id: string; name: string }> = [];
  let canAssign = false;
  try {
    const loaded = await withRequestTenant(async (ctx) => {
      const rows = await listClients({ q, page: first(params.page) || 1 });
      const mayAssign = ctx.permissions.has('client:assign-team');
      const teamRows = mayAssign ? await listTeamOptions() : [];
      return { rows, mayAssign, teamRows };
    });
    found = loaded.rows;
    canAssign = loaded.mayAssign;
    teams = loaded.teamRows;
  } catch (error) {
    await handlePageError(error);
    found = null;
  }
  if (!found) {
    return <ForbiddenNotice title="You do not have access to clients" />;
  }
  return (
    <div className="mx-auto w-full max-w-6xl px-4 py-8 sm:px-6">
      <ClientRegister
        initial={found.clients}
        search={q}
        total={found.total}
        page={found.page}
        pages={found.pages}
        teams={teams}
        canAssign={canAssign}
      />
    </div>
  );
}
