package governance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/pdf"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
)

const (
	RightsResponseTargetDays = 30
	RightsDueSoonDays        = 7
	rightsPageSize           = 200

	rightsAnonymisedPlaceholder      = "[ANONYMISED]"
	rightsDeceasedRelativeRedacted   = "[Name withheld — deceased relative]"
	rightsDefaultDeceasedNameWarning = "This record names someone who has passed. Some communities ask that a name not be shown without warning. Show it only if you are prepared to see it."
)

var (
	validRightsRequestTypes = map[string]bool{
		"access":             true,
		"correction":         true,
		"erasure":            true,
		"complaint":          true,
		"consent_withdrawal": true,
	}
	validRightsRequestStatuses = map[string]bool{
		"received":    true,
		"in_progress": true,
		"completed":   true,
		"refused":     true,
		"withdrawn":   true,
	}
	validRefusalReasons = map[string]bool{
		"requester_not_confirmed": true,
		"information_not_held":    true,
		"privacy_of_others":       true,
		"safety_risk":             true,
		"law_prevents":            true,
		"legal_proceedings":       true,
		"information_correct":     true,
		"already_answered":        true,
		"other":                   true,
	}
	validExtensionReasons = map[string]bool{
		"awaiting_person":   true,
		"large_search":      true,
		"consulting_others": true,
		"cultural_protocol": true,
		"other":             true,
	}
	rightsNextStatuses = map[string][]string{
		"received":    {"in_progress"},
		"in_progress": {"completed", "refused", "withdrawn"},
		"completed":   {},
		"refused":     {},
		"withdrawn":   {},
	}
)

// RightsDueState describes whether an open rights request is overdue, due soon, or on track.
type RightsDueState struct {
	Kind string `json:"kind"`
	Days *int   `json:"days,omitempty"`
}

// RightsRequestListItem is one row of GET /api/rights-requests.
type RightsRequestListItem struct {
	ID                   string         `json:"id"`
	RequestType          string         `json:"requestType"`
	Status               string         `json:"status"`
	ReceivedOn           string         `json:"receivedOn"`
	DueOn                string         `json:"dueOn"`
	Due                  RightsDueState `json:"due"`
	ApplicationID        *string        `json:"applicationId"`
	ApplicationReference *string        `json:"applicationReference"`
	ClientID             *string        `json:"clientId"`
	ClientName           *string        `json:"clientName"`
	RequesterName        *string        `json:"requesterName"`
}

// RightsRequestDetail is the full view returned by GET /api/rights-requests/{id} and mutations.
type RightsRequestDetail struct {
	RightsRequestListItem
	Version          string   `json:"version"`
	NextStatuses     []string `json:"nextStatuses"`
	OriginalDueOn    string   `json:"originalDueOn"`
	RequesterContact *string  `json:"requesterContact"`
	Notes            *string  `json:"notes"`
	ExtensionReason  *string  `json:"extensionReason"`
	ExtensionNote    *string  `json:"extensionNote"`
	RefusalReason    *string  `json:"refusalReason"`
	OutcomeNote      *string  `json:"outcomeNote"`
	ClosedAt         *string  `json:"closedAt"`
	ClosedByUserID   *string  `json:"closedByUserId,omitempty"`
}

// ErasureResult summarises PII anonymisation performed for an erasure rights request.
type ErasureResult struct {
	RightsRequestID         string    `json:"rightsRequestId"`
	ApplicationID           string    `json:"applicationId"`
	AnonymisedAt            time.Time `json:"anonymisedAt"`
	EvidenceAnonymised      int64     `json:"evidenceAnonymised"`
	FormResponsesAnonymised int64     `json:"formResponsesAnonymised"`
	FamilyLinksAnonymised   int64     `json:"familyLinksAnonymised"`
}

// RightsRequestRegister is the response for GET /api/rights-requests.
type RightsRequestRegister struct {
	Items     []RightsRequestListItem `json:"items"`
	Truncated bool                    `json:"truncated"`
}

// RightsRequestFilters holds query filters for GET /api/rights-requests.
type RightsRequestFilters struct {
	Type   string
	Status string
	Due    string
}

func isCalendarDate(s string) bool {
	if len(s) != 10 {
		return false
	}
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return false
	}
	return t.Format("2006-01-02") == s
}

func addCalendarDays(s string, days int) string {
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return s
	}
	return t.UTC().AddDate(0, 0, days).Format("2006-01-02")
}

func calendarDaysBetween(from, to string) int {
	a, err1 := time.Parse("2006-01-02", from)
	b, err2 := time.Parse("2006-01-02", to)
	if err1 != nil || err2 != nil {
		return 0
	}
	return int((b.Unix() - a.Unix()) / 86400)
}

func (h *Handler) todayCalendarDate() string {
	return h.now().In(sydneyLocation()).Format("2006-01-02")
}

func isOpenRightsStatus(status string) bool {
	return status == "received" || status == "in_progress"
}

func computeRightsDueState(status, dueOn, today string) RightsDueState {
	if !isOpenRightsStatus(status) {
		return RightsDueState{Kind: "closed"}
	}
	days := calendarDaysBetween(today, dueOn)
	if days < 0 {
		overdue := -days
		return RightsDueState{Kind: "overdue", Days: &overdue}
	}
	kind := "on_track"
	if days <= RightsDueSoonDays {
		kind = "due_soon"
	}
	return RightsDueState{Kind: kind, Days: &days}
}

func requireRightsRegisterAccess(tc *db.TenantContext) error {
	if err := requireAnyPerm(tc, permissions.PermReportExport, permissions.PermCorrespondenceSend); err != nil {
		return err
	}
	return requireAnyPerm(tc, permissions.PermApplicationReadAny, permissions.PermApplicationReadAssigned)
}

func rightsVisibleSQL(tc *db.TenantContext, arg func(any) string) string {
	var userParam string
	getUserParam := func() string {
		if userParam == "" {
			userParam = arg(tc.UserID)
		}
		return userParam
	}

	var casePred string
	if hasPerm(tc, permissions.PermApplicationReadAny) {
		casePred = "rr.application_id IS NOT NULL"
	} else {
		u := getUserParam()
		ownClause := ""
		if hasPerm(tc, permissions.PermApplicationReadOwn) {
			ownClause = fmt.Sprintf(" OR a.applicant_user_id = %s", u)
		}
		casePred = fmt.Sprintf(`EXISTS (
			SELECT 1 FROM applications a
			WHERE a.organisation_id = rr.organisation_id
			  AND a.id = rr.application_id
			  AND a.deleted_at IS NULL
			  AND (
			    a.current_assignee_user_id = %s
			    OR EXISTS (
			      SELECT 1 FROM application_assignments aa
			      WHERE aa.organisation_id = a.organisation_id
			        AND aa.application_id = a.id
			        AND aa.assignee_user_id = %s
			        AND aa.status = 'active'
			    )
			    OR EXISTS (
			      SELECT 1 FROM clients c
			      WHERE c.organisation_id = a.organisation_id
			        AND c.id = a.client_id
			        AND c.deleted_at IS NULL
			        AND EXISTS (
			          SELECT 1 FROM team_memberships tm
			          WHERE tm.organisation_id = c.organisation_id
			            AND tm.team_id = c.assigned_team_id
			            AND tm.user_id = %s
			        )
			    )%s
			  )
		)`, u, u, u, ownClause)
	}

	var clientPred string
	if hasPerm(tc, permissions.PermClientReadAny) {
		clientPred = "(rr.application_id IS NULL AND rr.client_id IS NOT NULL)"
	} else if hasPerm(tc, permissions.PermClientReadAssigned) {
		u := getUserParam()
		clientPred = fmt.Sprintf(`(rr.application_id IS NULL AND EXISTS (
			SELECT 1 FROM clients c
			WHERE c.organisation_id = rr.organisation_id
			  AND c.id = rr.client_id
			  AND c.deleted_at IS NULL
			  AND (
			    c.linked_user_id = %s
			    OR EXISTS (
			      SELECT 1 FROM team_memberships tm
			      WHERE tm.organisation_id = c.organisation_id
			        AND tm.team_id = c.assigned_team_id
			        AND tm.user_id = %s
			    )
			  )
		))`, u, u)
	}

	unlinkedPred := "(rr.application_id IS NULL AND rr.client_id IS NULL)"
	if !hasPerm(tc, permissions.PermApplicationReadAny) {
		unlinkedPred = fmt.Sprintf("(rr.application_id IS NULL AND rr.client_id IS NULL AND rr.recorded_by_user_id = %s)", getUserParam())
	}

	parts := []string{casePred}
	if clientPred != "" {
		parts = append(parts, clientPred)
	}
	parts = append(parts, unlinkedPred)
	return "(" + strings.Join(parts, " OR ") + ")"
}

type loadedRightsRow struct {
	id               string
	organisationID   string
	requestType      string
	status           string
	applicationID    *string
	clientID         *string
	requesterName    *string
	requesterContact *string
	notes            *string
	receivedOn       string
	dueOn            string
	originalDueOn    string
	extensionReason  *string
	extensionNote    *string
	refusalReason    *string
	outcomeNote      *string
	closedAt         *time.Time
	closedByUserID   *string
	versionText      string
	appReference     *string
	clientName       *string
}

