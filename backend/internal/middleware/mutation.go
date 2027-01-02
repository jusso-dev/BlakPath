package middleware

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/jusso-dev/BlakPath/backend/internal/config"
)

// MutationOriginExemptPrefixes lists the exact 8 non-cookie-authenticated API
// prefixes exempt from the Origin + application/json mutation gate.
// Note: only bearer-token /api/scim/v2 routes and the unauthenticated Graph
// webhook receiver /api/calendar/outlook/webhook are exempt; cookie-authenticated
// /api/scim/credentials and /api/calendar/outlook management routes remain
// protected by MutationGuard.
var MutationOriginExemptPrefixes = []string{
	"/api/auth",
	"/api/mcp",
	"/api/v1",
	"/api/scim/v2",
	"/api/email/events",
	"/api/public",
	"/api/csp-report",
	"/api/calendar/outlook/webhook",
}

// IsMutationOriginExempt reports whether pathname matches or sits under one of
// the 8 exempt prefixes.
func IsMutationOriginExempt(pathname string) bool {
	for _, prefix := range MutationOriginExemptPrefixes {
		if pathname == prefix || strings.HasPrefix(pathname, prefix+"/") {
			return true
		}
	}
	return false
}

// IsJSONContentType reports whether header has media type application/json
// (case-insensitive, allowing parameters such as ; charset=utf-8).
func IsJSONContentType(header string) bool {
	if header == "" {
		return false
	}
	mediaType := header
	if idx := strings.IndexByte(header, ';'); idx >= 0 {
		mediaType = header[:idx]
	}
	return strings.ToLower(strings.TrimSpace(mediaType)) == "application/json"
}

func originsMatch(originHeader, appOrigin string) bool {
	if originHeader == "" || originHeader == "null" || appOrigin == "" {
		return false
	}
	u, err := url.Parse(originHeader)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return false
	}
	got := strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
	return got == strings.ToLower(appOrigin)
}

// EvaluateCookieMutation checks Origin and Content-Type for mutating /api/*
// requests. Returns (allowed, reason) where reason is "", "origin", or
// "content-type".
func EvaluateCookieMutation(pathname, method, origin, contentType, appOrigin string) (bool, string) {
	if !strings.HasPrefix(pathname, "/api/") {
		return true, ""
	}
	upper := strings.ToUpper(method)
	if upper == http.MethodGet || upper == http.MethodHead {
		return true, ""
	}
	if IsMutationOriginExempt(pathname) {
		return true, ""
	}
	if !originsMatch(origin, appOrigin) {
		return false, "origin"
	}
	if !IsJSONContentType(contentType) {
		return false, "content-type"
	}
	return true, ""
}

// MutationGuard enforces same-origin Origin header and application/json
// Content-Type on non-GET/HEAD /api/* mutations outside the 8 exempt prefixes,
// returning 403 {"error":"Forbidden"} with Cache-Control: no-store.
func MutationGuard(cfg *config.Config) func(http.Handler) http.Handler {
	appOrigin := ""
	if cfg != nil {
		appOrigin, _ = cfg.AppOrigin()
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			allowed, _ := EvaluateCookieMutation(
				r.URL.Path,
				r.Method,
				r.Header.Get("Origin"),
				r.Header.Get("Content-Type"),
				appOrigin,
			)
			if !allowed {
				w.Header().Set("Cache-Control", "no-store")
				WriteJSON(w, http.StatusForbidden, map[string]string{"error": "Forbidden"})
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
