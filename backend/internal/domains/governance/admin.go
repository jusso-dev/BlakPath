package governance

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
)

const featureFlagOrgListLimit = 500

// FeatureFlagDefinition describes one catalogue entry for platform/tenant feature flags.
type FeatureFlagDefinition struct {
	Key                     string
	DefaultEnabled          bool
	OperatorCanEnable       bool
	SupportsPlatformDefault bool
}

var featureFlagCatalog = []FeatureFlagDefinition{
	{
		Key:                     "calendar-resource-hard-block",
		DefaultEnabled:          false,
		OperatorCanEnable:       true,
		SupportsPlatformDefault: true,
	},
	{
		Key:                     "aiFeatures",
		DefaultEnabled:          false,
		OperatorCanEnable:       false,
		SupportsPlatformDefault: false,
	},
}

var validOrganisationStatuses = map[string]bool{
	"draft":      true,
	"onboarding": true,
	"active":     true,
	"suspended":  true,
	"closed":     true,
}

func lookupFeatureFlag(key string) (FeatureFlagDefinition, bool) {
	for _, f := range featureFlagCatalog {
		if f.Key == key {
			return f, true
		}
	}
	return FeatureFlagDefinition{}, false
}

// OperatorCanSetFlag enforces the governance invariant that platform operators
// may NEVER enable `aiFeatures` (only disable it as an emergency kill switch).
func OperatorCanSetFlag(key string, orgID *string, enabled bool) bool {
	def, ok := lookupFeatureFlag(key)
	if !ok {
		return false
	}
	if enabled && !def.OperatorCanEnable {
		return false
	}
	if orgID == nil && enabled && !def.SupportsPlatformDefault {
		return false
	}
	return true
}

// OperatorPlatformDefaultView is one entry in `platformDefaults`.
type OperatorPlatformDefaultView struct {
	Key          string  `json:"key"`
	Enabled      bool    `json:"enabled"`
	HasStoredRow bool    `json:"hasStoredRow"`
	UpdatedAt    *string `json:"updatedAt"`
}

// OperatorFeatureFlagOverrideView is one entry in `overrides`.
type OperatorFeatureFlagOverrideView struct {
	ID                      string `json:"id"`
	Key                     string `json:"key"`
	OrganisationID          string `json:"organisationId"`
	OrganisationName        string `json:"organisationName"`
	OrganisationSlug        string `json:"organisationSlug"`
	OrganisationStatus      string `json:"organisationStatus"`
	Enabled                 bool   `json:"enabled"`
	HasAIGovernanceApproval bool   `json:"hasAiGovernanceApproval"`
	UpdatedAt               string `json:"updatedAt"`
}

// OperatorOrganisationSummary is one entry in `organisations`.
type OperatorOrganisationSummary struct {
	ID                      string `json:"id"`
	LegalName               string `json:"legalName"`
	Slug                    string `json:"slug"`
	Status                  string `json:"status"`
	HasAIGovernanceApproval bool   `json:"hasAiGovernanceApproval"`
}

// OperatorFeatureFlagsSnapshot is returned by GET /api/admin/feature-flags.
type OperatorFeatureFlagsSnapshot struct {
	PlatformDefaults       []OperatorPlatformDefaultView     `json:"platformDefaults"`
	Overrides              []OperatorFeatureFlagOverrideView `json:"overrides"`
	Organisations          []OperatorOrganisationSummary     `json:"organisations"`
	OrganisationsTruncated bool                              `json:"organisationsTruncated"`
}