func (h *Handler) loadVisibleRightsRequest(ctx context.Context, tc *db.TenantContext, scope *db.TenantScope, id string) (*loadedRightsRow, error) {
	if !db.IsUUID(id) {
		return nil, db.ErrForbidden()
	}
	args := []any{scope.OrgID, id}
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	vis := rightsVisibleSQL(tc, arg)
	var (
		r      loadedRightsRow
		recDt  time.Time
		dueDt  time.Time
		origDt time.Time
	)
	err := scope.QueryRow(ctx, `
		SELECT rr.id, rr.organisation_id, rr.request_type, rr.status,
		       rr.application_id, rr.client_id, rr.requester_name, rr.requester_contact,
		       rr.notes, rr.received_on, rr.due_on, rr.original_due_on,
		       rr.extension_reason, rr.extension_note, rr.refusal_reason, rr.outcome_note,
		       rr.closed_at, rr.closed_by_user_id, rr.version::text, a.reference, c.display_name
		FROM rights_requests rr
		LEFT JOIN applications a ON a.id = rr.application_id AND a.organisation_id = rr.organisation_id AND a.deleted_at IS NULL
		LEFT JOIN clients c ON c.id = rr.client_id AND c.organisation_id = rr.organisation_id AND c.deleted_at IS NULL
		WHERE rr.organisation_id = $1 AND rr.id = $2 AND `+vis+`
		LIMIT 1
	`, args...).Scan(
		&r.id, &r.organisationID, &r.requestType, &r.status,
		&r.applicationID, &r.clientID, &r.requesterName, &r.requesterContact,
		&r.notes, &recDt, &dueDt, &origDt,
		&r.extensionReason, &r.extensionNote, &r.refusalReason, &r.outcomeNote,
		&r.closedAt, &r.closedByUserID, &r.versionText, &r.appReference, &r.clientName,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrForbidden()
	}
	if err != nil {
		return nil, err
	}
	r.receivedOn = recDt.Format("2006-01-02")
	r.dueOn = dueDt.Format("2006-01-02")
	r.originalDueOn = origDt.Format("2006-01-02")
	return &r, nil
}

func (h *Handler) toRightsDetail(ctx context.Context, tc *db.TenantContext, r *loadedRightsRow) (RightsRequestDetail, error) {
	if h.crypto != nil {
		var err error
		if r.requesterName, err = h.crypto.OpenOptionalField(ctx, r.organisationID, "rights_requests", "requester_name", r.id, r.requesterName); err != nil {
			return RightsRequestDetail{}, err
		}
		if r.requesterContact, err = h.crypto.OpenOptionalField(ctx, r.organisationID, "rights_requests", "requester_contact", r.id, r.requesterContact); err != nil {
			return RightsRequestDetail{}, err
		}
		if r.notes, err = h.crypto.OpenOptionalField(ctx, r.organisationID, "rights_requests", "notes", r.id, r.notes); err != nil {
			return RightsRequestDetail{}, err
		}
		if r.extensionNote, err = h.crypto.OpenOptionalField(ctx, r.organisationID, "rights_requests", "extension_note", r.id, r.extensionNote); err != nil {
			return RightsRequestDetail{}, err
		}
		if r.outcomeNote, err = h.crypto.OpenOptionalField(ctx, r.organisationID, "rights_requests", "outcome_note", r.id, r.outcomeNote); err != nil {
			return RightsRequestDetail{}, err
		}
	}

	mayNameClient := r.applicationID == nil || hasPerm(tc, permissions.PermClientReadAny)
	var clientName *string
	if mayNameClient {
		clientName = r.clientName
	}
	var closedAtISO *string
	if r.closedAt != nil {
		s := audit.ToISOTimestamp(*r.closedAt)
		closedAtISO = &s
	}
	next := rightsNextStatuses[r.status]
	if next == nil {
		next = []string{}
	}
	return RightsRequestDetail{
		RightsRequestListItem: RightsRequestListItem{
			ID:                   r.id,
			RequestType:          r.requestType,
			Status:               r.status,
			ReceivedOn:           r.receivedOn,
			DueOn:                r.dueOn,
			Due:                  computeRightsDueState(r.status, r.dueOn, h.todayCalendarDate()),
			ApplicationID:        r.applicationID,
			ApplicationReference: r.appReference,
			ClientID:             r.clientID,
			ClientName:           clientName,
			RequesterName:        r.requesterName,
		},
		Version:          r.versionText,
		NextStatuses:     next,
		OriginalDueOn:    r.originalDueOn,
		RequesterContact: r.requesterContact,
		Notes:            r.notes,
		ExtensionReason:  r.extensionReason,
		ExtensionNote:    r.extensionNote,
		RefusalReason:    r.refusalReason,
		OutcomeNote:      r.outcomeNote,
		ClosedAt:         closedAtISO,
		ClosedByUserID:   r.closedByUserID,
	}, nil
}

// ListRightsRequests lists visible rights requests with optional filters.
func (h *Handler) ListRightsRequests(ctx context.Context, f RightsRequestFilters) (RightsRequestRegister, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return RightsRequestRegister{}, err
	}
	if err := requireRightsRegisterAccess(tc); err != nil {
		return RightsRequestRegister{}, err
	}
	if f.Type != "" && !validRightsRequestTypes[f.Type] {
		return RightsRequestRegister{}, db.ErrValidation()
	}
	if f.Status != "" && f.Status != "open" && !validRightsRequestStatuses[f.Status] {
		return RightsRequestRegister{}, db.ErrValidation()
	}
	if f.Due != "" && f.Due != "overdue" && f.Due != "due_soon" {
		return RightsRequestRegister{}, db.ErrValidation()
	}

	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		return RightsRequestRegister{}, err
	}
	today := h.todayCalendarDate()
	args := []any{scope.OrgID}
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	clauses := []string{"rr.organisation_id = $1", rightsVisibleSQL(tc, arg)}
	if f.Type != "" {
		clauses = append(clauses, "rr.request_type = "+arg(f.Type))
	}
	if f.Status == "open" {
		clauses = append(clauses, "rr.status IN ('received', 'in_progress')")
	} else if f.Status != "" {
		clauses = append(clauses, "rr.status = "+arg(f.Status))
	}
	if f.Due == "overdue" {
		clauses = append(clauses, "rr.status IN ('received', 'in_progress') AND rr.due_on < "+arg(today)+"::date")
	} else if f.Due == "due_soon" {
		clauses = append(clauses, fmt.Sprintf("rr.status IN ('received', 'in_progress') AND rr.due_on >= %s::date AND rr.due_on <= %s::date", arg(today), arg(addCalendarDays(today, RightsDueSoonDays))))
	}

	rows, err := scope.Query(ctx, `
		SELECT rr.id, rr.request_type, rr.status, rr.received_on, rr.due_on,
		       rr.application_id, rr.client_id, rr.requester_name, a.reference, c.display_name
		FROM rights_requests rr
		LEFT JOIN applications a ON a.id = rr.application_id AND a.organisation_id = rr.organisation_id AND a.deleted_at IS NULL
		LEFT JOIN clients c ON c.id = rr.client_id AND c.organisation_id = rr.organisation_id AND c.deleted_at IS NULL
		WHERE `+strings.Join(clauses, " AND ")+`
		ORDER BY (rr.status IN ('received', 'in_progress')) DESC,
		         CASE WHEN rr.status IN ('received', 'in_progress') THEN rr.due_on END ASC,
		         rr.closed_at DESC NULLS LAST,
		         rr.id ASC
		LIMIT `+fmt.Sprintf("%d", rightsPageSize+1), args...)
	if err != nil {
		return RightsRequestRegister{}, err
	}
	defer rows.Close()

	items := make([]RightsRequestListItem, 0)
	truncated := false
	for rows.Next() {
		if len(items) == rightsPageSize {
			truncated = true
			break
		}
		var (
			item        RightsRequestListItem
			recDt       time.Time
			dueDt       time.Time
			rawClientNm *string
		)
		if err := rows.Scan(
			&item.ID, &item.RequestType, &item.Status, &recDt, &dueDt,
			&item.ApplicationID, &item.ClientID, &item.RequesterName, &item.ApplicationReference, &rawClientNm,
		); err != nil {
			return RightsRequestRegister{}, err
		}
		item.ReceivedOn = recDt.Format("2006-01-02")
		item.DueOn = dueDt.Format("2006-01-02")
		item.Due = computeRightsDueState(item.Status, item.DueOn, today)
		if item.ApplicationID == nil || hasPerm(tc, permissions.PermClientReadAny) {
			item.ClientName = rawClientNm
		}
		if h.crypto != nil && item.RequesterName != nil {
			opened, err := h.crypto.OpenOptionalField(ctx, scope.OrgID, "rights_requests", "requester_name", item.ID, item.RequesterName)
			if err != nil {
				return RightsRequestRegister{}, err
			}
			item.RequesterName = opened
		}
		items = append(items, item)
	}
	return RightsRequestRegister{Items: items, Truncated: truncated}, rows.Err()
}

