package pagedata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/correspondence"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/governance"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
)

// --- 1. Audit Trail ---

func (h *Handler) handleAudit(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if !hasPerm(tc, permissions.PermAuditView) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if h.deps.Governance == nil {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	q := r.URL.Query()
	page, err := h.deps.Governance.ListAuditLog(ctx, governance.AuditLogQuery{
		Case:       q.Get("case"),
		User:       q.Get("user"),
		Action:     q.Get("action"),
		From:       q.Get("from"),
		To:         q.Get("to"),
		BreakGlass: q.Get("breakGlass"),
		Denials:    q.Get("denials"),
		Limit:      q.Get("limit"),
		Offset:     q.Get("offset"),
	})
	if err != nil {
		if appErr, ok := db.AsAppError(err); ok && appErr.HTTPStatus == http.StatusBadRequest {
			middleware.WriteJSON(w, http.StatusOK, map[string]any{"invalid": true})
			return
		}
		writeDomainError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"page": page})
}

// --- 2. Monthly Audit Review ---

func (h *Handler) handleAuditReview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if !hasPerm(tc, permissions.PermAuditView) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if h.deps.Governance == nil {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	reviews, err := h.deps.Governance.ViewAuditChecklist(ctx)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"reviews": reviews,
		"period":  h.now().Format("2006-01"),
	})
}

// --- 3. Consents ---

func (h *Handler) handleConsents(w http.ResponseWriter, r *http.Request) {
	tc, err := db.RequireTenantContext(r.Context())
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if !hasAnyPerm(tc, consentReadPerms...) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"canWrite": hasAnyPerm(tc, consentWritePerms...),
	})
}

// --- 4. Imports ---

func (h *Handler) handleImports(w http.ResponseWriter, r *http.Request) {
	tc, err := db.RequireTenantContext(r.Context())
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if !hasPerm(tc, permissions.PermApplicationCreate) || isApplicantOnlyRoleSet(tc.Roles) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"allowed": true,
	})
}

// --- 5. Reports ---

func (h *Handler) handleReports(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if !hasAnyPerm(tc, permissions.PermReportView, permissions.PermReportExport) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if h.deps.Governance == nil {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	rows, err := h.deps.Governance.ListExports(ctx)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	items := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		items = append(items, map[string]any{
			"id":        row.ID,
			"type":      row.Type,
			"status":    row.Status,
			"createdAt": formatTimeISO(row.CreatedAt),
			"rowCount":  row.RowCount,
		})
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"items":     items,
		"canExport": hasPerm(tc, permissions.PermReportExport),
	})
}

// --- 6. Representatives ---

func (h *Handler) handleRepresentatives(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if !hasAnyPerm(tc, representativeListPerms...) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if h.deps.Governance == nil {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	rows, err := h.deps.Governance.ListRepresentativeAuthorisations(ctx)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	items := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		items = append(items, map[string]any{
			"id":                   row.ID,
			"subjectUserId":        row.SubjectUserID,
			"representativeUserId": row.RepresentativeUserID,
			"purpose":              row.Purpose,
			"status":               row.Status,
			"expiresAt":            formatOptTimeISO(row.ExpiresAt),
			"consentRecordId":      row.ConsentRecordID,
		})
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"items": items,
	})
}

// --- 7. Rights Requests ---

var (
	validRightsTypes = map[string]bool{
		"access": true, "correction": true, "complaint": true, "consent_withdrawal": true,
	}
	validRightsStatuses = map[string]bool{
		"open": true, "received": true, "in_progress": true, "completed": true, "refused": true, "withdrawn": true,
	}
	validRightsDue = map[string]bool{
		"overdue": true, "due_soon": true,
	}
)

func (h *Handler) handleRightsRequests(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if !hasAnyPerm(tc, rightsRequestPerms...) || !hasAnyPerm(tc, rightsRequestCaseReadPerms...) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if h.deps.Governance == nil {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	qp := r.URL.Query()
	var filters governance.RightsRequestFilters
	filtersOut := map[string]string{}
	if v := strings.TrimSpace(qp.Get("type")); validRightsTypes[v] {
		filters.Type = v
		filtersOut["type"] = v
	}
	if v := strings.TrimSpace(qp.Get("status")); validRightsStatuses[v] {
		filters.Status = v
		filtersOut["status"] = v
	}
	if v := strings.TrimSpace(qp.Get("due")); validRightsDue[v] {
		filters.Due = v
		filtersOut["due"] = v
	}

	reg, err := h.deps.Governance.ListRightsRequests(ctx, filters)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	clients, err := h.deps.Governance.ListRightsRequestClients(ctx)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"items":     reg.Items,
		"truncated": reg.Truncated,
		"filters":   filtersOut,
		"clients":   clients,
		"today":     sydneyTodayDate(h.now()),
	})
}

// --- 8. Settings: API Keys ---