// ListOperatorFeatureFlags builds the operator console snapshot for feature flags.
func (h *Handler) ListOperatorFeatureFlags(ctx context.Context, q string) (OperatorFeatureFlagsSnapshot, error) {
	query := strings.TrimSpace(q)

	var (
		orgRows pgx.Rows
		err     error
	)
	if query != "" {
		pat := "%" + escapeLike(query) + "%"
		orgRows, err = h.pool.Query(ctx, `
			SELECT id, legal_name, slug, status
			FROM organisations
			WHERE legal_name ILIKE $1 OR slug ILIKE $1
			ORDER BY legal_name ASC
			LIMIT $2
		`, pat, featureFlagOrgListLimit+1)
	} else {
		orgRows, err = h.pool.Query(ctx, `
			SELECT id, legal_name, slug, status
			FROM organisations
			ORDER BY legal_name ASC
			LIMIT $1
		`, featureFlagOrgListLimit+1)
	}
	if err != nil {
		return OperatorFeatureFlagsSnapshot{}, err
	}
	defer orgRows.Close()

	type orgMeta struct {
		id        string
		legalName string
		slug      string
		status    string
	}
	var orgList []orgMeta
	orgsTruncated := false
	for orgRows.Next() {
		if len(orgList) == featureFlagOrgListLimit {
			orgsTruncated = true
			break
		}
		var o orgMeta
		if err := orgRows.Scan(&o.id, &o.legalName, &o.slug, &o.status); err != nil {
			return OperatorFeatureFlagsSnapshot{}, err
		}
		orgList = append(orgList, o)
	}
	if err := orgRows.Err(); err != nil {
		return OperatorFeatureFlagsSnapshot{}, err
	}

	orgByID := make(map[string]orgMeta, len(orgList))
	for _, o := range orgList {
		orgByID[o.id] = o
	}

	keys := make([]string, len(featureFlagCatalog))
	for i, f := range featureFlagCatalog {
		keys[i] = f.Key
	}
	// Platform-operator cross-org query: enumerates platform defaults and tenant
	// feature flag overrides across organisations. Under a NOBYPASSRLS role with
	// FORCE RLS on feature_flags, tenant-scoped rows require a SECURITY DEFINER
	// operator view/function or a dedicated operator role.
	flagRows, err := h.pool.Query(ctx, `
		SELECT id, organisation_id, key, enabled, updated_at
		FROM feature_flags
		WHERE key = ANY($1::text[])
		ORDER BY updated_at DESC
	`, keys)
	if err != nil {
		return OperatorFeatureFlagsSnapshot{}, err
	}
	defer flagRows.Close()

	type flagRow struct {
		id        string
		orgID     *string
		key       string
		enabled   bool
		updatedAt time.Time
	}
	var flags []flagRow
	var missingOrgIDs []string
	seenMissing := make(map[string]struct{})
	for flagRows.Next() {
		var f flagRow
		if err := flagRows.Scan(&f.id, &f.orgID, &f.key, &f.enabled, &f.updatedAt); err != nil {
			return OperatorFeatureFlagsSnapshot{}, err
		}
		flags = append(flags, f)
		if f.orgID != nil {
			if _, ok := orgByID[*f.orgID]; !ok {
				if _, seen := seenMissing[*f.orgID]; !seen {
					seenMissing[*f.orgID] = struct{}{}
					missingOrgIDs = append(missingOrgIDs, *f.orgID)
				}
			}
		}
	}
	if err := flagRows.Err(); err != nil {
		return OperatorFeatureFlagsSnapshot{}, err
	}

	if len(missingOrgIDs) > 0 {
		extraRows, err := h.pool.Query(ctx, `
			SELECT id, legal_name, slug, status
			FROM organisations
			WHERE id = ANY($1::uuid[])
		`, missingOrgIDs)
		if err != nil {
			return OperatorFeatureFlagsSnapshot{}, err
		}
		for extraRows.Next() {
			var o orgMeta
			if err := extraRows.Scan(&o.id, &o.legalName, &o.slug, &o.status); err != nil {
				extraRows.Close()
				return OperatorFeatureFlagsSnapshot{}, err
			}
			orgByID[o.id] = o
		}
		extraRows.Close()
		if err := extraRows.Err(); err != nil {
			return OperatorFeatureFlagsSnapshot{}, err
		}
	}

	// Platform-operator cross-org query: lists organisations with AI governance
	// approvals. Under a NOBYPASSRLS role with FORCE RLS on ai_governance_approvals,
	// this requires a SECURITY DEFINER operator function or operator role.
	approvedOrgs := make(map[string]bool)
	appRows, err := h.pool.Query(ctx, `SELECT DISTINCT organisation_id FROM ai_governance_approvals`)
	if err != nil {
		return OperatorFeatureFlagsSnapshot{}, err
	}
	for appRows.Next() {
		var oid string
		if err := appRows.Scan(&oid); err != nil {
			appRows.Close()
			return OperatorFeatureFlagsSnapshot{}, err
		}
		approvedOrgs[oid] = true
	}
	appRows.Close()
	if err := appRows.Err(); err != nil {
		return OperatorFeatureFlagsSnapshot{}, err
	}

	platformByKey := make(map[string]flagRow)
	overrides := make([]OperatorFeatureFlagOverrideView, 0)
	for _, f := range flags {
		if f.orgID == nil {
			if _, exists := platformByKey[f.key]; !exists {
				platformByKey[f.key] = f
			}
			continue
		}
		org, ok := orgByID[*f.orgID]
		if !ok {
			continue
		}
		overrides = append(overrides, OperatorFeatureFlagOverrideView{
			ID:                      f.id,
			Key:                     f.key,
			OrganisationID:          *f.orgID,
			OrganisationName:        org.legalName,
			OrganisationSlug:        org.slug,
			OrganisationStatus:      org.status,
			Enabled:                 f.enabled,
			HasAIGovernanceApproval: approvedOrgs[*f.orgID],
			UpdatedAt:               audit.ToISOTimestamp(f.updatedAt),
		})
	}
	sort.Slice(overrides, func(i, j int) bool {
		if overrides[i].OrganisationName != overrides[j].OrganisationName {
			return overrides[i].OrganisationName < overrides[j].OrganisationName
		}
		return overrides[i].Key < overrides[j].Key
	})

	platformDefaults := make([]OperatorPlatformDefaultView, 0, len(featureFlagCatalog))
	for _, def := range featureFlagCatalog {
		stored, ok := platformByKey[def.Key]
		enabled := def.DefaultEnabled
		var upd *string
		if ok {
			enabled = stored.enabled
			ts := audit.ToISOTimestamp(stored.updatedAt)
			upd = &ts
		}
		platformDefaults = append(platformDefaults, OperatorPlatformDefaultView{
			Key:          def.Key,
			Enabled:      enabled,
			HasStoredRow: ok,
			UpdatedAt:    upd,
		})
	}

	orgSummaries := make([]OperatorOrganisationSummary, 0, len(orgList))
	for _, o := range orgList {
		orgSummaries = append(orgSummaries, OperatorOrganisationSummary{
			ID:                      o.id,
			LegalName:               o.legalName,
			Slug:                    o.slug,
			Status:                  o.status,
			HasAIGovernanceApproval: approvedOrgs[o.id],
		})
	}

	return OperatorFeatureFlagsSnapshot{
		PlatformDefaults:       platformDefaults,
		Overrides:              overrides,
		Organisations:          orgSummaries,
		OrganisationsTruncated: orgsTruncated,
	}, nil
}

