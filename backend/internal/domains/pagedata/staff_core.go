package pagedata

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/applications"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/certificates"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/correspondence"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/forms"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/governance"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/meetings"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
)

// --- Dashboard ---

func (h *Handler) handleDashboard(w http.ResponseWriter, r *http.Request) {
	if h.deps.Correspondence == nil {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	stats, err := h.deps.Correspondence.GetDashboardStats(r.Context())
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, stats)
}

// --- Applications Register ---

type registerApplication struct {
	ID            string `json:"id"`
	Reference     string `json:"reference"`
	ApplicantName string `json:"applicantName"`
	Status        string `json:"status"`
	Priority      string `json:"priority"`
	CreatedAt     string `json:"createdAt"`
}

type registerParticipant struct {
	UserID string `json:"userId"`
	Name   string `json:"name"`
	Email  string `json:"email"`
}

type registerAssignee struct {
	UserID string `json:"userId"`
	Name   string `json:"name"`
}

type registerClient struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
}

type registerMeeting struct {
	ID             string `json:"id"`
	Title          string `json:"title"`
	ScheduledStart string `json:"scheduledStart"`
}

type registerExportRequest struct {
	ID                string  `json:"id"`
	Status            string  `json:"status"`
	CreatedAt         string  `json:"createdAt"`
	RowCount          *int64  `json:"rowCount"`
	From              *string `json:"from"`
	To                *string `json:"to"`
	ApplicationStatus *string `json:"applicationStatus"`
}

type registerFilters struct {
	Q        string `json:"q"`
	Status   string `json:"status"`
	Assignee string `json:"assignee"`
	Cursor   string `json:"cursor"`
}