func (h *Handler) handleSettingsAPIKeys(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if !hasPerm(tc, permissions.PermTenantConfigure) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	scope, err := db.ScopeFromContext(ctx, h.deps.Pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	rows, err := scope.Query(ctx, `
		SELECT id, name, prefix, scopes, expires_at, revoked_at, created_at
		FROM api_keys
		WHERE organisation_id = $1
		ORDER BY created_at DESC
	`, scope.OrgID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer rows.Close()

	items := make([]map[string]any, 0)
	for rows.Next() {
		var (
			id, name, prefix string
			scopesRaw        []byte
			expiresAt        *time.Time
			revokedAt        *time.Time
			createdAt        time.Time
		)
		if err := rows.Scan(&id, &name, &prefix, &scopesRaw, &expiresAt, &revokedAt, &createdAt); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		scopes := make([]string, 0)
		if len(scopesRaw) > 0 {
			_ = json.Unmarshal(scopesRaw, &scopes)
		}
		items = append(items, map[string]any{
			"id":        id,
			"name":      name,
			"prefix":    prefix,
			"scopes":    scopes,
			"expiresAt": formatOptTimeISO(expiresAt),
			"revokedAt": formatOptTimeISO(revokedAt),
			"createdAt": formatTimeISO(createdAt),
		})
	}
	if err := rows.Err(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	type scopeOption struct {
		Key         string `json:"key"`
		Description string `json:"description"`
	}
	scopeOptions := make([]scopeOption, 0, len(tc.Permissions))
	for k, held := range tc.Permissions {
		if !held {
			continue
		}
		if def, ok := permissions.GetPermission(k); ok {
			scopeOptions = append(scopeOptions, scopeOption{
				Key:         string(def.Key),
				Description: def.Description,
			})
		}
	}
	sort.Slice(scopeOptions, func(i, j int) bool {
		return strings.ToLower(scopeOptions[i].Description) < strings.ToLower(scopeOptions[j].Description)
	})

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"items":  items,
		"scopes": scopeOptions,
	})
}

// --- 9. Settings: Break-Glass ---

func (h *Handler) handleSettingsBreakGlass(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if !hasPerm(tc, permissions.PermBreakGlassApprove) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if h.deps.Governance == nil {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	rows, err := h.deps.Governance.ListBreakGlassRequests(ctx)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	items := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		items = append(items, map[string]any{
			"id":                row.ID,
			"status":            row.Status,
			"supportCaseRef":    row.SupportCaseRef,
			"purpose":           row.Purpose,
			"scope":             row.Scope,
			"expiresAt":         formatOptTimeISO(row.ExpiresAt),
			"activatedAt":       formatOptTimeISO(row.ActivatedAt),
			"reviewDueAt":       formatOptTimeISO(row.ReviewDueAt),
			"reviewedAt":        formatOptTimeISO(row.ReviewedAt),
			"reviewNotes":       row.ReviewNotes,
			"requestedByUserId": row.RequestedByUserID,
		})
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"items": items,
	})
}

// --- 10. Settings: Certificate Template ---

func (h *Handler) handleSettingsCertificate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if !hasPerm(tc, permissions.PermTenantConfigure) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if h.deps.Certificates == nil {
		middleware.WriteJSON(w, http.StatusOK, map[string]any{
			"initial":  nil,
			"template": nil,
		})
		return
	}
	tmpl, err := h.deps.Certificates.GetCertificateTemplate(ctx)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"initial":  tmpl,
		"template": tmpl,
	})
}

// --- 11. Settings: Correspondence Templates ---

func (h *Handler) handleSettingsCorrespondence(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if !hasPerm(tc, permissions.PermCorrespondenceManageTemplates) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if h.deps.Correspondence == nil {
		middleware.WriteJSON(w, http.StatusOK, map[string]any{
			"state":     "ok",
			"templates": []any{},
		})
		return
	}
	rows, err := h.deps.Correspondence.ListTemplates(ctx)
	if err != nil {
		if isTenantKeyError(err) {
			middleware.WriteJSON(w, http.StatusOK, map[string]any{
				"state":  "locked",
				"locked": true,
			})
			return
		}
		writeDomainError(w, r, err)
		return
	}
	items := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		items = append(items, map[string]any{
			"id":              row.ID,
			"name":            row.Name,
			"kind":            row.Kind,
			"subjectTemplate": row.SubjectTemplate,
			"bodyTemplate":    row.BodyTemplate,
			"active":          row.Active,
			"revision":        correspondence.TemplateRevision(row.Name, row.SubjectTemplate, row.BodyTemplate, row.Active),
		})
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"state":     "ok",
		"templates": items,
	})
}

// --- 12. Settings: Encryption Keys (Key Custody) ---

var keyStatusLabels = map[string]string{
	"active":             "Active",
	"disabled":           "Disabled",
	"pending_deletion":   "Pending deletion",
	"unavailable":        "Unavailable",
	"pending_validation": "Awaiting validation",
}

