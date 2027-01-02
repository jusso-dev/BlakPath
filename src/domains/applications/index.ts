/**
 * Applications domain (Phase 2).
 *
 * Import from this barrel rather than reaching into individual files:
 *   - `workflow` — the pure status/transition state machine (single source of
 *     truth for legal moves).
 *   - `schemas`  — zod v4 input validation for every write path.
 *   - `policies` — pure contextual read policies (read-any/assigned/own).
 *   - `service`  — the tenant-scoped, permission-checked, audited read/write
 *     path.
 */
export {
  ACTIVE_STATUSES,
  APPLICATION_STATUSES,
  ApplicationWorkflowError,
  TERMINAL_STATUSES,
  TRANSITIONS,
  availableActions,
  canTransition,
  isTerminal,
  nextStatus,
  permissionsForAction,
  type ApplicationAction,
  type ApplicationStatus,
  type TransitionDef,
} from './workflow';

export {
  COMMUNICATION_PAUSE_LABELS,
  COMMUNICATION_PAUSE_REASONS,
  communicationPauseLabel,
  type CommunicationPauseReason,
} from './communications-pause';

export {
  addNoteSchema,
  assignApplicationSchema,
  bulkAssignApplicationsSchema,
  createApplicationSchema,
  listApplicationsSchema,
  pauseCommunicationsSchema,
  transitionApplicationSchema,
  updateIntakeSchema,
  type AddNoteInput,
  type AssignApplicationInput,
  type BulkAssignApplicationsInput,
  type CreateApplicationInput,
  type ListApplicationsInput,
  type PauseCommunicationsInput,
  type TransitionApplicationInput,
  type UpdateIntakeInput,
} from './schemas';

export {
  canReadAnyApplication,
  canReadApplication,
  canReadAssignedApplication,
  canReadOwnApplication,
  readsAllApplications,
  subjectCanReadApplication,
  type ApplicationReadResource,
} from './policies';

export {
  ExternalReferenceConflictError,
  addNote,
  applyApplicationTransition,
  assertCanAccessApplication,
  assignApplication,
  bulkAssignApplications,
  createApplication,
  getApplication,
  getApplicationCaseRecord,
  listApplicationParticipants,
  listAgendaCases,
  listApplications,
  listRegisterAssignees,
  pauseApplicationCommunications,
  recordApplicationTransitionAudit,
  resumeApplicationCommunications,
  transitionApplication,
  updateIntake,
  type AppliedApplicationTransition,
  type ApplicationAssignmentRow,
  type ApplicationCaseRecord,
  type ApplicationCommunicationPauseState,
  type ApplicationDetail,
  type ApplicationListResult,
  type ApplicationNoteRow,
  type ApplicationParticipant,
  type ApplicationRow,
  type ApplicationStatusHistoryRow,
  type BulkAssignResult,
  type RegisterAssignee,
} from './service';

export {
  DECEASED_RELATIVE_REDACTED_LABEL,
  SUBJECT_BUNDLE_PERMISSIONS,
  buildApplicationSubjectBundle,
  subjectBundleFilename,
  type ApplicationSubjectBundle,
  type BuildSubjectBundleOptions,
  type SubjectBundleFamilyLink,
  type SubjectBundleFormat,
  type SubjectBundleOmittedSection,
} from './subject-bundle';

export {
  BUNDLE_MARGIN_PT,
  BUNDLE_PAGE_HEIGHT_PT,
  BUNDLE_PAGE_WIDTH_PT,
  renderSubjectBundlePdf,
} from './subject-bundle-pdf';
