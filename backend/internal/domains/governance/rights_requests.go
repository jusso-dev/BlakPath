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
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
)

const (
	RightsResponseTargetDays = 30
	RightsDueSoonDays        = 7
	rightsPageSize           = 200
)

var (
	validRightsRequestTypes = map[string]bool{
		"access":             true,
		"correction":         true,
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
	return int(b.Sub(a).Hours() / 24)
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
			    EXISTS (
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
		)`, u, u, ownClause)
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
		       rr.closed_at, rr.version::text, a.reference, c.display_name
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
		&r.closedAt, &r.versionText, &r.appReference, &r.clientName,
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
				    EXISTS (SELECT 1 FROM application_assignments aa WHERE aa.organisation_id = a.organisation_id AND aa.application_id = a.id AND aa.assignee_user_id = $3 AND aa.status = 'active')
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
	if body.ApplicationID != nil && *body.ApplicationID != "" && !db.IsUUID(*body.ApplicationID) {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	if body.ClientID != nil && *body.ClientID != "" && !db.IsUUID(*body.ClientID) {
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
		    version = clock_timestamp(), updated_at = now()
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
		    version = clock_timestamp(), updated_at = now()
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
