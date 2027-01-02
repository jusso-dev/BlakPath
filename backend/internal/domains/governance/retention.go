package governance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
)

const (
	// DisposalCatalogueVersion matches CATALOGUE_VERSION in src/domains/retention/disposal.ts.
	DisposalCatalogueVersion = "2026-10-13"
	MinRetentionDays         = 30
	RetentionDaysSanityMax   = 365_000
	HardDeleteGraceDays      = 30
)

// DestructionRegisterCSVColumns matches DESTRUCTION_REGISTER_COLUMNS.
var DestructionRegisterCSVColumns = []string{
	"Destroyed at",
	"Resource type",
	"Resource id",
	"Disposal class",
	"Jurisdiction",
	"Authority reference",
	"Policy id",
	"Correlation id",
}

// DisposalJurisdiction describes one supported records jurisdiction.
type DisposalJurisdiction struct {
	Key   string `json:"key"`
	Label string `json:"label"`
}

// DisposalCatalogueClass describes one disposal class and its member resource types.
type DisposalCatalogueClass struct {
	Key                  string   `json:"key"`
	Description          string   `json:"description"`
	DestructionForbidden bool     `json:"destructionForbidden"`
	ResourceTypes        []string `json:"resourceTypes"`
}

// DisposalCatalogue is returned by GET /api/retention/disposal-classes.
type DisposalCatalogue struct {
	CatalogueVersion string                   `json:"catalogueVersion"`
	Jurisdictions    []DisposalJurisdiction   `json:"jurisdictions"`
	Classes          []DisposalCatalogueClass `json:"classes"`
}

var (
	recordsJurisdictions = []DisposalJurisdiction{
		{Key: "nsw", Label: "New South Wales (State Records Act 1998, including GA39 where it applies)"},
		{Key: "vic", Label: "Victoria (Public Records Act 1973 / PROS)"},
		{Key: "qld", Label: "Queensland (Public Records Act 2023)"},
		{Key: "wa", Label: "Western Australia (State Records Act 2000)"},
		{Key: "sa", Label: "South Australia (State Records Act 1997)"},
		{Key: "tas", Label: "Tasmania (Archives Act 1983)"},
		{Key: "act", Label: "Australian Capital Territory (Territory Records Act 2002)"},
		{Key: "nt", Label: "Northern Territory (Information Act 2002)"},
		{Key: "cth", Label: "Commonwealth (Archives Act 1983)"},
		{Key: "organisation", Label: "Organisation schedule (not a state records authority)"},
	}

	validJurisdictions = func() map[string]bool {
		m := make(map[string]bool, len(recordsJurisdictions))
		for _, j := range recordsJurisdictions {
			m[j.Key] = true
		}
		return m
	}()

	disposalClassOrder = []string{
		"application_matter",
		"supporting_evidence",
		"family_record",
		"official_outcome",
		"person_record",
		"consent_record",
		"governance_record",
		"operational_record",
		"organisation_admin",
		"security_credential",
		"export_artifact",
		"access_control",
		"retention_control",
		"key_custody",
		"search_index",
		"immutable_audit",
	}

	disposalClassInfo = map[string]struct {
		description          string
		destructionForbidden bool
	}{
		"application_matter":  {"Application file, notes, forms, reviews and workflow.", false},
		"supporting_evidence": {"Evidence uploaded in support of an application.", false},
		"family_record":       {"Family-link records supplied by people or recorded by staff.", false},
		"official_outcome":    {"A decision or certificate recorded by authorised humans. Kept permanently unless a signed disposal authority says otherwise.", false},
		"person_record":       {"Account or client contact record. Not a determination of identity.", false},
		"consent_record":      {"Consent and representative-authorisation records.", false},
		"governance_record":   {"Meetings, agendas, attendance, minutes, packs, conflicts and votes.", false},
		"operational_record":  {"Calendar, messages, notifications and internal groups.", false},
		"organisation_admin":  {"Organisation configuration, membership and integrations.", false},
		"security_credential": {"Sessions, authenticators and API keys.", false},
		"export_artifact":     {"Generated exports and legacy imports.", false},
		"access_control":      {"Break-glass access grants.", false},
		"key_custody":         {"Tenant key custody, key rewraps and crypto-shred certificates. Key destruction is a custody ceremony, never a retention action.", true},
		"retention_control":   {"Retention policies, authority sign-offs and the destruction register.", true},
		"search_index":        {"Derived search entries. Not a source record.", false},
		"immutable_audit":     {"Tamper-evident audit trail. Never a retention target.", true},
	}

	resourceOrder = []string{
		"user", "session", "mfa_method", "passkey", "organisation",
		"organisation_settings", "organisation_key", "organisation_key_rewrap",
		"destruction_certificate", "organisation_domain", "feature_flag", "role",
		"permission", "membership", "application", "evidence", "record",
		"family_link", "consent", "rights_request", "representative_authorisation",
		"workflow", "assignment", "task", "api_key", "scim_credential", "form",
		"form_invitation", "form_response", "review", "meeting", "agenda_item",
		"calendar_event", "team", "group", "client", "message", "correspondence",
		"correspondence_template", "notification", "email_suppression",
		"meeting_pack", "conflict", "vote", "decision", "certificate",
		"certificate_template", "export", "import", "retention_policy",
		"disposal_authority", "destruction_register", "break_glass_request",
		"integration", "job", "search", "audit_chain", "audit_log",
	}

	disposalClassByResource = map[string]string{
		"user":                         "person_record",
		"session":                      "security_credential",
		"mfa_method":                   "security_credential",
		"passkey":                      "security_credential",
		"organisation":                 "organisation_admin",
		"organisation_settings":        "organisation_admin",
		"organisation_key":             "key_custody",
		"organisation_key_rewrap":      "key_custody",
		"destruction_certificate":      "key_custody",
		"organisation_domain":          "organisation_admin",
		"feature_flag":                 "organisation_admin",
		"role":                         "organisation_admin",
		"permission":                   "organisation_admin",
		"membership":                   "organisation_admin",
		"application":                  "application_matter",
		"evidence":                     "supporting_evidence",
		"record":                       "application_matter",
		"family_link":                  "family_record",
		"consent":                      "consent_record",
		"rights_request":               "person_record",
		"representative_authorisation": "consent_record",
		"workflow":                     "application_matter",
		"assignment":                   "application_matter",
		"task":                         "application_matter",
		"api_key":                      "security_credential",
		"scim_credential":              "security_credential",
		"form":                         "application_matter",
		"form_invitation":              "application_matter",
		"form_response":                "application_matter",
		"review":                       "application_matter",
		"meeting":                      "governance_record",
		"agenda_item":                  "governance_record",
		"calendar_event":               "operational_record",
		"team":                         "operational_record",
		"group":                        "operational_record",
		"client":                       "person_record",
		"message":                      "operational_record",
		"correspondence":               "application_matter",
		"correspondence_template":      "organisation_admin",
		"notification":                 "operational_record",
		"email_suppression":            "operational_record",
		"meeting_pack":                 "governance_record",
		"conflict":                     "governance_record",
		"vote":                         "governance_record",
		"decision":                     "official_outcome",
		"certificate":                  "official_outcome",
		"certificate_template":         "official_outcome",
		"export":                       "export_artifact",
		"import":                       "export_artifact",
		"retention_policy":             "retention_control",
		"disposal_authority":           "retention_control",
		"destruction_register":         "retention_control",
		"break_glass_request":          "access_control",
		"integration":                  "organisation_admin",
		"job":                          "operational_record",
		"search":                       "search_index",
		"audit_chain":                  "immutable_audit",
		"audit_log":                    "immutable_audit",
	}

	sweepResourceTypes = map[string]bool{
		"application":   true,
		"evidence":      true,
		"form_response": true,
	}

	validRetentionActions = map[string]bool{
		"purge":     true,
		"anonymise": true,
		"retain":    true,
	}
)