var keyActionSummaries = map[string]string{
	"key.registered":        "Key registered",
	"key.rotated":           "Key rotated",
	"key.status_changed":    "Status changed",
	"key.unavailable":       "KMS refused the key",
	"key.health_checked":    "Health check",
	"key.validation_passed": "Key validated",
	"key.validation_failed": "Key validation failed",
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

func buildCloudTrailLinks(kmsKeyARN, orgID, custodyMode, region, accountID string) map[string]any {
	consoleURL := fmt.Sprintf(
		"https://%s.console.aws.amazon.com/cloudtrailv2/home?region=%s#/events?ResourceName=%s",
		region, region, url.QueryEscape(kmsKeyARN),
	)
	filter := `.Events[].CloudTrailEvent | fromjson` +
		fmt.Sprintf(` | select(.requestParameters.encryptionContext.org_id == "%s")`, orgID) +
		` | {eventTime, eventName, principal: .userIdentity.arn,` +
		` purpose: .requestParameters.encryptionContext.purpose}`
	cliCommand := strings.Join([]string{
		fmt.Sprintf("aws cloudtrail lookup-events --region %s", region),
		fmt.Sprintf("--lookup-attributes AttributeKey=ResourceName,AttributeValue=%s", kmsKeyARN),
		fmt.Sprintf("--output json | jq -c %s", shellQuote(filter)),
	}, " ")

	return map[string]any{
		"region":         region,
		"accountId":      accountID,
		"clientCanQuery": custodyMode != "blakpath_managed",
		"consoleUrl":     consoleURL,
		"cliCommand":     cliCommand,
	}
}

func (h *Handler) handleSettingsEncryptionKeys(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sess, err := h.requireSession(ctx, r)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	// 10-minute step-up check (matches requireRecentAuth(STEP_UP_WINDOWS.sensitiveAction)).
	authAt := sess.CreatedAt
	if sess.LastAuthenticatedAt != nil && !sess.LastAuthenticatedAt.IsZero() {
		authAt = *sess.LastAuthenticatedAt
	}
	if middleware.IsAuthenticationStale(authAt, middleware.StepUpWindows.SensitiveAction, h.now()) {
		middleware.WriteJSON(w, http.StatusOK, map[string]any{
			"state": "step_up_required",
		})
		return
	}

	tc, ok := db.GetTenantContext(ctx)
	if !ok {
		if h.deps.Auth == nil {
			middleware.WriteJSON(w, http.StatusOK, map[string]any{"state": "forbidden"})
			return
		}
		tc, err = h.deps.Auth.ResolveTenantContext(ctx, r, sess)
		if err != nil {
			middleware.WriteJSON(w, http.StatusOK, map[string]any{"state": "forbidden"})
			return
		}
		ctx = db.WithTenantContext(ctx, tc)
	}

	if !hasPerm(tc, permissions.PermTenantConfigure) {
		reason := string(permissions.ErrCodePermissionDenied)
		_, _ = audit.RecordAudit(ctx, h.deps.Pool, audit.EventInput{
			Action:       "key.viewed",
			ResourceType: "organisation_key",
			Result:       audit.ResultDenied,
			Reason:       &reason,
		})
		middleware.WriteJSON(w, http.StatusOK, map[string]any{
			"state": "forbidden",
		})
		return
	}

	var (
		keyID       string
		orgID       string
		custodyMode string
		kmsKeyARN   string
		keyVersion  int
		status      string
		createdAt   time.Time
		rotatedAt   *time.Time
		escrow      bool
	)
	err = h.deps.Pool.QueryRow(ctx, `
		SELECT id, organisation_id, custody_mode::text, kms_key_arn, key_version,
		       status::text, created_at, rotated_at, escrow
		FROM organisation_keys
		WHERE organisation_id = $1
		LIMIT 1
	`, tc.OrganisationID).Scan(
		&keyID, &orgID, &custodyMode, &kmsKeyARN, &keyVersion,
		&status, &createdAt, &rotatedAt, &escrow,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		_, _ = audit.RecordAudit(ctx, h.deps.Pool, audit.EventInput{
			Action:       "key.viewed",
			ResourceType: "organisation_key",
			ResourceID:   nil,
			Result:       audit.ResultSuccess,
		})
		middleware.WriteJSON(w, http.StatusOK, map[string]any{
			"state":    "no_key",
			"overview": nil,
		})
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	_, _ = audit.RecordAudit(ctx, h.deps.Pool, audit.EventInput{
		Action:       "key.viewed",
		ResourceType: "organisation_key",
		ResourceID:   &keyID,
		Result:       audit.ResultSuccess,
	})

	// Load platform-chain key events (newest first, max 50).
	evRows, err := h.deps.Pool.Query(ctx, `
		SELECT ae.id, ae.action, ae.timestamp, ae.result::text, ae.reason, u.name, ae.after_meta
		FROM audit_events ae
		LEFT JOIN users u ON u.id = ae.actor_user_id
		WHERE ae.organisation_id IS NULL
		  AND ae.resource_type = 'organisation_key'
		  AND ae.resource_id = $1
		ORDER BY ae.timestamp DESC, ae.id DESC
		LIMIT 50
	`, keyID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	history := make([]map[string]any, 0)
	var lastHealthCheck map[string]any
	for evRows.Next() {
		var (
			evID, action, result string
			ts                   time.Time
			reason, actorName    *string
			afterMetaRaw         []byte
		)
		if err := evRows.Scan(&evID, &action, &ts, &result, &reason, &actorName, &afterMetaRaw); err != nil {
			evRows.Close()
			middleware.WriteError(w, r, err)
			return
		}
		var meta map[string]any
		if len(afterMetaRaw) > 0 {
			_ = json.Unmarshal(afterMetaRaw, &meta)
		}

		if lastHealthCheck == nil && action == "key.health_checked" {
			lastHealthCheck = map[string]any{
				"at":     formatTimeISO(ts),
				"ok":     result == "success",
				"detail": reason,
			}
		}

		base := keyActionSummaries[action]
		if base == "" {
			base = action
		}
		summary := base
		if action == "key.status_changed" {
			if st, ok := meta["status"].(string); ok {
				if lbl, ok := keyStatusLabels[st]; ok {
					summary = base + " to " + strings.ToLower(lbl)
				}
			}
		} else if action == "key.health_checked" {
			if result == "success" {
				summary = base + " passed"
			} else {
				summary = base + " failed"
			}
		}

		actor := "BlakPath system"
		if actorName != nil && strings.TrimSpace(*actorName) != "" {
			actor = *actorName
		}

		var evKeyVersion *int
		if kv, ok := meta["keyVersion"].(float64); ok {
			v := int(kv)
			evKeyVersion = &v
		}

		history = append(history, map[string]any{
			"id":         evID,
			"at":         formatTimeISO(ts),
			"summary":    summary,
			"result":     result,
			"detail":     reason,
			"actor":      actor,
			"keyVersion": evKeyVersion,
		})
	}
	evRows.Close()
	if err := evRows.Err(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	// If latest health check wasn't in the top 50 events, check explicitly.
	if lastHealthCheck == nil {
		var ts time.Time
		var result string
		var reason *string
		hcErr := h.deps.Pool.QueryRow(ctx, `
			SELECT timestamp, result::text, reason
			FROM audit_events
			WHERE organisation_id IS NULL
			  AND resource_type = 'organisation_key'
			  AND resource_id = $1
			  AND action = 'key.health_checked'
			ORDER BY timestamp DESC, id DESC
			LIMIT 1
		`, keyID).Scan(&ts, &result, &reason)
		if hcErr == nil {
			lastHealthCheck = map[string]any{
				"at":     formatTimeISO(ts),
				"ok":     result == "success",
				"detail": reason,
			}
		}
	}

	region, accountID, parseErr := crypto.ParseKeyARN(kmsKeyARN)
	if parseErr != nil {
		region = "ap-southeast-2"
		accountID = "000000000000"
	}

	overview := map[string]any{
		"organisationId":  orgID,
		"custodyMode":     custodyMode,
		"kmsKeyArn":       kmsKeyARN,
		"keyAccountId":    accountID,
		"keyRegion":       region,
		"keyVersion":      keyVersion,
		"status":          status,
		"registeredAt":    formatTimeISO(createdAt),
		"rotatedAt":       formatOptTimeISO(rotatedAt),
		"lastHealthCheck": lastHealthCheck,
		"escrow": map[string]any{
			"enrolled":       escrow || custodyMode == "client_owned_escrow",
			"custodianNames": nil,
		},
		"cloudTrail": buildCloudTrailLinks(kmsKeyARN, orgID, custodyMode, region, accountID),
		"history":    history,
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"state":    "ok",
		"overview": overview,
	})
}

// --- 13. Settings: Organisation ---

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

type readinessItem struct {
	Key        string  `json:"key"`
	Label      string  `json:"label"`
	Complete   bool    `json:"complete"`
	RecordedAt *string `json:"recordedAt"`
}

type readinessChecklist struct {
	Version int             `json:"version"`
	Items   []readinessItem `json:"items"`
}

func initialReadinessChecklist() *readinessChecklist {
	items := make([]readinessItem, len(defaultReadinessDefs))
	for i, d := range defaultReadinessDefs {
		items[i] = readinessItem{Key: d.Key, Label: d.Label, Complete: false, RecordedAt: nil}
	}
	return &readinessChecklist{Version: 1, Items: items}
}

func parseReadinessChecklist(raw []byte) *readinessChecklist {
	if len(raw) == 0 || string(raw) == "null" {
		return initialReadinessChecklist()
	}
	var c readinessChecklist
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil
	}
	if c.Version != 1 || len(c.Items) != len(defaultReadinessDefs) {
		return nil
	}
	return &c
}

func decodeOptionalJSON(raw []byte) any {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil
	}
	return v
}

func normalizeTerminology(raw any) any {
	m, ok := raw.(map[string]any)
	if !ok {
		return raw
	}
	legacy, hasLegacy := m["deceasedNameWarning"]
	if !hasLegacy {
		return raw
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		if k == "deceasedNameWarning" {
			if _, exists := m["deceased_name_warning"]; !exists {
				if s, ok := legacy.(string); ok && strings.TrimSpace(s) != "" {
					out["deceased_name_warning"] = s
				}
			}
			continue
		}
		out[k] = v
	}
	return out
}

func (h *Handler) handleSettingsOrganisation(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if !hasPerm(tc, permissions.PermTenantConfigure) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	var (
		term, brand, pubG, eligG, evid, cons, ret, esc, checklistRaw []byte
	)
	err = h.deps.Pool.QueryRow(ctx, `
		SELECT terminology, branding, public_guidance, eligibility_guidance,
		       evidence_requirements, consent_wording, retention_defaults,
		       escalation_contacts, readiness_checklist
		FROM organisation_settings
		WHERE organisation_id = $1
		LIMIT 1
	`, tc.OrganisationID).Scan(
		&term, &brand, &pubG, &eligG, &evid, &cons, &ret, &esc, &checklistRaw,
	)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, err)
		return
	}

	settings := map[string]any{
		"terminology":          normalizeTerminology(decodeOptionalJSON(term)),
		"branding":             decodeOptionalJSON(brand),
		"publicGuidance":       decodeOptionalJSON(pubG),
		"eligibilityGuidance":  decodeOptionalJSON(eligG),
		"evidenceRequirements": decodeOptionalJSON(evid),
		"consentWording":       decodeOptionalJSON(cons),
		"retentionDefaults":    decodeOptionalJSON(ret),
		"escalationContacts":   decodeOptionalJSON(esc),
	}
	checklist := parseReadinessChecklist(checklistRaw)

	dRows, err := h.deps.Pool.Query(ctx, `
		SELECT id, domain, verified, verification_token
		FROM organisation_domains
		WHERE organisation_id = $1
		ORDER BY domain ASC
	`, tc.OrganisationID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer dRows.Close()

	domains := make([]map[string]any, 0)
	for dRows.Next() {
		var id, domain string
		var verified bool
		var tok *string
		if err := dRows.Scan(&id, &domain, &verified, &tok); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		var dns any
		if !verified && tok != nil && *tok != "" {
			dns = map[string]string{
				"type":  "TXT",
				"host":  "_blakpath-verify." + domain,
				"value": "blakpath-verify=" + *tok,
			}
		}
		domains = append(domains, map[string]any{
			"id":       id,
			"domain":   domain,
			"verified": verified,
			"dns":      dns,
		})
	}
	if err := dRows.Err(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"organisationId": tc.OrganisationID,
		"settings":       settings,
		"domains":        domains,
		"checklist":      checklist,
	})
}

