import { useEffect } from 'react';
import {
  OperatorBreakGlass,
  type OperatorGrantItem,
} from '@/components/break-glass/operator-break-glass';
import { ErrorPanel } from '@/components/errors/error-panel';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import { Button } from '@/components/ui/button';
import { usePageData } from '@/lib/api';

export interface OperatorBreakGlassPageData {
  items: OperatorGrantItem[];
}

export function OperatorBreakGlassPage() {
  useEffect(() => {
    document.title = 'Operator break-glass · BlakPath';
  }, []);

  const { data, loading, error, reload } = usePageData<OperatorBreakGlassPageData>(
    '/api/page-data/operator/break-glass',
    { returnTo: '/operator/break-glass' },
  );

  if (loading) {
    return <PageSkeleton />;
  }

  if (error || !data) {
    return (
      <ErrorPanel
        status={error && error.status > 0 ? `Error ${error.status}` : 'Connection error'}
        title="We could not load emergency access"
        actions={
          <Button type="button" onClick={reload}>
            Try again
          </Button>
        }
      >
        <p>{error?.message ?? 'Emergency access data could not be loaded.'}</p>
      </ErrorPanel>
    );
  }

  return (
    <section aria-labelledby="operator-break-glass-heading">
      <h1
        id="operator-break-glass-heading"
        className="text-2xl font-semibold tracking-tight"
      >
        Emergency access
      </h1>
      <p className="text-muted-foreground mt-2 text-sm leading-6">
        Request read-only access for a support case. The organisation must approve it
        before you can activate it. Access ends at expiry and does not decide
        Aboriginality.
      </p>
      <div className="mt-6">
        <OperatorBreakGlass initialItems={data.items} />
      </div>
    </section>
  );
}

export default OperatorBreakGlassPage;
