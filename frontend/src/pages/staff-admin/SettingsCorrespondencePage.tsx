import { useEffect } from 'react';
import { Link } from 'react-router-dom';
import {
  TemplateEditor as CorrespondenceTemplateEditor,
  type TemplateEditorItem,
} from '@/components/correspondence/template-editor';
import { ForbiddenNotice } from '@/components/errors/forbidden-notice';
import { ServerErrorView } from '@/components/errors/server-error-view';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import { usePageData } from '@/lib/api';
import { TENANT_KEY_UNAVAILABLE_MESSAGE } from '@/lib/encryption/errors';

export interface SettingsCorrespondencePageData {
  state?: 'ok' | 'denied' | 'locked';
  templates?: TemplateEditorItem[];
  denied?: boolean;
  locked?: boolean;
}

/**
 * Organisation correspondence templates.
 *
 * Templates are wording only. Saving one does not send a letter.
 */
export function SettingsCorrespondencePage() {
  useEffect(() => {
    document.title = 'Letter templates — BlakPath';
  }, []);

  const { data, loading, error, reload } = usePageData<SettingsCorrespondencePageData>(
    '/api/page-data/settings/correspondence',
  );

  if (loading && !data) {
    return <PageSkeleton label="Loading letter templates…" variant="detail" />;
  }

  if (error?.kind === 'forbidden' || data?.state === 'denied' || data?.denied) {
    return (
      <ForbiddenNotice title="You do not have access to letter templates">
        <p>Your role cannot edit letter templates.</p>
      </ForbiddenNotice>
    );
  }

  const locked =
    error?.kind === 'key_unavailable' ||
    data?.state === 'locked' ||
    Boolean(data?.locked);

  if (error && !locked) {
    return <ServerErrorView error={error} retry={reload} />;
  }

  if (!data && !locked) {
    return null;
  }

  return (
    <div className="mx-auto w-full max-w-3xl px-4 py-8 sm:px-6">
      <Link
        to="/settings/security"
        className="text-muted-foreground text-sm font-semibold underline-offset-4 hover:underline"
      >
        Settings
      </Link>
      <h1 className="mt-4 text-2xl font-semibold tracking-tight">Letter templates</h1>
      <p className="text-muted-foreground mt-2">
        Each organisation writes its own letters. Staff still preview and send each one.
      </p>
      {locked ? (
        <p className="text-muted-foreground mt-6" role="status">
          {TENANT_KEY_UNAVAILABLE_MESSAGE}
        </p>
      ) : (
        <div className="mt-8">
          <CorrespondenceTemplateEditor templates={data?.templates ?? []} />
        </div>
      )}
    </div>
  );
}

export default SettingsCorrespondencePage;