// --- 14. Settings: People ---

func (h *Handler) suppressionsForEmails(ctx context.Context, emails []string) (map[string]string, error) {
	out := make(map[string]string)
	if len(emails) == 0 {
		return out, nil
	}
	byHash := make(map[string]string, len(emails))
	hashes := make([]string, 0, len(emails))
	for _, e := range emails {
		norm := strings.ToLower(strings.TrimSpace(e))
		if norm == "" {
			continue
		}
		hHex := crypto.SHA256Hex(norm)
		if _, exists := byHash[hHex]; !exists {
			byHash[hHex] = norm
			hashes = append(hashes, hHex)
		}
	}
	if len(hashes) == 0 {
		return out, nil
	}

	rows, err := h.deps.Pool.Query(ctx, `
		SELECT address_hash, kind
		FROM email_suppressions
		WHERE address_hash = ANY($1::text[]) AND cleared_at IS NULL
	`, hashes)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var hHex, kind string
		if err := rows.Scan(&hHex, &kind); err != nil {
			return nil, err
		}
		if addr, ok := byHash[hHex]; ok {
			if kind != "complaint" {
				kind = "bounce"
			}
			out[addr] = kind
		}
	}
	return out, rows.Err()
}

func computeRoleRevision(name string, description *string, sortedPerms []string) string {
	var desc any
	if description != nil {
		desc = *description
	}
	b, _ := json.Marshal([]any{name, desc, sortedPerms})
	return crypto.SHA256Hex(string(b))
}

