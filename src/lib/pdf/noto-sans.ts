import { readFile } from 'node:fs/promises';
import { join } from 'node:path';
import * as fontkitNamespace from '@pdf-lib/fontkit';
import type { PDFDocument, PDFFont } from 'pdf-lib';

/**
 * Shared Unicode Noto Sans font loader for pdf-lib documents (certificates and
 * printed correspondence letters).
 *
 * Standard PDF fonts only encode WinAnsi and cannot represent characters used
 * in many Aboriginal and Torres Strait Islander names and orthographies (such
 * as Yolŋu Matha `ŋ` / `Ŋ`, macrons, or curly apostrophes). Embedding subsetted
 * Noto Sans preserves those characters accurately in every generated PDF.
 */

type FontkitInstance = Parameters<PDFDocument['registerFontkit']>[0];

/** `@pdf-lib/fontkit` types omit the default export the package actually ships. */
function loadFontkit(): FontkitInstance {
  const ns = fontkitNamespace as unknown as FontkitInstance & {
    default?: FontkitInstance;
  };
  if (typeof ns.create === 'function') return ns;
  if (ns.default && typeof ns.default.create === 'function') return ns.default;
  throw new Error('PDF font engine failed to load.');
}

let fontBytes: Promise<{ regular: Buffer; bold: Buffer }> | undefined;

function loadFontBytes(): Promise<{ regular: Buffer; bold: Buffer }> {
  fontBytes ??= (async () => {
    const dir = join(process.cwd(), 'src/domains/certificates/fonts');
    const [regular, bold] = await Promise.all([
      readFile(join(dir, 'NotoSans-Regular.ttf')),
      readFile(join(dir, 'NotoSans-Bold.ttf')),
    ]);
    return { regular, bold };
  })().catch((error: unknown) => {
    fontBytes = undefined;
    throw error;
  });
  return fontBytes;
}

/** Register fontkit and embed subsetted Noto Sans Regular + Bold on `doc`. */
export async function embedNotoSans(
  doc: PDFDocument,
): Promise<{ regular: PDFFont; bold: PDFFont }> {
  doc.registerFontkit(loadFontkit());
  const { regular: regularBytes, bold: boldBytes } = await loadFontBytes();
  const [regular, bold] = await Promise.all([
    doc.embedFont(new Uint8Array(regularBytes), { subset: true }),
    doc.embedFont(new Uint8Array(boldBytes), { subset: true }),
  ]);
  return { regular, bold };
}

/**
 * Replace only characters that `font` cannot encode (such as emoji or ASCII
 * control codes) while preserving every Unicode character supported by the
 * embedded font (including `ŋ`, `Ŋ`, macrons, and typographic punctuation).
 */
export function sanitizeForFont(text: string, font: PDFFont): string {
  const supported = new Set(font.getCharacterSet());
  const normalized = text.replace(/\r\n?/g, '\n').normalize('NFC');
  let out = '';
  for (const ch of normalized) {
    if (ch === '\n') {
      out += '\n';
      continue;
    }
    if (ch === '\t') {
      out += '  ';
      continue;
    }
    const code = ch.codePointAt(0) ?? 0;
    if (code < 0x20 || code === 0x7f) {
      continue;
    }
    out += supported.has(code) ? ch : '?';
  }
  return out;
}
