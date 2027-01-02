package applications

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
)

// Decision represents a decrypted committee decision record.
type Decision struct {
	ID                string     `json:"id"`
	OrganisationID    string     `json:"organisationId"`
	ApplicationID     string     `json:"applicationId"`
	MeetingID         *string    `json:"meetingId"`
	ProposedByUserID  *string    `json:"proposedByUserId"`
	ProposedOutcome   string     `json:"proposedOutcome"`
	Rationale         *string    `json:"rationale"`
	Status            string     `json:"status"`
	FinalOutcome      *string    `json:"finalOutcome"`
	FinalisedByUserID *string    `json:"finalisedByUserId"`
	FinalisedAt       *time.Time `json:"finalisedAt"`
	ReversedAt        *time.Time `json:"reversedAt"`
	CreatedAt         time.Time  `json:"createdAt"`
	UpdatedAt         time.Time  `json:"updatedAt"`
	Version           time.Time  `json:"version"`
	DeletedAt         *time.Time `json:"deletedAt"`
}

// DecisionVote represents one committee member's vote on a proposed decision.
type DecisionVote struct {
	ID             string    `json:"id"`
	OrganisationID string    `json:"organisationId"`
	DecisionID     string    `json:"decisionId"`
	VoterUserID    string    `json:"voterUserId"`
	Choice         string    `json:"choice"`
	Note           *string   `json:"note"`
	CreatedAt      time.Time `json:"createdAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
}

// VoteTally is a purely mechanical vote count excluding conflicted voters.
// It NEVER determines Aboriginality or auto-finalises a decision.
type VoteTally struct {
	For        int `json:"for"`
	Against    int `json:"against"`
	Abstain    int `json:"abstain"`
	Total      int `json:"total"`
	NotCounted int `json:"notCounted"`
}

// DecisionWithVotes bundles a decision with its votes and mechanical tally.
type DecisionWithVotes struct {
	Decision Decision       `json:"decision"`
	Votes    []DecisionVote `json:"votes"`
	Tally    VoteTally      `json:"tally"`
}

// ProposeDecisionInput validates POST /api/applications/{id}/decisions.
type ProposeDecisionInput struct {
	Outcome   string  `json:"outcome"`
	Rationale *string `json:"rationale"`
	MeetingID *string `json:"meetingId"`
}

// CastVoteInput validates a committee vote.
type CastVoteInput struct {
	Choice string  `json:"choice"`
	Note   *string `json:"note"`
}

// FinaliseDecisionInput validates finalising a committee decision.
type FinaliseDecisionInput struct {
	Outcome   string  `json:"outcome"`
	Note      *string `json:"note"`
	MeetingID *string `json:"meetingId"`
}

const decisionChangedMsg = "This decision changed while you were working. Refresh and try again."

var (
	validDecisionOutcomes = map[string]bool{
		"confirmed":     true,
		"not_confirmed": true,
		"deferred":      true,
	}
	validVoteChoices = map[string]bool{
		"for":     true,
		"against": true,
		"abstain": true,
	}
)

// CanProposeOnCase reports whether a decision may be proposed while an
// application is in status (`ready_for_committee` or `in_committee`).
func CanProposeOnCase(status string) bool {
	return status == string(StatusReadyForCommittee) || status == string(StatusInCommittee)
}

// ConflictRecord holds timing fields of a conflict declaration for tally filtering.
type ConflictRecord struct {
	UserID    string
	Status    string
	CreatedAt time.Time
	ClearedAt *time.Time
}

// ConflictApplies reports whether a conflict excludes the voter from the tally
// at finalisedAt (or currently if finalisedAt is nil).
func ConflictApplies(c ConflictRecord, finalisedAt *time.Time) bool {
	cleared := c.Status == "cleared"
	if finalisedAt == nil {
		return !cleared
	}
	if c.CreatedAt.After(*finalisedAt) {
		return false
	}
	if !cleared {
		return true
	}
	if c.ClearedAt == nil {
		return false
	}
	return c.ClearedAt.After(*finalisedAt)
}

// TallyVotes counts votes by choice while excluding voters in conflicted.
func TallyVotes(votes []DecisionVote, conflicted map[string]bool) VoteTally {
	var t VoteTally
	for _, v := range votes {
		if conflicted[v.VoterUserID] {
			t.NotCounted++
			continue
		}
		switch v.Choice {
		case "for":
			t.For++
			t.Total++
		case "against":
			t.Against++
			t.Total++
		case "abstain":
			t.Abstain++
			t.Total++
		}
	}
	return t
}

// ResolveMeetingLink validates which meeting a decision binds to against the
// case's open agenda meetings (matching src/domains/decisions/meeting-link.ts).
func ResolveMeetingLink(requestedMeetingID, existingMeetingID *string, agendaMeetingIDs []string) (*string, string, bool) {
	req := ""
	if requestedMeetingID != nil {
		req = *requestedMeetingID
	}
	ex := ""
	if existingMeetingID != nil {
		ex = *existingMeetingID
	}
	if req != "" && ex != "" && req != ex {
		return nil, "meeting_changed", false
	}
	linked := req
	if linked == "" {
		linked = ex
	}
	if linked == "" {
		if len(agendaMeetingIDs) > 0 {
			return nil, "meeting_required", false
		}
		return nil, "", true
	}
	onAgenda := false
	for _, mid := range agendaMeetingIDs {
		if mid == linked {
			onAgenda = true
			break
		}
	}
	if !onAgenda && linked != ex {
		return nil, "not_on_agenda", false
	}
	return &linked, "", true
}

const decisionSelectCols = `
	id, organisation_id, application_id, meeting_id, proposed_by_user_id,
	proposed_outcome, rationale, status, final_outcome, finalised_by_user_id,
	finalised_at, reversed_at, created_at, updated_at, version, deleted_at,
	to_char(version AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"') AS version_text
`

func scanDecisionWithVersion(row pgx.Row) (*Decision, string, error) {
	var d Decision
	var versionText string
	err := row.Scan(
		&d.ID, &d.OrganisationID, &d.ApplicationID, &d.MeetingID, &d.ProposedByUserID,
		&d.ProposedOutcome, &d.Rationale, &d.Status, &d.FinalOutcome, &d.FinalisedByUserID,
		&d.FinalisedAt, &d.ReversedAt, &d.CreatedAt, &d.UpdatedAt, &d.Version, &d.DeletedAt,
		&versionText,
	)
	if err != nil {
		return nil, "", err
	}
	return &d, versionText, nil
}

func (h *Handler) openDecision(ctx context.Context, orgID string, d *Decision) (*Decision, error) {
	if d == nil {
		return nil, nil
	}
	opened, err := h.Crypto.OpenOptionalField(ctx, orgID, "decisions", "rationale", d.ID, d.Rationale)
	if err != nil {
		return nil, err
	}
	cp := *d
	cp.Rationale = opened
	return &cp, nil
}

func (h *Handler) loadDecisionClaim(ctx context.Context, scope *db.TenantScope, id string) (*Decision, string, error) {
	if !db.IsUUID(id) {
		return nil, "", nil
	}
	d, ver, err := scanDecisionWithVersion(scope.QueryRow(ctx,
		`SELECT `+decisionSelectCols+`
		 FROM decisions
		 WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
		 LIMIT 1`,
		scope.OrgID, id,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	opened, err := h.openDecision(ctx, scope.OrgID, d)
	if err != nil {
		return nil, "", err
	}
	return opened, ver, nil
}

func (h *Handler) activeConflictedUserIDs(ctx context.Context, scope *db.TenantScope, applicationID string) ([]string, error) {
	rows, err := scope.Query(ctx,
		`SELECT declared_by_user_id
		 FROM conflict_declarations
		 WHERE organisation_id = $1
		   AND application_id = $2
		   AND status IN ('declared', 'recused')`,
		scope.OrgID, applicationID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var uid string
		if err := rows.Scan(&uid); err != nil {
			return nil, err
		}
		out = append(out, uid)
	}
	return out, rows.Err()
}

// ActorConflictedOnApplication reports whether the authenticated actor has an
// active (`declared` or `recused`) conflict of interest on applicationID.
func (h *Handler) ActorConflictedOnApplication(ctx context.Context, applicationID string) (bool, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return false, err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return false, err
	}
	ids, err := h.activeConflictedUserIDs(ctx, scope, applicationID)
	if err != nil {
		return false, err
	}
	for _, id := range ids {
		if id == tc.UserID {
			return true, nil
		}
	}
	return false, nil
}

func (h *Handler) agendaMeetingIDsForApplication(ctx context.Context, scope *db.TenantScope, applicationID string) ([]string, error) {
	rows, err := scope.Query(ctx,
		`SELECT m.id
		 FROM meeting_agenda_items mai
		 INNER JOIN meetings m ON m.id = mai.meeting_id
		 WHERE mai.organisation_id = $1
		   AND mai.application_id = $2
		   AND m.deleted_at IS NULL
		   AND m.status <> 'cancelled'
		 ORDER BY m.scheduled_start ASC`,
		scope.OrgID, applicationID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var mid string
		if err := rows.Scan(&mid); err != nil {
			return nil, err
		}
		out = append(out, mid)
	}
	return out, rows.Err()
}

func (h *Handler) resolveLinkedMeeting(ctx context.Context, scope *db.TenantScope, applicationID string, requested, existing *string) (*string, error) {
	agendaIDs, err := h.agendaMeetingIDsForApplication(ctx, scope, applicationID)
	if err != nil {
		return nil, err
	}
	linked, reason, ok := ResolveMeetingLink(requested, existing, agendaIDs)
	if !ok {
		msg := "That meeting is not an agenda for this case."
		if reason == "meeting_required" {
			msg = "Record the meeting where the committee made this decision."
		}
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied, msg)
	}
	return linked, nil
}

// ProposeDecision creates a proposed committee decision with sealed rationale.
func (h *Handler) ProposeDecision(ctx context.Context, applicationID string, input ProposeDecisionInput) (*Decision, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermDecisionPropose); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	if err := scope.AssertWritable(); err != nil {
		return nil, err
	}

	if !validDecisionOutcomes[input.Outcome] {
		return nil, db.ErrInvalidRequest()
	}
	if input.MeetingID != nil && *input.MeetingID != "" && !db.IsUUID(*input.MeetingID) {
		return nil, db.ErrInvalidRequest()
	}
	var cleanRationale *string
	if input.Rationale != nil {
		t := strings.TrimSpace(*input.Rationale)
		if len([]rune(t)) > 5000 {
			return nil, db.ErrInvalidRequest()
		}
		if t != "" {
			cleanRationale = &t
		}
	}

	detail, err := h.GetApplication(ctx, applicationID)
	if err != nil {
		return nil, err
	}
	if !CanProposeOnCase(detail.Application.Status) {
		return nil, db.NewAppError(409, "CASE_NOT_READY_FOR_DECISION", "Case is not ready for a committee decision")
	}

	conflicted, err := h.activeConflictedUserIDs(ctx, scope, applicationID)
	if err != nil {
		return nil, err
	}
	if err := permissions.AssertNotConflicted(tc.UserID, conflicted); err != nil {
		return nil, err
	}

	meetingID, err := h.resolveLinkedMeeting(ctx, scope, applicationID, input.MeetingID, nil)
	if err != nil {
		return nil, err
	}

	id := db.NewUUIDv7()
	sealedRationale, err := h.Crypto.SealOptionalField(ctx, scope.OrgID, "decisions", "rationale", id, cleanRationale)
	if err != nil {
		return nil, err
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	created, _, err := scanDecisionWithVersion(tx.QueryRow(ctx,
		`INSERT INTO decisions (
			id, organisation_id, application_id, meeting_id,
			proposed_by_user_id, proposed_outcome, rationale, status
		) VALUES ($1, $2, $3, $4, $5, $6, $7, 'proposed')
		RETURNING `+decisionSelectCols,
		id, scope.OrgID, applicationID, meetingID,
		tc.UserID, input.Outcome, sealedRationale,
	))
	if err != nil {
		return nil, err
	}

	resID := created.ID
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "decision.proposed",
		ResourceType: "decision",
		ResourceID:   &resID,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data:  map[string]any{"applicationId": applicationID},
			Allow: []string{"applicationId"},
		},
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return h.openDecision(ctx, scope.OrgID, created)
}

func lockOpenDecision(ctx context.Context, tx pgx.Tx, orgID, decisionID string) error {
	var id string
	err := tx.QueryRow(ctx,
		`SELECT id FROM decisions
		 WHERE organisation_id = $1 AND id = $2 AND status = 'proposed' AND deleted_at IS NULL
		 FOR SHARE`,
		orgID, decisionID,
	).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.ErrConcurrencyConflict(decisionChangedMsg)
	}
	return err
}

// CastVote records or updates a committee member's vote on a proposed decision
// after checking conflict-of-interest exclusion.
func (h *Handler) CastVote(ctx context.Context, decisionID string, input CastVoteInput) (*DecisionVote, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermDecisionVote); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	if err := scope.AssertWritable(); err != nil {
		return nil, err
	}

	if !validVoteChoices[input.Choice] {
		return nil, db.ErrInvalidRequest()
	}
	var cleanNote *string
	if input.Note != nil {
		t := strings.TrimSpace(*input.Note)
		if len([]rune(t)) > 2000 {
			return nil, db.ErrInvalidRequest()
		}
		if t != "" {
			cleanNote = &t
		}
	}

	decision, _, err := h.loadDecisionClaim(ctx, scope, decisionID)
	if err != nil {
		return nil, err
	}
	if decision == nil {
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}
	if decision.Status != "proposed" {
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied, "This decision is not open for voting.")
	}

	conflicted, err := h.activeConflictedUserIDs(ctx, scope, decision.ApplicationID)
	if err != nil {
		return nil, err
	}
	if err := permissions.AssertNotConflicted(tc.UserID, conflicted); err != nil {
		return nil, err
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockOpenDecision(ctx, tx, scope.OrgID, decisionID); err != nil {
		return nil, err
	}

	voteID := db.NewUUIDv7()
	var vote DecisionVote
	err = tx.QueryRow(ctx,
		`INSERT INTO decision_votes (
			id, organisation_id, decision_id, voter_user_id, choice, note
		) VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (decision_id, voter_user_id) DO NOTHING
		RETURNING id, organisation_id, decision_id, voter_user_id, choice, note, created_at, updated_at`,
		voteID, scope.OrgID, decisionID, tc.UserID, input.Choice, cleanNote,
	).Scan(
		&vote.ID, &vote.OrganisationID, &vote.DecisionID, &vote.VoterUserID,
		&vote.Choice, &vote.Note, &vote.CreatedAt, &vote.UpdatedAt,
	)

	auditAction := "vote.cast"
	if errors.Is(err, pgx.ErrNoRows) {
		auditAction = "vote.changed"
		err = tx.QueryRow(ctx,
			`UPDATE decision_votes
			 SET choice = $1, note = $2, updated_at = now()
			 WHERE organisation_id = $3 AND decision_id = $4 AND voter_user_id = $5
			 RETURNING id, organisation_id, decision_id, voter_user_id, choice, note, created_at, updated_at`,
			input.Choice, cleanNote, scope.OrgID, decisionID, tc.UserID,
		).Scan(
			&vote.ID, &vote.OrganisationID, &vote.DecisionID, &vote.VoterUserID,
			&vote.Choice, &vote.Note, &vote.CreatedAt, &vote.UpdatedAt,
		)
	}
	if err != nil {
		return nil, err
	}

	resID := vote.ID
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       auditAction,
		ResourceType: "vote",
		ResourceID:   &resID,
		Result:       audit.ResultSuccess,
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &vote, nil
}

// WithdrawVote removes the caller's vote from an open proposed decision.
func (h *Handler) WithdrawVote(ctx context.Context, decisionID string) error {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return err
	}
	if err := requirePerm(tc, permissions.PermDecisionVote); err != nil {
		return err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return err
	}
	if err := scope.AssertWritable(); err != nil {
		return err
	}

	decision, _, err := h.loadDecisionClaim(ctx, scope, decisionID)
	if err != nil {
		return err
	}
	if decision == nil || decision.Status != "proposed" {
		return permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockOpenDecision(ctx, tx, scope.OrgID, decisionID); err != nil {
		return err
	}

	tag, err := tx.Exec(ctx,
		`DELETE FROM decision_votes
		 WHERE organisation_id = $1 AND decision_id = $2 AND voter_user_id = $3`,
		scope.OrgID, decisionID, tc.UserID,
	)
	if err != nil {
		return err
	}
	if tag.RowsAffected() > 0 {
		resID := decisionID
		if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
			Action:       "vote.withdrawn",
			ResourceType: "vote",
			ResourceID:   &resID,
			Result:       audit.ResultSuccess,
		}); err != nil {
			return err
		}
	}

	return tx.Commit(ctx)
}

// FinaliseDecision atomically finalises a proposed decision AND transitions the
// parent application to `decided` (with `decided_at`, status history, and audit)
// in a single Postgres transaction. If the application is not in `in_committee`,
// the entire transaction rolls back.
func (h *Handler) FinaliseDecision(ctx context.Context, decisionID string, input FinaliseDecisionInput) (*Decision, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermDecisionFinalise); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	if err := scope.AssertWritable(); err != nil {
		return nil, err
	}

	if !validDecisionOutcomes[input.Outcome] {
		return nil, db.ErrInvalidRequest()
	}
	if input.MeetingID != nil && *input.MeetingID != "" && !db.IsUUID(*input.MeetingID) {
		return nil, db.ErrInvalidRequest()
	}
	var cleanNote *string
	if input.Note != nil {
		t := strings.TrimSpace(*input.Note)
		if len([]rune(t)) > 5000 {
			return nil, db.ErrInvalidRequest()
		}
		if t != "" {
			cleanNote = &t
		}
	}

	existing, versionText, err := h.loadDecisionClaim(ctx, scope, decisionID)
	if err != nil {
		return nil, err
	}
	if existing == nil {
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}
	if existing.Status != "proposed" {
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied, "This decision cannot be finalised.")
	}

	conflicted, err := h.activeConflictedUserIDs(ctx, scope, existing.ApplicationID)
	if err != nil {
		return nil, err
	}
	if err := permissions.AssertNotConflicted(tc.UserID, conflicted); err != nil {
		return nil, err
	}

	meetingID, err := h.resolveLinkedMeeting(ctx, scope, existing.ApplicationID, input.MeetingID, existing.MeetingID)
	if err != nil {
		return nil, err
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	finalised, _, err := scanDecisionWithVersion(tx.QueryRow(ctx,
		`UPDATE decisions
		 SET status = 'finalised',
		     final_outcome = $1,
		     finalised_by_user_id = $2,
		     finalised_at = $3,
		     meeting_id = $4,
		     version = clock_timestamp(),
		     updated_at = now()
		 WHERE organisation_id = $5
		   AND id = $6
		   AND status = 'proposed'
		   AND deleted_at IS NULL
		   AND to_char(version AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"') = $7
		 RETURNING `+decisionSelectCols,
		input.Outcome, tc.UserID, h.now(), meetingID,
		scope.OrgID, decisionID, versionText,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrConcurrencyConflict(decisionChangedMsg)
	}
	if err != nil {
		return nil, err
	}

	// Atomically transition application in_committee -> decided in the same tx.
	applied, err := h.ApplyApplicationTransition(ctx, tx, existing.ApplicationID, ActionRecordDecision, cleanNote)
	if err != nil {
		return nil, err
	}
	if err := RecordApplicationTransitionAudit(ctx, tx, ActionRecordDecision, applied); err != nil {
		return nil, err
	}

	var reason *string
	if cleanNote != nil {
		r := "decision.finalise_note"
		reason = &r
	}
	resID := decisionID
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "decision.finalised",
		ResourceType: "decision",
		ResourceID:   &resID,
		Result:       audit.ResultSuccess,
		Reason:       reason,
		After: &audit.MetaInput{
			Data: map[string]any{
				"outcome":   input.Outcome,
				"meetingId": finalised.MeetingID,
			},
			Allow: []string{"outcome", "meetingId"},
		},
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return h.openDecision(ctx, scope.OrgID, finalised)
}

// ListDecisions lists decrypted decisions for a readable application.
func (h *Handler) ListDecisions(ctx context.Context, applicationID string) ([]Decision, error) {
	if _, err := h.GetApplication(ctx, applicationID); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	rows, err := scope.Query(ctx,
		`SELECT `+decisionSelectCols+`
		 FROM decisions
		 WHERE organisation_id = $1 AND application_id = $2 AND deleted_at IS NULL
		 ORDER BY created_at DESC`,
		scope.OrgID, applicationID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]Decision, 0)
	for rows.Next() {
		d, _, err := scanDecisionWithVersion(rows)
		if err != nil {
			return nil, err
		}
		opened, err := h.openDecision(ctx, scope.OrgID, d)
		if err != nil {
			return nil, err
		}
		out = append(out, *opened)
	}
	return out, rows.Err()
}

// GetDecisionWithVotes loads a decision, all recorded votes, and the mechanical
// vote tally excluding conflicted voters (evaluated at finalisedAt once finalised).
func (h *Handler) GetDecisionWithVotes(ctx context.Context, decisionID string) (*DecisionWithVotes, error) {
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	decision, _, err := h.loadDecisionClaim(ctx, scope, decisionID)
	if err != nil {
		return nil, err
	}
	if decision == nil {
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}
	if _, err := h.GetApplication(ctx, decision.ApplicationID); err != nil {
		return nil, err
	}

	vRows, err := scope.Query(ctx,
		`SELECT id, organisation_id, decision_id, voter_user_id, choice, note, created_at, updated_at
		 FROM decision_votes
		 WHERE organisation_id = $1 AND decision_id = $2
		 ORDER BY created_at DESC`,
		scope.OrgID, decisionID,
	)
	if err != nil {
		return nil, err
	}
	votes := make([]DecisionVote, 0)
	for vRows.Next() {
		var v DecisionVote
		if err := vRows.Scan(
			&v.ID, &v.OrganisationID, &v.DecisionID, &v.VoterUserID,
			&v.Choice, &v.Note, &v.CreatedAt, &v.UpdatedAt,
		); err != nil {
			vRows.Close()
			return nil, err
		}
		votes = append(votes, v)
	}
	vRows.Close()
	if err := vRows.Err(); err != nil {
		return nil, err
	}

	cRows, err := scope.Query(ctx,
		`SELECT declared_by_user_id, status, created_at, cleared_at
		 FROM conflict_declarations
		 WHERE organisation_id = $1 AND application_id = $2`,
		scope.OrgID, decision.ApplicationID,
	)
	if err != nil {
		return nil, err
	}
	excluded := make(map[string]bool)
	for cRows.Next() {
		var rec ConflictRecord
		if err := cRows.Scan(&rec.UserID, &rec.Status, &rec.CreatedAt, &rec.ClearedAt); err != nil {
			cRows.Close()
			return nil, err
		}
		if ConflictApplies(rec, decision.FinalisedAt) {
			excluded[rec.UserID] = true
		}
	}
	cRows.Close()
	if err := cRows.Err(); err != nil {
		return nil, err
	}

	return &DecisionWithVotes{
		Decision: *decision,
		Votes:    votes,
		Tally:    TallyVotes(votes, excluded),
	}, nil
}

// ---------------------------------------------------------------------------
// HTTP Handlers
// ---------------------------------------------------------------------------

func (h *Handler) handleProposeDecision(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var input ProposeDecisionInput
	if err := decodeJSON(r, &input); err != nil {
		writeDomainError(w, r, err)
		return
	}
	dec, err := h.ProposeDecision(r.Context(), id, input)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusCreated, map[string]any{"decision": dec})
}

func (h *Handler) handlePatchDecision(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var raw map[string]json.RawMessage
	if err := decodeJSON(r, &raw); err != nil {
		writeDomainError(w, r, err)
		return
	}
	opRaw, ok := raw["operation"]
	if !ok {
		writeDomainError(w, r, db.ErrInvalidRequest())
		return
	}
	var op string
	if err := json.Unmarshal(opRaw, &op); err != nil {
		writeDomainError(w, r, db.ErrInvalidRequest())
		return
	}
	rawBytes, _ := json.Marshal(raw)

	var (
		result any
		err    error
	)
	switch op {
	case "vote":
		var payload CastVoteInput
		if err := json.Unmarshal(rawBytes, &payload); err != nil {
			writeDomainError(w, r, db.ErrInvalidRequest())
			return
		}
		result, err = h.CastVote(r.Context(), id, payload)
	case "withdraw_vote":
		err = h.WithdrawVote(r.Context(), id)
		result = nil
	case "finalise":
		var payload FinaliseDecisionInput
		if err := json.Unmarshal(rawBytes, &payload); err != nil {
			writeDomainError(w, r, db.ErrInvalidRequest())
			return
		}
		result, err = h.FinaliseDecision(r.Context(), id, payload)
	default:
		writeDomainError(w, r, db.ErrInvalidRequest())
		return
	}

	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"result": result})
}
