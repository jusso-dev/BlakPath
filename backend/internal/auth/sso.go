package auth

import (
	"context"
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	blakcrypto "github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
)

const (
	ssoFlowCookieSuffix = "sso_flow"
	ssoFlowMaxAgeSec    = 10 * 60
	ssoTransactionTTL   = 10 * time.Minute
	ssoDiscoveryTTL     = 10 * time.Minute
	ssoJWKSTTL          = 10 * time.Minute
	ssoClockSkewSec     = 60
	ssoSignedInPath     = "/dashboard"
	ssoFailurePath      = "/sign-in?error=sso"
)

var (
	ssoProviderRefPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	mfaAMRSet             = map[string]struct{}{
		"mfa":    {},
		"ngcmfa": {},
		"otp":    {},
		"fido":   {},
		"rsa":    {},
		"hwk":    {},
		"sms":    {},
		"tel":    {},
		"pin":    {},
		"pop":    {},
	}
)

type oidcDiscovery struct {
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	JWKSURI               string `json:"jwks_uri"`
	Issuer                string `json:"issuer"`
}

type cachedDiscovery struct {
	at  time.Time
	doc oidcDiscovery
}

type rsaJWK struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	N   string `json:"n"`
	E   string `json:"e"`
}

type cachedJWKS struct {
	at   time.Time
	keys []rsaJWK
}

// SSOTransaction holds the browser-bound OIDC authorization state sealed in AES-256-GCM.
type SSOTransaction struct {
	Org   string `json:"org"`
	Iss   string `json:"iss"`
	State string `json:"state"`
	Nonce string `json:"nonce"`
	CV    string `json:"cv"`
	Exp   int64  `json:"exp"`
}

type ssoBindingCandidate struct {
	ID             string
	OrganisationID string
	ProviderKey    string
	Issuer         string
	ClientID       string
	Domain         string
	Enabled        bool
	DomainVerified bool
}

type ssoDeniedError struct {
	reason string
}

func (e *ssoDeniedError) Error() string { return e.reason }

func ssoTransactionKey(secret string) ([]byte, error) {
	return hkdf.Key(sha256.New, []byte(secret), nil, "blakpath.sso.transaction.v1", 32)
}

// SealSSOTransaction seals an OIDC transaction with AES-256-GCM under SSO_STATE_SECRET.
func SealSSOTransaction(tx SSOTransaction, secret string) (string, error) {
	key, err := ssoTransactionKey(secret)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	iv := make([]byte, 12)
	if _, err := rand.Read(iv); err != nil {
		return "", err
	}
	plain, err := json.Marshal(tx)
	if err != nil {
		return "", err
	}
	sealed := gcm.Seal(nil, iv, plain, nil)
	tagStart := len(sealed) - gcm.Overhead()
	body := sealed[:tagStart]
	tag := sealed[tagStart:]
	return base64.RawURLEncoding.EncodeToString(iv) + "." +
		base64.RawURLEncoding.EncodeToString(body) + "." +
		base64.RawURLEncoding.EncodeToString(tag), nil
}

// OpenSSOTransaction decrypts and validates a sealed OIDC transaction.
func OpenSSOTransaction(sealed, secret string, now time.Time) (*SSOTransaction, error) {
	parts := strings.Split(sealed, ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return nil, errors.New("SSO transaction malformed")
	}
	iv, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil || len(iv) != 12 {
		return nil, errors.New("SSO transaction invalid iv")
	}
	body, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, errors.New("SSO transaction invalid body")
	}
	tag, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(tag) != 16 {
		return nil, errors.New("SSO transaction invalid tag")
	}
	key, err := ssoTransactionKey(secret)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	combined := append(body, tag...)
	plain, err := gcm.Open(nil, iv, combined, nil)
	if err != nil {
		return nil, errors.New("SSO transaction invalid")
	}
	var tx SSOTransaction
	if err := json.Unmarshal(plain, &tx); err != nil {
		return nil, errors.New("SSO transaction invalid JSON")
	}
	if tx.Org == "" || tx.Iss == "" || tx.State == "" || tx.Nonce == "" || tx.CV == "" || tx.Exp < now.UnixMilli() {
		return nil, errors.New("SSO transaction expired or invalid")
	}
	return &tx, nil
}

