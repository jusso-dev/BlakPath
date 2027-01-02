package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
)

const (
	// StepUpContextCookieName matches STEP_UP_CONTEXT_COOKIE in step-up-context-cookie.ts.
	StepUpContextCookieName = "blakpath.step_up_context"
	stepUpContextTTL        = 5 * time.Minute
)

// StepUpContextPayload matches StepUpContextPayload in src/lib/auth/step-up-context-cookie.ts.
type StepUpContextPayload struct {
	UserID         string  `json:"userId"`
	SessionID      string  `json:"sessionId"`
	OrganisationID *string `json:"organisationId"`
	Exp            int64   `json:"exp"` // Unix milliseconds
}

// SealStepUpContext seals payload with HMAC-SHA256 matching sealStepUpContext in TypeScript.
func SealStepUpContext(payload StepUpContextPayload, secret string) (string, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	body := base64.RawURLEncoding.EncodeToString(raw)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return body + "." + sig, nil
}

// OpenStepUpContext verifies and parses a sealed step-up context cookie.
func OpenStepUpContext(token, secret string, now time.Time) (*StepUpContextPayload, bool) {
	dot := strings.IndexByte(token, '.')
	if dot <= 0 || dot != strings.LastIndexByte(token, '.') {
		return nil, false
	}
	body := token[:dot]
	sig := token[dot+1:]
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	expected := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if !crypto.ConstantTimeEqual(sig, expected) {
		return nil, false
	}
	decoded, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil {
		return nil, false
	}
	var p StepUpContextPayload
	if err := json.Unmarshal(decoded, &p); err != nil {
		return nil, false
	}
	if p.UserID == "" || p.SessionID == "" || p.Exp < now.UnixMilli() {
		return nil, false
	}
	return &p, true
}

type stepUpBody struct {
	Password   string `json:"password"`
	TOTPCode   string `json:"totpCode"`
	BackupCode string `json:"backupCode"`
}

