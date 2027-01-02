package applications

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jusso-dev/BlakPath/backend/internal/config"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
	"github.com/jusso-dev/BlakPath/backend/internal/storage"
	"github.com/jusso-dev/BlakPath/backend/internal/tenantcrypto"
)

// QueueEnqueuer abstracts background job enqueueing (Asynq) so the domain
// package does not depend on worker wiring. Nil implementations are safe:
// evidence stays quarantined for the sweeper and correspondence messages stay
// awaiting_delivery for retry.
type QueueEnqueuer interface {
	EnqueueMalwareScan(ctx context.Context, orgID, evidenceID, correlationID string) error
	EnqueueEmailDelivery(ctx context.Context, orgID, messageID, correlationID string) error
}

// ObjectStore captures the S3 operations used by evidence and correspondence.
// *storage.S3Client implements this interface directly.
type ObjectStore interface {
	QuarantineBucket() string
	EvidenceBucket() string
	PresignUpload(ctx context.Context, params storage.PresignUploadParams) (*storage.PresignedUpload, error)
	PresignDownload(ctx context.Context, params storage.PresignDownloadParams) (*storage.PresignedDownload, error)
	HeadObject(ctx context.Context, params storage.HeadObjectParams) (*storage.HeadObjectResult, error)
	PutObjectBytes(ctx context.Context, params storage.PutObjectParams) error
	DeleteObject(ctx context.Context, bucket, key string) error
}

// Handler wires the applications, evidence, family-links, reviews, decisions,
// and imports HTTP endpoints onto a chi.Router.
type Handler struct {
	Pool     *pgxpool.Pool
	Config   *config.Config
	Auth     *middleware.Authenticator
	Crypto   *tenantcrypto.Service
	Storage  ObjectStore
	Enqueuer QueueEnqueuer
	Now      func() time.Time
}

// NewHandler constructs an applications Handler. s3Client and enqueuer may be
// nil in unit/integration tests that do not exercise object storage or queues.
func NewHandler(
	pool *pgxpool.Pool,
	cfg *config.Config,
	auth *middleware.Authenticator,
	cryptoSvc *tenantcrypto.Service,
	s3Client ObjectStore,
	enqueuer QueueEnqueuer,
) *Handler {
	return &Handler{
		Pool:     pool,
		Config:   cfg,
		Auth:     auth,
		Crypto:   cryptoSvc,
		Storage:  s3Client,
		Enqueuer: enqueuer,
		Now:      time.Now,
	}
}

func (h *Handler) now() time.Time {
	if h != nil && h.Now != nil {
		return h.Now().UTC()
	}
	return time.Now().UTC()
}

// RegisterRoutes mounts all Wave 2-B routes onto r.
func (h *Handler) RegisterRoutes(r chi.Router) {
	// Standard authenticated tenant routes (RequireTenant + RequireStaffMFA when Auth is configured).
	r.Group(func(r chi.Router) {
		if h.Auth != nil {
			r.Use(h.Auth.RequireTenant)
			r.Use(h.Auth.RequireStaffMFA)
		}

		// Applications
		r.Get("/api/applications", h.handleListApplications)
		r.Post("/api/applications", h.handleCreateApplication)
		r.Post("/api/applications/bulk/assign", h.handleBulkAssign)
		r.Patch("/api/applications/{id}", h.handlePatchApplication)

		// Evidence & evidence requests
		r.Post("/api/applications/{id}/evidence", h.handleRequestUpload)
		r.Post("/api/evidence/{id}/complete", h.handleCompleteUpload)
		r.Post("/api/evidence/{id}/classification", h.handleClassifyEvidence)
		r.Post("/api/applications/{id}/evidence-requests", h.handleRequestEvidence)

		// Family links
		r.Get("/api/applications/{id}/family-links", h.handleListFamilyLinks)
		r.Post("/api/applications/{id}/family-links", h.handleRequestFamilyLink)
		r.Patch("/api/applications/{id}/family-links/{linkId}", h.handlePatchFamilyLink)

		// Reviews
		r.Post("/api/applications/{id}/reviews", h.handleCreateReview)
		r.Patch("/api/reviews/{id}", h.handlePatchReview)
		r.Post("/api/reviews/{id}/comments", h.handleAddReviewComment)

		// Decisions
		r.Post("/api/applications/{id}/decisions", h.handleProposeDecision)
		r.Patch("/api/decisions/{id}", h.handlePatchDecision)

		// Bulk legacy imports
		r.Post("/api/imports/applications", h.handleImportApplications)
		r.Post("/api/imports/applications/jobs", h.handleCreateImportJob)
		r.Get("/api/imports/applications/jobs", h.handleListImportJobs)
		r.Get("/api/imports/applications/jobs/{id}", h.handleGetImportJob)
	})

	// Step-up gated routes (10-minute SensitiveAction freshness checked BEFORE tenant resolution,
	// matching TS requireRecentAuth -> withRequestTenant ordering).
	r.Group(func(r chi.Router) {
		if h.Auth != nil {
			r.Use(h.Auth.RequireRecentAuth(middleware.StepUpWindows.SensitiveAction))
			r.Use(h.Auth.RequireTenant)
			r.Use(h.Auth.RequireStaffMFA)
		}

		r.Get("/api/applications/{id}/subject-bundle", h.handleSubjectBundle)
		r.Get("/api/evidence/{id}/download", h.handleDownloadEvidence)
		r.Post("/api/applications/{id}/evidence-requests/{requestId}/notify", h.handleNotifyEvidenceRequest)
	})
}