// BuildDisposalCatalogue returns the immutable disposal classification catalogue.
func BuildDisposalCatalogue() DisposalCatalogue {
	classes := make([]DisposalCatalogueClass, 0, len(disposalClassOrder))
	for _, key := range disposalClassOrder {
		info := disposalClassInfo[key]
		var rts []string
		for _, rt := range resourceOrder {
			if disposalClassByResource[rt] == key {
				rts = append(rts, rt)
			}
		}
		classes = append(classes, DisposalCatalogueClass{
			Key:                  key,
			Description:          info.description,
			DestructionForbidden: info.destructionForbidden,
			ResourceTypes:        rts,
		})
	}
	return DisposalCatalogue{
		CatalogueVersion: DisposalCatalogueVersion,
		Jurisdictions:    recordsJurisdictions,
		Classes:          classes,
	}
}

// RetentionPolicyRow represents a row from `retention_policies`.
type RetentionPolicyRow struct {
	ID                   string     `json:"id"`
	OrganisationID       string     `json:"organisationId"`
	ResourceType         string     `json:"resourceType"`
	DisposalClass        *string    `json:"disposalClass"`
	Jurisdiction         *string    `json:"jurisdiction"`
	RetentionDays        *int       `json:"retentionDays"`
	Action               string     `json:"action"`
	DisposalAuthorityRef *string    `json:"disposalAuthorityRef"`
	Active               bool       `json:"active"`
	CreatedByUserID      *string    `json:"createdByUserId"`
	ApprovedByUserID     *string    `json:"approvedByUserId"`
	ApprovedAt           *time.Time `json:"approvedAt"`
	CreatedAt            time.Time  `json:"createdAt"`
	UpdatedAt            time.Time  `json:"updatedAt"`
	DeletedAt            *time.Time `json:"deletedAt"`
}

// LegalHoldRow represents a row from `legal_holds`.
type LegalHoldRow struct {
	ID               string     `json:"id"`
	OrganisationID   string     `json:"organisationId"`
	ResourceType     string     `json:"resourceType"`
	ResourceID       string     `json:"resourceId"`
	Reason           string     `json:"reason"`
	PlacedByUserID   *string    `json:"placedByUserId"`
	ReleasedByUserID *string    `json:"releasedByUserId"`
	ReleasedAt       *time.Time `json:"releasedAt"`
	CreatedAt        time.Time  `json:"createdAt"`
	UpdatedAt        time.Time  `json:"updatedAt"`
}

// DisposalAuthoritySignoffRow represents a row from `disposal_authority_signoffs`.
type DisposalAuthoritySignoffRow struct {
	ID                   string     `json:"id"`
	OrganisationID       string     `json:"organisationId"`
	Jurisdiction         string     `json:"jurisdiction"`
	DisposalClass        string     `json:"disposalClass"`
	CatalogueVersion     string     `json:"catalogueVersion"`
	AuthorityReference   string     `json:"authorityReference"`
	Permanent            bool       `json:"permanent"`
	MinimumRetentionDays *int       `json:"minimumRetentionDays"`
	Notes                *string    `json:"notes"`
	SignedOffByUserID    string     `json:"signedOffByUserId"`
	SignedOffAt          time.Time  `json:"signedOffAt"`
	SupersededAt         *time.Time `json:"supersededAt"`
	CreatedAt            time.Time  `json:"createdAt"`
	UpdatedAt            time.Time  `json:"updatedAt"`
}

