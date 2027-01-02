'use client';

import { useState } from 'react';

/**
 * Tracks edits field by field, so a save sends only what the person changed and
 * a clash is refused instead of being written over.
 *
 * `saved` is the record as the page holds it now. When a save is refused the
 * caller fetches the newer copy. `overtaken` is true once the page holds a copy
 * other than the refused one. The next save then replaces it, because the person
 * can see it.
 */
export function useFieldEdits<T extends object>(saved: T, fields: readonly (keyof T)[]) {
  /** The record as it was when this person began. */
  const [base, setBase] = useState(saved);
  /** The saved copy the last save was checked against. */
  const [against, setAgainst] = useState(saved);
  /** Fields in saves that were refused. */
  const [attempted, setAttempted] = useState<readonly (keyof T)[]>([]);
  const [refused, setRefused] = useState(false);
  const overtaken = refused && fields.some((field) => saved[field] !== against[field]);
  const seen = overtaken ? saved : against;

  return {
    base,
    refused,
    overtaken,
    /** The copy the next save should be checked against. */
    seen,
    changesIn: (values: T): (keyof T)[] =>
      fields.filter(
        (field) =>
          (values[field] !== base[field] || attempted.includes(field)) &&
          !(overtaken && values[field] === saved[field]),
      ),
    refuse: (changes: readonly (keyof T)[]) => {
      setAgainst(seen);
      setAttempted((earlier) => [...earlier, ...changes]);
      setRefused(true);
    },
    /** Drop the edits and begin again from the copy the page holds now. */
    restart: () => {
      setBase(saved);
      setAgainst(saved);
      setAttempted([]);
      setRefused(false);
    },
  };
}
