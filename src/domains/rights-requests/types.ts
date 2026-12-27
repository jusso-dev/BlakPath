import type { DueState } from './due-date';
import type {
  ExtensionReason,
  RefusalReason,
  RightsRequestStatus,
  RightsRequestType,
} from './vocabulary';

/** One row of the register. Contact details and notes are left to the detail view. */
export interface RightsRequestListItem {
  readonly id: string;
  readonly requestType: RightsRequestType;
  readonly status: RightsRequestStatus;
  readonly receivedOn: string;
  readonly dueOn: string;
  readonly due: DueState;
  readonly applicationId: string | null;
  /** Null when no case is linked, or the linked case has been removed. */
  readonly applicationReference: string | null;
  readonly clientId: string | null;
  /** Null when no person record is linked, or the reader may not see its name. */
  readonly clientName: string | null;
  readonly requesterName: string | null;
}

export interface RightsRequestDetail extends RightsRequestListItem {
  /** Opaque token to send back with an update, so a stale page cannot overwrite. */
  readonly version: string;
  readonly nextStatuses: readonly RightsRequestStatus[];
  readonly originalDueOn: string;
  readonly requesterContact: string | null;
  readonly notes: string | null;
  readonly extensionReason: ExtensionReason | null;
  readonly extensionNote: string | null;
  readonly refusalReason: RefusalReason | null;
  readonly outcomeNote: string | null;
  readonly closedAt: string | null;
}

export interface RightsRequestRegister {
  readonly items: readonly RightsRequestListItem[];
  /** True when more requests match than one page shows. */
  readonly truncated: boolean;
}

export interface RightsRequestClientOption {
  readonly id: string;
  readonly displayName: string;
}
