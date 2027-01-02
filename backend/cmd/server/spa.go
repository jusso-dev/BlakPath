package main

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/jusso-dev/BlakPath/backend/internal/domains/certificates"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
)

// knownExactRoutes lists every static SPA route in frontend/src/App.tsx.
var knownExactRoutes = map[string]bool{
	"/":                         true,
	"/sign-in":                  true,
	"/sign-in/two-factor":       true,
	"/sign-up":                  true,
	"/forgot-password":          true,
	"/reset-password":           true,
	"/verify-email":             true,
	"/home":                     true,
	"/select-organisation":      true,
	"/mfa/enrol":                true,
	"/account/security":         true,
	"/verify":                   true,
	"/organisations":            true,
	"/privacy":                  true,
	"/terms":                    true,
	"/accessibility":            true,
	"/support":                  true,
	"/key-custody":              true,
	"/portal":                   true,
	"/dashboard":                true,
	"/applications":             true,
	"/board":                    true,
	"/clients":                  true,
	"/meetings":                 true,
	"/forms":                    true,
	"/notifications":            true,
	"/audit":                    true,
	"/audit/review":             true,
	"/consents":                 true,
	"/imports":                  true,
	"/reports":                  true,
	"/representatives":          true,
	"/rights-requests":          true,
	"/settings/api-keys":        true,
	"/settings/break-glass":     true,
	"/settings/certificate":     true,
	"/settings/correspondence":  true,
	"/settings/encryption-keys": true,
	"/settings/organisation":    true,
	"/settings/people":          true,
	"/settings/retention":       true,
	"/settings/security":        true,
	"/settings/sso":             true,
	"/settings/teams":           true,
	"/settings/webhooks":        true,
	"/operator/break-glass":     true,
	"/operator/feature-flags":   true,
}

// isKnownSPARoute returns true when pathname matches one of the 56 BlakPath SPA routes.
// Unknown paths still render index.html (so React Router shows NotFoundPage) with HTTP 404.
func isKnownSPARoute(pathname string) bool {
	p := pathname
	if p != "/" {
		p = strings.TrimRight(p, "/")
	}
	if knownExactRoutes[p] {
		return true
	}
	segs := strings.Split(strings.TrimPrefix(p, "/"), "/")
	switch len(segs) {
	case 2:
		switch segs[0] {
		case "portal", "applications", "meetings", "forms", "form", "c", "join", "verify":
			return segs[1] != ""
		}
	case 3:
		if segs[0] == "organisations" && segs[1] != "" && segs[2] == "apply" {
			return true
		}
	}
	return false
}

// requiresSessionRedirect returns true for protected app routes that should
// redirect anonymous visitors to /sign-in?returnTo=... on initial document load.
func requiresSessionRedirect(pathname string) bool {
	p := strings.TrimRight(pathname, "/")
	if p == "" {
		return false
	}
	prefixes := []string{
		"/dashboard",
		"/applications",
		"/board",
		"/clients",
		"/meetings",
		"/forms",
		"/notifications",
		"/audit",
		"/consents",
		"/imports",
		"/reports",
		"/representatives",
		"/rights-requests",
		"/settings",
		"/portal",
		"/operator",
		"/mfa/enrol",
	}
	for _, prefix := range prefixes {
		if p == prefix || strings.HasPrefix(p, prefix+"/") {
			return true
		}
	}
	return false
}

// injectCSPNonce stamps the fresh per-request CSP nonce onto Vite's emitted
// <script ...> and <link rel="stylesheet" ...> tags so strict CSP passes with zero violations.
func injectCSPNonce(html, nonce string) string {
	if nonce == "" {
		return html
	}
	out := strings.ReplaceAll(html, "__CSP_NONCE__", nonce)
	// Vite strips custom nonce attributes from entry tags during build; inject them cleanly.
	if !strings.Contains(out, `nonce="`+nonce+`"`) {
		out = strings.ReplaceAll(out, "<script ", `<script nonce="`+nonce+`" `)
	}
	out = strings.ReplaceAll(out, `<link rel="stylesheet" `, `<link rel="stylesheet" nonce="`+nonce+`" `)
	return out
}