// GetRightsRequest loads one visible rights request in full detail.
func (h *Handler) GetRightsRequest(ctx context.Context, id string) (RightsRequestDetail, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return RightsRequestDetail{}, err
	}
	if err := requireRightsRegisterAccess(tc); err != nil {
		return RightsRequestDetail{}, err
	}
	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		return RightsRequestDetail{}, err
	}
	loaded, err := h.loadVisibleRightsRequest(ctx, tc, scope, id)
	if err != nil {
		return RightsRequestDetail{}, err
	}
	return h.toRightsDetail(ctx, tc, loaded)
}

// CountRightsRequestsDue returns dashboard overdue and due-soon counts for pagedata.
func (h *Handler) CountRightsRequestsDue(ctx context.Context) (overdue, dueSoon int, err error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return 0, 0, err
	}
	if requireRightsRegisterAccess(tc) != nil {
		return 0, 0, nil
	}
	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		return 0, 0, err
	}
	today := h.todayCalendarDate()
	args1 := []any{scope.OrgID}
	arg1 := func(v any) string {
		args1 = append(args1, v)
		return fmt.Sprintf("$%d", len(args1))
	}
	vis1 := rightsVisibleSQL(tc, arg1)
	pToday1 := arg1(today)
	if err = scope.QueryRow(ctx, `
		SELECT count(*) FROM rights_requests rr
		WHERE rr.organisation_id = $1 AND `+vis1+`
		  AND rr.status IN ('received', 'in_progress') AND rr.due_on < `+pToday1+`::date
	`, args1...).Scan(&overdue); err != nil {
		return 0, 0, err
	}
	args2 := []any{scope.OrgID}
	arg2 := func(v any) string {
		args2 = append(args2, v)
		return fmt.Sprintf("$%d", len(args2))
	}
	vis2 := rightsVisibleSQL(tc, arg2)
	pToday2 := arg2(today)
	pSoon := arg2(addCalendarDays(today, RightsDueSoonDays))
	if err = scope.QueryRow(ctx, `
		SELECT count(*) FROM rights_requests rr
		WHERE rr.organisation_id = $1 AND `+vis2+`
		  AND rr.status IN ('received', 'in_progress')
		  AND rr.due_on >= `+pToday2+`::date AND rr.due_on <= `+pSoon+`::date
	`, args2...).Scan(&dueSoon); err != nil {
		return 0, 0, err
	}
	return overdue, dueSoon, nil
}

// ListRightsRequestClients returns clients the caller may link a rights request to.
func (h *Handler) ListRightsRequestClients(ctx context.Context) ([]ClientOption, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireRightsRegisterAccess(tc); err != nil {
		return nil, err
	}
	if !hasAnyPerm(tc, permissions.PermClientReadAny, permissions.PermClientReadAssigned) {
		return []ClientOption{}, nil
	}
	return h.ListClientOptions(ctx)
}

func (h *Handler) handleListRightsRequests(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	reg, err := h.ListRightsRequests(r.Context(), RightsRequestFilters{
		Type:   q.Get("type"),
		Status: q.Get("status"),
		Due:    q.Get("due"),
	})
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, reg)
}

func (h *Handler) handleGetRightsRequest(w http.ResponseWriter, r *http.Request) {
	detail, err := h.GetRightsRequest(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"rightsRequest": detail})
}

