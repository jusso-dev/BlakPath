/**
 * Turn a plain-text or RFC 4180 CSV import into application rows.
 *
 * Supports one person per line (`Name`, `Name, priority`, or
 * `Name, priority, externalReference`), quoted CSV fields containing commas or
 * escaped quotes (`""`), UTF-8 BOM, `#` comments, and optional header rows
 * (`Name, Priority`, `Name, Priority, External reference`, or camelCase/snake_case
 * equivalents in any column order). Rows copied from a spreadsheet are separated by
 * tabs instead of commas, and are read the same way.
 *
 * Nothing here creates or decides an application — the import service writes
 * imported matters as drafts.
 */

const PRIORITIES = ['low', 'normal', 'high'] as const;
type Priority = (typeof PRIORITIES)[number];

/** Match `externalReferenceSchema` — reject ASCII control characters (tabs, newlines, NUL). */
const EXTERNAL_REF_CONTROL_CHARS = /[\u0000-\u001F\u007F]/;

export const IMPORT_BATCH_SIZE = 100;
export const MAX_IMPORT_CSV_ROWS = 5_000;

export interface ImportLineRow {
  applicantName: string;
  priority?: Priority;
  externalReference?: string;
}

export interface ImportLineError {
  line: number;
  message: string;
}

export interface ParseApplicationImportOptions {
  /** Maximum accepted rows (defaults to 100 for single-batch callers; CSV UI supports up to 5,000). */
  maxRows?: number;
}

type ColumnRole = 'name' | 'priority' | 'externalReference';

type Separator = ',' | '\t';

/** Tabs when the first row has one outside quotes, as a spreadsheet copy does. */
function detectSeparator(text: string): Separator {
  const first = text
    .split(/\r\n|\r|\n/)
    .find((line) => line.trim().length > 0 && !line.trim().startsWith('#'));
  return first?.replace(/"[^"]*"?/g, '').includes('\t') ? '\t' : ',';
}

/**
 * Signs that a name was damaged before it got here: the character decoders put in
 * place of bytes they cannot read, or a `?` where a letter belongs, which is what
 * Excel writes for letters such as ŋ in an older format.
 */
const DAMAGED_NAME = /\uFFFD|(?:^|\p{L})\?\p{L}/u;

function parseCsvLine(
  line: string,
  separator: Separator,
): { cells: string[]; unclosedQuote: boolean } {
  const cells: string[] = [];
  let current = '';
  let inQuotes = false;

  for (let i = 0; i < line.length; i += 1) {
    const ch = line[i]!;
    if (inQuotes) {
      if (ch === '"') {
        if (line[i + 1] === '"') {
          current += '"';
          i += 1;
        } else {
          inQuotes = false;
        }
      } else {
        current += ch;
      }
      continue;
    }

    if (ch === separator) {
      cells.push(current.trim());
      current = '';
      continue;
    }
    if (ch === '"' && current.trim().length === 0) {
      inQuotes = true;
      current = '';
      continue;
    }
    current += ch;
  }

  cells.push(current.trim());
  return { cells, unclosedQuote: inQuotes };
}

function classifyHeaderCell(raw: string): ColumnRole | null {
  const normalized = raw
    .trim()
    .toLowerCase()
    .replace(/[\s_-]+/g, '');
  if (
    normalized === 'name' ||
    normalized === 'applicantname' ||
    normalized === 'fullname'
  ) {
    return 'name';
  }
  if (normalized === 'priority') return 'priority';
  if (
    normalized === 'externalreference' ||
    normalized === 'externalref' ||
    normalized === 'legacyreference' ||
    normalized === 'legacyid' ||
    normalized === 'reference'
  ) {
    return 'externalReference';
  }
  return null;
}

function detectHeaderMapping(cells: string[]): Record<ColumnRole, number> | null {
  if (cells.length < 2 || cells.length > 3) return null;
  const mapping: Partial<Record<ColumnRole, number>> = {};
  for (let i = 0; i < cells.length; i += 1) {
    const role = classifyHeaderCell(cells[i] ?? '');
    if (!role || mapping[role] !== undefined) return null;
    mapping[role] = i;
  }
  if (mapping.name === undefined) return null;
  return {
    name: mapping.name,
    priority: mapping.priority ?? -1,
    externalReference: mapping.externalReference ?? -1,
  };
}

/**
 * Split RFC 4180 CSV text into logical records while keeping line breaks that
 * occur inside quoted fields intact, and preserving the 1-based physical line
 * number where each record begins. Comment lines starting with `#` outside
 * quotes are skipped cleanly without entering quote mode.
 */
