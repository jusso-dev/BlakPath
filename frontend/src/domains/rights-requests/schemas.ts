import { z } from 'zod';

if (typeof window !== 'undefined') z.config({ jitless: true });
import { isCalendarDate, todayCalendarDate } from './due-date';
import {
  EXTENSION_REASONS,
  REFUSAL_REASONS,
  RIGHTS_REQUEST_LIMITS,
  RIGHTS_REQUEST_STATUSES,
  RIGHTS_REQUEST_TYPES,
} from './vocabulary';

/**
 * Input validation for the rights-request register.
 *
 * Tenant and actor ids are never accepted here. Objects are strict, so an
 * unexpected key is refused rather than silently dropped.
 */

const calendarDateSchema = z
  .string()
  .refine(isCalendarDate, { message: 'Enter a real date.' });

const noteSchema = z.string().trim().min(1).max(RIGHTS_REQUEST_LIMITS.note);

export const createRightsRequestSchema = z
  .strictObject({
    requestType: z.enum(RIGHTS_REQUEST_TYPES),
    receivedOn: calendarDateSchema.refine((value) => value <= todayCalendarDate(), {
      message: 'The date received cannot be in the future.',
    }),
    /** Link by record id, or by the case reference staff see on screen. */
    applicationId: z.uuid().optional(),
    applicationReference: z.string().trim().min(1).max(120).optional(),
    clientId: z.uuid().optional(),
    requesterName: z
      .string()
      .trim()
      .min(1)
      .max(RIGHTS_REQUEST_LIMITS.requesterName)
      .optional(),
    requesterContact: z
      .string()
      .trim()
      .min(1)
      .max(RIGHTS_REQUEST_LIMITS.requesterContact)
      .optional(),
    notes: noteSchema.optional(),
  })
  .superRefine((value, context) => {
    if (value.applicationId && value.applicationReference) {
      context.addIssue({
        code: 'custom',
        path: ['applicationReference'],
        message: 'Send the case id or the case reference, not both.',
      });
    }
    const linked = Boolean(
      value.applicationId ?? value.applicationReference ?? value.clientId,
    );
    if (!linked && !value.requesterName) {
      context.addIssue({
        code: 'custom',
        path: ['requesterName'],
        message: 'Link a case or person record, or record who is asking.',
      });
    }
    // The linked record already names the person. A second copy is one more
    // place their name has to be protected and corrected.
    if (linked && value.requesterName) {
      context.addIssue({
        code: 'custom',
        path: ['requesterName'],
        message: 'Leave the name out when a case or person record is linked.',
      });
    }
  });

/** `version` is the token from the detail view. It is compared, never cast. */
const versionSchema = z.string().min(1).max(64);

export const transitionRightsRequestSchema = z
  .discriminatedUnion('to', [
    z.strictObject({ version: versionSchema, to: z.literal('in_progress') }),
    z.strictObject({
      version: versionSchema,
      to: z.literal('completed'),
      note: noteSchema.optional(),
    }),
    z.strictObject({
      version: versionSchema,
      to: z.literal('refused'),
      refusalReason: z.enum(REFUSAL_REASONS),
      note: noteSchema.optional(),
    }),
    z.strictObject({
      version: versionSchema,
      to: z.literal('withdrawn'),
      note: noteSchema.optional(),
    }),
  ])
  .superRefine((value, context) => {
    if (value.to === 'refused' && value.refusalReason === 'other' && !value.note) {
      context.addIssue({
        code: 'custom',
        path: ['note'],
        message: 'Explain the reason in the note.',
      });
    }
  });

export const extendRightsRequestSchema = z
  .strictObject({
    version: versionSchema,
    dueOn: calendarDateSchema,
    reason: z.enum(EXTENSION_REASONS),
    note: noteSchema.optional(),
  })
  .superRefine((value, context) => {
    if (value.reason === 'other' && !value.note) {
      context.addIssue({
        code: 'custom',
        path: ['note'],
        message: 'Explain the reason in the note.',
      });
    }
  });

/** `open` covers every status that still needs a response. */
export const RIGHTS_REQUEST_STATUS_FILTERS = [
  'open',
  ...RIGHTS_REQUEST_STATUSES,
] as const;
export const RIGHTS_REQUEST_DUE_FILTERS = ['overdue', 'due_soon'] as const;

const typeFilter = z.enum(RIGHTS_REQUEST_TYPES).optional();
const statusFilter = z.enum(RIGHTS_REQUEST_STATUS_FILTERS).optional();
const dueFilter = z.enum(RIGHTS_REQUEST_DUE_FILTERS).optional();

/** API filters: an unknown value is refused, not treated as "everything". */
export const rightsRequestFiltersSchema = z.object({
  type: typeFilter,
  status: statusFilter,
  due: dueFilter,
});
export type RightsRequestFilters = z.output<typeof rightsRequestFiltersSchema>;

/** Page address filters: a mistyped address falls back to the whole register. */
export const pageFiltersSchema = z.object({
  type: typeFilter.catch(undefined),
  status: statusFilter.catch(undefined),
  due: dueFilter.catch(undefined),
});
