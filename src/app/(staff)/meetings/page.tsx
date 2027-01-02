import {
  MeetingCalendar,
  type CalendarEvent,
} from '@/components/calendar/meeting-calendar';
import { ForbiddenNotice } from '@/components/errors/forbidden-notice';
import { ScheduleMeetingForm } from '@/components/meetings/schedule-meeting-form';
import { handlePageError } from '@/lib/http/page-errors';
import { withRequestTenant } from '@/lib/http/tenant-route';
import { listMeetings } from '@/domains/meetings';
import {
  listCalendarEvents,
  listCalendarStaffOptions,
  type CalendarStaffOption,
} from '@/domains/calendar';
import { hasAny, hasPermission, subjectFromContext } from '@/lib/permissions/check';
import { AuthorizationError } from '@/lib/permissions/errors';

/**
 * Committee meetings + general calendar (RSC).
 *
 * Loads meetings and calendar events inside DB-verified tenant context and
 * renders month/week/day/agenda views with `.ics` import/export, recurrence
 * expansion, and event detail/attendee/reminder controls. An expired session
 * or missing organisation redirects; a role without access sees a 403 state;
 * anything else surfaces as the 500 error page.
 */
export default async function MeetingsPage() {
  let events: CalendarEvent[];
  let calendarEvents: CalendarEvent[];
  let canCreateMeeting: boolean;
  let canCreateEvent: boolean;
  let canUpdateEvent: boolean;
  let canDeleteEvent: boolean;
  let currentUserId: string;
  let staffOptions: CalendarStaffOption[];
  try {
    const data = await withRequestTenant(async (ctx) => {
      const subject = subjectFromContext(ctx);
      const canReadMeetings = hasAny(subject, [
        'meeting:pack-access',
        'meeting:create',
        'meeting:agenda-manage',
      ]);
      const canReadCalendar = hasAny(subject, [
        'calendar:read-any',
        'meeting:pack-access',
      ]);
      if (!canReadMeetings && !canReadCalendar) {
        throw new AuthorizationError('POLICY_DENIED');
      }
      const mayUpdateEvent = hasPermission(subject, 'calendar:update-any');
      const [meetings, cal, staff] = await Promise.all([
        canReadMeetings ? listMeetings() : Promise.resolve([]),
        canReadCalendar ? listCalendarEvents() : Promise.resolve([]),
        mayUpdateEvent ? listCalendarStaffOptions() : Promise.resolve([]),
      ]);
      return {
        canCreateMeeting: hasPermission(subject, 'meeting:create'),
        canCreateEvent: hasPermission(subject, 'calendar:create'),
        canUpdateEvent: mayUpdateEvent,
        canDeleteEvent: hasPermission(subject, 'calendar:delete-any'),
        currentUserId: ctx.userId,
        staff,
        meetings: meetings.map((m) => ({
          id: m.id,
          title: m.title,
          start: m.scheduledStart.toISOString(),
          end: m.scheduledEnd ? m.scheduledEnd.toISOString() : null,
          status: m.status,
          location: m.location,
          href: `/meetings/${m.id}`,
        })),
        cal: cal.map((e) => ({
          id: e.id,
          title: e.title,
          // The description is read when someone opens the event.
          start: e.startAt.toISOString(),
          end: e.endAt ? e.endAt.toISOString() : null,
          allDay: e.allDay,
          status: e.status,
          location: e.location,
          resource: e.resource,
          rrule: e.rrule,
          exdate: e.exdate,
          timezone: e.timezone,
        })),
      };
    });
    events = data.meetings;
    calendarEvents = data.cal;
    canCreateMeeting = data.canCreateMeeting;
    canCreateEvent = data.canCreateEvent;
    canUpdateEvent = data.canUpdateEvent;
    canDeleteEvent = data.canDeleteEvent;
    currentUserId = data.currentUserId;
    staffOptions = data.staff;
  } catch (error) {
    await handlePageError(error);
    return <ForbiddenNotice title="You do not have access to committee meetings" />;
  }

  return (
    <div className="mx-auto w-full max-w-6xl px-4 py-8 sm:px-6">
      <h1 className="mb-6 text-2xl font-semibold tracking-tight">Committee meetings</h1>
      <div className="flex flex-col gap-8">
        {/* Calendar entries for committee meetings link to the sitting. */}
        <MeetingCalendar
          events={events}
          calendarEvents={calendarEvents}
          canCreateEvent={canCreateEvent}
          canUpdateEvent={canUpdateEvent}
          canDeleteEvent={canDeleteEvent}
          canImportMeetings={canCreateMeeting}
          currentUserId={currentUserId}
          staffOptions={staffOptions}
        />
        {canCreateMeeting ? <ScheduleMeetingForm /> : null}
      </div>
    </div>
  );
}