func (h *Handler) operatorAuditBase(r *http.Request, sess *middleware.AuthSession) (actorID, role, sessID, corrID, reqID string, ipPtr, uaPtr *string) {
	actorID = sess.UserID
	role = "platform-operator"
	sessID = sess.ID
	corrID = middleware.GetCorrelationID(r.Context())
	if corrID == "" {
		corrID = db.NewUUIDv7()
	}
	reqID = middleware.GetRequestID(r.Context())
	if reqID == "" {
		reqID = db.NewUUIDv7()
	}
	if ip := middleware.ClientIP(r, h.cfg); ip != "" {
		ipPtr = &ip
	}
	if ua := r.UserAgent(); ua != "" {
		uaPtr = &ua
	}
	return
}

func (h *Handler) handleClearEmailSuppression(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sess, ok := middleware.GetAuthSession(ctx)
	if !ok {
		middleware.WriteError(w, r, db.ErrUnauthorized())
		return
	}
	var body struct {
		Address string  `json:"address"`
		Reason  *string `json:"reason"`
	}
	if err := decodeJSON(r, &body); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	addr := strings.TrimSpace(strings.ToLower(body.Address))
	if !isValidEmail(addr) {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	var reasonPtr *string
	if body.Reason != nil {
		s := strings.TrimSpace(*body.Reason)
		if s != "" {
			if utf8.RuneCountInString(s) > 500 {
				middleware.WriteError(w, r, db.ErrValidation())
				return
			}
			reasonPtr = &s
		}
	}

	addrHash := crypto.SHA256Hex(addr)
	tx, err := h.pool.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	rows, err := tx.Query(ctx, `
		UPDATE email_suppressions
		SET cleared_at = now(), cleared_reason = $1, updated_at = now()
		WHERE address_hash = $2 AND cleared_at IS NULL
		RETURNING id
	`, reasonPtr, addrHash)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			middleware.WriteError(w, r, err)
			return
		}
		ids = append(ids, id)
	}
	rows.Close()
	if len(ids) == 0 {
		_ = tx.Commit(ctx)
		middleware.WriteJSON(w, http.StatusOK, map[string]bool{"cleared": false})
		return
	}

	var auditReasonPtr *string
	if reasonPtr != nil {
		code := "email.suppression_note"
		auditReasonPtr = &code
	}
	actorID := sess.UserID
	for _, id := range ids {
		rid := id
		if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
			Action:        "email.suppression_cleared",
			ResourceType:  "email_suppression",
			ResourceID:    &rid,
			Result:        audit.ResultSuccess,
			Reason:        auditReasonPtr,
			PlatformEvent: true,
			ActorUserID:   &actorID,
		}); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]bool{"cleared": true})
}

