import { PDFDocument, rgb, type PDFFont } from 'pdf-lib';
import { embedNotoSans, sanitizeForFont } from '@/lib/pdf/noto-sans';
import { communicationPauseLabel } from './communications-pause';
import type { ApplicationSubjectBundle } from './subject-bundle';

/**
 * Printable A4 PDF renderer for an APP 12 Subject Access Bundle.
 *
 * Embeds subsetted Noto Sans via `src/lib/pdf/noto-sans.ts` so Aboriginal and
 * Torres Strait Islander names and orthographies (`ŋ`, `Ŋ`, macrons, curly
 * apostrophes) render cleanly, wraps long unbroken tokens by grapheme cluster,
 * and adds `Page X of Y` footers to every page.
 */

export const BUNDLE_PAGE_WIDTH_PT = 595.28;
export const BUNDLE_PAGE_HEIGHT_PT = 841.89;
export const BUNDLE_MARGIN_PT = 50;

const FOOTER_RESERVE_PT = 26;
const BODY_SIZE = 10;
const LINE_HEIGHT_PT = 14;

function graphemes(text: string): string[] {
  return [
    ...new Intl.Segmenter(undefined, { granularity: 'grapheme' }).segment(text),
  ].map((part) => part.segment);
}

function breakToken(
  token: string,
  font: PDFFont,
  size: number,
  maxWidth: number,
): string[] {
  const parts: string[] = [];
  let current = '';
  for (const glyph of graphemes(token)) {
    const next = current + glyph;
    if (current && font.widthOfTextAtSize(next, size) > maxWidth) {
      parts.push(current);
      current = glyph;
    } else {
      current = next;
    }
  }
  if (current) parts.push(current);
  return parts;
}

function wrapLine(text: string, font: PDFFont, size: number, maxWidth: number): string[] {
  if (text.trim() === '') return [''];
  const words = text.trim().split(/\s+/);
  const lines: string[] = [];
  let current = '';
  for (const word of words) {
    const candidate = current ? `${current} ${word}` : word;
    if (font.widthOfTextAtSize(candidate, size) <= maxWidth) {
      current = candidate;
      continue;
    }
    if (current) lines.push(current);
    if (font.widthOfTextAtSize(word, size) <= maxWidth) {
      current = word;
      continue;
    }
    const pieces = breakToken(word, font, size, maxWidth);
    lines.push(...pieces.slice(0, -1));
    current = pieces.at(-1) ?? '';
  }
  if (current) lines.push(current);
  return lines;
}

function formatDate(iso: string | null): string {
  if (!iso) return 'Not recorded';
  const parsed = new Date(iso);
  if (Number.isNaN(parsed.getTime())) return iso;
  return (
    new Intl.DateTimeFormat('en-AU', {
      dateStyle: 'medium',
      timeStyle: 'short',
      timeZone: 'UTC',
    }).format(parsed) + ' UTC'
  );
}

function formatStructuredValue(value: unknown, depth = 0): string[] {
  if (value === null || value === undefined) return ['None'];
  if (typeof value === 'string') return [value || '(empty)'];
  if (typeof value === 'number' || typeof value === 'boolean') return [String(value)];
  if (Array.isArray(value)) {
    if (value.length === 0) return ['None'];
    return value.flatMap((entry) => {
      const lines = formatStructuredValue(entry, depth + 1);
      return lines.map((line, index) => (index === 0 ? `- ${line}` : `  ${line}`));
    });
  }
  if (typeof value === 'object') {
    const entries = Object.entries(value as Record<string, unknown>);
    if (entries.length === 0) return ['None'];
    if (depth >= 3) return [JSON.stringify(value)];
    return entries.flatMap(([key, entry]) => {
      const label = key.replaceAll('_', ' ');
      const nested = formatStructuredValue(entry, depth + 1);
      if (nested.length === 1) return [`${label}: ${nested[0] ?? ''}`];
      return [`${label}:`, ...nested.map((line) => `  ${line}`)];
    });
  }
  return [String(value)];
}

