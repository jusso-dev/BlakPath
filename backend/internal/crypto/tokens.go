package crypto

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"unicode"
)

const (
	// APIKeyPrefix is prepended to all BlakPath API keys.
	APIKeyPrefix = "bp_"
	// APIKeySecretLen is the length of the random alphanumeric suffix on API keys.
	APIKeySecretLen = 40
	// APIKeyDisplayPrefixLen is len("bp_") + 6 = 9 chars.
	APIKeyDisplayPrefixLen = len(APIKeyPrefix) + 6

	// SCIMTokenPrefix is prepended to all BlakPath SCIM bearer tokens.
	SCIMTokenPrefix = "scim_"
	// SCIMTokenByteLen is the number of random bytes encoded with base64url.
	SCIMTokenByteLen = 32
	// SCIMDisplayPrefixLen is len("scim_") + 6 = 11 chars.
	SCIMDisplayPrefixLen = len(SCIMTokenPrefix) + 6

	// WebhookSecretLen is the length of generated webhook signing secrets.
	WebhookSecretLen = 48
	// VerificationCodeLen is the length of generated CoA verification codes.
	VerificationCodeLen = 32

	// WebhookSignatureHeader is the HTTP header carrying the HMAC-SHA256 digest.
	WebhookSignatureHeader = "x-blakpath-signature"

	alnumAlphabet  = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	nanoidAlphabet = "useandom-26T198340PX75pxJACKVERYMINDBUSHWOLF_GQZbfghjklqvwyzrict"
)

// GeneratedToken bundles a newly minted secret with its non-secret display
// prefix and its deterministic SHA-256 hex digest (the only part persisted).
type GeneratedToken struct {
	Raw    string
	Prefix string
	Hash   string
}

