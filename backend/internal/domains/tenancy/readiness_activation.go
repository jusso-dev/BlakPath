package tenancy

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
)

// ReadinessItem defines one human-attested onboarding readiness item.
type ReadinessItem struct {
	Key        string  `json:"key"`
	Label      string  `json:"label"`
	Complete   bool    `json:"complete"`
	RecordedAt *string `json:"recordedAt"`
}

// ReadinessChecklist is the versioned JSONB shape stored in organisation_settings.readiness_checklist.
type ReadinessChecklist struct {
	Version int             `json:"version"`
	Items   []ReadinessItem `json:"items"`
}

var defaultReadinessDefs = []struct {
	Key   string
	Label string
}{
	{Key: "consent_wording", Label: "Consent wording has been recorded by the organisation"},
	{Key: "evidence_requirements", Label: "Evidence requirements have been recorded as guidance. Nothing is decided automatically"},
	{Key: "teams", Label: "Intake, casework and committee teams have been created"},
	{Key: "administrator_mfa", Label: "The first administrator has enrolled a passkey or authenticator app"},
	{Key: "escalation_contacts", Label: "Escalation and privacy contacts have been recorded"},
}

func isKnownReadinessKey(k string) bool {
	for _, d := range defaultReadinessDefs {
		if d.Key == k {
			return true
		}
	}
	return false
}

func initialReadinessChecklist() ReadinessChecklist {
	items := make([]ReadinessItem, len(defaultReadinessDefs))
	for i, d := range defaultReadinessDefs {
		items[i] = ReadinessItem{Key: d.Key, Label: d.Label, Complete: false, RecordedAt: nil}
	}
	return ReadinessChecklist{Version: 1, Items: items}
}

func parseReadinessChecklist(raw []byte) *ReadinessChecklist {
	if len(raw) == 0 || string(raw) == "null" {
		c := initialReadinessChecklist()
		return &c
	}
	var c ReadinessChecklist
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil
	}
	if c.Version != 1 || len(c.Items) != len(defaultReadinessDefs) {
		return nil
	}
	seen := make(map[string]bool, len(c.Items))
	for _, item := range c.Items {
		if !isKnownReadinessKey(item.Key) || seen[item.Key] {
			return nil
		}
		seen[item.Key] = true
	}
	return &c
}

