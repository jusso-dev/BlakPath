// Package pagedata serves all `/api/page-data/*` aggregate JSON endpoints
// consumed by the BlakPath React SPA layouts and route views.
//
// PRODUCT INVARIANT: BlakPath NEVER determines Aboriginality. Nothing in this
// package scores, ranks, predicts, infers, auto-approves, or auto-rejects
// identity. All outcomes, reviews, family-link approvals, and certificates
// remain explicit recorded human acts.
package pagedata

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jusso-dev/BlakPath/backend/internal/config"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/applications"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/certificates"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/correspondence"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/forms"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/governance"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/meetings"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
	"github.com/jusso-dev/BlakPath/backend/internal/tenantcrypto"
)

// Deps holds all dependencies required to assemble page-data aggregates.
type Deps struct {
	Pool           *pgxpool.Pool
	Config         *config.Config
	Auth           *middleware.Authenticator
	Crypto         *tenantcrypto.Service
	Limiter        *middleware.RateLimiter
	Applications   *applications.Handler
	Meetings       *meetings.Handler
	Certificates   *certificates.Handler
	Correspondence *correspondence.Handler
	Forms          *forms.Handler
	Governance     *governance.Handler
}

// Handler mounts and serves all `/api/page-data/*` endpoints.
type Handler struct {
	deps Deps
	Now  func() time.Time

	fallbackOnce    sync.Once
	fallbackLimiter *middleware.RateLimiter
}

// NewHandler constructs a pagedata Handler from deps.
func NewHandler(deps Deps) *Handler {
	return &Handler{
		deps: deps,
		Now:  time.Now,
	}
}

func (h *Handler) now() time.Time {
	if h != nil && h.Now != nil {
		return h.Now().UTC()
	}
	return time.Now().UTC()
}

func (h *Handler) effectiveLimiter() *middleware.RateLimiter {
	if h.deps.Limiter != nil {
		return h.deps.Limiter
	}
	h.fallbackOnce.Do(func() {
		h.fallbackLimiter = middleware.NewRateLimiter(middleware.NewMemoryCounterStore(nil), h.deps.Config)
	})
	return h.fallbackLimiter
}

