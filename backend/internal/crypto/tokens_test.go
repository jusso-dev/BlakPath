package crypto

import (
	"regexp"
	"strings"
	"testing"
)

func TestHashesAndNanoID(t *testing.T) {
	if got := SHA256Hex("abc"); got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("SHA256Hex mismatch: %s", got)
	}
	if got := HMACSHA256Hex([]byte("key"), []byte("The quick brown fox jumps over the lazy dog")); got != "f7bc83f430538424b13298e6aa6fb143ef4d59a14946175997479dbc2d1a3cd8" {
		t.Fatalf("HMACSHA256Hex mismatch: %s", got)
	}

	id, err := NanoID(36)
	if err != nil {
		t.Fatalf("NanoID(36) error: %v", err)
	}
	if len(id) != 36 {
		t.Fatalf("len(NanoID(36)) = %d, want 36", len(id))
	}
	if !regexp.MustCompile(`^[A-Za-z0-9_-]{36}$`).MatchString(id) {
		t.Fatalf("NanoID contains invalid chars: %q", id)
	}
	if _, err := NanoID(0); err == nil {
		t.Fatal("expected NanoID(0) to fail")
	}
}

func TestTokenGenerators(t *testing.T) {
	apiKey, err := GenerateAPIKey()
	if err != nil {
		t.Fatalf("GenerateAPIKey: %v", err)
	}
	if !strings.HasPrefix(apiKey.Raw, "bp_") || len(apiKey.Raw) != 43 {
		t.Fatalf("unexpected api key shape: %q (len %d)", apiKey.Raw, len(apiKey.Raw))
	}
	if len(apiKey.Prefix) != 9 || apiKey.Prefix != apiKey.Raw[:9] {
		t.Fatalf("unexpected api key prefix: %q", apiKey.Prefix)
	}
	if apiKey.Hash != SHA256Hex(apiKey.Raw) {
		t.Fatal("api key hash does not match SHA256Hex(raw)")
	}
	if !LooksLikeAPIKey(apiKey.Raw) {
		t.Fatal("LooksLikeAPIKey returned false for generated key")
	}
	if !regexp.MustCompile(`^bp_[A-Za-z0-9]{40}$`).MatchString(apiKey.Raw) {
		t.Fatalf("api key body not strictly alnum: %q", apiKey.Raw)
	}

	scim, err := GenerateSCIMToken()
	if err != nil {
		t.Fatalf("GenerateSCIMToken: %v", err)
	}
	if !strings.HasPrefix(scim.Raw, "scim_") || len(scim.Raw) != 5+43 {
		t.Fatalf("unexpected scim token shape: %q (len %d)", scim.Raw, len(scim.Raw))
	}
	if len(scim.Prefix) != 11 || scim.Prefix != scim.Raw[:11] {
		t.Fatalf("unexpected scim prefix: %q", scim.Prefix)
	}
	if scim.Hash != SHA256Hex(scim.Raw) {
		t.Fatal("scim hash does not match SHA256Hex(raw)")
	}
	if !LooksLikeSCIMToken(scim.Raw) {
		t.Fatal("LooksLikeSCIMToken returned false for generated token")
	}

	whSecret, err := GenerateWebhookSecret()
	if err != nil {
		t.Fatalf("GenerateWebhookSecret: %v", err)
	}
	if !regexp.MustCompile(`^[A-Za-z0-9]{48}$`).MatchString(whSecret) {
		t.Fatalf("unexpected webhook secret: %q", whSecret)
	}

	vcode, err := GenerateVerificationCode()
	if err != nil {
		t.Fatalf("GenerateVerificationCode: %v", err)
	}
	if !regexp.MustCompile(`^[A-Za-z0-9]{32}$`).MatchString(vcode) {
		t.Fatalf("unexpected verification code: %q", vcode)
	}
}

