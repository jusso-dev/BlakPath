package applications

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/pdf"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
)

// Application represents a decrypted application record returned to callers.
type Application struct {
	ID                           string         `json:"id"`
	OrganisationID               string         `json:"organisationId"`
	Reference                    string         `json:"reference"`
	ExternalReference            *string        `json:"externalReference"`
	ApplicantUserID              *string        `json:"applicantUserId"`
	ApplicantName                string         `json:"applicantName"`
	Status                       string         `json:"status"`
	Priority                     string         `json:"priority"`
	CurrentAssigneeUserID        *string        `json:"currentAssigneeUserId"`
	ClientID                     *string        `json:"clientId"`
	CreatedByUserID              *string        `json:"createdByUserId"`
	Intake                       map[string]any `json:"intake"`
	SubmittedAt                  *time.Time     `json:"submittedAt"`
	DecidedAt                    *time.Time     `json:"decidedAt"`
	WithdrawnAt                  *time.Time     `json:"withdrawnAt"`
	WithdrawnReason              *string        `json:"withdrawnReason"`
	ClosedAt                     *time.Time     `json:"closedAt"`
	CommunicationsPausedAt       *time.Time     `json:"communicationsPausedAt"`
	CommunicationsPausedByUserID *string        `json:"communicationsPausedByUserId"`
	CommunicationsPauseReason    *string        `json:"communicationsPauseReason"`
	AnonymisedAt                 *time.Time     `json:"anonymisedAt"`
	CreatedAt                    time.Time      `json:"createdAt"`
	UpdatedAt                    time.Time      `json:"updatedAt"`
	Version                      time.Time      `json:"version"`
	DeletedAt                    *time.Time     `json:"deletedAt"`
}

// ApplicationAssignment represents a worker assignment history row.
type ApplicationAssignment struct {
	ID               string     `json:"id"`
	OrganisationID   string     `json:"organisationId"`
	ApplicationID    string     `json:"applicationId"`
	AssigneeUserID   string     `json:"assigneeUserId"`
	AssignedByUserID *string    `json:"assignedByUserId"`
	RoleContext      *string    `json:"roleContext"`
	Status           string     `json:"status"`
	AssignedAt       time.Time  `json:"assignedAt"`
	ReleasedAt       *time.Time `json:"releasedAt"`
	CreatedAt        time.Time  `json:"createdAt"`
	UpdatedAt        time.Time  `json:"updatedAt"`
}

// ApplicationStatusHistory represents an append-only status transition row.
type ApplicationStatusHistory struct {
	ID             string    `json:"id"`
	OrganisationID string    `json:"organisationId"`
	ApplicationID  string    `json:"applicationId"`
	FromStatus     *string   `json:"fromStatus"`
	ToStatus       string    `json:"toStatus"`
	Action         string    `json:"action"`
	ActorUserID    *string   `json:"actorUserId"`
	Note           *string   `json:"note"`
	CreatedAt      time.Time `json:"createdAt"`
}

// ApplicationNote represents a decrypted case note.
type ApplicationNote struct {
	ID             string     `json:"id"`
	OrganisationID string     `json:"organisationId"`
	ApplicationID  string     `json:"applicationId"`
	AuthorUserID   *string    `json:"authorUserId"`
	Body           string     `json:"body"`
	Visibility     string     `json:"visibility"`
	CreatedAt      time.Time  `json:"createdAt"`
	UpdatedAt      time.Time  `json:"updatedAt"`
	DeletedAt      *time.Time `json:"deletedAt"`
}

// ApplicationDetail bundles an application with its active assignee IDs.
type ApplicationDetail struct {
	Application     Application `json:"application"`
	AssigneeUserIDs []string    `json:"assigneeUserIds"`
}

// ApplicationCaseRecord is the read model for the staff case workspace.
type ApplicationCaseRecord struct {
	Application     Application                `json:"application"`
	AssigneeUserIDs []string                   `json:"assigneeUserIds"`
	Assignments     []ApplicationAssignment    `json:"assignments"`
	StatusHistory   []ApplicationStatusHistory `json:"statusHistory"`
	Notes           []ApplicationNote          `json:"notes"`
}

// ApplicationListResult is returned by GET /api/applications.
type ApplicationListResult struct {
	Items      []Application `json:"items"`
	Limit      int           `json:"limit"`
	Offset     int           `json:"offset"`
	NextCursor *string       `json:"nextCursor"`
}

// BulkAssignSkipped describes an application ID skipped during bulk assignment.
type BulkAssignSkipped struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

// BulkAssignResult is returned by POST /api/applications/bulk/assign.
type BulkAssignResult struct {
	Succeeded []string            `json:"succeeded"`
	Skipped   []BulkAssignSkipped `json:"skipped"`
}

// CommunicationPauseState is the non-PII state returned by pause/resume operations.
type CommunicationPauseState struct {
	ID                           string     `json:"id"`
	CommunicationsPausedAt       *time.Time `json:"communicationsPausedAt"`
	CommunicationsPausedByUserID *string    `json:"communicationsPausedByUserId"`
	CommunicationsPauseReason    *string    `json:"communicationsPauseReason"`
}

// AppliedApplicationTransition captures a workflow transition executed inside a transaction.
type AppliedApplicationTransition struct {
	Application     Application
	From            ApplicationStatus
	To              ApplicationStatus
	Note            *string
	StatusHistoryID *string
}

// NullableString distinguishes omitted JSON fields from explicit null or string values.
type NullableString struct {
	Set   bool
	Value *string
}

// UnmarshalJSON implements json.Unmarshaler.
func (n *NullableString) UnmarshalJSON(data []byte) error {
	n.Set = true
	if string(data) == "null" {
		n.Value = nil
		return nil
	}
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	n.Value = &s
	return nil
}

// CreateApplicationInput validates input to CreateApplication.
type CreateApplicationInput struct {
	ApplicantName     string         `json:"applicantName"`
	ApplicantUserID   *string        `json:"applicantUserId"`
	ClientID          *string        `json:"clientId"`
	Priority          string         `json:"priority"`
	Intake            map[string]any `json:"intake"`
	ExternalReference *string        `json:"externalReference"`
}

// UpdateIntakeExpected captures optimistic UI assertions for intake edits.
type UpdateIntakeExpected struct {
	ApplicantName *string        `json:"applicantName"`
	Priority      *string        `json:"priority"`
	ClientID      NullableString `json:"clientId"`
}

// UpdateIntakeInput validates intake patch fields.
type UpdateIntakeInput struct {
	ApplicantName *string               `json:"applicantName"`
	Priority      *string               `json:"priority"`
	Intake        map[string]any        `json:"intake"`
	HasIntake     bool                  `json:"-"`
	ClientID      *string               `json:"clientId"`
	Expected      *UpdateIntakeExpected `json:"expected"`
}

// ListApplicationsInput holds validated query filters for listing applications.
type ListApplicationsInput struct {
	Status          string
	AssigneeUserID  string
	ApplicantUserID string
	Query           string
	Cursor          string
	Limit           int
	Offset          int
}

const (
	intakeChangedMsg     = "Someone else changed this case while you were editing. Refresh and try again."
	transitionChangedMsg = "This application changed while you were working. Refresh and try again."

	// DeceasedRelativeRedactedLabel replaces deceased relative names when redacted in APP 12 bundles.
	DeceasedRelativeRedactedLabel = "[Deceased relative name withheld — cultural safety]"
	// DefaultDeceasedNameWarning is fallback cultural-safety copy when org terminology is unset.
	DefaultDeceasedNameWarning = "This record names someone who has passed. Some communities ask that a name not be shown without warning. Show it only if you are prepared to see it."
)

var (
	safeFilenameRe = regexp.MustCompile(`[^A-Za-z0-9._-]`)
)

// ReadableCondition builds a SQL boolean expression enforcing BlakPath's exact
// contextual read policy against an applications table alias (e.g. "a"):
//   - application:read-any (non-applicant-only roles) -> all rows in tenant
//   - application:read-assigned -> active application_assignments OR client's assigned_team_id team member
//   - application:read-own -> applicant_user_id == userId OR active, non-expired,
//     non-revoked, consent-backed representative_authorisations
//
// Roles with none of application:read-* (such as organisation-admin) receive
// "FALSE" and read 0 applications.
func ReadableCondition(tc *db.TenantContext, alias string, argIdx *int) (string, []any) {
	if tc == nil || tc.UserID == "" {
		return "FALSE", nil
	}
	prefix := ""
	if alias != "" {
		prefix = alias + "."
	}

	nextArg := func(val any, args *[]any) string {
		n := *argIdx
		*argIdx++
		*args = append(*args, val)
		return fmt.Sprintf("$%d", n)
	}

	ownClause := func(args *[]any) string {
		p := nextArg(tc.UserID, args)
		return fmt.Sprintf(
			`(%sapplicant_user_id = %s OR EXISTS (`+
				`SELECT 1 FROM representative_authorisations ra `+
				`INNER JOIN consent_records cr `+
				`  ON cr.id = ra.consent_record_id AND cr.organisation_id = ra.organisation_id `+
				`WHERE ra.organisation_id = %sorganisation_id `+
				`  AND ra.subject_user_id = %sapplicant_user_id `+
				`  AND ra.representative_user_id = %s `+
				`  AND ra.status = 'active' `+
				`  AND ra.revoked_at IS NULL `+
				`  AND (ra.expires_at IS NULL OR ra.expires_at > now()) `+
				`  AND cr.status = 'granted' `+
				`  AND cr.revoked_at IS NULL `+
				`  AND (cr.expires_at IS NULL OR cr.expires_at > now())`+
				`))`,
			prefix, p, prefix, prefix, p,
		)
	}

	if isApplicantOnlyRoleSet(tc.Roles) {
		if !tc.HasPermission(string(permissions.PermApplicationReadOwn)) {
			return "FALSE", nil
		}
		var args []any
		return ownClause(&args), args
	}

	if tc.HasPermission(string(permissions.PermApplicationReadAny)) {
		return "TRUE", nil
	}

	var clauses []string
	var args []any

	if tc.HasPermission(string(permissions.PermApplicationReadAssigned)) {
		p := nextArg(tc.UserID, &args)
		clauses = append(clauses, fmt.Sprintf(
			`EXISTS (`+
				`SELECT 1 FROM application_assignments aa `+
				`WHERE aa.organisation_id = %sorganisation_id `+
				`  AND aa.application_id = %sid `+
				`  AND aa.assignee_user_id = %s `+
				`  AND aa.status = 'active'`+
				`)`,
			prefix, prefix, p,
		))
		clauses = append(clauses, fmt.Sprintf(
			`EXISTS (`+
				`SELECT 1 FROM clients c `+
				`INNER JOIN team_memberships tm `+
				`  ON tm.team_id = c.assigned_team_id AND tm.organisation_id = c.organisation_id `+
				`WHERE c.organisation_id = %sorganisation_id `+
				`  AND c.id = %sclient_id `+
				`  AND c.deleted_at IS NULL `+
				`  AND tm.user_id = %s`+
				`)`,
			prefix, prefix, p,
		))
	}

	if tc.HasPermission(string(permissions.PermApplicationReadOwn)) {
		clauses = append(clauses, ownClause(&args))
	}

	if len(clauses) == 0 {
		return "FALSE", nil
	}
	return "(" + strings.Join(clauses, " OR ") + ")", args
}

// CanReadApplication reports whether the authenticated actor in ctx is allowed
// to read live application appID within scope.
func CanReadApplication(ctx context.Context, scope *db.TenantScope, appID string) (bool, error) {
	if scope == nil || !db.IsUUID(appID) {
		return false, nil
	}
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return false, err
	}
	argIdx := 3
	cond, extraArgs := ReadableCondition(tc, "a", &argIdx)
	if cond == "FALSE" {
		return false, nil
	}
	args := make([]any, 0, 2+len(extraArgs))
	args = append(args, scope.OrgID, appID)
	args = append(args, extraArgs...)

	var ok bool
	err = scope.QueryRow(ctx,
		`SELECT EXISTS (
			SELECT 1 FROM applications a
			WHERE a.organisation_id = $1
			  AND a.id = $2
			  AND a.deleted_at IS NULL
			  AND (`+cond+`)
		)`,
		args...,
	).Scan(&ok)
	if err != nil {
		return false, err
	}
	return ok, nil
}

type rawApplicationRow struct {
	Application
	RawIntake   []byte
	VersionText string
}

const applicationSelectCols = `
	id, organisation_id, reference, external_reference, applicant_user_id,
	applicant_name, status, priority, current_assignee_user_id, client_id,
	created_by_user_id, intake, submitted_at, decided_at, withdrawn_at,
	withdrawn_reason, closed_at, communications_paused_at,
	communications_paused_by_user_id, communications_pause_reason,
	anonymised_at, created_at, updated_at, version, deleted_at,
	to_char(version AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"') AS version_text
`

