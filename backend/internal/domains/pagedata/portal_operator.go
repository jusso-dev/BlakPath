package pagedata

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/applications"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
)

var portalStatusLabels = map[string]string{
	"draft":               "Started, not yet sent",
	"submitted":           "Sent to the organisation",
	"intake_review":       "With the organisation for intake",
	"awaiting_evidence":   "The organisation has asked for more information",
	"in_review":           "Being reviewed by the organisation",
	"ready_for_committee": "Ready for the organisation's committee",
	"in_committee":        "With the organisation's committee",
	"decided":             "The organisation has recorded an outcome",
	"withdrawn":           "Withdrawn",
	"closed":              "Closed",
}

var portalActionSummaries = map[string]string{
	"create":               "The application was started",
	"submit":               "The application was sent to the organisation",
	"begin_intake":         "The organisation started intake",
	"request_evidence":     "The organisation asked for more information",
	"provide_evidence":     "Information was marked as provided",
	"start_review":         "The organisation started review",
	"ready_for_committee":  "The organisation marked it ready for committee",
	"schedule_committee":   "The organisation recorded a committee sitting",
	"unschedule_committee": "The application is waiting for another committee sitting",
	"record_decision":      "The organisation recorded that a decision was made",
	"withdraw":             "The application was withdrawn",
	"reopen":               "The organisation reopened the application",
	"close":                "The organisation closed the record",
}

var portalOutcomeLabels = map[string]string{
	"confirmed":     "The organisation recorded a confirmation.",
	"not_confirmed": "The organisation recorded that it did not confirm this application.",
	"deferred":      "The organisation recorded that this application is deferred.",
}

func portalStatusLabel(status string) string {
	if lbl, ok := portalStatusLabels[status]; ok {
		return lbl
	}
	return "Recorded by the organisation"
}

func portalCanWithdraw(status string) bool {
	for _, active := range applications.ActiveStatuses {
		if string(active) == status {
			return true
		}
	}
	return false
}

// ApplicantPortalSummary matches ApplicantPortalSummary in PortalPage.tsx.
type ApplicantPortalSummary struct {
	ID            string `json:"id"`
	Reference     string `json:"reference"`
	ApplicantName string `json:"applicantName"`
	StatusLabel   string `json:"statusLabel"`
}

// ApplicantTimelineEntry matches ApplicantTimelineEntry in PortalApplicationPage.tsx.
type ApplicantTimelineEntry struct {
	ID          string `json:"id"`
	OccurredAt  string `json:"occurredAt"`
	StatusLabel string `json:"statusLabel"`
	Summary     string `json:"summary"`
}

// ApplicantSharedNote matches ApplicantSharedNote in PortalApplicationPage.tsx.
type ApplicantSharedNote struct {
	ID       string `json:"id"`
	Body     string `json:"body"`
	SharedAt string `json:"sharedAt"`
}

// ApplicantOpenRequest matches ApplicantOpenRequest in PortalApplicationPage.tsx.
type ApplicantOpenRequest struct {
	ID          string  `json:"id"`
	Description string  `json:"description"`
	DueAt       *string `json:"dueAt"`
	AskedAt     string  `json:"askedAt"`
}

// ApplicantRecordedOutcome matches ApplicantRecordedOutcome in PortalApplicationPage.tsx.
type ApplicantRecordedOutcome struct {
	Outcome    string  `json:"outcome"`
	Label      string  `json:"label"`
	Rationale  *string `json:"rationale"`
	RecordedAt *string `json:"recordedAt"`
}

// ApplicantPortalView matches ApplicantPortalView in PortalApplicationPage.tsx.
// PRODUCT INVARIANT: reports only recorded human acts; never internal notes,
// votes, tallies, scores, ranks, or predictions.
type ApplicantPortalView struct {
	ID            string                    `json:"id"`
	Reference     string                    `json:"reference"`
	ApplicantName string                    `json:"applicantName"`
	Status        string                    `json:"status"`
	StatusLabel   string                    `json:"statusLabel"`
	Timeline      []ApplicantTimelineEntry  `json:"timeline"`
	SharedNotes   []ApplicantSharedNote     `json:"sharedNotes"`
	OpenRequests  []ApplicantOpenRequest    `json:"openRequests"`
	Outcome       *ApplicantRecordedOutcome `json:"outcome"`
	CanWithdraw   bool                      `json:"canWithdraw"`
}

const portalOwnerOrRepClause = `
	(
		a.applicant_user_id = $2
		OR a.applicant_user_id IN (
			SELECT ra.subject_user_id
			FROM representative_authorisations ra
			INNER JOIN consent_records cr ON cr.id = ra.consent_record_id
			WHERE ra.organisation_id = $1
			  AND ra.representative_user_id = $2
			  AND ra.status = 'active'
			  AND (ra.expires_at IS NULL OR ra.expires_at > now())
			  AND cr.organisation_id = $1
			  AND cr.status = 'granted'
			  AND cr.revoked_at IS NULL
			  AND (cr.expires_at IS NULL OR cr.expires_at > now())
		)
	)
`