func (h *Handler) handleStepUp(w http.ResponseWriter, r *http.Request) {
	if !h.checkIPRateLimit(w, r, rateLimitStepUp) {
		return
	}
	ctx := r.Context()
	now := h.now()

	// Inspect raw session first so an expired staff session produces SESSION_EXPIRED.
	cookie, err := r.Cookie(middleware.SessionCookieName(h.Config))
	if err != nil || cookie == nil || cookie.Value == "" {
		writeAuthError(w, http.StatusUnauthorized, "UNAUTHORIZED", "Unauthorized")
		return
	}
	token, ok := middleware.VerifySessionCookie(cookie.Value, h.Config.BetterAuthSecret)
	if !ok {
		writeAuthError(w, http.StatusUnauthorized, "UNAUTHORIZED", "Unauthorized")
		return
	}

	var sess struct {
		ID                   string
		Token                string
		UserID               string
		ExpiresAt            time.Time
		CreatedAt            time.Time
		UpdatedAt            time.Time
		ActiveOrganisationID *string
	}
	err = h.Pool.QueryRow(ctx, `
		SELECT id, token, user_id, expires_at, created_at, updated_at, active_organisation_id
		FROM sessions
		WHERE token = $1 AND expires_at > $2
		LIMIT 1
	`, token, now).Scan(
		&sess.ID, &sess.Token, &sess.UserID, &sess.ExpiresAt,
		&sess.CreatedAt, &sess.UpdatedAt, &sess.ActiveOrganisationID,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		writeAuthError(w, http.StatusUnauthorized, "UNAUTHORIZED", "Unauthorized")
		return
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	if sess.ActiveOrganisationID != nil && *sess.ActiveOrganisationID != "" {
		var idleSec int
		if err := h.Pool.QueryRow(ctx, `
			SELECT staff_idle_timeout_seconds FROM organisation_settings WHERE organisation_id = $1 LIMIT 1
		`, *sess.ActiveOrganisationID).Scan(&idleSec); err != nil {
			idleSec = middleware.StaffIdleTimeoutDefaultSeconds
		}
		lastAct := sess.UpdatedAt
		if lastAct.IsZero() {
			lastAct = sess.CreatedAt
		}
		dec := middleware.EvaluateStaffSession(sess.CreatedAt, lastAct, now, idleSec)
		if dec.Expired {
			_, _ = h.Pool.Exec(ctx, `DELETE FROM sessions WHERE id = $1`, sess.ID)
			h.expireAllSessionCookies(w)
			middleware.WriteJSON(w, http.StatusUnauthorized, map[string]any{
				"ok":   false,
				"code": "SESSION_EXPIRED",
			})
			return
		}
	}

	var req stepUpBody
	if err := decodeJSONBody(r, &req); err != nil || req.Password == "" || len(req.Password) > maxPasswordLen {
		middleware.WriteJSON(w, http.StatusBadRequest, map[string]any{
			"ok":   false,
			"code": "INVALID_REQUEST",
		})
		return
	}

	auditStepUp := func(result string, sessionID string) {
		action := "auth.step_up_failed"
		if result == audit.ResultSuccess {
			action = "auth.step_up_verified"
		}
		if _, err := audit.RecordAudit(ctx, h.Pool, audit.EventInput{
			Action:        action,
			ResourceType:  "session",
			ResourceID:    &sessionID,
			Result:        result,
			PlatformEvent: true,
			ActorUserID:   &sess.UserID,
			SessionID:     &sessionID,
			IPAddress:     h.requestIPPtr(r),
			UserAgent:     h.requestUAPtr(r),
		}); err != nil {
			h.Logger.Error("step-up audit failed", slog.Any("err", err))
		}
	}

	hash, hasHash, err := h.loadCredentialPassword(ctx, sess.UserID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, err)
		return
	}
	passwordOk := false
	if !hasHash {
		_, _ = crypto.VerifyPassword(req.Password, dummyArgon2Hash)
	} else {
		passwordOk, _ = crypto.VerifyPassword(req.Password, hash)
	}
	if !passwordOk {
		auditStepUp(audit.ResultFailure, sess.ID)
		middleware.WriteJSON(w, http.StatusUnauthorized, map[string]any{
			"ok":   false,
			"code": "REAUTH_FAILED",
		})
		return
	}

	factor, err := h.loadTwoFactorRow(ctx, sess.UserID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	hasVerifiedTOTP := factor != nil && factor.Verified

	if !hasVerifiedTOTP {
		var hasPasskey bool
		if err := h.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM passkeys WHERE user_id = $1)`, sess.UserID).Scan(&hasPasskey); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		if hasPasskey {
			auditStepUp(audit.ResultFailure, sess.ID)
			middleware.WriteJSON(w, http.StatusUnauthorized, map[string]any{
				"ok":   false,
				"code": "PASSKEY_REQUIRED",
			})
			return
		}
	} else {
		if factor.LockedUntil != nil && factor.LockedUntil.After(now) {
			auditStepUp(audit.ResultFailure, sess.ID)
			middleware.WriteJSON(w, http.StatusTooManyRequests, map[string]any{
				"ok":   false,
				"code": "ACCOUNT_TEMPORARILY_LOCKED",
			})
			return
		}
		totpCode := strings.TrimSpace(req.TOTPCode)
		backupCode := strings.TrimSpace(req.BackupCode)
		if totpCode == "" && backupCode == "" {
			middleware.WriteJSON(w, http.StatusUnauthorized, map[string]any{
				"ok":   false,
				"code": "TOTP_REQUIRED",
			})
			return
		}

		factorOk := false
		if totpCode != "" {
			if secret, decErr := h.decryptTwoFactorSecret(factor.Secret); decErr == nil {
				factorOk = crypto.VerifyTOTP(secret, totpCode, now)
			}
		}
		if !factorOk && backupCode != "" {
			consumed, consumeErr := h.consumeBackupCode(ctx, h.Pool, factor, backupCode, now)
			if consumeErr == nil && consumed {
				factorOk = true
			}
		}
		if !factorOk {
			_ = h.recordTwoFactorFailure(ctx, factor.ID, now)
			auditStepUp(audit.ResultFailure, sess.ID)
			middleware.WriteJSON(w, http.StatusUnauthorized, map[string]any{
				"ok":   false,
				"code": "REAUTH_FAILED",
			})
			return
		}
		_ = h.resetTwoFactorLockout(ctx, h.Pool, factor.ID, now)
	}

	// Atomically rotate session preserving activeOrganisationId and deleting the old session.
	tx, err := h.Pool.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	minted, err := h.createSession(ctx, tx, sess.UserID, sess.ActiveOrganisationID, r)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE id = $1`, sess.ID); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	h.setSessionCookies(w, minted.Token, true)
	auditStepUp(audit.ResultSuccess, minted.ID)
	middleware.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *Handler) setStepUpContextCookie(w http.ResponseWriter, value string, maxAge int) {
	c := &http.Cookie{
		Name:     StepUpContextCookieName,
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   h.Config != nil && h.Config.IsProduction(),
	}
	if maxAge > 0 {
		c.MaxAge = maxAge
	} else {
		c.MaxAge = -1
		c.Expires = time.Unix(0, 0).UTC()
	}
	http.SetCookie(w, c)
}

