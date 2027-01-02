// Package applications implements BlakPath's core Confirmation of Aboriginality
// case management domain: application workflow, evidence handling, family links,
// reviews, committee decisions, and legacy bulk imports.
//
// PRODUCT INVARIANT: BlakPath NEVER determines Aboriginality. Nothing in this
// package scores, ranks, predicts, infers, auto-approves, or auto-rejects
// identity. All outcomes, reviews, and family-link approvals are explicit
// recorded human acts.
package applications

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
)

// ApplicationStatus represents a process state in the application lifecycle.
type ApplicationStatus string

const (
	StatusDraft             ApplicationStatus = "draft"
	StatusSubmitted         ApplicationStatus = "submitted"
	StatusIntakeReview      ApplicationStatus = "intake_review"
	StatusAwaitingEvidence  ApplicationStatus = "awaiting_evidence"
	StatusInReview          ApplicationStatus = "in_review"
	StatusReadyForCommittee ApplicationStatus = "ready_for_committee"
	StatusInCommittee       ApplicationStatus = "in_committee"
	StatusDecided           ApplicationStatus = "decided"
	StatusWithdrawn         ApplicationStatus = "withdrawn"
	StatusClosed            ApplicationStatus = "closed"
)

// NobodyAssigned is the register assignee filter for open cases with no active assignee or team.
const NobodyAssigned = "none"

// ApplicationStatuses lists all 10 application statuses in lifecycle order.
var ApplicationStatuses = []ApplicationStatus{
	StatusDraft,
	StatusSubmitted,
	StatusIntakeReview,
	StatusAwaitingEvidence,
	StatusInReview,
	StatusReadyForCommittee,
	StatusInCommittee,
	StatusDecided,
	StatusWithdrawn,
	StatusClosed,
}

// ActiveStatuses lists the 7 non-ended statuses from which an application may be withdrawn.
var ActiveStatuses = []ApplicationStatus{
	StatusDraft,
	StatusSubmitted,
	StatusIntakeReview,
	StatusAwaitingEvidence,
	StatusInReview,
	StatusReadyForCommittee,
	StatusInCommittee,
}

// OpenStatuses lists the 6 live working statuses past draft and not yet decided/ended.
var OpenStatuses = []ApplicationStatus{
	StatusSubmitted,
	StatusIntakeReview,
	StatusAwaitingEvidence,
	StatusInReview,
	StatusReadyForCommittee,
	StatusInCommittee,
}

// CommitteeStatuses lists the statuses waiting for or in front of the committee.
var CommitteeStatuses = []ApplicationStatus{
	StatusReadyForCommittee,
	StatusInCommittee,
}

// ApplicationAction represents one of the 12 workflow actions.
type ApplicationAction string

const (
	ActionSubmit              ApplicationAction = "submit"
	ActionBeginIntake         ApplicationAction = "begin_intake"
	ActionRequestEvidence     ApplicationAction = "request_evidence"
	ActionProvideEvidence     ApplicationAction = "provide_evidence"
	ActionStartReview         ApplicationAction = "start_review"
	ActionReadyForCommittee   ApplicationAction = "ready_for_committee"
	ActionScheduleCommittee   ApplicationAction = "schedule_committee"
	ActionUnscheduleCommittee ApplicationAction = "unschedule_committee"
	ActionRecordDecision      ApplicationAction = "record_decision"
	ActionWithdraw            ApplicationAction = "withdraw"
	ActionReopen              ApplicationAction = "reopen"
	ActionClose               ApplicationAction = "close"
)

// AllActions preserves the declared order of all 12 workflow actions.
var AllActions = []ApplicationAction{
	ActionSubmit,
	ActionBeginIntake,
	ActionRequestEvidence,
	ActionProvideEvidence,
	ActionStartReview,
	ActionReadyForCommittee,
	ActionScheduleCommittee,
	ActionUnscheduleCommittee,
	ActionRecordDecision,
	ActionWithdraw,
	ActionReopen,
	ActionClose,
}

// TransitionDef declares a single legal workflow transition.
type TransitionDef struct {
	From        []ApplicationStatus
	To          ApplicationStatus
	Permissions []permissions.Permission
	AuditAction string
}