func (h *Handler) handleListFeatureFlags(w http.ResponseWriter, r *http.Request) {
	snapshot, err := h.ListOperatorFeatureFlags(r.Context(), r.URL.Query().Get("q"))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, snapshot)
}

func (h *Handler) handleSetFeatureFlag(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sess, ok := middleware.GetAuthSession(ctx)
	if !ok {
		middleware.WriteError(w, r, db.ErrUnauthorized())
		return
	}

	var body struct {
		Key            string  `json:"key"`
		OrganisationID *string `json:"organisationId"`
		Enabled        *bool   `json:"enabled"`
	}
	if err := decodeStrictJSON(r, &body); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if _, known := lookupFeatureFlag(body.Key); !known || body.Enabled == nil {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	if body.OrganisationID != nil && !db.IsUUID(*body.OrganisationID) {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	enabled := *body.Enabled
	scopeLabel := "platform"
	if body.OrganisationID != nil {
		scopeLabel = "organisation"
	}
	actorID, role, sessID, corrID, reqID, ipPtr, uaPtr := h.operatorAuditBase(r, sess)

	if !OperatorCanSetFlag(body.Key, body.OrganisationID, enabled) {
		reason := "ai_features.governance_required"
		key := body.Key
		_, _ = audit.RecordAudit(ctx, h.pool, audit.EventInput{
			Action:        "admin.feature_flag_changed",
			ResourceType:  "feature_flag",
			ResourceID:    &key,
			Result:        audit.ResultDenied,
			Reason:        &reason,
			PlatformEvent: true,
			ActorUserID:   &actorID,
			ActingRole:    &role,
			SessionID:     &sessID,
			CorrelationID: &corrID,
			RequestID:     &reqID,
			IPAddress:     ipPtr,
			UserAgent:     uaPtr,
			After: &audit.MetaInput{
				Data: map[string]any{
					"key":            body.Key,
					"scope":          scopeLabel,
					"organisationId": body.OrganisationID,
					"enabled":        enabled,
				},
				Allow: []string{"key", "scope", "organisationId", "enabled"},
			},
		})
		middleware.WriteError(w, r, db.NewAppError(403, "AI_GOVERNANCE_REQUIRED", "AI features can only be enabled by an organisation administrator with governance approval."))
		return
	}

	var changed bool
	if body.OrganisationID != nil {
		orgID := *body.OrganisationID
		var exists bool
		if err := h.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM organisations WHERE id = $1)`, orgID).Scan(&exists); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		if !exists {
			middleware.WriteError(w, r, db.ErrNotFound())
			return
		}

		tx, err := db.ScopeFor(h.pool, orgID).Begin(ctx)
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "feature-flag:org:"+orgID+":"+body.Key); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		var (
			curEnabled  bool
			hasExisting bool
		)
		err = tx.QueryRow(ctx, `
			SELECT enabled FROM feature_flags WHERE organisation_id = $1 AND key = $2 LIMIT 1
		`, orgID, body.Key).Scan(&curEnabled)
		if err == nil {
			hasExisting = true
		} else if !errors.Is(err, pgx.ErrNoRows) {
			middleware.WriteError(w, r, err)
			return
		}

		if !hasExisting || curEnabled != enabled {
			changed = true
			if _, err := tx.Exec(ctx, `
				INSERT INTO feature_flags (id, organisation_id, key, enabled)
				VALUES ($1, $2, $3, $4)
				ON CONFLICT (organisation_id, key) DO UPDATE SET enabled = EXCLUDED.enabled, updated_at = now()
			`, db.NewUUIDv7(), orgID, body.Key, enabled); err != nil {
				middleware.WriteError(w, r, err)
				return
			}
			var beforeEnabled any
			if hasExisting {
				beforeEnabled = curEnabled
			}
			reason := "feature_flag.tenant_override_updated"
			key := body.Key
			if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
				Action:        "admin.feature_flag_changed",
				ResourceType:  "feature_flag",
				ResourceID:    &key,
				Result:        audit.ResultSuccess,
				Reason:        &reason,
				PlatformEvent: true,
				ActorUserID:   &actorID,
				ActingRole:    &role,
				SessionID:     &sessID,
				CorrelationID: &corrID,
				RequestID:     &reqID,
				IPAddress:     ipPtr,
				UserAgent:     uaPtr,
				Before: &audit.MetaInput{
					Data: map[string]any{
						"key":             body.Key,
						"scope":           scopeLabel,
						"organisationId":  orgID,
						"overridePresent": hasExisting,
						"enabled":         beforeEnabled,
					},
					Allow: []string{"key", "scope", "organisationId", "overridePresent", "enabled"},
				},
				After: &audit.MetaInput{
					Data: map[string]any{
						"key":             body.Key,
						"scope":           scopeLabel,
						"organisationId":  orgID,
						"overridePresent": true,
						"enabled":         enabled,
					},
					Allow: []string{"key", "scope", "organisationId", "overridePresent", "enabled"},
				},
			}); err != nil {
				middleware.WriteError(w, r, err)
				return
			}
		}
		if err := tx.Commit(ctx); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
	} else {
		// Platform-default feature flag (organisation_id IS NULL): satisfies
		// nullable-org RLS policies on feature_flags and audit_events.
		tx, err := h.pool.Begin(ctx)
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "feature-flag:platform:"+body.Key); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		var (
			curID       string
			curEnabled  bool
			hasExisting bool
		)
		err = tx.QueryRow(ctx, `
			SELECT id, enabled FROM feature_flags
			WHERE organisation_id IS NULL AND key = $1
			ORDER BY updated_at DESC LIMIT 1
		`, body.Key).Scan(&curID, &curEnabled)
		if err == nil {
			hasExisting = true
		} else if !errors.Is(err, pgx.ErrNoRows) {
			middleware.WriteError(w, r, err)
			return
		}

		if !hasExisting || curEnabled != enabled {
			changed = true
			if hasExisting {
				if _, err := tx.Exec(ctx, `UPDATE feature_flags SET enabled = $1, updated_at = now() WHERE id = $2`, enabled, curID); err != nil {
					middleware.WriteError(w, r, err)
					return
				}
			} else {
				if _, err := tx.Exec(ctx, `
					INSERT INTO feature_flags (id, organisation_id, key, enabled)
					VALUES ($1, NULL, $2, $3)
				`, db.NewUUIDv7(), body.Key, enabled); err != nil {
					middleware.WriteError(w, r, err)
					return
				}
			}
			var beforeEnabled any
			if hasExisting {
				beforeEnabled = curEnabled
			}
			reason := "feature_flag.platform_default_updated"
			key := body.Key
			if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
				Action:        "admin.feature_flag_changed",
				ResourceType:  "feature_flag",
				ResourceID:    &key,
				Result:        audit.ResultSuccess,
				Reason:        &reason,
				PlatformEvent: true,
				ActorUserID:   &actorID,
				ActingRole:    &role,
				SessionID:     &sessID,
				CorrelationID: &corrID,
				RequestID:     &reqID,
				IPAddress:     ipPtr,
				UserAgent:     uaPtr,
				Before: &audit.MetaInput{
					Data: map[string]any{
						"key":             body.Key,
						"scope":           "platform",
						"organisationId":  nil,
						"overridePresent": hasExisting,
						"enabled":         beforeEnabled,
					},
					Allow: []string{"key", "scope", "organisationId", "overridePresent", "enabled"},
				},
				After: &audit.MetaInput{
					Data: map[string]any{
						"key":             body.Key,
						"scope":           "platform",
						"organisationId":  nil,
						"overridePresent": true,
						"enabled":         enabled,
					},
					Allow: []string{"key", "scope", "organisationId", "overridePresent", "enabled"},
				},
			}); err != nil {
				middleware.WriteError(w, r, err)
				return
			}
		}
		if err := tx.Commit(ctx); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
	}

	snapshot, err := h.ListOperatorFeatureFlags(ctx, r.URL.Query().Get("q"))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"result": map[string]any{
			"key":            body.Key,
			"organisationId": body.OrganisationID,
			"enabled":        enabled,
			"changed":        changed,
		},
		"snapshot": snapshot,
	})
}

func (h *Handler) handleDeleteFeatureFlag(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sess, ok := middleware.GetAuthSession(ctx)
	if !ok {
		middleware.WriteError(w, r, db.ErrUnauthorized())
		return
	}
	var body struct {
		Key            string  `json:"key"`
		OrganisationID *string `json:"organisationId"`
	}
	if err := decodeStrictJSON(r, &body); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if _, known := lookupFeatureFlag(body.Key); !known {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	if body.OrganisationID != nil && !db.IsUUID(*body.OrganisationID) {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}

	actorID, role, sessID, corrID, reqID, ipPtr, uaPtr := h.operatorAuditBase(r, sess)
	var cleared bool

	if body.OrganisationID == nil {
		// Platform-default feature flag deletion (organisation_id IS NULL):
		// satisfies nullable-org RLS policies on feature_flags and audit_events.
		tx, err := h.pool.Begin(ctx)
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "feature-flag:platform:"+body.Key); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		var prevEnabled bool
		err = tx.QueryRow(ctx, `
			DELETE FROM feature_flags WHERE organisation_id IS NULL AND key = $1 RETURNING enabled
		`, body.Key).Scan(&prevEnabled)
		if err == nil {
			cleared = true
			reason := "feature_flag.platform_default_cleared"
			key := body.Key
			if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
				Action:        "admin.feature_flag_changed",
				ResourceType:  "feature_flag",
				ResourceID:    &key,
				Result:        audit.ResultSuccess,
				Reason:        &reason,
				PlatformEvent: true,
				ActorUserID:   &actorID,
				ActingRole:    &role,
				SessionID:     &sessID,
				CorrelationID: &corrID,
				RequestID:     &reqID,
				IPAddress:     ipPtr,
				UserAgent:     uaPtr,
				Before: &audit.MetaInput{
					Data:  map[string]any{"key": body.Key, "scope": "platform", "organisationId": nil, "overridePresent": true, "enabled": prevEnabled},
					Allow: []string{"key", "scope", "organisationId", "overridePresent", "enabled"},
				},
				After: &audit.MetaInput{
					Data:  map[string]any{"key": body.Key, "scope": "platform", "organisationId": nil, "overridePresent": false, "enabled": nil},
					Allow: []string{"key", "scope", "organisationId", "overridePresent", "enabled"},
				},
			}); err != nil {
				middleware.WriteError(w, r, err)
				return
			}
		} else if !errors.Is(err, pgx.ErrNoRows) {
			middleware.WriteError(w, r, err)
			return
		}
		if err := tx.Commit(ctx); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
	} else {
		orgID := *body.OrganisationID
		var exists bool
		if err := h.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM organisations WHERE id = $1)`, orgID).Scan(&exists); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		if !exists {
			middleware.WriteError(w, r, db.ErrNotFound())
			return
		}
		tx, err := db.ScopeFor(h.pool, orgID).Begin(ctx)
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "feature-flag:org:"+orgID+":"+body.Key); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		var prevEnabled bool
		err = tx.QueryRow(ctx, `
			DELETE FROM feature_flags WHERE organisation_id = $1 AND key = $2 RETURNING enabled
		`, orgID, body.Key).Scan(&prevEnabled)
		if err == nil {
			cleared = true
			reason := "feature_flag.override_cleared"
			key := body.Key
			if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
				Action:        "admin.feature_flag_changed",
				ResourceType:  "feature_flag",
				ResourceID:    &key,
				Result:        audit.ResultSuccess,
				Reason:        &reason,
				PlatformEvent: true,
				ActorUserID:   &actorID,
				ActingRole:    &role,
				SessionID:     &sessID,
				CorrelationID: &corrID,
				RequestID:     &reqID,
				IPAddress:     ipPtr,
				UserAgent:     uaPtr,
				Before: &audit.MetaInput{
					Data:  map[string]any{"key": body.Key, "scope": "organisation", "organisationId": orgID, "overridePresent": true, "enabled": prevEnabled},
					Allow: []string{"key", "scope", "organisationId", "overridePresent", "enabled"},
				},
				After: &audit.MetaInput{
					Data:  map[string]any{"key": body.Key, "scope": "organisation", "organisationId": orgID, "overridePresent": false, "enabled": nil},
					Allow: []string{"key", "scope", "organisationId", "overridePresent", "enabled"},
				},
			}); err != nil {
				middleware.WriteError(w, r, err)
				return
			}
		} else if !errors.Is(err, pgx.ErrNoRows) {
			middleware.WriteError(w, r, err)
			return
		}
		if err := tx.Commit(ctx); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
	}

	snapshot, err := h.ListOperatorFeatureFlags(ctx, r.URL.Query().Get("q"))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"result": map[string]any{
			"key":            body.Key,
			"organisationId": body.OrganisationID,
			"cleared":        cleared,
		},
		"snapshot": snapshot,
	})
}