func (h *Handler) handleStepUpPrepare(w http.ResponseWriter, r *http.Request) {
	sess, err := h.Authenticator.LoadSession(r.Context(), r)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if sess == nil {
		middleware.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "Unauthorized"})
		return
	}
	sealed, err := SealStepUpContext(StepUpContextPayload{
		UserID:         sess.UserID,
		SessionID:      sess.ID,
		OrganisationID: sess.ActiveOrganisationID,
		Exp:            h.now().Add(stepUpContextTTL).UnixMilli(),
	}, h.Config.BetterAuthSecret)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	h.setStepUpContextCookie(w, sealed, int(stepUpContextTTL.Seconds()))
	middleware.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *Handler) handleStepUpComplete(w http.ResponseWriter, r *http.Request) {
	// Cookie is cleared on every path.
	h.setStepUpContextCookie(w, "", -1)

	ctx := r.Context()
	sess, err := h.Authenticator.LoadSession(ctx, r)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if sess == nil {
		middleware.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "Unauthorized"})
		return
	}

	rawCookie, err := r.Cookie(StepUpContextCookieName)
	if err != nil || rawCookie == nil || rawCookie.Value == "" {
		middleware.WriteJSON(w, http.StatusUnauthorized, map[string]string{"code": "REAUTH_FAILED"})
		return
	}
	opened, ok := OpenStepUpContext(rawCookie.Value, h.Config.BetterAuthSecret, h.now())
	if !ok || opened.UserID != sess.UserID || opened.SessionID == sess.ID {
		middleware.WriteJSON(w, http.StatusUnauthorized, map[string]string{"code": "REAUTH_FAILED"})
		return
	}

	tx, err := h.Pool.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if opened.OrganisationID != nil && *opened.OrganisationID != "" {
		if _, err := tx.Exec(ctx, `
			UPDATE sessions
			SET active_organisation_id = $1, updated_at = $2
			WHERE id = $3 AND user_id = $4
		`, *opened.OrganisationID, h.now(), sess.ID, sess.UserID); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
	}
	// Delete the superseded session that initiated the passkey re-auth.
	if _, err := tx.Exec(ctx, `
		DELETE FROM sessions WHERE id = $1 AND user_id = $2
	`, opened.SessionID, sess.UserID); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// Helper for verifying session existence in tests/subsystems.
func (h *Handler) sessionExists(ctx context.Context, sessionID string) (bool, error) {
	var exists bool
	err := h.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM sessions WHERE id = $1)`, sessionID).Scan(&exists)
	return exists, err
}
