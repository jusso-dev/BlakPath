package correspondence

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sync"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jusso-dev/BlakPath/backend/internal/config"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/tenantcrypto"
)

// Handler serves correspondence templates, case letters, explicit Send,
// public correspondence certificate download, notifications, and dashboard routes.
type Handler struct {
	Pool          *pgxpool.Pool
	Cfg           *config.Config
	Auth          *middleware.Authenticator
	Crypto        *tenantcrypto.Service
	Storage       ObjectStore
	Limiter       *middleware.RateLimiter
	EnqueueLetter func(ctx context.Context, orgID, correlationID, messageID string) error

	fallbackOnce    sync.Once
	fallbackLimiter *middleware.RateLimiter
}

// NewHandler constructs a correspondence/notifications/dashboard Handler.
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

func (h *Handler) effectiveLimiter() *middleware.RateLimiter {
	if h.Limiter != nil {
		return h.Limiter
	}
	h.fallbackOnce.Do(func() {
		h.fallbackLimiter = middleware.NewRateLimiter(middleware.NewMemoryCounterStore(nil), h.Cfg)
	})
	return h.fallbackLimiter
}

// RegisterRoutes mounts all correspondence, notification, and dashboard routes on r.
func (h *Handler) RegisterRoutes(r chi.Router) {
	// Unauthenticated public correspondence certificate download.
	r.Get("/api/public/correspondence/{token}/certificate", h.handlePublicCertificateDownload)

	r.Group(func(r chi.Router) {
		if h.Auth != nil {
			r.Use(h.Auth.RequireTenant)
			r.Use(h.Auth.RequireStaffMFA)
		}

		// Templates
		r.Get("/api/correspondence/templates", h.handleListTemplates)
		r.Post("/api/correspondence/templates", h.handleCreateTemplate)
		r.Patch("/api/correspondence/templates/{id}", h.handleUpdateTemplate)
		r.Post("/api/correspondence/templates/seed", h.handleSeedTemplates)

		// Case letters
		r.Get("/api/applications/{id}/correspondence", h.handleListCorrespondence)
		r.Post("/api/applications/{id}/correspondence", h.handleDraftCorrespondence)
		r.Get("/api/correspondence/{id}/letter", h.handleDownloadLetter)

		// Explicit human Send (10m step-up)
		r.Group(func(r chi.Router) {
			if h.Auth != nil {
				r.Use(h.Auth.RequireRecentAuth(middleware.StepUpWindows.SensitiveAction))
			}
			r.Post("/api/applications/{id}/correspondence/{correspondenceId}/send", h.handleSendCorrespondence)
		})

		// Notifications
		r.Get("/api/notifications", h.handleListNotifications)
		r.Patch("/api/notifications", h.handleMarkNotifications)
		r.Get("/api/notifications/email", h.handleGetEmailPref)
		r.Patch("/api/notifications/email", h.handlePatchEmailPref)

		// Dashboard
		r.Get("/api/dashboard/layout", h.handleGetDashboardLayout)
		r.Put("/api/dashboard/layout", h.handlePutDashboardLayout)
		r.Get("/api/dashboard/stats", h.handleGetDashboardStats)
	})
}

func decodeJSON(r *http.Request, dst any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	if err := dec.Decode(dst); err != nil {
		return db.NewAppError(400, "INVALID_JSON", "Invalid request")
	}
	return nil
}

func (h *Handler) handleListTemplates(w http.ResponseWriter, r *http.Request) {
	list, err := h.ListTemplates(r.Context())
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"templates": list})
}

func (h *Handler) handleCreateTemplate(w http.ResponseWriter, r *http.Request) {
	var input CreateTemplateInput
	if err := decodeJSON(r, &input); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	tmpl, err := h.CreateTemplate(r.Context(), input)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusCreated, map[string]any{"template": tmpl})
}

func (h *Handler) handleUpdateTemplate(w http.ResponseWriter, r *http.Request) {
	var input UpdateTemplateInput
	if err := decodeJSON(r, &input); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	tmpl, rev, err := h.UpdateTemplate(r.Context(), chi.URLParam(r, "id"), input)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"template": tmpl,
		"revision": rev,
	})
}