func (h *Handler) handlePortalList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if !hasPerm(tc, permissions.PermApplicationReadOwn) {
		middleware.WriteJSON(w, http.StatusOK, map[string]any{
			"applications": nil,
		})
		return
	}

	scope, err := db.ScopeFromContext(ctx, h.deps.Pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	rows, err := scope.Query(ctx, `
		SELECT a.id, a.reference, a.applicant_name, a.status::text
		FROM applications a
		WHERE a.organisation_id = $1
		  AND a.deleted_at IS NULL
		  AND `+portalOwnerOrRepClause+`
		ORDER BY a.created_at DESC
	`, scope.OrgID, tc.UserID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer rows.Close()

	summaries := make([]ApplicantPortalSummary, 0)
	for rows.Next() {
		var id, ref, sealedName, status string
		if err := rows.Scan(&id, &ref, &sealedName, &status); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		name := sealedName
		if h.deps.Crypto != nil {
			opened, openErr := h.deps.Crypto.OpenField(ctx, scope.OrgID, "applications", "applicant_name", id, sealedName)
			if openErr != nil {
				middleware.WriteError(w, r, openErr)
				return
			}
			name = opened
		}
		summaries = append(summaries, ApplicantPortalSummary{
			ID:            id,
			Reference:     ref,
			ApplicantName: name,
			StatusLabel:   portalStatusLabel(status),
		})
	}
	if err := rows.Err(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"applications": summaries,
	})
}

