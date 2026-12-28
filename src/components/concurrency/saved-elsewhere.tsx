'use client';

import { useState, type ReactNode } from 'react';
import { Alert } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';

/**
 * Tracks which saved copy a person's edits started from.
 *
 * `saved` is the revision the page currently holds. After a save is refused the
 * caller refreshes the page; once the newer copy arrives, `overtaken` is true
 * and the next save replaces that copy, because the person can now see it.
 */
export function useSavedRevision(saved: string) {
  const [startedFrom, setStartedFrom] = useState(saved);
  const [refusedAt, setRefusedAt] = useState<string | null>(null);
  const overtaken = refusedAt !== null && refusedAt !== saved;
  return {
    refused: refusedAt !== null,
    overtaken,
    seenRevision: overtaken ? saved : startedFrom,
    refuse: () => setRefusedAt(saved),
    startFrom: (revision: string) => {
      setStartedFrom(revision);
      setRefusedAt(null);
    },
  };
}

/** Says a save was refused, then shows the copy someone else saved. */
export function SavedElsewhere({
  what,
  overtaken,
  onDiscard,
  children,
}: {
  what: 'form' | 'template' | 'section';
  overtaken: boolean;
  onDiscard: () => void;
  /** The newer saved copy. */
  children: ReactNode;
}) {
  return (
    <div className="flex flex-col gap-3">
      <Alert tone="warning" role="alert" title={`Someone else changed this ${what}`}>
        They saved it after you opened this page, so your changes were not saved. Your
        changes are still here.
      </Alert>
      {overtaken ? (
        <section
          aria-label={`Saved ${what}`}
          className="border-border flex flex-col gap-3 rounded-lg border p-4 text-sm"
        >
          <p className="font-semibold">The {what} as it is saved now</p>
          {children}
          <div>
            <Button type="button" size="sm" variant="outline" onClick={onDiscard}>
              Discard mine and use this one
            </Button>
          </div>
        </section>
      ) : null}
    </div>
  );
}
