/**
 * Client-safe vocabularies for the rights-request register (#46).
 *
 * Kept free of database and server imports so the staff panel and the server
 * schemas share one closed source of truth. Every value is a code a person
 * chose. None of them describes, scores or decides who someone is.
 */

export const RIGHTS_REQUEST_TYPES = [
  'access',
  'correction',
  'erasure',
  'complaint',
  'consent_withdrawal',
] as const;
export type RightsRequestType = (typeof RIGHTS_REQUEST_TYPES)[number];

export const RIGHTS_REQUEST_TYPE_LABELS: Record<RightsRequestType, string> = {
  access: 'Access request',
  correction: 'Correction request',
  erasure: 'Erasure request',
  complaint: 'Privacy complaint',
  consent_withdrawal: 'Withdrawal of consent',
};

/** Longer wording for the form, naming the privacy principle where one applies. */
export const RIGHTS_REQUEST_TYPE_OPTIONS: Record<RightsRequestType, string> = {
  access: 'Access to their information (APP 12)',
  correction: 'Correction of their information (APP 13)',
  erasure: 'Erasure / anonymisation of their information',
  complaint: 'Complaint about privacy',
  consent_withdrawal: 'Withdrawal of consent',
};

export const RIGHTS_REQUEST_STATUSES = [
  'received',
  'in_progress',
  'completed',
  'refused',
  'withdrawn',
] as const;
export type RightsRequestStatus = (typeof RIGHTS_REQUEST_STATUSES)[number];

export const RIGHTS_REQUEST_STATUS_LABELS: Record<RightsRequestStatus, string> = {
  received: 'Received',
  in_progress: 'In progress',
  completed: 'Completed',
  refused: 'Refused',
  withdrawn: 'Withdrawn by the person',
};

/** Coded grounds for a refusal. A person chooses one; the software never does. */
export const REFUSAL_REASONS = [
  'requester_not_confirmed',
  'information_not_held',
  'privacy_of_others',
  'safety_risk',
  'law_prevents',
  'legal_proceedings',
  'information_correct',
  'already_answered',
  'other',
] as const;
export type RefusalReason = (typeof REFUSAL_REASONS)[number];

export const REFUSAL_REASON_LABELS: Record<RefusalReason, string> = {
  requester_not_confirmed: 'We could not confirm who was asking',
  information_not_held: 'We do not hold the information',
  privacy_of_others: 'It would unreasonably affect someone else’s privacy',
  safety_risk: 'It could seriously threaten someone’s life, health or safety',
  law_prevents: 'A law or court order prevents it',
  legal_proceedings: 'It relates to current or expected legal proceedings',
  information_correct: 'We checked and found the information correct',
  already_answered: 'The same request has already been answered',
  other: 'Another reason (explain in the note)',
};

export const EXTENSION_REASONS = [
  'awaiting_person',
  'large_search',
  'consulting_others',
  'cultural_protocol',
  'other',
] as const;
export type ExtensionReason = (typeof EXTENSION_REASONS)[number];

export const EXTENSION_REASON_LABELS: Record<ExtensionReason, string> = {
  awaiting_person: 'Waiting to hear back from the person',
  large_search: 'There is a lot of information to search',
  consulting_others: 'Checking with other people or organisations',
  cultural_protocol: 'Sorry business or other cultural protocol',
  other: 'Another reason (explain in the note)',
};

/** Longest free-text note, contact detail and name the register accepts. */
export const RIGHTS_REQUEST_LIMITS = {
  requesterName: 200,
  requesterContact: 500,
  note: 2000,
} as const;
