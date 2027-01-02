/**
 * Australian local calendar-date formatting for Certificates of Aboriginality.
 *
 * Timestamps are stored in UTC (`timestamptz`) and cryptographic seals bind
 * the exact UTC ISO instant (`signedAt.toISOString()`). Human-facing calendar
 * dates printed on a certificate PDF, embedded in a `CERT-<YYYY>-...`
 * reference, or displayed on `/verify` use Australian local time so morning
 * sittings and signings in Australia never show yesterday's UTC date.
 */

export const CERTIFICATE_TIMEZONE = 'Australia/Sydney';

/** Format an instant as `YYYY-MM-DD` in the given IANA time zone. */
export function formatCertificateIsoDate(
  date: Date,
  timeZone: string = CERTIFICATE_TIMEZONE,
): string {
  const parts = new Intl.DateTimeFormat('en-AU', {
    timeZone,
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
  }).formatToParts(date);
  const year = parts.find((part) => part.type === 'year')?.value;
  const month = parts.find((part) => part.type === 'month')?.value;
  const day = parts.find((part) => part.type === 'day')?.value;
  if (!year || !month || !day) {
    return date.toISOString().slice(0, 10);
  }
  return `${year}-${month}-${day}`;
}

/** Local calendar year for certificate references (`CERT-<YYYY>-...`). */
export function certificateReferenceYear(
  date: Date,
  timeZone: string = CERTIFICATE_TIMEZONE,
): number {
  return Number(formatCertificateIsoDate(date, timeZone).slice(0, 4));
}
