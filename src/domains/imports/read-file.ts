/**
 * Read an uploaded import file as text, or null when its encoding would damage
 * names.
 *
 * Excel's plain "CSV" option on Windows does not save UTF-8. It has already
 * replaced letters such as ŋ with `?`, so guessing that encoding here would let
 * wrong names through looking right. The person needs to save the file again.
 */
export function decodeImportFile(bytes: Uint8Array): string | null {
  const encoding =
    bytes[0] === 0xff && bytes[1] === 0xfe
      ? 'utf-16le'
      : bytes[0] === 0xfe && bytes[1] === 0xff
        ? 'utf-16be'
        : 'utf-8';
  try {
    return new TextDecoder(encoding, { fatal: true }).decode(bytes);
  } catch {
    return null;
  }
}

export const IMPORT_ENCODING_MESSAGE =
  'This file is not saved as UTF-8, so some letters in names would be wrong. In Excel, choose Save As, then “CSV UTF-8 (Comma delimited)”, and upload it again.';
