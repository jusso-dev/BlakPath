package governance

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/mail"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jusso-dev/BlakPath/backend/internal/config"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
	"github.com/jusso-dev/BlakPath/backend/internal/storage"
	"github.com/jusso-dev/BlakPath/backend/internal/tenantcrypto"
)

// PRODUCT INVARIANT: BlakPath NEVER determines Aboriginality. Nothing in this
// package scores, ranks, predicts, infers, auto-approves, or auto-rejects
// identity. All outcomes remain recorded human acts.

// DownloadPresigner is the narrow object-storage surface required by report exports.
// Satisfied by *storage.S3Client.
type DownloadPresigner interface {
	PresignDownload(ctx context.Context, params storage.PresignDownloadParams) (*storage.PresignedDownload, error)
}

// Options configures a governance Handler.
type Options struct {
	Pool                *pgxpool.Pool
	Config              *config.Config
	Auth                *middleware.Authenticator
	Crypto              *tenantcrypto.Service
	Store               DownloadPresigner
	OffboardingPurger   OffboardingObjectPurger
	EnqueueExport       func(ctx context.Context, orgID, exportRequestID, correlationID string) error
	EnqueueNotification func(ctx context.Context, orgID, notificationID, correlationID string) error
	Now                 func() time.Time
}

// Handler mounts all governance, administration, audit, teams/clients, tasks,
// consents/representatives, reporting, retention, rights-requests, break-glass,
// and platform-operator admin endpoints.
type Handler struct {
	pool                *pgxpool.Pool
	cfg                 *config.Config
	auth                *middleware.Authenticator
	crypto              *tenantcrypto.Service
	store               DownloadPresigner
	offboardingPurger   OffboardingObjectPurger
	enqueueExport       func(ctx context.Context, orgID, exportRequestID, correlationID string) error
	enqueueNotification func(ctx context.Context, orgID, notificationID, correlationID string) error
	nowFn               func() time.Time
}

// NewHandler constructs a governance Handler from opts.
func NewHandler(opts Options) *Handler {
	return &Handler{
		pool:                opts.Pool,
		cfg:                 opts.Config,
		auth:                opts.Auth,
		crypto:              opts.Crypto,
		store:               opts.Store,
		offboardingPurger:   opts.OffboardingPurger,
		enqueueExport:       opts.EnqueueExport,
		enqueueNotification: opts.EnqueueNotification,
		nowFn:               opts.Now,
	}
}

func (h *Handler) now() time.Time {
	if h != nil && h.nowFn != nil {
		return h.nowFn().UTC()
	}
	return time.Now().UTC()
}

