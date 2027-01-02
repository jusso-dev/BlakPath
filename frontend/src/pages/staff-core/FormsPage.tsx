import { useEffect } from 'react';
import { Link } from 'react-router-dom';
import { ErrorPanel } from '@/components/errors/error-panel';
import { ForbiddenNotice } from '@/components/errors/forbidden-notice';
import { NewFormButton } from '@/components/forms/new-form-button';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import { Button } from '@/components/ui/button';
import { usePageData } from '@/lib/api';

/**
 * Forms list.
 *
 * Loads the tenant's forms from `/api/page-data/forms` and lists them with a
 * link to each editor and a "Create a form" control.
 *
 * PRODUCT INVARIANT: forms only collect information a human provides. They never
 * determine a person's Aboriginality.
 */

export interface FormListItem {
  id: string;
  title: string;
  description: string | null;
  status: string;
}

export interface FormsPageData {
  forms: FormListItem[];
}

const STATUS_LABELS: Record<string, string> = {
  draft: 'Draft',
  published: 'Published',
  closed: 'Closed',
};

export function FormsPage() {
  const { data, loading, error, reload } =
    usePageData<FormsPageData>('/api/page-data/forms');

  useEffect(() => {
    document.title = 'Forms — BlakPath';
  }, []);

  if (loading && !data) {
    return <PageSkeleton />;
  }

  if (error) {
    if (error.kind === 'forbidden') {
      return <ForbiddenNotice title="You do not have access to forms" />;
    }

    return (
      <ErrorPanel
        status={error.status > 0 ? `Error ${error.status}` : 'Connection error'}
        title="We could not load forms"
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

  const { forms } = data;

  return (
    <div className="mx-auto w-full max-w-4xl px-4 py-8 sm:px-6">
      <div className="mb-6 flex flex-wrap items-center justify-between gap-3">
        <h1 className="text-2xl font-semibold tracking-tight">Forms</h1>
        {forms.length === 0 ? null : <NewFormButton />}
      </div>

      {forms.length === 0 ? (
        <section className="border-border bg-surface max-w-xl rounded-lg border p-5">
          <h2 className="text-lg font-semibold">Create your first form</h2>
          <p className="text-muted-foreground mt-1 text-sm">
            Forms help you collect the information you need from people, in a clear and
            consistent way.
          </p>
          <div className="mt-4">
            <NewFormButton />
          </div>
        </section>
      ) : (
        <ul className="flex flex-col gap-2">
          {forms.map((form) => (
            <li key={form.id}>
              <Link
                to={`/forms/${form.id}`}
                className="border-border bg-surface hover:bg-surface-muted focus-visible:ring-ring focus-visible:ring-offset-background flex items-center justify-between gap-3 rounded-md border p-4 transition-colors focus-visible:ring-2 focus-visible:ring-offset-2 focus-visible:outline-none"
              >
                <div className="flex flex-col gap-0.5">
                  <span className="text-foreground text-sm font-medium">
                    {form.title}
                  </span>
                  {form.description ? (
                    <span className="text-muted-foreground line-clamp-1 text-xs">
                      {form.description}
                    </span>
                  ) : null}
                </div>
                <span className="text-muted-foreground text-xs">
                  {STATUS_LABELS[form.status] ?? form.status}
                </span>
              </Link>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

export default FormsPage;