func (h *Handler) handleSeedTemplates(w http.ResponseWriter, r *http.Request) {
	list, err := h.SeedStarterTemplates(r.Context())
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusCreated, map[string]any{"templates": list})
}

func (h *Handler) handleListCorrespondence(w http.ResponseWriter, r *http.Request) {
	list, err := h.ListCorrespondence(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"correspondence": list})
}

func (h *Handler) handleDraftCorrespondence(w http.ResponseWriter, r *http.Request) {
	var input DraftCorrespondenceInput
	if err := decodeJSON(r, &input); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	res, err := h.DraftCorrespondence(r.Context(), chi.URLParam(r, "id"), input)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusCreated, res)
}

func (h *Handler) handleSendCorrespondence(w http.ResponseWriter, r *http.Request) {
	item, err := h.SendCorrespondence(r.Context(), chi.URLParam(r, "correspondenceId"), chi.URLParam(r, "id"))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"correspondence": item})
}

func (h *Handler) handleDownloadLetter(w http.ResponseWriter, r *http.Request) {
	signed, err := h.GetLetterDownloadURL(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, signed.URL, http.StatusFound)
}

func (h *Handler) handlePublicCertificateDownload(w http.ResponseWriter, r *http.Request) {
	token := chi.URLParam(r, "token")
	ip := middleware.ClientIPForLimits(r, h.Cfg)
	if ok, retry := h.effectiveLimiter().EnforcePair(r.Context(), middleware.RequestLimits.CorrespondencePage, ip, token); !ok {
		middleware.WriteError(w, r, db.ErrRateLimited(retry))
		return
	}
	url, err := h.GetPublicCertificateDownloadURL(r.Context(), token)
	if err != nil || url == "" {
		w.Header().Set("Cache-Control", "no-store")
		middleware.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "Not found"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, url, http.StatusFound)
}

func (h *Handler) handleListNotifications(w http.ResponseWriter, r *http.Request) {
	items, unread, err := h.ListNotifications(r.Context(), 50)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"notifications": items,
		"unreadCount":   unread,
	})
}

func (h *Handler) handleMarkNotifications(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID  *string `json:"id"`
		All *bool   `json:"all"`
	}
	if err := decodeJSON(r, &body); err != nil {
		middleware.WriteError(w, r, db.ErrValidation("Invalid request"))
		return
	}
	if body.All != nil && *body.All && body.ID == nil {
		marked, err := h.MarkAllNotificationsRead(r.Context())
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		middleware.WriteJSON(w, http.StatusOK, map[string]int{"marked": marked})
		return
	}
	if body.ID != nil && db.IsUUID(*body.ID) && body.All == nil {
		marked, err := h.MarkNotificationRead(r.Context(), *body.ID)
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		middleware.WriteJSON(w, http.StatusOK, map[string]int{"marked": marked})
		return
	}
	middleware.WriteError(w, r, db.ErrValidation("Invalid request"))
}

func (h *Handler) handleGetEmailPref(w http.ResponseWriter, r *http.Request) {
	enabled, err := h.GetEmailNotificationPreference(r.Context())
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]bool{"emailNotifications": enabled})
}

func (h *Handler) handlePatchEmailPref(w http.ResponseWriter, r *http.Request) {
	var body struct {
		EmailNotifications *bool `json:"emailNotifications"`
	}
	if err := decodeJSON(r, &body); err != nil || body.EmailNotifications == nil {
		middleware.WriteError(w, r, db.ErrValidation("Invalid request"))
		return
	}
	enabled, err := h.SetEmailNotificationPreference(r.Context(), *body.EmailNotifications)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]bool{"emailNotifications": enabled})
}

func (h *Handler) handleGetDashboardLayout(w http.ResponseWriter, r *http.Request) {
	order, err := h.GetDashboardLayout(r.Context())
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"order": order})
}

func (h *Handler) handlePutDashboardLayout(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Order []string `json:"order"`
	}
	if err := decodeJSON(r, &body); err != nil || body.Order == nil {
		middleware.WriteError(w, r, db.ErrValidation("Invalid layout"))
		return
	}
	if err := h.SaveDashboardLayout(r.Context(), body.Order); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *Handler) handleGetDashboardStats(w http.ResponseWriter, r *http.Request) {
	stats, err := h.GetDashboardStats(r.Context())
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, stats)
}
