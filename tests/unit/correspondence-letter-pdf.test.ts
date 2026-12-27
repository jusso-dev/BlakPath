import { createRequire } from 'node:module';
import { pathToFileURL } from 'node:url';
import { describe, expect, it } from 'vitest';
import {
  getDocument,
  GlobalWorkerOptions,
  type PDFPageProxy,
} from 'pdfjs-dist/legacy/build/pdf.mjs';
import { LETTER_MARGIN_PT, renderLetterPdf } from '@/domains/correspondence/letter-pdf';

const require = createRequire(import.meta.url);
GlobalWorkerOptions.workerSrc = pathToFileURL(
  require.resolve('pdfjs-dist/legacy/build/pdf.worker.mjs'),
).href;

interface TextRun {
  str: string;
  x: number;
  y: number;
  width: number;
}

function isTextItem(
  item: unknown,
): item is { str: string; width: number; transform: number[] } {
  if (typeof item !== 'object' || item === null) return false;
  if (!('str' in item) || !('width' in item) || !('transform' in item)) return false;
  return (
    typeof item.str === 'string' &&
    typeof item.width === 'number' &&
    Array.isArray(item.transform)
  );
}

async function readPages(
  pdf: Buffer,
): Promise<Array<{ width: number; runs: TextRun[]; text: string }>> {
  const doc = await getDocument({
    data: new Uint8Array(pdf),
    disableFontFace: true,
    isEvalSupported: false,
    useSystemFonts: false,
    verbosity: 0,
  }).promise;
  const pages: Array<{ width: number; runs: TextRun[]; text: string }> = [];
  for (let i = 1; i <= doc.numPages; i += 1) {
    const page: PDFPageProxy = await doc.getPage(i);
    const width = page.getViewport({ scale: 1 }).width;
    const content = await page.getTextContent();
    const runs: TextRun[] = [];
    for (const item of content.items) {
      if (!isTextItem(item) || item.str.length === 0) continue;
      const x = item.transform[4];
      const y = item.transform[5];
      if (x === undefined || y === undefined) continue;
      runs.push({ str: item.str, x, y, width: item.width });
    }
    const text = runs.map((run) => run.str).join('');
    pages.push({ width, runs, text });
  }
  return pages;
}

describe('correspondence printed letter PDF', () => {
  it('preserves Aboriginal names and Unicode orthographies instead of replacing with ?', async () => {
    const pdf = await renderLetterPdf({
      organisationName: 'Yolŋu Region Aboriginal Corporation — Galiwin’ku',
      subject: 'Confirmation update for Ŋarritj Djalu',
      body: 'Dear Ŋarritj,\n\nWe have recorded your application from Galiwin’ku — thank you.\nMacrons ā ē ī ō ū remain intact.',
      applicationReference: 'APP-2026-YOL001',
    });

    const pages = await readPages(pdf);
    expect(pages).toHaveLength(1);
    const fullText = pages[0]!.text;
    expect(fullText).toContain('Yolŋu');
    expect(fullText).toContain('Ŋarritj');
    expect(fullText).toContain('Galiwin’ku');
    expect(fullText).toContain('—');
    expect(fullText).toContain('ā ē ī ō ū');
    expect(fullText).not.toContain('?');
  });

  it('wraps long unbroken portal URLs and keeps every text run within A4 margins', async () => {
    const longUrl =
      'https://council.example.gov.au/correspondence/very-long-capability-token-0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789';
    const pdf = await renderLetterPdf({
      organisationName: 'Awabakal Land Council',
      subject: 'Your portal correspondence link',
      body: `Open your letter at:\n${longUrl}\n\nEmoji fallback test 🌿 stays safe.`,
      applicationReference: 'APP-2026-URL001',
    });

    const pages = await readPages(pdf);
    expect(pages.length).toBeGreaterThanOrEqual(1);
    for (const page of pages) {
      for (const run of page.runs) {
        expect(run.x).toBeGreaterThanOrEqual(LETTER_MARGIN_PT - 0.5);
        expect(run.x + run.width).toBeLessThanOrEqual(
          page.width - LETTER_MARGIN_PT + 0.5,
        );
      }
    }
    const compact = pages
      .map((p) => p.text)
      .join('')
      .replace(/\s+/g, '');
    expect(compact).toContain(longUrl);
  });

  it('paginates long letters cleanly with page-number footers', async () => {
    const longBody = Array.from(
      { length: 65 },
      (_, idx) =>
        `Paragraph ${idx + 1}: This is a recorded administrative correspondence line from the council office.`,
    ).join('\n');
    const pdf = await renderLetterPdf({
      organisationName: 'Wurundjeri Council',
      subject: 'Detailed committee correspondence',
      body: longBody,
      applicationReference: 'APP-2026-LONG01',
    });

    const pages = await readPages(pdf);
    expect(pages.length).toBeGreaterThan(1);
    expect(pages[0]!.text).toContain(`Page 1 of ${pages.length}`);
    expect(pages.at(-1)!.text).toContain(`Page ${pages.length} of ${pages.length}`);
    for (const page of pages) {
      for (const run of page.runs) {
        expect(run.x + run.width).toBeLessThanOrEqual(
          page.width - LETTER_MARGIN_PT + 0.5,
        );
      }
    }
  });
});