// DestructionRegisterRow represents a row from `destruction_register`.
type DestructionRegisterRow struct {
	ID                 string    `json:"id"`
	OrganisationID     string    `json:"organisationId"`
	ResourceType       string    `json:"resourceType"`
	ResourceID         string    `json:"resourceId"`
	DisposalClass      string    `json:"disposalClass"`
	Jurisdiction       string    `json:"jurisdiction"`
	AuthorityReference string    `json:"authorityReference"`
	PolicyID           string    `json:"policyId"`
	DestroyedAt        time.Time `json:"destroyedAt"`
	CorrelationID      string    `json:"correlationId"`
	CreatedAt          time.Time `json:"createdAt"`
	UpdatedAt          time.Time `json:"updatedAt"`
}

// RetentionPreviewItem is one entry in GET /api/retention/preview.
type RetentionPreviewItem struct {
	PolicyID          string  `json:"policyId"`
	ResourceType      string  `json:"resourceType"`
	Action            string  `json:"action"`
	Blocked           *string `json:"blocked"`
	Due               int     `json:"due"`
	ProtectedOfficial int     `json:"protectedOfficial"`
	HardDeleteDue     int     `json:"hardDeleteDue"`
}

func scanRetentionPolicy(row pgx.Row) (RetentionPolicyRow, error) {
	var p RetentionPolicyRow
	err := row.Scan(
		&p.ID, &p.OrganisationID, &p.ResourceType, &p.DisposalClass, &p.Jurisdiction,
		&p.RetentionDays, &p.Action, &p.DisposalAuthorityRef, &p.Active,
		&p.CreatedByUserID, &p.ApprovedByUserID, &p.ApprovedAt,
		&p.CreatedAt, &p.UpdatedAt, &p.DeletedAt,
	)
	return p, err
}

func scanDisposalSignoff(row pgx.Row) (DisposalAuthoritySignoffRow, error) {
	var s DisposalAuthoritySignoffRow
	err := row.Scan(
		&s.ID, &s.OrganisationID, &s.Jurisdiction, &s.DisposalClass, &s.CatalogueVersion,
		&s.AuthorityReference, &s.Permanent, &s.MinimumRetentionDays, &s.Notes,
		&s.SignedOffByUserID, &s.SignedOffAt, &s.SupersededAt, &s.CreatedAt, &s.UpdatedAt,
	)
	return s, err
}

