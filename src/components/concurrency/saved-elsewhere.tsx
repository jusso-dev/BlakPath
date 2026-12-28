'use client';

import { useState, type ReactNode } from 'react';
import { Alert } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';

/**
 * Tracks which saved copy a person's edits started from.
 *
 * `saved` is the revision the page currently holds. When a save is refused the
 * caller fetches the newer copy. `overtaken` is true once the page holds a copy
 * other than the one that was refused, including when it arrived first. The next
 * save then replaces that copy, because the person can see it.
 */
export function useSavedRevision(saved: string) {
  const [startedFrom, setStartedFrom] = useState(saved);
  const [refused, setRefused] = useState(false);
  const overtaken = refused && startedFrom !== saved;
  const seenRevision = overtaken ? saved : startedFrom;
  return {
    refused,
    overtaken,
    seenRevision,
    refuse: () => {
      setStartedFrom(seenRevision);
      setRefused(true);
    },
    startFrom: (revision: string) => {
      setStartedFrom(revision);
      setRefused(false);
    },
  };
}

/** Says a save was refused, then shows the copy someone else saved. */
export function SavedElsewhere({
  what,
  overtaken,
  saving,
  onDiscard,
  children,
}: {
  what: 'form' | 'template' | 'section' | 'role' | 'event' | 'meeting' | 'task';
  overtaken: boolean;
  /** A save is under way, so it is not yet known which copy will be kept. */
  saving: boolean;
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
            <Button
              type="button"
              size="sm"
              variant="outline"
              disabled={saving}
              onClick={onDiscard}
            >
              Discard mine and use this one
            </Button>
          </div>
        </section>
      ) : null}
    </div>
  );
}