func TestWebhookPayloadSigning(t *testing.T) {
	sig := SignWebhookPayload("my-secret", `{"event":"certificate.signed"}`)
	if !strings.HasPrefix(sig, "sha256=") || len(sig) != 7+64 {
		t.Fatalf("unexpected signature format: %q", sig)
	}
	if !VerifyWebhookPayload("my-secret", `{"event":"certificate.signed"}`, sig) {
		t.Fatal("VerifyWebhookPayload failed on valid signature")
	}
	if VerifyWebhookPayload("wrong-secret", `{"event":"certificate.signed"}`, sig) {
		t.Fatal("VerifyWebhookPayload succeeded with wrong secret")
	}
	if VerifyWebhookPayload("my-secret", `{"event":"tampered"}`, sig) {
		t.Fatal("VerifyWebhookPayload succeeded with tampered body")
	}
}

func TestBlindIndexAndTokens(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")

	if got := NormalizeSearchTerm("  Aunty   Mary\t\nNgarrindjeri  "); got != "aunty mary ngarrindjeri" {
		t.Fatalf("NormalizeSearchTerm = %q", got)
	}
	if BlindIndex(key, "  Aunty   Mary ") != BlindIndex(key, "aunty mary") {
		t.Fatal("BlindIndex should normalise case and whitespace identically")
	}

	tokens := BlindIndexTokens(key, "  Mary   Ann   Mary  ")
	// Deduplicated order: ["mary ann mary", "mary", "ann"]
	if len(tokens) != 3 {
		t.Fatalf("expected 3 deduplicated tokens, got %d", len(tokens))
	}
	if tokens[0] != BlindIndex(key, "mary ann mary") ||
		tokens[1] != BlindIndex(key, "mary") ||
		tokens[2] != BlindIndex(key, "ann") {
		t.Fatalf("unexpected token digests: %v", tokens)
	}

	// Single word collapses to 1 token (not duplicated)
	single := BlindIndexTokens(key, "  Ngarrindjeri  ")
	if len(single) != 1 || single[0] != BlindIndex(key, "ngarrindjeri") {
		t.Fatalf("expected 1 token for single word, got %v", single)
	}

	if empty := BlindIndexTokens(key, "   \t\n "); len(empty) != 0 {
		t.Fatalf("expected empty tokens for blank input, got %v", empty)
	}
}

func TestBetterAuthSignedCookie(t *testing.T) {
	// Cross-checked against Node/Better Auth HMAC-SHA256 standard base64 output.
	const (
		raw        = "session-token-123"
		secret     = "super-secret-key"
		nodeSigned = "session-token-123.DVpaFlFy2Ho3gJJ1O3epFJn2jo/xTfBc+Fjl17crn8s="
	)

	signed := SignCookieValue(raw, secret)
	if signed != nodeSigned {
		t.Fatalf("SignCookieValue = %q, want %q", signed, nodeSigned)
	}

	got, ok := VerifyCookieValue(signed, secret)
	if !ok || got != raw {
		t.Fatalf("VerifyCookieValue = (%q, %v), want (%q, true)", got, ok, raw)
	}

	// Dots inside raw value must still verify via LastIndexByte('.').
	dottedSigned := SignCookieValue("a.b.c", secret)
	if got, ok := VerifyCookieValue(dottedSigned, secret); !ok || got != "a.b.c" {
		t.Fatalf("dotted cookie verify failed: (%q, %v)", got, ok)
	}

	// Tampered / malformed cases fail closed.
	for _, bad := range []string{
		"",
		"no-dot",
		".only-sig",
		"session-token-123.short",
		signed[:len(signed)-2] + "A=",
	} {
		if _, ok := VerifyCookieValue(bad, secret); ok {
			t.Fatalf("VerifyCookieValue(%q) unexpectedly succeeded", bad)
		}
	}
	if _, ok := VerifyCookieValue(signed, "other-secret"); ok {
		t.Fatal("VerifyCookieValue succeeded with wrong secret")
	}
}
