import {
  AlertTriangle,
  CheckCircle2,
  Clock,
  Loader2,
  RefreshCw,
  XCircle,
} from 'lucide-react';
import { useCallback, useEffect, useRef, useState } from 'react';
import { Alert } from '@/components/ui/alert';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Textarea } from '@/components/ui/textarea';
import { IMPORT_BATCH_SIZE, MAX_IMPORT_CSV_ROWS } from '@/domains/imports/parse-lines';
import { decodeImportFile, IMPORT_ENCODING_MESSAGE } from '@/domains/imports/read-file';
import { staffJson } from '@/components/staff-tools/request';

const MAX_UPLOAD_BYTES = 5 * 1024 * 1024;
const POLL_INTERVAL_MS = 1500;
const MAX_DISPLAYED_FAILURES = 50;

const PRIORITIES = ['low', 'normal', 'high'] as const;
type Priority = (typeof PRIORITIES)[number];

const HISTORICAL_STATUSES = [
  'draft',
  'submitted',
  'under_review',
  'in_review',
  'intake_review',
  'awaiting_evidence',
  'ready_for_committee',
  'in_committee',
  'approved',
  'confirmed',
  'not_approved',
  'not_confirmed',
  'withdrawn',
  'closed',
] as const;
type HistoricalStatus = (typeof HISTORICAL_STATUSES)[number];

const CONTROL_CHARS = /[\u0000-\u001F\u007F]/;
const DAMAGED_NAME = /\uFFFD|(?:^|\p{L})\?\p{L}/u;
const ISO_DATE_RE =
  /^\d{4}-\d{2}-\d{2}(?:T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2}))?$/;

type ColumnRole =
  | 'name'
  | 'priority'
  | 'externalReference'
  | 'historicalStatus'
  | 'legacyCertificateNumber'
  | 'legacyIssuedAt'
  | 'legacyIssuedBy';

type Separator = ',' | '\t';

interface ImportRowPayload {
  applicantName: string;
  priority?: Priority;
  externalReference?: string;
  historicalStatus?: HistoricalStatus;
  legacyCertificateNumber?: string;
  legacyIssuedAt?: string;
  legacyIssuedBy?: string;
}

interface ParsedImportLineError {
  line: number;
  message: string;
}

interface ImportFailure {
  index: number;
  error: string;
}

interface SyncImportResponse {
  dryRun: boolean;
  total: number;
  created: number;
  skipped?: number;
  failures: ImportFailure[];
  async?: false;
}

type ImportJobStatus = 'queued' | 'processing' | 'completed' | 'failed';

interface ImportJob {
  id: string;
  jobId?: string;
  async?: true;
  status: ImportJobStatus;
  total: number;
  processed: number;
  created: number;
  skipped: number;
  failed: number;
  failures: ImportFailure[];
  lastError?: string | null;
  startedAt?: string | null;
  completedAt?: string | null;
  createdAt: string;
  updatedAt: string;
}

interface ImportJobListResponse {
  jobs: ImportJob[];
}

function isImportJobResponse(res: SyncImportResponse | ImportJob): res is ImportJob {
  return 'status' in res && typeof res.status === 'string' && 'id' in res;
}

function detectSeparator(text: string): Separator {
  const first = text
    .split(/\r\n|\r|\n/)
    .find((line) => line.trim().length > 0 && !line.trim().startsWith('#'));
  return first?.replace(/"[^"]*"?/g, '').includes('\t') ? '\t' : ',';
}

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
  if (
    normalized === 'historicalstatus' ||
    normalized === 'status' ||
    normalized === 'legacystatus'
  ) {
    return 'historicalStatus';
  }
  if (
    normalized === 'legacycertificatenumber' ||
    normalized === 'certificatenumber' ||
    normalized === 'certnumber' ||
    normalized === 'legacycertnumber' ||
    normalized === 'legacycertificate'
  ) {
    return 'legacyCertificateNumber';
  }
  if (
    normalized === 'legacyissuedat' ||
    normalized === 'issuedat' ||
    normalized === 'issueddate' ||
    normalized === 'certificateissuedat' ||
    normalized === 'legacyissuedate'
  ) {
    return 'legacyIssuedAt';
  }
  if (
    normalized === 'legacyissuedby' ||
    normalized === 'issuedby' ||
    normalized === 'issuingorganisation' ||
    normalized === 'legacyissuer'
  ) {
    return 'legacyIssuedBy';
  }
  return null;
}