// Transitions is the single source of truth for legal workflow transitions.
var Transitions = map[ApplicationAction]TransitionDef{
	ActionSubmit: {
		From:        []ApplicationStatus{StatusDraft},
		To:          StatusSubmitted,
		Permissions: []permissions.Permission{permissions.PermApplicationCreate, permissions.PermApplicationReadOwn},
		AuditAction: "application.submitted",
	},
	ActionBeginIntake: {
		From:        []ApplicationStatus{StatusSubmitted},
		To:          StatusIntakeReview,
		Permissions: []permissions.Permission{permissions.PermApplicationUpdateIntake},
		AuditAction: "workflow.transitioned",
	},
	ActionRequestEvidence: {
		From:        []ApplicationStatus{StatusIntakeReview, StatusInReview},
		To:          StatusAwaitingEvidence,
		Permissions: []permissions.Permission{permissions.PermEvidenceRequest},
		AuditAction: "workflow.transitioned",
	},
	ActionProvideEvidence: {
		From:        []ApplicationStatus{StatusAwaitingEvidence},
		To:          StatusInReview,
		Permissions: []permissions.Permission{permissions.PermEvidenceUploadOwn, permissions.PermApplicationUpdateIntake},
		AuditAction: "workflow.transitioned",
	},
	ActionStartReview: {
		From:        []ApplicationStatus{StatusIntakeReview},
		To:          StatusInReview,
		Permissions: []permissions.Permission{permissions.PermApplicationUpdateIntake, permissions.PermApplicationAssign},
		AuditAction: "workflow.transitioned",
	},
	ActionReadyForCommittee: {
		From:        []ApplicationStatus{StatusInReview},
		To:          StatusReadyForCommittee,
		Permissions: []permissions.Permission{permissions.PermReviewFinalise},
		AuditAction: "workflow.transitioned",
	},
	ActionScheduleCommittee: {
		From:        []ApplicationStatus{StatusReadyForCommittee},
		To:          StatusInCommittee,
		Permissions: []permissions.Permission{permissions.PermMeetingAgendaManage},
		AuditAction: "workflow.transitioned",
	},
	ActionUnscheduleCommittee: {
		From:        []ApplicationStatus{StatusInCommittee},
		To:          StatusReadyForCommittee,
		Permissions: []permissions.Permission{permissions.PermMeetingAgendaManage, permissions.PermMeetingCreate},
		AuditAction: "workflow.transitioned",
	},
	ActionRecordDecision: {
		From:        []ApplicationStatus{StatusInCommittee},
		To:          StatusDecided,
		Permissions: []permissions.Permission{permissions.PermDecisionFinalise},
		AuditAction: "workflow.transitioned",
	},
	ActionWithdraw: {
		From: []ApplicationStatus{
			StatusDraft,
			StatusSubmitted,
			StatusIntakeReview,
			StatusAwaitingEvidence,
			StatusInReview,
			StatusReadyForCommittee,
			StatusInCommittee,
		},
		To:          StatusWithdrawn,
		Permissions: []permissions.Permission{permissions.PermApplicationReadOwn, permissions.PermApplicationUpdateIntake},
		AuditAction: "application.withdrawn",
	},
	ActionReopen: {
		From:        []ApplicationStatus{StatusWithdrawn, StatusDecided},
		To:          StatusIntakeReview,
		Permissions: []permissions.Permission{permissions.PermApplicationUpdateIntake},
		AuditAction: "application.reopened",
	},
	ActionClose: {
		From:        []ApplicationStatus{StatusDecided, StatusWithdrawn},
		To:          StatusClosed,
		Permissions: []permissions.Permission{permissions.PermRetentionManage, permissions.PermApplicationUpdateIntake},
		AuditAction: "workflow.transitioned",
	},
}

// IsValidStatus reports whether raw is one of the 10 known application statuses.
func IsValidStatus(raw string) bool {
	for _, s := range ApplicationStatuses {
		if string(s) == raw {
			return true
		}
	}
	return false
}

// IsValidAction reports whether raw is one of the 12 known workflow actions.
func IsValidAction(raw string) bool {
	_, ok := Transitions[ApplicationAction(raw)]
	return ok
}

// IsTerminal reports whether status is terminal (`closed`).
func IsTerminal(status ApplicationStatus) bool {
	return status == StatusClosed
}

// CanTransition reports whether action is structurally legal from status.
func CanTransition(action ApplicationAction, from ApplicationStatus) bool {
	def, ok := Transitions[action]
	if !ok {
		return false
	}
	for _, allowed := range def.From {
		if allowed == from {
			return true
		}
	}
	return false
}

// NextStatus returns the resulting status for action from `from`, or a 409
// INVALID_TRANSITION AppError if the move is not legal.
func NextStatus(action ApplicationAction, from ApplicationStatus) (ApplicationStatus, error) {
	if !CanTransition(action, from) {
		return "", db.NewAppError(409, "INVALID_TRANSITION", "Invalid transition")
	}
	return Transitions[action].To, nil
}