// RegisterRoutes mounts every `/api/page-data/*` endpoint onto r.
func (h *Handler) RegisterRoutes(r chi.Router) {
	withTenantNoMFA := func(sr chi.Router) {
		if h.deps.Auth != nil {
			sr.Use(h.deps.Auth.RequireTenant)
		}
	}
	withTenantStaffMFA := func(sr chi.Router) {
		if h.deps.Auth != nil {
			sr.Use(h.deps.Auth.RequireTenant)
			sr.Use(h.deps.Auth.RequireStaffMFA)
		}
	}
	withOperator := func(sr chi.Router) {
		if h.deps.Auth != nil {
			sr.Use(h.deps.Auth.RequirePlatformOperator(0))
		}
	}

	// 1. Shell endpoints (4) — each enforces its own session/org/MFA/key policy.
	r.Get("/api/page-data/shell/applicant", h.handleApplicantShell)
	r.Get("/api/page-data/shell/staff", h.handleStaffShell)
	r.Get("/api/page-data/shell/key-custody", h.handleKeyCustodyShell)
	r.Get("/api/page-data/shell/operator", h.handleOperatorShell)

	// 2. Auth / Pre-Tenant / Public Dynamic endpoints (8)
	r.Get("/api/page-data/home", h.handleHomeRedirect)
	r.Get("/api/page-data/select-organisation", h.handleSelectOrganisation)
	r.Get("/api/page-data/organisations", h.handlePublicOrganisations)
	r.Get("/api/page-data/organisations/{slug}/apply", h.handleOrganisationApply)
	r.Get("/api/page-data/verify/{code}", h.handlePublicVerify)
	r.Get("/api/page-data/public-forms/{token}", h.handlePublicForm)
	r.Get("/api/page-data/public-correspondence/{token}", h.handlePublicCorrespondence)
	r.Get("/api/page-data/join/{token}", h.handleJoinInvitation)

	// 3. Applicant Portal endpoints (2) — RequireTenant without StaffMFA.
	r.Group(func(pr chi.Router) {
		withTenantNoMFA(pr)
		pr.Get("/api/page-data/portal", h.handlePortalList)
		pr.Get("/api/page-data/portal/{id}", h.handlePortalDetail)
	})

	// 4. Operator endpoints (2) — RequirePlatformOperator(0).
	r.Group(func(or chi.Router) {
		withOperator(or)
		or.Get("/api/page-data/operator/break-glass", h.handleOperatorBreakGlass)
		or.Get("/api/page-data/operator/feature-flags", h.handleOperatorFeatureFlags)
	})

	// 5. Key-custody settings page (1) — accessible when tenant key is locked;
	// enforces session + 10m step-up + tenant:configure inside handler without StaffMFA block.
	r.Get("/api/page-data/settings/encryption-keys", h.handleSettingsEncryptionKeys)

	// 6. Core Staff & Admin/Compliance/Settings endpoints (26) — RequireTenant + RequireStaffMFA.
	r.Group(func(sr chi.Router) {
		withTenantStaffMFA(sr)

		// Core Staff (9)
		sr.Get("/api/page-data/dashboard", h.handleDashboard)
		sr.Get("/api/page-data/applications", h.handleApplications)
		sr.Get("/api/page-data/applications/{id}", h.handleApplicationDetail)
		sr.Get("/api/page-data/board", h.handleBoard)
		sr.Get("/api/page-data/clients", h.handleClients)
		sr.Get("/api/page-data/meetings", h.handleMeetings)
		sr.Get("/api/page-data/meetings/{id}", h.handleMeetingDetail)
		sr.Get("/api/page-data/forms", h.handleForms)
		sr.Get("/api/page-data/forms/{id}", h.handleFormDetail)

		// Admin, Audit, Compliance & Settings (17 here + encryption-keys above = 18)
		sr.Get("/api/page-data/audit", h.handleAudit)
		sr.Get("/api/page-data/audit/review", h.handleAuditReview)
		sr.Get("/api/page-data/consents", h.handleConsents)
		sr.Get("/api/page-data/imports", h.handleImports)
		sr.Get("/api/page-data/reports", h.handleReports)
		sr.Get("/api/page-data/representatives", h.handleRepresentatives)
		sr.Get("/api/page-data/rights-requests", h.handleRightsRequests)
		sr.Get("/api/page-data/settings/api-keys", h.handleSettingsAPIKeys)
		sr.Get("/api/page-data/settings/break-glass", h.handleSettingsBreakGlass)
		sr.Get("/api/page-data/settings/certificate", h.handleSettingsCertificate)
		sr.Get("/api/page-data/settings/correspondence", h.handleSettingsCorrespondence)
		sr.Get("/api/page-data/settings/organisation", h.handleSettingsOrganisation)
		sr.Get("/api/page-data/settings/people", h.handleSettingsPeople)
		sr.Get("/api/page-data/settings/retention", h.handleSettingsRetention)
		sr.Get("/api/page-data/settings/sso", h.handleSettingsSSO)
		sr.Get("/api/page-data/settings/teams", h.handleSettingsTeams)
		sr.Get("/api/page-data/settings/webhooks", h.handleSettingsWebhooks)
	})
}

// --- Shared session, tenancy, permission, and formatting helpers ---

func (h *Handler) loadOptionalSession(ctx context.Context, r *http.Request) (*middleware.AuthSession, error) {
	if sess, ok := middleware.GetAuthSession(ctx); ok {
		return sess, nil
	}
	if h.deps.Auth == nil {
		return nil, nil
	}
	return h.deps.Auth.LoadSession(ctx, r)
}

func (h *Handler) requireSession(ctx context.Context, r *http.Request) (*middleware.AuthSession, error) {
	sess, err := h.loadOptionalSession(ctx, r)
	if err != nil {
		return nil, err
	}
	if sess == nil {
		return nil, db.ErrUnauthorized()
	}
	return sess, nil
}

