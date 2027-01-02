import { describe, expect, it } from 'vitest';
import {
  CERTIFICATE_TIMEZONE,
  certificateReferenceYear,
  formatCertificateIsoDate,
} from '@/domains/certificates/dates';

describe('certificate Australian local calendar dates', () => {
  it('defaults to Australia/Sydney so Australian mornings never show yesterday UTC date', () => {
    expect(CERTIFICATE_TIMEZONE).toBe('Australia/Sydney');
    // 2027-01-01T23:00:00Z is 10:00 AM AEDT on 2 January 2027 in Sydney.
    const morningAedt = new Date('2027-01-01T23:00:00.000Z');
    expect(formatCertificateIsoDate(morningAedt)).toBe('2027-01-02');
    expect(certificateReferenceYear(morningAedt)).toBe(2027);

    // 2026-12-31T13:30:00Z is 12:30 AM AEDT on 1 January 2027 in Sydney.
    const newYearAedt = new Date('2026-12-31T13:30:00.000Z');
    expect(formatCertificateIsoDate(newYearAedt)).toBe('2027-01-01');
    expect(certificateReferenceYear(newYearAedt)).toBe(2027);
  });

  it('handles AEST winter offset (UTC+10) accurately', () => {
    // 2026-07-01T14:30:00Z is 12:30 AM AEST on 2 July 2026 in Sydney.
    const winterAest = new Date('2026-07-01T14:30:00.000Z');
    expect(formatCertificateIsoDate(winterAest)).toBe('2026-07-02');
    // 2026-07-01T13:30:00Z is 11:30 PM AEST on 1 July 2026 in Sydney.
    const lateEveningAest = new Date('2026-07-01T13:30:00.000Z');
    expect(formatCertificateIsoDate(lateEveningAest)).toBe('2026-07-01');
  });
});
