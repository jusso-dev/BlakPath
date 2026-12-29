/**
 * The page a notice is about, or null when it is not about one. The page checks
 * permission again, so a link never opens more than the person may see.
 */
export function noticeHref(notice: {
  readonly resourceType: string | null;
  readonly resourceId: string | null;
  /** The case behind a notice about evidence, a request for it, or a decision. */
  readonly applicationId: string | null;
}): string | null {
  const { resourceType, resourceId, applicationId } = notice;
  switch (resourceType) {
    case 'application':
      return resourceId && `/applications/${resourceId}`;
    case 'evidence':
    case 'evidence_request':
      return applicationId && `/applications/${applicationId}#evidence-heading`;
    case 'decision':
      return applicationId && `/applications/${applicationId}#committee-heading`;
    case 'meeting':
      return resourceId && `/meetings/${resourceId}`;
    case 'calendar_event':
      return '/meetings';
    case 'task':
      return '/board';
    case 'break_glass_request':
      return '/settings/break-glass';
    case 'organisation_key':
      return '/settings/encryption-keys';
    default:
      return null;
  }
}