func writeDomainError(w http.ResponseWriter, r *http.Request, err error) {
	if err == nil {
		return
	}
	if _, ok := permissions.IsAuthorizationError(err); ok {
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	middleware.WriteError(w, r, err)
}

func isTenantKeyError(err error) bool {
	if appErr, ok := db.AsAppError(err); ok {
		return appErr.Code == "TENANT_KEY_LOCKED" || appErr.Code == "TENANT_KEY_UNAVAILABLE"
	}
	return false
}

func isForbiddenError(err error) bool {
	if _, ok := permissions.IsAuthorizationError(err); ok {
		return true
	}
	if appErr, ok := db.AsAppError(err); ok {
		return appErr.HTTPStatus == http.StatusForbidden || appErr.HTTPStatus == http.StatusNotFound
	}
	return false
}

func hasPerm(tc *db.TenantContext, perm permissions.Permission) bool {
	return tc != nil && tc.HasPermission(string(perm))
}

func hasAnyPerm(tc *db.TenantContext, perms ...permissions.Permission) bool {
	if tc == nil {
		return false
	}
	for _, p := range perms {
		if tc.HasPermission(string(p)) {
			return true
		}
	}
	return false
}

func isApplicantOnlyRoleSet(roles []string) bool {
	if len(roles) == 0 {
		return false
	}
	for _, slug := range roles {
		if slug != string(permissions.RoleApplicant) && slug != string(permissions.RoleApplicantRepresentative) {
			return false
		}
	}
	return true
}

func orgDisplayName(legalName string, tradingName *string) string {
	if tradingName != nil && strings.TrimSpace(*tradingName) != "" {
		return strings.TrimSpace(*tradingName)
	}
	return legalName
}

func formatTimeISO(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

func formatOptTimeISO(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := formatTimeISO(*t)
	return &s
}

func sydneyTodayDate(now time.Time) string {
	loc, err := time.LoadLocation("Australia/Sydney")
	if err != nil {
		loc = time.FixedZone("AEST", 10*3600)
	}
	return now.In(loc).Format("2006-01-02")
}

// ShellOrganisation is the lightweight membership projection rendered in shells and picker.
type ShellOrganisation struct {
	OrganisationID   string `json:"organisationId"`
	OrganisationName string `json:"organisationName"`
	Slug             string `json:"slug"`
}

func (h *Handler) listMembershipsForUser(ctx context.Context, userID string) ([]ShellOrganisation, error) {
	rows, err := h.deps.Pool.Query(ctx, `
		SELECT m.organisation_id, o.legal_name, o.trading_name, o.slug
		FROM public.blakpath_list_user_memberships($1) m
		INNER JOIN organisations o ON o.id = m.organisation_id
		WHERE m.membership_status = 'active'
		  AND o.status IN ('draft', 'onboarding', 'active')
		ORDER BY o.legal_name ASC
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	orgs := make([]ShellOrganisation, 0)
	for rows.Next() {
		var (
			orgID, legalName, slug string
			tradingName            *string
		)
		if err := rows.Scan(&orgID, &legalName, &tradingName, &slug); err != nil {
			return nil, err
		}
		orgs = append(orgs, ShellOrganisation{
			OrganisationID:   orgID,
			OrganisationName: orgDisplayName(legalName, tradingName),
			Slug:             slug,
		})
	}
	return orgs, rows.Err()
}

// organisationAccessForUser returns "ok" (active membership + operational org),
// "unavailable" (active membership + suspended/closed org), or "none".
func (h *Handler) organisationAccessForUser(ctx context.Context, userID, orgID string) (string, error) {
	var orgStatus string
	err := db.ScopeFor(h.deps.Pool, orgID).QueryRow(ctx, `
		SELECT o.status
		FROM memberships m
		INNER JOIN organisations o ON o.id = m.organisation_id
		WHERE m.user_id = $1 AND m.organisation_id = $2 AND m.status = 'active'
		LIMIT 1
	`, userID, orgID).Scan(&orgStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return "none", nil
	}
	if err != nil {
		return "", err
	}
	switch orgStatus {
	case "draft", "onboarding", "active":
		return "ok", nil
	default:
		return "unavailable", nil
	}
}

func (h *Handler) hasUnavailableMembership(ctx context.Context, userID string) (bool, error) {
	var exists bool
	err := h.deps.Pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM public.blakpath_list_user_memberships($1) m
			INNER JOIN organisations o ON o.id = m.organisation_id
			WHERE m.membership_status = 'active'
			  AND o.status NOT IN ('draft', 'onboarding', 'active')
		)
	`, userID).Scan(&exists)
	return exists, err
}

func (h *Handler) listRoleSlugsForUserOrg(ctx context.Context, userID, orgID string) ([]string, error) {
	rows, err := db.ScopeFor(h.deps.Pool, orgID).Query(ctx, `
		SELECT r.slug
		FROM memberships m
		INNER JOIN membership_roles mr ON mr.membership_id = m.id
		INNER JOIN roles r ON r.id = mr.role_id
		WHERE m.user_id = $1 AND m.organisation_id = $2 AND m.status = 'active'
	`, userID, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	slugs := make([]string, 0)
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		slugs = append(slugs, s)
	}
	return slugs, rows.Err()
}

func (h *Handler) loadStaffIdleTimeoutMinutes(ctx context.Context, orgID string) int {
	var sec *int
	err := db.ScopeFor(h.deps.Pool, orgID).QueryRow(ctx, `
		SELECT staff_idle_timeout_seconds
		FROM organisation_settings
		WHERE organisation_id = $1
		LIMIT 1
	`, orgID).Scan(&sec)
	if err != nil {
		sec = nil
	}
	resolved := middleware.ResolveStaffIdleTimeoutSeconds(sec)
	if resolved <= 0 {
		return middleware.StaffIdleTimeoutDefaultSeconds / 60
	}
	return resolved / 60
}

// loadOrgKeyLockedStatus returns a non-nil status pointer when an organisation
// has an organisation_keys row whose status is not "active".
func (h *Handler) loadOrgKeyLockedStatus(ctx context.Context, orgID string) (*string, error) {
	var status string
	err := db.ScopeFor(h.deps.Pool, orgID).QueryRow(ctx, `
		SELECT status::text
		FROM organisation_keys
		WHERE organisation_id = $1
		LIMIT 1
	`, orgID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if status == "active" {
		return nil, nil
	}
	return &status, nil
}

// StaffToolLink is one navigation tool entry in the staff shell dropdown.
type StaffToolLink struct {
	Href  string `json:"href"`
	Label string `json:"label"`
}

var (
	consentWritePerms = []permissions.Permission{
		permissions.PermApplicationCreate,
		permissions.PermApplicationUpdateIntake,
		permissions.PermApplicationAssign,
	}
	consentReadPerms = []permissions.Permission{
		permissions.PermApplicationCreate,
		permissions.PermApplicationUpdateIntake,
		permissions.PermApplicationAssign,
		permissions.PermApplicationReadAny,
		permissions.PermApplicationReadAssigned,
	}
	representativeListPerms = []permissions.Permission{
		permissions.PermApplicationUpdateIntake,
		permissions.PermApplicationAssign,
	}
	rightsRequestPerms = []permissions.Permission{
		permissions.PermReportExport,
		permissions.PermCorrespondenceSend,
	}
	rightsRequestCaseReadPerms = []permissions.Permission{
		permissions.PermApplicationReadAny,
		permissions.PermApplicationReadAssigned,
	}
)

type staffToolSpec struct {
	Href  string
	Label string
	AnyOf []permissions.Permission
}

// staffToolSpecs mirrors STAFF_TOOL_LINKS in src/lib/navigation/staff-tools.ts in exact order.
var staffToolSpecs = []staffToolSpec{
	{
		Href:  "/reports",
		Label: "Reports",
		AnyOf: []permissions.Permission{permissions.PermReportView, permissions.PermReportExport},
	},
	{
		Href:  "/imports",
		Label: "Imports",
		AnyOf: []permissions.Permission{permissions.PermApplicationCreate},
	},
	{
		Href:  "/consents",
		Label: "Consents",
		AnyOf: consentReadPerms,
	},
	{
		Href:  "/representatives",
		Label: "Representatives",
		AnyOf: representativeListPerms,
	},
	{
		Href:  "/rights-requests",
		Label: "Rights requests",
		AnyOf: rightsRequestPerms,
	},
	{
		Href:  "/settings/api-keys",
		Label: "API keys",
		AnyOf: []permissions.Permission{permissions.PermTenantConfigure},
	},
	{
		Href:  "/settings/webhooks",
		Label: "Webhooks",
		AnyOf: []permissions.Permission{permissions.PermTenantConfigure},
	},
	{
		Href:  "/settings/sso",
		Label: "Single sign-on",
		AnyOf: []permissions.Permission{permissions.PermTenantConfigure},
	},
	{
		Href:  "/settings/retention",
		Label: "Retention",
		AnyOf: []permissions.Permission{permissions.PermRetentionManage},
	},
	{
		Href:  "/audit",
		Label: "Audit trail",
		AnyOf: []permissions.Permission{permissions.PermAuditView},
	},
	{
		Href:  "/settings/break-glass",
		Label: "Break-glass",
		AnyOf: []permissions.Permission{permissions.PermBreakGlassApprove},
	},
}

func visibleStaffTools(perms map[string]bool) []StaffToolLink {
	out := make([]StaffToolLink, 0, len(staffToolSpecs))
	for _, spec := range staffToolSpecs {
		allowed := false
		for _, p := range spec.AnyOf {
			if perms[string(p)] {
				allowed = true
				break
			}
		}
		if allowed {
			out = append(out, StaffToolLink{Href: spec.Href, Label: spec.Label})
		}
	}
	return out
}
