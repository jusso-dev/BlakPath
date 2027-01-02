package applications

import (
	"context"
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

// FamilyLink represents a decrypted family connection record.
type FamilyLink struct {
	ID                string     `json:"id"`
	ApplicationID     string     `json:"applicationId"`
	RequestedByUserID *string    `json:"requestedByUserId"`
	Relationship      string     `json:"relationship"`
	RelativeName      string     `json:"relativeName"`
	Community         *string    `json:"community"`
	Notes             *string    `json:"notes"`
	RelativeDeceased  bool       `json:"relativeDeceased"`
	Status            string     `json:"status"`
	DecidedByUserID   *string    `json:"decidedByUserId"`
	DecidedAt         *time.Time `json:"decidedAt"`
	DecisionNote      *string    `json:"decisionNote"`
	CreatedAt         time.Time  `json:"createdAt"`
}

// RequestFamilyLinkInput validates POST /api/applications/{id}/family-links.
type RequestFamilyLinkInput struct {
	Relationship     string  `json:"relationship"`
	RelativeName     string  `json:"relativeName"`
	Community        *string `json:"community"`
	Notes            *string `json:"notes"`
	RelativeDeceased *bool   `json:"relativeDeceased"`
}

const familyLinkChangedMsg = "This link changed while you were working. Refresh and try again."

// CanReadFamilyLinks enforces genealogy read separation: actor must hold a
// family-link capability AND a staff application read capability (never applicants).
func CanReadFamilyLinks(tc *db.TenantContext) bool {
	if tc == nil {
		return false
	}
	hasFamilyPerm := hasAnyPerm(tc, permissions.PermFamilyLinkRequest, permissions.PermFamilyLinkApprove)
	hasStaffRead := hasAnyPerm(tc, permissions.PermApplicationReadAny, permissions.PermApplicationReadAssigned)
	return hasFamilyPerm && hasStaffRead
}

func (h *Handler) openFamilyLink(ctx context.Context, orgID string, link FamilyLink) (FamilyLink, error) {
	if h.Crypto == nil {
		return link, nil
	}
	var err error
	link.RelativeName, err = h.Crypto.OpenField(ctx, orgID, "family_links", "relative_name", link.ID, link.RelativeName)
	if err != nil {
		return FamilyLink{}, err
	}
	link.Community, err = h.Crypto.OpenOptionalField(ctx, orgID, "family_links", "community", link.ID, link.Community)
	if err != nil {
		return FamilyLink{}, err
	}
	link.Notes, err = h.Crypto.OpenOptionalField(ctx, orgID, "family_links", "notes", link.ID, link.Notes)
	if err != nil {
		return FamilyLink{}, err
	}
	link.DecisionNote, err = h.Crypto.OpenOptionalField(ctx, orgID, "family_links", "decision_note", link.ID, link.DecisionNote)
	if err != nil {
		return FamilyLink{}, err
	}
	return link, nil
}

const familyLinkSelectCols = `
	id, application_id, requested_by_user_id, relationship, relative_name,
	community, notes, relative_deceased, status, decided_by_user_id,
	decided_at, decision_note, created_at
`

func scanFamilyLink(row pgx.Row) (FamilyLink, error) {
	var l FamilyLink
	err := row.Scan(
		&l.ID, &l.ApplicationID, &l.RequestedByUserID, &l.Relationship, &l.RelativeName,
		&l.Community, &l.Notes, &l.RelativeDeceased, &l.Status, &l.DecidedByUserID,
		&l.DecidedAt, &l.DecisionNote, &l.CreatedAt,
	)
	return l, err
}

func (h *Handler) loadFamilyLink(ctx context.Context, scope *db.TenantScope, linkID string) (*FamilyLink, error) {
	if !db.IsUUID(linkID) {
		return nil, nil
	}
	link, err := scanFamilyLink(scope.QueryRow(ctx,
		`SELECT fl.id, fl.application_id, fl.requested_by_user_id, fl.relationship, fl.relative_name,
		        fl.community, fl.notes, fl.relative_deceased, fl.status, fl.decided_by_user_id,
		        fl.decided_at, fl.decision_note, fl.created_at
		 FROM family_links fl
		 INNER JOIN applications a
		   ON a.id = fl.application_id
		  AND a.organisation_id = fl.organisation_id
		  AND a.deleted_at IS NULL
		 WHERE fl.organisation_id = $1 AND fl.id = $2 AND fl.deleted_at IS NULL
		 LIMIT 1`,
		scope.OrgID, linkID,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	opened, err := h.openFamilyLink(ctx, scope.OrgID, link)
	if err != nil {
		return nil, err
	}
	return &opened, nil
}

// ListFamilyLinks lists decrypted family links on a readable application.
func (h *Handler) ListFamilyLinks(ctx context.Context, applicationID string) ([]FamilyLink, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if !CanReadFamilyLinks(tc) {
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePermissionDenied)
	}
	if _, err := h.GetApplication(ctx, applicationID); err != nil {
		return nil, err
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	rows, err := scope.Query(ctx,
		`SELECT `+familyLinkSelectCols+`
		 FROM family_links
		 WHERE organisation_id = $1 AND application_id = $2 AND deleted_at IS NULL
		 ORDER BY created_at DESC`,
		scope.OrgID, applicationID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]FamilyLink, 0)
	for rows.Next() {
		raw, err := scanFamilyLink(rows)
		if err != nil {
			return nil, err
		}
		opened, err := h.openFamilyLink(ctx, scope.OrgID, raw)
		if err != nil {
			return nil, err
		}
		out = append(out, opened)
	}
	return out, rows.Err()
}

// RequestFamilyLink records a new family-link request with sealed PII fields.
func (h *Handler) RequestFamilyLink(ctx context.Context, applicationID string, input RequestFamilyLinkInput) (*FamilyLink, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermFamilyLinkRequest); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	if err := scope.AssertWritable(); err != nil {
		return nil, err
	}

	rel := strings.TrimSpace(input.Relationship)
	relName := strings.TrimSpace(input.RelativeName)
	if rel == "" || len([]rune(rel)) > 120 || relName == "" || len([]rune(relName)) > 200 {
		return nil, db.ErrInvalidRequest()
	}
	var comm *string
	if input.Community != nil {
		t := strings.TrimSpace(*input.Community)
		if t == "" || len([]rune(t)) > 200 {
			return nil, db.ErrInvalidRequest()
		}
		comm = &t
	}
	var notes *string
	if input.Notes != nil {
		t := strings.TrimSpace(*input.Notes)
		if len([]rune(t)) > 5000 {
			return nil, db.ErrInvalidRequest()
		}
		if t != "" {
			notes = &t
		}
	}
	relDeceased := false
	if input.RelativeDeceased != nil {
		relDeceased = *input.RelativeDeceased
	}

	if _, err := h.GetApplication(ctx, applicationID); err != nil {
		return nil, err
	}

	id := db.NewUUIDv7()
	sealedRelName, sealedComm, sealedNotes := relName, comm, notes
	if h.Crypto != nil {
		sealedRelName, err = h.Crypto.SealField(ctx, scope.OrgID, "family_links", "relative_name", id, relName)
		if err != nil {
			return nil, err
		}
		sealedComm, err = h.Crypto.SealOptionalField(ctx, scope.OrgID, "family_links", "community", id, comm)
		if err != nil {
			return nil, err
		}
		sealedNotes, err = h.Crypto.SealOptionalField(ctx, scope.OrgID, "family_links", "notes", id, notes)
		if err != nil {
			return nil, err
		}
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	created, err := scanFamilyLink(tx.QueryRow(ctx,
		`INSERT INTO family_links (
			id, organisation_id, application_id, requested_by_user_id,
			relationship, relative_name, community, notes, relative_deceased, status
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, 'requested')
		RETURNING `+familyLinkSelectCols,
		id, scope.OrgID, applicationID, tc.UserID,
		rel, sealedRelName, sealedComm, sealedNotes, relDeceased,
	))
	if err != nil {
		return nil, err
	}

	resID := created.ID
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "family_link.created",
		ResourceType: "family_link",
		ResourceID:   &resID,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data: map[string]any{
				"applicationId":    applicationID,
				"relationship":     rel,
				"relativeDeceased": relDeceased,
			},
			Allow: []string{"applicationId", "relationship", "relativeDeceased"},
		},
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	opened, err := h.openFamilyLink(ctx, scope.OrgID, created)
	if err != nil {
		return nil, err
	}
	return &opened, nil
}

func (h *Handler) decideFamilyLink(ctx context.Context, applicationID, linkID, nextStatus string, note *string) (*FamilyLink, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermFamilyLinkApprove); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	if err := scope.AssertWritable(); err != nil {
		return nil, err
	}

	var cleanNote *string
	if note != nil {
		t := strings.TrimSpace(*note)
		if len([]rune(t)) > 5000 {
			return nil, db.ErrInvalidRequest()
		}
		if t != "" {
			cleanNote = &t
		}
	}

	link, err := h.loadFamilyLink(ctx, scope, linkID)
	if err != nil {
		return nil, err
	}
	if link == nil || link.ApplicationID != applicationID {
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}
	if link.Status != "requested" {
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied, "This link is already decided.")
	}

	auditAction := "family_link.confirmed"
	if nextStatus == "disputed" {
		auditAction = "family_link.disputed"
	}

	// Separation of duties: the approver/disputer MUST be a different person than the requester.
	if err := permissions.AssertDifferentActor(tc.UserID, derefStr(link.RequestedByUserID)); err != nil {
		resID := linkID
		reason := "family_link.separation_of_duties"
		_, _ = audit.RecordAudit(ctx, h.Pool, audit.EventInput{
			Action:       auditAction,
			ResourceType: "family_link",
			ResourceID:   &resID,
			Result:       audit.ResultDenied,
			Reason:       &reason,
		})
		return nil, err
	}

	sealedNote := cleanNote
	if h.Crypto != nil {
		sealedNote, err = h.Crypto.SealOptionalField(ctx, scope.OrgID, "family_links", "decision_note", linkID, cleanNote)
		if err != nil {
			return nil, err
		}
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	updated, err := scanFamilyLink(tx.QueryRow(ctx,
		`UPDATE family_links
		 SET status = $1, decided_by_user_id = $2, decided_at = $3, decision_note = $4, updated_at = now()
		 WHERE organisation_id = $5 AND id = $6 AND status = 'requested' AND deleted_at IS NULL
		 RETURNING `+familyLinkSelectCols,
		nextStatus, tc.UserID, h.now(), sealedNote, scope.OrgID, linkID,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrConcurrencyConflict(familyLinkChangedMsg)
	}
	if err != nil {
		return nil, err
	}

	var auditReason *string
	if cleanNote != nil {
		r := "family_link.decision_note"
		auditReason = &r
	}
	resID := linkID
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       auditAction,
		ResourceType: "family_link",
		ResourceID:   &resID,
		Result:       audit.ResultSuccess,
		Reason:       auditReason,
		Before: &audit.MetaInput{
			Data:  map[string]any{"status": "requested"},
			Allow: []string{"status"},
		},
		After: &audit.MetaInput{
			Data:  map[string]any{"status": nextStatus},
			Allow: []string{"status"},
		},
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	opened, err := h.openFamilyLink(ctx, scope.OrgID, updated)
	if err != nil {
		return nil, err
	}
	return &opened, nil
}

// ApproveFamilyLink approves a requested family link (enforcing two-person SoD).
func (h *Handler) ApproveFamilyLink(ctx context.Context, applicationID, linkID string, note *string) (*FamilyLink, error) {
	return h.decideFamilyLink(ctx, applicationID, linkID, "approved", note)
}

// DisputeFamilyLink disputes a requested family link (enforcing two-person SoD).
func (h *Handler) DisputeFamilyLink(ctx context.Context, applicationID, linkID string, note *string) (*FamilyLink, error) {
	return h.decideFamilyLink(ctx, applicationID, linkID, "disputed", note)
}

// WithdrawFamilyLink allows the original requester to withdraw an undecided link.
func (h *Handler) WithdrawFamilyLink(ctx context.Context, applicationID, linkID string) (*FamilyLink, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermFamilyLinkRequest); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	if err := scope.AssertWritable(); err != nil {
		return nil, err
	}

	link, err := h.loadFamilyLink(ctx, scope, linkID)
	if err != nil {
		return nil, err
	}
	if link == nil || link.ApplicationID != applicationID {
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}
	if link.RequestedByUserID == nil || *link.RequestedByUserID != tc.UserID || link.Status != "requested" {
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	updated, err := scanFamilyLink(tx.QueryRow(ctx,
		`UPDATE family_links
		 SET status = 'withdrawn', updated_at = now()
		 WHERE organisation_id = $1 AND id = $2 AND status = 'requested' AND deleted_at IS NULL
		 RETURNING `+familyLinkSelectCols,
		scope.OrgID, linkID,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrConcurrencyConflict(familyLinkChangedMsg)
	}
	if err != nil {
		return nil, err
	}

	resID := linkID
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "family_link.removed",
		ResourceType: "family_link",
		ResourceID:   &resID,
		Result:       audit.ResultSuccess,
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	opened, err := h.openFamilyLink(ctx, scope.OrgID, updated)
	if err != nil {
		return nil, err
	}
	return &opened, nil
}

// UpdateFamilyLinkDeceased updates the cultural-safety deceased-person flag on
// an existing family link with full tenant isolation and audit logging.
func (h *Handler) UpdateFamilyLinkDeceased(ctx context.Context, applicationID, linkID string, relativeDeceased bool) (*FamilyLink, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if !CanReadFamilyLinks(tc) {
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePermissionDenied)
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	if err := scope.AssertWritable(); err != nil {
		return nil, err
	}
	if _, err := h.GetApplication(ctx, applicationID); err != nil {
		return nil, err
	}

	existing, err := h.loadFamilyLink(ctx, scope, linkID)
	if err != nil {
		return nil, err
	}
	if existing == nil || existing.ApplicationID != applicationID {
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	updated, err := scanFamilyLink(tx.QueryRow(ctx,
		`UPDATE family_links
		 SET relative_deceased = $1, updated_at = now()
		 WHERE organisation_id = $2 AND id = $3 AND application_id = $4 AND deleted_at IS NULL
		 RETURNING `+familyLinkSelectCols,
		relativeDeceased, scope.OrgID, linkID, applicationID,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}
	if err != nil {
		return nil, err
	}

	resID := linkID
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "family_link.updated",
		ResourceType: "family_link",
		ResourceID:   &resID,
		Result:       audit.ResultSuccess,
		Before: &audit.MetaInput{
			Data: map[string]any{
				"relativeDeceased": existing.RelativeDeceased,
			},
			Allow: []string{"relativeDeceased"},
		},
		After: &audit.MetaInput{
			Data: map[string]any{
				"applicationId":    applicationID,
				"relativeDeceased": updated.RelativeDeceased,
			},
			Allow: []string{"applicationId", "relativeDeceased"},
		},
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	opened, err := h.openFamilyLink(ctx, scope.OrgID, updated)
	if err != nil {
		return nil, err
	}
	return &opened, nil
}

// ---------------------------------------------------------------------------
// HTTP Handlers
// ---------------------------------------------------------------------------

func (h *Handler) handleListFamilyLinks(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	links, err := h.ListFamilyLinks(r.Context(), id)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	warning := DefaultDeceasedNameWarning
	if scope, err := db.ScopeFromContext(r.Context(), h.Pool); err == nil {
		warning = h.LoadDeceasedNameWarning(r.Context(), scope)
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"links":           links,
		"deceasedWarning": warning,
	})
}

func (h *Handler) handleRequestFamilyLink(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var input RequestFamilyLinkInput
	if err := decodeJSON(r, &input); err != nil {
		writeDomainError(w, r, err)
		return
	}
	link, err := h.RequestFamilyLink(r.Context(), id, input)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusCreated, map[string]any{"link": link})
}

func (h *Handler) handlePatchFamilyLink(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	linkID := chi.URLParam(r, "linkId")
	var req struct {
		Operation        string  `json:"operation"`
		Note             *string `json:"note"`
		RelativeDeceased *bool   `json:"relativeDeceased"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeDomainError(w, r, err)
		return
	}

	var (
		link *FamilyLink
		err  error
	)
	switch req.Operation {
	case "approve":
		link, err = h.ApproveFamilyLink(r.Context(), id, linkID, req.Note)
	case "dispute":
		link, err = h.DisputeFamilyLink(r.Context(), id, linkID, req.Note)
	case "withdraw":
		link, err = h.WithdrawFamilyLink(r.Context(), id, linkID)
	case "set_deceased":
		if req.RelativeDeceased == nil {
			writeDomainError(w, r, db.ErrInvalidRequest())
			return
		}
		link, err = h.UpdateFamilyLinkDeceased(r.Context(), id, linkID, *req.RelativeDeceased)
	default:
		writeDomainError(w, r, db.ErrInvalidRequest())
		return
	}
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"link": link})
}
