package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/jackc/pgx/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
)

type passkeyDTO struct {
	ID           string    `json:"id"`
	Name         *string   `json:"name"`
	UserID       string    `json:"userId"`
	CredentialID string    `json:"credentialID"`
	Counter      int       `json:"counter"`
	DeviceType   *string   `json:"deviceType"`
	BackedUp     bool      `json:"backedUp"`
	Transports   *string   `json:"transports"`
	AAGUID       *string   `json:"aaguid"`
	CreatedAt    time.Time `json:"createdAt"`
}

type webauthnUser struct {
	id          string
	email       string
	name        string
	credentials []webauthn.Credential
}

func (u *webauthnUser) WebAuthnID() []byte                         { return []byte(u.id) }
func (u *webauthnUser) WebAuthnName() string                       { return u.email }
func (u *webauthnUser) WebAuthnDisplayName() string                { return u.name }
func (u *webauthnUser) WebAuthnCredentials() []webauthn.Credential { return u.credentials }

func decodeStoredBytes(raw string) ([]byte, error) {
	if b, err := base64.RawURLEncoding.DecodeString(raw); err == nil {
		return b, nil
	}
	if b, err := base64.URLEncoding.DecodeString(raw); err == nil {
		return b, nil
	}
	if b, err := base64.StdEncoding.DecodeString(raw); err == nil {
		return b, nil
	}
	return base64.RawStdEncoding.DecodeString(raw)
}

