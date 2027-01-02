// Package tenancy implements BlakPath's organisation, readiness, activation,
// settings, domains, AI-features opt-in, customer-managed KMS keys,
// memberships, membership invitations, and custom RBAC roles HTTP endpoints.
package tenancy

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jusso-dev/BlakPath/backend/internal/config"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/email"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
	"github.com/jusso-dev/BlakPath/backend/internal/tenantcrypto"
)

// TxtLookupResult holds the outcome of a DNS TXT lookup for domain verification.
type TxtLookupResult struct {
	OK      bool
	Records []string
	Reason  string // "absent" | "unavailable"
}

// TxtLookupFunc resolves DNS TXT records for hostname.
type TxtLookupFunc func(ctx context.Context, hostname string) TxtLookupResult

// Dependencies bundles the collaborators required by tenancy.Handler.
type Dependencies struct {
	Pool          *pgxpool.Pool
	Config        *config.Config
	Authenticator *middleware.Authenticator
	RateLimiter   *middleware.RateLimiter
	TenantCrypto  *tenantcrypto.Service
	Mailer        *email.Sender
	Logger        *slog.Logger
	TxtLookup     TxtLookupFunc
	Now           func() time.Time
}

// Handler serves all tenancy, organisation settings, keys, memberships,
// invitations, and roles API endpoints.
type Handler struct {
	Pool          *pgxpool.Pool
	Config        *config.Config
	Authenticator *middleware.Authenticator
	RateLimiter   *middleware.RateLimiter
	TenantCrypto  *tenantcrypto.Service
	Mailer        *email.Sender
	Logger        *slog.Logger
	TxtLookup     TxtLookupFunc
	Now           func() time.Time
}

// NewHandler constructs a tenancy Handler.
func NewHandler(deps Dependencies) (*Handler, error) {
	if deps.Config == nil {
		return nil, errors.New("tenancy: config is required")
	}
	auth := deps.Authenticator
	if auth == nil && deps.Pool != nil {
		auth = middleware.NewAuthenticator(deps.Pool, deps.Config)
	}
	tc := deps.TenantCrypto
	if tc == nil && deps.Pool != nil {
		tc = tenantcrypto.NewService(deps.Pool, deps.Config, nil)
	}
	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}
	txtLookup := deps.TxtLookup
	if txtLookup == nil {
		txtLookup = defaultTxtLookup
	}
	nowFn := deps.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Handler{
		Pool:          deps.Pool,
		Config:        deps.Config,
		Authenticator: auth,
		RateLimiter:   deps.RateLimiter,
		TenantCrypto:  tc,
		Mailer:        deps.Mailer,
		Logger:        logger,
		TxtLookup:     txtLookup,
		Now:           nowFn,
	}, nil
}