func (h *Handler) listApplicationParticipants(ctx context.Context, scope *db.TenantScope) ([]registerParticipant, error) {
	rows, err := scope.Query(ctx, `
		SELECT DISTINCT u.id, u.name, u.email
		FROM memberships m
		INNER JOIN users u ON u.id = m.user_id
		INNER JOIN membership_roles mr ON mr.membership_id = m.id
		INNER JOIN roles r ON r.id = mr.role_id
		WHERE m.organisation_id = $1
		  AND m.status = 'active'
		  AND r.slug = 'applicant'
		ORDER BY u.name ASC
	`, scope.OrgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]registerParticipant, 0)
	for rows.Next() {
		var p registerParticipant
		if err := rows.Scan(&p.UserID, &p.Name, &p.Email); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (h *Handler) listActiveStaffNames(ctx context.Context, scope *db.TenantScope) ([]registerAssignee, error) {
	rows, err := scope.Query(ctx, `
		SELECT u.id, u.name
		FROM memberships m
		INNER JOIN users u ON u.id = m.user_id
		WHERE m.organisation_id = $1
		  AND m.status = 'active'
		  AND EXISTS (
		    SELECT 1 FROM membership_roles mr
		    INNER JOIN roles r ON r.id = mr.role_id
		    WHERE mr.membership_id = m.id
		      AND r.slug NOT IN ('applicant', 'applicant-representative')
		  )
		ORDER BY u.name ASC
	`, scope.OrgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]registerAssignee, 0)
	for rows.Next() {
		var a registerAssignee
		if err := rows.Scan(&a.UserID, &a.Name); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (h *Handler) handleApplications(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	scope, err := db.ScopeFromContext(ctx, h.deps.Pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if h.deps.Applications == nil {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	qp := r.URL.Query()
	rawQ := strings.TrimSpace(qp.Get("q"))
	rawStatus := strings.TrimSpace(qp.Get("status"))
	rawAssignee := strings.TrimSpace(qp.Get("assignee"))
	rawCursor := strings.TrimSpace(qp.Get("cursor"))

	if len(rawQ) > 200 ||
		(rawStatus != "" && !applications.IsValidStatus(rawStatus)) ||
		(rawAssignee != "" && rawAssignee != applications.NobodyAssigned && !db.IsUUID(rawAssignee)) ||
		len(rawCursor) > 400 {
		middleware.WriteJSON(w, http.StatusOK, map[string]any{
			"redirect": "/applications",
		})
		return
	}

	listed, err := h.deps.Applications.ListApplications(ctx, applications.ListApplicationsInput{
		Limit:          25,
		Query:          rawQ,
		Status:         rawStatus,
		AssigneeUserID: rawAssignee,
		Cursor:         rawCursor,
	})
	if err != nil {
		if appErr, ok := db.AsAppError(err); ok && appErr.HTTPStatus == http.StatusBadRequest {
			middleware.WriteJSON(w, http.StatusOK, map[string]any{
				"redirect": "/applications",
			})
			return
		}
		writeDomainError(w, r, err)
		return
	}

	canCreate := hasPerm(tc, permissions.PermApplicationCreate)
	canExport := hasPerm(tc, permissions.PermReportExport)
	canAssign := hasPerm(tc, permissions.PermApplicationAssign)
	canManageAgenda := hasPerm(tc, permissions.PermMeetingAgendaManage)
	canListAssignees := hasPerm(tc, permissions.PermApplicationReadAny)
	canListClients := hasAnyPerm(tc, permissions.PermClientReadAny, permissions.PermClientReadAssigned)

	participants := make([]registerParticipant, 0)
	if canCreate {
		participants, err = h.listApplicationParticipants(ctx, scope)
		if err != nil {
			writeDomainError(w, r, err)
			return
		}
	}

	assignees := make([]registerAssignee, 0)
	if canListAssignees || canAssign {
		assignees, err = h.listActiveStaffNames(ctx, scope)
		if err != nil {
			writeDomainError(w, r, err)
			return
		}
	}

	clients := make([]registerClient, 0)
	if canCreate && canListClients && h.deps.Governance != nil {
		cRows, cErr := h.deps.Governance.ListClientOptions(ctx)
		if cErr != nil {
			writeDomainError(w, r, cErr)
			return
		}
		for _, c := range cRows {
			clients = append(clients, registerClient{
				ID:          c.ID,
				DisplayName: c.DisplayName,
			})
		}
	}

	meetingItems := make([]registerMeeting, 0)
	if canManageAgenda && h.deps.Meetings != nil {
		mRows, mErr := h.deps.Meetings.ListMeetings(ctx)
		if mErr != nil {
			writeDomainError(w, r, mErr)
			return
		}
		for _, m := range mRows {
			if m.Status == "cancelled" {
				continue
			}
			meetingItems = append(meetingItems, registerMeeting{
				ID:             m.ID,
				Title:          m.Title,
				ScheduledStart: formatTimeISO(m.ScheduledStart),
			})
		}
	}

	exportItems := make([]registerExportRequest, 0)
	if canExport && h.deps.Governance != nil {
		eRows, eErr := h.deps.Governance.ListExports(ctx)
		if eErr != nil {
			writeDomainError(w, r, eErr)
			return
		}
		for _, row := range eRows {
			if row.Type != "applications" {
				continue
			}
			var parsedParams struct {
				Status *string `json:"status"`
				From   *string `json:"from"`
				To     *string `json:"to"`
			}
			if len(row.Params) > 0 {
				_ = json.Unmarshal(row.Params, &parsedParams)
			}
			exportItems = append(exportItems, registerExportRequest{
				ID:                row.ID,
				Status:            row.Status,
				CreatedAt:         formatTimeISO(row.CreatedAt),
				RowCount:          row.RowCount,
				From:              parsedParams.From,
				To:                parsedParams.To,
				ApplicationStatus: parsedParams.Status,
			})
			if len(exportItems) >= 6 {
				break
			}
		}
	}

	appItems := make([]registerApplication, 0, len(listed.Items))
	for _, app := range listed.Items {
		appItems = append(appItems, registerApplication{
			ID:            app.ID,
			Reference:     app.Reference,
			ApplicantName: app.ApplicantName,
			Status:        app.Status,
			Priority:      app.Priority,
			CreatedAt:     formatTimeISO(app.CreatedAt),
		})
	}

	statuses := make([]string, len(applications.ApplicationStatuses))
	for i, s := range applications.ApplicationStatuses {
		statuses[i] = string(s)
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"applications":    appItems,
		"participants":    participants,
		"clients":         clients,
		"assignees":       assignees,
		"meetings":        meetingItems,
		"exports":         exportItems,
		"statuses":        statuses,
		"filters":         registerFilters{Q: rawQ, Status: rawStatus, Assignee: rawAssignee, Cursor: rawCursor},
		"nextCursor":      listed.NextCursor,
		"currentUserId":   tc.UserID,
		"canCreate":       canCreate,
		"canExport":       canExport,
		"canAssign":       canAssign,
		"canManageAgenda": canManageAgenda,
	})
}

// --- Application Detail ---

var actionLabels = map[string]string{
	"submit":               "Submit for intake",
	"begin_intake":         "Begin intake review",
	"request_evidence":     "Move to awaiting evidence",
	"provide_evidence":     "Resume review after evidence",
	"start_review":         "Start review",
	"ready_for_committee":  "Mark ready for committee",
	"schedule_committee":   "Record committee scheduling",
	"unschedule_committee": "Returned from committee without a sitting",
	"record_decision":      "Record decision stage complete",
	"withdraw":             "Record withdrawal",
	"reopen":               "Reopen for intake review",
	"close":                "Close case record",
}

var correspondenceKindOrder = []string{
	"outcome",
	"evidence_request",
	"revocation",
	"certificate",
	"general",
}

func maySendCorrespondenceKind(kind string, perms map[string]bool) bool {
	if !perms[string(permissions.PermCorrespondenceSend)] {
		return false
	}
	switch kind {
	case "outcome":
		return perms[string(permissions.PermDecisionFinalise)]
	case "certificate":
		return perms[string(permissions.PermCertificateGenerate)] || perms[string(permissions.PermCertificateSign)]
	case "revocation":
		return perms[string(permissions.PermCertificateRevoke)] || perms[string(permissions.PermCertificateGenerate)]
	case "evidence_request":
		return perms[string(permissions.PermEvidenceRequest)]
	case "general":
		return true
	default:
		return false
	}
}

func (h *Handler) readEvidenceRequirements(ctx context.Context, orgID string) any {
	var raw []byte
	err := h.deps.Pool.QueryRow(ctx, `
		SELECT evidence_requirements
		FROM organisation_settings
		WHERE organisation_id = $1
		LIMIT 1
	`, orgID).Scan(&raw)
	if err != nil || len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	return out
}

func (h *Handler) listMeetingsForApplication(ctx context.Context, tc *db.TenantContext, scope *db.TenantScope, appID string) ([]map[string]any, error) {
	if !hasAnyPerm(tc,
		permissions.PermMeetingPackAccess,
		permissions.PermMeetingCreate,
		permissions.PermMeetingAgendaManage,
		permissions.PermDecisionPropose,
		permissions.PermDecisionVote,
		permissions.PermDecisionFinalise,
	) {
		return []map[string]any{}, nil
	}
	rows, err := scope.Query(ctx, `
		SELECT m.id, m.title
		FROM meeting_agenda_items mai
		INNER JOIN meetings m ON m.id = mai.meeting_id
		WHERE mai.organisation_id = $1
		  AND mai.application_id = $2
		  AND m.deleted_at IS NULL
		  AND m.status <> 'cancelled'
		ORDER BY m.scheduled_start ASC
	`, scope.OrgID, appID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]map[string]any, 0)
	for rows.Next() {
		var id, title string
		if err := rows.Scan(&id, &title); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{"id": id, "title": title})
	}
	return out, rows.Err()
}

// --- Scoped application sub-resource loaders (called ONLY after GetApplicationCaseRecord / ListDecisions verifies access once) ---

func (h *Handler) loadApplicationEvidence(ctx context.Context, scope *db.TenantScope, appID string) ([]applications.Evidence, error) {
	rows, err := scope.Query(ctx, `
		SELECT id, file_name, status, classification, contains_deceased_person,
		       size_bytes, created_at, receipt_channel, to_char(received_on, 'YYYY-MM-DD')
		FROM evidence
		WHERE organisation_id = $1 AND application_id = $2 AND deleted_at IS NULL
		ORDER BY created_at DESC
	`, scope.OrgID, appID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]applications.Evidence, 0)
	for rows.Next() {
		var ev applications.Evidence
		if err := rows.Scan(
			&ev.ID, &ev.FileName, &ev.Status, &ev.Classification, &ev.ContainsDeceasedPerson,
			&ev.SizeBytes, &ev.CreatedAt, &ev.ReceiptChannel, &ev.ReceivedOn,
		); err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

func (h *Handler) loadApplicationEvidenceRequests(ctx context.Context, scope *db.TenantScope, appID string) ([]applications.EvidenceRequest, error) {
	rows, err := scope.Query(ctx, `
		SELECT id, description, status, due_at, created_at
		FROM evidence_requests
		WHERE organisation_id = $1 AND application_id = $2
		ORDER BY created_at DESC
	`, scope.OrgID, appID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]applications.EvidenceRequest, 0)
	for rows.Next() {
		var er applications.EvidenceRequest
		if err := rows.Scan(&er.ID, &er.Description, &er.Status, &er.DueAt, &er.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, er)
	}
	return out, rows.Err()
}

func (h *Handler) loadApplicationReviewsWithComments(ctx context.Context, scope *db.TenantScope, appID string) ([]map[string]any, error) {
	rRows, err := scope.Query(ctx, `
		SELECT id, status, content, created_at
		FROM reviews
		WHERE organisation_id = $1 AND application_id = $2 AND deleted_at IS NULL
		ORDER BY created_at DESC
	`, scope.OrgID, appID)
	if err != nil {
		return nil, err
	}
	type revItem struct {
		id        string
		status    string
		content   string
		createdAt time.Time
	}
	reviews := make([]revItem, 0)
	reviewIDs := make([]string, 0)
	for rRows.Next() {
		var rev revItem
		if err := rRows.Scan(&rev.id, &rev.status, &rev.content, &rev.createdAt); err != nil {
			rRows.Close()
			return nil, err
		}
		reviews = append(reviews, rev)
		reviewIDs = append(reviewIDs, rev.id)
	}
	rRows.Close()
	if err := rRows.Err(); err != nil {
		return nil, err
	}

	commentsByReview := make(map[string][]map[string]any, len(reviewIDs))
	if len(reviewIDs) > 0 {
		cRows, err := scope.Query(ctx, `
			SELECT id, review_id, body, created_at
			FROM review_comments
			WHERE organisation_id = $1 AND review_id = ANY($2::uuid[]) AND deleted_at IS NULL
			ORDER BY created_at DESC
		`, scope.OrgID, reviewIDs)
		if err != nil {
			return nil, err
		}
		for cRows.Next() {
			var cid, revID, body string
			var createdAt time.Time
			if err := cRows.Scan(&cid, &revID, &body, &createdAt); err != nil {
				cRows.Close()
				return nil, err
			}
			commentsByReview[revID] = append(commentsByReview[revID], map[string]any{
				"id":        cid,
				"body":      body,
				"createdAt": formatTimeISO(createdAt),
			})
		}
		cRows.Close()
		if err := cRows.Err(); err != nil {
			return nil, err
		}
	}

	out := make([]map[string]any, 0, len(reviews))
	for _, rev := range reviews {
		comments := commentsByReview[rev.id]
		if comments == nil {
			comments = make([]map[string]any, 0)
		}
		out = append(out, map[string]any{
			"id":        rev.id,
			"status":    rev.status,
			"content":   rev.content,
			"createdAt": formatTimeISO(rev.createdAt),
			"comments":  comments,
		})
	}
	return out, nil
}

func (h *Handler) loadApplicationDecisions(ctx context.Context, scope *db.TenantScope, appID string) ([]applications.Decision, error) {
	rows, err := scope.Query(ctx, `
		SELECT id, organisation_id, application_id, meeting_id, proposed_by_user_id,
		       proposed_outcome, rationale, status, final_outcome, finalised_by_user_id,
		       finalised_at, reversed_at, created_at, updated_at, version, deleted_at
		FROM decisions
		WHERE organisation_id = $1 AND application_id = $2 AND deleted_at IS NULL
		ORDER BY created_at DESC
	`, scope.OrgID, appID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]applications.Decision, 0)
	for rows.Next() {
		var d applications.Decision
		if err := rows.Scan(
			&d.ID, &d.OrganisationID, &d.ApplicationID, &d.MeetingID, &d.ProposedByUserID,
			&d.ProposedOutcome, &d.Rationale, &d.Status, &d.FinalOutcome, &d.FinalisedByUserID,
			&d.FinalisedAt, &d.ReversedAt, &d.CreatedAt, &d.UpdatedAt, &d.Version, &d.DeletedAt,
		); err != nil {
			return nil, err
		}
		if h.deps.Crypto != nil {
			opened, err := h.deps.Crypto.OpenOptionalField(ctx, scope.OrgID, "decisions", "rationale", d.ID, d.Rationale)
			if err != nil {
				return nil, err
			}
			d.Rationale = opened
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (h *Handler) buildDecisionsWithVotes(
	ctx context.Context,
	scope *db.TenantScope,
	tc *db.TenantContext,
	appID string,
	decisionRows []applications.Decision,
) ([]map[string]any, bool, error) {
	cRows, err := scope.Query(ctx, `
		SELECT declared_by_user_id, status, created_at, cleared_at
		FROM conflict_declarations
		WHERE organisation_id = $1 AND application_id = $2
	`, scope.OrgID, appID)
	if err != nil {
		return nil, false, err
	}
	conflicts := make([]applications.ConflictRecord, 0)
	actorConflicted := false
	for cRows.Next() {
		var rec applications.ConflictRecord
		if err := cRows.Scan(&rec.UserID, &rec.Status, &rec.CreatedAt, &rec.ClearedAt); err != nil {
			cRows.Close()
			return nil, false, err
		}
		if rec.UserID == tc.UserID && (rec.Status == "declared" || rec.Status == "recused") {
			actorConflicted = true
		}
		conflicts = append(conflicts, rec)
	}
	cRows.Close()
	if err := cRows.Err(); err != nil {
		return nil, false, err
	}

	votesByDecision := make(map[string][]applications.DecisionVote, len(decisionRows))
	if len(decisionRows) > 0 {
		decisionIDs := make([]string, len(decisionRows))
		for i, d := range decisionRows {
			decisionIDs[i] = d.ID
		}
		vRows, err := scope.Query(ctx, `
			SELECT id, organisation_id, decision_id, voter_user_id, choice, note, created_at, updated_at
			FROM decision_votes
			WHERE organisation_id = $1 AND decision_id = ANY($2::uuid[])
			ORDER BY created_at DESC
		`, scope.OrgID, decisionIDs)
		if err != nil {
			return nil, false, err
		}
		for vRows.Next() {
			var v applications.DecisionVote
			if err := vRows.Scan(
				&v.ID, &v.OrganisationID, &v.DecisionID, &v.VoterUserID,
				&v.Choice, &v.Note, &v.CreatedAt, &v.UpdatedAt,
			); err != nil {
				vRows.Close()
				return nil, false, err
			}
			votesByDecision[v.DecisionID] = append(votesByDecision[v.DecisionID], v)
		}
		vRows.Close()
		if err := vRows.Err(); err != nil {
			return nil, false, err
		}
	}

	govDecisions := make([]map[string]any, 0, len(decisionRows))
	for _, d := range decisionRows {
		votes := votesByDecision[d.ID]
		excluded := make(map[string]bool)
		for _, rec := range conflicts {
			if applications.ConflictApplies(rec, d.FinalisedAt) {
				excluded[rec.UserID] = true
			}
		}
		var currentUserVote *string
		for _, v := range votes {
			if v.VoterUserID == tc.UserID {
				ch := v.Choice
				currentUserVote = &ch
				break
			}
		}
		govDecisions = append(govDecisions, map[string]any{
			"id":              d.ID,
			"status":          d.Status,
			"proposedOutcome": d.ProposedOutcome,
			"finalOutcome":    d.FinalOutcome,
			"rationale":       d.Rationale,
			"meetingId":       d.MeetingID,
			"currentUserVote": currentUserVote,
			"tally":           applications.TallyVotes(votes, excluded),
		})
	}
	return govDecisions, actorConflicted, nil
}

func (h *Handler) loadApplicationFamilyLinks(ctx context.Context, scope *db.TenantScope, appID string) ([]applications.FamilyLink, error) {
	rows, err := scope.Query(ctx, `
		SELECT id, application_id, requested_by_user_id, relationship, relative_name,
		       community, notes, relative_deceased, status, decided_by_user_id,
		       decided_at, decision_note, created_at
		FROM family_links
		WHERE organisation_id = $1 AND application_id = $2 AND deleted_at IS NULL
		ORDER BY created_at DESC
	`, scope.OrgID, appID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]applications.FamilyLink, 0)
	for rows.Next() {
		var l applications.FamilyLink
		if err := rows.Scan(
			&l.ID, &l.ApplicationID, &l.RequestedByUserID, &l.Relationship, &l.RelativeName,
			&l.Community, &l.Notes, &l.RelativeDeceased, &l.Status, &l.DecidedByUserID,
			&l.DecidedAt, &l.DecisionNote, &l.CreatedAt,
		); err != nil {
			return nil, err
		}
		if h.deps.Crypto != nil {
			l.RelativeName, err = h.deps.Crypto.OpenField(ctx, scope.OrgID, "family_links", "relative_name", l.ID, l.RelativeName)
			if err != nil {
				return nil, err
			}
			l.Community, err = h.deps.Crypto.OpenOptionalField(ctx, scope.OrgID, "family_links", "community", l.ID, l.Community)
			if err != nil {
				return nil, err
			}
			l.Notes, err = h.deps.Crypto.OpenOptionalField(ctx, scope.OrgID, "family_links", "notes", l.ID, l.Notes)
			if err != nil {
				return nil, err
			}
			l.DecisionNote, err = h.deps.Crypto.OpenOptionalField(ctx, scope.OrgID, "family_links", "decision_note", l.ID, l.DecisionNote)
			if err != nil {
				return nil, err
			}
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func (h *Handler) handleApplicationDetail(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	scope, err := db.ScopeFromContext(ctx, h.deps.Pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	id := chi.URLParam(r, "id")
	if !db.IsUUID(id) || h.deps.Applications == nil {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	// Authorise and record a single application.viewed audit event for this request.
	record, err := h.deps.Applications.GetApplicationCaseRecord(ctx, id)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	app := record.Application

	evidenceRows, err := h.loadApplicationEvidence(ctx, scope, id)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	evidenceReqRows, err := h.loadApplicationEvidenceRequests(ctx, scope, id)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	govReviews, err := h.loadApplicationReviewsWithComments(ctx, scope, id)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	decisionRows, err := h.loadApplicationDecisions(ctx, scope, id)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	govDecisions, actorConflicted, err := h.buildDecisionsWithVotes(ctx, scope, tc, id, decisionRows)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}

	var certRows []certificates.CertificateItem
	if h.deps.Certificates != nil {
		certRows, err = h.deps.Certificates.ListCertificates(ctx, id)
		if err != nil {
			writeDomainError(w, r, err)
			return
		}
	}

	var formRespRows []forms.CaseFormResponse
	if h.deps.Forms != nil {
		formRespRows, err = h.deps.Forms.Service().ListResponsesForApplication(ctx, id)
		if err != nil {
			writeDomainError(w, r, err)
			return
		}
	}

	readFamilyLinks := applications.CanReadFamilyLinks(tc)
	var familyLinkRows []applications.FamilyLink
	if readFamilyLinks {
		familyLinkRows, err = h.loadApplicationFamilyLinks(ctx, scope, id)
		if err != nil {
			writeDomainError(w, r, err)
			return
		}
	}

	deceasedWarning := h.deps.Applications.LoadDeceasedNameWarning(ctx, scope)
	evidenceRequirements := h.readEvidenceRequirements(ctx, scope.OrgID)

	staffOptions := make([]governance.StaffOption, 0)
	if hasPerm(tc, permissions.PermApplicationAssign) && h.deps.Governance != nil {
		staffOptions, err = h.deps.Governance.ListActiveStaff(ctx)
		if err != nil {
			writeDomainError(w, r, err)
			return
		}
	}

	clientOptions := make([]registerClient, 0)
	if hasPerm(tc, permissions.PermApplicationUpdateIntake) &&
		hasAnyPerm(tc, permissions.PermClientReadAny, permissions.PermClientReadAssigned) &&
		h.deps.Governance != nil {
		cRows, cErr := h.deps.Governance.ListClientOptions(ctx)
		if cErr != nil {
			writeDomainError(w, r, cErr)
			return
		}
		for _, c := range cRows {
			clientOptions = append(clientOptions, registerClient{ID: c.ID, DisplayName: c.DisplayName})
		}
	}

	allowedKinds := make([]string, 0)
	for _, kind := range correspondenceKindOrder {
		if maySendCorrespondenceKind(kind, tc.Permissions) {
			allowedKinds = append(allowedKinds, kind)
		}
	}
	canManageTemplates := hasPerm(tc, permissions.PermCorrespondenceManageTemplates)

	var letters []correspondence.CorrespondenceItemView
	if h.deps.Correspondence != nil && hasAnyPerm(tc,
		permissions.PermCorrespondenceSend,
		permissions.PermApplicationReadAny,
		permissions.PermApplicationReadAssigned,
	) {
		letters, err = h.deps.Correspondence.ListCorrespondence(ctx, id)
		if err != nil {
			writeDomainError(w, r, err)
			return
		}
	}

	var templates []correspondence.Template
	if h.deps.Correspondence != nil && (len(allowedKinds) > 0 || canManageTemplates) {
		templates, err = h.deps.Correspondence.ListTemplates(ctx)
		if err != nil {
			writeDomainError(w, r, err)
			return
		}
	}

	agendaMeetings, err := h.listMeetingsForApplication(ctx, tc, scope, id)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}

	// Available workflow actions
	availActs := applications.AvailableActions(applications.ApplicationStatus(app.Status), tc.Permissions)
	actionOptions := make([]map[string]string, 0, len(availActs))
	for _, act := range availActs {
		label := actionLabels[string(act)]
		if label == "" {
			label = string(act)
		}
		actionOptions = append(actionOptions, map[string]string{
			"value": string(act),
			"label": label,
		})
	}

	// Project workspace slices
	wsEvidence := make([]map[string]any, 0, len(evidenceRows))
	for _, item := range evidenceRows {
		wsEvidence = append(wsEvidence, map[string]any{
			"id":                     item.ID,
			"fileName":               item.FileName,
			"status":                 item.Status,
			"classification":         item.Classification,
			"containsDeceasedPerson": item.ContainsDeceasedPerson,
			"sizeBytes":              item.SizeBytes,
			"createdAt":              formatTimeISO(item.CreatedAt),
			"receiptChannel":         item.ReceiptChannel,
			"receivedOn":             item.ReceivedOn,
		})
	}
	wsRequests := make([]map[string]any, 0, len(evidenceReqRows))
	corrEvidenceReqs := make([]map[string]any, 0, len(evidenceReqRows))
	for _, req := range evidenceReqRows {
		wsRequests = append(wsRequests, map[string]any{
			"id":          req.ID,
			"description": req.Description,
			"status":      req.Status,
			"dueAt":       formatOptTimeISO(req.DueAt),
			"createdAt":   formatTimeISO(req.CreatedAt),
		})
		corrEvidenceReqs = append(corrEvidenceReqs, map[string]any{
			"id":          req.ID,
			"description": req.Description,
			"status":      req.Status,
			"dueAt":       formatOptTimeISO(req.DueAt),
		})
	}
	wsHistory := make([]map[string]any, 0, len(record.StatusHistory))
	for _, entry := range record.StatusHistory {
		wsHistory = append(wsHistory, map[string]any{
			"id":        entry.ID,
			"action":    entry.Action,
			"toStatus":  entry.ToStatus,
			"note":      entry.Note,
			"createdAt": formatTimeISO(entry.CreatedAt),
		})
	}
	wsNotes := make([]map[string]any, 0, len(record.Notes))
	for _, n := range record.Notes {
		wsNotes = append(wsNotes, map[string]any{
			"id":         n.ID,
			"body":       n.Body,
			"visibility": n.Visibility,
			"createdAt":  formatTimeISO(n.CreatedAt),
		})
	}

	isOwnApplicant := app.ApplicantUserID != nil && *app.ApplicantUserID == tc.UserID
	uploadOwn := isOwnApplicant && hasPerm(tc, permissions.PermEvidenceUploadOwn)
	uploadOnBehalfPerm := hasPerm(tc, permissions.PermEvidenceUploadOnBehalf)

	assignedToCurrentUser := app.CurrentAssigneeUserID != nil && *app.CurrentAssigneeUserID == tc.UserID

	var familyLinksPayload any
	if readFamilyLinks {
		projectedLinks := make([]map[string]any, 0, len(familyLinkRows))
		for _, link := range familyLinkRows {
			projectedLinks = append(projectedLinks, map[string]any{
				"id":                link.ID,
				"relationship":      link.Relationship,
				"relativeName":      link.RelativeName,
				"community":         link.Community,
				"notes":             link.Notes,
				"relativeDeceased":  link.RelativeDeceased,
				"status":            link.Status,
				"requestedByUserId": link.RequestedByUserID,
				"decisionNote":      link.DecisionNote,
				"createdAt":         formatTimeISO(link.CreatedAt),
			})
		}
		familyLinksPayload = map[string]any{
			"applicationId":   id,
			"currentUserId":   tc.UserID,
			"deceasedWarning": deceasedWarning,
			"links":           projectedLinks,
			"permissions": map[string]bool{
				"request": hasPerm(tc, permissions.PermFamilyLinkRequest),
				"approve": hasPerm(tc, permissions.PermFamilyLinkApprove),
			},
		}
	}

	panelDecisions := make([]map[string]any, 0, len(decisionRows))
	corrDecisions := make([]map[string]any, 0, len(decisionRows))
	for _, d := range decisionRows {
		panelDecisions = append(panelDecisions, map[string]any{
			"id":              d.ID,
			"proposedOutcome": d.ProposedOutcome,
			"finalOutcome":    d.FinalOutcome,
			"status":          d.Status,
		})
		corrDecisions = append(corrDecisions, map[string]any{
			"id":           d.ID,
			"status":       d.Status,
			"finalOutcome": d.FinalOutcome,
		})
	}

	certRefByID := make(map[string]string, len(certRows))
	for _, c := range certRows {
		certRefByID[c.ID] = c.Reference
	}
	panelCerts := make([]map[string]any, 0, len(certRows))
	corrCerts := make([]map[string]any, 0, len(certRows))
	for _, c := range certRows {
		var supersededByRef *string
		if c.SupersededByCertificateID != nil {
			if ref, ok := certRefByID[*c.SupersededByCertificateID]; ok {
				supersededByRef = &ref
			}
		}
		panelCerts = append(panelCerts, map[string]any{
			"id":                    c.ID,
			"reference":             c.Reference,
			"status":                c.Status,
			"decisionId":            c.DecisionID,
			"revokedReason":         c.RevokedReason,
			"supersededByReference": supersededByRef,
		})
		corrCerts = append(corrCerts, map[string]any{
			"id":        c.ID,
			"reference": c.Reference,
			"status":    c.Status,
		})
	}

	corrLetters := make([]map[string]any, 0, len(letters))
	for _, l := range letters {
		subj := l.SubjectTemplate
		if l.RenderedSubject != nil {
			subj = *l.RenderedSubject
		}
		corrLetters = append(corrLetters, map[string]any{
			"id":             l.ID,
			"kind":           l.Kind,
			"channel":        l.Channel,
			"status":         l.Status,
			"subject":        subj,
			"body":           l.RenderedBody,
			"emailText":      l.EmailText,
			"sentAt":         formatOptTimeISO(l.SentAt),
			"createdAt":      formatTimeISO(l.CreatedAt),
			"recipientEmail": l.RecipientEmail,
		})
	}

	corrTemplates := make([]map[string]any, 0)
	for _, tmpl := range templates {
		if !tmpl.Active {
			continue
		}
		corrTemplates = append(corrTemplates, map[string]any{
			"id":   tmpl.ID,
			"name": tmpl.Name,
			"kind": tmpl.Kind,
		})
	}

	caseFormResponses := make([]map[string]any, 0, len(formRespRows))
	for _, fr := range formRespRows {
		caseFormResponses = append(caseFormResponses, map[string]any{
			"id":                   fr.ID,
			"formId":               fr.FormID,
			"formTitle":            fr.FormTitle,
			"fields":               fr.Fields,
			"respondentName":       fr.RespondentName,
			"respondentEmail":      fr.RespondentEmail,
			"submittedAt":          formatTimeISO(fr.SubmittedAt),
			"answers":              fr.Answers,
			"noticeAcknowledgedAt": formatOptTimeISO(fr.NoticeAcknowledgedAt),
			"noticeVersion":        fr.NoticeVersion,
		})
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"reference": app.Reference,
		"workspace": map[string]any{
			"applicationId":             id,
			"applicantName":             app.ApplicantName,
			"priority":                  app.Priority,
			"status":                    app.Status,
			"communicationsPausedAt":    formatOptTimeISO(app.CommunicationsPausedAt),
			"communicationsPauseReason": app.CommunicationsPauseReason,
			"deceasedWarning":           deceasedWarning,
			"assignedToCurrentUser":     assignedToCurrentUser,
			"clientId":                  app.ClientID,
			"clients":                   clientOptions,
			"staff":                     staffOptions,
			"availableActions":          actionOptions,
			"evidence":                  wsEvidence,
			"evidenceRequests":          wsRequests,
			"evidenceRequirements":      evidenceRequirements,
			"history":                   wsHistory,
			"notes":                     wsNotes,
			"permissions": map[string]bool{
				"updateIntake":     hasPerm(tc, permissions.PermApplicationUpdateIntake),
				"assign":           hasPerm(tc, permissions.PermApplicationAssign),
				"requestEvidence":  hasPerm(tc, permissions.PermEvidenceRequest),
				"downloadEvidence": hasPerm(tc, permissions.PermEvidenceDownload),
				"classifyEvidence": hasPerm(tc, permissions.PermEvidenceClassify),
				"addNote": hasAnyPerm(tc,
					permissions.PermApplicationReadAny,
					permissions.PermApplicationReadAssigned,
					permissions.PermApplicationUpdateIntake,
				),
				"uploadEvidence": uploadOwn || uploadOnBehalfPerm,
				"uploadOnBehalf": uploadOnBehalfPerm && !uploadOwn,
				"exportSubjectBundle": hasAnyPerm(tc, permissions.PermReportExport, permissions.PermCorrespondenceSend) &&
					hasAnyPerm(tc, permissions.PermApplicationReadAny, permissions.PermApplicationReadAssigned),
				"readFamilyLinks": readFamilyLinks,
			},
		},
		"familyLinks": familyLinksPayload,
		"governance": map[string]any{
			"applicationId":     id,
			"applicationStatus": app.Status,
			"reviews":           govReviews,
			"decisions":         govDecisions,
			"permissions": map[string]bool{
				"createReview":     hasPerm(tc, permissions.PermReviewCreate),
				"finaliseReview":   hasPerm(tc, permissions.PermReviewFinalise),
				"proposeDecision":  hasPerm(tc, permissions.PermDecisionPropose),
				"vote":             hasPerm(tc, permissions.PermDecisionVote),
				"finaliseDecision": hasPerm(tc, permissions.PermDecisionFinalise),
			},
			"actorConflicted": actorConflicted,
			"agendaMeetings":  agendaMeetings,
		},
		"decisions":    panelDecisions,
		"certificates": panelCerts,
		"correspondence": map[string]any{
			"allowedKinds":              allowedKinds,
			"canManageTemplates":        canManageTemplates,
			"communicationsPaused":      app.CommunicationsPausedAt != nil,
			"communicationsPauseReason": app.CommunicationsPauseReason,
			"letters":                   corrLetters,
			"templates":                 corrTemplates,
			"decisions":                 corrDecisions,
			"evidenceRequests":          corrEvidenceReqs,
			"certificates":              corrCerts,
		},
		"formResponses": caseFormResponses,
	})
}

// --- Board ---

func (h *Handler) handleBoard(w http.ResponseWriter, r *http.Request) {
	if h.deps.Governance == nil {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	tasks, err := h.deps.Governance.ListBoardTasks(r.Context())
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"tasks": tasks,
	})
}

// --- Clients ---

func (h *Handler) handleClients(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if h.deps.Governance == nil {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if len(q) > 200 {
		q = q[:200]
	}
	page := 1
	if rawPage := strings.TrimSpace(r.URL.Query().Get("page")); rawPage != "" {
		if parsed, parseErr := strconv.Atoi(rawPage); parseErr == nil && parsed >= 1 {
			page = parsed
		}
	}

	clientPage, err := h.deps.Governance.ListClients(ctx, q, page)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}

	teams := make([]governance.TeamOption, 0)
	if hasAnyPerm(tc, permissions.PermTeamManage, permissions.PermMembershipManage, permissions.PermClientAssignTeam) {
		teams, err = h.deps.Governance.ListTeamOptions(ctx)
		if err != nil {
			writeDomainError(w, r, err)
			return
		}
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"clients":   clientPage.Clients,
		"search":    q,
		"total":     clientPage.Total,
		"page":      clientPage.Page,
		"pages":     clientPage.Pages,
		"teams":     teams,
		"canAssign": hasPerm(tc, permissions.PermClientAssignTeam),
	})
}

// --- Meetings ---

func (h *Handler) listCalendarStaffOptions(ctx context.Context, scope *db.TenantScope) ([]governance.StaffOption, error) {
	rows, err := scope.Query(ctx, `
		SELECT u.id, u.name, u.email
		FROM memberships m
		INNER JOIN users u ON u.id = m.user_id
		WHERE m.organisation_id = $1
		  AND m.status = 'active'
		  AND EXISTS (
		    SELECT 1 FROM membership_roles mr
		    INNER JOIN roles r ON r.id = mr.role_id
		    WHERE mr.membership_id = m.id
		      AND r.slug NOT IN ('applicant', 'applicant-representative')
		  )
		ORDER BY u.name ASC, u.id ASC
	`, scope.OrgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]governance.StaffOption, 0)
	for rows.Next() {
		var o governance.StaffOption
		if err := rows.Scan(&o.UserID, &o.Name, &o.Email); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

func (h *Handler) handleMeetings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	scope, err := db.ScopeFromContext(ctx, h.deps.Pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	canReadMeetings := hasAnyPerm(tc,
		permissions.PermMeetingPackAccess,
		permissions.PermMeetingCreate,
		permissions.PermMeetingAgendaManage,
	)
	canReadCalendar := hasAnyPerm(tc,
		permissions.PermCalendarReadAny,
		permissions.PermMeetingPackAccess,
	)
	if !canReadMeetings && !canReadCalendar {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	canCreateMeeting := hasPerm(tc, permissions.PermMeetingCreate)
	canCreateEvent := hasPerm(tc, permissions.PermCalendarCreate)
	canUpdateEvent := hasPerm(tc, permissions.PermCalendarUpdateAny)
	canDeleteEvent := hasPerm(tc, permissions.PermCalendarDeleteAny)

	meetingEvents := make([]map[string]any, 0)
	if canReadMeetings && h.deps.Meetings != nil {
		mRows, mErr := h.deps.Meetings.ListMeetings(ctx)
		if mErr != nil {
			writeDomainError(w, r, mErr)
			return
		}
		for _, m := range mRows {
			meetingEvents = append(meetingEvents, map[string]any{
				"id":       m.ID,
				"title":    m.Title,
				"start":    formatTimeISO(m.ScheduledStart),
				"end":      formatOptTimeISO(m.ScheduledEnd),
				"status":   m.Status,
				"location": m.Location,
				"href":     "/meetings/" + m.ID,
			})
		}
	}

	calEvents := make([]map[string]any, 0)
	if canReadCalendar && h.deps.Meetings != nil {
		cRows, cErr := h.deps.Meetings.ListCalendarEvents(ctx, nil, nil)
		if cErr != nil {
			writeDomainError(w, r, cErr)
			return
		}
		for _, e := range cRows {
			calEvents = append(calEvents, map[string]any{
				"id":       e.ID,
				"title":    e.Title,
				"start":    formatTimeISO(e.StartAt),
				"end":      formatOptTimeISO(e.EndAt),
				"allDay":   e.AllDay,
				"status":   e.Status,
				"location": e.Location,
				"resource": e.Resource,
				"rrule":    e.RRule,
				"exdate":   e.ExDate,
				"timezone": e.Timezone,
			})
		}
	}

	staffOptions := make([]governance.StaffOption, 0)
	if canUpdateEvent {
		staffOptions, err = h.listCalendarStaffOptions(ctx, scope)
		if err != nil {
			writeDomainError(w, r, err)
			return
		}
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"events":            meetingEvents,
		"calendarEvents":    calEvents,
		"canCreateMeeting":  canCreateMeeting,
		"canCreateEvent":    canCreateEvent,
		"canUpdateEvent":    canUpdateEvent,
		"canDeleteEvent":    canDeleteEvent,
		"canImportMeetings": canCreateMeeting,
		"currentUserId":     tc.UserID,
		"staffOptions":      staffOptions,
	})
}

// --- Meeting Detail ---

func (h *Handler) listMeetingRoster(ctx context.Context, scope *db.TenantScope, meetingID string) ([]map[string]any, error) {
	rows, err := scope.Query(ctx, `
		SELECT u.id, u.name
		FROM memberships m
		INNER JOIN users u ON u.id = m.user_id
		WHERE m.organisation_id = $1
		  AND (
		    (
		      m.status = 'active'
		      AND EXISTS (
		        SELECT 1 FROM membership_roles mr
		        INNER JOIN roles r ON r.id = mr.role_id
		        WHERE mr.membership_id = m.id
		          AND r.slug NOT IN ('applicant', 'applicant-representative')
		      )
		    )
		    OR m.user_id IN (
		      SELECT ma.user_id
		      FROM meeting_attendance ma
		      WHERE ma.organisation_id = $1 AND ma.meeting_id = $2
		    )
		  )
		ORDER BY u.name ASC
	`, scope.OrgID, meetingID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]map[string]any, 0)
	for rows.Next() {
		var uid, name string
		if err := rows.Scan(&uid, &name); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{"userId": uid, "name": name})
	}
	return out, rows.Err()
}

func (h *Handler) listAgendaCases(ctx context.Context, tc *db.TenantContext, scope *db.TenantScope) ([]map[string]any, error) {
	canReadAny := hasPerm(tc, permissions.PermApplicationReadAny)
	canReadAssigned := hasPerm(tc, permissions.PermApplicationReadAssigned)
	if !canReadAny && !canReadAssigned {
		return []map[string]any{}, nil
	}

	var (
		rows pgx.Rows
		err  error
	)
	if canReadAny {
		rows, err = scope.Query(ctx, `
			SELECT id, reference, status::text
			FROM applications
			WHERE organisation_id = $1
			  AND deleted_at IS NULL
			  AND status IN ('submitted', 'intake_review', 'awaiting_evidence', 'in_review', 'ready_for_committee', 'in_committee')
			ORDER BY (status IN ('ready_for_committee', 'in_committee')) DESC, created_at ASC, id ASC
		`, scope.OrgID)
	} else {
		rows, err = scope.Query(ctx, `
			SELECT a.id, a.reference, a.status::text
			FROM applications a
			WHERE a.organisation_id = $1
			  AND a.deleted_at IS NULL
			  AND a.status IN ('submitted', 'intake_review', 'awaiting_evidence', 'in_review', 'ready_for_committee', 'in_committee')
			  AND (
			    a.current_assignee_user_id = $2
			    OR EXISTS (
			      SELECT 1 FROM application_assignments aa
			      WHERE aa.organisation_id = $1 AND aa.application_id = a.id
			        AND aa.assignee_user_id = $2 AND aa.status = 'active'
			    )
			    OR EXISTS (
			      SELECT 1 FROM clients c
			      INNER JOIN team_memberships tm ON tm.team_id = c.assigned_team_id AND tm.organisation_id = $1
			      WHERE c.organisation_id = $1 AND c.id = a.client_id AND tm.user_id = $2
			    )
			  )
			ORDER BY (a.status IN ('ready_for_committee', 'in_committee')) DESC, a.created_at ASC, a.id ASC
		`, scope.OrgID, tc.UserID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]map[string]any, 0)
	for rows.Next() {
		var id, ref, status string
		if err := rows.Scan(&id, &ref, &status); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{"id": id, "reference": ref, "status": status})
	}
	return out, rows.Err()
}

