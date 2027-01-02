package middleware

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/google/uuid"

	"github.com/jusso-dev/BlakPath/backend/internal/config"
)

const (
	CSPReportPath  = "/api/csp-report"
	CSPReportGroup = "csp-endpoint"
)

type cspNonceKey struct{}

// CreateNonce generates a per-request CSP nonce matching
// Buffer.from(crypto.randomUUID()).toString('base64').
func CreateNonce() string {
	return base64.StdEncoding.EncodeToString([]byte(uuid.NewString()))
}

// WithNonce attaches a CSP nonce to ctx.
func WithNonce(ctx context.Context, nonce string) context.Context {
	return context.WithValue(ctx, cspNonceKey{}, nonce)
}

// GetNonce retrieves the per-request CSP nonce from ctx, or empty string if unset.
func GetNonce(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(cspNonceKey{}).(string)
	return v
}

// UploadOrigin computes the S3 quarantine upload origin allowed in connect-src
// (matching uploadOrigin in src/lib/http/content-security-policy.ts).
func UploadOrigin(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	region := cfg.S3Region
	if region == "" {
		region = "ap-southeast-2"
	}
	bucket := cfg.S3BucketQuarantine
	if bucket == "" {
		bucket = "blakpath-quarantine"
	}
	if cfg.S3Endpoint != "" {
		if u, err := url.Parse(cfg.S3Endpoint); err == nil && u.Scheme != "" && u.Host != "" {
			if cfg.S3ForcePathStyle {
				return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
			}
			return fmt.Sprintf("%s://%s.%s", strings.ToLower(u.Scheme), bucket, strings.ToLower(u.Host))
		}
	}
	host := fmt.Sprintf("s3.%s.amazonaws.com", region)
	if cfg.S3ForcePathStyle {
		return "https://" + host
	}
	return fmt.Sprintf("https://%s.%s", bucket, host)
}

// BuildCSP builds the exact per-request Content-Security-Policy header value
// matching src/lib/http/content-security-policy.ts.
func BuildCSP(cfg *config.Config, nonce string) string {
	dev := cfg != nil && cfg.IsDevelopment()
	upgradeInsecure := false
	if cfg != nil {
		if origin, err := cfg.AppOrigin(); err == nil && strings.HasPrefix(origin, "https://") {
			upgradeInsecure = true
		}
	}

	scriptParts := []string{
		"script-src 'self'",
		fmt.Sprintf("'nonce-%s'", nonce),
		"'strict-dynamic'",
	}
	if dev {
		scriptParts = append(scriptParts, "'unsafe-eval'")
	}

	styleSrc := fmt.Sprintf("style-src 'self' 'nonce-%s'", nonce)
	if dev {
		styleSrc = "style-src 'self' 'unsafe-inline'"
	}

	connectParts := []string{"connect-src 'self'"}
	if up := UploadOrigin(cfg); up != "" {
		connectParts = append(connectParts, up)
	}

	directives := []string{
		"default-src 'self'",
		strings.Join(scriptParts, " "),
		styleSrc,
		"style-src-attr 'unsafe-inline'",
		"img-src 'self' blob: data:",
		"font-src 'self'",
		strings.Join(connectParts, " "),
		"object-src 'none'",
		"base-uri 'none'",
		"frame-ancestors 'none'",
		"form-action 'self'",
	}
	if upgradeInsecure {
		directives = append(directives, "upgrade-insecure-requests")
	}
	directives = append(directives,
		"report-uri "+CSPReportPath,
		"report-to "+CSPReportGroup,
	)

	return strings.Join(directives, "; ")
}

// CSP generates a per-request nonce, sets Content-Security-Policy and
// Reporting-Endpoints on the response, and stores the nonce in request context.
func CSP(cfg *config.Config) func(http.Handler) http.Handler {
	reporting := fmt.Sprintf(`%s="%s"`, CSPReportGroup, CSPReportPath)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			nonce := CreateNonce()
			policy := BuildCSP(cfg, nonce)
			w.Header().Set("Content-Security-Policy", policy)
			w.Header().Set("Reporting-Endpoints", reporting)
			ctx := WithNonce(r.Context(), nonce)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}
