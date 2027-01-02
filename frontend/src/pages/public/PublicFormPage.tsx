import { useEffect } from 'react';
import { useParams } from 'react-router-dom';
import { PublicFormRenderer } from '@/components/forms/public-form-renderer';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card';
import type { PublicForm } from '@/domains/forms';
import { usePageData } from '@/lib/api';

const PUBLIC_KEY_UNAVAILABLE_MESSAGE =
  "This page can't be shown right now. The organisation's encryption key is unavailable. Contact the organisation.";

export interface PublicFormPageData {
  status?: 'ok' | 'invalid' | 'organisation_unavailable' | 'key_unavailable';
  form?: PublicForm | null;
  message?: string | null;
}

/**
 * Public, tokenised form completion page. Rendered inside `MinimalPublicLayout`.
 *
 * PRODUCT INVARIANT: a form collects information a human provides. It never
 * scores, ranks or determines a person's Aboriginality.
 */
export function PublicFormPage() {
  const { token = '' } = useParams<{ token: string }>();

  const apiPath = token
    ? `/api/page-data/public-forms/${encodeURIComponent(token)}`
    : null;
  const { data, loading, error } = usePageData<PublicFormPageData>(apiPath, {
    skipRedirect: true,
  });

  const formTitle = data?.form?.title;
  useEffect(() => {
    document.title = formTitle ? `${formTitle} · BlakPath` : 'Form · BlakPath';
  }, [formTitle]);

  if (loading) {
    return <PageSkeleton />;
  }

  const isOrgUnavailable =
    data?.status === 'organisation_unavailable' ||
    error?.kind === 'organisation_unavailable';

  if (isOrgUnavailable) {
    return (
      <Card>
        <CardHeader>
          <CardTitle>Organisation unavailable</CardTitle>
        </CardHeader>
        <CardContent>
          <p className="text-muted-foreground text-sm">
            This organisation is unavailable. You cannot use this form right now.
          </p>
        </CardContent>
      </Card>
    );
  }

  const keyMessage =
    data?.status === 'key_unavailable'
      ? (data.message ?? PUBLIC_KEY_UNAVAILABLE_MESSAGE)
      : error?.kind === 'key_unavailable'
        ? PUBLIC_KEY_UNAVAILABLE_MESSAGE
        : null;

  if (keyMessage) {
    return (
      <Card>
        <CardHeader>
          <CardTitle>This form is unavailable</CardTitle>
        </CardHeader>
        <CardContent>
          <p className="text-muted-foreground text-sm">{keyMessage}</p>
        </CardContent>
      </Card>
    );
  }

  const form = data?.status === 'invalid' || error ? null : (data?.form ?? null);

  if (!form) {
    return (
      <Card>
        <CardHeader>
          <CardTitle>This link is no longer valid</CardTitle>
        </CardHeader>
        <CardContent>
          <p className="text-muted-foreground text-sm">
            This form link is invalid or has expired. If you were expecting to fill in a
            form, please ask the person who sent it to share a new link.
          </p>
        </CardContent>
      </Card>
    );
  }

  return <PublicFormRenderer token={token} form={form} />;
}

export default PublicFormPage;
