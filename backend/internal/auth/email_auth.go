package auth

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/email"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
)

// dummyArgon2Hash is verified when a sign-in targets a non-existent account so
// password checks take comparable CPU time regardless of account existence.
const dummyArgon2Hash = "$argon2id$v=19$m=19456,t=2,p=1$Ymxha3BhdGhkdW1teXNhbHQ$9H5q7nP1+W0sV5V9lD2kL8gJ4rF6mT3wX1yZ0aB2cDE"

type signInEmailRequest struct {
	Email       string `json:"email"`
	Password    string `json:"password"`
	RememberMe  *bool  `json:"rememberMe"`
	CallbackURL string `json:"callbackURL"`
}

type twoFactorChallengePayload struct {
	UserID     string `json:"userId"`
	RememberMe bool   `json:"rememberMe"`
}

func (h *Handler) handleSignInEmail(w http.ResponseWriter, r *http.Request) {
	if !h.checkIPRateLimit(w, r, rateLimitSignIn) {
		return
	}
	var req signInEmailRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeAuthError(w, http.StatusBadRequest, "INVALID_REQUEST", "Invalid request")
		return
	}
	normEmail := strings.ToLower(strings.TrimSpace(req.Email))
	if normEmail == "" || req.Password == "" {
		writeAuthError(w, http.StatusBadRequest, "INVALID_EMAIL_OR_PASSWORD", "Invalid email or password")
		return
	}

	ctx := r.Context()
	if h.SignInGuard != nil {
		if err := h.SignInGuard.Guard(ctx, normEmail); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
	}

	invalidCreds := func() {
		if h.SignInGuard != nil {
			h.SignInGuard.NoteResult(ctx, normEmail, true)
		}
		writeAuthError(w, http.StatusUnauthorized, "INVALID_EMAIL_OR_PASSWORD", "Invalid email or password")
	}

	var u userRecord
	err := h.Pool.QueryRow(ctx, `
		SELECT id, name, email, email_verified, image, is_platform_operator,
		       two_factor_enabled, created_at, updated_at
		FROM users
		WHERE LOWER(email) = $1
		LIMIT 1
	`, normEmail).Scan(
		&u.ID, &u.Name, &u.Email, &u.EmailVerified, &u.Image,
		&u.IsPlatformOperator, &u.TwoFactorEnabled, &u.CreatedAt, &u.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		_, _ = crypto.VerifyPassword(req.Password, dummyArgon2Hash)
		invalidCreds()
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	hash, hasHash, err := h.loadCredentialPassword(ctx, u.ID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, err)
		return
	}
	if !hasHash {
		_, _ = crypto.VerifyPassword(req.Password, dummyArgon2Hash)
		invalidCreds()
		return
	}

	ok, verifyErr := crypto.VerifyPassword(req.Password, hash)
	if verifyErr != nil || !ok {
		invalidCreds()
		return
	}

	if !u.EmailVerified {
		if h.SignInGuard != nil {
			h.SignInGuard.NoteResult(ctx, normEmail, true)
		}
		writeAuthError(w, http.StatusForbidden, "EMAIL_NOT_VERIFIED", "Email not verified")
		return
	}

	if h.SignInGuard != nil {
		h.SignInGuard.NoteResult(ctx, normEmail, false)
	}

	rememberMe := true
	if req.RememberMe != nil {
		rememberMe = *req.RememberMe
	}

	// If TOTP two-factor is enabled, issue a challenge cookie only — NEVER a session.
	if u.TwoFactorEnabled {
		challengeToken, err := crypto.NanoID(32)
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		payloadBytes, err := json.Marshal(twoFactorChallengePayload{
			UserID:     u.ID,
			RememberMe: rememberMe,
		})
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		now := h.now()
		_, err = h.Pool.Exec(ctx, `
			INSERT INTO verifications (id, identifier, value, expires_at, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6)
		`, db.NewUUIDv7(), "two-factor:"+challengeToken, string(payloadBytes), now.Add(twoFactorChallengeTTL), now, now)
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		signedChallenge := middleware.SignSessionToken(challengeToken, h.Config.BetterAuthSecret)
		h.setAuthCookie(w, "two_factor", signedChallenge, int(twoFactorChallengeTTL.Seconds()))
		middleware.WriteJSON(w, http.StatusOK, map[string]any{
			"twoFactorRedirect": true,
			"twoFactorMethods":  []string{"totp"},
		})
		return
	}

	sess, err := h.createSession(ctx, h.Pool, u.ID, nil, r)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	h.setSessionCookies(w, sess.Token, rememberMe)

	_, auditErr := audit.RecordAudit(ctx, h.Pool, audit.EventInput{
		Action:        "auth.sign_in",
		ResourceType:  "session",
		ResourceID:    &sess.ID,
		Result:        audit.ResultSuccess,
		PlatformEvent: true,
		ActorUserID:   &u.ID,
		SessionID:     &sess.ID,
		IPAddress:     h.requestIPPtr(r),
		UserAgent:     h.requestUAPtr(r),
	})
	if auditErr != nil {
		h.Logger.Error("sign-in audit failed", slog.Any("err", auditErr))
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"redirect": false,
		"token":    sess.Token,
		"user":     u,
	})
}

