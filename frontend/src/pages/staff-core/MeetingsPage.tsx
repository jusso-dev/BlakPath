import { useEffect } from 'react';
import type { CalendarDetailStaffOption } from '@/components/calendar/calendar-event-detail';
import {
  MeetingCalendar,
  type CalendarEvent,
} from '@/components/calendar/meeting-calendar';
import {
  TenantKeyUnavailable,
  type LockedKeyStatus,
} from '@/components/encryption/tenant-key-unavailable';
import { ErrorPanel } from '@/components/errors/error-panel';
import { ForbiddenNotice } from '@/components/errors/forbidden-notice';
import { ScheduleMeetingForm } from '@/components/meetings/schedule-meeting-form';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import { OrganisationUnavailable } from '@/components/tenancy/organisation-unavailable';
import { Alert } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import { usePageData, type ApiError } from '@/lib/api';

export interface MeetingsPageData {
  events: CalendarEvent[];
  calendarEvents: CalendarEvent[];
  canCreateMeeting: boolean;
  canCreateEvent: boolean;
  canUpdateEvent: boolean;
  canDeleteEvent: boolean;
  canImportMeetings?: boolean;
  currentUserId: string;
  staffOptions: CalendarDetailStaffOption[];
  denied?: boolean;
}

function keyStatusFromError(error: ApiError): LockedKeyStatus {
  const payload = error.data as
    { keyStatus?: unknown; status?: unknown } | null | undefined;
  const candidate = payload?.keyStatus ?? payload?.status;
  if (
    candidate === 'disabled' ||
    candidate === 'pending_deletion' ||
    candidate === 'pending_validation' ||
    candidate === 'unavailable'
  ) {
    return candidate;
  }
  return 'unavailable';
}

/**
 * Committee meetings and general organisation calendar.
 *
 * Loads meetings and calendar events from `/api/page-data/meetings` and renders
 * the multi-view calendar together with the committee meeting scheduler when
 * permitted. Surfaces encryption-key lockouts (423/503), permission refusals
 * (403), and server/network failures explicitly instead of rendering an empty
 * calendar.
 */
export function MeetingsPage() {
  const { data, loading, error, reload } = usePageData<MeetingsPageData>(
    '/api/page-data/meetings',
  );

  useEffect(() => {
    document.title = 'Committee meetings — BlakPath';
  }, []);

  if (loading && !data) {
    return <PageSkeleton />;
  }

  if (error) {
    if (error.kind === 'key_unavailable') {
      return <TenantKeyUnavailable status={keyStatusFromError(error)} />;
    }

    if (error.kind === 'organisation_unavailable') {
      const canSwitch = Boolean(
        (error.data as { canSwitch?: boolean } | null | undefined)?.canSwitch,
      );
      return <OrganisationUnavailable canSwitch={canSwitch} />;
    }

    if (error.kind === 'forbidden') {
      return (
        <ForbiddenNotice title="You do not have access to committee meetings">
          <p>
            Your role in this organisation does not include committee meetings or the
            organisation calendar. If you need access, ask an organisation administrator.
          </p>
        </ForbiddenNotice>
      );
    }

    return (
      <ErrorPanel
        status={error.status > 0 ? `Error ${error.status}` : 'Connection error'}
        title="We could not load committee meetings"
        actions={
          <Button type="button" onClick={reload}>
            Try again
          </Button>
        }
      >
        <Alert tone="destructive" role="alert">
          <p>{error.message}</p>
        </Alert>
      </ErrorPanel>
    );
  }

  if (data?.denied) {
    return (
      <ForbiddenNotice title="You do not have access to committee meetings">
        <p>
          Your role in this organisation does not include committee meetings or the
          organisation calendar. If you need access, ask an organisation administrator.
        </p>
      </ForbiddenNotice>
    );
  }

  if (!data) {
    return (
      <ErrorPanel
        status="Unavailable"
        title="We could not load committee meetings"
        actions={
          <Button type="button" onClick={reload}>
            Try again
          </Button>
        }
      >
        <Alert tone="destructive" role="alert">
          <p>Committee meeting data did not load. Try again in a moment.</p>
        </Alert>
      </ErrorPanel>
    );
  }

  return (
    <div className="mx-auto w-full max-w-6xl px-4 py-8 sm:px-6">
      <h1 className="mb-6 text-2xl font-semibold tracking-tight">Committee meetings</h1>
      <div className="flex flex-col gap-8">
        {/* Calendar entries for committee meetings link to the sitting. */}
        <MeetingCalendar
          events={data.events ?? []}
          calendarEvents={data.calendarEvents ?? []}
          canCreateEvent={data.canCreateEvent}
          canUpdateEvent={data.canUpdateEvent}
          canDeleteEvent={data.canDeleteEvent}
          canImportMeetings={data.canImportMeetings ?? data.canCreateMeeting}
          currentUserId={data.currentUserId}
          staffOptions={data.staffOptions ?? []}
          onReload={reload}
        />
        {data.canCreateMeeting ? <ScheduleMeetingForm /> : null}
      </div>
    </div>
  );
}

export default MeetingsPage;
