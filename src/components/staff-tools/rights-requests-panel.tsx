'use client';

import { useRouter } from 'next/navigation';
import { useEffect, useRef, useState } from 'react';
import { callRightsRequests } from '@/components/staff-tools/rights-request-call';
import { RightsRequestDetailPanel } from '@/components/staff-tools/rights-request-detail';
import { RightsRequestForm } from '@/components/staff-tools/rights-request-form';
import {
  DueBadge,
  StatusBadge,
  subjectLabel,
} from '@/components/staff-tools/rights-request-labels';
import { nativeSelectClass } from '@/components/staff-tools/staff-tool-frame';
import { Alert } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import { Label } from '@/components/ui/label';
import { DUE_SOON_DAYS, formatCalendarDate } from '@/domains/rights-requests/due-date';
import type { RightsRequestFilters } from '@/domains/rights-requests/schemas';
import type {
  RightsRequestClientOption,
  RightsRequestDetail,
  RightsRequestListItem,
} from '@/domains/rights-requests/types';
import {
  RIGHTS_REQUEST_STATUSES,
  RIGHTS_REQUEST_STATUS_LABELS,
  RIGHTS_REQUEST_TYPES,
  RIGHTS_REQUEST_TYPE_LABELS,
} from '@/domains/rights-requests/vocabulary';

const ALL = 'all';

const FILTERS = [
  {
    key: 'type',
    label: 'Type',
    options: [
      { value: ALL, label: 'All types' },
      ...RIGHTS_REQUEST_TYPES.map((value) => ({
        value,
        label: RIGHTS_REQUEST_TYPE_LABELS[value],
      })),
    ],
  },
  {
    key: 'status',
    label: 'Status',
    options: [
      { value: ALL, label: 'All statuses' },
      { value: 'open', label: 'All open requests' },
      ...RIGHTS_REQUEST_STATUSES.map((value) => ({
        value,
        label: RIGHTS_REQUEST_STATUS_LABELS[value],
      })),
    ],
  },
  {
    key: 'due',
    label: 'Due date',
    options: [
      { value: ALL, label: 'Any due date' },
      { value: 'overdue', label: 'Overdue' },
      { value: 'due_soon', label: `Due in the next ${DUE_SOON_DAYS} days` },
    ],
  },
] as const;

type FilterKey = (typeof FILTERS)[number]['key'];

function countText(count: number, truncated: boolean): string {
  if (truncated)
    return `Showing the first ${count} requests. Use the filters to narrow the list.`;
  return count === 1 ? '1 request' : `${count} requests`;
}

