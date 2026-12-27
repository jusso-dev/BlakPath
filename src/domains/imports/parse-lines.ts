/**
 * Turn a plain-text or RFC 4180 CSV import into application rows.
 *
 * Supports one person per line (`Name`, `Name, priority`, or
 * `Name, priority, externalReference`), quoted CSV fields containing commas or
 * escaped quotes (`""`), UTF-8 BOM, `#` comments, and optional header rows
 * (`Name, Priority`, `Name, Priority, External reference`, or camelCase/snake_case
 * equivalents in any column order).
 *
 * Nothing here creates or decides an application — the import service writes
 * imported matters as drafts.
 */

const PRIORITIES = ['low', 'normal', 'high'] as const;
type Priority = (typeof PRIORITIES)[number];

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

function parseCsvLine(line: string): { cells: string[]; unclosedQuote: boolean } {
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

    if (ch === ',') {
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
  const lines = text.split(/\r?\n/);
  let headerChecked = false;
  let columns: Record<ColumnRole, number> = {
    name: 0,
    priority: 1,
    externalReference: 2,
  };

  for (let index = 0; index < lines.length; index += 1) {
    const lineNumber = index + 1;
    const rawLine = lines[index] ?? '';
    const trimmed = rawLine.trim();
    if (trimmed.length === 0 || trimmed.startsWith('#')) continue;

    const { cells, unclosedQuote } = parseCsvLine(rawLine);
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
