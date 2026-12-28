import type { Metadata } from 'next';
import {
  RepresentativesPanel,
  type RepresentativeItem,
} from '@/components/staff-tools/representatives-panel';
import {
  StaffToolFrame,
  ToolUnavailable,
} from '@/components/staff-tools/staff-tool-frame';
import { listConsentPeople } from '@/domains/consent';
import { listRepresentativeAuthorisations } from '@/domains/representatives';
import { loadToolPage } from '@/lib/staff/load-tool-page';

export const metadata: Metadata = { title: 'Representatives — BlakPath' };

const description =
  'Record that a person may act for someone else. Each authorisation stays pending until you activate it, and that needs a live consent grant. This is a record only: it does not let the representative open the person’s case in BlakPath.';

export default async function RepresentativesPage() {
  const loaded = await loadToolPage('/representatives', async () => {
    const [rows, people] = await Promise.all([
      listRepresentativeAuthorisations(),
      listConsentPeople(),
    ]);
    const items: RepresentativeItem[] = rows.map((row) => ({
      id: row.id,
      subjectName: row.subjectName,
      representativeName: row.representativeName,
      purpose: row.purpose,
      status: row.status,
      expiresAt: row.expiresAt?.toISOString() ?? null,
    }));
    return { items, people: people.accounts };
  });

  return (
    <StaffToolFrame title="Representatives" description={description}>
      {loaded.kind === 'ready' ? (
        <RepresentativesPanel items={loaded.data.items} people={loaded.data.people} />
      ) : (
        <ToolUnavailable kind={loaded.kind} />
      )}
    </StaffToolFrame>
  );
}