func lockAgainstDisposal(ctx context.Context, tx pgx.Tx, orgID string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock_shared(hashtextextended($1, 0))`, "retention-disposal:"+orgID)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "55P03" {
			return db.ErrConcurrencyConflict("Retention is disposing of records right now. Wait a moment and try again.")
		}
		return err
	}
	return nil
}

func (h *Handler) currentSignoff(ctx context.Context, scope *db.TenantScope, jurisdiction, disposalClass string) (*DisposalAuthoritySignoffRow, error) {
	s, err := scanDisposalSignoff(scope.QueryRow(ctx, `
		SELECT id, organisation_id, jurisdiction, disposal_class, catalogue_version,
		       authority_reference, permanent, minimum_retention_days, notes,
		       signed_off_by_user_id, signed_off_at, superseded_at, created_at, updated_at
		FROM disposal_authority_signoffs
		WHERE organisation_id = $1 AND jurisdiction = $2 AND disposal_class = $3
		  AND catalogue_version = $4 AND superseded_at IS NULL
		LIMIT 1
	`, scope.OrgID, jurisdiction, disposalClass, DisposalCatalogueVersion))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &s, nil
}

func assertPurgeAllowed(signoff *DisposalAuthoritySignoffRow, authorityRef string, retentionDays int, disposalClass string) error {
	info, ok := disposalClassInfo[disposalClass]
	if !ok || info.destructionForbidden {
		return db.NewAppError(409, "CLASS_FORBIDDEN", "This record class cannot be destroyed.")
	}
	if signoff == nil {
		return db.NewAppError(409, "SIGN_OFF_REQUIRED", "A records manager must sign the disposal authority for this class before a purge can be scheduled.")
	}
	if signoff.Permanent {
		return db.NewAppError(409, "PERMANENT_CLASS", "The signed disposal authority keeps this class permanently.")
	}
	if signoff.AuthorityReference != authorityRef {
		return db.NewAppError(409, "AUTHORITY_REQUIRED", "The authority reference must match the records manager sign-off.")
	}
	if signoff.MinimumRetentionDays != nil && retentionDays < *signoff.MinimumRetentionDays {
		return db.NewAppError(409, "BELOW_SIGNED_MINIMUM", "The retention period is shorter than the signed disposal authority allows.")
	}
	return nil
}

func parseOptionalInt(raw json.RawMessage) (*int, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, true
	}
	var n int
	if err := json.Unmarshal(raw, &n); err == nil {
		return &n, true
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			return nil, true
		}
		if parsed, err2 := strconv.Atoi(trimmed); err2 == nil {
			return &parsed, true
		}
	}
	return nil, false
}

// ListRetentionPolicies lists non-deleted policies in the active org.
func (h *Handler) ListRetentionPolicies(ctx context.Context) ([]RetentionPolicyRow, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermRetentionManage); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		return nil, err
	}
	rows, err := scope.Query(ctx, `
		SELECT id, organisation_id, resource_type, disposal_class, jurisdiction,
		       retention_days, action, disposal_authority_ref, active,
		       created_by_user_id, approved_by_user_id, approved_at,
		       created_at, updated_at, deleted_at
		FROM retention_policies
		WHERE organisation_id = $1 AND deleted_at IS NULL
		ORDER BY created_at DESC
	`, scope.OrgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]RetentionPolicyRow, 0)
	for rows.Next() {
		p, err := scanRetentionPolicy(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ListLegalHolds lists legal holds in the active org.
func (h *Handler) ListLegalHolds(ctx context.Context) ([]LegalHoldRow, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermRetentionManage); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		return nil, err
	}
	rows, err := scope.Query(ctx, `
		SELECT id, organisation_id, resource_type, resource_id, reason,
		       placed_by_user_id, released_by_user_id, released_at, created_at, updated_at
		FROM legal_holds
		WHERE organisation_id = $1
		ORDER BY created_at DESC
	`, scope.OrgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]LegalHoldRow, 0)
	for rows.Next() {
		var lh LegalHoldRow
		if err := rows.Scan(
			&lh.ID, &lh.OrganisationID, &lh.ResourceType, &lh.ResourceID, &lh.Reason,
			&lh.PlacedByUserID, &lh.ReleasedByUserID, &lh.ReleasedAt, &lh.CreatedAt, &lh.UpdatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, lh)
	}
	return out, rows.Err()
}

// ListDisposalAuthorities lists current (non-superseded) disposal authority sign-offs.
func (h *Handler) ListDisposalAuthorities(ctx context.Context) ([]DisposalAuthoritySignoffRow, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermRetentionManage); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		return nil, err
	}
	rows, err := scope.Query(ctx, `
		SELECT id, organisation_id, jurisdiction, disposal_class, catalogue_version,
		       authority_reference, permanent, minimum_retention_days, notes,
		       signed_off_by_user_id, signed_off_at, superseded_at, created_at, updated_at
		FROM disposal_authority_signoffs
		WHERE organisation_id = $1 AND superseded_at IS NULL
		ORDER BY signed_off_at DESC
	`, scope.OrgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]DisposalAuthoritySignoffRow, 0)
	for rows.Next() {
		s, err := scanDisposalSignoff(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// ListDisposalCatalogue returns the disposal catalogue after verifying retention:manage.
func (h *Handler) ListDisposalCatalogue(ctx context.Context) (DisposalCatalogue, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return DisposalCatalogue{}, err
	}
	if err := requirePerm(tc, permissions.PermRetentionManage); err != nil {
		return DisposalCatalogue{}, err
	}
	return BuildDisposalCatalogue(), nil
}

// ListDestructionRegister lists all committed destruction register entries for the active org.
func (h *Handler) ListDestructionRegister(ctx context.Context) ([]DestructionRegisterRow, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermRetentionManage); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		return nil, err
	}
	rows, err := scope.Query(ctx, `
		SELECT id, organisation_id, resource_type, resource_id, disposal_class,
		       jurisdiction, authority_reference, policy_id, destroyed_at,
		       correlation_id, created_at, updated_at
		FROM destruction_register
		WHERE organisation_id = $1
		ORDER BY destroyed_at DESC
	`, scope.OrgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]DestructionRegisterRow, 0)
	for rows.Next() {
		var r DestructionRegisterRow
		if err := rows.Scan(
			&r.ID, &r.OrganisationID, &r.ResourceType, &r.ResourceID, &r.DisposalClass,
			&r.Jurisdiction, &r.AuthorityReference, &r.PolicyID, &r.DestroyedAt,
			&r.CorrelationID, &r.CreatedAt, &r.UpdatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func sweepGatePolicy(p RetentionPolicyRow, signoffs map[string]DisposalAuthoritySignoffRow) (block *string, authority bool, days int) {
	setBlock := func(reason string) (*string, bool, int) {
		return &reason, false, 0
	}
	if !p.Active {
		return setBlock("inactive")
	}
	if p.ApprovedByUserID == nil || *p.ApprovedByUserID == "" {
		return setBlock("not_approved")
	}
	if p.CreatedByUserID == nil || *p.CreatedByUserID == "" || *p.ApprovedByUserID == *p.CreatedByUserID {
		return setBlock("same_actor")
	}
	if p.Action == "retain" || p.RetentionDays == nil {
		return setBlock("permanent")
	}
	days = *p.RetentionDays
	if days < MinRetentionDays {
		days = MinRetentionDays
	}

	// Check disposal authority verification.
	ref := ""
	if p.DisposalAuthorityRef != nil {
		ref = strings.TrimSpace(*p.DisposalAuthorityRef)
	}
	dc := ""
	if p.DisposalClass != nil {
		dc = *p.DisposalClass
	}
	jur := ""
	if p.Jurisdiction != nil {
		jur = *p.Jurisdiction
	}
	info, knownClass := disposalClassInfo[dc]
	forbidden := !knownClass || info.destructionForbidden
	signoff, hasSignoff := signoffs[jur+"|"+dc]

	var authBlock string
	switch {
	case ref == "":
		authBlock = "missing_authority"
	case forbidden:
		authBlock = "class_forbidden"
	case !hasSignoff:
		authBlock = "no_signoff"
	case signoff.Permanent:
		authBlock = "class_permanent"
	case signoff.AuthorityReference != ref || signoff.DisposalClass != dc || signoff.Jurisdiction != jur:
		authBlock = "authority_mismatch"
	case signoff.MinimumRetentionDays != nil && *p.RetentionDays < *signoff.MinimumRetentionDays:
		authBlock = "below_signed_minimum"
	}

	if p.Action == "purge" && authBlock != "" {
		return setBlock(authBlock)
	}
	return nil, authBlock == "", days
}

// PreviewRetention computes dry-run retention sweep counts for all active policies.
func (h *Handler) PreviewRetention(ctx context.Context) ([]RetentionPreviewItem, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermRetentionManage); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		return nil, err
	}

	policies, err := h.ListRetentionPolicies(ctx)
	if err != nil {
		return nil, err
	}
	signoffList, err := h.ListDisposalAuthorities(ctx)
	if err != nil {
		return nil, err
	}
	signoffMap := make(map[string]DisposalAuthoritySignoffRow, len(signoffList))
	for _, s := range signoffList {
		if s.CatalogueVersion == DisposalCatalogueVersion {
			signoffMap[s.Jurisdiction+"|"+s.DisposalClass] = s
		}
	}

	now := h.now()
	graceCutoff := now.Add(-time.Duration(HardDeleteGraceDays) * 24 * time.Hour)
	out := make([]RetentionPreviewItem, 0)

	for _, p := range policies {
		if !p.Active || !sweepResourceTypes[p.ResourceType] {
			continue
		}
		block, authority, effDays := sweepGatePolicy(p, signoffMap)
		if block != nil {
			out = append(out, RetentionPreviewItem{
				PolicyID:          p.ID,
				ResourceType:      p.ResourceType,
				Action:            p.Action,
				Blocked:           block,
				Due:               0,
				ProtectedOfficial: 0,
				HardDeleteDue:     0,
			})
			continue
		}
		cutoff := now.Add(-time.Duration(effDays) * 24 * time.Hour)
		due, prot, hard, err := h.previewCountsForPolicy(ctx, scope, p.ResourceType, p.Action, cutoff, graceCutoff, authority)
		if err != nil {
			return nil, err
		}
		out = append(out, RetentionPreviewItem{
			PolicyID:          p.ID,
			ResourceType:      p.ResourceType,
			Action:            p.Action,
			Blocked:           nil,
			Due:               due,
			ProtectedOfficial: prot,
			HardDeleteDue:     hard,
		})
	}
	return out, nil
}

func (h *Handler) previewCountsForPolicy(
	ctx context.Context,
	scope *db.TenantScope,
	resourceType, action string,
	cutoff, graceCutoff time.Time,
	authority bool,
) (due, protectedOfficial, hardDeleteDue int, err error) {
	orgID := scope.OrgID
	switch resourceType {
	case "application":
		anonFilter := ""
		if action == "anonymise" {
			anonFilter = " AND a.anonymised_at IS NULL"
		}
		officialPred := `(a.status = 'decided'
			OR EXISTS (SELECT 1 FROM decisions d WHERE d.organisation_id = $1 AND d.application_id = a.id AND d.status = 'finalised')
			OR EXISTS (SELECT 1 FROM certificates c WHERE c.organisation_id = $1 AND c.application_id = a.id AND c.status <> 'draft'))`
		notHeld := `NOT EXISTS (
			SELECT 1 FROM legal_holds lh
			WHERE lh.organisation_id = $1 AND lh.released_at IS NULL AND (
				(lh.resource_type = 'application' AND lh.resource_id = a.id::text)
				OR (lh.resource_type = 'evidence' AND lh.resource_id IN (SELECT e.id::text FROM evidence e WHERE e.application_id = a.id AND e.organisation_id = $1))
				OR (lh.resource_type = 'form_response' AND lh.resource_id IN (SELECT fr.id::text FROM form_responses fr INNER JOIN forms f ON f.id = fr.form_id WHERE f.application_id = a.id AND f.organisation_id = $1))
			)
		) AND NOT EXISTS (
			SELECT 1 FROM rights_requests rr
			WHERE rr.organisation_id = $1 AND rr.status IN ('received', 'in_progress')
			  AND (rr.application_id = a.id OR rr.client_id = a.client_id)
		)`
		officialClause := ""
		if !authority {
			officialClause = " AND NOT " + officialPred
		}
		if err = scope.QueryRow(ctx, `SELECT count(*) FROM applications a WHERE a.organisation_id = $1 AND a.deleted_at IS NULL AND a.created_at < $2`+anonFilter+` AND `+notHeld+officialClause, orgID, cutoff).Scan(&due); err != nil {
			return
		}
		if !authority {
			if err = scope.QueryRow(ctx, `SELECT count(*) FROM applications a WHERE a.organisation_id = $1 AND a.deleted_at IS NULL AND a.created_at < $2 AND `+notHeld+` AND `+officialPred, orgID, cutoff).Scan(&protectedOfficial); err != nil {
				return
			}
		}
		if action == "purge" {
			if err = scope.QueryRow(ctx, `SELECT count(*) FROM applications a WHERE a.organisation_id = $1 AND a.deleted_at IS NOT NULL AND a.deleted_at < $2 AND `+notHeld+officialClause, orgID, graceCutoff).Scan(&hardDeleteDue); err != nil {
				return
			}
		}
	case "evidence":
		anonFilter := ""
		if action == "anonymise" {
			anonFilter = " AND e.anonymised_at IS NULL"
		}
		officialPred := `EXISTS (
			SELECT 1 FROM applications a
			WHERE a.organisation_id = $1 AND a.id = e.application_id AND (
				a.status = 'decided'
				OR EXISTS (SELECT 1 FROM decisions d WHERE d.organisation_id = $1 AND d.application_id = a.id AND d.status = 'finalised')
				OR EXISTS (SELECT 1 FROM certificates c WHERE c.organisation_id = $1 AND c.application_id = a.id AND c.status <> 'draft')
			)
		)`
		notHeld := `NOT EXISTS (
			SELECT 1 FROM legal_holds lh
			WHERE lh.organisation_id = $1 AND lh.released_at IS NULL AND (
				(lh.resource_type = 'evidence' AND lh.resource_id = e.id::text)
				OR (lh.resource_type = 'application' AND lh.resource_id = e.application_id::text)
			)
		) AND NOT EXISTS (
			SELECT 1 FROM rights_requests rr
			WHERE rr.organisation_id = $1 AND rr.status IN ('received', 'in_progress')
			  AND (rr.application_id = e.application_id OR rr.client_id IN (SELECT a.client_id FROM applications a WHERE a.id = e.application_id AND a.organisation_id = $1))
		)`
		officialClause := ""
		if !authority {
			officialClause = " AND NOT " + officialPred
		}
		if err = scope.QueryRow(ctx, `SELECT count(*) FROM evidence e WHERE e.organisation_id = $1 AND e.deleted_at IS NULL AND e.created_at < $2`+anonFilter+` AND `+notHeld+officialClause, orgID, cutoff).Scan(&due); err != nil {
			return
		}
		if !authority {
			if err = scope.QueryRow(ctx, `SELECT count(*) FROM evidence e WHERE e.organisation_id = $1 AND e.deleted_at IS NULL AND e.created_at < $2 AND `+notHeld+` AND `+officialPred, orgID, cutoff).Scan(&protectedOfficial); err != nil {
				return
			}
		}
		if action == "purge" {
			if err = scope.QueryRow(ctx, `SELECT count(*) FROM evidence e WHERE e.organisation_id = $1 AND e.deleted_at IS NOT NULL AND e.deleted_at < $2 AND `+notHeld+officialClause, orgID, graceCutoff).Scan(&hardDeleteDue); err != nil {
				return
			}
		}
	case "form_response":
		anonFilter := ""
		if action == "anonymise" {
			anonFilter = " AND fr.anonymised_at IS NULL"
		}
		officialPred := `EXISTS (
			SELECT 1 FROM forms f
			INNER JOIN applications a ON a.id = f.application_id
			WHERE f.organisation_id = $1 AND f.id = fr.form_id AND (
				a.status = 'decided'
				OR EXISTS (SELECT 1 FROM decisions d WHERE d.organisation_id = $1 AND d.application_id = a.id AND d.status = 'finalised')
				OR EXISTS (SELECT 1 FROM certificates c WHERE c.organisation_id = $1 AND c.application_id = a.id AND c.status <> 'draft')
			)
		)`
		notHeld := `NOT EXISTS (
			SELECT 1 FROM legal_holds lh
			WHERE lh.organisation_id = $1 AND lh.released_at IS NULL AND (
				(lh.resource_type = 'form_response' AND lh.resource_id = fr.id::text)
				OR (lh.resource_type = 'application' AND lh.resource_id IN (SELECT f.application_id::text FROM forms f WHERE f.id = fr.form_id AND f.application_id IS NOT NULL))
			)
		) AND NOT EXISTS (
			SELECT 1 FROM rights_requests rr
			WHERE rr.organisation_id = $1 AND rr.status IN ('received', 'in_progress')
			  AND (
			    rr.application_id = (SELECT f.application_id FROM forms f WHERE f.id = fr.form_id)
			    OR rr.client_id IN (SELECT a.client_id FROM applications a WHERE a.id = (SELECT f.application_id FROM forms f WHERE f.id = fr.form_id) AND a.organisation_id = $1)
			  )
		)`
		officialClause := ""
		if !authority {
			officialClause = " AND NOT " + officialPred
		}
		if err = scope.QueryRow(ctx, `SELECT count(*) FROM form_responses fr WHERE fr.organisation_id = $1 AND fr.deleted_at IS NULL AND fr.submitted_at < $2`+anonFilter+` AND `+notHeld+officialClause, orgID, cutoff).Scan(&due); err != nil {
			return
		}
		if !authority {
			if err = scope.QueryRow(ctx, `SELECT count(*) FROM form_responses fr WHERE fr.organisation_id = $1 AND fr.deleted_at IS NULL AND fr.submitted_at < $2 AND `+notHeld+` AND `+officialPred, orgID, cutoff).Scan(&protectedOfficial); err != nil {
				return
			}
		}
		if action == "purge" {
			if err = scope.QueryRow(ctx, `SELECT count(*) FROM form_responses fr WHERE fr.organisation_id = $1 AND fr.deleted_at IS NOT NULL AND fr.deleted_at < $2 AND `+notHeld+officialClause, orgID, graceCutoff).Scan(&hardDeleteDue); err != nil {
				return
			}
		}
	}
	return
}

func (h *Handler) handleListRetentionPolicies(w http.ResponseWriter, r *http.Request) {
	items, err := h.ListRetentionPolicies(r.Context())
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) handleCreateRetentionPolicy(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := requirePerm(tc, permissions.PermRetentionManage); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	var body struct {
		ResourceType       string          `json:"resourceType"`
		RetentionDays      json.RawMessage `json:"retentionDays"`
		Action             string          `json:"action"`
		Jurisdiction       string          `json:"jurisdiction"`
		AuthorityReference *string         `json:"authorityReference"`
	}
	if err := decodeJSON(r, &body); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	dc, knownRT := disposalClassByResource[body.ResourceType]
	if !knownRT || disposalClassInfo[dc].destructionForbidden {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	if !validRetentionActions[body.Action] || !validJurisdictions[body.Jurisdiction] {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	days, ok := parseOptionalInt(body.RetentionDays)
	if !ok {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	var authRef *string
	if body.AuthorityReference != nil {
		trimmed := strings.TrimSpace(*body.AuthorityReference)
		if trimmed != "" {
			if utf8.RuneCountInString(trimmed) > 500 {
				middleware.WriteError(w, r, db.ErrValidation())
				return
			}
			authRef = &trimmed
		}
	}

	if body.Action == "retain" {
		if days != nil {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
	} else {
		if days == nil || *days < MinRetentionDays || *days > RetentionDaysSanityMax {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		if body.Action == "purge" && authRef == nil {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
	}

	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if body.Action == "purge" {
		signoff, err := h.currentSignoff(ctx, scope, body.Jurisdiction, dc)
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		if err := assertPurgeAllowed(signoff, *authRef, *days, dc); err != nil {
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

	id := db.NewUUIDv7()
	if _, err := tx.Exec(ctx, `
		INSERT INTO retention_policies (
			id, organisation_id, resource_type, disposal_class, jurisdiction,
			retention_days, action, disposal_authority_ref, active, created_by_user_id
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, false, $9)
	`, id, scope.OrgID, body.ResourceType, dc, body.Jurisdiction, days, body.Action, authRef, tc.UserID); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "retention.policy_drafted",
		ResourceType: "retention_policy",
		ResourceID:   &id,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data: map[string]any{
				"resourceType":         body.ResourceType,
				"disposalClass":        dc,
				"jurisdiction":         body.Jurisdiction,
				"retentionDays":        days,
				"action":               body.Action,
				"hasDisposalAuthority": authRef != nil,
			},
			Allow: []string{"resourceType", "disposalClass", "jurisdiction", "retentionDays", "action", "hasDisposalAuthority"},
		},
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]string{"id": id})
}

func (h *Handler) handleDeleteRetentionPolicy(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := requirePerm(tc, permissions.PermRetentionManage); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	id := chi.URLParam(r, "id")
	if !db.IsUUID(id) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var resourceType string
	err = tx.QueryRow(ctx, `
		UPDATE retention_policies
		SET active = false, deleted_at = now(), updated_at = now()
		WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
		RETURNING resource_type
	`, scope.OrgID, id).Scan(&resourceType)
	if errors.Is(err, pgx.ErrNoRows) {
		_ = tx.Commit(ctx)
		middleware.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "retention.policy_deleted",
		ResourceType: "retention_policy",
		ResourceID:   &id,
		Result:       audit.ResultSuccess,
		After:        &audit.MetaInput{Data: map[string]any{"resourceType": resourceType}, Allow: []string{"resourceType"}},
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *Handler) handleActivateRetentionPolicy(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := requirePerm(tc, permissions.PermRetentionManage); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	id := chi.URLParam(r, "id")
	if !db.IsUUID(id) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	policy, err := scanRetentionPolicy(scope.QueryRow(ctx, `
		SELECT id, organisation_id, resource_type, disposal_class, jurisdiction,
		       retention_days, action, disposal_authority_ref, active,
		       created_by_user_id, approved_by_user_id, approved_at,
		       created_at, updated_at, deleted_at
		FROM retention_policies
		WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
		LIMIT 1
	`, scope.OrgID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if policy.Active {
		middleware.WriteError(w, r, db.NewAppError(409, "ALREADY_ACTIVE", "This policy is already active."))
		return
	}
	createdBy := ""
	if policy.CreatedByUserID != nil {
		createdBy = *policy.CreatedByUserID
	}
	if err := permissions.AssertDifferentActor(tc.UserID, createdBy); err != nil {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}

	if policy.Action == "purge" {
		ref := ""
		if policy.DisposalAuthorityRef != nil {
			ref = strings.TrimSpace(*policy.DisposalAuthorityRef)
		}
		if policy.DisposalClass == nil || policy.Jurisdiction == nil || policy.RetentionDays == nil {
			middleware.WriteError(w, r, db.NewAppError(409, "AUTHORITY_REQUIRED", "A purge needs a finite retention period and a disposal authority reference."))
			return
		}
		if ref == "" {
			middleware.WriteError(w, r, db.NewAppError(409, "AUTHORITY_REQUIRED", "A purge requires a disposal authority reference."))
			return
		}
		signoff, err := h.currentSignoff(ctx, scope, *policy.Jurisdiction, *policy.DisposalClass)
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		if err := assertPurgeAllowed(signoff, ref, *policy.RetentionDays, *policy.DisposalClass); err != nil {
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

	updated, err := scanRetentionPolicy(tx.QueryRow(ctx, `
		UPDATE retention_policies
		SET active = true, approved_by_user_id = $1, approved_at = now(), updated_at = now()
		WHERE organisation_id = $2 AND id = $3 AND active = false AND deleted_at IS NULL
		RETURNING id, organisation_id, resource_type, disposal_class, jurisdiction,
		          retention_days, action, disposal_authority_ref, active,
		          created_by_user_id, approved_by_user_id, approved_at,
		          created_at, updated_at, deleted_at
	`, tc.UserID, scope.OrgID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	hasAuth := updated.DisposalAuthorityRef != nil && strings.TrimSpace(*updated.DisposalAuthorityRef) != ""
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "retention.policy_activated",
		ResourceType: "retention_policy",
		ResourceID:   &updated.ID,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data: map[string]any{
				"action":               updated.Action,
				"hasDisposalAuthority": hasAuth,
				"approvedByUserId":     tc.UserID,
			},
			Allow: []string{"action", "hasDisposalAuthority", "approvedByUserId"},
		},
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"id": updated.ID, "active": updated.Active})
}

func (h *Handler) handleListLegalHolds(w http.ResponseWriter, r *http.Request) {
	items, err := h.ListLegalHolds(r.Context())
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) handlePlaceLegalHold(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := requirePerm(tc, permissions.PermRetentionManage); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	var body struct {
		ResourceType string `json:"resourceType"`
		ResourceID   string `json:"resourceId"`
		Reason       string `json:"reason"`
	}
	if err := decodeJSON(r, &body); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	reason := strings.TrimSpace(body.Reason)
	if !sweepResourceTypes[body.ResourceType] || !db.IsUUID(body.ResourceID) ||
		reason == "" || utf8.RuneCountInString(reason) > 2000 {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}

	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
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

	var exists bool
	switch body.ResourceType {
	case "application":
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM applications WHERE organisation_id = $1 AND id = $2)`, scope.OrgID, body.ResourceID).Scan(&exists)
	case "evidence":
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM evidence WHERE organisation_id = $1 AND id = $2)`, scope.OrgID, body.ResourceID).Scan(&exists)
	case "form_response":
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM form_responses WHERE organisation_id = $1 AND id = $2)`, scope.OrgID, body.ResourceID).Scan(&exists)
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if !exists {
		middleware.WriteError(w, r, db.NewAppError(404, "RETENTION_TARGET_MISSING", "Legal hold target does not exist"))
		return
	}

	id := db.NewUUIDv7()
	if _, err := tx.Exec(ctx, `
		INSERT INTO legal_holds (id, organisation_id, resource_type, resource_id, reason, placed_by_user_id)
		VALUES ($1, $2, $3, $4, $5, $6)
	`, id, scope.OrgID, body.ResourceType, body.ResourceID, reason, tc.UserID); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "retention.hold_placed",
		ResourceType: "retention_policy",
		ResourceID:   &id,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data:  map[string]any{"resourceType": body.ResourceType, "resourceId": body.ResourceID},
			Allow: []string{"resourceType", "resourceId"},
		},
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]string{"id": id})
}