func (h *Handler) handleSetOrganisationStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sess, ok := middleware.GetAuthSession(ctx)
	if !ok {
		middleware.WriteError(w, r, db.ErrUnauthorized())
		return
	}
	orgID := chi.URLParam(r, "id")
	if !db.IsUUID(orgID) {
		middleware.WriteError(w, r, db.ErrNotFound())
		return
	}

	var body struct {
		Status string  `json:"status"`
		Reason *string `json:"reason"`
	}
	if err := decodeJSON(r, &body); err != nil {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	if !validOrganisationStatuses[body.Status] {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	var reasonPtr *string
	if body.Reason != nil {
		s := strings.TrimSpace(*body.Reason)
		if s == "" || utf8.RuneCountInString(s) > 500 {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		reasonPtr = &s
	}

	var currentStatus string
	err := h.pool.QueryRow(ctx, `SELECT status FROM organisations WHERE id = $1 LIMIT 1`, orgID).Scan(&currentStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, db.ErrNotFound())
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if currentStatus == body.Status {
		middleware.WriteJSON(w, http.StatusOK, map[string]string{"id": orgID, "status": currentStatus})
		return
	}

	if body.Status == "active" {
		var keyStatus, validationStatus string
		err := db.ScopeFor(h.pool, orgID).QueryRow(ctx, `
			SELECT status, validation_status FROM organisation_keys WHERE organisation_id = $1 LIMIT 1
		`, orgID).Scan(&keyStatus, &validationStatus)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && (keyStatus != "active" || validationStatus != "passed")) {
			middleware.WriteError(w, r, db.NewAppError(409, "KEY_NOT_VALIDATED", "Organisation cannot become active"))
			return
		}
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
	}

	// Platform-level transaction: updates global organisations table and appends
	// a PlatformEvent (organisation_id IS NULL) audit entry.
	tx, err := h.pool.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `
		UPDATE organisations SET status = $1, status_reason = $2, updated_at = now() WHERE id = $3
	`, body.Status, reasonPtr, orgID); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	actorID, role, sessID, corrID, reqID, ipPtr, uaPtr := h.operatorAuditBase(r, sess)
	var auditReasonPtr *string
	if reasonPtr != nil {
		code := "organisation.status_note"
		auditReasonPtr = &code
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:        "organisation.status_changed",
		ResourceType:  "organisation",
		ResourceID:    &orgID,
		Result:        audit.ResultSuccess,
		Reason:        auditReasonPtr,
		PlatformEvent: true,
		ActorUserID:   &actorID,
		ActingRole:    &role,
		SessionID:     &sessID,
		CorrelationID: &corrID,
		RequestID:     &reqID,
		IPAddress:     ipPtr,
		UserAgent:     uaPtr,
		Before:        &audit.MetaInput{Data: map[string]any{"status": currentStatus}, Allow: []string{"status"}},
		After:         &audit.MetaInput{Data: map[string]any{"status": body.Status}, Allow: []string{"status"}},
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]string{"id": orgID, "status": body.Status})
}