func (h *Handler) resolveReadableAppForRights(ctx context.Context, tc *db.TenantContext, scope *db.TenantScope, appID, appRef *string) (*string, error) {
	var targetID string
	if appRef != nil && *appRef != "" {
		if h.crypto != nil {
			bidxKey, err := h.crypto.BlindIndexKey(ctx, scope.OrgID)
			if err != nil {
				return nil, err
			}
			defer crypto.ZeroBytes(bidxKey)
			mac := crypto.BlindIndex(bidxKey, *appRef)
			err = scope.QueryRow(ctx, `
				SELECT id FROM applications
				WHERE organisation_id = $1 AND (reference_bidx = $2 OR reference = $3) AND deleted_at IS NULL
				LIMIT 1
			`, scope.OrgID, mac, *appRef).Scan(&targetID)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, db.ErrForbidden()
			}
			if err != nil {
				return nil, err
			}
		} else {
			err := scope.QueryRow(ctx, `
				SELECT id FROM applications
				WHERE organisation_id = $1 AND reference = $2 AND deleted_at IS NULL
				LIMIT 1
			`, scope.OrgID, *appRef).Scan(&targetID)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, db.ErrForbidden()
			}
			if err != nil {
				return nil, err
			}
		}
	} else if appID != nil && *appID != "" {
		targetID = *appID
	} else {
		return nil, nil
	}

	var readable bool
	if hasPerm(tc, permissions.PermApplicationReadAny) {
		err := scope.QueryRow(ctx, `
			SELECT EXISTS(SELECT 1 FROM applications WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL)
		`, scope.OrgID, targetID).Scan(&readable)
		if err != nil {
			return nil, err
		}
	} else {
		err := scope.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM applications a
				WHERE a.organisation_id = $1 AND a.id = $2 AND a.deleted_at IS NULL
				  AND (
				    a.current_assignee_user_id = $3
				    OR EXISTS (SELECT 1 FROM application_assignments aa WHERE aa.organisation_id = a.organisation_id AND aa.application_id = a.id AND aa.assignee_user_id = $3 AND aa.status = 'active')
				    OR EXISTS (SELECT 1 FROM clients c INNER JOIN team_memberships tm ON tm.organisation_id = c.organisation_id AND tm.team_id = c.assigned_team_id WHERE c.organisation_id = a.organisation_id AND c.id = a.client_id AND c.deleted_at IS NULL AND tm.user_id = $3)
				  )
			)
		`, scope.OrgID, targetID, tc.UserID).Scan(&readable)
		if err != nil {
			return nil, err
		}
	}
	if !readable {
		return nil, db.ErrForbidden()
	}
	return &targetID, nil
}

func (h *Handler) assertReadableClientForRights(ctx context.Context, tc *db.TenantContext, scope *db.TenantScope, clientID string) error {
	if !hasAnyPerm(tc, permissions.PermClientReadAny, permissions.PermClientReadAssigned) {
		return db.ErrForbidden()
	}
	var ok bool
	var err error
	if hasPerm(tc, permissions.PermClientReadAny) {
		err = scope.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM clients WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL)`, scope.OrgID, clientID).Scan(&ok)
	} else {
		err = scope.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM clients c
				WHERE c.organisation_id = $1 AND c.id = $2 AND c.deleted_at IS NULL
				  AND (c.linked_user_id = $3 OR EXISTS (SELECT 1 FROM team_memberships tm WHERE tm.organisation_id = c.organisation_id AND tm.team_id = c.assigned_team_id AND tm.user_id = $3))
			)
		`, scope.OrgID, clientID, tc.UserID).Scan(&ok)
	}
	if err != nil {
		return err
	}
	if !ok {
		return db.ErrForbidden()
	}
	return nil
}

func (h *Handler) handleCreateRightsRequest(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := requireRightsRegisterAccess(tc); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	var body struct {
		RequestType          string  `json:"requestType"`
		ReceivedOn           string  `json:"receivedOn"`
		ApplicationID        *string `json:"applicationId"`
		ApplicationReference *string `json:"applicationReference"`
		ClientID             *string `json:"clientId"`
		RequesterName        *string `json:"requesterName"`
		RequesterContact     *string `json:"requesterContact"`
		Notes                *string `json:"notes"`
	}
	if err := decodeStrictJSON(r, &body); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if !validRightsRequestTypes[body.RequestType] || !isCalendarDate(body.ReceivedOn) || body.ReceivedOn > h.todayCalendarDate() {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	if body.ApplicationID != nil && !db.IsUUID(*body.ApplicationID) {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	if body.ClientID != nil && !db.IsUUID(*body.ClientID) {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	if body.ApplicationReference != nil {
		s := strings.TrimSpace(*body.ApplicationReference)
		if s == "" || utf8.RuneCountInString(s) > 120 {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		body.ApplicationReference = &s
	}
	if body.ApplicationID != nil && *body.ApplicationID != "" && body.ApplicationReference != nil {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	var reqName, reqContact, notes *string
	if body.RequesterName != nil {
		s := strings.TrimSpace(*body.RequesterName)
		if s == "" || utf8.RuneCountInString(s) > 200 {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		reqName = &s
	}
	if body.RequesterContact != nil {
		s := strings.TrimSpace(*body.RequesterContact)
		if s == "" || utf8.RuneCountInString(s) > 500 {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		reqContact = &s
	}
	if body.Notes != nil {
		s := strings.TrimSpace(*body.Notes)
		if s == "" || utf8.RuneCountInString(s) > 2000 {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		notes = &s
	}

	linked := (body.ApplicationID != nil && *body.ApplicationID != "") ||
		body.ApplicationReference != nil ||
		(body.ClientID != nil && *body.ClientID != "")
	if (!linked && reqName == nil) || (linked && reqName != nil) {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}

	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := scope.AssertWritable(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	appID, err := h.resolveReadableAppForRights(ctx, tc, scope, body.ApplicationID, body.ApplicationReference)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	var clientID *string
	if body.ClientID != nil && *body.ClientID != "" {
		if err := h.assertReadableClientForRights(ctx, tc, scope, *body.ClientID); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		clientID = body.ClientID
	}

	id := db.NewUUIDv7()
	dueOn := addCalendarDays(body.ReceivedOn, RightsResponseTargetDays)
	sealedName, sealedContact, sealedNotes := reqName, reqContact, notes
	if h.crypto != nil {
		if sealedName, err = h.crypto.SealOptionalField(ctx, scope.OrgID, "rights_requests", "requester_name", id, reqName); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		if sealedContact, err = h.crypto.SealOptionalField(ctx, scope.OrgID, "rights_requests", "requester_contact", id, reqContact); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		if sealedNotes, err = h.crypto.SealOptionalField(ctx, scope.OrgID, "rights_requests", "notes", id, notes); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockAgainstDisposal(ctx, tx, scope.OrgID); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if appID != nil {
		var live bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM applications WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL)`, scope.OrgID, *appID).Scan(&live); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		if !live {
			middleware.WriteError(w, r, db.ErrForbidden())
			return
		}
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO rights_requests (
			id, organisation_id, request_type, status, application_id, client_id,
			requester_name, requester_contact, notes, received_on, due_on, original_due_on,
			recorded_by_user_id
		) VALUES ($1, $2, $3, 'received', $4, $5, $6, $7, $8, $9::date, $10::date, $10::date, $11)
	`, id, scope.OrgID, body.RequestType, appID, clientID,
		sealedName, sealedContact, sealedNotes, body.ReceivedOn, dueOn, tc.UserID); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "rights_request.recorded",
		ResourceType: "rights_request",
		ResourceID:   &id,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data: map[string]any{
				"requestType":   body.RequestType,
				"receivedOn":    body.ReceivedOn,
				"dueOn":         dueOn,
				"applicationId": appID,
				"clientId":      clientID,
			},
			Allow: []string{"requestType", "receivedOn", "dueOn", "applicationId", "clientId"},
		},
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	loaded, err := h.loadVisibleRightsRequest(ctx, tc, scope, id)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	detail, err := h.toRightsDetail(ctx, tc, loaded)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusCreated, map[string]any{"rightsRequest": detail})
}

func (h *Handler) handleExtendRightsRequest(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := requireRightsRegisterAccess(tc); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	id := chi.URLParam(r, "id")
	var body struct {
		Version string  `json:"version"`
		DueOn   string  `json:"dueOn"`
		Reason  string  `json:"reason"`
		Note    *string `json:"note"`
	}
	if err := decodeStrictJSON(r, &body); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if body.Version == "" || len(body.Version) > 64 || !isCalendarDate(body.DueOn) || !validExtensionReasons[body.Reason] {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	var note *string
	if body.Note != nil {
		s := strings.TrimSpace(*body.Note)
		if s == "" || utf8.RuneCountInString(s) > 2000 {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		note = &s
	}
	if body.Reason == "other" && note == nil {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}

	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := scope.AssertWritable(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	loaded, err := h.loadVisibleRightsRequest(ctx, tc, scope, id)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if loaded.versionText != body.Version {
		middleware.WriteError(w, r, db.ErrConcurrencyConflict())
		return
	}
	if !isOpenRightsStatus(loaded.status) {
		middleware.WriteError(w, r, db.NewAppError(409, "INVALID_TRANSITION", "Invalid transition"))
		return
	}
	if body.DueOn <= loaded.dueOn || body.DueOn < h.todayCalendarDate() {
		middleware.WriteError(w, r, db.NewAppError(400, "DUE_DATE_NOT_LATER", "Choose a date after the current due date that has not already passed."))
		return
	}

	sealedNote := note
	if h.crypto != nil && note != nil {
		sealedNote, err = h.crypto.SealOptionalField(ctx, scope.OrgID, "rights_requests", "extension_note", id, note)
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, `
		UPDATE rights_requests
		SET due_on = $1::date, extension_reason = $2, extension_note = $3,
		    version = GREATEST(clock_timestamp(), version + interval '1 microsecond'), updated_at = now()
		WHERE organisation_id = $4 AND id = $5 AND status = $6 AND version = $7::timestamptz
	`, body.DueOn, body.Reason, sealedNote, scope.OrgID, id, loaded.status, loaded.versionText)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		middleware.WriteError(w, r, db.ErrConcurrencyConflict())
		return
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "rights_request.extended",
		ResourceType: "rights_request",
		ResourceID:   &id,
		Result:       audit.ResultSuccess,
		Before:       &audit.MetaInput{Data: map[string]any{"dueOn": loaded.dueOn}, Allow: []string{"dueOn"}},
		After:        &audit.MetaInput{Data: map[string]any{"dueOn": body.DueOn, "extensionReason": body.Reason}, Allow: []string{"dueOn", "extensionReason"}},
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	reloaded, err := h.loadVisibleRightsRequest(ctx, tc, scope, id)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	detail, err := h.toRightsDetail(ctx, tc, reloaded)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"rightsRequest": detail})
}

func (h *Handler) handleTransitionRightsRequest(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := requireRightsRegisterAccess(tc); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	id := chi.URLParam(r, "id")
	var raw map[string]json.RawMessage
	if err := decodeJSON(r, &raw); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	for k := range raw {
		if k != "version" && k != "to" && k != "note" && k != "refusalReason" {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
	}
	var version, to string
	if b, ok := raw["version"]; !ok || json.Unmarshal(b, &version) != nil || version == "" || len(version) > 64 {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	if b, ok := raw["to"]; !ok || json.Unmarshal(b, &to) != nil {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	if to != "in_progress" && to != "completed" && to != "refused" && to != "withdrawn" {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	if to == "in_progress" {
		if _, hasNote := raw["note"]; hasNote {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		if _, hasRef := raw["refusalReason"]; hasRef {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
	}
	if to != "refused" {
		if _, hasRef := raw["refusalReason"]; hasRef {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
	}

	var refusalReason *string
	if to == "refused" {
		var rr string
		if b, ok := raw["refusalReason"]; !ok || json.Unmarshal(b, &rr) != nil || !validRefusalReasons[rr] {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		refusalReason = &rr
	}
	var note *string
	if b, ok := raw["note"]; ok {
		var n string
		if err := json.Unmarshal(b, &n); err != nil {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		n = strings.TrimSpace(n)
		if n == "" || utf8.RuneCountInString(n) > 2000 {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		note = &n
	}
	if to == "refused" && refusalReason != nil && *refusalReason == "other" && note == nil {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}

	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := scope.AssertWritable(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	loaded, err := h.loadVisibleRightsRequest(ctx, tc, scope, id)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if loaded.versionText != version {
		middleware.WriteError(w, r, db.ErrConcurrencyConflict())
		return
	}
	allowed := false
	for _, next := range rightsNextStatuses[loaded.status] {
		if next == to {
			allowed = true
			break
		}
	}
	if !allowed {
		middleware.WriteError(w, r, db.NewAppError(409, "INVALID_TRANSITION", "Invalid transition"))
		return
	}

	outcomeNote := loaded.outcomeNote
	if note != nil {
		if h.crypto != nil {
			outcomeNote, err = h.crypto.SealOptionalField(ctx, scope.OrgID, "rights_requests", "outcome_note", id, note)
			if err != nil {
				middleware.WriteError(w, r, err)
				return
			}
		} else {
			outcomeNote = note
		}
	}
	var closedAt *time.Time
	var closedBy *string
	if !isOpenRightsStatus(to) {
		now := h.now()
		closedAt = &now
		u := tc.UserID
		closedBy = &u
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, `
		UPDATE rights_requests
		SET status = $1, refusal_reason = $2, outcome_note = COALESCE($3, outcome_note),
		    closed_at = COALESCE($4, closed_at), closed_by_user_id = COALESCE($5, closed_by_user_id),
		    version = GREATEST(clock_timestamp(), version + interval '1 microsecond'), updated_at = now()
		WHERE organisation_id = $6 AND id = $7 AND status = $8 AND version = $9::timestamptz
	`, to, refusalReason, outcomeNote, closedAt, closedBy, scope.OrgID, id, loaded.status, loaded.versionText)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		middleware.WriteError(w, r, db.ErrConcurrencyConflict())
		return
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "rights_request.status_changed",
		ResourceType: "rights_request",
		ResourceID:   &id,
		Result:       audit.ResultSuccess,
		Before:       &audit.MetaInput{Data: map[string]any{"status": loaded.status}, Allow: []string{"status"}},
		After:        &audit.MetaInput{Data: map[string]any{"status": to, "refusalReason": refusalReason}, Allow: []string{"status", "refusalReason"}},
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	reloaded, err := h.loadVisibleRightsRequest(ctx, tc, scope, id)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	detail, err := h.toRightsDetail(ctx, tc, reloaded)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"rightsRequest": detail})
}

func (h *Handler) loadRightsDeceasedWarning(ctx context.Context, scope *db.TenantScope) string {
	var raw []byte
	err := scope.QueryRow(ctx,
		`SELECT terminology FROM organisation_settings WHERE organisation_id = $1 LIMIT 1`,
		scope.OrgID,
	).Scan(&raw)
	if err != nil || len(raw) == 0 {
		return rightsDefaultDeceasedNameWarning
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return rightsDefaultDeceasedNameWarning
	}
	for _, key := range []string{"deceased_name_warning", "deceasedNameWarning"} {
		if v, ok := m[key].(string); ok {
			trimmed := strings.TrimSpace(v)
			if len(trimmed) > 0 && utf8.RuneCountInString(trimmed) <= 500 {
				return trimmed
			}
		}
	}
	return rightsDefaultDeceasedNameWarning
}

func rightsDerefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func rightsFormatOptISO(t *time.Time) string {
	if t == nil {
		return ""
	}
	return audit.ToISOTimestamp(*t)
}

func canReadFamilyLinksForRights(tc *db.TenantContext) bool {
	if tc == nil {
		return false
	}
	hasFamilyPerm := hasAnyPerm(tc, permissions.PermFamilyLinkRequest, permissions.PermFamilyLinkApprove)
	hasStaffRead := hasAnyPerm(tc, permissions.PermApplicationReadAny, permissions.PermApplicationReadAssigned)
	return hasFamilyPerm && hasStaffRead
}

// CompileRightsRequestSubjectBundle compiles an APP 12 per-person subject access
// bundle for a visible rights request across all covered tenant-scoped tables,
// renders an audited PDF, and excludes internal-only staff notes and cross-tenant rows.
func (h *Handler) CompileRightsRequestSubjectBundle(
	ctx context.Context,
	rightsRequestID string,
	includeDeceasedNamesOpt bool,
) (*pdf.SubjectBundleRenderInput, []byte, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, nil, err
	}
	if err := requireRightsRegisterAccess(tc); err != nil {
		return nil, nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		return nil, nil, err
	}
	loaded, err := h.loadVisibleRightsRequest(ctx, tc, scope, rightsRequestID)
	if err != nil {
		return nil, nil, err
	}

	var appID string
	if loaded.applicationID != nil && *loaded.applicationID != "" {
		appID = *loaded.applicationID
	} else if loaded.clientID != nil && *loaded.clientID != "" {
		err := scope.QueryRow(ctx, `
			SELECT id FROM applications
			WHERE organisation_id = $1 AND client_id = $2 AND deleted_at IS NULL
			ORDER BY created_at DESC
			LIMIT 1
		`, scope.OrgID, *loaded.clientID).Scan(&appID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, db.NewAppError(409, "NO_LINKED_APPLICATION", "No application is linked to this rights request.")
		}
		if err != nil {
			return nil, nil, err
		}
	} else {
		return nil, nil, db.NewAppError(409, "NO_LINKED_APPLICATION", "No application is linked to this rights request.")
	}

	// Load core application record within tenant scope.
	var (
		appRef, rawApplicantName, appStatus, appPriority string
		extRef, withdrawnReason, pauseReason             *string
		applicantUserID, appClientID                     *string
		rawIntake                                        []byte
		appCreatedAt                                     time.Time
		submittedAt, decidedAt, withdrawnAt, closedAt    *time.Time
		pausedAt                                         *time.Time
	)
	err = scope.QueryRow(ctx, `
		SELECT reference, external_reference, applicant_user_id, client_id,
		       applicant_name, status, priority, intake,
		       created_at, submitted_at, decided_at, withdrawn_at, withdrawn_reason,
		       closed_at, communications_paused_at, communications_pause_reason
		FROM applications
		WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
		LIMIT 1
	`, scope.OrgID, appID).Scan(
		&appRef, &extRef, &applicantUserID, &appClientID,
		&rawApplicantName, &appStatus, &appPriority, &rawIntake,
		&appCreatedAt, &submittedAt, &decidedAt, &withdrawnAt, &withdrawnReason,
		&closedAt, &pausedAt, &pauseReason,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, db.ErrForbidden()
	}
	if err != nil {
		return nil, nil, err
	}

	applicantName := rawApplicantName
	if h.crypto != nil {
		if applicantName, err = h.crypto.OpenField(ctx, scope.OrgID, "applications", "applicant_name", appID, rawApplicantName); err != nil {
			return nil, nil, err
		}
	}
	var intake any
	if len(rawIntake) > 0 && string(rawIntake) != "null" {
		if h.crypto != nil {
			if err := h.crypto.OpenJSON(ctx, scope.OrgID, "applications", "intake", appID, rawIntake, &intake); err != nil {
				_ = json.Unmarshal(rawIntake, &intake)
			}
		} else {
			_ = json.Unmarshal(rawIntake, &intake)
		}
	}

	// Organisation metadata & cultural-safety warning copy.
	orgInfo := pdf.SubjectBundleOrganisation{ID: scope.OrgID, LegalName: "Organisation"}
	var tradingName *string
	_ = scope.QueryRow(ctx,
		`SELECT id, legal_name, trading_name FROM organisations WHERE id = $1 LIMIT 1`,
		scope.OrgID,
	).Scan(&orgInfo.ID, &orgInfo.LegalName, &tradingName)
	orgInfo.TradingName = rightsDerefStr(tradingName)

	deceasedWarning := h.loadRightsDeceasedWarning(ctx, scope)
	includeFamilyLinks := canReadFamilyLinksForRights(tc)
	includeDeceasedNames := includeFamilyLinks && includeDeceasedNamesOpt

	// Status history (oldest first).
	histRows, err := scope.Query(ctx, `
		SELECT id, from_status::text, to_status::text, action, created_at
		FROM application_status_history
		WHERE organisation_id = $1 AND application_id = $2
		ORDER BY created_at ASC
	`, scope.OrgID, appID)
	if err != nil {
		return nil, nil, err
	}
	statusHistory := make([]pdf.SubjectBundleStatusEntry, 0)
	for histRows.Next() {
		var entry pdf.SubjectBundleStatusEntry
		var fromStatus *string
		var createdAt time.Time
		if err := histRows.Scan(&entry.ID, &fromStatus, &entry.ToStatus, &entry.Action, &createdAt); err != nil {
			histRows.Close()
			return nil, nil, err
		}
		entry.FromStatus = rightsDerefStr(fromStatus)
		entry.CreatedAt = audit.ToISOTimestamp(createdAt)
		statusHistory = append(statusHistory, entry)
	}
	histRows.Close()
	if err := histRows.Err(); err != nil {
		return nil, nil, err
	}

	// Shared notes ONLY — internal staff-only notes are strictly excluded.
	noteRows, err := scope.Query(ctx, `
		SELECT id, body, created_at
		FROM application_notes
		WHERE organisation_id = $1 AND application_id = $2 AND visibility = 'shared' AND deleted_at IS NULL
		ORDER BY created_at ASC
	`, scope.OrgID, appID)
	if err != nil {
		return nil, nil, err
	}
	sharedNotes := make([]pdf.SubjectBundleNote, 0)
	for noteRows.Next() {
		var item pdf.SubjectBundleNote
		var rawBody string
		var createdAt time.Time
		if err := noteRows.Scan(&item.ID, &rawBody, &createdAt); err != nil {
			noteRows.Close()
			return nil, nil, err
		}
		body := rawBody
		if h.crypto != nil {
			if body, err = h.crypto.OpenField(ctx, scope.OrgID, "application_notes", "body", item.ID, rawBody); err != nil {
				noteRows.Close()
				return nil, nil, err
			}
		}
		item.Body = body
		item.CreatedAt = audit.ToISOTimestamp(createdAt)
		sharedNotes = append(sharedNotes, item)
	}
	noteRows.Close()
	if err := noteRows.Err(); err != nil {
		return nil, nil, err
	}

	// Evidence metadata.
	evRows, err := scope.Query(ctx, `
		SELECT id, file_name, status::text, classification, contains_deceased_person,
		       size_bytes, receipt_channel::text, to_char(received_on, 'YYYY-MM-DD'), created_at
		FROM evidence
		WHERE organisation_id = $1 AND application_id = $2 AND deleted_at IS NULL
		ORDER BY created_at ASC
	`, scope.OrgID, appID)
	if err != nil {
		return nil, nil, err
	}
	evidenceList := make([]pdf.SubjectBundleEvidence, 0)
	for evRows.Next() {
		var item pdf.SubjectBundleEvidence
		var classif, recChan, recOn *string
		var createdAt time.Time
		if err := evRows.Scan(
			&item.ID, &item.FileName, &item.Status, &classif,
			&item.ContainsDeceasedPerson, &item.SizeBytes, &recChan, &recOn, &createdAt,
		); err != nil {
			evRows.Close()
			return nil, nil, err
		}
		item.Classification = rightsDerefStr(classif)
		item.ReceiptChannel = rightsDerefStr(recChan)
		item.ReceivedOn = rightsDerefStr(recOn)
		item.CreatedAt = audit.ToISOTimestamp(createdAt)
		evidenceList = append(evidenceList, item)
	}
	evRows.Close()
	if err := evRows.Err(); err != nil {
		return nil, nil, err
	}

	// Evidence requests.
	reqRows, err := scope.Query(ctx, `
		SELECT id, description, status::text, due_at, fulfilled_at, cancelled_at, created_at
		FROM evidence_requests
		WHERE organisation_id = $1 AND application_id = $2
		ORDER BY created_at ASC
	`, scope.OrgID, appID)
	if err != nil {
		return nil, nil, err
	}
	evReqs := make([]pdf.SubjectBundleEvidenceRequest, 0)
	for reqRows.Next() {
		var item pdf.SubjectBundleEvidenceRequest
		var dueAt, fulfilledAt, cancelledAt *time.Time
		var createdAt time.Time
		if err := reqRows.Scan(&item.ID, &item.Description, &item.Status, &dueAt, &fulfilledAt, &cancelledAt, &createdAt); err != nil {
			reqRows.Close()
			return nil, nil, err
		}
		item.DueAt = rightsFormatOptISO(dueAt)
		item.FulfilledAt = rightsFormatOptISO(fulfilledAt)
		item.CancelledAt = rightsFormatOptISO(cancelledAt)
		item.CreatedAt = audit.ToISOTimestamp(createdAt)
		evReqs = append(evReqs, item)
	}
	reqRows.Close()
	if err := reqRows.Err(); err != nil {
		return nil, nil, err
	}

	// Form responses.
	frRows, err := scope.Query(ctx, `
		SELECT fr.id, f.title, fr.respondent_name, fr.respondent_email,
		       fr.submitted_at, fr.answers, fr.notice_acknowledged_at, fr.notice_version
		FROM form_responses fr
		INNER JOIN forms f ON f.id = fr.form_id AND f.organisation_id = fr.organisation_id
		WHERE fr.organisation_id = $1 AND fr.application_id = $2 AND fr.deleted_at IS NULL
		ORDER BY fr.submitted_at DESC
	`, scope.OrgID, appID)
	if err != nil {
		return nil, nil, err
	}
	formList := make([]pdf.SubjectBundleFormResponse, 0)
	for frRows.Next() {
		var item pdf.SubjectBundleFormResponse
		var respName, respEmail, noticeVer *string
		var submittedAt time.Time
		var noticeAck *time.Time
		var rawAnswers []byte
		if err := frRows.Scan(
			&item.ID, &item.FormTitle, &respName, &respEmail,
			&submittedAt, &rawAnswers, &noticeAck, &noticeVer,
		); err != nil {
			frRows.Close()
			return nil, nil, err
		}
		if h.crypto != nil {
			if respEmail, err = h.crypto.OpenOptionalField(ctx, scope.OrgID, "form_responses", "respondent_email", item.ID, respEmail); err != nil {
				frRows.Close()
				return nil, nil, err
			}
		}
		if len(rawAnswers) > 0 && string(rawAnswers) != "null" {
			var ans any
			if h.crypto != nil {
				if err := h.crypto.OpenJSON(ctx, scope.OrgID, "form_responses", "answers", item.ID, rawAnswers, &ans); err != nil {
					_ = json.Unmarshal(rawAnswers, &ans)
				}
			} else {
				_ = json.Unmarshal(rawAnswers, &ans)
			}
			item.Answers = ans
		}
		item.RespondentName = rightsDerefStr(respName)
		item.RespondentEmail = rightsDerefStr(respEmail)
		item.SubmittedAt = audit.ToISOTimestamp(submittedAt)
		item.NoticeAcknowledgedAt = rightsFormatOptISO(noticeAck)
		item.NoticeVersion = rightsDerefStr(noticeVer)
		formList = append(formList, item)
	}
	frRows.Close()
	if err := frRows.Err(); err != nil {
		return nil, nil, err
	}

	// Family links (genealogy read separation + deceased-name cultural safety redaction).
	var projectedFamilyLinks *[]pdf.SubjectBundleFamilyLink
	redactedDeceasedCount := 0
	if includeFamilyLinks {
		flRows, err := scope.Query(ctx, `
			SELECT id, relationship, relative_name, community, relative_deceased, status::text, created_at
			FROM family_links
			WHERE organisation_id = $1 AND application_id = $2 AND deleted_at IS NULL
			ORDER BY created_at ASC
		`, scope.OrgID, appID)
		if err != nil {
			return nil, nil, err
		}
		flList := make([]pdf.SubjectBundleFamilyLink, 0)
		for flRows.Next() {
			var id, rel, rawRelName, status string
			var rawComm *string
			var relDec bool
			var createdAt time.Time
			if err := flRows.Scan(&id, &rel, &rawRelName, &rawComm, &relDec, &status, &createdAt); err != nil {
				flRows.Close()
				return nil, nil, err
			}
			openName := rawRelName
			openComm := rawComm
			if h.crypto != nil {
				if openName, err = h.crypto.OpenField(ctx, scope.OrgID, "family_links", "relative_name", id, rawRelName); err != nil {
					flRows.Close()
					return nil, nil, err
				}
				if openComm, err = h.crypto.OpenOptionalField(ctx, scope.OrgID, "family_links", "community", id, rawComm); err != nil {
					flRows.Close()
					return nil, nil, err
				}
			}
			shouldRedact := relDec && !includeDeceasedNames
			if shouldRedact {
				redactedDeceasedCount++
				openName = rightsDeceasedRelativeRedacted
			}
			flList = append(flList, pdf.SubjectBundleFamilyLink{
				ID:                   id,
				Relationship:         rel,
				RelativeName:         openName,
				RelativeNameRedacted: shouldRedact,
				Community:            rightsDerefStr(openComm),
				RelativeDeceased:     relDec,
				Status:               status,
				CreatedAt:            audit.ToISOTimestamp(createdAt),
			})
		}
		flRows.Close()
		if err := flRows.Err(); err != nil {
			return nil, nil, err
		}
		projectedFamilyLinks = &flList
	}

	// Finalised decisions only (never unfinalised proposals or individual committee votes).
	decRows, err := scope.Query(ctx, `
		SELECT id, status::text, final_outcome::text, rationale, finalised_at
		FROM decisions
		WHERE organisation_id = $1 AND application_id = $2 AND status = 'finalised' AND deleted_at IS NULL
		ORDER BY finalised_at ASC
	`, scope.OrgID, appID)
	if err != nil {
		return nil, nil, err
	}
	decList := make([]pdf.SubjectBundleDecision, 0)
	for decRows.Next() {
		var item pdf.SubjectBundleDecision
		var outcome, rawRat *string
		var finalisedAt *time.Time
		if err := decRows.Scan(&item.ID, &item.Status, &outcome, &rawRat, &finalisedAt); err != nil {
			decRows.Close()
			return nil, nil, err
		}
		openRat := rawRat
		if h.crypto != nil {
			if openRat, err = h.crypto.OpenOptionalField(ctx, scope.OrgID, "decisions", "rationale", item.ID, rawRat); err != nil {
				decRows.Close()
				return nil, nil, err
			}
		}
		item.FinalOutcome = rightsDerefStr(outcome)
		item.Rationale = rightsDerefStr(openRat)
		item.FinalisedAt = rightsFormatOptISO(finalisedAt)
		decList = append(decList, item)
	}
	decRows.Close()
	if err := decRows.Err(); err != nil {
		return nil, nil, err
	}

	// Issued/revoked certificates only.
	certRows, err := scope.Query(ctx, `
		SELECT id, reference, status::text, signed_at, revoked_at, revoked_reason, created_at
		FROM certificates
		WHERE organisation_id = $1 AND application_id = $2 AND status <> 'draft' AND deleted_at IS NULL
		ORDER BY created_at ASC
	`, scope.OrgID, appID)
	if err != nil {
		return nil, nil, err
	}
	certList := make([]pdf.SubjectBundleCertificate, 0)
	for certRows.Next() {
		var item pdf.SubjectBundleCertificate
		var signedAt, revokedAt *time.Time
		var revokedReason *string
		var createdAt time.Time
		if err := certRows.Scan(&item.ID, &item.Reference, &item.Status, &signedAt, &revokedAt, &revokedReason, &createdAt); err != nil {
			certRows.Close()
			return nil, nil, err
		}
		item.SignedAt = rightsFormatOptISO(signedAt)
		item.RevokedAt = rightsFormatOptISO(revokedAt)
		item.RevokedReason = rightsDerefStr(revokedReason)
		item.CreatedAt = audit.ToISOTimestamp(createdAt)
		certList = append(certList, item)
	}
	certRows.Close()
	if err := certRows.Err(); err != nil {
		return nil, nil, err
	}

	// Sent correspondence only.
	corrRows, err := scope.Query(ctx, `
		SELECT id, kind, channel, subject_template, rendered_subject, rendered_body,
		       recipient_name, recipient_email, sent_at
		FROM correspondence_items
		WHERE organisation_id = $1 AND application_id = $2 AND status = 'sent'
		ORDER BY sent_at ASC
	`, scope.OrgID, appID)
	if err != nil {
		return nil, nil, err
	}
	corrList := make([]pdf.SubjectBundleCorrespondence, 0)
	for corrRows.Next() {
		var id, kind, channel, rawSubjTmpl string
		var rawRendSubj, rawRendBody, rawRecName, rawRecEmail *string
		var sentAt *time.Time
		if err := corrRows.Scan(
			&id, &kind, &channel, &rawSubjTmpl, &rawRendSubj, &rawRendBody,
			&rawRecName, &rawRecEmail, &sentAt,
		); err != nil {
			corrRows.Close()
			return nil, nil, err
		}
		openSubjTmpl := rawSubjTmpl
		openRendSubj, openRendBody, openRecName, openRecEmail := rawRendSubj, rawRendBody, rawRecName, rawRecEmail
		if h.crypto != nil {
			if openSubjTmpl, err = h.crypto.OpenField(ctx, scope.OrgID, "correspondence_items", "subject_template", id, rawSubjTmpl); err != nil {
				corrRows.Close()
				return nil, nil, err
			}
			if openRendSubj, err = h.crypto.OpenOptionalField(ctx, scope.OrgID, "correspondence_items", "rendered_subject", id, rawRendSubj); err != nil {
				corrRows.Close()
				return nil, nil, err
			}
			if openRendBody, err = h.crypto.OpenOptionalField(ctx, scope.OrgID, "correspondence_items", "rendered_body", id, rawRendBody); err != nil {
				corrRows.Close()
				return nil, nil, err
			}
			if openRecName, err = h.crypto.OpenOptionalField(ctx, scope.OrgID, "correspondence_items", "recipient_name", id, rawRecName); err != nil {
				corrRows.Close()
				return nil, nil, err
			}
			if openRecEmail, err = h.crypto.OpenOptionalField(ctx, scope.OrgID, "correspondence_items", "recipient_email", id, rawRecEmail); err != nil {
				corrRows.Close()
				return nil, nil, err
			}
		}
		subj := openSubjTmpl
		if openRendSubj != nil {
			subj = *openRendSubj
		}
		corrList = append(corrList, pdf.SubjectBundleCorrespondence{
			ID:             id,
			Kind:           kind,
			Channel:        channel,
			Subject:        subj,
			Body:           rightsDerefStr(openRendBody),
			RecipientName:  rightsDerefStr(openRecName),
			RecipientEmail: rightsDerefStr(openRecEmail),
			SentAt:         rightsFormatOptISO(sentAt),
		})
	}
	corrRows.Close()
	if err := corrRows.Err(); err != nil {
		return nil, nil, err
	}

	// Consent records scoped to this tenant and linked person/user.
	consentClientID := appClientID
	if consentClientID == nil {
		consentClientID = loaded.clientID
	}
	consentList := make([]pdf.SubjectBundleConsent, 0)
	if applicantUserID != nil || consentClientID != nil {
		var cQuery string
		var cArgs []any
		if applicantUserID != nil && consentClientID != nil {
			cQuery = `SELECT id, purpose, method, guardian_relationship, status, granted_at,
			                 expires_at, revoked_at, notes, wording_version, wording_snapshot
			          FROM consent_records
			          WHERE organisation_id = $1 AND (subject_user_id = $2 OR client_id = $3)
			          ORDER BY granted_at ASC`
			cArgs = []any{scope.OrgID, *applicantUserID, *consentClientID}
		} else if applicantUserID != nil {
			cQuery = `SELECT id, purpose, method, guardian_relationship, status, granted_at,
			                 expires_at, revoked_at, notes, wording_version, wording_snapshot
			          FROM consent_records
			          WHERE organisation_id = $1 AND subject_user_id = $2
			          ORDER BY granted_at ASC`
			cArgs = []any{scope.OrgID, *applicantUserID}
		} else {
			cQuery = `SELECT id, purpose, method, guardian_relationship, status, granted_at,
			                 expires_at, revoked_at, notes, wording_version, wording_snapshot
			          FROM consent_records
			          WHERE organisation_id = $1 AND client_id = $2
			          ORDER BY granted_at ASC`
			cArgs = []any{scope.OrgID, *consentClientID}
		}
		cRows, err := scope.Query(ctx, cQuery, cArgs...)
		if err != nil {
			return nil, nil, err
		}
		for cRows.Next() {
			var item pdf.SubjectBundleConsent
			var guardRel, rawNotes, wordVer, rawSnap *string
			var grantedAt time.Time
			var expiresAt, revokedAt *time.Time
			if err := cRows.Scan(
				&item.ID, &item.Purpose, &item.Method, &guardRel, &item.Status,
				&grantedAt, &expiresAt, &revokedAt, &rawNotes, &wordVer, &rawSnap,
			); err != nil {
				cRows.Close()
				return nil, nil, err
			}
			openNotes, openSnap := rawNotes, rawSnap
			if h.crypto != nil {
				if openNotes, err = h.crypto.OpenOptionalField(ctx, scope.OrgID, "consent_records", "notes", item.ID, rawNotes); err != nil {
					cRows.Close()
					return nil, nil, err
				}
				if openSnap, err = h.crypto.OpenOptionalField(ctx, scope.OrgID, "consent_records", "wording_snapshot", item.ID, rawSnap); err != nil {
					cRows.Close()
					return nil, nil, err
				}
			}
			item.GuardianRelationship = rightsDerefStr(guardRel)
			item.GrantedAt = audit.ToISOTimestamp(grantedAt)
			item.ExpiresAt = rightsFormatOptISO(expiresAt)
			item.RevokedAt = rightsFormatOptISO(revokedAt)
			item.Notes = rightsDerefStr(openNotes)
			item.WordingVersion = rightsDerefStr(wordVer)
			item.WordingSnapshot = rightsDerefStr(openSnap)
			consentList = append(consentList, item)
		}
		cRows.Close()
		if err := cRows.Err(); err != nil {
			return nil, nil, err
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
	if applicantUserID != nil || consentClientID != nil {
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
			Explanation: "Genealogy records require family-link read permission (family-link:request or family-link:approve).",
		})
	} else if redactedDeceasedCount > 0 {
		omittedSections = append(omittedSections, pdf.SubjectBundleOmittedSection{
			Section:     "deceasedRelativeNames",
			Explanation: "Names of deceased relatives were withheld by default for cultural safety.",
		})
	}

	bundle := pdf.SubjectBundleRenderInput{
		SchemaVersion: "1.0",
		GeneratedAt:   audit.ToISOTimestamp(h.now()),
		Notice: pdf.SubjectBundleNotice{
			Authority:              "APP 12 (Privacy Act 1988 (Cth))",
			Statement:              "This personal information bundle was compiled on request under Australian Privacy Principle 12. BlakPath is administrative software only: it never scores, ranks, predicts, infers, or decides Aboriginality. Every determination recorded here was made by authorised people in the organisation.",
			CorrectionAndComplaint: "Under APP 13 you may ask the organisation to correct inaccurate, out-of-date, incomplete, irrelevant, or misleading personal information, or to associate a correction statement with the record. If you are not satisfied with the response, you may complain to the Office of the Australian Information Commissioner (OAIC) at oaic.gov.au or on 1300 363 992.",
			DeceasedNamesIncluded:  includeDeceasedNames,
			DeceasedWarning:        deceasedWarning,
		},
		Organisation:    orgInfo,
		TablesCovered:   tablesCovered,
		OmittedSections: omittedSections,
		Application: pdf.SubjectBundleApplication{
			ID:                        appID,
			Reference:                 appRef,
			ExternalReference:         rightsDerefStr(extRef),
			ApplicantName:             applicantName,
			Status:                    appStatus,
			Priority:                  appPriority,
			Intake:                    intake,
			CreatedAt:                 audit.ToISOTimestamp(appCreatedAt),
			SubmittedAt:               rightsFormatOptISO(submittedAt),
			DecidedAt:                 rightsFormatOptISO(decidedAt),
			WithdrawnAt:               rightsFormatOptISO(withdrawnAt),
			WithdrawnReason:           rightsDerefStr(withdrawnReason),
			ClosedAt:                  rightsFormatOptISO(closedAt),
			CommunicationsPaused:      pausedAt != nil,
			CommunicationsPausedAt:    rightsFormatOptISO(pausedAt),
			CommunicationsPauseReason: rightsDerefStr(pauseReason),
		},
		StatusHistory:      statusHistory,
		SharedNotes:        sharedNotes,
		Evidence:           evidenceList,
		EvidenceRequests:   evReqs,
		FormResponses:      formList,
		FamilyLinks:        projectedFamilyLinks,
		Decisions:          decList,
		Certificates:       certList,
		SentCorrespondence: corrList,
		ConsentRecords:     consentList,
	}

	pdfBytes, err := pdf.RenderSubjectBundlePDF(bundle)
	if err != nil {
		return nil, nil, err
	}

	resID := rightsRequestID
	reason := "subject_access.app12"
	if _, err := audit.RecordAudit(ctx, h.pool, audit.EventInput{
		Action:       "export.downloaded",
		ResourceType: "rights_request",
		ResourceID:   &resID,
		Result:       audit.ResultSuccess,
		Reason:       &reason,
		After: &audit.MetaInput{
			Data: map[string]any{
				"kind":                "subject_access_bundle",
				"format":              "pdf",
				"applicationId":       appID,
				"deceasedUnredacted":  includeDeceasedNames,
				"includedFamilyLinks": includeFamilyLinks,
				"tablesCovered":       strings.Join(tablesCovered, ", "),
			},
			Allow: []string{"kind", "format", "applicationId", "deceasedUnredacted", "includedFamilyLinks", "tablesCovered"},
		},
	}); err != nil {
		return nil, nil, err
	}

	return &bundle, pdfBytes, nil
}

// ExecuteRightsRequestErasure anonymises PII columns for an open erasure rights
// request after verifying no active legal hold or official-record lock applies.
func (h *Handler) ExecuteRightsRequestErasure(ctx context.Context, rightsRequestID string) (*ErasureResult, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireRightsRegisterAccess(tc); err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermRetentionManage); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		return nil, err
	}
	if err := scope.AssertWritable(); err != nil {
		return nil, err
	}

	loaded, err := h.loadVisibleRightsRequest(ctx, tc, scope, rightsRequestID)
	if err != nil {
		return nil, err
	}
	if loaded.requestType != "erasure" || !isOpenRightsStatus(loaded.status) {
		return nil, db.NewAppError(409, "INVALID_TRANSITION", "Erasure can only be executed for an open erasure rights request.")
	}
	if loaded.applicationID == nil || *loaded.applicationID == "" {
		return nil, db.NewAppError(409, "NO_LINKED_APPLICATION", "No application is linked to this erasure request.")
	}
	appID := *loaded.applicationID

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockAgainstDisposal(ctx, tx, scope.OrgID); err != nil {
		return nil, err
	}

	var appStatus string
	err = tx.QueryRow(ctx, `
		SELECT status::text
		FROM applications
		WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
		FOR UPDATE
	`, scope.OrgID, appID).Scan(&appStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrForbidden()
	}
	if err != nil {
		return nil, err
	}

	// Refuse if any active legal hold covers the application, its evidence, or its form responses.
	var underLegalHold bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM legal_holds lh
			WHERE lh.organisation_id = $1 AND lh.released_at IS NULL AND (
				(lh.resource_type = 'application' AND lh.resource_id = $2)
				OR (lh.resource_type = 'evidence' AND lh.resource_id IN (
					SELECT e.id::text FROM evidence e WHERE e.organisation_id = $1 AND e.application_id = $2::uuid
				))
				OR (lh.resource_type = 'form_response' AND lh.resource_id IN (
					SELECT fr.id::text FROM form_responses fr WHERE fr.organisation_id = $1 AND fr.application_id = $2::uuid
				))
			)
		)
	`, scope.OrgID, appID).Scan(&underLegalHold); err != nil {
		return nil, err
	}
	if underLegalHold {
		_ = tx.Rollback(ctx)
		resID := rightsRequestID
		reason := "erasure.legal_hold"
		_, _ = audit.RecordAudit(ctx, h.pool, audit.EventInput{
			Action:       "rights_request.erasure_refused",
			ResourceType: "rights_request",
			ResourceID:   &resID,
			Result:       audit.ResultDenied,
			Reason:       &reason,
			After:        &audit.MetaInput{Data: map[string]any{"applicationId": appID}, Allow: []string{"applicationId"}},
		})
		return nil, db.NewAppError(409, "ERASURE_BLOCKED_LEGAL_HOLD", "Erasure cannot proceed while an active legal hold applies to this record.")
	}

	// Refuse if the application is locked as an official record (decided, finalised decision, or issued certificate).
	var officialRecord bool
	if appStatus == "decided" {
		officialRecord = true
	} else {
		if err := tx.QueryRow(ctx, `
			SELECT (
				EXISTS (SELECT 1 FROM decisions d WHERE d.organisation_id = $1 AND d.application_id = $2 AND d.status = 'finalised' AND d.deleted_at IS NULL)
				OR EXISTS (SELECT 1 FROM certificates c WHERE c.organisation_id = $1 AND c.application_id = $2 AND c.status <> 'draft' AND c.deleted_at IS NULL)
			)
		`, scope.OrgID, appID).Scan(&officialRecord); err != nil {
			return nil, err
		}
	}
	if officialRecord {
		_ = tx.Rollback(ctx)
		resID := rightsRequestID
		reason := "erasure.official_record"
		_, _ = audit.RecordAudit(ctx, h.pool, audit.EventInput{
			Action:       "rights_request.erasure_refused",
			ResourceType: "rights_request",
			ResourceID:   &resID,
			Result:       audit.ResultDenied,
			Reason:       &reason,
			After:        &audit.MetaInput{Data: map[string]any{"applicationId": appID}, Allow: []string{"applicationId"}},
		})
		return nil, db.NewAppError(409, "ERASURE_BLOCKED_OFFICIAL_RECORD", "Erasure cannot proceed because this case is an official record.")
	}

	now := h.now()
	sealedAnonApp := rightsAnonymisedPlaceholder
	if h.crypto != nil {
		if sealedAnonApp, err = h.crypto.SealField(ctx, scope.OrgID, "applications", "applicant_name", appID, rightsAnonymisedPlaceholder); err != nil {
			return nil, err
		}
	}
	if _, err := tx.Exec(ctx, `
		UPDATE applications
		SET applicant_name = $1,
		    applicant_name_bidx = NULL,
		    applicant_name_token_bidx = NULL,
		    intake = NULL,
		    anonymised_at = COALESCE(anonymised_at, $2),
		    updated_at = $2
		WHERE organisation_id = $3 AND id = $4 AND deleted_at IS NULL
	`, sealedAnonApp, now, scope.OrgID, appID); err != nil {
		return nil, err
	}

	evTag, err := tx.Exec(ctx, `
		UPDATE evidence
		SET file_name = $1, anonymised_at = $2, updated_at = $2
		WHERE organisation_id = $3 AND application_id = $4 AND deleted_at IS NULL AND anonymised_at IS NULL
	`, rightsAnonymisedPlaceholder, now, scope.OrgID, appID)
	if err != nil {
		return nil, err
	}

	frTag, err := tx.Exec(ctx, `
		UPDATE form_responses
		SET respondent_name = NULL, respondent_email = NULL, answers = '{}'::jsonb,
		    anonymised_at = $1, updated_at = $1
		WHERE organisation_id = $2 AND application_id = $3 AND deleted_at IS NULL AND anonymised_at IS NULL
	`, now, scope.OrgID, appID)
	if err != nil {
		return nil, err
	}

	flRows, err := tx.Query(ctx, `
		SELECT id FROM family_links
		WHERE organisation_id = $1 AND application_id = $2 AND deleted_at IS NULL
	`, scope.OrgID, appID)
	if err != nil {
		return nil, err
	}
	var flIDs []string
	for flRows.Next() {
		var fid string
		if err := flRows.Scan(&fid); err != nil {
			flRows.Close()
			return nil, err
		}
		flIDs = append(flIDs, fid)
	}
	flRows.Close()
	if err := flRows.Err(); err != nil {
		return nil, err
	}
	for _, fid := range flIDs {
		sealedAnonRel := rightsAnonymisedPlaceholder
		if h.crypto != nil {
			if sealedAnonRel, err = h.crypto.SealField(ctx, scope.OrgID, "family_links", "relative_name", fid, rightsAnonymisedPlaceholder); err != nil {
				return nil, err
			}
		}
		if _, err := tx.Exec(ctx, `
			UPDATE family_links
			SET relative_name = $1, community = NULL, notes = NULL, decision_note = NULL, updated_at = $2
			WHERE organisation_id = $3 AND id = $4 AND deleted_at IS NULL
		`, sealedAnonRel, now, scope.OrgID, fid); err != nil {
			return nil, err
		}
	}

	resID := rightsRequestID
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "rights_request.erasure_executed",
		ResourceType: "rights_request",
		ResourceID:   &resID,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data: map[string]any{
				"applicationId":           appID,
				"evidenceAnonymised":      evTag.RowsAffected(),
				"formResponsesAnonymised": frTag.RowsAffected(),
				"familyLinksAnonymised":   int64(len(flIDs)),
			},
			Allow: []string{"applicationId", "evidenceAnonymised", "formResponsesAnonymised", "familyLinksAnonymised"},
		},
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return &ErasureResult{
		RightsRequestID:         rightsRequestID,
		ApplicationID:           appID,
		AnonymisedAt:            now,
		EvidenceAnonymised:      evTag.RowsAffected(),
		FormResponsesAnonymised: frTag.RowsAffected(),
		FamilyLinksAnonymised:   int64(len(flIDs)),
	}, nil
}

func rightsSubjectBundleFilename(reference string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(reference) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		}
	}
	safe := b.String()
	if safe == "" {
		safe = "record"
	}
	return fmt.Sprintf("subject-access-%s.pdf", safe)
}

func (h *Handler) handleDownloadRightsRequestBundle(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	includeDeceased := r.URL.Query().Get("includeDeceasedNames") == "true"

	bundle, pdfBytes, err := h.CompileRightsRequestSubjectBundle(r.Context(), id, includeDeceased)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	filename := rightsSubjectBundleFilename(bundle.Application.Reference)
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(pdfBytes)
}

func (h *Handler) handleExecuteRightsRequestErasure(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	res, err := h.ExecuteRightsRequestErasure(r.Context(), id)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"erasure": res})
}
