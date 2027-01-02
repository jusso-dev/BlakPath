// Package integrations implements BlakPath's operational probes, telemetry,
// API keys, webhooks, SSO providers, SCIM v2 provisioning, Public REST API v1,
// and read-only MCP JSON-RPC 2.0 endpoints.
//
// PRODUCT INVARIANT: Nothing in this package ever scores, ranks, predicts,
// infers, auto-approves, or auto-rejects Aboriginality.
package integrations

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/jusso-dev/BlakPath/backend/internal/config"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/email"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/storage"
	"github.com/jusso-dev/BlakPath/backend/internal/tenantcrypto"
)

const (
	maxJSONBodyBytes = 1 << 20 // 1 MiB safety cap for management API JSON bodies
)

// WebhookEnqueuer schedules asynchronous webhook delivery jobs on the worker.
// Implemented by *worker.Enqueuer without creating an import cycle.
type WebhookEnqueuer interface {
	EnqueueWebhookDelivery(ctx context.Context, orgID, deliveryID, correlationID string) error
}

// Deps configures a Handler.
type Deps struct {
	Pool        *pgxpool.Pool
	Config      *config.Config
	Auth        *middleware.Authenticator
	Limiter     *middleware.RateLimiter
	Redis       *redis.Client
	S3          *storage.S3Client
	Crypto      *tenantcrypto.Service
	Enqueuer    WebhookEnqueuer
	SNSVerifier *email.SNSVerifier
	Logger      *slog.Logger

	// Optional overrides primarily used by unit tests.
	Now          func() time.Time
	HostResolver HostResolver
	HTTPClient   *http.Client
	DBCheck      func(ctx context.Context) error
	RedisCheck   func(ctx context.Context) error
	StorageCheck func(ctx context.Context) error
	ClamAVCheck  func(ctx context.Context) error
	SCIMEnabled  func(ctx context.Context, orgID string) (bool, error)
}

// Handler serves operational probes, API keys, webhooks, SSO providers, SCIM v2,
// Public API v1, and MCP routes.
type Handler struct {
	pool         *pgxpool.Pool
	cfg          *config.Config
	auth         *middleware.Authenticator
	limiter      *middleware.RateLimiter
	redis        *redis.Client
	s3           *storage.S3Client
	crypto       *tenantcrypto.Service
	enqueuer     WebhookEnqueuer
	snsVerifier  *email.SNSVerifier
	logger       *slog.Logger
	nowFn        func() time.Time
	hostResolver HostResolver
	httpClient   *http.Client
	dbCheck      func(ctx context.Context) error
	redisCheck   func(ctx context.Context) error
	storageCheck func(ctx context.Context) error
	clamAVCheck  func(ctx context.Context) error
	scimEnabled  func(ctx context.Context, orgID string) (bool, error)

	readinessMu       sync.Mutex
	readinessEntry    *cachedReadiness
	readinessInflight chan struct{}
}

// NewHandler constructs an integrations Handler with sensible defaults.
func NewHandler(deps Deps) *Handler {
	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}
	nowFn := deps.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	resolver := deps.HostResolver
	if resolver == nil {
		resolver = DefaultHostResolver
	}
	httpClient := deps.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{
			Timeout: 5 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return errors.New("redirects are not allowed")
			},
		}
	}
	snsVerifier := deps.SNSVerifier
	if snsVerifier == nil && deps.Config != nil {
		snsVerifier = &email.SNSVerifier{
			WebhookSecret:    deps.Config.EmailWebhookSecret,
			ExpectedTopicARN: deps.Config.EmailSNSTopicARN,
			HTTPClient:       httpClient,
			Now:              nowFn,
		}
	}
	return &Handler{
		pool:         deps.Pool,
		cfg:          deps.Config,
		auth:         deps.Auth,
		limiter:      deps.Limiter,
		redis:        deps.Redis,
		s3:           deps.S3,
		crypto:       deps.Crypto,
		enqueuer:     deps.Enqueuer,
		snsVerifier:  snsVerifier,
		logger:       logger,
		nowFn:        nowFn,
		hostResolver: resolver,
		httpClient:   httpClient,
		dbCheck:      deps.DBCheck,
		redisCheck:   deps.RedisCheck,
		storageCheck: deps.StorageCheck,
		clamAVCheck:  deps.ClamAVCheck,
		scimEnabled:  deps.SCIMEnabled,
	}
}