function detectHeaderMapping(cells: string[]): Record<ColumnRole, number> | null {
  if (cells.length < 2 || cells.length > 7) return null;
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
    historicalStatus: mapping.historicalStatus ?? -1,
    legacyCertificateNumber: mapping.legacyCertificateNumber ?? -1,
    legacyIssuedAt: mapping.legacyIssuedAt ?? -1,
    legacyIssuedBy: mapping.legacyIssuedBy ?? -1,
  };
}

function isValidIsoDate(value: string): boolean {
  if (!ISO_DATE_RE.test(value)) return false;
  const parsed = Date.parse(value);
  return !Number.isNaN(parsed);
}

function parseImportRowsV2(
  rawText: string,
  maxRows: number,
): {
  rows: ImportRowPayload[];
  errors: ParsedImportLineError[];
  historicalCount: number;
  legacyCertificateCount: number;
} {
  const text = rawText.startsWith('\uFEFF') ? rawText.slice(1) : rawText;
  const rows: ImportRowPayload[] = [];
  const errors: ParsedImportLineError[] = [];
  let historicalCount = 0;
  let legacyCertificateCount = 0;
  const separator = detectSeparator(text);
  const records = splitCsvRecords(text, separator);
  let headerChecked = false;
  let columns: Record<ColumnRole, number> = {
    name: 0,
    priority: 1,
    externalReference: 2,
    historicalStatus: 3,
    legacyCertificateNumber: 4,
    legacyIssuedAt: 5,
    legacyIssuedBy: 6,
  };

  const cellAt = (cells: string[], idx: number): string =>
    idx >= 0 ? (cells[idx] ?? '').trim() : '';

  for (const record of records) {
    const lineNumber = record.line;
    const { cells, unclosedQuote } = parseCsvLine(record.text, separator);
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

    if (cells.length > 7) {
      errors.push({
        line: lineNumber,
        message:
          'Use up to seven columns: Name, Priority, External reference, Historical status, Legacy certificate number, Legacy issued at, Legacy issued by. Wrap names containing commas in quotes.',
      });
      continue;
    }

    const applicantName = cellAt(cells, columns.name);
    const priorityText = cellAt(cells, columns.priority).toLowerCase();
    const externalReference = cellAt(cells, columns.externalReference);
    const historicalStatusText = cellAt(cells, columns.historicalStatus)
      .toLowerCase()
      .replace(/[\s-]+/g, '_');
    const legacyCertificateNumber = cellAt(cells, columns.legacyCertificateNumber);
    const legacyIssuedAt = cellAt(cells, columns.legacyIssuedAt);
    const legacyIssuedBy = cellAt(cells, columns.legacyIssuedBy);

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

    if (externalReference.length > 120 || CONTROL_CHARS.test(externalReference)) {
      errors.push({
        line: lineNumber,
        message:
          'External reference must be 120 characters or fewer without control characters.',
      });
      continue;
    }

    if (
      historicalStatusText.length > 0 &&
      !HISTORICAL_STATUSES.includes(historicalStatusText as HistoricalStatus)
    ) {
      errors.push({
        line: lineNumber,
        message:
          'Historical status must be draft, submitted, under_review, approved, not_approved, withdrawn, or closed.',
      });
      continue;
    }

    if (
      legacyCertificateNumber.length > 120 ||
      CONTROL_CHARS.test(legacyCertificateNumber)
    ) {
      errors.push({
        line: lineNumber,
        message:
          'Legacy certificate number must be 120 characters or fewer without control characters.',
      });
      continue;
    }

    if (
      legacyCertificateNumber.length > 0 &&
      (historicalStatusText === 'not_approved' ||
        historicalStatusText === 'not_confirmed' ||
        historicalStatusText === 'withdrawn')
    ) {
      errors.push({
        line: lineNumber,
        message:
          'A legacy certificate number cannot be attached to a not_approved or withdrawn record.',
      });
      continue;
    }

    if (legacyIssuedAt.length > 0 && !isValidIsoDate(legacyIssuedAt)) {
      errors.push({
        line: lineNumber,
        message: 'Legacy issued at must be a valid YYYY-MM-DD or ISO-8601 date.',
      });
      continue;
    }

    if (legacyIssuedBy.length > 200 || CONTROL_CHARS.test(legacyIssuedBy)) {
      errors.push({
        line: lineNumber,
        message:
          'Legacy issued by must be 200 characters or fewer without control characters.',
      });
      continue;
    }

    const row: ImportRowPayload = { applicantName };
    if (priorityText.length > 0) row.priority = priorityText as Priority;
    if (externalReference.length > 0) row.externalReference = externalReference;
    if (historicalStatusText.length > 0) {
      row.historicalStatus = historicalStatusText as HistoricalStatus;
      if (historicalStatusText !== 'draft') historicalCount += 1;
    }
    if (legacyCertificateNumber.length > 0) {
      row.legacyCertificateNumber = legacyCertificateNumber;
      legacyCertificateCount += 1;
    }
    if (legacyIssuedAt.length > 0) row.legacyIssuedAt = legacyIssuedAt;
    if (legacyIssuedBy.length > 0) row.legacyIssuedBy = legacyIssuedBy;

    rows.push(row);
  }

  if (rows.length > maxRows) {
    errors.push({
      line: 0,
      message: `Import up to ${maxRows.toLocaleString('en-AU')} applications at a time.`,
    });
  }

  return { rows, errors, historicalCount, legacyCertificateCount };
}