/** The register: filter, open and log rights requests. */
export function RightsRequestsPanel({
  items,
  truncated,
  filters,
  clients,
  today,
}: {
  items: readonly RightsRequestListItem[];
  truncated: boolean;
  filters: RightsRequestFilters;
  clients: readonly RightsRequestClientOption[];
  today: string;
}) {
  const router = useRouter();
  const [chosen, setChosen] = useState<Record<FilterKey, string>>({
    type: filters.type ?? ALL,
    status: filters.status ?? ALL,
    due: filters.due ?? ALL,
  });
  const [formOpen, setFormOpen] = useState(false);
  /** Bumped after a request is logged, so the next form starts empty. */
  const [formKey, setFormKey] = useState(0);
  const [selected, setSelected] = useState<{
    request: RightsRequestDetail;
    notice: string | null;
  } | null>(null);
  const [opening, setOpening] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const listHeadingRef = useRef<HTMLHeadingElement>(null);
  const openerRef = useRef<HTMLButtonElement | null>(null);
  const errorRef = useRef<HTMLDivElement>(null);

  // The "Open" button is disabled while loading, which drops keyboard focus.
  useEffect(() => {
    if (error) errorRef.current?.focus();
  }, [error]);

  function applyFilters(next: Record<FilterKey, string>) {
    setChosen(next);
    const query = new URLSearchParams(
      Object.entries(next).filter(([, value]) => value !== ALL),
    ).toString();
    router.push(query ? `/rights-requests?${query}` : '/rights-requests', {
      scroll: false,
    });
  }

  async function openRequest(id: string) {
    setOpening(id);
    setError(null);
    try {
      setSelected({ request: await callRightsRequests(`/${id}`), notice: null });
    } catch (caught) {
      setError(
        caught instanceof Error ? caught.message : 'That request could not be opened.',
      );
    } finally {
      setOpening(null);
    }
  }

  function closeDetail() {
    setSelected(null);
    // Back to the button that opened it, unless the list has since changed.
    const opener = openerRef.current;
    if (opener?.isConnected) opener.focus();
    else listHeadingRef.current?.focus();
  }

  const filtered = Object.values(filters).some((value) => value !== undefined);

  return (
    <div className="grid gap-8">
      <Alert tone="info" title="About due dates">
        Due dates start at 30 calendar days after the date received. That is a default
        response target, not a legal deadline for every organisation. For access requests,
        APP 12 sets 30 days for agencies and “a reasonable period” for organisations.
        Check which applies to you.
      </Alert>

      <div className="grid gap-6">
        <div>
          <Button
            type="button"
            variant={formOpen ? 'outline' : 'primary'}
            aria-expanded={formOpen}
            aria-controls="rights-request-form"
            onClick={() => setFormOpen((open) => !open)}
          >
            {formOpen ? 'Close the form' : 'Log a new request'}
          </Button>
        </div>
        <div id="rights-request-form" hidden={!formOpen}>
          <RightsRequestForm
            key={formKey}
            clients={clients}
            today={today}
            onCreated={(created) => {
              openerRef.current = null;
              setFormOpen(false);
              setFormKey((key) => key + 1);
              setError(null);
              setSelected({
                request: created,
                notice: `Request logged. Due ${formatCalendarDate(created.dueOn)}.`,
              });
              router.refresh();
            }}
          />
        </div>
      </div>

      {error ? (
        <Alert
          ref={errorRef}
          tabIndex={-1}
          role="alert"
          tone="destructive"
          title="Request not opened"
        >
          {error}
        </Alert>
      ) : null}

      {selected ? (
        <RightsRequestDetailPanel
          key={selected.request.id}
          request={selected.request}
          today={today}
          notice={selected.notice}
          onChanged={(request, notice) => {
            setSelected({ request, notice });
            router.refresh();
          }}
          onClose={closeDetail}
        />
      ) : null}

      <section aria-labelledby="rights-list-heading" className="grid gap-4">
        <h2
          id="rights-list-heading"
          ref={listHeadingRef}
          tabIndex={-1}
          className="text-lg font-semibold"
        >
          Requests
        </h2>
        <form
          aria-label="Filter requests"
          className="grid gap-4"
          onSubmit={(event) => {
            event.preventDefault();
            applyFilters(chosen);
          }}
        >
          <div className="grid gap-4 sm:grid-cols-3">
            {FILTERS.map((filter) => (
              <div key={filter.key} className="grid gap-2">
                <Label htmlFor={`rights-filter-${filter.key}`}>{filter.label}</Label>
                <select
                  id={`rights-filter-${filter.key}`}
                  className={nativeSelectClass}
                  value={chosen[filter.key]}
                  onChange={(event) => {
                    const { value } = event.target;
                    setChosen((current) => ({ ...current, [filter.key]: value }));
                  }}
                >
                  {filter.options.map((option) => (
                    <option key={option.value} value={option.value}>
                      {option.label}
                    </option>
                  ))}
                </select>
              </div>
            ))}
          </div>
          <div className="flex flex-wrap gap-2">
            <Button type="submit" variant="outline">
              Apply filters
            </Button>
            {filtered ? (
              <Button
                type="button"
                variant="ghost"
                onClick={() => {
                  applyFilters({ type: ALL, status: ALL, due: ALL });
                  // This button goes away once the filters are cleared.
                  listHeadingRef.current?.focus();
                }}
              >
                Clear filters
              </Button>
            ) : null}
          </div>
        </form>

        <p role="status" className="text-muted-foreground text-sm">
          {items.length > 0
            ? countText(items.length, truncated)
            : filtered
              ? 'No requests match those filters.'
              : 'No rights requests logged yet.'}
        </p>
        {items.length > 0 ? (
          <ul className="divide-border divide-y">
            {items.map((item) => {
              const type = RIGHTS_REQUEST_TYPE_LABELS[item.requestType];
              const subject = subjectLabel(item);
              const action = opening === item.id ? 'Opening…' : 'Open';
              return (
                <li
                  key={item.id}
                  className="flex flex-col gap-3 py-4 sm:flex-row sm:items-start sm:justify-between"
                >
                  <div className="grid min-w-0 gap-2">
                    <p className="text-sm font-medium break-words">
                      {type}: {subject}
                    </p>
                    <div className="flex flex-wrap gap-2">
                      <StatusBadge status={item.status} />
                      <DueBadge due={item.due} />
                    </div>
                    <p className="text-muted-foreground text-xs">
                      Received {formatCalendarDate(item.receivedOn)} · Due{' '}
                      {formatCalendarDate(item.dueOn)}
                    </p>
                  </div>
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    className="self-start"
                    aria-label={`${action} ${type}: ${subject}`}
                    disabled={opening !== null}
                    onClick={(event) => {
                      openerRef.current = event.currentTarget;
                      void openRequest(item.id);
                    }}
                  >
                    {action}
                  </Button>
                </li>
              );
            })}
          </ul>
        ) : null}
      </section>
    </div>
  );
}