func (h *Handler) resolveOffboardingPurger(ctx context.Context) (purger OffboardingObjectPurger, evidenceBucket, quarantineBucket string, err error) {
	if h.cfg != nil {
		evidenceBucket = strings.TrimSpace(h.cfg.S3BucketEvidence)
		quarantineBucket = strings.TrimSpace(h.cfg.S3BucketQuarantine)
	}
	if bucketProvider, ok := h.store.(interface {
		EvidenceBucket() string
		QuarantineBucket() string
	}); ok {
		if evidenceBucket == "" {
			evidenceBucket = strings.TrimSpace(bucketProvider.EvidenceBucket())
		}
		if quarantineBucket == "" {
			quarantineBucket = strings.TrimSpace(bucketProvider.QuarantineBucket())
		}
	}

	if h.offboardingPurger != nil {
		return h.offboardingPurger, evidenceBucket, quarantineBucket, nil
	}
	if p, ok := h.store.(OffboardingObjectPurger); ok {
		return p, evidenceBucket, quarantineBucket, nil
	}
	if h.store != nil && h.cfg != nil && (evidenceBucket != "" || quarantineBucket != "") {
		p, err := NewS3PrefixPurger(ctx, h.cfg)
		if err != nil {
			return nil, "", "", err
		}
		return p, evidenceBucket, quarantineBucket, nil
	}
	return nil, evidenceBucket, quarantineBucket, nil
}

func (h *Handler) handleOffboardOrganisation(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sess, ok := middleware.GetAuthSession(ctx)
	if !ok {
		middleware.WriteError(w, r, db.ErrUnauthorized())
		return
	}
	orgID := chi.URLParam(r, "id")
	if !db.IsUUID(orgID) {
		middleware.WriteError(w, r, db.ErrNotFound())
		return
	}

	var body struct {
		Reason string `json:"reason"`
	}
	if err := decodeStrictJSON(r, &body); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	purger, evidenceBucket, quarantineBucket, err := h.resolveOffboardingPurger(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	actorID, role, sessID, corrID, reqID, ipPtr, uaPtr := h.operatorAuditBase(r, sess)
	result, err := executeTenantOffboarding(
		ctx,
		h.pool,
		purger,
		evidenceBucket,
		quarantineBucket,
		orgID,
		actorID,
		body.Reason,
		&offboardingAuditMeta{
			actingRole:    &role,
			sessionID:     &sessID,
			correlationID: &corrID,
			requestID:     &reqID,
			ipAddress:     ipPtr,
			userAgent:     uaPtr,
		},
	)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, result)
}
