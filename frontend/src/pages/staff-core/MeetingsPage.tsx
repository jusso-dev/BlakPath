import { useEffect } from 'react';
import type { CalendarDetailStaffOption } from '@/components/calendar/calendar-event-detail';
import {
  MeetingCalendar,
  type CalendarEvent,
} from '@/components/calendar/meeting-calendar';
import { ErrorPanel } from '@/components/errors/error-panel';
import { ForbiddenNotice } from '@/components/errors/forbidden-notice';
import { ScheduleMeetingForm } from '@/components/meetings/schedule-meeting-form';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import { Button } from '@/components/ui/button';
import { usePageData } from '@/lib/api';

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
}

/**
 * Committee meetings and general organisation calendar.
 *
 * Loads meetings and calendar events from `/api/page-data/meetings` and renders
 * the multi-view calendar together with the committee meeting scheduler when
 * permitted.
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
    if (error.kind === 'forbidden') {
      return <ForbiddenNotice title="You do not have access to committee meetings" />;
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
        <p>{error.message}</p>
      </ErrorPanel>
    );
  }

  if (!data) return null;

  return (
    <div className="mx-auto w-full max-w-6xl px-4 py-8 sm:px-6">
      <h1 className="mb-6 text-2xl font-semibold tracking-tight">Committee meetings</h1>
      <div className="flex flex-col gap-8">
        {/* Calendar entries for committee meetings link to the sitting. */}
        <MeetingCalendar
          events={data.events}
          calendarEvents={data.calendarEvents}
          canCreateEvent={data.canCreateEvent}
          canUpdateEvent={data.canUpdateEvent}
          canDeleteEvent={data.canDeleteEvent}
          canImportMeetings={data.canImportMeetings ?? data.canCreateMeeting}
          currentUserId={data.currentUserId}
          staffOptions={data.staffOptions}
          onReload={reload}
        />
        {data.canCreateMeeting ? <ScheduleMeetingForm /> : null}
      </div>
    </div>
  );
}

export default MeetingsPage;