function renderJobBadge(status: ImportJobStatus) {
  switch (status) {
    case 'queued':
      return (
        <Badge tone="neutral" icon={Clock}>
          Queued
        </Badge>
      );
    case 'processing':
      return (
        <Badge tone="info" icon={Loader2}>
          Processing
        </Badge>
      );
    case 'completed':
      return (
        <Badge tone="success" icon={CheckCircle2}>
          Completed
        </Badge>
      );
    case 'failed':
      return (
        <Badge tone="destructive" icon={XCircle}>
          Failed
        </Badge>
      );
  }
}

function formatJobTimestamp(iso: string): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return iso;
  return date.toLocaleString('en-AU', {
    dateStyle: 'medium',
    timeStyle: 'short',
  });
}

export function ImportsPanel() {
  const [text, setText] = useState('');
  const [fileName, setFileName] = useState<string | null>(null);
  const [dryRun, setDryRun] = useState(true);
  const [runInBackground, setRunInBackground] = useState(false);
  const [busy, setBusy] = useState(false);
  const [progress, setProgress] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [lineErrors, setLineErrors] = useState<readonly string[]>([]);
  const [result, setResult] = useState<SyncImportResponse | null>(null);
  const [previewMeta, setPreviewMeta] = useState<{
    historicalCount: number;
    legacyCertificateCount: number;
  } | null>(null);
  const [activeJob, setActiveJob] = useState<ImportJob | null>(null);
  const [recentJobs, setRecentJobs] = useState<ImportJob[]>([]);
  const [refreshingJobs, setRefreshingJobs] = useState(false);
  const pollTimerRef = useRef<number | null>(null);

  const loadRecentJobs = useCallback(async () => {
    setRefreshingJobs(true);
    try {
      const response = await fetch('/api/imports/applications/jobs', {
        headers: { Accept: 'application/json' },
      });
      if (!response.ok) return;
      const data = (await response.json()) as ImportJobListResponse;
      if (Array.isArray(data.jobs)) {
        setRecentJobs(data.jobs);
      }
    } catch {
      // Ignore background list errors during initial render/offline state.
    } finally {
      setRefreshingJobs(false);
    }
  }, []);

  useEffect(() => {
    void loadRecentJobs();
  }, [loadRecentJobs]);

  useEffect(() => {
    if (
      !activeJob ||
      (activeJob.status !== 'queued' && activeJob.status !== 'processing')
    ) {
      return;
    }

    let cancelled = false;
    const jobId = activeJob.id;

    const poll = async () => {
      try {
        const response = await fetch(
          `/api/imports/applications/jobs/${encodeURIComponent(jobId)}`,
          { headers: { Accept: 'application/json' } },
        );
        if (!response.ok || cancelled) return;
        const updated = (await response.json()) as ImportJob;
        if (cancelled) return;
        setActiveJob(updated);
        setRecentJobs((prev) => {
          const exists = prev.some((j) => j.id === updated.id);
          return exists
            ? prev.map((j) => (j.id === updated.id ? updated : j))
            : [updated, ...prev];
        });
        if (updated.status === 'queued' || updated.status === 'processing') {
          pollTimerRef.current = window.setTimeout(() => {
            void poll();
          }, POLL_INTERVAL_MS);
        }
      } catch {
        if (!cancelled) {
          pollTimerRef.current = window.setTimeout(() => {
            void poll();
          }, POLL_INTERVAL_MS * 2);
        }
      }
    };

    pollTimerRef.current = window.setTimeout(() => {
      void poll();
    }, POLL_INTERVAL_MS);

    return () => {
      cancelled = true;
      if (pollTimerRef.current !== null) {
        window.clearTimeout(pollTimerRef.current);
        pollTimerRef.current = null;
      }
    };
  }, [activeJob?.id, activeJob?.status]);

  async function onChooseFile(file: File | null) {
    if (!file) return;
    setError(null);
    setLineErrors([]);
    setResult(null);
    setPreviewMeta(null);
    if (file.size > MAX_UPLOAD_BYTES) {
      setError('Upload a CSV or text file of 5 MB or smaller.');
      return;
    }
    try {
      const content = decodeImportFile(new Uint8Array(await file.arrayBuffer()));
      if (content === null) {
        setError(IMPORT_ENCODING_MESSAGE);
        return;
      }
      setText(content);
      setFileName(file.name);
    } catch {
      setError('That file could not be read. Check the file and try again.');
    }
  }

  const jobPercent =
    activeJob && activeJob.total > 0
      ? Math.min(100, Math.round((activeJob.processed / activeJob.total) * 100))
      : 0;

  return (
    <div className="grid gap-6">
      <form
        className="grid gap-4"
        onSubmit={async (event) => {
          event.preventDefault();
          setError(null);
          setLineErrors([]);
          setResult(null);
          setPreviewMeta(null);
          setProgress(null);

          const parsed = parseImportRowsV2(text, MAX_IMPORT_CSV_ROWS);
          if (parsed.errors.length > 0 || parsed.rows.length === 0) {
            setLineErrors(
              parsed.rows.length === 0 && parsed.errors.length === 0
                ? ['Add at least one name.']
                : parsed.errors
                    .slice(0, MAX_DISPLAYED_FAILURES)
                    .map((item) =>
                      item.line > 0 ? `Line ${item.line}: ${item.message}` : item.message,
                    ),
            );
            return;
          }

          setBusy(true);
          try {
            if (dryRun) {
              setProgress(`Checking ${parsed.rows.length.toLocaleString('en-AU')} rows…`);
              const response = await staffJson<SyncImportResponse>(
                '/api/imports/applications',
                'POST',
                {
                  rows: parsed.rows,
                  dryRun: true,
                },
              );
              setPreviewMeta({
                historicalCount: parsed.historicalCount,
                legacyCertificateCount: parsed.legacyCertificateCount,
              });
              setResult(response);
              return;
            }

            const useAsync = runInBackground || parsed.rows.length > IMPORT_BATCH_SIZE;
            setProgress(
              useAsync
                ? `Queuing background import for ${parsed.rows.length.toLocaleString('en-AU')} rows…`
                : `Importing ${parsed.rows.length.toLocaleString('en-AU')} rows…`,
            );

            const response = await staffJson<SyncImportResponse | ImportJob>(
              '/api/imports/applications',
              'POST',
              {
                rows: parsed.rows,
                dryRun: false,
                ...(useAsync ? { async: true } : {}),
              },
            );

            if (isImportJobResponse(response)) {
              setActiveJob(response);
              setRecentJobs((prev) => [
                response,
                ...prev.filter((j) => j.id !== response.id),
              ]);
            } else {
              setPreviewMeta({
                historicalCount: parsed.historicalCount,
                legacyCertificateCount: parsed.legacyCertificateCount,
              });
              setResult(response);
            }
          } catch (caught) {
            setError(
              caught instanceof Error ? caught.message : 'That could not be saved.',
            );
          } finally {
            setBusy(false);
            setProgress(null);
          }
        }}
      >
        <div className="grid gap-2">
          <Label htmlFor="import-csv-file">Upload CSV or text file (optional)</Label>
          <p id="import-csv-file-help" className="text-muted-foreground text-sm">
            Accepts CSV or plain text up to 5,000 rows (5 MB max). Batches over 100 rows
            automatically run in the background in 100-row chunks. From Excel, save as
            “CSV UTF-8” so letters such as ŋ are kept. Optional columns: Name, Priority,
            External reference, Historical status, Legacy certificate number, Legacy
            issued at, Legacy issued by.
          </p>
          <Input
            id="import-csv-file"
            type="file"
            accept=".csv,.txt,text/csv,text/plain"
            aria-describedby="import-csv-file-help"
            disabled={busy}
            onChange={(event) => void onChooseFile(event.target.files?.[0] ?? null)}
          />
          {fileName ? (
            <p className="text-muted-foreground text-xs" role="status">
              Loaded {fileName}. Review the rows below and run a dry-run check first.
            </p>
          ) : null}
        </div>

        <div className="grid gap-2">
          <Label htmlFor="import-lines">Applications to import</Label>
          <p id="import-lines-help" className="text-muted-foreground text-sm">
            One person per line or CSV with headers. Supported historical statuses:{' '}
            <code>draft</code>, <code>submitted</code>, <code>under_review</code>,{' '}
            <code>approved</code>, <code>not_approved</code>, <code>withdrawn</code>,{' '}
            <code>closed</code>. Any historical record or pre-BlakPath certificate is
            tagged as an imported legacy human record (issued before BlakPath) — BlakPath
            never determines Aboriginality. Lines starting with # are ignored.
          </p>
          <Textarea
            id="import-lines"
            aria-describedby="import-lines-help"
            value={text}
            rows={8}
            disabled={busy}
            placeholder={
              'Name,Priority,External reference,Historical status,Legacy certificate number,Legacy issued at,Legacy issued by\n"Yolŋu Elder",normal,LEGACY-001,approved,OLD-COA-2019-01,2019-06-15,"Local Aboriginal Land Council"'
            }
            onChange={(event) => setText(event.target.value)}
            required
          />
        </div>

        <div className="grid gap-2">
          <label className="flex items-start gap-2 text-sm">
            <input
              type="checkbox"
              className="mt-1 size-4"
              checked={dryRun}
              disabled={busy}
              onChange={(event) => setDryRun(event.target.checked)}
            />
            <span>
              Check only, do not create applications (dry-run validation report)
            </span>
          </label>
          {!dryRun ? (
            <label className="flex items-start gap-2 text-sm">
              <input
                type="checkbox"
                className="mt-1 size-4"
                checked={runInBackground}
                disabled={busy}
                onChange={(event) => setRunInBackground(event.target.checked)}
              />
              <span>
                Run as background job (automatic for more than 100 rows; shows live chunk
                progress)
              </span>
            </label>
          ) : null}
        </div>

        <div>
          <Button type="submit" disabled={busy}>
            {busy
              ? (progress ?? 'Working…')
              : dryRun
                ? 'Check import'
                : 'Import applications'}
          </Button>
        </div>

        {lineErrors.length > 0 ? (
          <Alert role="alert" tone="destructive" title="Import needs another look">
            <ul className="list-disc pl-5">
              {lineErrors.map((item) => (
                <li key={item}>{item}</li>
              ))}
            </ul>
          </Alert>
        ) : null}

        {error ? (
          <Alert role="alert" tone="destructive" title="Import not completed">
            {error}
          </Alert>
        ) : null}

        {result ? (
          <Alert
            tone={result.failures.length > 0 ? 'warning' : 'success'}
            title={result.dryRun ? 'Dry-run validation report' : 'Import finished'}
          >
            <p>
              {result.dryRun
                ? `Checked ${result.total.toLocaleString('en-AU')} rows: ${Math.max(0, result.total - result.failures.length - (result.skipped ?? 0)).toLocaleString('en-AU')} ready to import, ${(result.skipped ?? 0).toLocaleString('en-AU')} duplicate or already imported (will be skipped), ${result.failures.length.toLocaleString('en-AU')} invalid. Nothing was created.`
                : `Imported ${result.created.toLocaleString('en-AU')} of ${result.total.toLocaleString('en-AU')} applications${result.skipped ? ` (${result.skipped.toLocaleString('en-AU')} skipped as already imported)` : ''}.`}
            </p>
            {previewMeta &&
            (previewMeta.historicalCount > 0 ||
              previewMeta.legacyCertificateCount > 0) ? (
              <p className="mt-1 text-xs">
                Includes {previewMeta.historicalCount.toLocaleString('en-AU')} historical
                status record(s) and{' '}
                {previewMeta.legacyCertificateCount.toLocaleString('en-AU')} pre-BlakPath
                legacy certificate(s) — all tagged “Imported legacy human record (issued
                before BlakPath)”.
              </p>
            ) : null}
            {result.failures.length > 0 ? (
              <ul className="mt-2 list-disc pl-5">
                {result.failures.slice(0, MAX_DISPLAYED_FAILURES).map((failure) => (
                  <li key={`${failure.index}-${failure.error}`}>
                    Row {failure.index + 1}: {failure.error}
                  </li>
                ))}
                {result.failures.length > MAX_DISPLAYED_FAILURES ? (
                  <li>
                    And{' '}
                    {(result.failures.length - MAX_DISPLAYED_FAILURES).toLocaleString(
                      'en-AU',
                    )}{' '}
                    more row issues.
                  </li>
                ) : null}
              </ul>
            ) : null}
          </Alert>
        ) : null}
      </form>

      {activeJob ? (
        <Card aria-live="polite">
          <CardHeader className="flex flex-row items-center justify-between gap-2">
            <CardTitle className="text-base">Background import job</CardTitle>
            {renderJobBadge(activeJob.status)}
          </CardHeader>
          <CardContent className="grid gap-3 text-sm">
            <div className="grid gap-1.5">
              <div className="flex items-center justify-between text-xs">
                <span>
                  Processed {activeJob.processed.toLocaleString('en-AU')} of{' '}
                  {activeJob.total.toLocaleString('en-AU')} rows
                </span>
                <span>{jobPercent}%</span>
              </div>
              <div
                role="progressbar"
                aria-label="Import job progress"
                aria-valuemin={0}
                aria-valuemax={activeJob.total}
                aria-valuenow={activeJob.processed}
                className="bg-muted h-2.5 w-full overflow-hidden rounded-full"
              >
                <div
                  className="bg-primary h-full transition-all"
                  style={{ width: `${jobPercent}%` }}
                />
              </div>
            </div>

            <dl className="grid grid-cols-2 gap-3 sm:grid-cols-4">
              <div>
                <dt className="text-muted-foreground text-xs">Created</dt>
                <dd className="font-semibold">
                  {activeJob.created.toLocaleString('en-AU')}
                </dd>
              </div>
              <div>
                <dt className="text-muted-foreground text-xs">Skipped (duplicates)</dt>
                <dd className="font-semibold">
                  {activeJob.skipped.toLocaleString('en-AU')}
                </dd>
              </div>
              <div>
                <dt className="text-muted-foreground text-xs">Failed</dt>
                <dd className="font-semibold">
                  {activeJob.failed.toLocaleString('en-AU')}
                </dd>
              </div>
              <div>
                <dt className="text-muted-foreground text-xs">Started</dt>
                <dd className="font-medium">
                  {formatJobTimestamp(activeJob.startedAt ?? activeJob.createdAt)}
                </dd>
              </div>
            </dl>

            {activeJob.lastError ? (
              <Alert tone="destructive" role="alert" title="Job error">
                {activeJob.lastError}
              </Alert>
            ) : null}

            {activeJob.failures.length > 0 ? (
              <Alert tone="warning" title="Rows that could not be imported">
                <ul className="list-disc pl-5">
                  {activeJob.failures.slice(0, MAX_DISPLAYED_FAILURES).map((failure) => (
                    <li key={`${failure.index}-${failure.error}`}>
                      Row {failure.index + 1}: {failure.error}
                    </li>
                  ))}
                  {activeJob.failures.length > MAX_DISPLAYED_FAILURES ? (
                    <li>
                      And{' '}
                      {(
                        activeJob.failures.length - MAX_DISPLAYED_FAILURES
                      ).toLocaleString('en-AU')}{' '}
                      more row issues.
                    </li>
                  ) : null}
                </ul>
              </Alert>
            ) : null}
          </CardContent>
        </Card>
      ) : null}

      {recentJobs.length > 0 ? (
        <Card>
          <CardHeader className="flex flex-row items-center justify-between gap-2">
            <CardTitle className="text-base">Recent background imports</CardTitle>
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={refreshingJobs}
              onClick={() => void loadRecentJobs()}
            >
              <RefreshCw className="mr-1.5 size-3.5" aria-hidden="true" />
              Refresh
            </Button>
          </CardHeader>
          <CardContent className="grid gap-2">
            <ul className="divide-y">
              {recentJobs.slice(0, 10).map((job) => (
                <li
                  key={job.id}
                  className="flex flex-wrap items-center justify-between gap-2 py-2 text-sm"
                >
                  <div className="flex items-center gap-2">
                    {renderJobBadge(job.status)}
                    <span>
                      {job.created.toLocaleString('en-AU')} created,{' '}
                      {job.skipped.toLocaleString('en-AU')} skipped,{' '}
                      {job.failed.toLocaleString('en-AU')} failed (
                      {job.processed.toLocaleString('en-AU')}/
                      {job.total.toLocaleString('en-AU')})
                    </span>
                  </div>
                  <div className="flex items-center gap-2">
                    <span className="text-muted-foreground text-xs">
                      {formatJobTimestamp(job.createdAt)}
                    </span>
                    <Button
                      type="button"
                      variant="ghost"
                      size="sm"
                      onClick={() => setActiveJob(job)}
                    >
                      {job.failed > 0 ? (
                        <AlertTriangle className="mr-1 size-3.5" aria-hidden="true" />
                      ) : null}
                      Inspect
                    </Button>
                  </div>
                </li>
              ))}
            </ul>
          </CardContent>
        </Card>
      ) : null}
    </div>
  );
}
