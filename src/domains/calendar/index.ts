/**
 * Calendar domain — RangerOS parity.
 * schemas: zod validation. recurrence: pure RRULE expand + overlap.
 * service: tenant-scoped CRUD, attendees, reminders, conflict warnings.
 */
export {
  addAttendeeSchema,
  addReminderSchema,
  calendarRangeQuerySchema,
  createCalendarEventSchema,
  updateCalendarEventSchema,
  type AddAttendeeInput,
  type AddReminderInput,
  type CalendarRangeQuery,
  type CreateCalendarEventInput,
  type UpdateCalendarEventInput,
} from './schemas';
export {
  expandOccurrences,
  formatExdates,
  overlaps,
  parseExdates,
  parseRrule,
} from './recurrence';
export { CalendarConflictError } from './errors';
export { DEFAULT_EVENT_TIMEZONE, formatEventTime } from './format';
export {
  addAttendee,
  addReminder,
  countUpcoming,
  createCalendarEvent,
  deleteCalendarEvent,
  getCalendarEventDetails,
  inviteAttendees,
  listCalendarEvents,
  listCalendarStaffOptions,
  listOccurrences,
  processReminderSweep,
  removeAttendee,
  removeReminder,
  respondAttendee,
  updateCalendarEvent,
  type CalendarEventAttendeeRow,
  type CalendarEventDetails,
  type CalendarEventReminderRow,
  type CalendarEventRow,
  type CalendarStaffOption,
} from './service';
