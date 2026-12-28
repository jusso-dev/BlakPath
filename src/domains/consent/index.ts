/** Consent domain — explicit recorded grants, never inferred. */
export { CONSENT_READ_PERMISSIONS, CONSENT_WRITE_PERMISSIONS } from './permissions';

export {
  COMMON_CONSENT_PURPOSES,
  CONSENT_METHODS,
  CONSENT_METHOD_LABELS,
  GUARDIAN_RELATIONSHIPS,
  GUARDIAN_RELATIONSHIP_LABELS,
  consentMethodLabel,
  guardianRelationshipLabel,
  type ConsentMethod,
  type GuardianRelationship,
} from './methods';

export {
  hasLiveConsent,
  listConsentPeople,
  listConsents,
  listConsentsForClient,
  recordConsent,
  withdrawConsent,
  type ConsentAccount,
  type ConsentPeople,
  type ConsentRow,
} from './service';
