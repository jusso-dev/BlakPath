package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jusso-dev/BlakPath/backend/internal/domains/certificates"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
)

func TestIsKnownSPARoute(t *testing.T) {
	known := []string{
		"/",
		"/sign-in",
		"/sign-in/two-factor",
		"/dashboard",
		"/applications",
		"/applications/01a2d547-34bf-796b-bf80-aa1b48297e48",
		"/meetings/01a2d547-34bf-796b-bf80-aa1b48297e48",
		"/forms/01a2d547-34bf-796b-bf80-aa1b48297e48",
		"/form/some-token",
		"/c/some-letter-token",
		"/join/some-invite-token",
		"/verify/CERTCODE",
		"/organisations/dev-org/apply",
		"/portal",
		"/portal/01a2d547-34bf-796b-bf80-aa1b48297e48",
		"/settings/encryption-keys",
		"/operator/break-glass",
		"/operator/feature-flags",
	}
	for _, p := range known {
		if !isKnownSPARoute(p) {
			t.Errorf("expected %q to be a known SPA route", p)
		}
	}

	unknown := []string{
		"/this-page-does-not-exist",
		"/applications/a/b",
		"/organisations/dev-org/other",
		"/settings/nonexistent",
	}
	for _, p := range unknown {
		if isKnownSPARoute(p) {
			t.Errorf("expected %q to NOT be a known SPA route", p)
		}
	}
}

func TestSPAHandlerCSPNonceAnd404(t *testing.T) {
	dir := t.TempDir()
	html := `<!doctype html><html lang="en-AU"><head><script type="module" crossorigin src="/assets/app.js"></script><link rel="stylesheet" crossorigin href="/assets/app.css"></head><body><div id="root"></div></body></html>`
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(html), 0o600); err != nil {
		t.Fatal(err)
	}

	spa, err := newSPAHandler(dir, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Known route -> 200 with injected nonce on both script and stylesheet tags.
	req := httptest.NewRequest(http.MethodGet, "/sign-in", nil)
	req = req.WithContext(middleware.WithNonce(req.Context(), "test-nonce-123"))
	rec := httptest.NewRecorder()
	spa.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for /sign-in, got %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `<script nonce="test-nonce-123" type="module"`) {
		t.Errorf("expected script tag with nonce, got: %s", body)
	}
	if !strings.Contains(body, `<link rel="stylesheet" nonce="test-nonce-123" crossorigin`) {
		t.Errorf("expected stylesheet link with nonce, got: %s", body)
	}

	// Unknown route -> 404 still rendering SPA HTML so React Router shows NotFoundPage.
	req404 := httptest.NewRequest(http.MethodGet, "/this-page-does-not-exist", nil)
	req404 = req404.WithContext(middleware.WithNonce(req404.Context(), "nonce-404"))
	rec404 := httptest.NewRecorder()
	spa.ServeHTTP(rec404, req404)

	if rec404.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown route, got %d", rec404.Code)
	}
	if !strings.Contains(rec404.Body.String(), `<div id="root"></div>`) {
		t.Errorf("expected SPA shell HTML in 404 response")
	}
}

type stubCertVerifier struct {
	status string
}

func (s stubCertVerifier) VerifyCertificate(_ context.Context, _, _, _ string) (*certificates.CertificateLookup, error) {
	return &certificates.CertificateLookup{Status: s.status}, nil
}

func TestSPAHandlerVerifyNotFoundFallback(t *testing.T) {
	dir := t.TempDir()
	html := `<!doctype html><html><body><div id="root"></div></body></html>`
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(html), 0o600); err != nil {
		t.Fatal(err)
	}

	spa, err := newSPAHandler(dir, nil, stubCertVerifier{status: "not_found"})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/verify/does-not-exist", nil)
	rec := httptest.NewRecorder()
	spa.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Certificate not found") {
		t.Errorf("expected Certificate not found fallback, got: %s", rec.Body.String())
	}
}
