package middleware

import (
	"context"
	"net/http"
	"regexp"
	"strings"

	"github.com/jusso-dev/BlakPath/backend/internal/db"
)

// Canonical header names for tracing requests across web and worker processes.
const (
	RequestIDHeader     = "X-Request-Id"
	CorrelationIDHeader = "X-Correlation-Id"
)

var safeIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

type (
	requestIDKey     struct{}
	correlationIDKey struct{}
)

// SanitiseTraceID validates an inbound request or correlation identifier,
// preventing CRLF header injection and log forging.
func SanitiseTraceID(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !safeIDPattern.MatchString(trimmed) {
		return ""
	}
	return trimmed
}

// GetRequestID returns the active request ID from ctx, or empty string if unset.
func GetRequestID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(requestIDKey{}).(string)
	return v
}

// GetCorrelationID returns the active correlation ID from ctx, or empty string if unset.
func GetCorrelationID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(correlationIDKey{}).(string)
	return v
}

// WithRequestIDs attaches requestID and correlationID to ctx.
func WithRequestIDs(ctx context.Context, requestID, correlationID string) context.Context {
	ctx = context.WithValue(ctx, requestIDKey{}, requestID)
	ctx = context.WithValue(ctx, correlationIDKey{}, correlationID)
	return ctx
}

// SecurityHeaders applies BlakPath's baseline non-CSP security headers to every
// response (matching next.config.ts).
func SecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), interest-cohort=()")
		h.Set("Strict-Transport-Security", "max-age=63072000; includeSubDomains; preload")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("X-Permitted-Cross-Domain-Policies", "none")
		next.ServeHTTP(w, r)
	})
}

// RequestID reads or mints sanitised X-Request-Id and X-Correlation-Id values,
// stores them in the request context, and echoes them on the response.
func RequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqID := SanitiseTraceID(r.Header.Get(RequestIDHeader))
		if reqID == "" {
			reqID = db.NewUUIDv7()
		}
		corrID := SanitiseTraceID(r.Header.Get(CorrelationIDHeader))
		if corrID == "" {
			corrID = db.NewUUIDv7()
		}
		w.Header().Set(RequestIDHeader, reqID)
		w.Header().Set(CorrelationIDHeader, corrID)
		ctx := WithRequestIDs(r.Context(), reqID, corrID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// CorrelationID is an alias for RequestID for routers that register correlation
// middleware explicitly by name.
func CorrelationID(next http.Handler) http.Handler {
	return RequestID(next)
}
