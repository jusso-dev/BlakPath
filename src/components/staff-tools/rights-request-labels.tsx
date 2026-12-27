import {
  AlertTriangle,
  CalendarClock,
  CalendarDays,
  CheckCircle2,
  CircleSlash,
  Clock3,
  Inbox,
  Undo2,
  type LucideIcon,
} from 'lucide-react';
import { Badge, type BadgeProps } from '@/components/ui/badge';
import { dueStateLabel, type DueState } from '@/domains/rights-requests/due-date';
import type { RightsRequestListItem } from '@/domains/rights-requests/types';
import {
  RIGHTS_REQUEST_STATUS_LABELS,
  type RightsRequestStatus,
} from '@/domains/rights-requests/vocabulary';

type Look = { icon: LucideIcon; tone: NonNullable<BadgeProps['tone']> };

const STATUS_LOOK: Record<RightsRequestStatus, Look> = {
  received: { icon: Inbox, tone: 'info' },
  in_progress: { icon: Clock3, tone: 'info' },
  completed: { icon: CheckCircle2, tone: 'success' },
  refused: { icon: CircleSlash, tone: 'neutral' },
  withdrawn: { icon: Undo2, tone: 'neutral' },
};

const DUE_LOOK: Record<Exclude<DueState['kind'], 'closed'>, Look> = {
  overdue: { icon: AlertTriangle, tone: 'destructive' },
  due_soon: { icon: CalendarClock, tone: 'warning' },
  on_track: { icon: CalendarDays, tone: 'neutral' },
};

export function StatusBadge({ status }: { status: RightsRequestStatus }) {
  const { icon, tone } = STATUS_LOOK[status];
  return (
    <Badge icon={icon} tone={tone}>
      {RIGHTS_REQUEST_STATUS_LABELS[status]}
    </Badge>
  );
}

/** Closed requests have no due badge: there is nothing left to be late for. */
export function DueBadge({ due }: { due: DueState }) {
  if (due.kind === 'closed') return null;
  const { icon, tone } = DUE_LOOK[due.kind];
  return (
    <Badge icon={icon} tone={tone}>
      {dueStateLabel(due)}
    </Badge>
  );
}

/** Who or what the request is about, using only what the reader may see. */
export function subjectLabel(request: RightsRequestListItem): string {
  if (request.applicationId) {
    return request.applicationReference
      ? `Case ${request.applicationReference}`
      : 'Case no longer available';
  }
  if (request.clientId) return request.clientName ?? 'Person record no longer available';
  return request.requesterName ?? 'Name not recorded';
}
