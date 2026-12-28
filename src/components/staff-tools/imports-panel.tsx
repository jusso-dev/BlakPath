'use client';

import { useState } from 'react';
import { Alert } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Textarea } from '@/components/ui/textarea';
import {
  IMPORT_BATCH_SIZE,
  MAX_IMPORT_CSV_ROWS,
  parseApplicationImportLines,
} from '@/domains/imports/parse-lines';
import { decodeImportFile, IMPORT_ENCODING_MESSAGE } from '@/domains/imports/read-file';
import { staffJson } from '@/components/staff-tools/request';

interface ImportResponse {
  dryRun: boolean;
  total: number;
  created: number;
  skipped?: number;
  failures: { index: number; error: string }[];
}

export function ImportsPanel() {
  const [text, setText] = useState('');
  const [fileName, setFileName] = useState<string | null>(null);
  const [dryRun, setDryRun] = useState(true);
  const [busy, setBusy] = useState(false);
  const [progress, setProgress] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [lineErrors, setLineErrors] = useState<readonly string[]>([]);
  const [result, setResult] = useState<ImportResponse | null>(null);

  async function onChooseFile(file: File | null) {
    if (!file) return;
    setError(null);
    setLineErrors([]);
    setResult(null);
    if (file.size > 2 * 1024 * 1024) {
      setError('Upload a CSV or text file of 2 MB or smaller.');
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

  return (
    <form
      className="grid gap-4"
      onSubmit={async (event) => {
        event.preventDefault();
        setError(null);
        setLineErrors([]);
        setResult(null);
        setProgress(null);
        const parsed = parseApplicationImportLines(text, {
          maxRows: MAX_IMPORT_CSV_ROWS,
        });
        if (parsed.errors.length > 0 || parsed.rows.length === 0) {
          setLineErrors(
            parsed.rows.length === 0 && parsed.errors.length === 0
              ? ['Add at least one name.']
              : parsed.errors.map((item) =>
                  item.line > 0 ? `Line ${item.line}: ${item.message}` : item.message,
                ),
          );
          return;
        }

        const totalBatches = Math.ceil(parsed.rows.length / IMPORT_BATCH_SIZE);
        setBusy(true);
        let total = 0;
        let created = 0;
        let skipped = 0;
        let sawSkipped = false;
        let completedRows = 0;
        let currentBatch = 0;
        let currentOffset = 0;
        const failures: ImportResponse['failures'] = [];
        try {
          const seenDryRunRefs = new Set<string>();

          for (let batch = 0; batch < totalBatches; batch += 1) {
            currentBatch = batch;
            const offset = batch * IMPORT_BATCH_SIZE;
            currentOffset = offset;
            const rawChunk = parsed.rows.slice(offset, offset + IMPORT_BATCH_SIZE);
            const chunk = dryRun
              ? rawChunk.filter((row) => {
                  if (!row.externalReference) return true;
                  sawSkipped = true;
                  if (seenDryRunRefs.has(row.externalReference)) {
                    skipped += 1;
                    total += 1;
                    return false;
                  }
                  seenDryRunRefs.add(row.externalReference);
                  return true;
                })
              : rawChunk;
            if (chunk.length === 0) {
              completedRows = offset + rawChunk.length;
              continue;
            }
            if (totalBatches > 1) {
              setProgress(
                `${dryRun ? 'Checking' : 'Importing'} batch ${batch + 1} of ${totalBatches}…`,
              );
            }
            const response = await staffJson<ImportResponse>(
              '/api/imports/applications',
              'POST',
              {
                rows: chunk,
                dryRun,
              },
            );
            total += response.total;
            created += response.created;
            if (typeof response.skipped === 'number') {
              sawSkipped = true;
              skipped += response.skipped;
            }
            for (const failure of response.failures) {
              failures.push({ index: offset + failure.index, error: failure.error });
            }
            completedRows = offset + rawChunk.length;
          }

          setResult({
            dryRun,
            total,
            created,
            ...(sawSkipped ? { skipped } : {}),
            failures,
          });
        } catch (caught) {
          const baseMessage =
            caught instanceof Error ? caught.message : 'That could not be saved.';
          if (completedRows > 0) {
            const batchEnd = Math.min(
              currentOffset + IMPORT_BATCH_SIZE,
              parsed.rows.length,
            );
            setResult({
              dryRun,
              total,
              created,
              ...(sawSkipped ? { skipped } : {}),
              failures,
            });
            setError(
              `Stopped at batch ${currentBatch + 1} of ${totalBatches} (rows ${currentOffset + 1}–${batchEnd}): ${baseMessage} Rows 1–${completedRows} were already processed — remove completed rows or include external references before retrying.`,
            );
          } else {
            setError(baseMessage);
          }
        } finally {
          setBusy(false);
          setProgress(null);
        }
      }}
    >
      <div className="grid gap-2">
        <Label htmlFor="import-csv-file">Upload CSV or text file (optional)</Label>
        <p id="import-csv-file-help" className="text-muted-foreground text-sm">
          Accepts CSV or plain text up to 5,000 rows (processed in 100-row batches). From
          Excel, save as “CSV UTF-8” so letters such as ŋ are kept. Optional columns:
          Name, Priority, External reference. Supplying an external reference prevents
          duplicates if you re-run the same file.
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
          One person per line: Name, optional priority (low, normal or high), and optional
          external reference. You can paste rows from a spreadsheet. In typed rows, wrap
          names containing commas in quotes. Lines starting with # are ignored. Imported
          applications start as drafts. Nothing is decided.
        </p>
        <Textarea
          id="import-lines"
          aria-describedby="import-lines-help"
          value={text}
          rows={8}
          disabled={busy}
          onChange={(event) => setText(event.target.value)}
          required
        />
      </div>
      <label className="flex items-start gap-2 text-sm">
        <input
          type="checkbox"
          className="mt-1 size-4"
          checked={dryRun}
          disabled={busy}
          onChange={(event) => setDryRun(event.target.checked)}
        />
        <span>Check only, do not create applications</span>
      </label>
      <Button type="submit" disabled={busy}>
        {busy
          ? (progress ?? 'Working…')
          : dryRun
            ? 'Check import'
            : 'Import applications'}
      </Button>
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
        <Alert tone={result.failures.length > 0 ? 'warning' : 'success'}>
          {result.dryRun
            ? `Check finished. ${result.total - result.failures.length - (result.skipped ?? 0)} of ${result.total} names are ready to import${result.skipped ? ` (${result.skipped} already imported or duplicate external references will be skipped)` : ''}. Nothing was created.`
            : `Created ${result.created} of ${result.total} applications as drafts${result.skipped ? ` (${result.skipped} skipped as already imported)` : ''}.`}
          {result.failures.length > 0 ? (
            <ul className="mt-2 list-disc pl-5">
              {result.failures.map((failure) => (
                <li key={`${failure.index}-${failure.error}`}>
                  Row {failure.index + 1}: {failure.error}
                </li>
              ))}
            </ul>
          ) : null}
        </Alert>
      ) : null}
    </form>
  );
}
