import { execFileSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { describe, expect, it } from 'vitest';
import { isMutationOriginExempt } from '@/lib/http/mutation-guard';

/**
 * The proxy refuses a change request without a JSON content type, even one with
 * no body, such as a delete. Page tests stub `fetch`, so they never meet the
 * proxy and a button that is always refused still passes. This reads every
 * request the pages make instead.
 */
const root = join(dirname(fileURLToPath(import.meta.url)), '../..');

/** The text from `open` up to its matching close bracket. */
function balanced(source: string, open: number): string {
  const pairs: Record<string, string> = { '(': ')', '{': '}' };
  const start = source[open] ?? '';
  const end = pairs[start];
  let depth = 0;
  for (let index = open; index < source.length; index += 1) {
    if (source[index] === start) depth += 1;
    if (source[index] === end) depth -= 1;
    if (depth === 0) return source.slice(open, index + 1);
  }
  throw new Error('Unbalanced source.');
}

/** Every change request in a file that the guard would refuse. */
function refusedRequests(source: string): string[] {
  const refused: string[] = [];
  for (const match of source.matchAll(/\bfetch\(/g)) {
    const call = balanced(source, match.index + 'fetch'.length);
    const url = /^\(\s*[`']([^`'$]*)/.exec(call)?.[1] ?? '';
    if (url && (!url.startsWith('/api/') || isMutationOriginExempt(url))) continue;
    // Files go straight to storage with a signed link, not through the proxy.
    if (/^\(\s*\w+(\.\w+)*\.upload\.url\b/.test(call)) continue;

    // Options built just above the call, as in `fetch(url, init)`.
    const name = /,\s*(\w+)\s*,?\s*\)$/.exec(call)?.[1];
    const built = name
      ? source.lastIndexOf(`const ${name}: RequestInit = {`, match.index)
      : -1;
    const options = built < 0 ? call : balanced(source, source.indexOf('{', built));
    if (!/\bmethod\b/.test(options) || /method: '(GET|HEAD)'/.test(options)) continue;

    const always = /(^|[\s,{])headers: \{[^}]*'Content-Type': 'application\/json'/;
    const onlySometimes = /\?\s*\{\s*headers:/;
    if (!always.test(options) || onlySometimes.test(options)) {
      const line = source.slice(0, match.index).split('\n').length;
      refused.push(`line ${line}: ${call.replace(/\s+/g, ' ').slice(0, 90)}`);
    }
  }
  return refused;
}

describe('change requests from pages', () => {
  it('always send the content type the proxy requires', () => {
    const files = execFileSync(
      'git',
      ['ls-files', 'src/components', 'src/app', 'src/lib'],
      {
        cwd: root,
        encoding: 'utf8',
      },
    )
      .split('\n')
      .filter((file) => /\.tsx?$/.test(file) && !file.startsWith('src/app/api/'));
    const problems: string[] = [];
    let checked = 0;
    for (const file of files) {
      const source = readFileSync(join(root, file), 'utf8');
      // Only code that runs in the browser goes through the proxy.
      if (!/^'use client';/m.test(source) && !file.startsWith('src/components/'))
        continue;
      if (/\bfetch\(/.test(source)) checked += 1;
      problems.push(...refusedRequests(source).map((problem) => `${file} ${problem}`));
    }
    expect(checked).toBeGreaterThan(20);
    expect(problems).toEqual([]);
  });

  it('spots each way of leaving it out', () => {
    const json = "headers: { 'Content-Type': 'application/json' }";
    expect(refusedRequests("fetch('/api/a', { method: 'DELETE' })")).toHaveLength(1);
    expect(
      refusedRequests('fetch(url, { method, ...(b ? { headers: h } : {}) })'),
    ).toHaveLength(1);
    expect(
      refusedRequests(`fetch(url, { method, ...(b ? { ${json}, body } : {}) })`),
    ).toHaveLength(1);
    expect(
      refusedRequests('const init: RequestInit = { method };\nfetch(url, init)'),
    ).toHaveLength(1);

    expect(refusedRequests(`fetch('/api/a', { method: 'POST', ${json} })`)).toEqual([]);
    expect(
      refusedRequests(`const init: RequestInit = { method, ${json} };\nfetch(url, init)`),
    ).toEqual([]);
    expect(refusedRequests("fetch('/api/a')")).toEqual([]);
    expect(refusedRequests("fetch('/api/public/x', { method: 'POST' })")).toEqual([]);
    expect(refusedRequests("fetch(file.upload.url, { method: 'PUT' })")).toEqual([]);
  });
});
