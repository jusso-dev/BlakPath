import { createHash } from 'node:crypto';

/**
 * Names one saved copy of some content. An editing page sends back the revision
 * it started from, so a save made from an out-of-date page can be refused.
 *
 * It depends only on the content. Publishing a form or re-encrypting a template
 * changes the row but not the wording, and must not turn a person's save away.
 */
export function contentRevision(parts: readonly unknown[]): string {
  return createHash('sha256').update(JSON.stringify(parts), 'utf8').digest('hex');
}
