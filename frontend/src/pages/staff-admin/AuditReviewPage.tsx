import { useEffect } from 'react';
import { Link, useSearchParams } from 'react-router-dom';
import { MonthlyReviewForm } from '@/components/audit/monthly-review-form';
import {
  TenantKeyUnavailable,
  type LockedKeyStatus,
} from '@/components/encryption/tenant-key-unavailable';
import { ForbiddenNotice } from '@/components/errors/forbidden-notice';
import { ServerErrorView } from '@/components/errors/server-error-view';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import { AUDIT_MONTHLY_REVIEW_CHECKS, type AuditLogEntry } from '@/domains/audit';
import { usePageData, type ApiError } from '@/lib/api';

export interface AuditReviewPageData {
  reviews: readonly AuditLogEntry[];
  period?: string;
  denied?: boolean;
}

function keyStatusFromError(error: ApiError): LockedKeyStatus {
  const payload = error.data as
    { keyStatus?: unknown; status?: unknown } | null | undefined;
  const candidate = payload?.keyStatus ?? payload?.status;
  if (
    candidate === 'disabled' ||
    candidate === 'pending_deletion' ||
    candidate === 'pending_validation' ||
    candidate === 'unavailable'
  ) {
    return candidate;
  }
  return 'unavailable';
}

function currentPeriod(now = new Date()): string {
  const month = String(now.getUTCMonth() + 1).padStart(2, '0');
  return `${now.getUTCFullYear()}-${month}`;
}

function monthBounds(period: string): { from: string; to: string } {
  const [yearRaw, monthRaw] = period.split('-');
  const year = Number(yearRaw);
  const month = Number(monthRaw);
  const from = new Date(Date.UTC(year, month - 1, 1));
  const to = new Date(Date.UTC(year, month, 0));
  const iso = (date: Date) => date.toISOString().slice(0, 10);
  return { from: iso(from), to: iso(to) };
}

export function AuditReviewPage() {
  const [searchParams] = useSearchParams();

  useEffect(() => {
    document.title = 'Monthly audit review — BlakPath';
  }, []);

  const { data, loading, error, reload } = usePageData<AuditReviewPageData>(
    '/api/page-data/audit/review',
  );

  if (loading && !data) {
    return <PageSkeleton label="Loading monthly audit review…" variant="detail" />;
  }

  if (error?.kind === 'forbidden' || data?.denied) {
    return (
      <ForbiddenNotice title="You do not have access to the audit trail">
        <p>You do not have permission to view the audit trail.</p>
      </ForbiddenNotice>
    );
  }

  if (error?.kind === 'key_unavailable') {
    return <TenantKeyUnavailable status={keyStatusFromError(error)} />;
  }

  if (error) {
    return <ServerErrorView error={error} retry={reload} />;
  }

  const period = data?.period || currentPeriod();
  const bounds = monthBounds(period);
  const recorded = searchParams.get('recorded') === '1';
  const errorParam = searchParams.get('error') ?? '';
  const reviews = data?.reviews ?? [];

  return (
    <div className="mx-auto w-full max-w-3xl px-4 py-8 sm:px-6">
      <p className="text-sm font-semibold">
        <Link to="/audit" className="text-primary underline underline-offset-4">
          Audit trail
        </Link>
      </p>
      <h1 className="mt-3 text-2xl font-semibold tracking-tight">Monthly audit review</h1>
      <p className="text-muted-foreground mt-2">
        Work through this once each calendar month. It checks that human acts were
        recorded. It does not score, rank, approve or reject anyone. The same checklist is
        in <span className="font-mono">docs/audit-monthly-review.md</span>.
      </p>

      {recorded ? (
        <p className="mt-4 text-sm font-medium" role="status">
          Review recorded on the audit trail.
        </p>
      ) : null}
      {errorParam === 'forbidden' ? (
        <p className="text-destructive mt-4 text-sm" role="alert">
          You do not have permission to record this review.
        </p>
      ) : null}
      {errorParam === 'invalid' ? (
        <p className="text-destructive mt-4 text-sm" role="alert">
          Enter a month as YYYY-MM, an outcome, and a findings count that matches it.
        </p>
      ) : null}

      <ol className="mt-6 space-y-4">
        {AUDIT_MONTHLY_REVIEW_CHECKS.map((check, index) => (
          <li key={check.id} className="border-border bg-surface rounded-lg border p-4">
            <h2 className="font-semibold">
              {index + 1}. {check.title}
            </h2>
            <p className="mt-1 text-sm">{check.body}</p>
          </li>
        ))}
      </ol>

      <div className="mt-6 flex flex-wrap gap-x-4 gap-y-2 text-sm font-semibold">
        <Link
          to={`/audit?denials=1&from=${bounds.from}&to=${bounds.to}`}
          className="text-primary underline underline-offset-4"
        >
          This month’s denials
        </Link>
        <Link
          to={`/audit?breakGlass=1&from=${bounds.from}&to=${bounds.to}`}
          className="text-primary underline underline-offset-4"
        >
          This month’s break-glass
        </Link>
        <Link
          to={`/audit?action=audit.exported&from=${bounds.from}&to=${bounds.to}`}
          className="text-primary underline underline-offset-4"
        >
          Audit exports
        </Link>
        <Link
          to={`/audit?action=export.downloaded&from=${bounds.from}&to=${bounds.to}`}
          className="text-primary underline underline-offset-4"
        >
          Report exports
        </Link>
      </div>

      <MonthlyReviewForm defaultPeriod={period} />

      <h2 className="mt-10 text-lg font-semibold">Recorded reviews</h2>
      {reviews.length === 0 ? (
        <p className="text-muted-foreground mt-2 text-sm">
          No monthly review recorded yet.
        </p>
      ) : (
        <ul className="mt-3 space-y-2 text-sm">
          {reviews.map((review) => (
            <li key={review.id} className="border-border rounded-md border px-3 py-2">
              <span className="font-semibold">{review.resourceId ?? 'Review'}</span>
              <span className="text-muted-foreground">
                {' '}
                · {review.actorName ?? 'Unknown person'} · {review.timestamp}
              </span>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

export default AuditReviewPage;
