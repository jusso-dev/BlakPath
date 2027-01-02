package auth

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
)

type twoFactorRow struct {
	ID                      string
	UserID                  string
	Secret                  string
	BackupCodes             string
	Verified                bool
	FailedVerificationCount int
	LockedUntil             *time.Time
}

func (h *Handler) loadTwoFactorRow(ctx context.Context, userID string) (*twoFactorRow, error) {
	var row twoFactorRow
	err := h.Pool.QueryRow(ctx, `
		SELECT id, user_id, secret, backup_codes, verified,
		       failed_verification_count, locked_until
		FROM two_factors
		WHERE user_id = $1
		ORDER BY created_at DESC
		LIMIT 1
	`, userID).Scan(
		&row.ID, &row.UserID, &row.Secret, &row.BackupCodes,
		&row.Verified, &row.FailedVerificationCount, &row.LockedUntil,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func (h *Handler) decryptTwoFactorSecret(stored string) (string, error) {
	if pt, err := SymmetricDecrypt(h.Config.BetterAuthSecret, stored); err == nil {
		return pt, nil
	}
	// Allow plaintext secrets inserted directly by legacy fixtures.
	if len(stored) > 0 && !strings.HasPrefix(stored, "$ba$") {
		return stored, nil
	}
	return "", errors.New("cannot decrypt two-factor secret")
}

func (h *Handler) readBackupCodes(stored string) ([]string, error) {
	candidates := make([]string, 0, 2)
	if pt, err := SymmetricDecrypt(h.Config.BetterAuthSecret, stored); err == nil {
		candidates = append(candidates, pt)
	}
	candidates = append(candidates, stored)
	for _, c := range candidates {
		var codes []string
		if err := json.Unmarshal([]byte(c), &codes); err == nil && codes != nil {
			return codes, nil
		}
	}
	return nil, errors.New("cannot read backup codes")
}

func (h *Handler) recordTwoFactorFailure(ctx context.Context, factorID string, now time.Time) error {
	lockUntil := now.Add(totpLockoutDuration)
	_, err := h.Pool.Exec(ctx, `
		UPDATE two_factors
		SET failed_verification_count = failed_verification_count + 1,
		    locked_until = CASE
		        WHEN failed_verification_count + 1 >= $1 THEN $2
		        ELSE locked_until
		    END,
		    updated_at = $3
		WHERE id = $4
	`, totpMaxFailedAttempts, lockUntil, now, factorID)
	return err
}

func (h *Handler) resetTwoFactorLockout(ctx context.Context, exec db.DBTX, factorID string, now time.Time) error {
	_, err := exec.Exec(ctx, `
		UPDATE two_factors
		SET failed_verification_count = 0, locked_until = NULL, updated_at = $1
		WHERE id = $2
	`, now, factorID)
	return err
}

type twoFactorPasswordBody struct {
	Password string `json:"password"`
	Issuer   string `json:"issuer"`
	Method   string `json:"method"`
}

func (h *Handler) handleTwoFactorEnable(w http.ResponseWriter, r *http.Request) {
	sess, err := h.Authenticator.LoadSession(r.Context(), r)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if sess == nil {
		writeAuthError(w, http.StatusUnauthorized, "UNAUTHORIZED", "Unauthorized")
		return
	}

	var req twoFactorPasswordBody
	if err := decodeJSONBody(r, &req); err != nil || req.Password == "" {
		writeAuthError(w, http.StatusBadRequest, "INVALID_REQUEST", "Invalid request")
		return
	}

	ctx := r.Context()
	hash, hasHash, err := h.loadCredentialPassword(ctx, sess.UserID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, err)
		return
	}
	if !hasHash {
		_, _ = crypto.VerifyPassword(req.Password, dummyArgon2Hash)
		writeAuthError(w, http.StatusUnauthorized, "INVALID_PASSWORD", "Invalid password")
		return
	}
	ok, err := crypto.VerifyPassword(req.Password, hash)
	if err != nil || !ok {
		writeAuthError(w, http.StatusUnauthorized, "INVALID_PASSWORD", "Invalid password")
		return
	}

	secret, err := crypto.GenerateTOTPSecret()
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	backupCodes, err := crypto.GenerateBackupCodes(totpBackupCodeCount)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	encSecret, err := SymmetricEncrypt(h.Config.BetterAuthSecret, secret)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	codesJSON, err := json.Marshal(backupCodes)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	encCodes, err := SymmetricEncrypt(h.Config.BetterAuthSecret, string(codesJSON))
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	now := h.now()
	tx, err := h.Pool.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `DELETE FROM two_factors WHERE user_id = $1`, sess.UserID); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO two_factors (
			id, user_id, secret, backup_codes, verified,
			failed_verification_count, locked_until, created_at, updated_at
		) VALUES ($1, $2, $3, $4, false, 0, NULL, $5, $5)
	`, db.NewUUIDv7(), sess.UserID, encSecret, encCodes, now); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	issuer := strings.TrimSpace(req.Issuer)
	if issuer == "" {
		issuer = "BlakPath"
	}
	totpURI := crypto.BuildTOTPURI(secret, issuer, sess.User.Email)

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"method":      "totp",
		"totpURI":     totpURI,
		"backupCodes": backupCodes,
	})
}

func (h *Handler) handleTwoFactorDisable(w http.ResponseWriter, r *http.Request) {
	sess, err := h.Authenticator.LoadSession(r.Context(), r)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if sess == nil {
		writeAuthError(w, http.StatusUnauthorized, "UNAUTHORIZED", "Unauthorized")
		return
	}

	var req twoFactorPasswordBody
	if err := decodeJSONBody(r, &req); err != nil || req.Password == "" {
		writeAuthError(w, http.StatusBadRequest, "INVALID_REQUEST", "Invalid request")
		return
	}

	ctx := r.Context()
	hash, hasHash, err := h.loadCredentialPassword(ctx, sess.UserID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		middleware.WriteError(w, r, err)
		return
	}
	if !hasHash {
		_, _ = crypto.VerifyPassword(req.Password, dummyArgon2Hash)
		writeAuthError(w, http.StatusUnauthorized, "INVALID_PASSWORD", "Invalid password")
		return
	}
	ok, err := crypto.VerifyPassword(req.Password, hash)
	if err != nil || !ok {
		writeAuthError(w, http.StatusUnauthorized, "INVALID_PASSWORD", "Invalid password")
		return
	}

	now := h.now()
	tx, err := h.Pool.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `DELETE FROM two_factors WHERE user_id = $1`, sess.UserID); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if _, err := tx.Exec(ctx, `
		UPDATE users SET two_factor_enabled = false, updated_at = $1 WHERE id = $2
	`, now, sess.UserID); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	middleware.WriteJSON(w, http.StatusOK, map[string]bool{"status": true})
}

func (h *Handler) resolveTwoFactorChallenge(ctx context.Context, r *http.Request) (challengeID string, payload *twoFactorChallengePayload, ok bool) {
	cookie, err := r.Cookie(h.cookieName("two_factor"))
	if err != nil || cookie == nil || cookie.Value == "" {
		return "", nil, false
	}
	rawToken, valid := middleware.VerifySessionCookie(cookie.Value, h.Config.BetterAuthSecret)
	if !valid {
		return "", nil, false
	}
	var id, val string
	err = h.Pool.QueryRow(ctx, `
		SELECT id, value
		FROM verifications
		WHERE identifier = $1 AND expires_at > $2
		LIMIT 1
	`, "two-factor:"+rawToken, h.now()).Scan(&id, &val)
	if err != nil {
		return "", nil, false
	}
	var p twoFactorChallengePayload
	if err := json.Unmarshal([]byte(val), &p); err != nil || p.UserID == "" {
		return "", nil, false
	}
	return id, &p, true
}

type verifyTOTPBody struct {
	Code        string `json:"code"`
	TrustDevice bool   `json:"trustDevice"`
}

func (h *Handler) handleTwoFactorVerifyTOTP(w http.ResponseWriter, r *http.Request) {
	if !h.checkIPRateLimit(w, r, rateLimitVerifyTOTP) {
		return
	}
	var req verifyTOTPBody
	if err := decodeJSONBody(r, &req); err != nil || strings.TrimSpace(req.Code) == "" {
		writeAuthError(w, http.StatusBadRequest, "INVALID_REQUEST", "Invalid request")
		return
	}

	ctx := r.Context()
	now := h.now()

	// Mode 1: Active session confirming pending enrolment.
	sess, err := h.Authenticator.LoadSession(ctx, r)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if sess != nil {
		factor, err := h.loadTwoFactorRow(ctx, sess.UserID)
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		if factor == nil {
			writeAuthError(w, http.StatusBadRequest, "TWO_FACTOR_NOT_ENABLED", "Two factor is not configured")
			return
		}
		if factor.LockedUntil != nil && factor.LockedUntil.After(now) {
			writeAuthError(w, http.StatusTooManyRequests, "ACCOUNT_TEMPORARILY_LOCKED", "Account temporarily locked")
			return
		}
		secret, err := h.decryptTwoFactorSecret(factor.Secret)
		if err != nil || !crypto.VerifyTOTP(secret, req.Code, now) {
			_ = h.recordTwoFactorFailure(ctx, factor.ID, now)
			writeAuthError(w, http.StatusUnauthorized, "INVALID_TWO_FACTOR_CODE", "Invalid two factor code")
			return
		}

		tx, err := h.Pool.Begin(ctx)
		if err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		wasVerified := factor.Verified
		if _, err := tx.Exec(ctx, `
			UPDATE two_factors
			SET verified = true, failed_verification_count = 0, locked_until = NULL, updated_at = $1
			WHERE id = $2
		`, now, factor.ID); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		if _, err := tx.Exec(ctx, `
			UPDATE users SET two_factor_enabled = true, updated_at = $1 WHERE id = $2
		`, now, sess.UserID); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		if !wasVerified {
			_, auditErr := audit.RecordAudit(ctx, tx, audit.EventInput{
				Action:        "mfa.enrolled",
				ResourceType:  "mfa_method",
				ResourceID:    &sess.UserID,
				Result:        audit.ResultSuccess,
				PlatformEvent: true,
				ActorUserID:   &sess.UserID,
				SessionID:     &sess.ID,
				After: &audit.MetaInput{
					Data:  map[string]any{"method": "totp"},
					Allow: []string{"method"},
				},
			})
			if auditErr != nil {
				h.Logger.Error("mfa enrolment audit failed", slog.Any("err", auditErr))
			}
		}
		if err := tx.Commit(ctx); err != nil {
			middleware.WriteError(w, r, err)
			return
		}

		u, _ := h.loadUserByID(ctx, sess.UserID)
		middleware.WriteJSON(w, http.StatusOK, map[string]any{
			"token": sess.Token,
			"user":  u,
		})
		return
	}

	// Mode 2: Sign-in second-factor challenge via signed two_factor cookie.
	challengeID, challenge, ok := h.resolveTwoFactorChallenge(ctx, r)
	if !ok {
		writeAuthError(w, http.StatusUnauthorized, "INVALID_TWO_FACTOR_COOKIE", "Invalid two factor session")
		return
	}

	factor, err := h.loadTwoFactorRow(ctx, challenge.UserID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if factor == nil || !factor.Verified {
		writeAuthError(w, http.StatusUnauthorized, "TWO_FACTOR_NOT_ENABLED", "Two factor is not enabled")
		return
	}
	if factor.LockedUntil != nil && factor.LockedUntil.After(now) {
		writeAuthError(w, http.StatusTooManyRequests, "ACCOUNT_TEMPORARILY_LOCKED", "Account temporarily locked")
		return
	}

	secret, err := h.decryptTwoFactorSecret(factor.Secret)
	if err != nil || !crypto.VerifyTOTP(secret, req.Code, now) {
		_ = h.recordTwoFactorFailure(ctx, factor.ID, now)
		writeAuthError(w, http.StatusUnauthorized, "INVALID_TWO_FACTOR_CODE", "Invalid two factor code")
		return
	}

	tx, err := h.Pool.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := h.resetTwoFactorLockout(ctx, tx, factor.ID, now); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if _, err := tx.Exec(ctx, `DELETE FROM verifications WHERE id = $1`, challengeID); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	newSess, err := h.createSession(ctx, tx, challenge.UserID, nil, r)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	_, _ = audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:        "auth.sign_in",
		ResourceType:  "session",
		ResourceID:    &newSess.ID,
		Result:        audit.ResultSuccess,
		PlatformEvent: true,
		ActorUserID:   &challenge.UserID,
		SessionID:     &newSess.ID,
		IPAddress:     h.requestIPPtr(r),
		UserAgent:     h.requestUAPtr(r),
	})
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	h.setAuthCookie(w, "two_factor", "", -1)
	h.setSessionCookies(w, newSess.Token, challenge.RememberMe)
	u, _ := h.loadUserByID(ctx, challenge.UserID)
	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"token": newSess.Token,
		"user":  u,
	})
}

type verifyBackupCodeBody struct {
	Code           string `json:"code"`
	DisableSession bool   `json:"disableSession"`
	TrustDevice    bool   `json:"trustDevice"`
}

func (h *Handler) handleTwoFactorVerifyBackupCode(w http.ResponseWriter, r *http.Request) {
	if !h.checkIPRateLimit(w, r, rateLimitVerifyBackup) {
		return
	}
	var req verifyBackupCodeBody
	if err := decodeJSONBody(r, &req); err != nil || strings.TrimSpace(req.Code) == "" {
		writeAuthError(w, http.StatusBadRequest, "INVALID_REQUEST", "Invalid request")
		return
	}

	ctx := r.Context()
	now := h.now()

	challengeID, challenge, ok := h.resolveTwoFactorChallenge(ctx, r)
	if !ok {
		writeAuthError(w, http.StatusUnauthorized, "INVALID_TWO_FACTOR_COOKIE", "Invalid two factor session")
		return
	}

	factor, err := h.loadTwoFactorRow(ctx, challenge.UserID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if factor == nil || !factor.Verified {
		writeAuthError(w, http.StatusUnauthorized, "TWO_FACTOR_NOT_ENABLED", "Two factor is not enabled")
		return
	}
	if factor.LockedUntil != nil && factor.LockedUntil.After(now) {
		writeAuthError(w, http.StatusTooManyRequests, "ACCOUNT_TEMPORARILY_LOCKED", "Account temporarily locked")
		return
	}

	consumed, err := h.consumeBackupCode(ctx, h.Pool, factor, strings.TrimSpace(req.Code), now)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if !consumed {
		_ = h.recordTwoFactorFailure(ctx, factor.ID, now)
		writeAuthError(w, http.StatusUnauthorized, "INVALID_BACKUP_CODE", "Invalid backup code")
		return
	}

	tx, err := h.Pool.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `DELETE FROM verifications WHERE id = $1`, challengeID); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	newSess, err := h.createSession(ctx, tx, challenge.UserID, nil, r)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	_, _ = audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:        "auth.sign_in",
		ResourceType:  "session",
		ResourceID:    &newSess.ID,
		Result:        audit.ResultSuccess,
		PlatformEvent: true,
		ActorUserID:   &challenge.UserID,
		SessionID:     &newSess.ID,
		IPAddress:     h.requestIPPtr(r),
		UserAgent:     h.requestUAPtr(r),
	})
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	h.setAuthCookie(w, "two_factor", "", -1)
	h.setSessionCookies(w, newSess.Token, challenge.RememberMe)
	u, _ := h.loadUserByID(ctx, challenge.UserID)
	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"token": newSess.Token,
		"user":  u,
	})
}

func (h *Handler) consumeBackupCode(ctx context.Context, exec db.DBTX, factor *twoFactorRow, provided string, now time.Time) (bool, error) {
	codes, err := h.readBackupCodes(factor.BackupCodes)
	if err != nil {
		return false, nil
	}
	idx := crypto.MatchBackupCode(codes, provided)
	if idx < 0 {
		return false, nil
	}
	remaining := make([]string, 0, len(codes)-1)
	remaining = append(remaining, codes[:idx]...)
	remaining = append(remaining, codes[idx+1:]...)

	encoded, err := json.Marshal(remaining)
	if err != nil {
		return false, err
	}
	encrypted, err := SymmetricEncrypt(h.Config.BetterAuthSecret, string(encoded))
	if err != nil {
		return false, err
	}
	// CAS on previous backup_codes prevents concurrent replay of the same code.
	tag, err := exec.Exec(ctx, `
		UPDATE two_factors
		SET backup_codes = $1,
		    failed_verification_count = 0,
		    locked_until = NULL,
		    updated_at = $2
		WHERE id = $3 AND backup_codes = $4
	`, encrypted, now, factor.ID, factor.BackupCodes)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}