func (h *Handler) loadUserCredentials(ctx context.Context, userID string) ([]webauthn.Credential, error) {
	rows, err := h.Pool.Query(ctx, `
		SELECT credential_id, public_key, counter, backed_up, transports
		FROM passkeys
		WHERE user_id = $1
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var creds []webauthn.Credential
	for rows.Next() {
		var credIDStr, pubKeyStr string
		var counter int
		var backedUp bool
		var transportsStr *string
		if err := rows.Scan(&credIDStr, &pubKeyStr, &counter, &backedUp, &transportsStr); err != nil {
			return nil, err
		}
		credID, err := decodeStoredBytes(credIDStr)
		if err != nil {
			continue
		}
		pubKey, err := decodeStoredBytes(pubKeyStr)
		if err != nil {
			continue
		}
		var transports []protocol.AuthenticatorTransport
		if transportsStr != nil && *transportsStr != "" {
			for _, t := range strings.Split(*transportsStr, ",") {
				if trimmed := strings.TrimSpace(t); trimmed != "" {
					transports = append(transports, protocol.AuthenticatorTransport(trimmed))
				}
			}
		}
		creds = append(creds, webauthn.Credential{
			ID:        credID,
			PublicKey: pubKey,
			Transport: transports,
			Flags: webauthn.CredentialFlags{
				BackupState: backedUp,
			},
			Authenticator: webauthn.Authenticator{
				SignCount: uint32(counter),
			},
		})
	}
	return creds, rows.Err()
}

func (h *Handler) storeWebAuthnChallenge(ctx context.Context, w http.ResponseWriter, kind string, sessionData *webauthn.SessionData) error {
	rawToken, err := crypto.NanoID(32)
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(sessionData)
	if err != nil {
		return err
	}
	now := h.now()
	_, err = h.Pool.Exec(ctx, `
		INSERT INTO verifications (id, identifier, value, expires_at, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6)
	`, db.NewUUIDv7(), "passkey-"+kind+":"+rawToken, string(encoded), now.Add(passkeyChallengeTTL), now, now)
	if err != nil {
		return err
	}
	signed := middleware.SignSessionToken(rawToken, h.Config.BetterAuthSecret)
	h.setAuthCookie(w, "passkey_challenge", signed, int(passkeyChallengeTTL.Seconds()))
	return nil
}

func (h *Handler) consumeWebAuthnChallenge(ctx context.Context, w http.ResponseWriter, r *http.Request, kind string) (*webauthn.SessionData, error) {
	cookie, err := r.Cookie(h.cookieName("passkey_challenge"))
	// Single use: always clear the challenge cookie.
	h.setAuthCookie(w, "passkey_challenge", "", -1)
	if err != nil || cookie == nil || cookie.Value == "" {
		return nil, errors.New("missing passkey challenge cookie")
	}
	rawToken, ok := middleware.VerifySessionCookie(cookie.Value, h.Config.BetterAuthSecret)
	if !ok {
		return nil, errors.New("invalid passkey challenge cookie")
	}
	var raw string
	err = h.Pool.QueryRow(ctx, `
		DELETE FROM verifications
		WHERE identifier = $1 AND expires_at > $2
		RETURNING value
	`, "passkey-"+kind+":"+rawToken, h.now()).Scan(&raw)
	if err != nil {
		return nil, err
	}
	var sd webauthn.SessionData
	if err := json.Unmarshal([]byte(raw), &sd); err != nil {
		return nil, err
	}
	return &sd, nil
}

func (h *Handler) handlePasskeyGenerateRegisterOptions(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sess, err := h.Authenticator.LoadSession(ctx, r)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if sess == nil {
		writeAuthError(w, http.StatusUnauthorized, "UNAUTHORIZED", "Unauthorized")
		return
	}

	creds, err := h.loadUserCredentials(ctx, sess.UserID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	waUser := &webauthnUser{
		id:          sess.UserID,
		email:       sess.User.Email,
		name:        sess.User.Name,
		credentials: creds,
	}

	var opts []webauthn.RegistrationOption
	attachment := strings.TrimSpace(r.URL.Query().Get("authenticatorAttachment"))
	if attachment == "platform" || attachment == "cross-platform" {
		opts = append(opts, webauthn.WithAuthenticatorSelection(protocol.AuthenticatorSelection{
			AuthenticatorAttachment: protocol.AuthenticatorAttachment(attachment),
			ResidentKey:             protocol.ResidentKeyRequirementPreferred,
			UserVerification:        protocol.VerificationPreferred,
		}))
	}

	creation, sessionData, err := h.WebAuthn.BeginRegistration(waUser, opts...)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := h.storeWebAuthnChallenge(ctx, w, "reg", sessionData); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	// Better Auth's @better-auth/passkey client expects the inner PublicKeyCredentialCreationOptionsJSON directly.
	middleware.WriteJSON(w, http.StatusOK, creation.Response)
}

func (h *Handler) handlePasskeyVerifyRegistration(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sess, err := h.Authenticator.LoadSession(ctx, r)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if sess == nil {
		writeAuthError(w, http.StatusUnauthorized, "UNAUTHORIZED", "Unauthorized")
		return
	}

	sessionData, err := h.consumeWebAuthnChallenge(ctx, w, r, "reg")
	if err != nil {
		writeAuthError(w, http.StatusBadRequest, "CHALLENGE_NOT_FOUND", "Passkey challenge not found or expired")
		return
	}

	rawBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		writeAuthError(w, http.StatusBadRequest, "INVALID_REQUEST", "Invalid request")
		return
	}
	var envelope struct {
		Response json.RawMessage `json:"response"`
		Name     *string         `json:"name"`
	}
	respBytes := rawBody
	if err := json.Unmarshal(rawBody, &envelope); err == nil && len(envelope.Response) > 0 {
		respBytes = envelope.Response
	}

	parsed, err := protocol.ParseCredentialCreationResponseBytes(respBytes)
	if err != nil {
		writeAuthError(w, http.StatusBadRequest, "FAILED_TO_VERIFY_REGISTRATION", "Failed to parse passkey registration")
		return
	}

	creds, err := h.loadUserCredentials(ctx, sess.UserID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	waUser := &webauthnUser{
		id:          sess.UserID,
		email:       sess.User.Email,
		name:        sess.User.Name,
		credentials: creds,
	}

	credential, err := h.WebAuthn.CreateCredential(waUser, *sessionData, parsed)
	if err != nil {
		writeAuthError(w, http.StatusBadRequest, "FAILED_TO_VERIFY_REGISTRATION", "Failed to verify passkey registration")
		return
	}

	passkeyID := db.NewUUIDv7()
	credIDB64 := base64.RawURLEncoding.EncodeToString(credential.ID)
	pubKeyB64 := base64.StdEncoding.EncodeToString(credential.PublicKey)

	var transportsPtr *string
	if len(credential.Transport) > 0 {
		parts := make([]string, len(credential.Transport))
		for i, t := range credential.Transport {
			parts[i] = string(t)
		}
		joined := strings.Join(parts, ",")
		transportsPtr = &joined
	}
	var aaguidPtr *string
	if len(credential.Authenticator.AAGUID) > 0 {
		aaguid := base64.RawURLEncoding.EncodeToString(credential.Authenticator.AAGUID)
		aaguidPtr = &aaguid
	}
	deviceType := "singleDevice"
	if credential.Flags.BackupEligible {
		deviceType = "multiDevice"
	}
	var namePtr *string
	if envelope.Name != nil && strings.TrimSpace(*envelope.Name) != "" {
		trimmed := strings.TrimSpace(*envelope.Name)
		namePtr = &trimmed
	}

	now := h.now()
	_, err = h.Pool.Exec(ctx, `
		INSERT INTO passkeys (
			id, name, user_id, credential_id, public_key, counter,
			device_type, backed_up, transports, aaguid, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $11)
	`, passkeyID, namePtr, sess.UserID, credIDB64, pubKeyB64, int(credential.Authenticator.SignCount),
		deviceType, credential.Flags.BackupState, transportsPtr, aaguidPtr, now)
	if err != nil {
		writeAuthError(w, http.StatusConflict, "CREDENTIAL_ALREADY_REGISTERED", "Passkey already registered")
		return
	}

	_, auditErr := audit.RecordAudit(ctx, h.Pool, audit.EventInput{
		Action:        "mfa.passkey_registered",
		ResourceType:  "passkey",
		ResourceID:    &passkeyID,
		Result:        audit.ResultSuccess,
		PlatformEvent: true,
		ActorUserID:   &sess.UserID,
		SessionID:     &sess.ID,
		After: &audit.MetaInput{
			Data:  map[string]any{"method": "passkey"},
			Allow: []string{"method"},
		},
	})
	if auditErr != nil {
		h.Logger.Error("passkey registration audit failed", slog.Any("err", auditErr))
	}

	middleware.WriteJSON(w, http.StatusOK, passkeyDTO{
		ID:           passkeyID,
		Name:         namePtr,
		UserID:       sess.UserID,
		CredentialID: credIDB64,
		Counter:      int(credential.Authenticator.SignCount),
		DeviceType:   &deviceType,
		BackedUp:     credential.Flags.BackupState,
		Transports:   transportsPtr,
		AAGUID:       aaguidPtr,
		CreatedAt:    now,
	})
}

func (h *Handler) handlePasskeyGenerateAuthOptions(w http.ResponseWriter, r *http.Request) {
	assertion, sessionData, err := h.WebAuthn.BeginDiscoverableLogin()
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := h.storeWebAuthnChallenge(r.Context(), w, "auth", sessionData); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, assertion.Response)
}

func (h *Handler) handlePasskeyVerifyAuthentication(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sessionData, err := h.consumeWebAuthnChallenge(ctx, w, r, "auth")
	if err != nil {
		writeAuthError(w, http.StatusBadRequest, "CHALLENGE_NOT_FOUND", "Passkey challenge not found or expired")
		return
	}

	rawBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		writeAuthError(w, http.StatusBadRequest, "INVALID_REQUEST", "Invalid request")
		return
	}
	var envelope struct {
		Response json.RawMessage `json:"response"`
	}
	respBytes := rawBody
	if err := json.Unmarshal(rawBody, &envelope); err == nil && len(envelope.Response) > 0 {
		respBytes = envelope.Response
	}

	parsed, err := protocol.ParseCredentialRequestResponseBytes(respBytes)
	if err != nil {
		writeAuthError(w, http.StatusUnauthorized, "AUTHENTICATION_FAILED", "Failed to parse passkey assertion")
		return
	}

	var matchedUser *userRecord
	var matchedCredID string
	handler := func(rawID, userHandle []byte) (webauthn.User, error) {
		credB64 := base64.RawURLEncoding.EncodeToString(rawID)
		var userID string
		err := h.Pool.QueryRow(ctx, `
			SELECT user_id FROM passkeys WHERE credential_id = $1 LIMIT 1
		`, credB64).Scan(&userID)
		if err != nil && len(userHandle) > 0 {
			uid := string(userHandle)
			if db.IsUUID(uid) {
				userID = uid
				err = nil
			}
		}
		if err != nil || userID == "" {
			return nil, errors.New("passkey user not found")
		}
		u, err := h.loadUserByID(ctx, userID)
		if err != nil {
			return nil, err
		}
		creds, err := h.loadUserCredentials(ctx, userID)
		if err != nil {
			return nil, err
		}
		matchedUser = u
		matchedCredID = credB64
		return &webauthnUser{
			id:          u.ID,
			email:       u.Email,
			name:        u.Name,
			credentials: creds,
		}, nil
	}

	cred, err := h.WebAuthn.ValidateDiscoverableLogin(handler, *sessionData, parsed)
	if err != nil || matchedUser == nil {
		writeAuthError(w, http.StatusUnauthorized, "AUTHENTICATION_FAILED", "Passkey authentication failed")
		return
	}

	now := h.now()
	_, _ = h.Pool.Exec(ctx, `
		UPDATE passkeys SET counter = $1, updated_at = $2 WHERE credential_id = $3
	`, int(cred.Authenticator.SignCount), now, matchedCredID)

	sess, err := h.createSession(ctx, h.Pool, matchedUser.ID, nil, r)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	h.setSessionCookies(w, sess.Token, true)

	_, _ = audit.RecordAudit(ctx, h.Pool, audit.EventInput{
		Action:        "auth.sign_in",
		ResourceType:  "session",
		ResourceID:    &sess.ID,
		Result:        audit.ResultSuccess,
		PlatformEvent: true,
		ActorUserID:   &matchedUser.ID,
		SessionID:     &sess.ID,
		IPAddress:     h.requestIPPtr(r),
		UserAgent:     h.requestUAPtr(r),
	})

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"session": sess,
		"user":    matchedUser,
	})
}

func (h *Handler) handlePasskeyList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sess, err := h.Authenticator.LoadSession(ctx, r)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if sess == nil {
		writeAuthError(w, http.StatusUnauthorized, "UNAUTHORIZED", "Unauthorized")
		return
	}

	rows, err := h.Pool.Query(ctx, `
		SELECT id, name, user_id, credential_id, counter, device_type,
		       backed_up, transports, aaguid, created_at
		FROM passkeys
		WHERE user_id = $1
		ORDER BY created_at DESC
	`, sess.UserID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer rows.Close()

	list := make([]passkeyDTO, 0)
	for rows.Next() {
		var p passkeyDTO
		if err := rows.Scan(
			&p.ID, &p.Name, &p.UserID, &p.CredentialID, &p.Counter,
			&p.DeviceType, &p.BackedUp, &p.Transports, &p.AAGUID, &p.CreatedAt,
		); err != nil {
			middleware.WriteError(w, r, err)
			return
		}
		list = append(list, p)
	}
	if err := rows.Err(); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, list)
}

func (h *Handler) handlePasskeyDelete(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sess, err := h.Authenticator.LoadSession(ctx, r)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if sess == nil {
		writeAuthError(w, http.StatusUnauthorized, "UNAUTHORIZED", "Unauthorized")
		return
	}

	var req struct {
		ID string `json:"id"`
	}
	if err := decodeJSONBody(r, &req); err != nil || !db.IsUUID(req.ID) {
		writeAuthError(w, http.StatusBadRequest, "INVALID_REQUEST", "Invalid request")
		return
	}

	tag, err := h.Pool.Exec(ctx, `
		DELETE FROM passkeys WHERE id = $1 AND user_id = $2
	`, req.ID, sess.UserID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 && !errors.Is(err, pgx.ErrNoRows) {
		writeAuthError(w, http.StatusNotFound, "PASSKEY_NOT_FOUND", "Passkey not found")
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]bool{"status": true})
}
