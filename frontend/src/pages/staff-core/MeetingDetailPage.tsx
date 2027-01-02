import { useEffect } from 'react';
import { Link, useParams } from 'react-router-dom';
import { ErrorPanel } from '@/components/errors/error-panel';
import { ForbiddenNotice } from '@/components/errors/forbidden-notice';
import {
  MeetingWorkspace,
  type MeetingWorkspaceProps,
} from '@/components/meetings/meeting-workspace';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import { Button } from '@/components/ui/button';
import { usePageData } from '@/lib/api';

export type MeetingDetailPageData = MeetingWorkspaceProps;

function MeetingUnavailable() {
  return (
    <ForbiddenNotice
      title="Meeting unavailable"
      backHref="/meetings"
      backLabel="Return to meetings"
    >
      <p>
        This meeting does not exist, is outside your organisation, or your role does not
        allow you to view it.
      </p>
    </ForbiddenNotice>
  );
}

/**
 * Committee meeting workspace.
 *
 * Renders `MeetingWorkspace` (which manages `MeetingDetailsForm`, agenda items,
 * attendance, conflicts, minutes, and governance decisions). Missing and
 * forbidden meetings render the same non-committal unavailable notice.
 */
export function MeetingDetailPage() {
  const { id } = useParams<{ id: string }>();
  const apiPath = id ? `/api/page-data/meetings/${encodeURIComponent(id)}` : null;
  const { data, loading, error, reload } = usePageData<MeetingDetailPageData>(apiPath);

  useEffect(() => {
    document.title = data?.meeting?.title
      ? `${data.meeting.title} — Committee meetings — BlakPath`
      : 'Committee meeting — BlakPath';
  }, [data?.meeting?.title]);

  if (!id) {
    return <MeetingUnavailable />;
  }

  if (loading && (!data || data.meeting.id !== id)) {
    return <PageSkeleton label="Loading the meeting workspace…" variant="detail" />;
  }

  if (error) {
    if (error.kind === 'forbidden' || error.kind === 'not_found') {
      return <MeetingUnavailable />;
    }

    return (
      <ErrorPanel
        status={error.status > 0 ? `Error ${error.status}` : 'Connection error'}
        title="We could not load this meeting"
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
    return <MeetingUnavailable />;
  }

  return (
    <div className="mx-auto w-full max-w-4xl px-4 py-8 sm:px-6 print:max-w-none print:px-0 print:py-0">
      <Link
        to="/meetings"
        className="text-muted-foreground text-sm font-semibold underline-offset-4 hover:underline print:hidden"
      >
        Meetings
      </Link>
      <div className="mt-4 print:mt-0">
        <MeetingWorkspace {...data} />
      </div>
    </div>
  );
}

export default MeetingDetailPage;