func (h *Handler) handleReleaseLegalHold(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := requirePerm(tc, permissions.PermRetentionManage); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	id := chi.URLParam(r, "id")
	if !db.IsUUID(id) {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, `
		UPDATE legal_holds
		SET released_at = now(), released_by_user_id = $1, updated_at = now()
		WHERE organisation_id = $2 AND id = $3 AND released_at IS NULL
	`, tc.UserID, scope.OrgID, id)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "retention.hold_released",
		ResourceType: "retention_policy",
		ResourceID:   &id,
		Result:       audit.ResultSuccess,
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *Handler) handleListDisposalClasses(w http.ResponseWriter, r *http.Request) {
	cat, err := h.ListDisposalCatalogue(r.Context())
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, cat)
}

func (h *Handler) handleListDisposalAuthorities(w http.ResponseWriter, r *http.Request) {
	items, err := h.ListDisposalAuthorities(r.Context())
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) handleSignDisposalAuthority(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := requirePerm(tc, permissions.PermRetentionManage); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	var body struct {
		Jurisdiction         string          `json:"jurisdiction"`
		DisposalClass        string          `json:"disposalClass"`
		AuthorityReference   string          `json:"authorityReference"`
		Permanent            *bool           `json:"permanent"`
		MinimumRetentionDays json.RawMessage `json:"minimumRetentionDays"`
		Notes                *string         `json:"notes"`
	}
	if err := decodeJSON(r, &body); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	info, knownDC := disposalClassInfo[body.DisposalClass]
	authRef := strings.TrimSpace(body.AuthorityReference)
	if !validJurisdictions[body.Jurisdiction] || !knownDC || body.Permanent == nil ||
		authRef == "" || utf8.RuneCountInString(authRef) > 500 {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	permanent := *body.Permanent
	if info.destructionForbidden && !permanent {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	minDays, ok := parseOptionalInt(body.MinimumRetentionDays)
	if !ok {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	if permanent && minDays != nil {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	if minDays != nil && (*minDays < 1 || *minDays > RetentionDaysSanityMax) {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	var notes *string
	if body.Notes != nil {
		n := strings.TrimSpace(*body.Notes)
		if utf8.RuneCountInString(n) > 2000 {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		notes = &n
	}

	scope, err := db.ScopeFromContext(ctx, h.pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	now := h.now()
	if _, err := tx.Exec(ctx, `
		UPDATE disposal_authority_signoffs
		SET superseded_at = $1, updated_at = now()
		WHERE organisation_id = $2 AND jurisdiction = $3 AND disposal_class = $4 AND superseded_at IS NULL
	`, now, scope.OrgID, body.Jurisdiction, body.DisposalClass); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	id := db.NewUUIDv7()
	if _, err := tx.Exec(ctx, `
		INSERT INTO disposal_authority_signoffs (
			id, organisation_id, jurisdiction, disposal_class, catalogue_version,
			authority_reference, permanent, minimum_retention_days, notes,
			signed_off_by_user_id, signed_off_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
	`, id, scope.OrgID, body.Jurisdiction, body.DisposalClass, DisposalCatalogueVersion,
		authRef, permanent, minDays, notes, tc.UserID, now); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "retention.authority_signed",
		ResourceType: "disposal_authority",
		ResourceID:   &id,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data: map[string]any{
				"jurisdiction":     body.Jurisdiction,
				"disposalClass":    body.DisposalClass,
				"permanent":        permanent,
				"catalogueVersion": DisposalCatalogueVersion,
			},
			Allow: []string{"jurisdiction", "disposalClass", "permanent", "catalogueVersion"},
		},
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]string{"id": id})
}

func (h *Handler) handleDestructionRegister(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	items, err := h.ListDestructionRegister(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if r.URL.Query().Get("format") == "csv" {
		tc, _ := db.RequireTenantContext(ctx)
		rows := make([][]any, len(items))
		for i, item := range items {
			rows[i] = []any{
				item.DestroyedAt,
				item.ResourceType,
				item.ResourceID,
				item.DisposalClass,
				item.Jurisdiction,
				item.AuthorityReference,
				item.PolicyID,
				item.CorrelationID,
			}
		}
		csv := CSVBOM + ToCSV(DestructionRegisterCSVColumns, rows)
		orgID := tc.OrganisationID
		if _, err := audit.RecordAudit(ctx, h.pool, audit.EventInput{
			Action:       "retention.register_exported",
			ResourceType: "destruction_register",
			ResourceID:   &orgID,
			Result:       audit.ResultSuccess,
			After:        &audit.MetaInput{Data: map[string]any{"rows": len(items)}, Allow: []string{"rows"}},
		}); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="destruction-register.csv"`)
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(csv))
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) handleRetentionPreview(w http.ResponseWriter, r *http.Request) {
	items, err := h.PreviewRetention(r.Context())
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

// Suppress unused import warnings if fmt is only needed conditionally.
var _ = fmt.Sprintf