func (h *Handler) isEntraConfigured() bool {
	return h.Config != nil &&
		h.Config.SSOEntraClientID != "" &&
		h.Config.SSOEntraClientSecret != "" &&
		h.Config.SSOStateSecret != ""
}

func (h *Handler) isSSOProviderRegistered(providerKey string) bool {
	return providerKey == "entra" && h.isEntraConfigured()
}

func extractEmailDomain(addr string) string {
	at := strings.LastIndexByte(addr, '@')
	if at < 1 || at == len(addr)-1 {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(addr[at+1:]))
}

func (h *Handler) loadSSOCandidates(ctx context.Context, whereSQL string, arg any) ([]ssoBindingCandidate, error) {
	rows, err := h.Pool.Query(ctx, `
		SELECT p.id, p.organisation_id, p.provider_key, p.issuer, p.client_id, p.domain, p.enabled,
		       (d.id IS NOT NULL) AS domain_verified
		FROM organisation_sso_providers p
		LEFT JOIN organisation_domains d
		       ON d.organisation_id = p.organisation_id
		      AND d.domain = p.domain
		      AND d.verified = true
		WHERE `+whereSQL+`
		ORDER BY p.created_at ASC
	`, arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ssoBindingCandidate
	for rows.Next() {
		var c ssoBindingCandidate
		if err := rows.Scan(
			&c.ID, &c.OrganisationID, &c.ProviderKey, &c.Issuer,
			&c.ClientID, &c.Domain, &c.Enabled, &c.DomainVerified,
		); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (h *Handler) selectSSOBinding(candidates []ssoBindingCandidate) (usable *ssoBindingCandidate, denied *ssoBindingCandidate, reason string) {
	for i := range candidates {
		c := &candidates[i]
		if c.Enabled && c.DomainVerified && h.isSSOProviderRegistered(c.ProviderKey) {
			return c, nil, ""
		}
	}
	if len(candidates) == 0 {
		return nil, nil, ""
	}
	first := &candidates[0]
	if !first.DomainVerified {
		return nil, first, "DOMAIN_UNVERIFIED"
	}
	if !first.Enabled {
		return nil, first, "BINDING_DISABLED"
	}
	return nil, first, "PROVIDER_UNAVAILABLE"
}

func (h *Handler) recordSSOSignInAudit(
	ctx context.Context,
	orgID, providerKey, result, denialReason string,
	userID, sessionID *string,
	r *http.Request,
) {
	code := "sso.sign_in"
	if denialReason != "" {
		code = "sso." + strings.ToLower(denialReason)
	}
	ref := ""
	if ssoProviderRefPattern.MatchString(providerKey) {
		ref = providerKey
	}
	reasonStr, err := audit.AuditReason(code, ref)
	var reasonPtr *string
	if err == nil && reasonStr != "" {
		reasonPtr = &reasonStr
	}

	_, auditErr := audit.RecordAudit(ctx, h.Pool, audit.EventInput{
		Action:         "auth.sign_in",
		ResourceType:   "session",
		ResourceID:     sessionID,
		Result:         result,
		Reason:         reasonPtr,
		OrganisationID: &orgID,
		ActorUserID:    userID,
		SessionID:      sessionID,
		IPAddress:      h.requestIPPtr(r),
		UserAgent:      h.requestUAPtr(r),
		After: &audit.MetaInput{
			Data:  map[string]any{"providerKey": providerKey},
			Allow: []string{"providerKey"},
		},
	})
	if auditErr != nil {
		h.Logger.Error("sso sign-in audit failed", slog.Any("err", auditErr))
	}
}

func assertSecureIssuer(issuer string) error {
	u, err := url.Parse(issuer)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return errors.New("SSO issuer invalid")
	}
	host := strings.ToLower(u.Hostname())
	loopback := host == "localhost" || host == "127.0.0.1"
	if u.Scheme != "https" && !(u.Scheme == "http" && loopback) {
		return errors.New("SSO issuer must use HTTPS")
	}
	return nil
}

func (h *Handler) discoverOIDC(ctx context.Context, issuer string) (oidcDiscovery, error) {
	now := h.now()
	h.ssoMu.RLock()
	cached, ok := h.discoveryCache[issuer]
	h.ssoMu.RUnlock()
	if ok && now.Sub(cached.at) < ssoDiscoveryTTL {
		return cached.doc, nil
	}

	if err := assertSecureIssuer(issuer); err != nil {
		return oidcDiscovery{}, err
	}
	base := strings.TrimRight(issuer, "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/.well-known/openid-configuration", nil)
	if err != nil {
		return oidcDiscovery{}, err
	}
	resp, err := h.HTTPClient.Do(req)
	if err != nil {
		return oidcDiscovery{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return oidcDiscovery{}, fmt.Errorf("SSO discovery status %d", resp.StatusCode)
	}
	var doc oidcDiscovery
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&doc); err != nil {
		return oidcDiscovery{}, err
	}
	if doc.AuthorizationEndpoint == "" || doc.TokenEndpoint == "" || doc.JWKSURI == "" {
		return oidcDiscovery{}, errors.New("SSO discovery document incomplete")
	}
	if doc.Issuer != issuer {
		return oidcDiscovery{}, errors.New("SSO discovery issuer mismatch")
	}
	h.ssoMu.Lock()
	h.discoveryCache[issuer] = cachedDiscovery{at: now, doc: doc}
	h.ssoMu.Unlock()
	return doc, nil
}

func (h *Handler) fetchJWKS(ctx context.Context, uri string, refresh bool) ([]rsaJWK, error) {
	now := h.now()
	if !refresh {
		h.ssoMu.RLock()
		cached, ok := h.jwksCache[uri]
		h.ssoMu.RUnlock()
		if ok && now.Sub(cached.at) < ssoJWKSTTL {
			return cached.keys, nil
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, uri, nil)
	if err != nil {
		return nil, err
	}
	resp, err := h.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("SSO JWKS status %d", resp.StatusCode)
	}
	var doc struct {
		Keys []rsaJWK `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&doc); err != nil {
		return nil, err
	}
	if doc.Keys == nil {
		return nil, errors.New("SSO JWKS malformed")
	}
	h.ssoMu.Lock()
	h.jwksCache[uri] = cachedJWKS{at: now, keys: doc.Keys}
	h.ssoMu.Unlock()
	return doc.Keys, nil
}

func rsaPublicKeyFromJWK(k rsaJWK) (*rsa.PublicKey, error) {
	nBytes, err := base64.RawURLEncoding.DecodeString(k.N)
	if err != nil {
		return nil, err
	}
	eBytes, err := base64.RawURLEncoding.DecodeString(k.E)
	if err != nil {
		return nil, err
	}
	var e int
	for _, b := range eBytes {
		e = (e << 8) | int(b)
	}
	if e < 3 {
		return nil, errors.New("invalid RSA exponent")
	}
	return &rsa.PublicKey{
		N: new(big.Int).SetBytes(nBytes),
		E: e,
	}, nil
}

func (h *Handler) verifyIDToken(ctx context.Context, idToken, jwksURI, expectedIssuer, expectedAud, expectedNonce string) (map[string]any, error) {
	parts := strings.Split(idToken, ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return nil, errors.New("SSO id_token malformed")
	}
	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, errors.New("SSO id_token header invalid")
	}
	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := json.Unmarshal(headerBytes, &header); err != nil {
		return nil, errors.New("SSO id_token header JSON invalid")
	}
	if header.Alg != "RS256" {
		return nil, errors.New("SSO id_token algorithm rejected")
	}
	if header.Kid == "" {
		return nil, errors.New("SSO id_token missing kid")
	}

	findKey := func(keys []rsaJWK) *rsaJWK {
		for i := range keys {
			if keys[i].Kty == "RSA" && keys[i].Kid == header.Kid {
				return &keys[i]
			}
		}
		return nil
	}
	keys, err := h.fetchJWKS(ctx, jwksURI, false)
	if err != nil {
		return nil, err
	}
	jwk := findKey(keys)
	if jwk == nil {
		keys, err = h.fetchJWKS(ctx, jwksURI, true)
		if err != nil {
			return nil, err
		}
		jwk = findKey(keys)
	}
	if jwk == nil {
		return nil, errors.New("SSO signing key not found")
	}
	pubKey, err := rsaPublicKeyFromJWK(*jwk)
	if err != nil {
		return nil, err
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, errors.New("SSO signature encoding invalid")
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(pubKey, crypto.SHA256, digest[:], sig); err != nil {
		return nil, errors.New("SSO id_token signature invalid")
	}

	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, errors.New("SSO payload encoding invalid")
	}
	var claims map[string]any
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return nil, errors.New("SSO payload JSON invalid")
	}
	if iss, _ := claims["iss"].(string); iss != expectedIssuer {
		return nil, errors.New("SSO issuer mismatch")
	}

	audOk := false
	multiAud := false
	switch aud := claims["aud"].(type) {
	case string:
		audOk = aud == expectedAud
	case []any:
		multiAud = len(aud) > 1
		for _, item := range aud {
			if s, ok := item.(string); ok && s == expectedAud {
				audOk = true
				break
			}
		}
	}
	if !audOk {
		return nil, errors.New("SSO audience mismatch")
	}
	if multiAud {
		if azp, _ := claims["azp"].(string); azp != expectedAud {
			return nil, errors.New("SSO authorized party mismatch")
		}
	}

	nowSec := h.now().Unix()
	expVal, hasExp := claims["exp"].(float64)
	if !hasExp || int64(expVal)+ssoClockSkewSec < nowSec {
		return nil, errors.New("SSO id_token expired")
	}
	if nbfVal, hasNbf := claims["nbf"].(float64); hasNbf && int64(nbfVal)-ssoClockSkewSec > nowSec {
		return nil, errors.New("SSO id_token not yet valid")
	}
	nonceVal, _ := claims["nonce"].(string)
	if !blakcrypto.ConstantTimeEqual(nonceVal, expectedNonce) {
		return nil, errors.New("SSO nonce mismatch")
	}
	return claims, nil
}

// IDTokenSatisfiesMFA reports whether the OIDC id_token `amr` claim contains a
// recognised second-factor authentication method (missing or pwd-only fails closed).
func IDTokenSatisfiesMFA(claims map[string]any) bool {
	if claims == nil {
		return false
	}
	amrRaw, ok := claims["amr"].([]any)
	if !ok {
		return false
	}
	for _, v := range amrRaw {
		if s, ok := v.(string); ok {
			if _, matched := mfaAMRSet[strings.ToLower(s)]; matched {
				return true
			}
		}
	}
	return false
}

func ssoEmailFromClaims(claims map[string]any) (addr string, verified bool, ok bool) {
	if upn, isStr := claims["preferred_username"].(string); isStr && strings.Contains(upn, "@") {
		return upn, true, true
	}
	if mail, isStr := claims["email"].(string); isStr && strings.Contains(mail, "@") {
		ev, _ := claims["email_verified"].(bool)
		xms, _ := claims["xms_edov"].(bool)
		return mail, ev || xms, true
	}
	return "", false, false
}

func randomB64URL(nBytes int) (string, error) {
	buf := make([]byte, nBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func (h *Handler) handleSSOSignIn(w http.ResponseWriter, r *http.Request) {
	if !h.checkIPRateLimit(w, r, rateLimitSSO) {
		return
	}
	var req struct {
		Email string `json:"email"`
	}
	if err := decodeJSONBody(r, &req); err != nil || len(req.Email) == 0 || len(req.Email) > 320 || !strings.Contains(req.Email, "@") {
		writeAuthError(w, http.StatusBadRequest, "INVALID_REQUEST", "Invalid request")
		return
	}
	domain := extractEmailDomain(req.Email)
	if domain == "" {
		writeAuthError(w, http.StatusForbidden, "SSO_UNAVAILABLE", "Single sign-on is not available for this account.")
		return
	}

	ctx := r.Context()
	candidates, err := h.loadSSOCandidates(ctx, `p.domain = $1`, domain)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	binding, denied, denialReason := h.selectSSOBinding(candidates)
	if denied != nil {
		h.recordSSOSignInAudit(ctx, denied.OrganisationID, denied.ProviderKey, audit.ResultDenied, denialReason, nil, nil, r)
	}
	if binding == nil {
		writeAuthError(w, http.StatusForbidden, "SSO_UNAVAILABLE", "Single sign-on is not available for this account.")
		return
	}
	if binding.ClientID != h.Config.SSOEntraClientID {
		h.recordSSOSignInAudit(ctx, binding.OrganisationID, binding.ProviderKey, audit.ResultDenied, "PROVIDER_UNAVAILABLE", nil, nil, r)
		writeAuthError(w, http.StatusForbidden, "SSO_UNAVAILABLE", "Single sign-on is not available for this account.")
		return
	}

	doc, err := h.discoverOIDC(ctx, binding.Issuer)
	if err != nil {
		h.Logger.Warn("sso discovery failed", slog.Any("err", err))
		writeAuthError(w, http.StatusForbidden, "SSO_UNAVAILABLE", "Single sign-on is not available for this account.")
		return
	}

	state, err := randomB64URL(32)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	nonce, err := randomB64URL(32)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	cv, err := randomB64URL(32)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	tx := SSOTransaction{
		Org:   binding.OrganisationID,
		Iss:   binding.Issuer,
		State: state,
		Nonce: nonce,
		CV:    cv,
		Exp:   h.now().Add(ssoTransactionTTL).UnixMilli(),
	}
	sealed, err := SealSSOTransaction(tx, h.Config.SSOStateSecret)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	callbackURL := h.baseURL() + "/api/auth/sso/callback"
	cvSum := sha256.Sum256([]byte(cv))
	params := url.Values{
		"client_id":             {h.Config.SSOEntraClientID},
		"response_type":         {"code"},
		"redirect_uri":          {callbackURL},
		"response_mode":         {"query"},
		"scope":                 {"openid profile email"},
		"state":                 {state},
		"nonce":                 {nonce},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(cvSum[:])},
		"code_challenge_method": {"S256"},
		"login_hint":            {req.Email},
	}

	h.setAuthCookie(w, ssoFlowCookieSuffix, binding.ID+"."+sealed, ssoFlowMaxAgeSec)
	middleware.WriteJSON(w, http.StatusOK, map[string]string{
		"url": doc.AuthorizationEndpoint + "?" + params.Encode(),
	})
}

func (h *Handler) handleSSOCallback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	appOrigin := h.appOrigin()
	failRedirect := func() {
		http.Redirect(w, r, appOrigin+ssoFailurePath, http.StatusFound)
	}

	// Single-use: expire the flow cookie immediately on every callback.
	rawCookie, err := r.Cookie(h.cookieName(ssoFlowCookieSuffix))
	h.setAuthCookie(w, ssoFlowCookieSuffix, "", -1)
	if err != nil || rawCookie == nil || rawCookie.Value == "" {
		failRedirect()
		return
	}
	dot := strings.IndexByte(rawCookie.Value, '.')
	if dot < 1 {
		failRedirect()
		return
	}
	bindingID := rawCookie.Value[:dot]
	sealedTx := rawCookie.Value[dot+1:]
	if !db.IsUUID(bindingID) {
		failRedirect()
		return
	}

	candidates, err := h.loadSSOCandidates(ctx, `p.id = $1`, bindingID)
	if err != nil {
		failRedirect()
		return
	}
	binding, denied, denialReason := h.selectSSOBinding(candidates)
	if denied != nil {
		h.recordSSOSignInAudit(ctx, denied.OrganisationID, denied.ProviderKey, audit.ResultDenied, denialReason, nil, nil, r)
		failRedirect()
		return
	}
	if binding == nil {
		failRedirect()
		return
	}

	denyAndRedirect := func(reason string) {
		h.recordSSOSignInAudit(ctx, binding.OrganisationID, binding.ProviderKey, audit.ResultDenied, reason, nil, nil, r)
		failRedirect()
	}

	userID, denyErr := h.completeEntraCallback(ctx, r, binding, sealedTx)
	if denyErr != nil {
		var ssoErr *ssoDeniedError
		if errors.As(denyErr, &ssoErr) {
			denyAndRedirect(ssoErr.reason)
			return
		}
		h.Logger.Warn("sso callback error", slog.Any("err", denyErr))
		denyAndRedirect("VERIFICATION_FAILED")
		return
	}

	orgID := binding.OrganisationID
	sess, err := h.createSession(ctx, h.Pool, userID, &orgID, r)
	if err != nil {
		h.Logger.Error("sso create session failed", slog.Any("err", err))
		denyAndRedirect("VERIFICATION_FAILED")
		return
	}
	h.setSessionCookies(w, sess.Token, false)
	h.recordSSOSignInAudit(ctx, binding.OrganisationID, binding.ProviderKey, audit.ResultSuccess, "", &userID, &sess.ID, r)
	http.Redirect(w, r, appOrigin+ssoSignedInPath, http.StatusFound)
}

func (h *Handler) completeEntraCallback(
	ctx context.Context,
	r *http.Request,
	binding *ssoBindingCandidate,
	sealedTx string,
) (string, error) {
	if binding.ClientID != h.Config.SSOEntraClientID {
		return "", &ssoDeniedError{reason: "PROVIDER_UNAVAILABLE"}
	}
	q := r.URL.Query()
	if q.Get("error") != "" {
		return "", &ssoDeniedError{reason: "VERIFICATION_FAILED"}
	}
	code := q.Get("code")
	state := q.Get("state")
	if code == "" || state == "" {
		return "", &ssoDeniedError{reason: "VERIFICATION_FAILED"}
	}

	tx, err := OpenSSOTransaction(sealedTx, h.Config.SSOStateSecret, h.now())
	if err != nil {
		return "", &ssoDeniedError{reason: "VERIFICATION_FAILED"}
	}
	if !blakcrypto.ConstantTimeEqual(state, tx.State) || tx.Org != binding.OrganisationID || tx.Iss != binding.Issuer {
		return "", &ssoDeniedError{reason: "VERIFICATION_FAILED"}
	}

	doc, err := h.discoverOIDC(ctx, tx.Iss)
	if err != nil {
		return "", &ssoDeniedError{reason: "VERIFICATION_FAILED"}
	}

	callbackURL := h.baseURL() + "/api/auth/sso/callback"
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {h.Config.SSOEntraClientID},
		"client_secret": {h.Config.SSOEntraClientSecret},
		"code":          {code},
		"code_verifier": {tx.CV},
		"redirect_uri":  {callbackURL},
	}
	tokenReq, err := http.NewRequestWithContext(ctx, http.MethodPost, doc.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", &ssoDeniedError{reason: "VERIFICATION_FAILED"}
	}
	tokenReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	tokenResp, err := h.HTTPClient.Do(tokenReq)
	if err != nil {
		return "", &ssoDeniedError{reason: "VERIFICATION_FAILED"}
	}
	defer tokenResp.Body.Close()
	if tokenResp.StatusCode < 200 || tokenResp.StatusCode >= 300 {
		return "", &ssoDeniedError{reason: "VERIFICATION_FAILED"}
	}
	// Only id_token is read; IdP access/refresh tokens are never persisted.
	var tokenBody struct {
		IDToken string `json:"id_token"`
	}
	if err := json.NewDecoder(io.LimitReader(tokenResp.Body, 1<<20)).Decode(&tokenBody); err != nil || tokenBody.IDToken == "" {
		return "", &ssoDeniedError{reason: "VERIFICATION_FAILED"}
	}

	claims, err := h.verifyIDToken(ctx, tokenBody.IDToken, doc.JWKSURI, tx.Iss, h.Config.SSOEntraClientID, tx.Nonce)
	if err != nil {
		h.Logger.Warn("sso id_token verification failed", slog.String("err", err.Error()))
		return "", &ssoDeniedError{reason: "VERIFICATION_FAILED"}
	}
	if !IDTokenSatisfiesMFA(claims) {
		return "", &ssoDeniedError{reason: "MFA_REQUIRED"}
	}
	sub, _ := claims["sub"].(string)
	if sub == "" {
		return "", &ssoDeniedError{reason: "VERIFICATION_FAILED"}
	}

	providerID := "sso:" + binding.ID
	var userID string
	linked := false
	err = h.Pool.QueryRow(ctx, `
		SELECT user_id FROM accounts WHERE provider_id = $1 AND account_id = $2 LIMIT 1
	`, providerID, sub).Scan(&userID)
	if err == nil {
		linked = true
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}

	if !linked {
		addr, idpVerified, hasAddr := ssoEmailFromClaims(claims)
		if !hasAddr {
			return "", &ssoDeniedError{reason: "EMAIL_DOMAIN_MISMATCH"}
		}
		normEmail := strings.ToLower(strings.TrimSpace(addr))
		if extractEmailDomain(normEmail) != strings.ToLower(strings.TrimSpace(binding.Domain)) {
			return "", &ssoDeniedError{reason: "EMAIL_DOMAIN_MISMATCH"}
		}
		if !idpVerified {
			return "", &ssoDeniedError{reason: "EMAIL_UNVERIFIED"}
		}
		var userEmailVerified bool
		err = h.Pool.QueryRow(ctx, `
			SELECT id, email_verified FROM users WHERE LOWER(email) = $1 LIMIT 1
		`, normEmail).Scan(&userID, &userEmailVerified)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", &ssoDeniedError{reason: "NO_ACCOUNT"}
		}
		if err != nil {
			return "", err
		}
		if !userEmailVerified {
			return "", &ssoDeniedError{reason: "EMAIL_UNVERIFIED"}
		}
	}

	var activeMember bool
	if err := h.Pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM memberships
			WHERE user_id = $1 AND organisation_id = $2 AND status = 'active'
		)
	`, userID, binding.OrganisationID).Scan(&activeMember); err != nil {
		return "", err
	}
	if !activeMember {
		return "", &ssoDeniedError{reason: "NO_ACTIVE_MEMBERSHIP"}
	}

	if !linked {
		now := h.now()
		// Store ONLY the (provider_id, account_id) link — NEVER access/refresh/id tokens.
		_, err = h.Pool.Exec(ctx, `
			INSERT INTO accounts (
				id, user_id, provider_id, account_id,
				access_token, refresh_token, id_token, created_at, updated_at
			) VALUES ($1, $2, $3, $4, NULL, NULL, NULL, $5, $5)
			ON CONFLICT (provider_id, account_id) DO NOTHING
		`, db.NewUUIDv7(), userID, providerID, sub, now)
		if err != nil {
			return "", err
		}
	}

	return userID, nil
}
