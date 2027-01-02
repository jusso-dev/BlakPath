package forms

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/config"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
)

// Handler exposes HTTP endpoints for staff form management and public tokenised
// form completion.
type Handler struct {
	svc     *Service
	cfg     *config.Config
	auth    *middleware.Authenticator
	limiter *middleware.RateLimiter
}

// NewHandler constructs a forms HTTP Handler.
func NewHandler(svc *Service, cfg *config.Config, auth *middleware.Authenticator, limiter *middleware.RateLimiter) *Handler {
	return &Handler{
		svc:     svc,
		cfg:     cfg,
		auth:    auth,
		limiter: limiter,
	}
}

// Service returns the underlying forms Service for pagedata or internal callers.
func (h *Handler) Service() *Service {
	return h.svc
}

// GetPublicForm exposes public form lookup on the Handler for pagedata callers.
func (h *Handler) GetPublicForm(ctx context.Context, token string) (*PublicForm, error) {
	return h.svc.GetPublicForm(ctx, token)
}

// RegisterRoutes mounts all staff and public form API routes onto r.
func (h *Handler) RegisterRoutes(r chi.Router) {
	// Staff routes: DB-verified TenantContext + Staff MFA.
	r.Group(func(sr chi.Router) {
		if h.auth != nil {
			sr.Use(h.auth.RequireTenant)
			sr.Use(h.auth.RequireStaffMFA)
		}
		sr.Get("/api/forms", h.handleListForms)
		sr.Post("/api/forms", h.handleCreateForm)
		sr.Get("/api/forms/{id}", h.handleGetForm)
		sr.Patch("/api/forms/{id}", h.handleUpdateForm)
		sr.Post("/api/forms/{id}/status", h.handleSetStatus)
		sr.Get("/api/forms/{id}/invitations", h.handleListInvitations)
		sr.Post("/api/forms/{id}/invitations", h.handleCreateInvitation)
		sr.Delete("/api/forms/invitations/{invitationId}", h.handleRevokeInvitation)
		sr.Post("/api/forms/{id}/responses/{responseId}/case", h.handleResponseCase)
	})

	// Public tokenised routes: NO session / NO RequireTenant.
	r.Post("/api/public/forms/{token}", h.handlePublicSubmit)
	r.Post("/api/public/forms/{token}/draft", h.handlePublicDraft)
	r.Post("/api/public/forms/{token}/files", h.handlePublicFileUpload)
	r.Post("/api/public/forms/{token}/files/{evidenceId}/complete", h.handlePublicFileComplete)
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

func (h *Handler) handleListForms(w http.ResponseWriter, r *http.Request) {
	list, err := h.svc.ListForms(r.Context())
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"forms": list})
}

func (h *Handler) handleCreateForm(w http.ResponseWriter, r *http.Request) {
	var body CreateFormInput
	if err := decodeJSON(r, &body); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	created, err := h.svc.CreateForm(r.Context(), body)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusCreated, map[string]any{"form": created})
}

func (h *Handler) handleGetForm(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	form, err := h.svc.GetForm(r.Context(), id)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	invitations, err := h.svc.ListInvitations(r.Context(), id)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	responses, err := h.svc.ListResponses(r.Context(), id)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"form":        form,
		"invitations": invitations,
		"responses":   responses,
	})
}

func (h *Handler) handleUpdateForm(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var body UpdateFormInput
	if err := decodeJSON(r, &body); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	updated, err := h.svc.UpdateForm(r.Context(), id, body)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"form":     updated,
		"revision": FormRevision(updated.Title, updated.Description, updated.Fields),
	})
}

func (h *Handler) handleSetStatus(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var body struct {
		Status string `json:"status"`
	}
	if err := decodeJSON(r, &body); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	updated, err := h.svc.SetFormStatus(r.Context(), id, body.Status)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"form": updated})
}

func (h *Handler) handleListInvitations(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	invs, err := h.svc.ListInvitations(r.Context(), id)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"invitations": invs})
}

func (h *Handler) handleCreateInvitation(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var body CreateInvitationInput
	if err := decodeJSON(r, &body); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	created, err := h.svc.CreateInvitation(r.Context(), id, body)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusCreated, map[string]any{
		"invitation": created.Invitation,
		"path":       created.Path,
		"url":        created.URL,
	})
}

func (h *Handler) handleRevokeInvitation(w http.ResponseWriter, r *http.Request) {
	invID := chi.URLParam(r, "invitationId")
	inv, err := h.svc.RevokeInvitation(r.Context(), invID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"invitation": inv})
}

