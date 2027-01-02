import { useEffect } from 'react';
import { ErrorPanel } from '@/components/errors/error-panel';
import { OperatorFeatureFlagsAdmin } from '@/components/operator/feature-flags-admin';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import { Button } from '@/components/ui/button';
import type { OperatorFeatureFlagsSnapshot } from '@/domains/feature-flags/service';
import { usePageData } from '@/lib/api';

export function OperatorFeatureFlagsPage() {
  useEffect(() => {
    document.title = 'Operator feature flags · BlakPath';
  }, []);

  const { data, loading, error, reload } = usePageData<OperatorFeatureFlagsSnapshot>(
    '/api/page-data/operator/feature-flags',
    { returnTo: '/operator/feature-flags' },
  );

  if (loading) {
    return <PageSkeleton />;
  }

  if (error || !data) {
    return (
      <ErrorPanel
        status={error && error.status > 0 ? `Error ${error.status}` : 'Connection error'}
        title="We could not load feature flags"
        actions={
          <Button type="button" onClick={reload}>
            Try again
          </Button>
        }
      >
        <p>{error?.message ?? 'Feature flags could not be loaded.'}</p>
      </ErrorPanel>
    );
  }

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
        <OperatorFeatureFlagsAdmin initial={data} />
      </div>
    </section>
  );
}

export default OperatorFeatureFlagsPage;