// RegisterRoutes mounts all governance API routes onto r.
func (h *Handler) RegisterRoutes(r chi.Router) {
	// Helper wrappers so nil Authenticator in unit tests works gracefully.
	withTenant := func(sr chi.Router) {
		if h.auth != nil {
			sr.Use(h.auth.RequireTenant)
			sr.Use(h.auth.RequireStaffMFA)
		}
	}
	withRecent := func(windowSec int) func(http.Handler) http.Handler {
		if h.auth == nil {
			return func(next http.Handler) http.Handler { return next }
		}
		return h.auth.RequireRecentAuth(windowSec)
	}
	withOperator := func(windowSec int) func(http.Handler) http.Handler {
		if h.auth == nil {
			return func(next http.Handler) http.Handler { return next }
		}
		return h.auth.RequirePlatformOperator(windowSec)
	}

	// Tenant-scoped standard routes (DB-verified TenantContext + Staff MFA).
	r.Group(func(tr chi.Router) {
		withTenant(tr)

		// Audit
		tr.Get("/api/audit/events", h.handleListAuditEvents)
		tr.Get("/api/audit/events/export", h.handleExportAuditEvents)
		tr.Post("/api/audit/reviews", h.handleRecordAuditReview)

		// Teams, Groups & Clients
		tr.Get("/api/teams", h.handleListTeams)
		tr.Post("/api/teams", h.handleCreateTeam)
		tr.Get("/api/teams/{id}/members", h.handleListTeamMembers)
		tr.Post("/api/teams/{id}/members", h.handleAddTeamMember)
		tr.Delete("/api/teams/{id}/members/{userId}", h.handleRemoveTeamMember)

		tr.Get("/api/groups", h.handleListGroups)
		tr.Post("/api/groups", h.handleCreateGroup)
		tr.Get("/api/groups/{id}/members", h.handleListGroupMembers)
		tr.Post("/api/groups/{id}/members", h.handleAddGroupMember)
		tr.Delete("/api/groups/{id}/members/{userId}", h.handleRemoveGroupMember)

		tr.Get("/api/clients", h.handleListClients)
		tr.Post("/api/clients", h.handleCreateClient)
		tr.Patch("/api/clients/{id}", h.handleAssignClient)

		// Board Tasks
		tr.Get("/api/tasks", h.handleListTasks)
		tr.Post("/api/tasks", h.handleCreateTask)
		tr.Patch("/api/tasks/{id}", h.handlePatchTask)
		tr.Delete("/api/tasks/{id}", h.handleDeleteTask)
		tr.Post("/api/tasks/{id}/move", h.handleMoveTask)

		// Consents & Representatives
		tr.Get("/api/consents", h.handleListConsents)
		tr.Post("/api/consents", h.handleRecordConsent)
		tr.Delete("/api/consents/{id}", h.handleWithdrawConsent)

		tr.Get("/api/representatives", h.handleListRepresentatives)
		tr.Post("/api/representatives", h.handleRequestRepresentative)
		tr.Patch("/api/representatives/{id}", h.handlePatchRepresentative)

		// Reports
		tr.Get("/api/reports/exports", h.handleListExports)
		tr.With(withRecent(middleware.StepUpWindows.SensitiveAction)).
			Post("/api/reports/exports", h.handleRequestExport)
		tr.With(withRecent(middleware.StepUpWindows.SensitiveAction)).
			Get("/api/reports/exports/{id}/download", h.handleDownloadExport)

		// Retention
		tr.Get("/api/retention/policies", h.handleListRetentionPolicies)
		tr.Post("/api/retention/policies", h.handleCreateRetentionPolicy)
		tr.With(withRecent(middleware.StepUpWindows.Destructive)).
			Delete("/api/retention/policies/{id}", h.handleDeleteRetentionPolicy)
		tr.With(withRecent(middleware.StepUpWindows.Destructive)).
			Post("/api/retention/policies/{id}/activate", h.handleActivateRetentionPolicy)

		tr.Get("/api/retention/holds", h.handleListLegalHolds)
		tr.Post("/api/retention/holds", h.handlePlaceLegalHold)
		tr.With(withRecent(middleware.StepUpWindows.Destructive)).
			Delete("/api/retention/holds/{id}", h.handleReleaseLegalHold)

		tr.Get("/api/retention/disposal-classes", h.handleListDisposalClasses)
		tr.Get("/api/retention/disposal-authorities", h.handleListDisposalAuthorities)
		tr.With(withRecent(middleware.StepUpWindows.Destructive)).
			Post("/api/retention/disposal-authorities", h.handleSignDisposalAuthority)

		tr.Get("/api/retention/destruction-register", h.handleDestructionRegister)
		tr.Get("/api/retention/preview", h.handleRetentionPreview)

		// Rights Requests
		tr.Get("/api/rights-requests", h.handleListRightsRequests)
		tr.Post("/api/rights-requests", h.handleCreateRightsRequest)
		tr.Get("/api/rights-requests/{id}", h.handleGetRightsRequest)
		tr.Post("/api/rights-requests/{id}/extend", h.handleExtendRightsRequest)
		tr.Post("/api/rights-requests/{id}/transition", h.handleTransitionRightsRequest)
		tr.With(withRecent(middleware.StepUpWindows.SensitiveAction)).
			Get("/api/rights-requests/{id}/bundle", h.handleDownloadRightsRequestBundle)
		tr.With(withRecent(middleware.StepUpWindows.Destructive)).
			Post("/api/rights-requests/{id}/erasure", h.handleExecuteRightsRequestErasure)

		// Break-Glass (tenant approver side)
		tr.Get("/api/break-glass", h.handleListBreakGlass)
		tr.With(withRecent(middleware.StepUpWindows.Privileged)).
			Post("/api/break-glass/{id}/approve", h.handleApproveBreakGlass)
		tr.With(withRecent(middleware.StepUpWindows.Privileged)).
			Post("/api/break-glass/{id}/deny", h.handleDenyBreakGlass)
		tr.With(withRecent(middleware.StepUpWindows.Privileged)).
			Post("/api/break-glass/{id}/revoke", h.handleRevokeBreakGlass)
		tr.With(withRecent(middleware.StepUpWindows.Privileged)).
			Post("/api/break-glass/{id}/review", h.handleReviewBreakGlass)
	})

	// Platform-operator break-glass routes (NO RequireTenant; cross-tenant).
	r.With(withOperator(middleware.StepUpWindows.Privileged)).
		Post("/api/break-glass", h.handleRequestBreakGlass)
	r.With(withOperator(0)).
		Get("/api/break-glass/mine", h.handleListOwnBreakGlass)
	r.With(withOperator(middleware.StepUpWindows.Privileged)).
		Post("/api/break-glass/{id}/activate", h.handleActivateBreakGlass)
	r.With(withOperator(0)).
		Get("/api/break-glass/{id}/access/applications", h.handleBreakGlassApplications)
	r.With(withOperator(0)).
		Get("/api/break-glass/{id}/access/applications/{applicationId}", h.handleBreakGlassApplicationDetail)
	r.With(withOperator(0)).
		Get("/api/break-glass/{id}/access/audit", h.handleBreakGlassAudit)

	// Platform-operator admin routes.
	r.With(withOperator(middleware.StepUpWindows.Privileged)).
		Post("/api/admin/email-suppressions", h.handleClearEmailSuppression)
	r.With(withOperator(0)).
		Get("/api/admin/feature-flags", h.handleListFeatureFlags)
	r.With(withOperator(middleware.StepUpWindows.Privileged)).
		Put("/api/admin/feature-flags", h.handleSetFeatureFlag)
	r.With(withOperator(middleware.StepUpWindows.Privileged)).
		Delete("/api/admin/feature-flags", h.handleDeleteFeatureFlag)
	r.With(withOperator(middleware.StepUpWindows.Privileged)).
		Post("/api/admin/organisations/{id}/status", h.handleSetOrganisationStatus)
	r.With(withOperator(middleware.StepUpWindows.Destructive)).
		Post("/api/admin/organisations/{id}/offboard", h.handleOffboardOrganisation)
}