// RegisterRoutes mounts all tenancy HTTP routes on r.
func (h *Handler) RegisterRoutes(r chi.Router) {
	requireAuth := h.Authenticator.RequireAuth
	requireTenant := h.Authenticator.RequireTenant
	requireStaffMFA := h.Authenticator.RequireStaffMFA
	requireStepUp5m := h.Authenticator.RequireRecentAuth(middleware.StepUpWindows.Privileged)

	// Pre-tenant organisation routes (authenticated session, no active org required)
	r.With(requireAuth).Get("/api/organisations", h.handleListOrganisations)
	r.With(requireAuth).Post("/api/organisations/active", h.handleSetActiveOrganisation)
	r.With(requireAuth).Post("/api/organisations/applications", h.handleStartPublicApplication)

	// Session idle timeout policy
	r.With(requireTenant, requireStaffMFA).Get("/api/organisations/session-policy", h.handleGetSessionPolicy)
	r.With(requireAuth, requireStepUp5m, requireTenant, requireStaffMFA).Patch("/api/organisations/session-policy", h.handlePatchSessionPolicy)

	// Readiness & activation
	r.With(requireTenant, requireStaffMFA).Get("/api/organisation/readiness", h.handleGetReadiness)
	r.With(requireTenant, requireStaffMFA).Patch("/api/organisation/readiness", h.handlePatchReadiness)
	r.With(requireAuth, requireStepUp5m, requireTenant, requireStaffMFA).Post("/api/organisation/activation", h.handleActivateOrganisation)

	// Organisation settings
	r.With(requireTenant, requireStaffMFA).Get("/api/organisation-settings", h.handleGetOrganisationSettings)
	r.With(requireTenant, requireStaffMFA).Patch("/api/organisation-settings", h.handlePatchOrganisationSettings)

	// Organisation KMS keys & health check
	r.With(requireTenant, requireStaffMFA).Get("/api/organisation-keys", h.handleGetOrganisationKey)
	r.With(requireAuth, requireStepUp5m, requireTenant, requireStaffMFA).Post("/api/organisation-keys", h.handleSubmitOrganisationKey)
	r.With(requireAuth, requireStepUp5m, requireTenant, requireStaffMFA).Post("/api/organisation-key/health-check", h.handleKeyHealthCheck)

	// Organisation DNS domains
	r.With(requireTenant, requireStaffMFA).Get("/api/organisation-domains", h.handleListOrganisationDomains)
	r.With(requireAuth, requireStepUp5m, requireTenant, requireStaffMFA).Post("/api/organisation-domains", h.handleAddOrganisationDomain)
	r.With(requireAuth, requireStepUp5m, requireTenant, requireStaffMFA).Post("/api/organisation-domains/{id}/verify", h.handleVerifyOrganisationDomain)
	r.With(requireAuth, requireStepUp5m, requireTenant, requireStaffMFA).Delete("/api/organisation-domains/{id}", h.handleDeleteOrganisationDomain)

	// AI features opt-in
	r.With(requireTenant, requireStaffMFA).Get("/api/settings/ai-features", h.handleGetAIFeatures)
	r.With(requireAuth, requireStepUp5m, requireTenant, requireStaffMFA).Post("/api/settings/ai-features", h.handleSetAIFeatures)

	// Memberships
	r.With(requireTenant, requireStaffMFA).Get("/api/memberships", h.handleListMemberships)
	r.With(requireAuth, requireStepUp5m, requireTenant, requireStaffMFA).Post("/api/memberships", h.handleAddMember)
	r.With(requireAuth, requireStepUp5m, requireTenant, requireStaffMFA).Patch("/api/memberships/{id}", h.handlePatchMembership)
	r.With(requireAuth, requireStepUp5m, requireTenant, requireStaffMFA).Delete("/api/memberships/{id}/email-suppression", h.handleClearMembershipSuppression)

	// Membership invitations
	r.With(requireTenant, requireStaffMFA).Get("/api/membership-invitations", h.handleListInvitations)
	r.With(requireAuth, requireStepUp5m, requireTenant, requireStaffMFA).Post("/api/membership-invitations", h.handleCreateInvitation)
	r.With(requireAuth, requireStepUp5m, requireTenant, requireStaffMFA).Delete("/api/membership-invitations/{id}", h.handleRevokeInvitation)
	r.With(requireAuth, requireStepUp5m, requireTenant, requireStaffMFA).Post("/api/membership-invitations/{id}/resend", h.handleResendInvitation)
	r.With(requireAuth, requireStepUp5m, requireTenant, requireStaffMFA).Delete("/api/membership-invitations/{id}/email-suppression", h.handleClearInvitationSuppression)

	// Pre-tenant / invite-bound invitation endpoints
	r.Post("/api/membership-invitations/accept", h.handleAcceptInvitation)
	r.Post("/api/membership-invitations/create-account", h.handleCreateInvitedAccount)

	// Custom RBAC roles
	r.With(requireTenant, requireStaffMFA).Get("/api/roles", h.handleListRoles)
	r.With(requireAuth, requireStepUp5m, requireTenant, requireStaffMFA).Post("/api/roles", h.handleCreateRole)
	r.With(requireAuth, requireStepUp5m, requireTenant, requireStaffMFA).Patch("/api/roles/{id}", h.handleUpdateRole)
	r.With(requireAuth, requireStepUp5m, requireTenant, requireStaffMFA).Delete("/api/roles/{id}", h.handleDeleteRole)
}

func (h *Handler) now() time.Time {
	if h != nil && h.Now != nil {
		return h.Now().UTC()
	}
	return time.Now().UTC()
}

func (h *Handler) appOrigin() string {
	if h.Config != nil {
		if o, err := h.Config.AppOrigin(); err == nil {
			return o
		}
	}
	return "http://localhost:3000"
}

func (h *Handler) requestOrigin(r *http.Request) string {
	if r != nil {
		if orig := strings.TrimSpace(r.Header.Get("Origin")); orig != "" {
			return strings.TrimRight(orig, "/")
		}
		if r.Host != "" {
			scheme := "http"
			if r.TLS != nil || (h.Config != nil && h.Config.IsProduction()) {
				scheme = "https"
			}
			return scheme + "://" + r.Host
		}
	}
	return h.appOrigin()
}

func decodeJSON(r *http.Request, dst any) error {
	if r == nil || r.Body == nil {
		return db.ErrInvalidRequest()
	}
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	if err := dec.Decode(dst); err != nil {
		return db.ErrValidation()
	}
	return nil
}

func requirePerm(ctx context.Context, perm permissions.Permission) (*db.TenantContext, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if !tc.HasPermission(string(perm)) {
		return nil, db.ErrForbidden()
	}
	return tc, nil
}

func requireWritableScope(ctx context.Context, pool *pgxpool.Pool) (*db.TenantContext, *db.TenantScope, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, nil, err
	}
	scope, err := db.ScopeFromContext(ctx, pool)
	if err != nil {
		return nil, nil, err
	}
	if err := scope.AssertWritable(); err != nil {
		return nil, nil, err
	}
	return tc, scope, nil
}

func expireSessionDataCookies(w http.ResponseWriter) {
	names := []string{
		"blakpath.session_data",
		"__Secure-blakpath.session_data",
		"__Host-blakpath.session_data",
	}
	for _, name := range names {
		http.SetCookie(w, &http.Cookie{
			Name:     name,
			Value:    "",
			Path:     "/",
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
			Secure:   strings.HasPrefix(name, "__Secure-") || strings.HasPrefix(name, "__Host-"),
			MaxAge:   -1,
			Expires:  time.Unix(0, 0).UTC(),
		})
	}
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func isForeignKeyViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23503"
}

func defaultTxtLookup(ctx context.Context, hostname string) TxtLookupResult {
	records, err := net.DefaultResolver.LookupTXT(ctx, hostname)
	if err != nil {
		var dnsErr *net.DNSError
		if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
			return TxtLookupResult{OK: false, Reason: "absent"}
		}
		return TxtLookupResult{OK: false, Reason: "unavailable"}
	}
	return TxtLookupResult{OK: true, Records: records}
}