func (h *Handler) handleSignUpEmail(w http.ResponseWriter, _ *http.Request) {
	writeAuthError(w, http.StatusBadRequest, "SIGN_UP_DISABLED", "Sign up is disabled")
}

func (h *Handler) handleSignOut(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if cookie, err := r.Cookie(middleware.SessionCookieName(h.Config)); err == nil && cookie != nil && cookie.Value != "" {
		if token, ok := middleware.VerifySessionCookie(cookie.Value, h.Config.BetterAuthSecret); ok {
			_, _ = h.Pool.Exec(ctx, `DELETE FROM sessions WHERE token = $1`, token)
		}
	}
	h.expireAllSessionCookies(w)
	middleware.WriteJSON(w, http.StatusOK, map[string]bool{"success": true})
}

func (h *Handler) handleGetSession(w http.ResponseWriter, r *http.Request) {
	sess, err := h.Authenticator.LoadSession(r.Context(), r)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if sess == nil {
		middleware.WriteJSON(w, http.StatusOK, nil)
		return
	}

	// Fetch full user timestamps to mirror Better Auth's session response shape.
	var createdAt, updatedAt time.Time
	_ = h.Pool.QueryRow(r.Context(), `SELECT created_at, updated_at FROM users WHERE id = $1`, sess.User.ID).
		Scan(&createdAt, &updatedAt)

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"session": sessionRecord{
			ID:                   sess.ID,
			Token:                sess.Token,
			UserID:               sess.UserID,
			ExpiresAt:            sess.ExpiresAt,
			CreatedAt:            sess.CreatedAt,
			UpdatedAt:            sess.UpdatedAt,
			IPAddress:            sess.IPAddress,
			UserAgent:            sess.UserAgent,
			ActiveOrganisationID: sess.ActiveOrganisationID,
			LastAuthenticatedAt:  sess.LastAuthenticatedAt,
		},
		"user": userRecord{
			ID:                 sess.User.ID,
			Name:               sess.User.Name,
			Email:              sess.User.Email,
			EmailVerified:      sess.User.EmailVerified,
			Image:              sess.User.Image,
			IsPlatformOperator: sess.User.IsPlatformOperator,
			TwoFactorEnabled:   sess.User.TwoFactorEnabled,
			CreatedAt:          createdAt,
			UpdatedAt:          updatedAt,
		},
	})
}

type passwordResetRequest struct {
	Email      string `json:"email"`
	RedirectTo string `json:"redirectTo"`
}

func (h *Handler) handleRequestPasswordReset(w http.ResponseWriter, r *http.Request) {
	if !h.checkIPRateLimit(w, r, rateLimitPasswordReset) {
		return
	}
	start := time.Now()
	defer func() {
		if h.ResetBudget > 0 {
			if remaining := h.ResetBudget - time.Since(start); remaining > 0 {
				t := time.NewTimer(remaining)
				defer t.Stop()
				select {
				case <-r.Context().Done():
				case <-t.C:
				}
			}
		}
	}()

	var req passwordResetRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeAuthError(w, http.StatusBadRequest, "INVALID_REQUEST", "Invalid request")
		return
	}
	normEmail := strings.ToLower(strings.TrimSpace(req.Email))
	if normEmail != "" {
		h.issuePasswordReset(r.Context(), normEmail, req.RedirectTo)
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"status":  true,
		"message": "If this email exists in our system, check your email for the reset link",
	})
}