func (h *Handler) handlePortalDetail(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if !hasPerm(tc, permissions.PermApplicationReadOwn) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	appID := chi.URLParam(r, "id")
	if !db.IsUUID(appID) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	scope, err := db.ScopeFromContext(ctx, h.deps.Pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	var id, ref, sealedName, status string
	err = scope.QueryRow(ctx, `
		SELECT a.id, a.reference, a.applicant_name, a.status::text
		FROM applications a
		WHERE a.organisation_id = $1
		  AND a.id = $3
		  AND a.deleted_at IS NULL
		  AND `+portalOwnerOrRepClause+`
		LIMIT 1
	`, scope.OrgID, tc.UserID, appID).Scan(&id, &ref, &sealedName, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		reason := "portal.not_applicant"
		_, _ = audit.RecordAudit(ctx, h.deps.Pool, audit.EventInput{
			Action:       "application.viewed",
			ResourceType: "application",
			ResourceID:   &appID,
			Result:       audit.ResultDenied,
			Reason:       &reason,
		})
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	applicantName := sealedName
	if h.deps.Crypto != nil {
		opened, openErr := h.deps.Crypto.OpenField(ctx, scope.OrgID, "applications", "applicant_name", id, sealedName)
		if openErr != nil {
			middleware.WriteError(w, r, openErr)
			return
		}
		applicantName = opened
	}

	// 1. Timeline (transition notes are intentionally omitted: never shared with applicant).
	histRows, err := scope.Query(ctx, `
		SELECT id, to_status::text, action, created_at
		FROM application_status_history
		WHERE organisation_id = $1 AND application_id = $2
		ORDER BY created_at ASC
	`, scope.OrgID, id)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	timeline := make([]ApplicantTimelineEntry, 0)
	for histRows.Next() {
		var hid, toStatus, action string
		var createdAt time.Time
		if err := histRows.Scan(&hid, &toStatus, &action, &createdAt); err != nil {
			histRows.Close()
			middleware.WriteError(w, r, err)
			return
		}
		summary := portalActionSummaries[action]
		if summary == "" {
			summary = "The organisation recorded a change"
		}
		timeline = append(timeline, ApplicantTimelineEntry{
			ID:          hid,
			OccurredAt:  formatTimeISO(createdAt),
			StatusLabel: portalStatusLabel(toStatus),
			Summary:     summary,
		})
	}
	histRows.Close()
	if err := histRows.Err(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	// 2. Shared notes ONLY (visibility = 'shared' AND deleted_at IS NULL — NEVER internal notes!).
	noteRows, err := scope.Query(ctx, `
		SELECT id, body, created_at
		FROM application_notes
		WHERE organisation_id = $1
		  AND application_id = $2
		  AND visibility = 'shared'
		  AND deleted_at IS NULL
		ORDER BY created_at ASC
	`, scope.OrgID, id)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	sharedNotes := make([]ApplicantSharedNote, 0)
	for noteRows.Next() {
		var nid, sealedBody string
		var createdAt time.Time
		if err := noteRows.Scan(&nid, &sealedBody, &createdAt); err != nil {
			noteRows.Close()
			middleware.WriteError(w, r, err)
			return
		}
		body := sealedBody
		if h.deps.Crypto != nil {
			opened, openErr := h.deps.Crypto.OpenField(ctx, scope.OrgID, "application_notes", "body", nid, sealedBody)
			if openErr != nil {
				noteRows.Close()
				middleware.WriteError(w, r, openErr)
				return
			}
			body = opened
		}
		sharedNotes = append(sharedNotes, ApplicantSharedNote{
			ID:       nid,
			Body:     body,
			SharedAt: formatTimeISO(createdAt),
		})
	}
	noteRows.Close()
	if err := noteRows.Err(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	// 3. Open evidence requests.
	reqRows, err := scope.Query(ctx, `
		SELECT id, description, due_at, created_at
		FROM evidence_requests
		WHERE organisation_id = $1
		  AND application_id = $2
		  AND status = 'open'
		ORDER BY created_at ASC
	`, scope.OrgID, id)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	openRequests := make([]ApplicantOpenRequest, 0)
	for reqRows.Next() {
		var rid, desc string
		var dueAt *time.Time
		var createdAt time.Time
		if err := reqRows.Scan(&rid, &desc, &dueAt, &createdAt); err != nil {
			reqRows.Close()
			middleware.WriteError(w, r, err)
			return
		}
		openRequests = append(openRequests, ApplicantOpenRequest{
			ID:          rid,
			Description: desc,
			DueAt:       formatOptTimeISO(dueAt),
			AskedAt:     formatTimeISO(createdAt),
		})
	}
	reqRows.Close()
	if err := reqRows.Err(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	// 4. Latest finalised human outcome ONLY (never votes, tallies, or drafts).
	var outcome *ApplicantRecordedOutcome
	var did string
	var finalOutcome, sealedRationale *string
	var finalisedAt *time.Time
	err = scope.QueryRow(ctx, `
		SELECT id, final_outcome::text, rationale, finalised_at
		FROM decisions
		WHERE organisation_id = $1
		  AND application_id = $2
		  AND status = 'finalised'
		  AND final_outcome IS NOT NULL
		  AND deleted_at IS NULL
		ORDER BY finalised_at DESC NULLS LAST, created_at DESC
		LIMIT 1
	`, scope.OrgID, id).Scan(&did, &finalOutcome, &sealedRationale, &finalisedAt)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, err)
		return
	}
	if err == nil && finalOutcome != nil {
		if lbl, ok := portalOutcomeLabels[*finalOutcome]; ok {
			var rationale *string
			if sealedRationale != nil {
				opened := *sealedRationale
				if h.deps.Crypto != nil {
					var openErr error
					opened, openErr = h.deps.Crypto.OpenField(ctx, scope.OrgID, "decisions", "rationale", did, *sealedRationale)
					if openErr != nil {
						middleware.WriteError(w, r, openErr)
						return
					}
				}
				trimmed := strings.TrimSpace(opened)
				if trimmed != "" {
					rationale = &trimmed
				}
			}
			outcome = &ApplicantRecordedOutcome{
				Outcome:    *finalOutcome,
				Label:      lbl,
				Rationale:  rationale,
				RecordedAt: formatOptTimeISO(finalisedAt),
			}
		}
	}

	_, _ = audit.RecordAudit(ctx, h.deps.Pool, audit.EventInput{
		Action:       "application.viewed",
		ResourceType: "application",
		ResourceID:   &id,
		Result:       audit.ResultSuccess,
	})

	resolvedStatus := status
	if _, ok := portalStatusLabels[resolvedStatus]; !ok {
		resolvedStatus = "draft"
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"application": ApplicantPortalView{
			ID:            id,
			Reference:     ref,
			ApplicantName: applicantName,
			Status:        resolvedStatus,
			StatusLabel:   portalStatusLabel(status),
			Timeline:      timeline,
			SharedNotes:   sharedNotes,
			OpenRequests:  openRequests,
			Outcome:       outcome,
			CanWithdraw:   portalCanWithdraw(status),
		},
	})
}

type operatorGrantItem struct {
	ID               string  `json:"id"`
	OrganisationID   string  `json:"organisationId"`
	Status           string  `json:"status"`
	SupportCaseRef   string  `json:"supportCaseRef"`
	Purpose          string  `json:"purpose"`
	Scope            string  `json:"scope"`
	ExpiresAt        *string `json:"expiresAt"`
	ReviewDueAt      *string `json:"reviewDueAt"`
	TenantNotifiedAt *string `json:"tenantNotifiedAt"`
}

func (h *Handler) handleOperatorBreakGlass(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sess, err := h.requireSession(ctx, r)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if h.deps.Governance == nil {
		middleware.WriteJSON(w, http.StatusOK, map[string]any{"items": []operatorGrantItem{}})
		return
	}

	rows, err := h.deps.Governance.ListOwnBreakGlassRequests(ctx, sess.UserID)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	items := make([]operatorGrantItem, 0, len(rows))
	for _, row := range rows {
		items = append(items, operatorGrantItem{
			ID:               row.ID,
			OrganisationID:   row.OrganisationID,
			Status:           row.Status,
			SupportCaseRef:   row.SupportCaseRef,
			Purpose:          row.Purpose,
			Scope:            row.Scope,
			ExpiresAt:        formatOptTimeISO(row.ExpiresAt),
			ReviewDueAt:      formatOptTimeISO(row.ReviewDueAt),
			TenantNotifiedAt: formatOptTimeISO(row.TenantNotifiedAt),
		})
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) handleOperatorFeatureFlags(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if h.deps.Governance == nil {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	snap, err := h.deps.Governance.ListOperatorFeatureFlags(ctx, r.URL.Query().Get("q"))
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, snap)
}
