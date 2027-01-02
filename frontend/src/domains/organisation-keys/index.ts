export const ORGANISATION_KEY_STATUSES = [
  'active',
  'disabled',
  'pending_deletion',
  'unavailable',
  'pending_validation',
] as const;

export type OrganisationKeyStatus = (typeof ORGANISATION_KEY_STATUSES)[number];