type certificateVerifier interface {
	VerifyCertificate(ctx context.Context, code, ip, ua string) (*certificates.CertificateLookup, error)
}

type spaHandler struct {
	distDir   string
	indexHTML string
	auth      *middleware.Authenticator
	certs     certificateVerifier
	fileSrv   http.Handler
}

func newSPAHandler(distDir string, auth *middleware.Authenticator, certs certificateVerifier) (*spaHandler, error) {
	absDist, err := filepath.Abs(distDir)
	if err != nil {
		return nil, err
	}
	indexBytes, err := os.ReadFile(filepath.Join(absDist, "index.html"))
	if err != nil {
		return nil, err
	}
	return &spaHandler{
		distDir:   absDist,
		indexHTML: string(indexBytes),
		auth:      auth,
		certs:     certs,
		fileSrv:   http.FileServer(http.Dir(absDist)),
	}, nil
}

func (s *spaHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	reqPath := r.URL.Path
	if strings.HasPrefix(reqPath, "/api/") || reqPath == "/api" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"Not found"}`))
		return
	}

	// Serve built static assets directly (e.g. /assets/*, /favicon.ico).
	if strings.HasPrefix(reqPath, "/assets/") || reqPath == "/favicon.ico" {
		clean := filepath.Clean(strings.TrimPrefix(reqPath, "/"))
		candidate := filepath.Join(s.distDir, clean)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			if strings.HasPrefix(reqPath, "/assets/") {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			}
			s.fileSrv.ServeHTTP(w, r)
			return
		}
		if reqPath == "/favicon.ico" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.NotFound(w, r)
		return
	}

	// Enforce server-side session, operator, and active-organisation redirects on protected document loads.
	if s.auth != nil && requiresSessionRedirect(reqPath) {
		session, err := s.auth.LoadSession(r.Context(), r)
		if err != nil || session == nil {
			dest := reqPath
			if r.URL.RawQuery != "" {
				dest += "?" + r.URL.RawQuery
			}
			http.Redirect(w, r, "/sign-in?returnTo="+url.QueryEscape(dest), http.StatusFound)
			return
		}
		p := strings.TrimRight(reqPath, "/")
		if p == "/operator" || strings.HasPrefix(p, "/operator/") {
			isOp, opErr := s.auth.IsPlatformOperator(r.Context(), session.UserID)
			if opErr != nil || !isOp {
				http.Redirect(w, r, "/", http.StatusFound)
				return
			}
		} else if p != "/mfa/enrol" && (session.ActiveOrganisationID == nil || *session.ActiveOrganisationID == "") {
			http.Redirect(w, r, "/select-organisation", http.StatusFound)
			return
		}
	}

	nonce := middleware.GetNonce(r.Context())
	rendered := injectCSPNonce(s.indexHTML, nonce)

	// Provide server-rendered fallback wording for raw HTTP /verify/{code} probes
	// (browsers immediately mount the full React VerifyCodePage over #root).
	if s.certs != nil && strings.HasPrefix(reqPath, "/verify/") {
		code := strings.TrimPrefix(reqPath, "/verify/")
		if code != "" && !strings.Contains(code, "/") {
			if decoded, decErr := url.PathUnescape(code); decErr == nil {
				code = decoded
			}
			lookup, err := s.certs.VerifyCertificate(r.Context(), code, "", r.UserAgent())
			if err == nil && (lookup == nil || lookup.Status == "not_found") {
				rendered = strings.Replace(
					rendered,
					`<div id="root"></div>`,
					`<div id="root"><p>Certificate not found</p></div>`,
					1,
				)
			}
		}
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if isKnownSPARoute(reqPath) {
		w.WriteHeader(http.StatusOK)
	} else {
		w.WriteHeader(http.StatusNotFound)
	}
	if r.Method == http.MethodGet {
		_, _ = w.Write([]byte(rendered))
	}
}
