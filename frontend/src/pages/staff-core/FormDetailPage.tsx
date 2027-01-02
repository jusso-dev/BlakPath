import { useEffect } from 'react';
import { Link, useParams } from 'react-router-dom';
import { ErrorPanel } from '@/components/errors/error-panel';
import { ForbiddenNotice } from '@/components/errors/forbidden-notice';
import { FormBuilder } from '@/components/forms/form-builder';
import {
  FormInvitations,
  type InvitationListItem,
} from '@/components/forms/form-invitations';
import { FormResponseActions } from '@/components/forms/form-response-actions';
import { FormStatusControls } from '@/components/forms/form-status-controls';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import { Button } from '@/components/ui/button';
import { usePageData } from '@/lib/api';
import { formatAnswerValue, parseFieldsJson, type FormField } from '@/lib/forms/fields';

/**
 * Form editor.
 *
 * Loads a form together with its invitations and responses from
 * `/api/page-data/forms/:id`, then renders the builder, publish/close controls,
 * invitation manager, and plain list of submitted responses.
 *
 * PRODUCT INVARIANT: a form collects information a human provides. It never
 * scores, ranks or determines a person's Aboriginality — responses shown here
 * are simply the answers a recipient gave.
 */

export interface FormDetailRecord {
  id: string;
  title: string;
  description: string | null;
  status: string;
  fields: unknown;
  revision?: string;
  updatedAt?: string;
}

export interface FormDetailResponseItem {
  id: string;
  respondentName: string | null;
  respondentEmail: string | null;
  submittedAt: string;
  answers: unknown;
  applicationId: string | null;
}

export interface FormDetailPageData {
  form: FormDetailRecord;
  revision?: string;
  invitations: InvitationListItem[];
  responses: FormDetailResponseItem[];
}

/** Render one response's answers as readable label: value lines. */
function answerEntries(
  fields: FormField[],
  answers: unknown,
): Array<{ key: string; label: string; value: string }> {
  if (answers === null || typeof answers !== 'object') return [];
  const byKey = new Map(fields.map((field) => [field.key, field]));
  return Object.entries(answers as Record<string, unknown>).map(([key, value]) => {
    const field = byKey.get(key);
    return {
      key,
      label: field?.label ?? key,
      value: formatAnswerValue(value, field?.type),
    };
  });
}

function FormUnavailable() {
  return (
    <ForbiddenNotice title="Form unavailable" backHref="/forms" backLabel="Back to forms">
      <p>
        This form does not exist, is outside your organisation, or your role does not
        allow you to manage it.
      </p>
    </ForbiddenNotice>
  );
}

export function FormDetailPage() {
  const { id } = useParams<{ id: string }>();
  const apiPath = id ? `/api/page-data/forms/${encodeURIComponent(id)}` : null;
  const { data, loading, error, reload } = usePageData<FormDetailPageData>(apiPath);

  useEffect(() => {
    document.title = data?.form?.title
      ? `${data.form.title} — Forms — BlakPath`
      : 'Form — BlakPath';
  }, [data?.form?.title]);

  if (!id) {
    return <FormUnavailable />;
  }

  if (loading && (!data || data.form.id !== id)) {
    return <PageSkeleton label="Loading the form editor…" variant="detail" />;
  }

  if (error) {
    if (error.kind === 'forbidden' || error.kind === 'not_found') {
      return <FormUnavailable />;
    }

    return (
      <ErrorPanel
        status={error.status > 0 ? `Error ${error.status}` : 'Connection error'}
        title="We could not load this form"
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

  if (!data) {
    return <FormUnavailable />;
  }

  const { form, invitations, responses } = data;
  const fields = parseFieldsJson(form.fields);
  const revision = data.revision ?? form.revision ?? form.updatedAt ?? '';

  return (
    <div className="mx-auto w-full max-w-4xl px-4 py-8 sm:px-6">
      <div className="mb-6 flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-col gap-1">
          <Link to="/forms" className="text-muted-foreground text-xs underline">
            Back to forms
          </Link>
          <h1 className="text-2xl font-semibold tracking-tight">{form.title}</h1>
        </div>
        <FormStatusControls formId={form.id} status={form.status} />
      </div>

      <div className="flex flex-col gap-10">
        <section aria-label="Form builder">
          <FormBuilder
            formId={form.id}
            revision={revision}
            initialTitle={form.title}
            initialDescription={form.description}
            initialFields={fields}
          />
        </section>

        <section aria-label="Invitations" className="flex flex-col gap-3">
          <h2 className="text-xl font-semibold tracking-tight">Invitations</h2>
          <FormInvitations formId={form.id} initialInvitations={invitations} />
        </section>

        <section aria-label="Responses" className="flex flex-col gap-3">
          <h2 className="text-xl font-semibold tracking-tight">
            Responses ({responses.length})
          </h2>
          {responses.length === 0 ? (
            <p className="text-muted-foreground text-sm">No responses yet.</p>
          ) : (
            <ul className="flex flex-col gap-3">
              {responses.map((response) => (
                <li
                  key={response.id}
                  className="border-border bg-surface flex flex-col gap-2 rounded-md border p-4"
                >
                  <div className="text-muted-foreground flex flex-wrap gap-2 text-xs">
                    <span>
                      {response.respondentName ?? response.respondentEmail ?? 'Anonymous'}
                    </span>
                    <span>·</span>
                    <span>{new Date(response.submittedAt).toLocaleString()}</span>
                  </div>
                  <dl className="grid gap-1 text-sm sm:grid-cols-[max-content_1fr] sm:gap-x-4">
                    {answerEntries(fields, response.answers).map((entry) => (
                      <div key={entry.key} className="contents">
                        <dt className="text-muted-foreground font-medium">
                          {entry.label}
                        </dt>
                        <dd className="text-foreground">{entry.value}</dd>
                      </div>
                    ))}
                  </dl>
                  <FormResponseActions
                    formId={form.id}
                    responseId={response.id}
                    applicationId={response.applicationId}
                  />
                </li>
              ))}
            </ul>
          )}
        </section>
      </div>
    </div>
  );
}

export default FormDetailPage;