// PermissionsForAction returns the any-of permission list for action.
func PermissionsForAction(action ApplicationAction) []permissions.Permission {
	def, ok := Transitions[action]
	if !ok {
		return nil
	}
	out := make([]permissions.Permission, len(def.Permissions))
	copy(out, def.Permissions)
	return out
}

func hasAnyPermMap(perms map[string]bool, required []permissions.Permission) bool {
	if len(perms) == 0 {
		return false
	}
	for _, p := range required {
		if perms[string(p)] {
			return true
		}
	}
	return false
}

// TransitionPermitted reports whether an actor holding perms may apply action
// from status `from`.
func TransitionPermitted(from ApplicationStatus, action ApplicationAction, perms map[string]bool) bool {
	if !CanTransition(action, from) {
		return false
	}
	return hasAnyPermMap(perms, Transitions[action].Permissions)
}

// AvailableActions returns every user-selectable workflow action legal from
// status and permitted by perms, in declared order. It always excludes internal
// transitions (`unschedule_committee`) and direct `record_decision` bypass
// (which may only run atomically inside FinaliseDecision).
func AvailableActions(status ApplicationStatus, perms map[string]bool) []ApplicationAction {
	out := make([]ApplicationAction, 0)
	for _, action := range AllActions {
		if action == ActionUnscheduleCommittee || action == ActionRecordDecision {
			continue
		}
		if TransitionPermitted(status, action, perms) {
			out = append(out, action)
		}
	}
	return out
}

// CommunicationPauseReason is a closed identifier for pausing case communications.
type CommunicationPauseReason string

const (
	PauseReasonSorryBusiness      CommunicationPauseReason = "sorry_business"
	PauseReasonFamilyRequest      CommunicationPauseReason = "family_request"
	PauseReasonAdministrativeHold CommunicationPauseReason = "administrative_hold"
)

// CommunicationPauseReasons lists all valid communication pause reason codes.
var CommunicationPauseReasons = []CommunicationPauseReason{
	PauseReasonSorryBusiness,
	PauseReasonFamilyRequest,
	PauseReasonAdministrativeHold,
}

// IsValidPauseReason reports whether raw is a closed pause reason code.
func IsValidPauseReason(raw string) bool {
	switch CommunicationPauseReason(raw) {
	case PauseReasonSorryBusiness, PauseReasonFamilyRequest, PauseReasonAdministrativeHold:
		return true
	default:
		return false
	}
}

// ApplicationPriority enumerates valid operational handling priorities.
var validPriorities = map[string]bool{
	"low":    true,
	"normal": true,
	"high":   true,
}

// IsValidPriority reports whether raw is low, normal, or high.
func IsValidPriority(raw string) bool {
	return validPriorities[raw]
}

// ApplicationCursor represents a keyset pagination position on (created_at, id) DESC.
type ApplicationCursor struct {
	CreatedAt string `json:"createdAt"`
	ID        string `json:"id"`
}

var (
	cursorTokenRe     = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	cursorCreatedAtRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{6}Z$`)
)

// EncodeApplicationCursor encodes a cursor identically to src/domains/applications/cursor.ts.
func EncodeApplicationCursor(c ApplicationCursor) string {
	// Manual field order matches JS JSON.stringify({ createdAt, id }).
	raw := fmt.Sprintf(`{"createdAt":%q,"id":%q}`, c.CreatedAt, c.ID)
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

// DecodeApplicationCursor parses and round-trip validates an opaque register cursor.
// Returns nil for any invalid token.
func DecodeApplicationCursor(token string) *ApplicationCursor {
	if token == "" || !cursorTokenRe.MatchString(token) {
		return nil
	}
	decoded, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return nil
	}
	var c ApplicationCursor
	if err := json.Unmarshal(decoded, &c); err != nil {
		return nil
	}
	if !db.IsUUID(c.ID) || !cursorCreatedAtRe.MatchString(c.CreatedAt) {
		return nil
	}
	if _, err := time.Parse("2006-01-02T15:04:05.000000Z", c.CreatedAt); err != nil {
		return nil
	}
	if EncodeApplicationCursor(c) != token {
		return nil
	}
	return &c
}

// FormatCursorTimestamp formats t at UTC microsecond precision for keyset cursors.
func FormatCursorTimestamp(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000000Z")
}

// MakeApplicationReference builds a human-friendly per-org reference APP-<YYYY>-<8HEX>.
func MakeApplicationReference(id string, now time.Time) string {
	hexOnly := strings.ReplaceAll(id, "-", "")
	tail := strings.ToUpper(hexOnly)
	if len(tail) > 8 {
		tail = tail[len(tail)-8:]
	}
	return fmt.Sprintf("APP-%d-%s", now.UTC().Year(), tail)
}