func scanRawApplication(row pgx.Row) (*rawApplicationRow, error) {
	var r rawApplicationRow
	err := row.Scan(
		&r.ID, &r.OrganisationID, &r.Reference, &r.ExternalReference, &r.ApplicantUserID,
		&r.ApplicantName, &r.Status, &r.Priority, &r.CurrentAssigneeUserID, &r.ClientID,
		&r.CreatedByUserID, &r.RawIntake, &r.SubmittedAt, &r.DecidedAt, &r.WithdrawnAt,
		&r.WithdrawnReason, &r.ClosedAt, &r.CommunicationsPausedAt,
		&r.CommunicationsPausedByUserID, &r.CommunicationsPauseReason,
		&r.AnonymisedAt, &r.CreatedAt, &r.UpdatedAt, &r.Version, &r.DeletedAt,
		&r.VersionText,
	)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func (h *Handler) openApplicationRow(ctx context.Context, orgID string, r *rawApplicationRow) (Application, error) {
	app := r.Application
	openedName, err := h.Crypto.OpenField(ctx, orgID, "applications", "applicant_name", app.ID, app.ApplicantName)
	if err != nil {
		return Application{}, err
	}
	app.ApplicantName = openedName
	if len(r.RawIntake) > 0 && string(r.RawIntake) != "null" {
		var intake map[string]any
		if err := h.Crypto.OpenJSON(ctx, orgID, "applications", "intake", app.ID, r.RawIntake, &intake); err != nil {
			return Application{}, err
		}
		app.Intake = intake
	}
	return app, nil
}

func (h *Handler) loadApplicationClaimOn(ctx context.Context, q db.DBTX, orgID, id string) (*Application, string, error) {
	if !db.IsUUID(id) {
		return nil, "", nil
	}
	raw, err := scanRawApplication(q.QueryRow(ctx,
		`SELECT `+applicationSelectCols+`
		 FROM applications
		 WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
		 LIMIT 1`,
		orgID, id,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	app, err := h.openApplicationRow(ctx, orgID, raw)
	if err != nil {
		return nil, "", err
	}
	return &app, raw.VersionText, nil
}

func (h *Handler) activeAssigneeIDs(ctx context.Context, scope *db.TenantScope, appID string) ([]string, error) {
	rows, err := scope.Query(ctx,
		`SELECT assignee_user_id
		 FROM application_assignments
		 WHERE organisation_id = $1 AND application_id = $2 AND status = 'active'`,
		scope.OrgID, appID,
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

func (h *Handler) assertActiveMember(ctx context.Context, scope *db.TenantScope, userID string) error {
	if !db.IsUUID(userID) {
		return permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}
	var id string
	err := scope.QueryRow(ctx,
		`SELECT id FROM memberships
		 WHERE organisation_id = $1 AND user_id = $2 AND status = 'active'
		 LIMIT 1`,
		scope.OrgID, userID,
	).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}
	return err
}

func (h *Handler) resolveClientID(ctx context.Context, scope *db.TenantScope, clientID string) (string, error) {
	if !db.IsUUID(clientID) {
		return "", permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}
	var id string
	err := scope.QueryRow(ctx,
		`SELECT id FROM clients
		 WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
		 LIMIT 1`,
		scope.OrgID, clientID,
	).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}
	return id, err
}

// GetApplication fetches a single application after enforcing CanReadApplication
// and auditing the view (success or denied). Never distinguishes missing from forbidden.
func (h *Handler) GetApplication(ctx context.Context, id string) (*ApplicationDetail, error) {
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	readable, err := CanReadApplication(ctx, scope, id)
	if err != nil {
		return nil, err
	}
	var app *Application
	if readable {
		app, _, err = h.loadApplicationClaimOn(ctx, scope, scope.OrgID, id)
		if err != nil {
			return nil, err
		}
	}
	if !readable || app == nil {
		resID := id
		reason := "application.not_readable"
		_, _ = audit.RecordAudit(ctx, h.Pool, audit.EventInput{
			Action:       "application.viewed",
			ResourceType: "application",
			ResourceID:   &resID,
			Result:       audit.ResultDenied,
			Reason:       &reason,
		})
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}

	assignees, err := h.activeAssigneeIDs(ctx, scope, id)
	if err != nil {
		return nil, err
	}

	resID := id
	if _, err := audit.RecordAudit(ctx, h.Pool, audit.EventInput{
		Action:       "application.viewed",
		ResourceType: "application",
		ResourceID:   &resID,
		Result:       audit.ResultSuccess,
	}); err != nil {
		return nil, err
	}

	return &ApplicationDetail{
		Application:     *app,
		AssigneeUserIDs: assignees,
	}, nil
}

// GetApplicationCaseRecord loads the application along with assignments, status
// history, and decrypted notes after enforcing GetApplication.
func (h *Handler) GetApplicationCaseRecord(ctx context.Context, id string) (*ApplicationCaseRecord, error) {
	detail, err := h.GetApplication(ctx, id)
	if err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}

	// Assignments
	aRows, err := scope.Query(ctx,
		`SELECT id, organisation_id, application_id, assignee_user_id, assigned_by_user_id,
		        role_context, status, assigned_at, released_at, created_at, updated_at
		 FROM application_assignments
		 WHERE organisation_id = $1 AND application_id = $2
		 ORDER BY assigned_at DESC`,
		scope.OrgID, id,
	)
	if err != nil {
		return nil, err
	}
	assignments := make([]ApplicationAssignment, 0)
	for aRows.Next() {
		var a ApplicationAssignment
		if err := aRows.Scan(
			&a.ID, &a.OrganisationID, &a.ApplicationID, &a.AssigneeUserID, &a.AssignedByUserID,
			&a.RoleContext, &a.Status, &a.AssignedAt, &a.ReleasedAt, &a.CreatedAt, &a.UpdatedAt,
		); err != nil {
			aRows.Close()
			return nil, err
		}
		assignments = append(assignments, a)
	}
	aRows.Close()
	if err := aRows.Err(); err != nil {
		return nil, err
	}

	// Status history
	hRows, err := scope.Query(ctx,
		`SELECT id, organisation_id, application_id, from_status, to_status,
		        action, actor_user_id, note, created_at
		 FROM application_status_history
		 WHERE organisation_id = $1 AND application_id = $2
		 ORDER BY created_at DESC`,
		scope.OrgID, id,
	)
	if err != nil {
		return nil, err
	}
	history := make([]ApplicationStatusHistory, 0)
	for hRows.Next() {
		var item ApplicationStatusHistory
		if err := hRows.Scan(
			&item.ID, &item.OrganisationID, &item.ApplicationID, &item.FromStatus, &item.ToStatus,
			&item.Action, &item.ActorUserID, &item.Note, &item.CreatedAt,
		); err != nil {
			hRows.Close()
			return nil, err
		}
		history = append(history, item)
	}
	hRows.Close()
	if err := hRows.Err(); err != nil {
		return nil, err
	}

	// Notes
	nRows, err := scope.Query(ctx,
		`SELECT id, organisation_id, application_id, author_user_id, body, visibility,
		        created_at, updated_at, deleted_at
		 FROM application_notes
		 WHERE organisation_id = $1 AND application_id = $2 AND deleted_at IS NULL
		 ORDER BY created_at DESC`,
		scope.OrgID, id,
	)
	if err != nil {
		return nil, err
	}
	notes := make([]ApplicationNote, 0)
	for nRows.Next() {
		var n ApplicationNote
		if err := nRows.Scan(
			&n.ID, &n.OrganisationID, &n.ApplicationID, &n.AuthorUserID, &n.Body, &n.Visibility,
			&n.CreatedAt, &n.UpdatedAt, &n.DeletedAt,
		); err != nil {
			nRows.Close()
			return nil, err
		}
		opened, err := h.Crypto.OpenField(ctx, scope.OrgID, "application_notes", "body", n.ID, n.Body)
		if err != nil {
			nRows.Close()
			return nil, err
		}
		n.Body = opened
		notes = append(notes, n)
	}
	nRows.Close()
	if err := nRows.Err(); err != nil {
		return nil, err
	}

	return &ApplicationCaseRecord{
		Application:     detail.Application,
		AssigneeUserIDs: detail.AssigneeUserIDs,
		Assignments:     assignments,
		StatusHistory:   history,
		Notes:           notes,
	}, nil
}

// ListApplications returns a filtered, keyset-paginated list of applications
// readable by the authenticated actor, with decrypted applicant_name and intake.
func (h *Handler) ListApplications(ctx context.Context, input ListApplicationsInput) (*ApplicationListResult, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}

	limit := input.Limit
	if limit == 0 {
		limit = 25
	}
	if limit < 1 || limit > 100 {
		return nil, db.ErrInvalidRequest()
	}
	offset := input.Offset
	if offset < 0 {
		return nil, db.ErrInvalidRequest()
	}

	var cursor *ApplicationCursor
	if input.Cursor != "" {
		if len(input.Cursor) > 400 {
			return nil, db.ErrInvalidRequest()
		}
		cursor = DecodeApplicationCursor(input.Cursor)
		if cursor == nil {
			return nil, db.ErrInvalidRequest()
		}
		offset = 0
	}

	if input.Status != "" && !IsValidStatus(input.Status) {
		return nil, db.ErrInvalidRequest()
	}
	if input.AssigneeUserID != "" && input.AssigneeUserID != NobodyAssigned && !db.IsUUID(input.AssigneeUserID) {
		return nil, db.ErrInvalidRequest()
	}
	if input.ApplicantUserID != "" && !db.IsUUID(input.ApplicantUserID) {
		return nil, db.ErrInvalidRequest()
	}
	if len(input.Query) > 200 {
		return nil, db.ErrInvalidRequest()
	}

	argIdx := 1
	args := make([]any, 0, 12)
	nextArg := func(v any) string {
		n := argIdx
		argIdx++
		args = append(args, v)
		return fmt.Sprintf("$%d", n)
	}

	where := []string{
		"a.organisation_id = " + nextArg(scope.OrgID),
		"a.deleted_at IS NULL",
	}

	readCond, readArgs := ReadableCondition(tc, "a", &argIdx)
	if readCond == "FALSE" {
		return &ApplicationListResult{
			Items:      []Application{},
			Limit:      limit,
			Offset:     offset,
			NextCursor: nil,
		}, nil
	}
	if readCond != "TRUE" {
		where = append(where, readCond)
		args = append(args, readArgs...)
	}

	if input.Status != "" {
		where = append(where, "a.status = "+nextArg(input.Status))
	}
	if input.AssigneeUserID == NobodyAssigned {
		openStrs := make([]string, len(OpenStatuses))
		for i, s := range OpenStatuses {
			openStrs[i] = string(s)
		}
		where = append(where, fmt.Sprintf(
			`(a.status = ANY(%s::application_status[]) `+
				`AND NOT EXISTS (`+
				`  SELECT 1 FROM memberships m `+
				`  WHERE m.organisation_id = a.organisation_id `+
				`    AND m.user_id = a.current_assignee_user_id `+
				`    AND m.status = 'active'`+
				`) `+
				`AND NOT EXISTS (`+
				`  SELECT 1 FROM clients c `+
				`  INNER JOIN team_memberships tm `+
				`    ON tm.organisation_id = c.organisation_id AND tm.team_id = c.assigned_team_id `+
				`  INNER JOIN memberships m `+
				`    ON m.organisation_id = tm.organisation_id AND m.user_id = tm.user_id AND m.status = 'active' `+
				`  WHERE c.organisation_id = a.organisation_id `+
				`    AND c.id = a.client_id `+
				`    AND c.deleted_at IS NULL`+
				`))`,
			nextArg(openStrs),
		))
	} else if input.AssigneeUserID != "" {
		where = append(where, "a.current_assignee_user_id = "+nextArg(input.AssigneeUserID))
	}
	if input.ApplicantUserID != "" {
		where = append(where, "a.applicant_user_id = "+nextArg(input.ApplicantUserID))
	}
	if cursor != nil {
		pTime := nextArg(cursor.CreatedAt)
		pID := nextArg(cursor.ID)
		where = append(where, fmt.Sprintf("(a.created_at, a.id) < (%s::timestamptz, %s::uuid)", pTime, pID))
	}
	if trimmedQ := strings.TrimSpace(input.Query); trimmedQ != "" {
		if norm := crypto.NormalizeSearchTerm(trimmedQ); norm != "" {
			bidxKey, err := h.Crypto.BlindIndexKey(ctx, scope.OrgID)
			if err != nil {
				return nil, err
			}
			mac := crypto.BlindIndex(bidxKey, norm)
			crypto.ZeroBytes(bidxKey)
			pMac := nextArg(mac)
			where = append(where, fmt.Sprintf(
				"(a.reference_bidx = %s OR a.applicant_name_bidx = %s OR a.applicant_name_token_bidx @> ARRAY[%s]::text[])",
				pMac, pMac, pMac,
			))
		}
	}

	limitParam := nextArg(limit + 1)
	offsetParam := nextArg(offset)

	sqlQuery := `
		SELECT
			a.id, a.organisation_id, a.reference, a.external_reference, a.applicant_user_id,
			a.applicant_name, a.status, a.priority, a.current_assignee_user_id, a.client_id,
			a.created_by_user_id, a.intake, a.submitted_at, a.decided_at, a.withdrawn_at,
			a.withdrawn_reason, a.closed_at, a.communications_paused_at,
			a.communications_paused_by_user_id, a.communications_pause_reason,
			a.anonymised_at, a.created_at, a.updated_at, a.version, a.deleted_at,
			to_char(a.version AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"') AS version_text,
			to_char(a.created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"') AS cursor_at
		FROM applications a
		WHERE ` + strings.Join(where, " AND ") + `
		ORDER BY a.created_at DESC, a.id DESC
		LIMIT ` + limitParam + ` OFFSET ` + offsetParam

	rows, err := scope.Query(ctx, sqlQuery, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type rowWithCursor struct {
		raw      rawApplicationRow
		cursorAt string
	}
	fetched := make([]rowWithCursor, 0, limit+1)
	for rows.Next() {
		var entry rowWithCursor
		if err := rows.Scan(
			&entry.raw.ID, &entry.raw.OrganisationID, &entry.raw.Reference, &entry.raw.ExternalReference,
			&entry.raw.ApplicantUserID, &entry.raw.ApplicantName, &entry.raw.Status, &entry.raw.Priority,
			&entry.raw.CurrentAssigneeUserID, &entry.raw.ClientID, &entry.raw.CreatedByUserID,
			&entry.raw.RawIntake, &entry.raw.SubmittedAt, &entry.raw.DecidedAt, &entry.raw.WithdrawnAt,
			&entry.raw.WithdrawnReason, &entry.raw.ClosedAt, &entry.raw.CommunicationsPausedAt,
			&entry.raw.CommunicationsPausedByUserID, &entry.raw.CommunicationsPauseReason,
			&entry.raw.AnonymisedAt, &entry.raw.CreatedAt, &entry.raw.UpdatedAt, &entry.raw.Version,
			&entry.raw.DeletedAt, &entry.raw.VersionText, &entry.cursorAt,
		); err != nil {
			return nil, err
		}
		fetched = append(fetched, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	hasMore := len(fetched) > limit
	if hasMore {
		fetched = fetched[:limit]
	}

	items := make([]Application, 0, len(fetched))
	for i := range fetched {
		opened, err := h.openApplicationRow(ctx, scope.OrgID, &fetched[i].raw)
		if err != nil {
			return nil, err
		}
		items = append(items, opened)
	}

	var nextCursor *string
	if hasMore && len(fetched) > 0 {
		last := fetched[len(fetched)-1]
		tok := EncodeApplicationCursor(ApplicationCursor{
			CreatedAt: last.cursorAt,
			ID:        last.raw.ID,
		})
		nextCursor = &tok
	}

	return &ApplicationListResult{
		Items:      items,
		Limit:      limit,
		Offset:     offset,
		NextCursor: nextCursor,
	}, nil
}

func validateApplicantName(name string) (string, error) {
	trimmed := strings.TrimSpace(name)
	if len(trimmed) == 0 || len([]rune(trimmed)) > 200 || strings.ContainsRune(trimmed, '\uFFFD') {
		return "", db.ErrInvalidRequest()
	}
	return trimmed, nil
}

func validateExternalRef(ref *string) (*string, error) {
	if ref == nil {
		return nil, nil
	}
	trimmed := strings.TrimSpace(*ref)
	if len(trimmed) == 0 || len([]rune(trimmed)) > 120 || hasControlChars(trimmed) {
		return nil, db.ErrInvalidRequest()
	}
	return &trimmed, nil
}

// CreateApplication creates a new draft application, sealing applicant_name &
// intake, computing blind indexes, writing initial status history and audit.
func (h *Handler) CreateApplication(ctx context.Context, input CreateApplicationInput) (*Application, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermApplicationCreate); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	if err := scope.AssertWritable(); err != nil {
		return nil, err
	}

	applicantName, err := validateApplicantName(input.ApplicantName)
	if err != nil {
		return nil, err
	}
	extRef, err := validateExternalRef(input.ExternalReference)
	if err != nil {
		return nil, err
	}
	priority := input.Priority
	if priority == "" {
		priority = "normal"
	}
	if !IsValidPriority(priority) {
		return nil, db.ErrInvalidRequest()
	}
	if input.ApplicantUserID != nil && *input.ApplicantUserID != "" && !db.IsUUID(*input.ApplicantUserID) {
		return nil, db.ErrInvalidRequest()
	}
	if input.ClientID != nil && *input.ClientID != "" && !db.IsUUID(*input.ClientID) {
		return nil, db.ErrInvalidRequest()
	}

	applicantOnly := isApplicantOnlyRoleSet(tc.Roles)
	if applicantOnly {
		var orgStatus string
		var publicOpen bool
		err := scope.QueryRow(ctx,
			`SELECT status, public_applications_open FROM organisations WHERE id = $1 LIMIT 1`,
			scope.OrgID,
		).Scan(&orgStatus, &publicOpen)
		if err != nil || orgStatus != "active" || !publicOpen {
			reason := "application.public_intake_closed"
			_, _ = audit.RecordAudit(ctx, h.Pool, audit.EventInput{
				Action:       "application.created",
				ResourceType: "application",
				Result:       audit.ResultDenied,
				Reason:       &reason,
			})
			return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
		}
	}

	var clientID *string
	if !applicantOnly && input.ClientID != nil && *input.ClientID != "" {
		resolved, err := h.resolveClientID(ctx, scope, *input.ClientID)
		if err != nil {
			return nil, err
		}
		clientID = &resolved
	}

	var applicantUserID *string
	if applicantOnly {
		uid := tc.UserID
		applicantUserID = &uid
		priority = "normal"
		extRef = nil
	} else if input.ApplicantUserID != nil && *input.ApplicantUserID != "" {
		if *input.ApplicantUserID != tc.UserID {
			if err := h.assertActiveMember(ctx, scope, *input.ApplicantUserID); err != nil {
				return nil, err
			}
		}
		uid := *input.ApplicantUserID
		applicantUserID = &uid
	}

	id := db.NewUUIDv7()
	reference := MakeApplicationReference(id, h.now())

	sealedName, err := h.Crypto.SealField(ctx, scope.OrgID, "applications", "applicant_name", id, applicantName)
	if err != nil {
		return nil, err
	}
	var sealedIntake *string
	if input.Intake != nil {
		s, err := h.Crypto.SealJSON(ctx, scope.OrgID, "applications", "intake", id, input.Intake)
		if err != nil {
			return nil, err
		}
		sealedIntake = &s
	}

	bidxKey, err := h.Crypto.BlindIndexKey(ctx, scope.OrgID)
	if err != nil {
		return nil, err
	}
	referenceBidx := crypto.BlindIndex(bidxKey, reference)
	applicantNameBidx := crypto.BlindIndex(bidxKey, applicantName)
	applicantNameTokenBidx := crypto.BlindIndexTokens(bidxKey, applicantName)
	crypto.ZeroBytes(bidxKey)

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	raw, err := scanRawApplication(tx.QueryRow(ctx,
		`INSERT INTO applications (
			id, organisation_id, reference, external_reference,
			applicant_name, applicant_user_id, client_id, priority,
			intake, reference_bidx, applicant_name_bidx, applicant_name_token_bidx,
			created_by_user_id, status
		) VALUES (
			$1, $2, $3, $4,
			$5, $6, $7, $8,
			$9::jsonb, $10, $11, $12,
			$13, 'draft'
		)
		RETURNING `+applicationSelectCols,
		id, scope.OrgID, reference, extRef,
		sealedName, applicantUserID, clientID, priority,
		sealedIntake, referenceBidx, applicantNameBidx, applicantNameTokenBidx,
		tc.UserID,
	))
	if err != nil {
		if isExternalRefUniqueViolation(err) {
			return nil, db.NewAppError(409, "EXTERNAL_REFERENCE_CONFLICT", "An application with this external reference already exists.")
		}
		return nil, err
	}

	historyID := db.NewUUIDv7()
	if _, err := tx.Exec(ctx,
		`INSERT INTO application_status_history (
			id, organisation_id, application_id, from_status, to_status, action, actor_user_id
		) VALUES ($1, $2, $3, NULL, 'draft', 'create', $4)`,
		historyID, scope.OrgID, id, tc.UserID,
	); err != nil {
		return nil, err
	}

	resID := id
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "application.created",
		ResourceType: "application",
		ResourceID:   &resID,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data: map[string]any{
				"reference": reference,
				"status":    string(StatusDraft),
				"priority":  priority,
				"clientId":  clientID,
			},
			Allow: []string{"reference", "status", "priority", "clientId"},
		},
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	opened, err := h.openApplicationRow(ctx, scope.OrgID, raw)
	if err != nil {
		return nil, err
	}
	return &opened, nil
}

// UpdateIntake updates intake fields with optimistic concurrency checks.
func (h *Handler) UpdateIntake(ctx context.Context, id string, input UpdateIntakeInput) (*Application, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermApplicationUpdateIntake); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	if err := scope.AssertWritable(); err != nil {
		return nil, err
	}

	if input.ApplicantName == nil && input.Priority == nil && !input.HasIntake && input.ClientID == nil {
		return nil, db.ErrInvalidRequest()
	}
	var newName string
	if input.ApplicantName != nil {
		newName, err = validateApplicantName(*input.ApplicantName)
		if err != nil {
			return nil, err
		}
	}
	if input.Priority != nil && !IsValidPriority(*input.Priority) {
		return nil, db.ErrInvalidRequest()
	}
	if input.ClientID != nil && !db.IsUUID(*input.ClientID) {
		return nil, db.ErrInvalidRequest()
	}
	if input.Expected != nil {
		if input.Expected.Priority != nil && !IsValidPriority(*input.Expected.Priority) {
			return nil, db.ErrInvalidRequest()
		}
		if input.Expected.ClientID.Set && input.Expected.ClientID.Value != nil && !db.IsUUID(*input.Expected.ClientID.Value) {
			return nil, db.ErrInvalidRequest()
		}
	}

	existing, versionText, err := h.loadApplicationClaimOn(ctx, scope, scope.OrgID, id)
	if err != nil {
		return nil, err
	}
	if existing == nil {
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}

	if input.Expected != nil {
		if input.Expected.ApplicantName != nil && *input.Expected.ApplicantName != existing.ApplicantName {
			return nil, db.ErrConcurrencyConflict(intakeChangedMsg)
		}
		if input.Expected.Priority != nil && *input.Expected.Priority != existing.Priority {
			return nil, db.ErrConcurrencyConflict(intakeChangedMsg)
		}
		if input.Expected.ClientID.Set {
			expVal := input.Expected.ClientID.Value
			if (expVal == nil) != (existing.ClientID == nil) || (expVal != nil && *expVal != *existing.ClientID) {
				return nil, db.ErrConcurrencyConflict(intakeChangedMsg)
			}
		}
	}

	setClauses := []string{"version = clock_timestamp()", "updated_at = now()"}
	args := []any{}
	argIdx := 1
	nextArg := func(v any) string {
		n := argIdx
		argIdx++
		args = append(args, v)
		return fmt.Sprintf("$%d", n)
	}

	changed := make([]string, 0, 4)
	if input.ApplicantName != nil {
		sealedName, err := h.Crypto.SealField(ctx, scope.OrgID, "applications", "applicant_name", id, newName)
		if err != nil {
			return nil, err
		}
		bidxKey, err := h.Crypto.BlindIndexKey(ctx, scope.OrgID)
		if err != nil {
			return nil, err
		}
		nameBidx := crypto.BlindIndex(bidxKey, newName)
		nameTokens := crypto.BlindIndexTokens(bidxKey, newName)
		crypto.ZeroBytes(bidxKey)

		setClauses = append(setClauses,
			"applicant_name = "+nextArg(sealedName),
			"applicant_name_bidx = "+nextArg(nameBidx),
			"applicant_name_token_bidx = "+nextArg(nameTokens),
		)
		if newName != existing.ApplicantName {
			changed = append(changed, "applicantName")
		}
	}
	if input.Priority != nil {
		setClauses = append(setClauses, "priority = "+nextArg(*input.Priority))
		if *input.Priority != existing.Priority {
			changed = append(changed, "priority")
		}
	}
	if input.HasIntake {
		var sealedIntake *string
		if input.Intake != nil {
			s, err := h.Crypto.SealJSON(ctx, scope.OrgID, "applications", "intake", id, input.Intake)
			if err != nil {
				return nil, err
			}
			sealedIntake = &s
		}
		setClauses = append(setClauses, "intake = "+nextArg(sealedIntake)+"::jsonb")
		changed = append(changed, "intake")
	}
	if input.ClientID != nil {
		resolved, err := h.resolveClientID(ctx, scope, *input.ClientID)
		if err != nil {
			return nil, err
		}
		setClauses = append(setClauses, "client_id = "+nextArg(resolved))
		if existing.ClientID == nil || *existing.ClientID != resolved {
			changed = append(changed, "clientId")
		}
	}

	pOrg := nextArg(scope.OrgID)
	pID := nextArg(id)
	pVer := nextArg(versionText)

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	raw, err := scanRawApplication(tx.QueryRow(ctx,
		`UPDATE applications SET `+strings.Join(setClauses, ", ")+`
		 WHERE organisation_id = `+pOrg+`
		   AND id = `+pID+`
		   AND deleted_at IS NULL
		   AND to_char(version AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"') = `+pVer+`
		 RETURNING `+applicationSelectCols,
		args...,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrConcurrencyConflict(intakeChangedMsg)
	}
	if err != nil {
		return nil, err
	}

	resID := id
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "application.updated",
		ResourceType: "application",
		ResourceID:   &resID,
		Result:       audit.ResultSuccess,
		Before: &audit.MetaInput{
			Data:  map[string]any{"priority": existing.Priority},
			Allow: []string{"priority"},
		},
		After: &audit.MetaInput{
			Data:  map[string]any{"changed": changed, "priority": raw.Priority},
			Allow: []string{"changed", "priority"},
		},
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	opened, err := h.openApplicationRow(ctx, scope.OrgID, raw)
	if err != nil {
		return nil, err
	}
	return &opened, nil
}

// AssignApplication assigns (or reassigns) an application to an active member.
// If allowSelfIntake is true and assigneeUserID == tc.UserID, permits either
// application:assign or application:update-intake.
func (h *Handler) AssignApplication(ctx context.Context, id, assigneeUserID string, roleContext *string, allowSelfIntake bool) (*ApplicationAssignment, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if allowSelfIntake && assigneeUserID == tc.UserID {
		if err := requireAnyPerm(tc, permissions.PermApplicationAssign, permissions.PermApplicationUpdateIntake); err != nil {
			return nil, err
		}
	} else {
		if err := requirePerm(tc, permissions.PermApplicationAssign); err != nil {
			return nil, err
		}
	}
	if !db.IsUUID(id) || !db.IsUUID(assigneeUserID) {
		return nil, db.ErrInvalidRequest()
	}
	if roleContext != nil {
		t := strings.TrimSpace(*roleContext)
		if t == "" || len([]rune(t)) > 100 {
			return nil, db.ErrInvalidRequest()
		}
		roleContext = &t
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	if err := scope.AssertWritable(); err != nil {
		return nil, err
	}
	if err := h.assertActiveMember(ctx, scope, assigneeUserID); err != nil {
		return nil, err
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var lockedID string
	err = tx.QueryRow(ctx,
		`SELECT id FROM applications
		 WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
		 FOR UPDATE`,
		scope.OrgID, id,
	).Scan(&lockedID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}
	if err != nil {
		return nil, err
	}

	relTag, err := tx.Exec(ctx,
		`UPDATE application_assignments
		 SET status = 'released', released_at = now(), updated_at = now()
		 WHERE organisation_id = $1 AND application_id = $2 AND status = 'active'`,
		scope.OrgID, id,
	)
	if err != nil {
		return nil, err
	}
	isReassignment := relTag.RowsAffected() > 0

	assignID := db.NewUUIDv7()
	var assignment ApplicationAssignment
	err = tx.QueryRow(ctx,
		`INSERT INTO application_assignments (
			id, organisation_id, application_id, assignee_user_id, assigned_by_user_id,
			role_context, status
		) VALUES ($1, $2, $3, $4, $5, $6, 'active')
		RETURNING id, organisation_id, application_id, assignee_user_id, assigned_by_user_id,
		          role_context, status, assigned_at, released_at, created_at, updated_at`,
		assignID, scope.OrgID, id, assigneeUserID, tc.UserID, roleContext,
	).Scan(
		&assignment.ID, &assignment.OrganisationID, &assignment.ApplicationID,
		&assignment.AssigneeUserID, &assignment.AssignedByUserID, &assignment.RoleContext,
		&assignment.Status, &assignment.AssignedAt, &assignment.ReleasedAt,
		&assignment.CreatedAt, &assignment.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}

	if _, err := tx.Exec(ctx,
		`UPDATE applications SET current_assignee_user_id = $1, updated_at = now()
		 WHERE organisation_id = $2 AND id = $3`,
		assigneeUserID, scope.OrgID, id,
	); err != nil {
		return nil, err
	}

	auditAction := "assignment.assigned"
	if isReassignment {
		auditAction = "assignment.reassigned"
	}
	resID := assignment.ID
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       auditAction,
		ResourceType: "assignment",
		ResourceID:   &resID,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data: map[string]any{
				"applicationId":  id,
				"assigneeUserId": assigneeUserID,
			},
			Allow: []string{"applicationId", "assigneeUserId"},
		},
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &assignment, nil
}

// BulkAssignApplications assigns up to 50 applications to a single active member.
func (h *Handler) BulkAssignApplications(ctx context.Context, applicationIDs []string, assigneeUserID string, roleContext *string) (*BulkAssignResult, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermApplicationAssign); err != nil {
		return nil, err
	}
	if len(applicationIDs) < 1 || len(applicationIDs) > 50 || !db.IsUUID(assigneeUserID) {
		return nil, db.ErrInvalidRequest()
	}
	uniqueIDs := make([]string, 0, len(applicationIDs))
	seen := make(map[string]bool, len(applicationIDs))
	for _, rawID := range applicationIDs {
		if !db.IsUUID(rawID) {
			return nil, db.ErrInvalidRequest()
		}
		if !seen[rawID] {
			seen[rawID] = true
			uniqueIDs = append(uniqueIDs, rawID)
		}
	}
	if roleContext != nil {
		t := strings.TrimSpace(*roleContext)
		if t == "" || len([]rune(t)) > 100 {
			return nil, db.ErrInvalidRequest()
		}
		roleContext = &t
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	if err := scope.AssertWritable(); err != nil {
		return nil, err
	}
	if err := h.assertActiveMember(ctx, scope, assigneeUserID); err != nil {
		return nil, err
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	lockedRows, err := tx.Query(ctx,
		`SELECT id FROM applications
		 WHERE organisation_id = $1 AND id = ANY($2::uuid[]) AND deleted_at IS NULL
		 ORDER BY id ASC
		 FOR UPDATE`,
		scope.OrgID, uniqueIDs,
	)
	if err != nil {
		return nil, err
	}
	foundSet := make(map[string]bool, len(uniqueIDs))
	for lockedRows.Next() {
		var fid string
		if err := lockedRows.Scan(&fid); err != nil {
			lockedRows.Close()
			return nil, err
		}
		foundSet[fid] = true
	}
	lockedRows.Close()
	if err := lockedRows.Err(); err != nil {
		return nil, err
	}

	succeeded := make([]string, 0, len(foundSet))
	skipped := make([]BulkAssignSkipped, 0)
	for _, id := range uniqueIDs {
		if foundSet[id] {
			succeeded = append(succeeded, id)
		} else {
			skipped = append(skipped, BulkAssignSkipped{ID: id, Reason: "unavailable"})
		}
	}

	if len(succeeded) == 0 {
		if err := tx.Commit(ctx); err != nil {
			return nil, err
		}
		return &BulkAssignResult{Succeeded: succeeded, Skipped: skipped}, nil
	}

	relRows, err := tx.Query(ctx,
		`UPDATE application_assignments
		 SET status = 'released', released_at = now(), updated_at = now()
		 WHERE organisation_id = $1 AND application_id = ANY($2::uuid[]) AND status = 'active'
		 RETURNING application_id`,
		scope.OrgID, succeeded,
	)
	if err != nil {
		return nil, err
	}
	priorSet := make(map[string]bool)
	for relRows.Next() {
		var aid string
		if err := relRows.Scan(&aid); err != nil {
			relRows.Close()
			return nil, err
		}
		priorSet[aid] = true
	}
	relRows.Close()
	if err := relRows.Err(); err != nil {
		return nil, err
	}

	for _, appID := range succeeded {
		assignID := db.NewUUIDv7()
		if _, err := tx.Exec(ctx,
			`INSERT INTO application_assignments (
				id, organisation_id, application_id, assignee_user_id, assigned_by_user_id,
				role_context, status
			) VALUES ($1, $2, $3, $4, $5, $6, 'active')`,
			assignID, scope.OrgID, appID, assigneeUserID, tc.UserID, roleContext,
		); err != nil {
			return nil, err
		}
		action := "assignment.assigned"
		if priorSet[appID] {
			action = "assignment.reassigned"
		}
		resID := assignID
		if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
			Action:       action,
			ResourceType: "assignment",
			ResourceID:   &resID,
			Result:       audit.ResultSuccess,
			After: &audit.MetaInput{
				Data: map[string]any{
					"applicationId":  appID,
					"assigneeUserId": assigneeUserID,
				},
				Allow: []string{"applicationId", "assigneeUserId"},
			},
		}); err != nil {
			return nil, err
		}
	}

	if _, err := tx.Exec(ctx,
		`UPDATE applications SET current_assignee_user_id = $1, updated_at = now()
		 WHERE organisation_id = $2 AND id = ANY($3::uuid[])`,
		assigneeUserID, scope.OrgID, succeeded,
	); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &BulkAssignResult{Succeeded: succeeded, Skipped: skipped}, nil
}

var errApplicantNotOwner = errors.New("applicant not owner")

// ApplyApplicationTransition writes a workflow transition on a caller-supplied
// transaction without auditing (callers invoke RecordApplicationTransitionAudit
// in the same tx). Exported so decisions.go and meetings can drive atomic
// transitions such as record_decision / schedule_committee / unschedule_committee.
func (h *Handler) ApplyApplicationTransition(
	ctx context.Context,
	tx pgx.Tx,
	id string,
	action ApplicationAction,
	note *string,
) (*AppliedApplicationTransition, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if !IsValidAction(string(action)) {
		return nil, db.ErrInvalidRequest()
	}
	if err := requireAnyPerm(tc, PermissionsForAction(action)...); err != nil {
		return nil, err
	}
	var cleanNote *string
	if note != nil {
		trimmed := strings.TrimSpace(*note)
		if len([]rune(trimmed)) > 2000 {
			return nil, db.ErrInvalidRequest()
		}
		if trimmed != "" {
			cleanNote = &trimmed
		}
	}

	existing, versionText, err := h.loadApplicationClaimOn(ctx, tx, tc.OrganisationID, id)
	if err != nil {
		return nil, err
	}
	if existing == nil {
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}

	// Mixed-role / applicant-only boundary: applicant-only actors may only move
	// their own case.
	if !applicantMayActOnCase(tc.Roles, tc.UserID, existing.ApplicantUserID) {
		return nil, errApplicantNotOwner
	}

	from := ApplicationStatus(existing.Status)
	to, err := NextStatus(action, from)
	if err != nil {
		return nil, err
	}

	now := h.now()
	setClauses := []string{
		"status = $1",
		"version = clock_timestamp()",
		"updated_at = now()",
	}
	args := []any{string(to)}
	argIdx := 2
	nextArg := func(v any) string {
		n := argIdx
		argIdx++
		args = append(args, v)
		return fmt.Sprintf("$%d", n)
	}

	switch action {
	case ActionSubmit:
		setClauses = append(setClauses, "submitted_at = "+nextArg(now))
	case ActionRecordDecision:
		setClauses = append(setClauses, "decided_at = "+nextArg(now))
	case ActionWithdraw:
		setClauses = append(setClauses, "withdrawn_at = "+nextArg(now))
		setClauses = append(setClauses, "withdrawn_reason = "+nextArg(cleanNote))
	case ActionClose:
		setClauses = append(setClauses, "closed_at = "+nextArg(now))
	}

	pOrg := nextArg(tc.OrganisationID)
	pID := nextArg(id)
	pFrom := nextArg(string(from))
	pVer := nextArg(versionText)

	raw, err := scanRawApplication(tx.QueryRow(ctx,
		`UPDATE applications SET `+strings.Join(setClauses, ", ")+`
		 WHERE organisation_id = `+pOrg+`
		   AND id = `+pID+`
		   AND status = `+pFrom+`
		   AND deleted_at IS NULL
		   AND to_char(version AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"') = `+pVer+`
		 RETURNING `+applicationSelectCols,
		args...,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrConcurrencyConflict(transitionChangedMsg)
	}
	if err != nil {
		return nil, err
	}

	histID := db.NewUUIDv7()
	if _, err := tx.Exec(ctx,
		`INSERT INTO application_status_history (
			id, organisation_id, application_id, from_status, to_status,
			action, actor_user_id, note
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		histID, tc.OrganisationID, id, string(from), string(to),
		string(action), tc.UserID, cleanNote,
	); err != nil {
		return nil, err
	}

	opened, err := h.openApplicationRow(ctx, tc.OrganisationID, raw)
	if err != nil {
		return nil, err
	}
	return &AppliedApplicationTransition{
		Application:     opened,
		From:            from,
		To:              to,
		Note:            cleanNote,
		StatusHistoryID: &histID,
	}, nil
}

// RecordApplicationTransitionAudit appends the workflow transition audit event inside tx.
func RecordApplicationTransitionAudit(
	ctx context.Context,
	tx pgx.Tx,
	action ApplicationAction,
	applied *AppliedApplicationTransition,
) error {
	var reason *string
	if applied.Note != nil && *applied.Note != "" && applied.StatusHistoryID != nil {
		if r, err := audit.AuditReason("application.transition_note", *applied.StatusHistoryID); err == nil {
			reason = &r
		}
	}
	afterData := map[string]any{
		"status": string(applied.To),
		"action": string(action),
	}
	if applied.StatusHistoryID != nil {
		afterData["statusHistoryId"] = *applied.StatusHistoryID
	}
	resID := applied.Application.ID
	_, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       Transitions[action].AuditAction,
		ResourceType: "application",
		ResourceID:   &resID,
		Result:       audit.ResultSuccess,
		Reason:       reason,
		Before: &audit.MetaInput{
			Data:  map[string]any{"status": string(applied.From)},
			Allow: []string{"status"},
		},
		After: &audit.MetaInput{
			Data:  afterData,
			Allow: []string{"status", "action", "statusHistoryId"},
		},
	})
	return err
}

// TransitionApplication runs a standalone workflow transition inside its own transaction.
func (h *Handler) TransitionApplication(ctx context.Context, id string, action ApplicationAction, note *string) (*Application, error) {
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	if err := scope.AssertWritable(); err != nil {
		return nil, err
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	applied, err := h.ApplyApplicationTransition(ctx, tx, id, action, note)
	if err != nil {
		_ = tx.Rollback(ctx)
		if errors.Is(err, errApplicantNotOwner) {
			resID := id
			reason := "application.applicant_not_owner"
			_, _ = audit.RecordAudit(ctx, h.Pool, audit.EventInput{
				Action:       Transitions[action].AuditAction,
				ResourceType: "application",
				ResourceID:   &resID,
				Result:       audit.ResultDenied,
				Reason:       &reason,
			})
			return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
		}
		return nil, err
	}

	if err := RecordApplicationTransitionAudit(ctx, tx, action, applied); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &applied.Application, nil
}

// AddNote appends a sealed note (`staff` or `shared`) to an application.
func (h *Handler) AddNote(ctx context.Context, id, body, visibility string) (*ApplicationNote, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireAnyPerm(tc,
		permissions.PermApplicationReadAny,
		permissions.PermApplicationReadAssigned,
		permissions.PermApplicationUpdateIntake,
	); err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(body)
	if trimmed == "" || len([]rune(trimmed)) > 5000 {
		return nil, db.ErrInvalidRequest()
	}

	// Accept canonical DB/TS values ('staff', 'shared') as well as alias terms
	// ('internal', 'shared_with_applicant') normalized to canonical DB values.
	switch visibility {
	case "", "staff", "internal":
		visibility = "staff"
	case "shared", "shared_with_applicant":
		visibility = "shared"
	default:
		return nil, db.ErrInvalidRequest()
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	if err := scope.AssertWritable(); err != nil {
		return nil, err
	}

	existing, _, err := h.loadApplicationClaimOn(ctx, scope, scope.OrgID, id)
	if err != nil {
		return nil, err
	}
	if existing == nil {
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}

	noteID := db.NewUUIDv7()
	sealedBody, err := h.Crypto.SealField(ctx, scope.OrgID, "application_notes", "body", noteID, trimmed)
	if err != nil {
		return nil, err
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var note ApplicationNote
	err = tx.QueryRow(ctx,
		`INSERT INTO application_notes (
			id, organisation_id, application_id, author_user_id, body, visibility
		) VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING id, organisation_id, application_id, author_user_id, body, visibility,
		          created_at, updated_at, deleted_at`,
		noteID, scope.OrgID, id, tc.UserID, sealedBody, visibility,
	).Scan(
		&note.ID, &note.OrganisationID, &note.ApplicationID, &note.AuthorUserID,
		&note.Body, &note.Visibility, &note.CreatedAt, &note.UpdatedAt, &note.DeletedAt,
	)
	if err != nil {
		return nil, err
	}

	resID := note.ID
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "record.created",
		ResourceType: "record",
		ResourceID:   &resID,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data:  map[string]any{"applicationId": id, "visibility": visibility},
			Allow: []string{"applicationId", "visibility"},
		},
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	note.Body = trimmed
	return &note, nil
}

// PauseApplicationCommunications pauses outbound correspondence and automated
// reminders using a closed coded reason (`sorry_business|family_request|administrative_hold`).
func (h *Handler) PauseApplicationCommunications(ctx context.Context, id, reason string) (*CommunicationPauseState, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireAnyPerm(tc, permissions.PermApplicationUpdateIntake, permissions.PermApplicationAssign); err != nil {
		return nil, err
	}
	if !db.IsUUID(id) {
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}
	if reason == "" {
		reason = string(PauseReasonSorryBusiness)
	}
	if !IsValidPauseReason(reason) {
		return nil, db.ErrInvalidRequest()
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	if err := scope.AssertWritable(); err != nil {
		return nil, err
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var existing CommunicationPauseState
	err = tx.QueryRow(ctx,
		`SELECT id, communications_paused_at, communications_paused_by_user_id, communications_pause_reason
		 FROM applications
		 WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
		 FOR UPDATE`,
		scope.OrgID, id,
	).Scan(&existing.ID, &existing.CommunicationsPausedAt, &existing.CommunicationsPausedByUserID, &existing.CommunicationsPauseReason)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}
	if err != nil {
		return nil, err
	}

	if existing.CommunicationsPausedAt != nil && existing.CommunicationsPauseReason != nil && *existing.CommunicationsPauseReason == reason {
		if err := tx.Commit(ctx); err != nil {
			return nil, err
		}
		return &existing, nil
	}

	pausedAt := h.now()
	if existing.CommunicationsPausedAt != nil {
		pausedAt = *existing.CommunicationsPausedAt
	}

	var saved CommunicationPauseState
	err = tx.QueryRow(ctx,
		`UPDATE applications
		 SET communications_paused_at = $1,
		     communications_paused_by_user_id = $2,
		     communications_pause_reason = $3,
		     updated_at = now()
		 WHERE organisation_id = $4 AND id = $5 AND deleted_at IS NULL
		 RETURNING id, communications_paused_at, communications_paused_by_user_id, communications_pause_reason`,
		pausedAt, tc.UserID, reason, scope.OrgID, id,
	).Scan(&saved.ID, &saved.CommunicationsPausedAt, &saved.CommunicationsPausedByUserID, &saved.CommunicationsPauseReason)
	if err != nil {
		return nil, err
	}

	resID := id
	auditReason := "communications.paused"
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "application.updated",
		ResourceType: "application",
		ResourceID:   &resID,
		Result:       audit.ResultSuccess,
		Reason:       &auditReason,
		Before: &audit.MetaInput{
			Data: map[string]any{
				"communicationsPaused":      existing.CommunicationsPausedAt != nil,
				"communicationsPauseReason": existing.CommunicationsPauseReason,
			},
			Allow: []string{"communicationsPaused", "communicationsPauseReason"},
		},
		After: &audit.MetaInput{
			Data: map[string]any{
				"communicationsPaused":      true,
				"communicationsPauseReason": reason,
			},
			Allow: []string{"communicationsPaused", "communicationsPauseReason"},
		},
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &saved, nil
}

// ResumeApplicationCommunications clears an active communication pause.
func (h *Handler) ResumeApplicationCommunications(ctx context.Context, id string) (*CommunicationPauseState, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireAnyPerm(tc, permissions.PermApplicationUpdateIntake, permissions.PermApplicationAssign); err != nil {
		return nil, err
	}
	if !db.IsUUID(id) {
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	if err := scope.AssertWritable(); err != nil {
		return nil, err
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var existing CommunicationPauseState
	err = tx.QueryRow(ctx,
		`SELECT id, communications_paused_at, communications_paused_by_user_id, communications_pause_reason
		 FROM applications
		 WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
		 FOR UPDATE`,
		scope.OrgID, id,
	).Scan(&existing.ID, &existing.CommunicationsPausedAt, &existing.CommunicationsPausedByUserID, &existing.CommunicationsPauseReason)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}
	if err != nil {
		return nil, err
	}

	if existing.CommunicationsPausedAt == nil {
		if err := tx.Commit(ctx); err != nil {
			return nil, err
		}
		return &CommunicationPauseState{ID: existing.ID}, nil
	}

	var saved CommunicationPauseState
	err = tx.QueryRow(ctx,
		`UPDATE applications
		 SET communications_paused_at = NULL,
		     communications_paused_by_user_id = NULL,
		     communications_pause_reason = NULL,
		     updated_at = now()
		 WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
		 RETURNING id, communications_paused_at, communications_paused_by_user_id, communications_pause_reason`,
		scope.OrgID, id,
	).Scan(&saved.ID, &saved.CommunicationsPausedAt, &saved.CommunicationsPausedByUserID, &saved.CommunicationsPauseReason)
	if err != nil {
		return nil, err
	}

	resID := id
	auditReason := "communications.resumed"
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "application.updated",
		ResourceType: "application",
		ResourceID:   &resID,
		Result:       audit.ResultSuccess,
		Reason:       &auditReason,
		Before: &audit.MetaInput{
			Data: map[string]any{
				"communicationsPaused":      true,
				"communicationsPauseReason": existing.CommunicationsPauseReason,
			},
			Allow: []string{"communicationsPaused", "communicationsPauseReason"},
		},
		After: &audit.MetaInput{
			Data: map[string]any{
				"communicationsPaused":      false,
				"communicationsPauseReason": nil,
			},
			Allow: []string{"communicationsPaused", "communicationsPauseReason"},
		},
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &saved, nil
}

// ---------------------------------------------------------------------------
// APP 12 Subject Access Bundle
// ---------------------------------------------------------------------------

// ApplicationSubjectBundle matches the exact JSON schema of src/domains/applications/subject-bundle.ts.
type ApplicationSubjectBundle struct {
	SchemaVersion      string                            `json:"schemaVersion"`
	GeneratedAt        string                            `json:"generatedAt"`
	Notice             SubjectBundleNoticeJSON           `json:"notice"`
	Organisation       SubjectBundleOrganisationJSON     `json:"organisation"`
	TablesCovered      []string                          `json:"tablesCovered"`
	OmittedSections    []pdf.SubjectBundleOmittedSection `json:"omittedSections"`
	Application        SubjectBundleApplicationJSON      `json:"application"`
	StatusHistory      []SubjectBundleStatusEntryJSON    `json:"statusHistory"`
	SharedNotes        []SubjectBundleNoteJSON           `json:"sharedNotes"`
	Evidence           []SubjectBundleEvidenceJSON       `json:"evidence"`
	EvidenceRequests   []SubjectBundleEvidenceReqJSON    `json:"evidenceRequests"`
	FormResponses      []SubjectBundleFormResponseJSON   `json:"formResponses"`
	FamilyLinks        *[]SubjectBundleFamilyLinkJSON    `json:"familyLinks"`
	Decisions          []SubjectBundleDecisionJSON       `json:"decisions"`
	Certificates       []SubjectBundleCertificateJSON    `json:"certificates"`
	SentCorrespondence []SubjectBundleCorrespJSON        `json:"sentCorrespondence"`
	ConsentRecords     []SubjectBundleConsentJSON        `json:"consentRecords"`
}

type SubjectBundleNoticeJSON struct {
	Authority              string `json:"authority"`
	Statement              string `json:"statement"`
	CorrectionAndComplaint string `json:"correctionAndComplaint"`
	DeceasedNamesIncluded  bool   `json:"deceasedNamesIncluded"`
	DeceasedWarning        string `json:"deceasedWarning"`
}

type SubjectBundleOrganisationJSON struct {
	ID          string  `json:"id"`
	LegalName   string  `json:"legalName"`
	TradingName *string `json:"tradingName"`
}

type SubjectBundleApplicationJSON struct {
	ID                        string  `json:"id"`
	Reference                 string  `json:"reference"`
	ExternalReference         *string `json:"externalReference"`
	ApplicantName             string  `json:"applicantName"`
	Status                    string  `json:"status"`
	Priority                  string  `json:"priority"`
	Intake                    any     `json:"intake"`
	CreatedAt                 string  `json:"createdAt"`
	SubmittedAt               *string `json:"submittedAt"`
	DecidedAt                 *string `json:"decidedAt"`
	WithdrawnAt               *string `json:"withdrawnAt"`
	WithdrawnReason           *string `json:"withdrawnReason"`
	ClosedAt                  *string `json:"closedAt"`
	CommunicationsPaused      bool    `json:"communicationsPaused"`
	CommunicationsPausedAt    *string `json:"communicationsPausedAt"`
	CommunicationsPauseReason *string `json:"communicationsPauseReason"`
}

type SubjectBundleStatusEntryJSON struct {
	ID         string  `json:"id"`
	FromStatus *string `json:"fromStatus"`
	ToStatus   string  `json:"toStatus"`
	Action     string  `json:"action"`
	CreatedAt  string  `json:"createdAt"`
}

type SubjectBundleNoteJSON struct {
	ID        string `json:"id"`
	Body      string `json:"body"`
	CreatedAt string `json:"createdAt"`
}

type SubjectBundleEvidenceJSON struct {
	ID                     string  `json:"id"`
	FileName               string  `json:"fileName"`
	Status                 string  `json:"status"`
	Classification         *string `json:"classification"`
	ContainsDeceasedPerson bool    `json:"containsDeceasedPerson"`
	SizeBytes              int64   `json:"sizeBytes"`
	ReceiptChannel         *string `json:"receiptChannel"`
	ReceivedOn             *string `json:"receivedOn"`
	CreatedAt              string  `json:"createdAt"`
}

type SubjectBundleEvidenceReqJSON struct {
	ID          string  `json:"id"`
	Description string  `json:"description"`
	Status      string  `json:"status"`
	DueAt       *string `json:"dueAt"`
	FulfilledAt *string `json:"fulfilledAt"`
	CancelledAt *string `json:"cancelledAt"`
	CreatedAt   string  `json:"createdAt"`
}

type SubjectBundleFormResponseJSON struct {
	ID                   string  `json:"id"`
	FormTitle            string  `json:"formTitle"`
	RespondentName       *string `json:"respondentName"`
	RespondentEmail      *string `json:"respondentEmail"`
	SubmittedAt          string  `json:"submittedAt"`
	Answers              any     `json:"answers"`
	NoticeAcknowledgedAt *string `json:"noticeAcknowledgedAt"`
	NoticeVersion        *string `json:"noticeVersion"`
}

type SubjectBundleFamilyLinkJSON struct {
	ID                   string  `json:"id"`
	Relationship         string  `json:"relationship"`
	RelativeName         string  `json:"relativeName"`
	RelativeNameRedacted bool    `json:"relativeNameRedacted"`
	Community            *string `json:"community"`
	RelativeDeceased     bool    `json:"relativeDeceased"`
	Status               string  `json:"status"`
	CreatedAt            string  `json:"createdAt"`
}

type SubjectBundleDecisionJSON struct {
	ID           string  `json:"id"`
	Status       string  `json:"status"`
	FinalOutcome *string `json:"finalOutcome"`
	Rationale    *string `json:"rationale"`
	FinalisedAt  *string `json:"finalisedAt"`
}

type SubjectBundleCertificateJSON struct {
	ID            string  `json:"id"`
	Reference     string  `json:"reference"`
	Status        string  `json:"status"`
	SignedAt      *string `json:"signedAt"`
	RevokedAt     *string `json:"revokedAt"`
	RevokedReason *string `json:"revokedReason"`
	CreatedAt     string  `json:"createdAt"`
}

type SubjectBundleCorrespJSON struct {
	ID             string  `json:"id"`
	Kind           string  `json:"kind"`
	Channel        string  `json:"channel"`
	Subject        *string `json:"subject"`
	Body           *string `json:"body"`
	RecipientName  *string `json:"recipientName"`
	RecipientEmail *string `json:"recipientEmail"`
	SentAt         *string `json:"sentAt"`
}

type SubjectBundleConsentJSON struct {
	ID                   string  `json:"id"`
	Purpose              string  `json:"purpose"`
	Method               string  `json:"method"`
	GuardianRelationship *string `json:"guardianRelationship"`
	Status               string  `json:"status"`
	GrantedAt            string  `json:"grantedAt"`
	ExpiresAt            *string `json:"expiresAt"`
	RevokedAt            *string `json:"revokedAt"`
	Notes                *string `json:"notes"`
	WordingVersion       *string `json:"wordingVersion"`
	WordingSnapshot      *string `json:"wordingSnapshot"`
}

// SubjectBundleFilename builds a safe download filename for an APP 12 bundle.
func SubjectBundleFilename(reference, format string) string {
	safeRef := safeFilenameRe.ReplaceAllString(reference, "_")
	if safeRef == "" {
		safeRef = "case"
	}
	return fmt.Sprintf("subject-access-%s.%s", safeRef, format)
}

// LoadDeceasedNameWarning resolves the organisation's cultural-safety deceased
// name warning copy from organisation_settings.terminology.
func (h *Handler) LoadDeceasedNameWarning(ctx context.Context, scope *db.TenantScope) string {
	var raw []byte
	err := scope.QueryRow(ctx,
		`SELECT terminology FROM organisation_settings WHERE organisation_id = $1 LIMIT 1`,
		scope.OrgID,
	).Scan(&raw)
	if err != nil || len(raw) == 0 {
		return DefaultDeceasedNameWarning
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return DefaultDeceasedNameWarning
	}
	for _, key := range []string{"deceased_name_warning", "deceasedNameWarning"} {
		if v, ok := m[key].(string); ok {
			trimmed := strings.TrimSpace(v)
			if len(trimmed) > 0 && len([]rune(trimmed)) <= 500 {
				return trimmed
			}
		}
	}
	return DefaultDeceasedNameWarning
}

// BuildApplicationSubjectBundle compiles an audited APP 12 Subject Access Bundle.
func (h *Handler) BuildApplicationSubjectBundle(
	ctx context.Context,
	applicationID string,
	format string,
	includeDeceasedNamesOpt bool,
) (*ApplicationSubjectBundle, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireAnyPerm(tc, permissions.PermReportExport, permissions.PermCorrespondenceSend); err != nil {
		return nil, err
	}
	if err := requireAnyPerm(tc, permissions.PermApplicationReadAny, permissions.PermApplicationReadAssigned); err != nil {
		return nil, err
	}
	if !db.IsUUID(applicationID) {
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}
	if format == "" {
		format = "json"
	}

	includeFamilyLinks := CanReadFamilyLinks(tc)
	includeDeceasedNames := includeFamilyLinks && includeDeceasedNamesOpt

	record, err := h.GetApplicationCaseRecord(ctx, applicationID)
	if err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	app := record.Application

	// Organisation details
	orgInfo := SubjectBundleOrganisationJSON{ID: scope.OrgID, LegalName: "Organisation"}
	_ = scope.QueryRow(ctx,
		`SELECT id, legal_name, trading_name FROM organisations WHERE id = $1 LIMIT 1`,
		scope.OrgID,
	).Scan(&orgInfo.ID, &orgInfo.LegalName, &orgInfo.TradingName)

	deceasedWarning := h.LoadDeceasedNameWarning(ctx, scope)

	// Evidence metadata
	evRows, err := scope.Query(ctx,
		`SELECT id, file_name, status, classification, contains_deceased_person,
		        size_bytes, receipt_channel, to_char(received_on, 'YYYY-MM-DD'), created_at
		 FROM evidence
		 WHERE organisation_id = $1 AND application_id = $2 AND deleted_at IS NULL
		 ORDER BY created_at ASC`,
		scope.OrgID, applicationID,
	)
	if err != nil {
		return nil, err
	}
	evidenceList := make([]SubjectBundleEvidenceJSON, 0)
	for evRows.Next() {
		var item SubjectBundleEvidenceJSON
		var createdAt time.Time
		if err := evRows.Scan(
			&item.ID, &item.FileName, &item.Status, &item.Classification,
			&item.ContainsDeceasedPerson, &item.SizeBytes, &item.ReceiptChannel,
			&item.ReceivedOn, &createdAt,
		); err != nil {
			evRows.Close()
			return nil, err
		}
		item.CreatedAt = formatTimeISO(createdAt)
		evidenceList = append(evidenceList, item)
	}
	evRows.Close()
	if err := evRows.Err(); err != nil {
		return nil, err
	}

	// Evidence requests
	reqRows, err := scope.Query(ctx,
		`SELECT id, description, status, due_at, fulfilled_at, cancelled_at, created_at
		 FROM evidence_requests
		 WHERE organisation_id = $1 AND application_id = $2
		 ORDER BY created_at ASC`,
		scope.OrgID, applicationID,
	)
	if err != nil {
		return nil, err
	}
	reqList := make([]SubjectBundleEvidenceReqJSON, 0)
	for reqRows.Next() {
		var item SubjectBundleEvidenceReqJSON
		var dueAt, fulfilledAt, cancelledAt *time.Time
		var createdAt time.Time
		if err := reqRows.Scan(
			&item.ID, &item.Description, &item.Status, &dueAt, &fulfilledAt, &cancelledAt, &createdAt,
		); err != nil {
			reqRows.Close()
			return nil, err
		}
		item.DueAt = formatOptTimeISO(dueAt)
		item.FulfilledAt = formatOptTimeISO(fulfilledAt)
		item.CancelledAt = formatOptTimeISO(cancelledAt)
		item.CreatedAt = formatTimeISO(createdAt)
		reqList = append(reqList, item)
	}
	reqRows.Close()
	if err := reqRows.Err(); err != nil {
		return nil, err
	}

	// Form responses
	frRows, err := scope.Query(ctx,
		`SELECT fr.id, f.title, fr.respondent_name, fr.respondent_email,
		        fr.submitted_at, fr.answers, fr.notice_acknowledged_at, fr.notice_version
		 FROM form_responses fr
		 INNER JOIN forms f ON f.id = fr.form_id AND f.organisation_id = fr.organisation_id
		 WHERE fr.organisation_id = $1 AND fr.application_id = $2 AND fr.deleted_at IS NULL
		 ORDER BY fr.submitted_at DESC`,
		scope.OrgID, applicationID,
	)
	if err != nil {
		return nil, err
	}
	formList := make([]SubjectBundleFormResponseJSON, 0)
	for frRows.Next() {
		var item SubjectBundleFormResponseJSON
		var submittedAt time.Time
		var noticeAck *time.Time
		var rawAnswers []byte
		if err := frRows.Scan(
			&item.ID, &item.FormTitle, &item.RespondentName, &item.RespondentEmail,
			&submittedAt, &rawAnswers, &noticeAck, &item.NoticeVersion,
		); err != nil {
			frRows.Close()
			return nil, err
		}
		openedEmail, err := h.Crypto.OpenOptionalField(ctx, scope.OrgID, "form_responses", "respondent_email", item.ID, item.RespondentEmail)
		if err != nil {
			frRows.Close()
			return nil, err
		}
		item.RespondentEmail = openedEmail
		if len(rawAnswers) > 0 {
			var ans any
			if err := h.Crypto.OpenJSON(ctx, scope.OrgID, "form_responses", "answers", item.ID, rawAnswers, &ans); err != nil {
				frRows.Close()
				return nil, err
			}
			item.Answers = ans
		}
		item.SubmittedAt = formatTimeISO(submittedAt)
		item.NoticeAcknowledgedAt = formatOptTimeISO(noticeAck)
		formList = append(formList, item)
	}
	frRows.Close()
	if err := frRows.Err(); err != nil {
		return nil, err
	}

	// Family links (only when actor holds genealogy read permission)
	var projectedFamilyLinks *[]SubjectBundleFamilyLinkJSON
	redactedDeceasedCount := 0
	if includeFamilyLinks {
		flRows, err := scope.Query(ctx,
			`SELECT id, relationship, relative_name, community, relative_deceased, status, created_at
			 FROM family_links
			 WHERE organisation_id = $1 AND application_id = $2 AND deleted_at IS NULL
			 ORDER BY created_at ASC`,
			scope.OrgID, applicationID,
		)
		if err != nil {
			return nil, err
		}
		flList := make([]SubjectBundleFamilyLinkJSON, 0)
		for flRows.Next() {
			var id, rel, rawRelName, status string
			var rawComm *string
			var relDec bool
			var createdAt time.Time
			if err := flRows.Scan(&id, &rel, &rawRelName, &rawComm, &relDec, &status, &createdAt); err != nil {
				flRows.Close()
				return nil, err
			}
			openName, err := h.Crypto.OpenField(ctx, scope.OrgID, "family_links", "relative_name", id, rawRelName)
			if err != nil {
				flRows.Close()
				return nil, err
			}
			openComm, err := h.Crypto.OpenOptionalField(ctx, scope.OrgID, "family_links", "community", id, rawComm)
			if err != nil {
				flRows.Close()
				return nil, err
			}
			shouldRedact := relDec && !includeDeceasedNames
			if shouldRedact {
				redactedDeceasedCount++
				openName = DeceasedRelativeRedactedLabel
			}
			flList = append(flList, SubjectBundleFamilyLinkJSON{
				ID:                   id,
				Relationship:         rel,
				RelativeName:         openName,
				RelativeNameRedacted: shouldRedact,
				Community:            openComm,
				RelativeDeceased:     relDec,
				Status:               status,
				CreatedAt:            formatTimeISO(createdAt),
			})
		}
		flRows.Close()
		if err := flRows.Err(); err != nil {
			return nil, err
		}
		projectedFamilyLinks = &flList
	}

	// Finalised decisions only
	decRows, err := scope.Query(ctx,
		`SELECT id, status, final_outcome, rationale, finalised_at
		 FROM decisions
		 WHERE organisation_id = $1 AND application_id = $2 AND status = 'finalised' AND deleted_at IS NULL
		 ORDER BY finalised_at ASC`,
		scope.OrgID, applicationID,
	)
	if err != nil {
		return nil, err
	}
	decList := make([]SubjectBundleDecisionJSON, 0)
	for decRows.Next() {
		var item SubjectBundleDecisionJSON
		var finalisedAt *time.Time
		if err := decRows.Scan(&item.ID, &item.Status, &item.FinalOutcome, &item.Rationale, &finalisedAt); err != nil {
			decRows.Close()
			return nil, err
		}
		openRat, err := h.Crypto.OpenOptionalField(ctx, scope.OrgID, "decisions", "rationale", item.ID, item.Rationale)
		if err != nil {
			decRows.Close()
			return nil, err
		}
		item.Rationale = openRat
		item.FinalisedAt = formatOptTimeISO(finalisedAt)
		decList = append(decList, item)
	}
	decRows.Close()
	if err := decRows.Err(); err != nil {
		return nil, err
	}

	// Issued/revoked certificates only (never draft)
	certRows, err := scope.Query(ctx,
		`SELECT id, reference, status, signed_at, revoked_at, revoked_reason, created_at
		 FROM certificates
		 WHERE organisation_id = $1 AND application_id = $2 AND status <> 'draft' AND deleted_at IS NULL
		 ORDER BY created_at ASC`,
		scope.OrgID, applicationID,
	)
	if err != nil {
		return nil, err
	}
	certList := make([]SubjectBundleCertificateJSON, 0)
	for certRows.Next() {
		var item SubjectBundleCertificateJSON
		var signedAt, revokedAt *time.Time
		var createdAt time.Time
		if err := certRows.Scan(
			&item.ID, &item.Reference, &item.Status, &signedAt, &revokedAt, &item.RevokedReason, &createdAt,
		); err != nil {
			certRows.Close()
			return nil, err
		}
		item.SignedAt = formatOptTimeISO(signedAt)
		item.RevokedAt = formatOptTimeISO(revokedAt)
		item.CreatedAt = formatTimeISO(createdAt)
		certList = append(certList, item)
	}
	certRows.Close()
	if err := certRows.Err(); err != nil {
		return nil, err
	}

	// Sent correspondence only
	corrRows, err := scope.Query(ctx,
		`SELECT id, kind, channel, subject_template, rendered_subject, rendered_body,
		        recipient_name, recipient_email, sent_at
		 FROM correspondence_items
		 WHERE organisation_id = $1 AND application_id = $2 AND status = 'sent'
		 ORDER BY sent_at ASC`,
		scope.OrgID, applicationID,
	)
	if err != nil {
		return nil, err
	}
	corrList := make([]SubjectBundleCorrespJSON, 0)
	for corrRows.Next() {
		var id, kind, channel, rawSubjTmpl string
		var rawRendSubj, rawRendBody, rawRecName, rawRecEmail *string
		var sentAt *time.Time
		if err := corrRows.Scan(
			&id, &kind, &channel, &rawSubjTmpl, &rawRendSubj, &rawRendBody,
			&rawRecName, &rawRecEmail, &sentAt,
		); err != nil {
			corrRows.Close()
			return nil, err
		}
		openSubjTmpl, err := h.Crypto.OpenField(ctx, scope.OrgID, "correspondence_items", "subject_template", id, rawSubjTmpl)
		if err != nil {
			corrRows.Close()
			return nil, err
		}
		openRendSubj, err := h.Crypto.OpenOptionalField(ctx, scope.OrgID, "correspondence_items", "rendered_subject", id, rawRendSubj)
		if err != nil {
			corrRows.Close()
			return nil, err
		}
		openRendBody, err := h.Crypto.OpenOptionalField(ctx, scope.OrgID, "correspondence_items", "rendered_body", id, rawRendBody)
		if err != nil {
			corrRows.Close()
			return nil, err
		}
		openRecName, err := h.Crypto.OpenOptionalField(ctx, scope.OrgID, "correspondence_items", "recipient_name", id, rawRecName)
		if err != nil {
			corrRows.Close()
			return nil, err
		}
		openRecEmail, err := h.Crypto.OpenOptionalField(ctx, scope.OrgID, "correspondence_items", "recipient_email", id, rawRecEmail)
		if err != nil {
			corrRows.Close()
			return nil, err
		}
		subj := openRendSubj
		if subj == nil {
			subj = &openSubjTmpl
		}
		corrList = append(corrList, SubjectBundleCorrespJSON{
			ID:             id,
			Kind:           kind,
			Channel:        channel,
			Subject:        subj,
			Body:           openRendBody,
			RecipientName:  openRecName,
			RecipientEmail: openRecEmail,
			SentAt:         formatOptTimeISO(sentAt),
		})
	}
	corrRows.Close()
	if err := corrRows.Err(); err != nil {
		return nil, err
	}

	// Consent records
	consentList := make([]SubjectBundleConsentJSON, 0)
	if app.ApplicantUserID != nil || app.ClientID != nil {
		var cQuery string
		var cArgs []any
		if app.ApplicantUserID != nil && app.ClientID != nil {
			cQuery = `SELECT id, purpose, method, guardian_relationship, status, granted_at,
			                 expires_at, revoked_at, notes, wording_version, wording_snapshot
			          FROM consent_records
			          WHERE organisation_id = $1 AND (subject_user_id = $2 OR client_id = $3)
			          ORDER BY granted_at ASC`
			cArgs = []any{scope.OrgID, *app.ApplicantUserID, *app.ClientID}
		} else if app.ApplicantUserID != nil {
			cQuery = `SELECT id, purpose, method, guardian_relationship, status, granted_at,
			                 expires_at, revoked_at, notes, wording_version, wording_snapshot
			          FROM consent_records
			          WHERE organisation_id = $1 AND subject_user_id = $2
			          ORDER BY granted_at ASC`
			cArgs = []any{scope.OrgID, *app.ApplicantUserID}
		} else {
			cQuery = `SELECT id, purpose, method, guardian_relationship, status, granted_at,
			                 expires_at, revoked_at, notes, wording_version, wording_snapshot
			          FROM consent_records
			          WHERE organisation_id = $1 AND client_id = $2
			          ORDER BY granted_at ASC`
			cArgs = []any{scope.OrgID, *app.ClientID}
		}
		cRows, err := scope.Query(ctx, cQuery, cArgs...)
		if err != nil {
			return nil, err
		}
		for cRows.Next() {
			var item SubjectBundleConsentJSON
			var grantedAt time.Time
			var expiresAt, revokedAt *time.Time
			var rawNotes, rawSnap *string
			if err := cRows.Scan(
				&item.ID, &item.Purpose, &item.Method, &item.GuardianRelationship, &item.Status,
				&grantedAt, &expiresAt, &revokedAt, &rawNotes, &item.WordingVersion, &rawSnap,
			); err != nil {
				cRows.Close()
				return nil, err
			}
			item.Notes, err = h.Crypto.OpenOptionalField(ctx, scope.OrgID, "consent_records", "notes", item.ID, rawNotes)
			if err != nil {
				cRows.Close()
				return nil, err
			}
			item.WordingSnapshot, err = h.Crypto.OpenOptionalField(ctx, scope.OrgID, "consent_records", "wording_snapshot", item.ID, rawSnap)
			if err != nil {
				cRows.Close()
				return nil, err
			}
			item.GrantedAt = formatTimeISO(grantedAt)
			item.ExpiresAt = formatOptTimeISO(expiresAt)
			item.RevokedAt = formatOptTimeISO(revokedAt)
			consentList = append(consentList, item)
		}
		cRows.Close()
		if err := cRows.Err(); err != nil {
			return nil, err
		}
	}

	tablesCovered := []string{
		"applications",
		"application_status_history",
		"application_notes (shared only)",
		"evidence (metadata only)",
		"evidence_requests",
		"form_responses",
	}
	if includeFamilyLinks {
		tablesCovered = append(tablesCovered, "family_links")
	}
	tablesCovered = append(tablesCovered,
		"decisions (finalised only)",
		"certificates (issued/revoked only)",
		"correspondence_items (sent only)",
	)
	if app.ApplicantUserID != nil || app.ClientID != nil {
		tablesCovered = append(tablesCovered, "consent_records")
	}

	omittedSections := []pdf.SubjectBundleOmittedSection{
		{
			Section:     "staffNotes",
			Explanation: "Internal staff-only case notes are excluded from external APP 12 subject access bundles.",
		},
		{
			Section:     "committeeDeliberations",
			Explanation: "Individual committee member votes, conflict-of-interest declarations, and unfinalised proposals are excluded to protect third-party privacy under APP 12.3.",
		},
		{
			Section:     "draftCorrespondenceAndCertificates",
			Explanation: "Unsent internal correspondence drafts and draft certificates are excluded.",
		},
	}
	if !includeFamilyLinks {
		omittedSections = append(omittedSections, pdf.SubjectBundleOmittedSection{
			Section:     "familyLinks",
			Explanation: "Genealogy records require family-link read permission (family-link:request or family-link:approve). Ask an authorised genealogy custodian if family-link records should accompany this release.",
		})
	} else if redactedDeceasedCount > 0 {
		omittedSections = append(omittedSections, pdf.SubjectBundleOmittedSection{
			Section:     "deceasedRelativeNames",
			Explanation: "Names of deceased relatives were withheld by default for cultural safety. Re-export with deceased names included only when culturally appropriate and requested.",
		})
	}
	if app.ApplicantUserID == nil && app.ClientID == nil {
		omittedSections = append(omittedSections, pdf.SubjectBundleOmittedSection{
			Section:     "consentRecords",
			Explanation: "No portal user account or client person record is linked to this application; any offline or paper consent records are held separately by the organisation.",
		})
	}

	// Chronological status history (oldest first)
	statusHist := make([]SubjectBundleStatusEntryJSON, 0, len(record.StatusHistory))
	for i := len(record.StatusHistory) - 1; i >= 0; i-- {
		entry := record.StatusHistory[i]
		statusHist = append(statusHist, SubjectBundleStatusEntryJSON{
			ID:         entry.ID,
			FromStatus: entry.FromStatus,
			ToStatus:   entry.ToStatus,
			Action:     entry.Action,
			CreatedAt:  formatTimeISO(entry.CreatedAt),
		})
	}

	// Shared notes only
	sharedNotes := make([]SubjectBundleNoteJSON, 0)
	for _, note := range record.Notes {
		if note.Visibility == "shared" {
			sharedNotes = append(sharedNotes, SubjectBundleNoteJSON{
				ID:        note.ID,
				Body:      note.Body,
				CreatedAt: formatTimeISO(note.CreatedAt),
			})
		}
	}

	bundle := &ApplicationSubjectBundle{
		SchemaVersion: "1.0",
		GeneratedAt:   formatTimeISO(h.now()),
		Notice: SubjectBundleNoticeJSON{
			Authority:              "APP 12 (Privacy Act 1988 (Cth))",
			Statement:              "This personal information bundle was compiled on request under Australian Privacy Principle 12. BlakPath is administrative software only: it never scores, ranks, predicts, infers, or decides Aboriginality. Every determination recorded here was made by authorised people in the organisation.",
			CorrectionAndComplaint: "Under APP 13 you may ask the organisation to correct inaccurate, out-of-date, incomplete, irrelevant, or misleading personal information, or to associate a correction statement with the record. If you are not satisfied with the response, you may complain to the Office of the Australian Information Commissioner (OAIC) at oaic.gov.au or on 1300 363 992.",
			DeceasedNamesIncluded:  includeDeceasedNames,
			DeceasedWarning:        deceasedWarning,
		},
		Organisation:    orgInfo,
		TablesCovered:   tablesCovered,
		OmittedSections: omittedSections,
		Application: SubjectBundleApplicationJSON{
			ID:                        app.ID,
			Reference:                 app.Reference,
			ExternalReference:         app.ExternalReference,
			ApplicantName:             app.ApplicantName,
			Status:                    app.Status,
			Priority:                  app.Priority,
			Intake:                    app.Intake,
			CreatedAt:                 formatTimeISO(app.CreatedAt),
			SubmittedAt:               formatOptTimeISO(app.SubmittedAt),
			DecidedAt:                 formatOptTimeISO(app.DecidedAt),
			WithdrawnAt:               formatOptTimeISO(app.WithdrawnAt),
			WithdrawnReason:           app.WithdrawnReason,
			ClosedAt:                  formatOptTimeISO(app.ClosedAt),
			CommunicationsPaused:      app.CommunicationsPausedAt != nil,
			CommunicationsPausedAt:    formatOptTimeISO(app.CommunicationsPausedAt),
			CommunicationsPauseReason: app.CommunicationsPauseReason,
		},
		StatusHistory:      statusHist,
		SharedNotes:        sharedNotes,
		Evidence:           evidenceList,
		EvidenceRequests:   reqList,
		FormResponses:      formList,
		FamilyLinks:        projectedFamilyLinks,
		Decisions:          decList,
		Certificates:       certList,
		SentCorrespondence: corrList,
		ConsentRecords:     consentList,
	}

	resID := app.ID
	reason := "subject_access.app12"
	if _, err := audit.RecordAudit(ctx, h.Pool, audit.EventInput{
		Action:       "export.downloaded",
		ResourceType: "export",
		ResourceID:   &resID,
		Result:       audit.ResultSuccess,
		Reason:       &reason,
		After: &audit.MetaInput{
			Data: map[string]any{
				"kind":                "subject_access_bundle",
				"format":              format,
				"deceasedUnredacted":  includeDeceasedNames,
				"includedFamilyLinks": includeFamilyLinks,
				"tablesCovered":       strings.Join(tablesCovered, ", "),
			},
			Allow: []string{"kind", "format", "deceasedUnredacted", "includedFamilyLinks", "tablesCovered"},
		},
	}); err != nil {
		return nil, err
	}

	return bundle, nil
}

// ToPDFInput converts an ApplicationSubjectBundle into pdf.SubjectBundleRenderInput.
func (b *ApplicationSubjectBundle) ToPDFInput() pdf.SubjectBundleRenderInput {
	in := pdf.SubjectBundleRenderInput{
		SchemaVersion: b.SchemaVersion,
		GeneratedAt:   b.GeneratedAt,
		Notice: pdf.SubjectBundleNotice{
			Authority:              b.Notice.Authority,
			Statement:              b.Notice.Statement,
			CorrectionAndComplaint: b.Notice.CorrectionAndComplaint,
			DeceasedNamesIncluded:  b.Notice.DeceasedNamesIncluded,
			DeceasedWarning:        b.Notice.DeceasedWarning,
		},
		Organisation: pdf.SubjectBundleOrganisation{
			ID:          b.Organisation.ID,
			LegalName:   b.Organisation.LegalName,
			TradingName: derefStr(b.Organisation.TradingName),
		},
		TablesCovered:   b.TablesCovered,
		OmittedSections: b.OmittedSections,
		Application: pdf.SubjectBundleApplication{
			ID:                        b.Application.ID,
			Reference:                 b.Application.Reference,
			ExternalReference:         derefStr(b.Application.ExternalReference),
			ApplicantName:             b.Application.ApplicantName,
			Status:                    b.Application.Status,
			Priority:                  b.Application.Priority,
			Intake:                    b.Application.Intake,
			CreatedAt:                 b.Application.CreatedAt,
			SubmittedAt:               derefStr(b.Application.SubmittedAt),
			DecidedAt:                 derefStr(b.Application.DecidedAt),
			WithdrawnAt:               derefStr(b.Application.WithdrawnAt),
			WithdrawnReason:           derefStr(b.Application.WithdrawnReason),
			ClosedAt:                  derefStr(b.Application.ClosedAt),
			CommunicationsPaused:      b.Application.CommunicationsPaused,
			CommunicationsPausedAt:    derefStr(b.Application.CommunicationsPausedAt),
			CommunicationsPauseReason: derefStr(b.Application.CommunicationsPauseReason),
		},
	}

	for _, e := range b.StatusHistory {
		in.StatusHistory = append(in.StatusHistory, pdf.SubjectBundleStatusEntry{
			ID: e.ID, FromStatus: derefStr(e.FromStatus), ToStatus: e.ToStatus, Action: e.Action, CreatedAt: e.CreatedAt,
		})
	}
	for _, n := range b.SharedNotes {
		in.SharedNotes = append(in.SharedNotes, pdf.SubjectBundleNote{ID: n.ID, Body: n.Body, CreatedAt: n.CreatedAt})
	}
	for _, ev := range b.Evidence {
		in.Evidence = append(in.Evidence, pdf.SubjectBundleEvidence{
			ID: ev.ID, FileName: ev.FileName, Status: ev.Status, Classification: derefStr(ev.Classification),
			ContainsDeceasedPerson: ev.ContainsDeceasedPerson, SizeBytes: ev.SizeBytes,
			ReceiptChannel: derefStr(ev.ReceiptChannel), ReceivedOn: derefStr(ev.ReceivedOn), CreatedAt: ev.CreatedAt,
		})
	}
	for _, req := range b.EvidenceRequests {
		in.EvidenceRequests = append(in.EvidenceRequests, pdf.SubjectBundleEvidenceRequest{
			ID: req.ID, Description: req.Description, Status: req.Status,
			DueAt: derefStr(req.DueAt), FulfilledAt: derefStr(req.FulfilledAt),
			CancelledAt: derefStr(req.CancelledAt), CreatedAt: req.CreatedAt,
		})
	}
	for _, fr := range b.FormResponses {
		in.FormResponses = append(in.FormResponses, pdf.SubjectBundleFormResponse{
			ID: fr.ID, FormTitle: fr.FormTitle, RespondentName: derefStr(fr.RespondentName),
			RespondentEmail: derefStr(fr.RespondentEmail), SubmittedAt: fr.SubmittedAt,
			Answers: fr.Answers, NoticeAcknowledgedAt: derefStr(fr.NoticeAcknowledgedAt),
			NoticeVersion: derefStr(fr.NoticeVersion),
		})
	}
	if b.FamilyLinks != nil {
		fl := make([]pdf.SubjectBundleFamilyLink, 0, len(*b.FamilyLinks))
		for _, link := range *b.FamilyLinks {
			fl = append(fl, pdf.SubjectBundleFamilyLink{
				ID: link.ID, Relationship: link.Relationship, RelativeName: link.RelativeName,
				RelativeNameRedacted: link.RelativeNameRedacted, Community: derefStr(link.Community),
				RelativeDeceased: link.RelativeDeceased, Status: link.Status, CreatedAt: link.CreatedAt,
			})
		}
		in.FamilyLinks = &fl
	}
	for _, d := range b.Decisions {
		in.Decisions = append(in.Decisions, pdf.SubjectBundleDecision{
			ID: d.ID, Status: d.Status, FinalOutcome: derefStr(d.FinalOutcome),
			Rationale: derefStr(d.Rationale), FinalisedAt: derefStr(d.FinalisedAt),
		})
	}
	for _, c := range b.Certificates {
		in.Certificates = append(in.Certificates, pdf.SubjectBundleCertificate{
			ID: c.ID, Reference: c.Reference, Status: c.Status, SignedAt: derefStr(c.SignedAt),
			RevokedAt: derefStr(c.RevokedAt), RevokedReason: derefStr(c.RevokedReason), CreatedAt: c.CreatedAt,
		})
	}
	for _, ci := range b.SentCorrespondence {
		in.SentCorrespondence = append(in.SentCorrespondence, pdf.SubjectBundleCorrespondence{
			ID: ci.ID, Kind: ci.Kind, Channel: ci.Channel, Subject: derefStr(ci.Subject),
			Body: derefStr(ci.Body), RecipientName: derefStr(ci.RecipientName),
			RecipientEmail: derefStr(ci.RecipientEmail), SentAt: derefStr(ci.SentAt),
		})
	}
	for _, cs := range b.ConsentRecords {
		in.ConsentRecords = append(in.ConsentRecords, pdf.SubjectBundleConsent{
			ID: cs.ID, Purpose: cs.Purpose, Method: cs.Method, GuardianRelationship: derefStr(cs.GuardianRelationship),
			Status: cs.Status, GrantedAt: cs.GrantedAt, ExpiresAt: derefStr(cs.ExpiresAt),
			RevokedAt: derefStr(cs.RevokedAt), Notes: derefStr(cs.Notes),
			WordingVersion: derefStr(cs.WordingVersion), WordingSnapshot: derefStr(cs.WordingSnapshot),
		})
	}
	return in
}

// ---------------------------------------------------------------------------
// HTTP Handlers
// ---------------------------------------------------------------------------

func (h *Handler) handleListApplications(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	status := q.Get("status")
	if status != "" && !IsValidStatus(status) {
		// Match src/app/api/applications/route.ts: unknown status param ignored.
		status = ""
	}
	limit := 25
	if rawLim := q.Get("limit"); rawLim != "" {
		parsed, err := strconv.Atoi(rawLim)
		if err != nil {
			writeDomainError(w, r, db.ErrInvalidRequest())
			return
		}
		limit = parsed
	}
	offset := 0
	if rawOff := q.Get("offset"); rawOff != "" {
		parsed, err := strconv.Atoi(rawOff)
		if err != nil {
			writeDomainError(w, r, db.ErrInvalidRequest())
			return
		}
		offset = parsed
	}

	res, err := h.ListApplications(r.Context(), ListApplicationsInput{
		Status:          status,
		AssigneeUserID:  q.Get("assigneeUserId"),
		ApplicantUserID: q.Get("applicantUserId"),
		Query:           q.Get("q"),
		Cursor:          q.Get("cursor"),
		Limit:           limit,
		Offset:          offset,
	})
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) handleCreateApplication(w http.ResponseWriter, r *http.Request) {
	var input CreateApplicationInput
	if err := decodeJSON(r, &input); err != nil {
		writeDomainError(w, r, err)
		return
	}
	app, err := h.CreateApplication(r.Context(), input)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusCreated, map[string]any{"application": app})
}

func (h *Handler) handleBulkAssign(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ApplicationIDs []string `json:"applicationIds"`
		AssigneeUserID string   `json:"assigneeUserId"`
		RoleContext    *string  `json:"roleContext"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeDomainError(w, r, err)
		return
	}
	res, err := h.BulkAssignApplications(r.Context(), req.ApplicationIDs, req.AssigneeUserID, req.RoleContext)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) handlePatchApplication(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	scope, err := db.ScopeFromContext(r.Context(), h.Pool)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	tc, err := db.RequireTenantContext(r.Context())
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	readable, err := CanReadApplication(r.Context(), scope, id)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	if !readable {
		writeDomainError(w, r, db.ErrForbidden())
		return
	}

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

	var result any
	switch op {
	case "update_intake":
		var payload struct {
			ApplicantName *string               `json:"applicantName"`
			Priority      *string               `json:"priority"`
			ClientID      *string               `json:"clientId"`
			Intake        map[string]any        `json:"intake"`
			Expected      *UpdateIntakeExpected `json:"expected"`
		}
		if err := json.Unmarshal(rawBytes, &payload); err != nil {
			writeDomainError(w, r, db.ErrInvalidRequest())
			return
		}
		_, hasIntake := raw["intake"]
		result, err = h.UpdateIntake(r.Context(), id, UpdateIntakeInput{
			ApplicantName: payload.ApplicantName,
			Priority:      payload.Priority,
			ClientID:      payload.ClientID,
			Intake:        payload.Intake,
			HasIntake:     hasIntake,
			Expected:      payload.Expected,
		})
	case "assign_self":
		roleCtx := "case-officer"
		result, err = h.AssignApplication(r.Context(), id, tc.UserID, &roleCtx, true)
	case "assign":
		var payload struct {
			AssigneeUserID string  `json:"assigneeUserId"`
			RoleContext    *string `json:"roleContext"`
		}
		if err := json.Unmarshal(rawBytes, &payload); err != nil {
			writeDomainError(w, r, db.ErrInvalidRequest())
			return
		}
		result, err = h.AssignApplication(r.Context(), id, payload.AssigneeUserID, payload.RoleContext, false)
	case "transition":
		var payload struct {
			Action string  `json:"action"`
			Note   *string `json:"note"`
		}
		if err := json.Unmarshal(rawBytes, &payload); err != nil || !IsValidAction(payload.Action) {
			writeDomainError(w, r, db.ErrInvalidRequest())
			return
		}
		// Block direct record_decision and internal unschedule_committee bypasses:
		// record_decision may only occur atomically inside FinaliseDecision.
		if payload.Action == string(ActionRecordDecision) || payload.Action == string(ActionUnscheduleCommittee) {
			writeDomainError(w, r, db.ErrForbidden())
			return
		}
		result, err = h.TransitionApplication(r.Context(), id, ApplicationAction(payload.Action), payload.Note)
	case "add_note":
		var payload struct {
			Body       string `json:"body"`
			Visibility string `json:"visibility"`
		}
		if err := json.Unmarshal(rawBytes, &payload); err != nil {
			writeDomainError(w, r, db.ErrInvalidRequest())
			return
		}
		result, err = h.AddNote(r.Context(), id, payload.Body, payload.Visibility)
	case "pause_communications":
		var payload struct {
			Reason string `json:"reason"`
		}
		if err := json.Unmarshal(rawBytes, &payload); err != nil {
			writeDomainError(w, r, db.ErrInvalidRequest())
			return
		}
		result, err = h.PauseApplicationCommunications(r.Context(), id, payload.Reason)
	case "resume_communications":
		result, err = h.ResumeApplicationCommunications(r.Context(), id)
	default:
		writeDomainError(w, r, db.ErrInvalidRequest())
		return
	}

	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"result":   result,
		"statuses": ApplicationStatuses,
	})
}

func (h *Handler) handleSubjectBundle(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	format := q.Get("format")
	if format == "" {
		format = "json"
	}
	if format != "json" && format != "pdf" {
		middleware.WriteJSON(w, http.StatusBadRequest, map[string]string{
			"error": `Unsupported format. Use "json" or "pdf".`,
		})
		return
	}
	includeDeceased := q.Get("includeDeceasedNames") == "true"
	id := chi.URLParam(r, "id")

	bundle, err := h.BuildApplicationSubjectBundle(r.Context(), id, format, includeDeceased)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	filename := SubjectBundleFilename(bundle.Application.Reference, format)

	if format == "pdf" {
		pdfBytes, err := pdf.RenderSubjectBundlePDF(bundle.ToPDFInput())
		if err != nil {
			writeDomainError(w, r, err)
			return
		}
		w.Header().Set("Content-Type", "application/pdf")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(pdfBytes)
		return
	}

	encoded, err := json.MarshalIndent(bundle, "", "  ")
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(encoded)
}
