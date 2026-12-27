import type { Permission } from '@/lib/permissions/catalog';

/**
 * Who may use the rights-request register.
 *
 * These are the keys that already gate the APP 12 subject bundle: the people
 * trusted to release a person's information are the people who log and answer
 * the request for it. The service also needs a staff case read, as the bundle
 * does. A separate key would only have repeated the same grants on every
 * built-in and cloned role.
 */
export const RIGHTS_REQUEST_PERMISSIONS = [
  'report:export',
  'correspondence:send',
] as const satisfies readonly Permission[];

/** Held as well as one of the keys above. Applicant accounts hold neither. */
export const RIGHTS_REQUEST_CASE_READ_PERMISSIONS = [
  'application:read-any',
  'application:read-assigned',
] as const satisfies readonly Permission[];
