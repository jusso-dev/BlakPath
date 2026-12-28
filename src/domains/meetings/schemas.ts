import { z } from 'zod';

/** Input validation for the meetings domain (zod v4). */

/** Schedule a committee meeting. */
export const createMeetingSchema = z
  .object({
    title: z.string().trim().min(1).max(200),
    scheduledStart: z.coerce.date(),
    scheduledEnd: z.coerce.date().optional(),
    location: z.string().trim().max(300).optional(),
    notes: z.string().trim().max(5000).optional(),
  })
  .refine((v) => !v.scheduledEnd || v.scheduledEnd > v.scheduledStart, {
    message: 'The meeting must end after it starts.',
    path: ['scheduledEnd'],
  });
export type CreateMeetingInput = z.input<typeof createMeetingSchema>;

/** Change a meeting's title, time or place. Whatever is left out stays as it is. */
export const updateMeetingSchema = z
  .object({
    title: z.string().trim().min(1).max(200).optional(),
    // Not a bare coerce: that reads null as 1 January 1970.
    scheduledStart: z.union([z.string(), z.date()]).pipe(z.coerce.date()).optional(),
    scheduledEnd: z.coerce.date().nullable().optional(),
    location: z.string().trim().max(300).nullable().optional(),
    /**
     * What the person saw before editing. If any of these no longer holds, someone
     * else changed it and the update is refused.
     */
    expected: z
      .object({
        title: z.string().optional(),
        scheduledStart: z.coerce.date().optional(),
        scheduledEnd: z.coerce.date().nullable().optional(),
        location: z.string().nullable().optional(),
      })
      .optional(),
  })
  .refine(
    (v) =>
      v.title !== undefined ||
      v.scheduledStart !== undefined ||
      v.scheduledEnd !== undefined ||
      v.location !== undefined,
    { message: 'Provide at least one field to update.' },
  );
export type UpdateMeetingInput = z.input<typeof updateMeetingSchema>;

/** Add an application to a meeting agenda. */
export const addAgendaItemSchema = z.object({
  applicationId: z.uuid(),
  position: z.coerce.number().int().min(0).optional(),
  notes: z.string().trim().max(2000).optional(),
});
export type AddAgendaItemInput = z.input<typeof addAgendaItemSchema>;

/** Add multiple applications to a committee meeting agenda. */
export const bulkAddAgendaItemsSchema = z.object({
  applicationIds: z.array(z.uuid()).min(1).max(50),
  notes: z.string().trim().max(2000).optional(),
});
export type BulkAddAgendaItemsInput = z.input<typeof bulkAddAgendaItemsSchema>;

/** Declare a conflict of interest against an application (optionally a meeting). */
export const declareConflictSchema = z.object({
  applicationId: z.uuid(),
  meetingId: z.uuid().optional(),
  reason: z.string().trim().max(2000).optional(),
});
export type DeclareConflictInput = z.input<typeof declareConflictSchema>;

/** A person records whether a member was in the room. */
export const recordAttendanceSchema = z.object({
  userId: z.uuid(),
  present: z.boolean(),
  note: z.string().trim().max(2000).optional(),
});
export type RecordAttendanceInput = z.input<typeof recordAttendanceSchema>;

/**
 * When the record the person was looking at was made, or null if there was none.
 * If a newer one has been saved since, theirs is refused, not written over it.
 */
const seenRecordedAt = z.coerce.date().nullable().optional();

/**
 * A person attests whether quorum was present. `present` is their record,
 * not a count of attendance rows.
 */
export const attestQuorumSchema = z.object({
  present: z.boolean(),
  note: z.string().trim().max(2000).optional(),
  seenRecordedAt,
});
export type AttestQuorumInput = z.input<typeof attestQuorumSchema>;

/** Minutes text entered by a person. */
export const recordMinutesSchema = z.object({
  minutes: z.string().trim().min(1).max(20000),
  seenRecordedAt,
});
export type RecordMinutesInput = z.input<typeof recordMinutesSchema>;
