import type { FormField } from '@/lib/forms/fields';

export interface PublicFormDraft {
  answers: Record<string, unknown>;
  /** ISO timestamp. After this the same token no longer restores answers. */
  expiresAt: string;
}

export interface PublicFormConsentWording {
  title: string | null;
  body: string;
  version: string | null;
  /** SHA-256 hex digest of the canonical collection-notice wording shown to the respondent. */
  sha256: string;
}

export interface NoticeAcknowledgementInput {
  acknowledged: true;
  version?: string | null | undefined;
  sha256: string;
}

export interface PublicForm {
  formId: string;
  title: string;
  description: string | null;
  fields: FormField[];
  draft: PublicFormDraft | null;
  /** Organisation consent wording, when the organisation has published any. */
  consentWording: PublicFormConsentWording | null;
}

export interface CaseFormResponse {
  id: string;
  formId: string;
  formTitle: string;
  fields: FormField[];
  respondentName: string | null;
  respondentEmail: string | null;
  submittedAt: Date | string;
  answers: Record<string, unknown>;
  noticeAcknowledgedAt: Date | string | null;
  noticeVersion: string | null;
  noticeSha256: string | null;
}