// SHA256Hex returns the lowercase hexadecimal SHA-256 digest of value.
func SHA256Hex(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// SHA256BytesHex returns the lowercase hexadecimal SHA-256 digest of data.
func SHA256BytesHex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// HMACSHA256Hex returns the lowercase hexadecimal HMAC-SHA256 of data under key.
func HMACSHA256Hex(key, data []byte) string {
	mac := hmac.New(sha256.New, key)
	mac.Write(data)
	return hex.EncodeToString(mac.Sum(nil))
}

// ConstantTimeEqual compares two strings in constant time when lengths match.
func ConstantTimeEqual(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// NanoID generates a cryptographically random URL-safe NanoID string of the
// given length (using the standard 64-character NanoID alphabet).
func NanoID(size int) (string, error) {
	if size <= 0 {
		return "", errors.New("nanoid size must be positive")
	}
	buf := make([]byte, size)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate nanoid bytes: %w", err)
	}
	out := make([]byte, size)
	for i, b := range buf {
		out[i] = nanoidAlphabet[b&63]
	}
	return string(out), nil
}

// randomFromAlphabet produces an unbiased cryptographically random string of
// length n from alphabet (max 256 symbols) using rejection sampling.
func randomFromAlphabet(alphabet string, n int) (string, error) {
	if n <= 0 {
		return "", errors.New("length must be positive")
	}
	alphaLen := len(alphabet)
	if alphaLen == 0 || alphaLen > 256 {
		return "", errors.New("invalid alphabet size")
	}
	// Largest multiple of alphaLen <= 256 so every symbol is equally likely.
	limit := 256 - (256 % alphaLen)
	out := make([]byte, 0, n)
	buf := make([]byte, n*2)
	for len(out) < n {
		if _, err := rand.Read(buf); err != nil {
			return "", fmt.Errorf("read random bytes: %w", err)
		}
		for _, b := range buf {
			if int(b) < limit {
				out = append(out, alphabet[int(b)%alphaLen])
				if len(out) == n {
					break
				}
			}
		}
	}
	return string(out), nil
}

// GenerateAPIKey creates a fresh BlakPath API key of shape `bp_<40 alnum>`,
// with a 9-character non-secret display prefix and its SHA-256 hex digest.
func GenerateAPIKey() (GeneratedToken, error) {
	body, err := randomFromAlphabet(alnumAlphabet, APIKeySecretLen)
	if err != nil {
		return GeneratedToken{}, err
	}
	raw := APIKeyPrefix + body
	return GeneratedToken{
		Raw:    raw,
		Prefix: raw[:APIKeyDisplayPrefixLen],
		Hash:   SHA256Hex(raw),
	}, nil
}

// LooksLikeAPIKey reports whether raw has the syntactic shape of a BlakPath API key.
func LooksLikeAPIKey(raw string) bool {
	return strings.HasPrefix(raw, APIKeyPrefix) && len(raw) >= len(APIKeyPrefix)+16
}

// GenerateSCIMToken creates a fresh SCIM bearer token of shape
// `scim_<base64url(32 random bytes)>`, with an 11-character display prefix and
// its SHA-256 hex digest.
func GenerateSCIMToken() (GeneratedToken, error) {
	buf := make([]byte, SCIMTokenByteLen)
	if _, err := rand.Read(buf); err != nil {
		return GeneratedToken{}, fmt.Errorf("generate scim token: %w", err)
	}
	raw := SCIMTokenPrefix + base64.RawURLEncoding.EncodeToString(buf)
	return GeneratedToken{
		Raw:    raw,
		Prefix: raw[:SCIMDisplayPrefixLen],
		Hash:   SHA256Hex(raw),
	}, nil
}

// LooksLikeSCIMToken reports whether raw has the syntactic shape of a SCIM token.
func LooksLikeSCIMToken(raw string) bool {
	return strings.HasPrefix(raw, SCIMTokenPrefix) && len(raw) >= len(SCIMTokenPrefix)+32
}

// GenerateWebhookSecret creates a 48-character alphanumeric signing secret.
func GenerateWebhookSecret() (string, error) {
	return randomFromAlphabet(alnumAlphabet, WebhookSecretLen)
}

// GenerateVerificationCode creates a 32-character alphanumeric certificate
// verification code.
func GenerateVerificationCode() (string, error) {
	return randomFromAlphabet(alnumAlphabet, VerificationCodeLen)
}

// SignWebhookPayload computes the `sha256=<hex>` HMAC-SHA256 signature header
// value over the exact webhook request body.
func SignWebhookPayload(secret, body string) string {
	return "sha256=" + HMACSHA256Hex([]byte(secret), []byte(body))
}

// VerifyWebhookPayload verifies a webhook signature header in constant time.
func VerifyWebhookPayload(secret, body, signature string) bool {
	return ConstantTimeEqual(SignWebhookPayload(secret, body), signature)
}

// NormalizeSearchTerm trims leading/trailing whitespace, lowercases, and
// collapses internal whitespace runs to a single ASCII space — matching
// BlakPath's TypeScript `normalizeSearchTerm`.
func NormalizeSearchTerm(val string) string {
	trimmed := strings.TrimSpace(val)
	if trimmed == "" {
		return ""
	}
	lowered := strings.ToLower(trimmed)
	var b strings.Builder
	b.Grow(len(lowered))
	inSpace := false
	for _, r := range lowered {
		if unicode.IsSpace(r) {
			if !inSpace {
				b.WriteByte(' ')
				inSpace = true
			}
		} else {
			b.WriteRune(r)
			inSpace = false
		}
	}
	return b.String()
}

// BlindIndex computes the keyed HMAC-SHA256 hex digest of a normalised search
// term for exact blind-index lookup.
func BlindIndex(key []byte, val string) string {
	return HMACSHA256Hex(key, []byte(NormalizeSearchTerm(val)))
}

// BlindIndexTokens computes deduplicated HMAC-SHA256 hex digests for the full
// normalised string plus each whitespace-separated word. Returns nil when the
// normalised value is empty.
func BlindIndexTokens(key []byte, val string) []string {
	normalized := NormalizeSearchTerm(val)
	if normalized == "" {
		return nil
	}
	words := strings.Split(normalized, " ")
	seen := make(map[string]struct{}, len(words)+1)
	out := make([]string, 0, len(words)+1)

	add := func(tok string) {
		if _, exists := seen[tok]; exists {
			return
		}
		seen[tok] = struct{}{}
		out = append(out, HMACSHA256Hex(key, []byte(tok)))
	}

	add(normalized)
	for _, w := range words {
		if w != "" {
			add(w)
		}
	}
	return out
}

// SignCookieValue signs raw using Better Auth's signed-cookie format:
//
//	raw + "." + base64Std(HMAC_SHA256(raw, secret))
func SignCookieValue(raw, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(raw))
	sig := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	return raw + "." + sig
}

// VerifyCookieValue verifies a Better Auth signed cookie value in constant time
// and returns the raw value on success.
func VerifyCookieValue(signed, secret string) (string, bool) {
	dot := strings.LastIndexByte(signed, '.')
	if dot < 1 {
		return "", false
	}
	raw := signed[:dot]
	sig := signed[dot+1:]
	// Standard base64 of a 32-byte HMAC-SHA256 is always 44 chars ending with '='.
	if len(sig) != 44 || !strings.HasSuffix(sig, "=") {
		return "", false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(raw))
	expected := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	if !ConstantTimeEqual(sig, expected) {
		return "", false
	}
	return raw, true
}