func decodeJSON(r *http.Request, dst any) error {
	if r.Body == nil {
		return db.NewAppError(400, "INVALID_JSON", "Invalid request")
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, 2<<20))
	if err := dec.Decode(dst); err != nil {
		return db.NewAppError(400, "INVALID_JSON", "Invalid request")
	}
	return nil
}

func decodeStrictJSON(r *http.Request, dst any) error {
	if r.Body == nil {
		return db.NewAppError(400, "INVALID_JSON", "Invalid request")
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, 2<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return db.ErrValidation()
	}
	return nil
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

func requirePerm(tc *db.TenantContext, perm permissions.Permission) error {
	if !hasPerm(tc, perm) {
		return db.ErrForbidden()
	}
	return nil
}

func requireAnyPerm(tc *db.TenantContext, perms ...permissions.Permission) error {
	if !hasAnyPerm(tc, perms...) {
		return db.ErrForbidden()
	}
	return nil
}

func isApplicantOnlyRoleSet(roles []string) bool {
	return !middleware.StaffMFAApplies(roles)
}

func isValidEmail(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 320 || strings.ContainsAny(trimmed, " \t\r\n") {
		return false
	}
	addr, err := mail.ParseAddress(trimmed)
	if err != nil || addr.Address != trimmed {
		return false
	}
	parts := strings.Split(trimmed, "@")
	return len(parts) == 2 && len(parts[0]) > 0 && strings.Contains(parts[1], ".")
}

func escapeLike(v string) string {
	v = strings.ReplaceAll(v, `\`, `\\`)
	v = strings.ReplaceAll(v, `%`, `\%`)
	v = strings.ReplaceAll(v, `_`, `\_`)
	return v
}

func sydneyLocation() *time.Location {
	loc, err := time.LoadLocation("Australia/Sydney")
	if err != nil {
		return time.FixedZone("AEST", 10*3600)
	}
	return loc
}
