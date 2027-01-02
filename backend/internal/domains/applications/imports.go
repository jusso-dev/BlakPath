package applications

import (
	"context"
	"net/http"
	"strings"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
)

// ImportFailure reports a client-safe validation or creation failure for one row.
type ImportFailure struct {
	Index int    `json:"index"`
	Error string `json:"error"`
}

// ImportResult is returned by POST /api/imports/applications.
type ImportResult struct {
	DryRun   bool            `json:"dryRun"`
	Total    int             `json:"total"`
	Created  int             `json:"created"`
	Skipped  int             `json:"skipped"`
	Failures []ImportFailure `json:"failures"`
}

// ImportApplicationsInput validates a batch of up to 100 legacy intake rows.
type ImportApplicationsInput struct {
	Rows   []CreateApplicationInput `json:"rows"`
	DryRun bool                     `json:"dryRun"`
}

func validateImportRow(row CreateApplicationInput) error {
	if _, err := validateApplicantName(row.ApplicantName); err != nil {
		return err
	}
	if _, err := validateExternalRef(row.ExternalReference); err != nil {
		return err
	}
	if row.Priority != "" && !IsValidPriority(row.Priority) {
		return db.ErrInvalidRequest()
	}
	if row.ApplicantUserID != nil && *row.ApplicantUserID != "" && !db.IsUUID(*row.ApplicantUserID) {
		return db.ErrInvalidRequest()
	}
	if row.ClientID != nil && *row.ClientID != "" && !db.IsUUID(*row.ClientID) {
		return db.ErrInvalidRequest()
	}
	return nil
}

func clientSafeRowError(err error) string {
	if _, ok := permissions.IsAuthorizationError(err); ok {
		return "Not permitted for this row."
	}
	if appErr, ok := db.AsAppError(err); ok {
		if appErr.HTTPStatus == 400 {
			return "Row contains invalid fields."
		}
		if appErr.HTTPStatus == 403 {
			return "Not permitted for this row."
		}
	}
	return "Could not import this row."
}

// RunApplicationImport validates and optionally imports up to 100 legacy draft
// applications. Staff-only: refuses applicant-only roles. Idempotent when rows
// supply externalReference.
func (h *Handler) RunApplicationImport(ctx context.Context, input ImportApplicationsInput) (*ImportResult, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermApplicationCreate); err != nil {
		return nil, err
	}
	// Staff-only: bulk legacy intake is never permitted for applicant-only roles.
	if isApplicantOnlyRoleSet(tc.Roles) {
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}
	if len(input.Rows) < 1 || len(input.Rows) > 100 {
		return nil, db.ErrInvalidRequest()
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	if !input.DryRun {
		if err := scope.AssertWritable(); err != nil {
			return nil, err
		}
	}

	// Validate batch structure up front only when not dryRun? Wait: in TS
	// importBatchSchema validates rows up front, EXCEPT dryRun also allows
	// per-row validation reporting! Let's check: when dryRun is true we report
	// invalid rows in Failures without aborting the batch; when dryRun is false
	// we also validate each row through CreateApplication (or reject invalid
	// batch-level fields). Let's pre-collect valid external references first.
	extRefSet := make(map[string]bool)
	extRefs := make([]string, 0)
	for _, row := range input.Rows {
		if row.ExternalReference != nil {
			trimmed := strings.TrimSpace(*row.ExternalReference)
			if trimmed != "" && !extRefSet[trimmed] {
				extRefSet[trimmed] = true
				extRefs = append(extRefs, trimmed)
			}
		}
	}

	seenRefs := make(map[string]bool)
	if len(extRefs) > 0 {
		rows, err := scope.Query(ctx,
			`SELECT external_reference
			 FROM applications
			 WHERE organisation_id = $1
			   AND external_reference = ANY($2::text[])
			   AND deleted_at IS NULL`,
			scope.OrgID, extRefs,
		)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var ref *string
			if err := rows.Scan(&ref); err != nil {
				rows.Close()
				return nil, err
			}
			if ref != nil && *ref != "" {
				seenRefs[*ref] = true
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}

	failures := make([]ImportFailure, 0)
	created := 0
	skipped := 0

	for i, row := range input.Rows {
		if err := validateImportRow(row); err != nil {
			failures = append(failures, ImportFailure{
				Index: i,
				Error: clientSafeRowError(err),
			})
			continue
		}

		extRef := ""
		if row.ExternalReference != nil {
			extRef = strings.TrimSpace(*row.ExternalReference)
		}

		if input.DryRun {
			if extRef != "" {
				if seenRefs[extRef] {
					skipped++
				} else {
					seenRefs[extRef] = true
				}
			}
			continue
		}

		if extRef != "" && seenRefs[extRef] {
			skipped++
			continue
		}

		if _, err := h.CreateApplication(ctx, row); err != nil {
			if appErr, ok := db.AsAppError(err); ok && appErr.Code == "EXTERNAL_REFERENCE_CONFLICT" && extRef != "" {
				seenRefs[extRef] = true
				skipped++
				continue
			}
			failures = append(failures, ImportFailure{
				Index: i,
				Error: clientSafeRowError(err),
			})
			continue
		}
		created++
		if extRef != "" {
			seenRefs[extRef] = true
		}
	}

	auditResult := audit.ResultSuccess
	if len(failures) > 0 {
		auditResult = audit.ResultFailure
	}
	auditReason := "import.committed"
	if input.DryRun {
		auditReason = "import.dry_run"
	}
	auditData := map[string]any{
		"created": created,
		"total":   len(input.Rows),
	}
	auditAllow := []string{"created", "total"}
	if len(extRefs) > 0 {
		auditData["skipped"] = skipped
		auditAllow = append(auditAllow, "skipped")
	}

	if _, err := audit.RecordAudit(ctx, h.Pool, audit.EventInput{
		Action:       "import.completed",
		ResourceType: "import",
		Result:       auditResult,
		Reason:       &auditReason,
		After:        &audit.MetaInput{Data: auditData, Allow: auditAllow},
	}); err != nil {
		return nil, err
	}

	return &ImportResult{
		DryRun:   input.DryRun,
		Total:    len(input.Rows),
		Created:  created,
		Skipped:  skipped,
		Failures: failures,
	}, nil
}

func (h *Handler) handleImportApplications(w http.ResponseWriter, r *http.Request) {
	var input ImportApplicationsInput
	if err := decodeJSON(r, &input); err != nil {
		writeDomainError(w, r, err)
		return
	}
	res, err := h.RunApplicationImport(r.Context(), input)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusCreated, res)
}