func (h *Handler) issuePasswordReset(ctx context.Context, normEmail, redirectTo string) {
	var userID, name, userEmail string
	err := h.Pool.QueryRow(ctx, `
		SELECT id, name, email FROM users WHERE LOWER(email) = $1 LIMIT 1
	`, normEmail).Scan(&userID, &name, &userEmail)
	if err != nil {
		return
	}
	token, err := crypto.NanoID(32)
	if err != nil {
		return
	}
	now := h.now()
	_, err = h.Pool.Exec(ctx, `
		INSERT INTO verifications (id, identifier, value, expires_at, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6)
	`, db.NewUUIDv7(), "reset-password:"+token, userID, now.Add(passwordResetTTL), now, now)
	if err != nil {
		h.Logger.Error("insert password reset verification failed", slog.Any("err", err))
		return
	}

	callback := h.sanitizeCallbackURL(redirectTo, h.appOrigin()+"/reset-password")
	resetURL := appendQueryParam(h.baseURL()+"/api/auth/reset-password/"+token, "callbackURL", callback)
	if h.Mailer != nil {
		tpl := email.PasswordResetEmail(name, resetURL)
		if sendErr := h.Mailer.Send(ctx, email.SendInput{
			To:      userEmail,
			Subject: tpl.Subject,
			Text:    tpl.Text,
		}); sendErr != nil {
			h.Logger.Warn("password reset email delivery failed", slog.Any("err", sendErr))
		}
	}
}

func (h *Handler) handleResetPasswordRedirect(w http.ResponseWriter, r *http.Request) {
	token := chi.URLParam(r, "token")
	callback := h.sanitizeCallbackURL(r.URL.Query().Get("callbackURL"), "/reset-password")
	if token == "" {
		http.Redirect(w, r, appendQueryParam(callback, "error", "INVALID_TOKEN"), http.StatusFound)
		return
	}
	var id string
	err := h.Pool.QueryRow(r.Context(), `
		SELECT id FROM verifications WHERE identifier = $1 AND expires_at > $2 LIMIT 1
	`, "reset-password:"+token, h.now()).Scan(&id)
	if err != nil {
		http.Redirect(w, r, appendQueryParam(callback, "error", "INVALID_TOKEN"), http.StatusFound)
		return
	}
	http.Redirect(w, r, appendQueryParam(callback, "token", token), http.StatusFound)
}

type resetPasswordBody struct {
	NewPassword string `json:"newPassword"`
	Token       string `json:"token"`
}

