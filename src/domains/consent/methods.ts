/**
 * Shared client-safe vocabularies for Consent Ledger v2 (#41, #50).
 *
 * Kept free of database/server imports so both client panels and server
 * schemas share one closed source of truth.
 */

export const CONSENT_METHODS = [
  'signed_form',
  'verbal_witnessed',
  'online_portal',
  'guardian_representative',
  'staff_recorded',
] as const;

export type ConsentMethod = (typeof CONSENT_METHODS)[number];

export const CONSENT_METHOD_LABELS: Record<ConsentMethod, string> = {
  signed_form: 'Signed paper or PDF form',
  verbal_witnessed: 'Verbal agreement (with witness)',
  online_portal: 'Online portal acknowledgement',
  guardian_representative: 'Parent, guardian or authorised representative',
  staff_recorded: 'Recorded by staff',
};

export const GUARDIAN_RELATIONSHIPS = [
  'parent',
  'legal_guardian',
  'advocate',
  'elder_spokesperson',
  'other',
] as const;

export type GuardianRelationship = (typeof GUARDIAN_RELATIONSHIPS)[number];

export const GUARDIAN_RELATIONSHIP_LABELS: Record<GuardianRelationship, string> = {
  parent: 'Parent',
  legal_guardian: 'Legal guardian',
  advocate: 'Authorised advocate',
  elder_spokesperson: 'Elder / family spokesperson',
  other: 'Other authorised representative',
};

export const COMMON_CONSENT_PURPOSES = [
  'representative-access',
  'evidence-handling',
  'communications',
  'inter-organisation-sharing',
] as const;

/** The stored codes in words. Older records may hold a purpose someone typed. */
const CONSENT_PURPOSE_LABELS: Record<(typeof COMMON_CONSENT_PURPOSES)[number], string> = {
  'representative-access': 'Let someone act for them',
  'evidence-handling': 'Handling their evidence',
  communications: 'Contacting them',
  'inter-organisation-sharing': 'Sharing with another organisation',
};

export function consentPurposeLabel(purpose: string): string {
  return (CONSENT_PURPOSE_LABELS as Record<string, string>)[purpose] ?? purpose;
}

export function consentMethodLabel(method: string | null | undefined): string {
  if (!method) return CONSENT_METHOD_LABELS.staff_recorded;
  return CONSENT_METHOD_LABELS[method as ConsentMethod] ?? method;
}

export function guardianRelationshipLabel(
  relationship: string | null | undefined,
): string | null {
  if (!relationship) return null;
  return (
    GUARDIAN_RELATIONSHIP_LABELS[relationship as GuardianRelationship] ?? relationship
  );
}