func (h *Handler) handleMeetingDetail(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	scope, err := db.ScopeFromContext(ctx, h.deps.Pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	id := chi.URLParam(r, "id")
	if !db.IsUUID(id) || h.deps.Meetings == nil {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	meeting, err := h.deps.Meetings.GetMeeting(ctx, id)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}

	canPack := hasPerm(tc, permissions.PermMeetingPackAccess)

	type agendaRow struct {
		entry meetings.AgendaEntry
		docs  []meetings.PackDocument
	}
	var agendaRows []agendaRow
	if canPack {
		pack, pErr := h.deps.Meetings.GetMeetingPack(ctx, id)
		if pErr != nil {
			writeDomainError(w, r, pErr)
			return
		}
		agendaRows = make([]agendaRow, 0, len(pack.Agenda))
		for _, item := range pack.Agenda {
			docs := item.Documents
			if docs == nil {
				docs = []meetings.PackDocument{}
			}
			agendaRows = append(agendaRows, agendaRow{
				entry: item.AgendaEntry,
				docs:  docs,
			})
		}
	} else {
		entries, aErr := h.deps.Meetings.ListAgenda(ctx, id)
		if aErr != nil {
			writeDomainError(w, r, aErr)
			return
		}
		agendaRows = make([]agendaRow, 0, len(entries))
		for _, entry := range entries {
			agendaRows = append(agendaRows, agendaRow{
				entry: entry,
				docs:  []meetings.PackDocument{},
			})
		}
	}

	conflicts, err := h.deps.Meetings.ListMeetingConflicts(ctx, id)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	attendance, err := h.deps.Meetings.ListAttendance(ctx, id)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	roster, err := h.listMeetingRoster(ctx, scope, id)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}

	cases := make([]map[string]any, 0)
	if hasPerm(tc, permissions.PermMeetingAgendaManage) {
		cases, err = h.listAgendaCases(ctx, tc, scope)
		if err != nil {
			writeDomainError(w, r, err)
			return
		}
	}

	agendaPayload := make([]map[string]any, 0, len(agendaRows))
	for _, item := range agendaRows {
		decisionsPayload := make([]map[string]any, 0)
		actorConflicted := false
		if h.deps.Applications != nil {
			dRows, dErr := h.deps.Applications.ListDecisions(ctx, item.entry.ApplicationID)
			if dErr != nil && !isForbiddenError(dErr) {
				writeDomainError(w, r, dErr)
				return
			}
			if dErr == nil {
				var bErr error
				decisionsPayload, actorConflicted, bErr = h.buildDecisionsWithVotes(ctx, scope, tc, item.entry.ApplicationID, dRows)
				if bErr != nil {
					writeDomainError(w, r, bErr)
					return
				}
			} else {
				actorConflicted, err = h.deps.Applications.ActorConflictedOnApplication(ctx, item.entry.ApplicationID)
				if err != nil {
					writeDomainError(w, r, err)
					return
				}
			}
		}

		itemConflicts := make([]map[string]any, 0)
		for _, c := range conflicts {
			if c.ApplicationID == item.entry.ApplicationID {
				itemConflicts = append(itemConflicts, map[string]any{
					"id":               c.ID,
					"applicationId":    c.ApplicationID,
					"declaredByUserId": c.DeclaredByUserID,
					"status":           c.Status,
					"reason":           c.Reason,
				})
			}
		}

		agendaPayload = append(agendaPayload, map[string]any{
			"id":                item.entry.ID,
			"applicationId":     item.entry.ApplicationID,
			"reference":         item.entry.Reference,
			"applicationStatus": item.entry.ApplicationStatus,
			"notes":             item.entry.Notes,
			"documents":         item.docs,
			"actorConflicted":   actorConflicted,
			"conflicts":         itemConflicts,
			"decisions":         decisionsPayload,
		})
	}

	attendancePayload := make([]map[string]any, 0, len(attendance))
	for _, a := range attendance {
		attendancePayload = append(attendancePayload, map[string]any{
			"userId":  a.UserID,
			"present": a.Present,
			"note":    a.Note,
		})
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"meeting": map[string]any{
			"id":                meeting.ID,
			"title":             meeting.Title,
			"scheduledStart":    formatTimeISO(meeting.ScheduledStart),
			"scheduledEnd":      formatOptTimeISO(meeting.ScheduledEnd),
			"location":          meeting.Location,
			"status":            meeting.Status,
			"notes":             meeting.Notes,
			"minutes":           meeting.Minutes,
			"minutesRecordedAt": formatOptTimeISO(meeting.MinutesRecordedAt),
			"quorumPresent":     meeting.QuorumPresent,
			"quorumNote":        meeting.QuorumNote,
			"quorumAttestedAt":  formatOptTimeISO(meeting.QuorumAttestedAt),
		},
		"packVisible":   canPack,
		"agenda":        agendaPayload,
		"cases":         cases,
		"roster":        roster,
		"attendance":    attendancePayload,
		"currentUserId": tc.UserID,
		"permissions": map[string]bool{
			"cancel":           hasPerm(tc, permissions.PermMeetingCreate),
			"agenda":           hasPerm(tc, permissions.PermMeetingAgendaManage),
			"declareConflict":  hasPerm(tc, permissions.PermConflictDeclare),
			"recordRoll":       hasAnyPerm(tc, permissions.PermMeetingAgendaManage, permissions.PermMeetingCreate),
			"selfAttendance":   hasAnyPerm(tc, permissions.PermDecisionVote, permissions.PermMeetingPackAccess, permissions.PermConflictDeclare),
			"proposeDecision":  hasPerm(tc, permissions.PermDecisionPropose),
			"vote":             hasPerm(tc, permissions.PermDecisionVote),
			"finaliseDecision": hasPerm(tc, permissions.PermDecisionFinalise),
		},
	})
}