// writeDomainError maps domain/permission/DB errors to BlakPath's canonical
// {error, code, requestId} JSON error envelope without leaking internals.
func writeDomainError(w http.ResponseWriter, r *http.Request, err error) {
	if err == nil {
		return
	}
	if _, ok := permissions.IsAuthorizationError(err); ok {
		// Match src/lib/http/error-response.ts: authorisation failures collapse
		// to 403 {error:"Forbidden", code:"FORBIDDEN"} so callers cannot
		// distinguish denied from missing.
		middleware.WriteError(w, r, db.ErrForbidden())
		return
	}
	if _, ok := db.AsAppError(err); ok {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteError(w, r, err)
}

// maxJSONBodyBytes bounds request JSON payloads to protect memory.
const maxJSONBodyBytes = 2 * 1024 * 1024

func decodeJSON(r *http.Request, dest any) error {
	if r == nil || r.Body == nil {
		return db.ErrInvalidRequest()
	}
	defer r.Body.Close()
	limited := io.LimitReader(r.Body, maxJSONBodyBytes+1)
	raw, err := io.ReadAll(limited)
	if err != nil {
		return db.ErrInvalidRequest()
	}
	if len(raw) == 0 || len(raw) > maxJSONBodyBytes {
		return db.ErrInvalidRequest()
	}
	if err := json.Unmarshal(raw, dest); err != nil {
		return db.ErrInvalidRequest()
	}
	return nil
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

func applicantMayActOnCase(roles []string, actorUserID string, applicantUserID *string) bool {
	if !isApplicantOnlyRoleSet(roles) {
		return true
	}
	return applicantUserID != nil && *applicantUserID != "" && *applicantUserID == actorUserID
}

func requirePerm(tc *db.TenantContext, key permissions.Permission) error {
	if tc == nil || !tc.HasPermission(string(key)) {
		return permissions.NewAuthorizationError(permissions.ErrCodePermissionDenied)
	}
	return nil
}

func requireAnyPerm(tc *db.TenantContext, keys ...permissions.Permission) error {
	if tc == nil {
		return permissions.NewAuthorizationError(permissions.ErrCodePermissionDenied)
	}
	for _, k := range keys {
		if tc.HasPermission(string(k)) {
			return nil
		}
	}
	return permissions.NewAuthorizationError(permissions.ErrCodePermissionDenied)
}

func hasAnyPerm(tc *db.TenantContext, keys ...permissions.Permission) bool {
	if tc == nil {
		return false
	}
	for _, k := range keys {
		if tc.HasPermission(string(k)) {
			return true
		}
	}
	return false
}

func hasControlChars(s string) bool {
	for _, r := range s {
		if r < 32 || r == 127 {
			return true
		}
	}
	return false
}

func isExternalRefUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code == "23505" && pgErr.ConstraintName == "applications_org_external_ref_unique"
	}
	return false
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

func strPtr(s string) *string {
	return &s
}

func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func normalizeTrimmedOpt(p *string) *string {
	if p == nil {
		return nil
	}
	t := strings.TrimSpace(*p)
	return &t
}
