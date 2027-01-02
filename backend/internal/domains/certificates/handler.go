package certificates

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sync"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jusso-dev/BlakPath/backend/internal/config"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/tenantcrypto"
)

// Handler serves certificate template, lifecycle, download/preview, and public
// verification endpoints.
type Handler struct {
	Pool        *pgxpool.Pool
	Cfg         *config.Config
	Auth        *middleware.Authenticator
	Crypto      *tenantcrypto.Service
	Storage     ObjectStore
	Limiter     *middleware.RateLimiter
	KMSClient   crypto.KMSSignAPI
	EmitWebhook func(ctx context.Context, orgID, event string, payload map[string]any, correlationID string)

	fallbackOnce    sync.Once
	fallbackLimiter *middleware.RateLimiter
}

// NewHandler constructs a certificates Handler.
func NewHandler(
	pool *pgxpool.Pool,
	cfg *config.Config,
	auth *middleware.Authenticator,
	cryptoSvc *tenantcrypto.Service,
	store ObjectStore,
	limiter *middleware.RateLimiter,
) *Handler {
	return &Handler{
		Pool:    pool,
		Cfg:     cfg,
		Auth:    auth,
		Crypto:  cryptoSvc,
		Storage: store,
		Limiter: limiter,
	}
}

// RegisterRoutes mounts all certificate and public verification routes on r.
func (h *Handler) RegisterRoutes(r chi.Router) {
	// Unauthenticated public holder verification endpoint.
	r.Post("/api/public/verify/{code}", h.handlePublicVerifyHolder)

	r.Group(func(r chi.Router) {
		if h.Auth != nil {
			r.Use(h.Auth.RequireTenant)
			r.Use(h.Auth.RequireStaffMFA)
		}

		// Certificate template settings
		r.Get("/api/settings/certificate-template", h.handleGetTemplate)
		r.Post("/api/settings/certificate-template", h.handlePublishTemplate)

		// Certificate collection & redirects
		r.Get("/api/certificates", h.handleListCertificates)
		r.Post("/api/certificates", h.handleGenerateCertificate)
		r.Get("/api/certificates/{id}/preview", h.handlePreviewCertificate)
		r.Get("/api/certificates/{id}/download", h.handleDownloadCertificate)

		// Authority-bearing certificate mutations (10m step-up)
		r.Group(func(r chi.Router) {
			if h.Auth != nil {
				r.Use(h.Auth.RequireRecentAuth(middleware.StepUpWindows.SensitiveAction))
			}
			r.Post("/api/certificates/{id}/sign", h.handleSignCertificate)
			r.Post("/api/certificates/{id}/revoke", h.handleRevokeCertificate)
			r.Post("/api/certificates/{id}/reissue", h.handleReissueCertificate)
		})
	})
}

func decodeJSON(r *http.Request, dst any, maxBytes int64) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, maxBytes))
	if err := dec.Decode(dst); err != nil {
		return db.NewAppError(400, "INVALID_JSON", "Invalid request")
	}
	return nil
}

func (h *Handler) handleGetTemplate(w http.ResponseWriter, r *http.Request) {
	tmpl, err := h.GetCertificateTemplate(r.Context())
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"template": tmpl})
}

func (h *Handler) handlePublishTemplate(w http.ResponseWriter, r *http.Request) {
	var input PublishTemplateInput
	if err := decodeJSON(r, &input, 2<<20); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	res, err := h.PublishCertificateTemplate(r.Context(), input)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) handleListCertificates(w http.ResponseWriter, r *http.Request) {
	appID := r.URL.Query().Get("applicationId")
	if !db.IsUUID(appID) {
		middleware.WriteError(w, r, db.ErrValidation("applicationId is required"))
		return
	}
	items, err := h.ListCertificates(r.Context(), appID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) handleGenerateCertificate(w http.ResponseWriter, r *http.Request) {
	var input GenerateCertificateInput
	if err := decodeJSON(r, &input, 64<<10); err != nil {
		middleware.WriteError(w, r, db.ErrValidation("Invalid request"))
		return
	}
	cert, err := h.GenerateCertificate(r.Context(), input)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"id":        cert.ID,
		"reference": cert.Reference,
	})
}

func (h *Handler) handlePreviewCertificate(w http.ResponseWriter, r *http.Request) {
	signed, err := h.GetPreviewURL(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, signed.URL, http.StatusTemporaryRedirect)
}

func (h *Handler) handleDownloadCertificate(w http.ResponseWriter, r *http.Request) {
	signed, err := h.GetDownloadURL(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, signed.URL, http.StatusTemporaryRedirect)
}

func (h *Handler) handleSignCertificate(w http.ResponseWriter, r *http.Request) {
	cert, err := h.SignCertificate(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"id":     cert.ID,
		"status": cert.Status,
	})
}

func (h *Handler) handleRevokeCertificate(w http.ResponseWriter, r *http.Request) {
	var input RevokeCertificateInput
	if err := decodeJSON(r, &input, 64<<10); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	cert, err := h.RevokeCertificate(r.Context(), chi.URLParam(r, "id"), input)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"id":     cert.ID,
		"status": cert.Status,
	})
}

func (h *Handler) handleReissueCertificate(w http.ResponseWriter, r *http.Request) {
	cert, err := h.ReissueCertificate(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"id":        cert.ID,
		"reference": cert.Reference,
		"status":    cert.Status,
	})
}

func (h *Handler) handlePublicVerifyHolder(w http.ResponseWriter, r *http.Request) {
	code := chi.URLParam(r, "code")
	ip := middleware.ClientIP(r, h.Cfg)
	ua := r.UserAgent()

	var body CheckHolderInput
	var inputPtr *CheckHolderInput
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&body); err == nil {
		inputPtr = &body
	}

	result, err := h.CheckCertificateHolder(r.Context(), code, inputPtr, ip, ua)
	if err != nil {
		middleware.WriteJSON(w, http.StatusInternalServerError, map[string]string{"result": "error"})
		return
	}

	status := http.StatusOK
	switch result {
	case "match", "match_name_only", "no_match", "unbound":
		status = http.StatusOK
	case "not_found":
		status = http.StatusNotFound
	case "rate_limited":
		status = http.StatusTooManyRequests
	case "invalid":
		status = http.StatusBadRequest
	default:
		status = http.StatusInternalServerError
	}
	w.Header().Set("Cache-Control", "no-store")
	middleware.WriteJSON(w, status, map[string]string{"result": result})
}