// --- Forms ---

func (h *Handler) handleForms(w http.ResponseWriter, r *http.Request) {
	if h.deps.Forms == nil {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	list, err := h.deps.Forms.Service().ListForms(r.Context())
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	items := make([]map[string]any, 0, len(list))
	for _, f := range list {
		items = append(items, map[string]any{
			"id":          f.ID,
			"title":       f.Title,
			"description": f.Description,
			"status":      f.Status,
		})
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"forms": items,
	})
}

func (h *Handler) handleFormDetail(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := chi.URLParam(r, "id")
	if !db.IsUUID(id) || h.deps.Forms == nil {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	form, err := h.deps.Forms.Service().GetForm(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			middleware.WriteError(w, r, db.ErrForbidden())
			return
		}
		writeDomainError(w, r, err)
		return
	}
	invRows, err := h.deps.Forms.Service().ListInvitations(ctx, id)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	respRows, err := h.deps.Forms.Service().ListResponses(ctx, id)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}

	rev := forms.FormRevision(form.Title, form.Description, form.Fields)

	invs := make([]map[string]any, 0, len(invRows))
	for _, inv := range invRows {
		invs = append(invs, map[string]any{
			"id":             inv.ID,
			"recipientName":  inv.RecipientName,
			"recipientEmail": inv.RecipientEmail,
			"status":         inv.Status,
			"expiresAt":      formatOptTimeISO(inv.ExpiresAt),
		})
	}

	resps := make([]map[string]any, 0, len(respRows))
	for _, resp := range respRows {
		resps = append(resps, map[string]any{
			"id":              resp.ID,
			"respondentName":  resp.RespondentName,
			"respondentEmail": resp.RespondentEmail,
			"submittedAt":     formatTimeISO(resp.SubmittedAt),
			"answers":         resp.Answers,
			"applicationId":   resp.ApplicationID,
		})
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"form": map[string]any{
			"id":          form.ID,
			"title":       form.Title,
			"description": form.Description,
			"status":      form.Status,
			"fields":      form.Fields,
			"revision":    rev,
			"updatedAt":   formatTimeISO(form.UpdatedAt),
		},
		"revision":    rev,
		"invitations": invs,
		"responses":   resps,
	})
}