func (h *Handler) now() time.Time {
	if h != nil && h.nowFn != nil {
		return h.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (h *Handler) denyCIDRs() string {
	if h != nil && h.cfg != nil {
		return h.cfg.WebhookDenyCIDRs
	}
	return ""
}

func (h *Handler) serviceName() string {
	if name := strings.TrimSpace(os.Getenv("OTEL_SERVICE_NAME")); name != "" {
		return name
	}
	return "blakpath"
}

func (h *Handler) region() string {
	if h != nil && h.cfg != nil && h.cfg.AppRegion != "" {
		return h.cfg.AppRegion
	}
	return "ap-southeast-2"
}

// RegisterRoutes mounts every operational, integration, SCIM, v1, and MCP route.
func (h *Handler) RegisterRoutes(r chi.Router) {
	// Operational probes & telemetry (public / edge-aware)
	r.Get("/api/live", h.handleLive)
	r.Get("/api/ready", h.handleReady)
	r.Get("/api/health", h.handleHealth)
	r.Post("/api/csp-report", h.handleCSPReport)
	r.Post("/api/email/events", h.handleEmailEvents)

	// Staff-authenticated management routes
	staffChain := func(stepUpSec int, fn http.HandlerFunc) http.Handler {
		var handler http.Handler = fn
		if h.auth != nil {
			handler = h.auth.RequireStaffMFA(handler)
			handler = h.auth.RequireTenant(handler)
			if stepUpSec > 0 {
				handler = h.auth.RequireRecentAuth(stepUpSec)(handler)
			}
			handler = h.auth.RequireAuth(handler)
		}
		return handler
	}

	stepUp5m := middleware.StepUpWindows.Privileged

	// API Keys
	r.Method(http.MethodGet, "/api/keys", staffChain(0, h.handleListAPIKeys))
	r.Method(http.MethodPost, "/api/keys", staffChain(stepUp5m, h.handleCreateAPIKey))
	r.Method(http.MethodDelete, "/api/keys/{id}", staffChain(0, h.handleDeleteAPIKey))

	// Webhooks
	r.Method(http.MethodGet, "/api/webhooks", staffChain(0, h.handleListWebhooks))
	r.Method(http.MethodPost, "/api/webhooks", staffChain(stepUp5m, h.handleCreateWebhook))
	r.Method(http.MethodDelete, "/api/webhooks/{id}", staffChain(0, h.handleDeleteWebhook))
	r.Method(http.MethodPost, "/api/webhooks/{id}/rotate", staffChain(stepUp5m, h.handleRotateWebhook))
	r.Method(http.MethodGet, "/api/webhooks/{id}/deliveries", staffChain(0, h.handleListWebhookDeliveries))
	r.Method(http.MethodPost, "/api/webhooks/{id}/deliveries/{deliveryId}/redeliver", staffChain(stepUp5m, h.handleRedeliverWebhook))

	// SSO Providers
	r.Method(http.MethodGet, "/api/sso/providers", staffChain(0, h.handleListSSOProviders))
	r.Method(http.MethodPost, "/api/sso/providers", staffChain(stepUp5m, h.handleCreateSSOProvider))
	r.Method(http.MethodPatch, "/api/sso/providers/{id}", staffChain(stepUp5m, h.handlePatchSSOProvider))

	// SCIM Credentials (session-authenticated)
	r.Method(http.MethodGet, "/api/scim/credentials", staffChain(0, h.handleListSCIMCredentials))
	r.Method(http.MethodPost, "/api/scim/credentials", staffChain(stepUp5m, h.handleCreateSCIMCredential))
	r.Method(http.MethodPost, "/api/scim/credentials/{id}/rotate", staffChain(stepUp5m, h.handleRotateSCIMCredential))
	r.Method(http.MethodDelete, "/api/scim/credentials/{id}", staffChain(stepUp5m, h.handleDeleteSCIMCredential))

	// SCIM v2 Provisioning (org-scoped bearer token + RFC 7644 error envelopes)
	r.Post("/api/scim/v2/{orgId}/Users", h.handleSCIMPostUsers)
	r.Patch("/api/scim/v2/{orgId}/Users", h.handleSCIMPatchUsers)
	r.Delete("/api/scim/v2/{orgId}/Users", h.handleSCIMDeleteUsers)

	// Public REST API v1 (Bearer bp_...)
	r.Get("/api/v1/applications", h.handleV1ListApplications)
	r.Get("/api/v1/applications/{id}", h.handleV1GetApplication)
	r.Get("/api/v1/decisions", h.handleV1ListDecisions)
	r.Get("/api/v1/meetings", h.handleV1ListMeetings)
	r.Get("/api/v1/statistics", h.handleV1GetStatistics)

	// MCP (JSON-RPC 2.0 over HTTP, read-only)
	r.Get("/api/mcp", h.handleMCPGet)
	r.Post("/api/mcp", h.handleMCPPost)
}

func decodeJSONBody(r *http.Request, dst any) error {
	if r.Body == nil {
		return db.NewAppError(http.StatusBadRequest, "INVALID_JSON", "Invalid request")
	}
	lr := io.LimitReader(r.Body, maxJSONBodyBytes+1)
	raw, err := io.ReadAll(lr)
	if err != nil {
		return db.NewAppError(http.StatusBadRequest, "INVALID_JSON", "Invalid request")
	}
	if len(raw) == 0 || len(raw) > maxJSONBodyBytes {
		return db.NewAppError(http.StatusBadRequest, "INVALID_JSON", "Invalid request")
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return db.NewAppError(http.StatusBadRequest, "INVALID_JSON", "Invalid request")
	}
	return nil
}

func requirePerm(ctx context.Context, perm string) (*db.TenantContext, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if !tc.HasPermission(perm) {
		return nil, db.ErrForbidden()
	}
	return tc, nil
}