func (h *Handler) handleResponseCase(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	responseID := chi.URLParam(r, "responseId")

	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		middleware.WriteError(w, r, db.NewAppError(400, "INVALID_JSON", "Invalid request"))
		return
	}
	var input LinkResponseInput
	trimmed := strings.TrimSpace(string(raw))
	if trimmed != "" {
		if err := json.Unmarshal([]byte(trimmed), &input); err != nil {
			middleware.WriteError(w, r, db.NewAppError(400, "INVALID_JSON", "Invalid request"))
			return
		}
	}

	if (input.ApplicationID != nil && *input.ApplicationID != "") || (input.Reference != nil && *input.Reference != "") {
		appID, appRef, err := h.svc.AttachResponseToCase(r.Context(), id, responseID, input)
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		middleware.WriteJSON(w, http.StatusCreated, map[string]any{
			"applicationId": appID,
			"reference":     appRef,
		})
		return
	}

	appID, appRef, err := h.svc.CreateCaseFromResponse(r.Context(), id, responseID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusCreated, map[string]any{
		"applicationId": appID,
		"reference":     appRef,
	})
}

func (h *Handler) enforcePublicLimit(w http.ResponseWriter, r *http.Request, policy middleware.RateLimitPolicy, token string) (string, bool) {
	ip := middleware.ClientIPForLimits(r, h.cfg)
	if h.limiter != nil {
		if ok, retry := h.limiter.EnforcePair(r.Context(), policy, ip, token); !ok {
			middleware.WriteError(w, r, db.ErrRateLimited(retry))
			return ip, false
		}
	}
	return ip, true
}

func maskPublicKeyError(err error) error {
	if appErr, ok := db.AsAppError(err); ok {
		if appErr.Code == "TENANT_KEY_LOCKED" || appErr.Code == "TENANT_KEY_UNAVAILABLE" {
			return db.NewAppError(500, "INTERNAL_ERROR", "Internal error")
		}
	}
	return err
}

func (h *Handler) handlePublicSubmit(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	token := chi.URLParam(r, "token")
	ip, ok := h.enforcePublicLimit(w, r, middleware.RequestLimits.PublicFormPost, token)
	if !ok {
		return
	}
	ipAddress := ""
	if ip != middleware.UnknownClientIP {
		ipAddress = ip
	}

	var body struct {
		Answers               any                         `json:"answers"`
		NoticeAcknowledgement *NoticeAcknowledgementInput `json:"noticeAcknowledgement"`
	}
	if err := decodeJSON(r, &body); err != nil {
		middleware.WriteError(w, r, db.NewAppError(400, "VALIDATION_ERROR", "Some answers are invalid."))
		return
	}
	if err := h.svc.SubmitPublicResponse(r.Context(), token, body.Answers, ipAddress, body.NoticeAcknowledgement); err != nil {
		middleware.WriteError(w, r, maskPublicKeyError(err))
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *Handler) handlePublicDraft(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	token := chi.URLParam(r, "token")
	if _, ok := h.enforcePublicLimit(w, r, middleware.RequestLimits.PublicFormDraft, token); !ok {
		return
	}

	var body struct {
		Answers any `json:"answers"`
	}
	if err := decodeJSON(r, &body); err != nil {
		middleware.WriteError(w, r, db.NewAppError(400, "VALIDATION_ERROR", "Some answers are invalid."))
		return
	}
	expiresAt, err := h.svc.SavePublicDraft(r.Context(), token, body.Answers)
	if err != nil {
		middleware.WriteError(w, r, maskPublicKeyError(err))
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"expiresAt": expiresAt,
	})
}

func (h *Handler) handlePublicFileUpload(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	token := chi.URLParam(r, "token")
	if _, ok := h.enforcePublicLimit(w, r, middleware.RequestLimits.PublicFormFile, token); !ok {
		return
	}

	var body PublicFileUploadInput
	if err := decodeJSON(r, &body); err != nil {
		middleware.WriteError(w, r, db.NewAppError(400, "VALIDATION_ERROR", "This file could not be accepted."))
		return
	}
	prepared, err := h.svc.RequestPublicFileUpload(r.Context(), token, body)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusCreated, prepared)
}

func (h *Handler) handlePublicFileComplete(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	token := chi.URLParam(r, "token")
	evidenceID := chi.URLParam(r, "evidenceId")
	if _, ok := h.enforcePublicLimit(w, r, middleware.RequestLimits.PublicFormFile, token); !ok {
		return
	}

	corrID := middleware.GetCorrelationID(r.Context())
	if corrID == "" {
		corrID = db.NewUUIDv7()
	}
	if err := h.svc.CompletePublicFileUpload(r.Context(), token, evidenceID, corrID); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