/** Render an APP 12 Subject Access Bundle to A4 PDF bytes. */
export async function renderSubjectBundlePdf(
  bundle: ApplicationSubjectBundle,
): Promise<Buffer> {
  const doc = await PDFDocument.create();
  const { regular: font, bold } = await embedNotoSans(doc);
  const ink = rgb(0.13, 0.12, 0.11);
  const muted = rgb(0.4, 0.38, 0.36);
  const accent = rgb(0.55, 0.25, 0.14);
  const ruleColor = rgb(0.84, 0.82, 0.79);

  let page = doc.addPage([BUNDLE_PAGE_WIDTH_PT, BUNDLE_PAGE_HEIGHT_PT]);
  let { width, height } = page.getSize();
  const maxWidth = width - BUNDLE_MARGIN_PT * 2;
  const bottomLimit = BUNDLE_MARGIN_PT + FOOTER_RESERVE_PT;
  let y = height - BUNDLE_MARGIN_PT;

  const ensure = (needed: number) => {
    if (y - needed >= bottomLimit) return;
    page = doc.addPage([BUNDLE_PAGE_WIDTH_PT, BUNDLE_PAGE_HEIGHT_PT]);
    ({ width, height } = page.getSize());
    y = height - BUNDLE_MARGIN_PT;
  };

  const drawText = (
    raw: string,
    size = BODY_SIZE,
    used: PDFFont = font,
    color = ink,
    indent = 0,
  ) => {
    const clean = sanitizeForFont(raw, used);
    const step = Math.max(LINE_HEIGHT_PT, size + 4);
    const available = Math.max(80, maxWidth - indent);
    for (const paragraph of clean.split('\n')) {
      const lines = wrapLine(paragraph, used, size, available);
      for (const line of lines) {
        ensure(step);
        if (line.length > 0) {
          page.drawText(line, {
            x: BUNDLE_MARGIN_PT + indent,
            y,
            size,
            font: used,
            color,
          });
        }
        y -= step;
      }
    }
  };

  const drawSectionHeading = (title: string) => {
    ensure(30);
    y -= 6;
    page.drawLine({
      start: { x: BUNDLE_MARGIN_PT, y: y + 10 },
      end: { x: width - BUNDLE_MARGIN_PT, y: y + 10 },
      thickness: 0.6,
      color: ruleColor,
    });
    drawText(title, 12, bold, ink);
    y -= 2;
  };

  const orgDisplay = bundle.organisation.tradingName
    ? `${bundle.organisation.tradingName} (${bundle.organisation.legalName})`
    : bundle.organisation.legalName;

  drawText(orgDisplay, 13, bold, ink);
  drawText('Personal Information Access Bundle (APP 12)', 16, bold, ink);
  drawText(
    `Application ${bundle.application.reference} · Generated ${formatDate(bundle.generatedAt)}`,
    9.5,
    font,
    muted,
  );
  y -= 6;

  drawText(bundle.notice.statement, 9.5, font, ink);
  y -= 4;
  drawText(bundle.notice.correctionAndComplaint, 9, font, muted);

  const hasDeceasedMaterial =
    bundle.notice.deceasedNamesIncluded ||
    bundle.evidence.some((item) => item.containsDeceasedPerson) ||
    (bundle.familyLinks?.some((link) => link.relativeDeceased) ?? false);
  if (hasDeceasedMaterial) {
    y -= 4;
    drawText(
      `Cultural safety notice: ${bundle.notice.deceasedWarning}`,
      9.5,
      bold,
      accent,
    );
  }

  if (bundle.application.communicationsPaused) {
    y -= 2;
    drawText(
      `Communications pause active: ${communicationPauseLabel(bundle.application.communicationsPauseReason)} (since ${formatDate(bundle.application.communicationsPausedAt)}). Check cultural protocols before contacting the applicant or family.`,
      9.5,
      bold,
      accent,
    );
  }

  // 1. Application summary & intake
  drawSectionHeading('1. Application details');
  drawText(`Applicant name: ${bundle.application.applicantName}`, BODY_SIZE, bold);
  drawText(`Reference: ${bundle.application.reference}`);
  if (bundle.application.externalReference) {
    drawText(`External reference: ${bundle.application.externalReference}`);
  }
  drawText(
    `Status: ${bundle.application.status} · Priority: ${bundle.application.priority}`,
  );
  drawText(`Created: ${formatDate(bundle.application.createdAt)}`);
  if (bundle.application.submittedAt) {
    drawText(`Submitted: ${formatDate(bundle.application.submittedAt)}`);
  }
  if (bundle.application.decidedAt) {
    drawText(`Decided: ${formatDate(bundle.application.decidedAt)}`);
  }
  if (bundle.application.withdrawnAt) {
    drawText(
      `Withdrawn: ${formatDate(bundle.application.withdrawnAt)}${
        bundle.application.withdrawnReason
          ? ` — ${bundle.application.withdrawnReason}`
          : ''
      }`,
    );
  }
  if (bundle.application.closedAt) {
    drawText(`Closed: ${formatDate(bundle.application.closedAt)}`);
  }
  if (bundle.application.intake !== null && bundle.application.intake !== undefined) {
    y -= 2;
    drawText('Recorded intake information:', BODY_SIZE, bold);
    for (const line of formatStructuredValue(bundle.application.intake)) {
      drawText(line, 9.5, font, ink, 10);
    }
  }

  // 2. Status history
  drawSectionHeading('2. Status history');
  if (bundle.statusHistory.length === 0) {
    drawText('No status history recorded.', 9.5, font, muted);
  } else {
    for (const entry of bundle.statusHistory) {
      const transition = entry.fromStatus
        ? `${entry.fromStatus} -> ${entry.toStatus}`
        : entry.toStatus;
      drawText(
        `${formatDate(entry.createdAt)} · ${transition} (${entry.action})`,
        9.5,
        font,
        ink,
        6,
      );
    }
  }

  // 3. Shared notes
  drawSectionHeading('3. Applicant-visible notes');
  if (bundle.sharedNotes.length === 0) {
    drawText('No applicant-visible notes recorded.', 9.5, font, muted);
  } else {
    for (const note of bundle.sharedNotes) {
      drawText(formatDate(note.createdAt), 9, bold, muted);
      drawText(note.body, BODY_SIZE, font, ink, 8);
      y -= 3;
    }
  }

  // 4. Supporting documents metadata
  drawSectionHeading('4. Supporting documents (metadata)');
  if (bundle.evidence.length === 0) {
    drawText('No supporting documents recorded.', 9.5, font, muted);
  } else {
    for (const item of bundle.evidence) {
      const meta = [
        item.classification ? `type: ${item.classification}` : null,
        `status: ${item.status}`,
        item.receiptChannel && item.receivedOn
          ? `received ${item.receiptChannel} on ${item.receivedOn}`
          : null,
        item.containsDeceasedPerson ? 'WARNING: may contain deceased person' : null,
      ]
        .filter(Boolean)
        .join(' · ');
      drawText(item.fileName, BODY_SIZE, bold, ink, 6);
      drawText(`${meta} · recorded ${formatDate(item.createdAt)}`, 9, font, muted, 12);
    }
  }

  // 5. Evidence requests
  drawSectionHeading('5. Evidence requests');
  if (bundle.evidenceRequests.length === 0) {
    drawText('No evidence requests recorded.', 9.5, font, muted);
  } else {
    for (const request of bundle.evidenceRequests) {
      drawText(`${request.description} [${request.status}]`, BODY_SIZE, font, ink, 6);
      const dates = [
        `Requested ${formatDate(request.createdAt)}`,
        request.dueAt ? `Due ${formatDate(request.dueAt)}` : null,
        request.fulfilledAt ? `Fulfilled ${formatDate(request.fulfilledAt)}` : null,
        request.cancelledAt ? `Cancelled ${formatDate(request.cancelledAt)}` : null,
      ]
        .filter(Boolean)
        .join(' · ');
      drawText(dates, 9, font, muted, 12);
    }
  }

  // 6. Linked form submissions
  drawSectionHeading('6. Linked form submissions');
  if (bundle.formResponses.length === 0) {
    drawText('No form submissions linked to this application.', 9.5, font, muted);
  } else {
    for (const response of bundle.formResponses) {
      drawText(
        `${response.formTitle} · Submitted ${formatDate(response.submittedAt)}`,
        BODY_SIZE,
        bold,
      );
      if (response.respondentName || response.respondentEmail) {
        drawText(
          `Respondent: ${[response.respondentName, response.respondentEmail].filter(Boolean).join(' · ')}`,
          9,
          font,
          muted,
          8,
        );
      }
      if (response.noticeAcknowledgedAt) {
        drawText(
          `Privacy notice acknowledged: ${formatDate(response.noticeAcknowledgedAt)}${
            response.noticeVersion ? ` (version ${response.noticeVersion})` : ''
          }`,
          9,
          font,
          muted,
          8,
        );
      }
      for (const line of formatStructuredValue(response.answers)) {
        drawText(line, 9.5, font, ink, 10);
      }
      y -= 3;
    }
  }

  // 7. Family links
  drawSectionHeading('7. Family links');
  if (bundle.familyLinks === null) {
    drawText(
      'Not included in this export: genealogy records require family-link read permission.',
      9.5,
      font,
      muted,
    );
  } else if (bundle.familyLinks.length === 0) {
    drawText('No family links recorded.', 9.5, font, muted);
  } else {
    for (const link of bundle.familyLinks) {
      const details = [
        `${link.relationship}: ${link.relativeName}`,
        link.community ? `Community: ${link.community}` : null,
        `Status: ${link.status}`,
        link.relativeDeceased ? 'Deceased: yes' : null,
      ]
        .filter(Boolean)
        .join(' · ');
      drawText(details, 9.5, font, ink, 6);
    }
  }

  // 8. Finalised decisions
  drawSectionHeading('8. Finalised committee decisions');
  if (bundle.decisions.length === 0) {
    drawText('No finalised decisions recorded.', 9.5, font, muted);
  } else {
    for (const decision of bundle.decisions) {
      drawText(
        `Outcome: ${decision.finalOutcome ?? 'Not recorded'} · Finalised ${formatDate(decision.finalisedAt)}`,
        BODY_SIZE,
        bold,
        ink,
        6,
      );
      if (decision.rationale) {
        drawText(decision.rationale, 9.5, font, ink, 12);
      }
    }
  }

  // 9. Issued certificates
  drawSectionHeading('9. Certificates');
  if (bundle.certificates.length === 0) {
    drawText('No issued certificates recorded.', 9.5, font, muted);
  } else {
    for (const certificate of bundle.certificates) {
      drawText(
        `${certificate.reference} · Status: ${certificate.status}`,
        BODY_SIZE,
        bold,
        ink,
        6,
      );
      const dates = [
        certificate.signedAt ? `Signed ${formatDate(certificate.signedAt)}` : null,
        certificate.revokedAt ? `Revoked ${formatDate(certificate.revokedAt)}` : null,
        certificate.revokedReason ? `Reason: ${certificate.revokedReason}` : null,
      ]
        .filter(Boolean)
        .join(' · ');
      if (dates) drawText(dates, 9, font, muted, 12);
    }
  }

  // 10. Sent correspondence
  drawSectionHeading('10. Sent correspondence');
  if (bundle.sentCorrespondence.length === 0) {
    drawText('No sent correspondence recorded.', 9.5, font, muted);
  } else {
    for (const item of bundle.sentCorrespondence) {
      drawText(
        `${item.subject ?? item.kind} (${item.channel}) · Sent ${formatDate(item.sentAt)}`,
        BODY_SIZE,
        bold,
      );
      if (item.body) {
        drawText(item.body, 9.5, font, ink, 8);
      }
      y -= 3;
    }
  }

  // 11. Consent records
  drawSectionHeading('11. Consent records');
  if (bundle.consentRecords.length === 0) {
    drawText(
      'No electronic consent records linked to this application.',
      9.5,
      font,
      muted,
    );
  } else {
    for (const consent of bundle.consentRecords) {
      drawText(
        `${consent.purpose} · Status: ${consent.status} · Method: ${consent.method} · Granted ${formatDate(consent.grantedAt)}`,
        BODY_SIZE,
        bold,
        ink,
        6,
      );
      const extras = [
        consent.wordingVersion ? `Wording v${consent.wordingVersion}` : null,
        consent.guardianRelationship
          ? `Guardian/rep: ${consent.guardianRelationship}`
          : null,
        consent.expiresAt ? `Expires ${formatDate(consent.expiresAt)}` : null,
        consent.revokedAt ? `Withdrawn ${formatDate(consent.revokedAt)}` : null,
        consent.notes ? `Notes: ${consent.notes}` : null,
      ]
        .filter(Boolean)
        .join(' · ');
      if (extras) drawText(extras, 9, font, muted, 12);
    }
  }

  // 12. Scope and excluded records
  drawSectionHeading('12. Scope and excluded records');
  drawText(`Tables covered: ${bundle.tablesCovered.join(', ')}`, 9, font, ink);
  for (const omitted of bundle.omittedSections) {
    drawText(`Excluded (${omitted.section}): ${omitted.explanation}`, 9, font, muted, 6);
  }

  // Footer on every page
  const pages = doc.getPages();
  const safeRef = sanitizeForFont(bundle.application.reference, font);
  pages.forEach((p, index) => {
    const leftLabel = `Personal Information Access Bundle — ${safeRef}`;
    const rightLabel = `Page ${index + 1} of ${pages.length}`;
    const rightWidth = font.widthOfTextAtSize(rightLabel, 8.5);
    p.drawText(leftLabel, {
      x: BUNDLE_MARGIN_PT,
      y: BUNDLE_MARGIN_PT - 14,
      size: 8.5,
      font,
      color: muted,
    });
    p.drawText(rightLabel, {
      x: width - BUNDLE_MARGIN_PT - rightWidth,
      y: BUNDLE_MARGIN_PT - 14,
      size: 8.5,
      font,
      color: muted,
    });
  });

  const bytes = await doc.save();
  return Buffer.from(bytes);
}
