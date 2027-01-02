package middleware

import (
	"crypto/sha256"
	"crypto/subtle"
	"net"
	"net/http"
	"strings"

	"github.com/jusso-dev/BlakPath/backend/internal/config"
)

const (
	OriginVerifyHeader = "x-blakpath-origin-verify"
	ClientIPHeader     = "cf-connecting-ip"
	UnknownClientIP    = "unknown"
	maxOriginSecretLen = 256
	maxIPChars         = 64
)

var originProbePaths = map[string]struct{}{
	"/api/health": {},
	"/api/ready":  {},
	"/api/live":   {},
}

func normalizePath(pathname string) string {
	if len(pathname) > 1 && strings.HasSuffix(pathname, "/") {
		return pathname[:len(pathname)-1]
	}
	return pathname
}

// OriginSecretMatches compares provided against expected using constant-time
// comparison over SHA-256 digests so neither length nor bytes leak via timing.
func OriginSecretMatches(provided, expected string) bool {
	if provided == "" || expected == "" {
		return false
	}
	if len(provided) > maxOriginSecretLen || len(expected) > maxOriginSecretLen {
		return false
	}
	pSum := sha256.Sum256([]byte(provided))
	eSum := sha256.Sum256([]byte(expected))
	return subtle.ConstantTimeCompare(pSum[:], eSum[:]) == 1
}

// OriginVerify rejects direct-to-origin requests in production unless they
// carry the configured x-blakpath-origin-verify secret. Health/readiness/live
// probes and non-production environments remain open.
func OriginVerify(cfg *config.Config) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, ok := originProbePaths[normalizePath(r.URL.Path)]; ok {
				next.ServeHTTP(w, r)
				return
			}
			if cfg == nil || !cfg.IsProduction() {
				next.ServeHTTP(w, r)
				return
			}
			if !OriginSecretMatches(r.Header.Get(OriginVerifyHeader), cfg.OriginVerifySecret) {
				WriteJSON(w, http.StatusForbidden, map[string]string{"error": "Forbidden"})
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// ClientIP returns the verified client IP from cf-connecting-ip ONLY when
// x-blakpath-origin-verify matches cfg.OriginVerifySecret. X-Forwarded-For and
// other spoofable headers are never trusted.
func ClientIP(r *http.Request, cfg *config.Config) string {
	if r == nil || cfg == nil {
		return ""
	}
	if !OriginSecretMatches(r.Header.Get(OriginVerifyHeader), cfg.OriginVerifySecret) {
		return ""
	}
	raw := strings.TrimSpace(r.Header.Get(ClientIPHeader))
	if raw == "" || len(raw) > maxIPChars {
		return ""
	}
	if net.ParseIP(raw) == nil {
		return ""
	}
	return raw
}

// ClientIPForLimits returns ClientIP or UnknownClientIP ("unknown") so
// unverified requests share one strict rate-limit bucket instead of bypassing.
func ClientIPForLimits(r *http.Request, cfg *config.Config) string {
	if ip := ClientIP(r, cfg); ip != "" {
		return ip
	}
	return UnknownClientIP
}

// ArrivedThroughEdge reports whether the request carries a non-empty
// Cloudflare edge header (cf-connecting-ip or cf-ray). This is a routing
// signal only, never a trusted client identity.
func ArrivedThroughEdge(r *http.Request) bool {
	if r == nil {
		return false
	}
	for _, name := range []string{"cf-connecting-ip", "cf-ray"} {
		if strings.TrimSpace(r.Header.Get(name)) != "" {
			return true
		}
	}
	return false
}