func (h *Handler) handleResetPassword(w http.ResponseWriter, r *http.Request) {
	if !h.checkIPRateLimit(w, r, rateLimitResetSubmit) {
		return
	}
	var req resetPasswordBody
	if err := decodeJSONBody(r, &req); err != nil {
		writeAuthError(w, http.StatusBadRequest, "INVALID_REQUEST", "Invalid request")
		return
	}
	if len(req.NewPassword) < minPasswordLen {
		writeAuthError(w, http.StatusBadRequest, "PASSWORD_TOO_SHORT", "Password must be at least 12 characters")
		return
	}
	if len(req.NewPassword) > maxPasswordLen {
		writeAuthError(w, http.StatusBadRequest, "PASSWORD_TOO_LONG", "Password is too long")
		return
	}
	token := strings.TrimSpace(req.Token)
	if token == "" {
		writeAuthError(w, http.StatusBadRequest, "INVALID_TOKEN", "Invalid or expired reset token")
		return
	}

	ctx := r.Context()
	now := h.now()
	var userID string
	err := h.Pool.QueryRow(ctx, `
		DELETE FROM verifications
		WHERE identifier = $1 AND expires_at > $2
		RETURNING value
	`, "reset-password:"+token, now).Scan(&userID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeAuthError(w, http.StatusBadRequest, "INVALID_TOKEN", "Invalid or expired reset token")
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	hashed, err := crypto.HashPassword(req.NewPassword)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	tx, err := h.Pool.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, `
		UPDATE accounts
		SET password = $1, updated_at = $2
		WHERE user_id = $3 AND provider_id = 'credential'
	`, hashed, now, userID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		_, err = tx.Exec(ctx, `
			INSERT INTO accounts (id, user_id, provider_id, account_id, password, created_at, updated_at)
			VALUES ($1, $2, 'credential', $2, $3, $4, $4)
		`, db.NewUUIDv7(), userID, hashed, now)
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
	}

	// Revoke every existing session for the account on password reset.
	if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1`, userID); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	_, _ = audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:        "auth.password_reset",
		ResourceType:  "user",
		ResourceID:    &userID,
		Result:        audit.ResultSuccess,
		PlatformEvent: true,
		ActorUserID:   &userID,
		IPAddress:     h.requestIPPtr(r),
		UserAgent:     h.requestUAPtr(r),
	})

	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]bool{"status": true})
}

type sendVerificationBody struct {
	Email       string `json:"email"`
	CallbackURL string `json:"callbackURL"`
}

func (h *Handler) handleSendVerificationEmail(w http.ResponseWriter, r *http.Request) {
	if !h.checkIPRateLimit(w, r, rateLimitPasswordReset) {
		return
	}
	var req sendVerificationBody
	if err := decodeJSONBody(r, &req); err != nil {
		writeAuthError(w, http.StatusBadRequest, "INVALID_REQUEST", "Invalid request")
		return
	}
	normEmail := strings.ToLower(strings.TrimSpace(req.Email))
	if normEmail != "" {
		ctx := r.Context()
		var userID, name, userEmail string
		var verified bool
		err := h.Pool.QueryRow(ctx, `
			SELECT id, name, email, email_verified FROM users WHERE LOWER(email) = $1 LIMIT 1
		`, normEmail).Scan(&userID, &name, &userEmail, &verified)
		if err == nil && !verified {
			if token, tokErr := crypto.NanoID(32); tokErr == nil {
				now := h.now()
				_, _ = h.Pool.Exec(ctx, `
					INSERT INTO verifications (id, identifier, value, expires_at, created_at, updated_at)
					VALUES ($1, $2, $3, $4, $5, $6)
				`, db.NewUUIDv7(), "email-verification:"+token, userID, now.Add(emailVerifyTTL), now, now)

				verifyURL := appendQueryParam(h.baseURL()+"/api/auth/verify-email", "token", token)
				if cb := strings.TrimSpace(req.CallbackURL); cb != "" {
					verifyURL = appendQueryParam(verifyURL, "callbackURL", h.sanitizeCallbackURL(cb, "/sign-in"))
				}
				if h.Mailer != nil {
					tpl := email.VerificationEmail(name, verifyURL)
					if sendErr := h.Mailer.Send(ctx, email.SendInput{
						To:      userEmail,
						Subject: tpl.Subject,
						Text:    tpl.Text,
					}); sendErr != nil {
						h.Logger.Warn("verification email delivery failed", slog.Any("err", sendErr))
					}
				}
			}
		}
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]bool{"status": true})
}

func (h *Handler) handleVerifyEmail(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(r.URL.Query().Get("token"))
	rawCallback := strings.TrimSpace(r.URL.Query().Get("callbackURL"))

	fail := func() {
		if rawCallback != "" {
			cb := h.sanitizeCallbackURL(rawCallback, "/verify-email")
			http.Redirect(w, r, appendQueryParam(cb, "error", "invalid_token"), http.StatusFound)
			return
		}
		writeAuthError(w, http.StatusBadRequest, "INVALID_TOKEN", "Invalid or expired verification token")
	}

	if token == "" {
		fail()
		return
	}

	ctx := r.Context()
	now := h.now()
	var userID string
	err := h.Pool.QueryRow(ctx, `
		DELETE FROM verifications
		WHERE identifier = $1 AND expires_at > $2
		RETURNING value
	`, "email-verification:"+token, now).Scan(&userID)
	if err != nil {
		fail()
		return
	}

	if _, err := h.Pool.Exec(ctx, `
		UPDATE users SET email_verified = true, updated_at = $1 WHERE id = $2
	`, now, userID); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if rawCallback != "" {
		cb := h.sanitizeCallbackURL(rawCallback, "/sign-in")
		http.Redirect(w, r, cb, http.StatusFound)
		return
	}

	u, err := h.loadUserByID(ctx, userID)
	if err != nil {
		middleware.WriteJSON(w, http.StatusOK, map[string]bool{"status": true})
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"status": true,
		"user":   u,
	})
}
