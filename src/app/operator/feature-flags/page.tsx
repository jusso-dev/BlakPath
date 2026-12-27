import type { Metadata } from 'next';
import { redirect } from 'next/navigation';
import { OperatorFeatureFlagsAdmin } from '@/components/operator/feature-flags-admin';
import { listOperatorFeatureFlags } from '@/domains/feature-flags';
import { getServerSession } from '@/lib/auth/session';

export const metadata: Metadata = {
  title: 'Operator feature flags',
};

export default async function OperatorFeatureFlagsPage() {
  const session = await getServerSession();
  if (!session) redirect('/sign-in');
  const snapshot = await listOperatorFeatureFlags();

  return (
    <section aria-labelledby="operator-feature-flags-heading">
      <h1
        id="operator-feature-flags-heading"
        className="text-2xl font-semibold tracking-tight"
      >
        Feature flags
      </h1>
      <p className="text-muted-foreground mt-2 text-sm leading-6">
        Manage platform defaults and organisation overrides. Every change requires step-up
        authentication and is recorded on the platform audit chain. External AI tools
        remain organisation opt-in with recorded governance approval and never decide
        Aboriginality.
      </p>
      <div className="mt-6">
        <OperatorFeatureFlagsAdmin initial={snapshot} />
      </div>
    </section>
  );
}
