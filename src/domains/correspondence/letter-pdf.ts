import { PDFDocument, rgb, type PDFFont } from 'pdf-lib';
import { embedNotoSans, sanitizeForFont } from '@/lib/pdf/noto-sans';

/**
 * Printed-letter PDF.
 *
 * One or more A4 pages of the letter a staff member is about to post.
 * Embeds subsetted Noto Sans so Aboriginal and Torres Strait Islander names
 * and orthographies (such as `ŋ`, `Ŋ`, macrons, and curly apostrophes) render
 * accurately without WinAnsi replacement, and breaks long unbroken tokens so
 * portal links and long names stay within the page margins.
 */

export const LETTER_PAGE_WIDTH_PT = 595.28;
export const LETTER_PAGE_HEIGHT_PT = 841.89;
export const LETTER_MARGIN_PT = 56;

const LINE_HEIGHT_PT = 15;
const FOOTER_RESERVE_PT = 24;

export interface LetterPdfInput {
  readonly organisationName: string;
  readonly subject: string;
  readonly body: string;
  readonly applicationReference: string;
}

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

/** Render a printed correspondence letter to A4 PDF bytes. */
export async function renderLetterPdf(input: LetterPdfInput): Promise<Buffer> {
  const doc = await PDFDocument.create();
  const { regular: font, bold } = await embedNotoSans(doc);
  const ink = rgb(0.13, 0.12, 0.11);
  const muted = rgb(0.4, 0.38, 0.36);

  const organisationName = sanitizeForFont(input.organisationName, bold);
  const subject = sanitizeForFont(input.subject, bold);
  const body = sanitizeForFont(input.body, font);
  const reference = sanitizeForFont(input.applicationReference, font);

  let page = doc.addPage([LETTER_PAGE_WIDTH_PT, LETTER_PAGE_HEIGHT_PT]);
  let { width, height } = page.getSize();
  const maxWidth = width - LETTER_MARGIN_PT * 2;
  const bottomLimit = LETTER_MARGIN_PT + FOOTER_RESERVE_PT;
  let y = height - LETTER_MARGIN_PT;

  const ensure = (needed: number) => {
    if (y - needed >= bottomLimit) return;
    page = doc.addPage([LETTER_PAGE_WIDTH_PT, LETTER_PAGE_HEIGHT_PT]);
    ({ width, height } = page.getSize());
    y = height - LETTER_MARGIN_PT;
  };

  const draw = (text: string, size: number, used = font, color = ink) => {
    const step = Math.max(LINE_HEIGHT_PT, size + 4);
    const lines = wrapLine(text, used, size, maxWidth);
    for (const line of lines) {
      ensure(step);
      if (line.length > 0) {
        page.drawText(line, { x: LETTER_MARGIN_PT, y, size, font: used, color });
      }
      y -= step;
    }
  };

  draw(organisationName, 14, bold);
  y -= 6;
  draw(subject, 16, bold);
  y -= 4;
  draw(`Application ${reference}`, 10, font, muted);
  y -= 12;
  for (const paragraph of body.split('\n')) {
    draw(paragraph, 11);
  }

  const pages = doc.getPages();
  if (pages.length > 1) {
    pages.forEach((p, index) => {
      const label = `Page ${index + 1} of ${pages.length}`;
      const labelWidth = font.widthOfTextAtSize(label, 9);
      p.drawText(label, {
        x: width - LETTER_MARGIN_PT - labelWidth,
        y: LETTER_MARGIN_PT - 12,
        size: 9,
        font,
        color: muted,
      });
    });
  }

  const bytes = await doc.save();
  return Buffer.from(bytes);
}
