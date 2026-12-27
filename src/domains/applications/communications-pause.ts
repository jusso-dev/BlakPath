/**
 * Pure cultural-safety communication pause metadata (client-safe).
 *
 * Pausing communications holds back outbound correspondence and automated
 * reminders for a case — for example, during Sorry Business — until an
 * authorised person resumes them. Reason codes are closed identifiers so no
 * free-text personal or bereavement details enter unencrypted columns or the
 * audit trail.
 */

export const COMMUNICATION_PAUSE_REASONS = [
  'sorry_business',
  'family_request',
  'administrative_hold',
] as const;

export type CommunicationPauseReason = (typeof COMMUNICATION_PAUSE_REASONS)[number];

export const COMMUNICATION_PAUSE_LABELS: Readonly<
  Record<CommunicationPauseReason, string>
> = {
  sorry_business: 'Sorry Business',
  family_request: 'Family or community request',
  administrative_hold: 'Administrative hold',
};

export function communicationPauseLabel(reason: string | null | undefined): string {
  if (
    reason &&
    Object.prototype.hasOwnProperty.call(COMMUNICATION_PAUSE_LABELS, reason)
  ) {
    return COMMUNICATION_PAUSE_LABELS[reason as CommunicationPauseReason];
  }
  return 'Sorry Business or cultural pause';
}