function splitCsvRecords(
  text: string,
  separator: Separator,
): Array<{ line: number; text: string }> {
  const records: Array<{ line: number; text: string }> = [];
  let current = '';
  let recordStartLine = 1;
  let physicalLine = 1;
  let inQuotes = false;
  let i = 0;

  while (i < text.length) {
    // At the start of a new logical record, skip blank or `#`-comment physical lines.
    if (!inQuotes && current.length === 0) {
      let lineEnd = i;
      while (lineEnd < text.length && text[lineEnd] !== '\n' && text[lineEnd] !== '\r') {
        lineEnd += 1;
      }
      const lineTrimmed = text.slice(i, lineEnd).trim();
      if (lineTrimmed.length === 0 || lineTrimmed.startsWith('#')) {
        i = lineEnd;
        if (text[i] === '\r' && text[i + 1] === '\n') i += 2;
        else if (text[i] === '\r' || text[i] === '\n') i += 1;
        physicalLine += 1;
        recordStartLine = physicalLine;
        continue;
      }
      recordStartLine = physicalLine;
    }

    const ch = text[i]!;
    if (inQuotes) {
      if (ch === '"') {
        if (text[i + 1] === '"') {
          current += '""';
          i += 2;
          continue;
        }
        inQuotes = false;
        current += ch;
        i += 1;
        continue;
      }
      if (ch === '\r' && text[i + 1] === '\n') {
        current += '\n';
        physicalLine += 1;
        i += 2;
        continue;
      }
      if (ch === '\r' || ch === '\n') {
        current += '\n';
        physicalLine += 1;
        i += 1;
        continue;
      }
      current += ch;
      i += 1;
      continue;
    }

    if (ch === '\r' && text[i + 1] === '\n') {
      records.push({ line: recordStartLine, text: current });
      current = '';
      physicalLine += 1;
      recordStartLine = physicalLine;
      i += 2;
      continue;
    }
    if (ch === '\r' || ch === '\n') {
      records.push({ line: recordStartLine, text: current });
      current = '';
      physicalLine += 1;
      recordStartLine = physicalLine;
      i += 1;
      continue;
    }
    if (ch === '"') {
      // Only enter quoted-field mode at the beginning of a cell (matching parseCsvLine).
      const cellPrefix = current.slice(current.lastIndexOf(separator) + 1);
      if (cellPrefix.trim().length === 0) {
        inQuotes = true;
      }
    }
    current += ch;
    i += 1;
  }

  if (current.length > 0) {
    records.push({ line: recordStartLine, text: current });
  }
  return records;
}

export function parseApplicationImportLines(
  rawText: string,
  options?: ParseApplicationImportOptions,
): {
  rows: ImportLineRow[];
  errors: ImportLineError[];
} {
  const maxRows = options?.maxRows ?? IMPORT_BATCH_SIZE;
  const text = rawText.startsWith('\uFEFF') ? rawText.slice(1) : rawText;
  const rows: ImportLineRow[] = [];
  const errors: ImportLineError[] = [];
  const separator = detectSeparator(text);
  const records = splitCsvRecords(text, separator);
  let headerChecked = false;
  let columns: Record<ColumnRole, number> = {
    name: 0,
    priority: 1,
    externalReference: 2,
  };

  for (const record of records) {
    const lineNumber = record.line;
    const rawLine = record.text;

    const { cells, unclosedQuote } = parseCsvLine(rawLine, separator);
    if (unclosedQuote) {
      errors.push({
        line: lineNumber,
        message: 'Check quoted text on this line — a closing quote is missing.',
      });
      headerChecked = true;
      continue;
    }

    if (!headerChecked) {
      headerChecked = true;
      const detected = detectHeaderMapping(cells);
      if (detected) {
        columns = detected;
        continue;
      }
    }

    if (cells.length > 3) {
      errors.push({
        line: lineNumber,
        message:
          'Use up to three columns: Name, Priority, External reference. Wrap names containing commas in quotes.',
      });
      continue;
    }

    const applicantName = (columns.name >= 0 ? (cells[columns.name] ?? '') : '').trim();
    const priorityText = (columns.priority >= 0 ? (cells[columns.priority] ?? '') : '')
      .trim()
      .toLowerCase();
    const externalReference = (
      columns.externalReference >= 0 ? (cells[columns.externalReference] ?? '') : ''
    ).trim();

    if (applicantName.length === 0 || applicantName.length > 200) {
      errors.push({
        line: lineNumber,
        message: 'Enter a name of 1 to 200 characters.',
      });
      continue;
    }

    if (DAMAGED_NAME.test(applicantName)) {
      errors.push({
        line: lineNumber,
        message: `Check the name “${applicantName}”. Some letters look lost. Correct it here, or save the file as CSV UTF-8 and upload it again.`,
      });
      continue;
    }

    if (priorityText.length > 0 && !PRIORITIES.includes(priorityText as Priority)) {
      errors.push({
        line: lineNumber,
        message: 'Priority must be low, normal or high.',
      });
      continue;
    }

    if (externalReference.length > 120) {
      errors.push({
        line: lineNumber,
        message: 'External reference must be 120 characters or fewer.',
      });
      continue;
    }

    if (EXTERNAL_REF_CONTROL_CHARS.test(externalReference)) {
      errors.push({
        line: lineNumber,
        message: 'External reference cannot contain control characters.',
      });
      continue;
    }

    const row: ImportLineRow = { applicantName };
    if (priorityText.length > 0) row.priority = priorityText as Priority;
    if (externalReference.length > 0) row.externalReference = externalReference;
    rows.push(row);
  }

  if (rows.length > maxRows) {
    errors.push({
      line: 0,
      message: `Import up to ${maxRows.toLocaleString('en-AU')} applications at a time.`,
    });
  }

  return { rows, errors };
}