func isChecklistComplete(c *ReadinessChecklist) bool {
	if c == nil {
		return false
	}
	for _, d := range defaultReadinessDefs {
		found := false
		for _, item := range c.Items {
			if item.Key == d.Key && item.Complete {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func (h *Handler) handleGetReadiness(w http.ResponseWriter, r *http.Request) {
	tc, err := requirePerm(r.Context(), permissions.PermTenantConfigure)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	ctx := r.Context()
	var (
		orgStatus          string
		checklistRaw       []byte
		agreementRef       *string
		agreementSignedAt  *time.Time
		keyStatus          *string
		keyValidationState *string
	)
	err = h.Pool.QueryRow(ctx, `
		SELECT o.status,
		       s.readiness_checklist,
		       s.agreement_reference,
		       s.agreement_signed_at,
		       k.status::text,
		       k.validation_status::text
		FROM organisations o
		LEFT JOIN organisation_settings s ON s.organisation_id = o.id
		LEFT JOIN organisation_keys k ON k.organisation_id = o.id
		WHERE o.id = $1
		LIMIT 1
	`, tc.OrganisationID).Scan(
		&orgStatus, &checklistRaw, &agreementRef, &agreementSignedAt, &keyStatus, &keyValidationState,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	checklist := parseReadinessChecklist(checklistRaw)
	keyValidated := keyStatus != nil && *keyStatus == "active" && keyValidationState != nil && *keyValidationState == "passed"
	agreementRecorded := agreementRef != nil && strings.TrimSpace(*agreementRef) != "" && agreementSignedAt != nil && !agreementSignedAt.IsZero()

	blockers := make([]string, 0)
	if orgStatus != "onboarding" {
		blockers = append(blockers, "not_onboarding")
	}
	if !keyValidated {
		blockers = append(blockers, "key_not_validated")
	}
	if !isChecklistComplete(checklist) {
		blockers = append(blockers, "checklist_incomplete")
	}
	if !agreementRecorded {
		blockers = append(blockers, "agreement_missing")
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"status":             orgStatus,
		"checklist":          checklist,
		"agreementRecorded":  agreementRecorded,
		"activationAllowed":  len(blockers) == 0,
		"activationBlockers": blockers,
	})
}

func (h *Handler) handlePatchReadiness(w http.ResponseWriter, r *http.Request) {
	tc, err := requirePerm(r.Context(), permissions.PermTenantConfigure)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	_, scope, err := requireWritableScope(r.Context(), h.Pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	var req struct {
		Item     string `json:"item"`
		Complete *bool  `json:"complete"`
	}
	if err := decodeJSON(r, &req); err != nil || req.Item == "" || len(req.Item) > 80 || req.Complete == nil {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	if !isKnownReadinessKey(req.Item) {
		middleware.WriteError(w, r, db.NewAppError(http.StatusBadRequest, "UNKNOWN_CHECKLIST_ITEM", "Unknown readiness item."))
		return
	}

	ctx := r.Context()
	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var slug string
	var checklistRaw []byte
	err = tx.QueryRow(ctx, `
		SELECT o.slug, s.readiness_checklist
		FROM organisations o
		LEFT JOIN organisation_settings s ON s.organisation_id = o.id
		WHERE o.id = $1
		LIMIT 1
	`, tc.OrganisationID).Scan(&slug, &checklistRaw)
	if errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	checklist := parseReadinessChecklist(checklistRaw)
	if checklist == nil {
		middleware.WriteError(w, r, db.NewAppError(http.StatusConflict, "CHECKLIST_UNREADABLE", "Readiness checklist is unreadable and was left unchanged."))
		return
	}

	now := h.now()
	ts := audit.ToISOTimestamp(now)
	for i := range checklist.Items {
		if checklist.Items[i].Key == req.Item {
			checklist.Items[i].Complete = *req.Complete
			if *req.Complete {
				checklist.Items[i].RecordedAt = &ts
			} else {
				checklist.Items[i].RecordedAt = nil
			}
		}
	}

	encoded, err := json.Marshal(checklist)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	_, err = tx.Exec(ctx, `
		INSERT INTO organisation_settings (id, organisation_id, readiness_checklist, created_at, updated_at)
		VALUES ($1, $2, $3::jsonb, $4, $4)
		ON CONFLICT (organisation_id) DO UPDATE
		SET readiness_checklist = EXCLUDED.readiness_checklist,
		    updated_at = EXCLUDED.updated_at
	`, db.NewUUIDv7(), tc.OrganisationID, string(encoded), now)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	orgID := tc.OrganisationID
	_, err = audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "admin.readiness_recorded",
		ResourceType: "organisation_settings",
		ResourceID:   &orgID,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data: map[string]any{
				"item":     req.Item,
				"complete": *req.Complete,
				"slug":     slug,
			},
			Allow: []string{"item", "complete", "slug"},
		},
	})
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]any{"checklist": checklist})
}

func (h *Handler) handleActivateOrganisation(w http.ResponseWriter, r *http.Request) {
	tc, err := requirePerm(r.Context(), permissions.PermTenantConfigure)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	_, scope, err := requireWritableScope(r.Context(), h.Pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	ctx := r.Context()
	var keyStatus, validationStatus string
	err = h.Pool.QueryRow(ctx, `
		SELECT status::text, validation_status::text
		FROM organisation_keys
		WHERE organisation_id = $1
		LIMIT 1
	`, tc.OrganisationID).Scan(&keyStatus, &validationStatus)
	if err != nil || keyStatus != "active" || validationStatus != "passed" {
		middleware.WriteError(w, r, db.NewAppError(http.StatusConflict, "KEY_NOT_VALIDATED", "Organisation cannot become active"))
		return
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var updatedID, updatedStatus string
	err = tx.QueryRow(ctx, `
		UPDATE organisations
		SET status = 'active', updated_at = $1
		WHERE id = $2 AND status IN ('draft', 'onboarding', 'active')
		RETURNING id, status::text
	`, h.now(), tc.OrganisationID).Scan(&updatedID, &updatedStatus)
	if errors.Is(err, pgx.ErrNoRows) || updatedStatus != "active" {
		middleware.WriteError(w, r, db.NewAppError(http.StatusConflict, "KEY_NOT_VALIDATED", "Organisation cannot become active"))
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	reason := "activated"
	_, err = audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "admin.organisation_updated",
		ResourceType: "organisation",
		ResourceID:   &updatedID,
		Result:       audit.ResultSuccess,
		Reason:       &reason,
		After: &audit.MetaInput{
			Data:  map[string]any{"status": "active"},
			Allow: []string{"status"},
		},
	})
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"organisation": map[string]string{
			"id":     updatedID,
			"status": "active",
		},
	})
}