func (h *Handler) handleSettingsPeople(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if !hasPerm(tc, permissions.PermMembershipManage) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	// 1. Managed members
	type memberDTO struct {
		ID               string   `json:"id"`
		Name             string   `json:"name"`
		Email            string   `json:"email"`
		Status           string   `json:"status"`
		RoleIDs          []string `json:"roleIds"`
		Roles            []string `json:"roles"`
		EmailSuppression *string  `json:"emailSuppression"`
	}
	mRows, err := h.deps.Pool.Query(ctx, `
		SELECT m.id, u.name, u.email, m.status::text, r.id, r.name
		FROM memberships m
		INNER JOIN users u ON u.id = m.user_id
		LEFT JOIN membership_roles mr ON mr.membership_id = m.id
		LEFT JOIN roles r ON r.id = mr.role_id
		WHERE m.organisation_id = $1
	`, tc.OrganisationID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	byID := make(map[string]*memberDTO)
	for mRows.Next() {
		var id, name, emailAddr, status string
		var roleID, roleName *string
		if err := mRows.Scan(&id, &name, &emailAddr, &status, &roleID, &roleName); err != nil {
			mRows.Close()
			middleware.WriteError(w, r, err)
			return
		}
		m, ok := byID[id]
		if !ok {
			m = &memberDTO{
				ID:      id,
				Name:    name,
				Email:   emailAddr,
				Status:  status,
				RoleIDs: make([]string, 0),
				Roles:   make([]string, 0),
			}
			byID[id] = m
		}
		if roleID != nil && roleName != nil {
			m.RoleIDs = append(m.RoleIDs, *roleID)
			m.Roles = append(m.Roles, *roleName)
		}
	}
	mRows.Close()
	if err := mRows.Err(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	members := make([]memberDTO, 0, len(byID))
	allEmails := make([]string, 0, len(byID))
	for _, m := range byID {
		allEmails = append(allEmails, m.Email)
		members = append(members, *m)
	}

	// 2. Invitations
	type invitationDTO struct {
		ID               string  `json:"id"`
		Email            string  `json:"email"`
		Status           string  `json:"status"`
		RoleID           string  `json:"roleId"`
		RoleName         string  `json:"roleName"`
		ExpiresAt        string  `json:"expiresAt"`
		LastSentAt       string  `json:"lastSentAt"`
		EmailSuppression *string `json:"emailSuppression"`
	}
	invRows, err := h.deps.Pool.Query(ctx, `
		SELECT mi.id, mi.email, mi.status::text, mi.role_id, r.name, mi.expires_at, mi.last_sent_at
		FROM membership_invitations mi
		INNER JOIN roles r ON r.id = mi.role_id
		WHERE mi.organisation_id = $1
		ORDER BY mi.created_at DESC
	`, tc.OrganisationID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	now := h.now()
	invitations := make([]invitationDTO, 0)
	for invRows.Next() {
		var (
			id, emailAddr, status, roleID, roleName string
			expiresAt, lastSentAt                   time.Time
		)
		if err := invRows.Scan(&id, &emailAddr, &status, &roleID, &roleName, &expiresAt, &lastSentAt); err != nil {
			invRows.Close()
			middleware.WriteError(w, r, err)
			return
		}
		if status == "pending" && expiresAt.Before(now) {
			status = "expired"
		}
		allEmails = append(allEmails, emailAddr)
		invitations = append(invitations, invitationDTO{
			ID:         id,
			Email:      emailAddr,
			Status:     status,
			RoleID:     roleID,
			RoleName:   roleName,
			ExpiresAt:  formatTimeISO(expiresAt),
			LastSentAt: formatTimeISO(lastSentAt),
		})
	}
	invRows.Close()
	if err := invRows.Err(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	suppressed, err := h.suppressionsForEmails(ctx, allEmails)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	for i := range members {
		if kind, ok := suppressed[strings.ToLower(strings.TrimSpace(members[i].Email))]; ok {
			k := kind
			members[i].EmailSuppression = &k
		}
	}
	sort.Slice(members, func(i, j int) bool {
		return strings.ToLower(members[i].Name) < strings.ToLower(members[j].Name)
	})
	for i := range invitations {
		if kind, ok := suppressed[strings.ToLower(strings.TrimSpace(invitations[i].Email))]; ok {
			k := kind
			invitations[i].EmailSuppression = &k
		}
	}

	// 3. Assignable roles & OrganisationRoleView
	rRows, err := h.deps.Pool.Query(ctx, `
		SELECT id, organisation_id, slug, name, description, is_system
		FROM roles
		WHERE slug <> 'platform-operator'
		  AND (organisation_id = $1 OR (organisation_id IS NULL AND is_system = true))
	`, tc.OrganisationID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	type rawRole struct {
		id       string
		orgID    *string
		slug     string
		name     string
		desc     *string
		isSystem bool
	}
	var allRoles []rawRole
	tenantSlugs := make(map[string]bool)
	for rRows.Next() {
		var rr rawRole
		if err := rRows.Scan(&rr.id, &rr.orgID, &rr.slug, &rr.name, &rr.desc, &rr.isSystem); err != nil {
			rRows.Close()
			middleware.WriteError(w, r, err)
			return
		}
		if rr.orgID != nil && *rr.orgID == tc.OrganisationID {
			tenantSlugs[rr.slug] = true
		}
		allRoles = append(allRoles, rr)
	}
	rRows.Close()
	if err := rRows.Err(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	visible := make([]rawRole, 0, len(allRoles))
	roleIDs := make([]string, 0, len(allRoles))
	for _, rr := range allRoles {
		if (rr.orgID != nil && *rr.orgID == tc.OrganisationID) || !tenantSlugs[rr.slug] {
			visible = append(visible, rr)
			roleIDs = append(roleIDs, rr.id)
		}
	}

	grantsByRole := make(map[string][]string)
	membersByRole := make(map[string]map[string]struct{})
	if len(roleIDs) > 0 {
		gRows, gErr := h.deps.Pool.Query(ctx, `
			SELECT role_id, permission_key
			FROM role_permissions
			WHERE role_id = ANY($1::uuid[])
		`, roleIDs)
		if gErr != nil {
			middleware.WriteError(w, r, gErr)
			return
		}
		for gRows.Next() {
			var rid, key string
			if err := gRows.Scan(&rid, &key); err != nil {
				gRows.Close()
				middleware.WriteError(w, r, err)
				return
			}
			if permissions.IsPermission(key) {
				grantsByRole[rid] = append(grantsByRole[rid], key)
			}
		}
		gRows.Close()
		if err := gRows.Err(); err != nil {
			middleware.WriteError(w, r, err)
			return
		}

		mrRows, mrErr := h.deps.Pool.Query(ctx, `
			SELECT mr.role_id, mr.membership_id
			FROM membership_roles mr
			INNER JOIN memberships m ON m.id = mr.membership_id
			WHERE m.organisation_id = $1 AND mr.role_id = ANY($2::uuid[])
		`, tc.OrganisationID, roleIDs)
		if mrErr != nil {
			middleware.WriteError(w, r, mrErr)
			return
		}
		for mrRows.Next() {
			var rid, mid string
			if err := mrRows.Scan(&rid, &mid); err != nil {
				mrRows.Close()
				middleware.WriteError(w, r, err)
				return
			}
			if membersByRole[rid] == nil {
				membersByRole[rid] = make(map[string]struct{})
			}
			membersByRole[rid][mid] = struct{}{}
		}
		mrRows.Close()
		if err := mrRows.Err(); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
	}

	type assignableRoleDTO struct {
		ID          string  `json:"id"`
		Name        string  `json:"name"`
		Description *string `json:"description"`
	}
	type orgRoleDTO struct {
		ID          string   `json:"id"`
		Slug        string   `json:"slug"`
		Name        string   `json:"name"`
		Description *string  `json:"description"`
		IsSystem    bool     `json:"isSystem"`
		Permissions []string `json:"permissions"`
		MemberCount int      `json:"memberCount"`
		Revision    string   `json:"revision"`
	}

	assignableRoles := make([]assignableRoleDTO, 0, len(visible))
	orgRoles := make([]orgRoleDTO, 0, len(visible))
	for _, rr := range visible {
		assignableRoles = append(assignableRoles, assignableRoleDTO{
			ID:          rr.id,
			Name:        rr.name,
			Description: rr.desc,
		})
		perms := grantsByRole[rr.id]
		if perms == nil {
			perms = make([]string, 0)
		}
		sort.Strings(perms)
		orgRoles = append(orgRoles, orgRoleDTO{
			ID:          rr.id,
			Slug:        rr.slug,
			Name:        rr.name,
			Description: rr.desc,
			IsSystem:    rr.isSystem,
			Permissions: perms,
			MemberCount: len(membersByRole[rr.id]),
			Revision:    computeRoleRevision(rr.name, rr.desc, perms),
		})
	}
	sort.Slice(assignableRoles, func(i, j int) bool {
		return strings.ToLower(assignableRoles[i].Name) < strings.ToLower(assignableRoles[j].Name)
	})
	sort.Slice(orgRoles, func(i, j int) bool {
		if orgRoles[i].IsSystem != orgRoles[j].IsSystem {
			return orgRoles[i].IsSystem
		}
		return strings.ToLower(orgRoles[i].Name) < strings.ToLower(orgRoles[j].Name)
	})

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"members":           members,
		"roles":             assignableRoles,
		"invitations":       invitations,
		"organisationRoles": orgRoles,
	})
}

// --- 15. Settings: Retention ---

func (h *Handler) handleSettingsRetention(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if !hasPerm(tc, permissions.PermRetentionManage) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if h.deps.Governance == nil {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	policyRows, err := h.deps.Governance.ListRetentionPolicies(ctx)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	holdRows, err := h.deps.Governance.ListLegalHolds(ctx)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}

	policies := make([]map[string]any, 0, len(policyRows))
	for _, p := range policyRows {
		policies = append(policies, map[string]any{
			"id":            p.ID,
			"resourceType":  p.ResourceType,
			"retentionDays": p.RetentionDays,
			"action":        p.Action,
			"active":        p.Active,
		})
	}
	holds := make([]map[string]any, 0, len(holdRows))
	for _, hold := range holdRows {
		holds = append(holds, map[string]any{
			"id":           hold.ID,
			"resourceType": hold.ResourceType,
			"resourceId":   hold.ResourceID,
			"reason":       hold.Reason,
			"releasedAt":   formatOptTimeISO(hold.ReleasedAt),
		})
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"policies": policies,
		"holds":    holds,
	})
}

// --- 16. Settings: SSO ---

func (h *Handler) handleSettingsSSO(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if !hasPerm(tc, permissions.PermTenantConfigure) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	scope, err := db.ScopeFromContext(ctx, h.deps.Pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	rows, err := scope.Query(ctx, `
		SELECT id, provider_key, issuer, client_id, domain, enabled
		FROM organisation_sso_providers
		WHERE organisation_id = $1
		ORDER BY provider_key ASC
	`, scope.OrgID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer rows.Close()

	items := make([]map[string]any, 0)
	for rows.Next() {
		var id, providerKey, issuer, clientID, domain string
		var enabled bool
		if err := rows.Scan(&id, &providerKey, &issuer, &clientID, &domain, &enabled); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		items = append(items, map[string]any{
			"id":          id,
			"providerKey": providerKey,
			"issuer":      issuer,
			"clientId":    clientID,
			"domain":      domain,
			"enabled":     enabled,
		})
	}
	if err := rows.Err(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"items": items,
	})
}

// --- 17. Settings: Teams ---

func (h *Handler) handleSettingsTeams(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if !hasAnyPerm(tc,
		permissions.PermTeamManage,
		permissions.PermMembershipManage,
		permissions.PermTeamCreate,
		permissions.PermGroupCreate,
		permissions.PermGroupManage,
	) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	scope, err := db.ScopeFromContext(ctx, h.deps.Pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	// Teams
	tRows, err := scope.Query(ctx, `
		SELECT id, slug, name
		FROM teams
		WHERE organisation_id = $1
		ORDER BY name ASC
	`, scope.OrgID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	teams := make([]map[string]any, 0)
	for tRows.Next() {
		var id, slug, name string
		if err := tRows.Scan(&id, &slug, &name); err != nil {
			tRows.Close()
			middleware.WriteError(w, r, err)
			return
		}
		teams = append(teams, map[string]any{"id": id, "slug": slug, "name": name})
	}
	tRows.Close()
	if err := tRows.Err(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	// Groups
	gRows, err := scope.Query(ctx, `
		SELECT id, slug, name
		FROM groups
		WHERE organisation_id = $1
		ORDER BY name ASC
	`, scope.OrgID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	groups := make([]map[string]any, 0)
	for gRows.Next() {
		var id, slug, name string
		if err := gRows.Scan(&id, &slug, &name); err != nil {
			gRows.Close()
			middleware.WriteError(w, r, err)
			return
		}
		groups = append(groups, map[string]any{"id": id, "slug": slug, "name": name})
	}
	gRows.Close()
	if err := gRows.Err(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	// Team members
	tmRows, err := scope.Query(ctx, `
		SELECT tm.team_id, tm.user_id, tm.role, u.name, u.email
		FROM team_memberships tm
		INNER JOIN users u ON u.id = tm.user_id
		WHERE tm.organisation_id = $1
		ORDER BY u.name ASC
	`, scope.OrgID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	teamMembers := make([]governance.TeamMemberView, 0)
	for tmRows.Next() {
		var v governance.TeamMemberView
		if err := tmRows.Scan(&v.TeamID, &v.UserID, &v.Role, &v.Name, &v.Email); err != nil {
			tmRows.Close()
			middleware.WriteError(w, r, err)
			return
		}
		teamMembers = append(teamMembers, v)
	}
	tmRows.Close()
	if err := tmRows.Err(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	// Group members
	gmRows, err := scope.Query(ctx, `
		SELECT gm.group_id, gm.user_id, u.name, u.email
		FROM group_memberships gm
		INNER JOIN users u ON u.id = gm.user_id
		WHERE gm.organisation_id = $1
		ORDER BY u.name ASC
	`, scope.OrgID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	groupMembers := make([]governance.GroupMemberView, 0)
	for gmRows.Next() {
		var v governance.GroupMemberView
		if err := gmRows.Scan(&v.GroupID, &v.UserID, &v.Name, &v.Email); err != nil {
			gmRows.Close()
			middleware.WriteError(w, r, err)
			return
		}
		groupMembers = append(groupMembers, v)
	}
	gmRows.Close()
	if err := gmRows.Err(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	// Active staff
	staff, err := h.listCalendarStaffOptions(ctx, scope)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"teams":        teams,
		"groups":       groups,
		"teamMembers":  teamMembers,
		"groupMembers": groupMembers,
		"staff":        staff,
	})
}

// --- 18. Settings: Webhooks ---

func (h *Handler) handleSettingsWebhooks(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if !hasPerm(tc, permissions.PermTenantConfigure) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	scope, err := db.ScopeFromContext(ctx, h.deps.Pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	epRows, err := scope.Query(ctx, `
		SELECT id, url, events, active
		FROM webhook_endpoints
		WHERE organisation_id = $1 AND deleted_at IS NULL
		ORDER BY created_at DESC
	`, scope.OrgID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	type endpointRow struct {
		id     string
		url    string
		events []string
		active bool
	}
	endpoints := make([]endpointRow, 0)
	for epRows.Next() {
		var ep endpointRow
		var eventsRaw []byte
		if err := epRows.Scan(&ep.id, &ep.url, &eventsRaw, &ep.active); err != nil {
			epRows.Close()
			middleware.WriteError(w, r, err)
			return
		}
		ep.events = make([]string, 0)
		if len(eventsRaw) > 0 {
			_ = json.Unmarshal(eventsRaw, &ep.events)
		}
		endpoints = append(endpoints, ep)
	}
	epRows.Close()
	if err := epRows.Err(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	items := make([]map[string]any, 0, len(endpoints))
	for _, ep := range endpoints {
		dRows, dErr := scope.Query(ctx, `
			SELECT id, event, status::text, attempts, created_at
			FROM webhook_deliveries
			WHERE organisation_id = $1 AND endpoint_id = $2
			ORDER BY created_at DESC
			LIMIT 8
		`, scope.OrgID, ep.id)
		if dErr != nil {
			middleware.WriteError(w, r, dErr)
			return
		}
		deliveries := make([]map[string]any, 0)
		for dRows.Next() {
			var did, event, status string
			var attempts int
			var createdAt time.Time
			if err := dRows.Scan(&did, &event, &status, &attempts, &createdAt); err != nil {
				dRows.Close()
				middleware.WriteError(w, r, err)
				return
			}
			deliveries = append(deliveries, map[string]any{
				"id":        did,
				"event":     event,
				"status":    status,
				"attempts":  attempts,
				"createdAt": formatTimeISO(createdAt),
			})
		}
		dRows.Close()
		if err := dRows.Err(); err != nil {
			middleware.WriteError(w, r, err)
			return
		}

		items = append(items, map[string]any{
			"id":         ep.id,
			"url":        ep.url,
			"events":     ep.events,
			"active":     ep.active,
			"deliveries": deliveries,
		})
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"items": items,
	})
}
