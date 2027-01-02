package crypto

import (
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // RFC 4226 / RFC 6238 TOTP requires HMAC-SHA1 for Better Auth & authenticator compatibility.
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode"
)

const (
	DefaultTOTPPeriod    = 30
	DefaultTOTPDigits    = 6
	DefaultTOTPWindow    = 1
	DefaultTOTPSecretLen = 32
	DefaultBackupCodeLen = 10

	totpSecretAlphabet = "abcdefghijklmnopqrstuvwxyz0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ-_"
)

// HOTP computes an RFC 4226 HOTP code compatible with Better Auth's two-factor
// plugin: the HMAC-SHA1 key is the raw UTF-8 bytes of secret (NOT base32 decoded).
func HOTP(secret string, counter uint64, digits int) string {
	if digits <= 0 {
		digits = DefaultTOTPDigits
	}
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], counter)

	mac := hmac.New(sha1.New, []byte(secret))
	mac.Write(buf[:])
	sum := mac.Sum(nil)

	offset := sum[len(sum)-1] & 0x0f
	bin := (uint32(sum[offset]&0x7f) << 24) |
		(uint32(sum[offset+1]) << 16) |
		(uint32(sum[offset+2]) << 8) |
		uint32(sum[offset+3])

	mod := uint32(1)
	for i := 0; i < digits; i++ {
		mod *= 10
	}
	return fmt.Sprintf("%0*d", digits, bin%mod)
}

// VerifyTOTP checks a 6-digit TOTP code against secret at time now using a
// 30-second period and ±1 step window. Every step in the window is evaluated
// in constant time so misses do not return early.
func VerifyTOTP(secret, code string, now time.Time) bool {
	return VerifyTOTPOptions(secret, code, now, DefaultTOTPPeriod, DefaultTOTPDigits, DefaultTOTPWindow)
}

// VerifyTOTPOptions checks a TOTP code with explicit period, digits, and window.
func VerifyTOTPOptions(secret, code string, now time.Time, period, digits, window int) bool {
	if period <= 0 {
		period = DefaultTOTPPeriod
	}
	if digits <= 0 {
		digits = DefaultTOTPDigits
	}
	if window < 0 {
		window = 0
	}

	normalized := stripWhitespace(code)
	if len(normalized) != digits || !isASCIIDigits(normalized) {
		return false
	}

	unixSec := now.Unix()
	p := int64(period)
	counter := unixSec / p
	if unixSec < 0 && unixSec%p != 0 {
		counter--
	}

	provided := []byte(normalized)
	matched := false
	for step := -window; step <= window; step++ {
		c := counter + int64(step)
		if c < 0 {
			continue
		}
		expected := []byte(HOTP(secret, uint64(c), digits))
		if len(expected) == len(provided) && subtle.ConstantTimeCompare(expected, provided) == 1 {
			matched = true
		}
	}
	return matched
}

// GenerateTOTP generates the current 6-digit TOTP code for secret at time now.
func GenerateTOTP(secret string, now time.Time) string {
	unixSec := now.Unix()
	p := int64(DefaultTOTPPeriod)
	counter := unixSec / p
	if unixSec < 0 && unixSec%p != 0 {
		counter--
	}
	if counter < 0 {
		counter = 0
	}
	return HOTP(secret, uint64(counter), DefaultTOTPDigits)
}

// GenerateTOTPSecret generates a 32-character random secret string matching
// Better Auth's `generateRandomString(32)`.
func GenerateTOTPSecret() (string, error) {
	return randomFromAlphabet(totpSecretAlphabet, DefaultTOTPSecretLen)
}

// BuildTOTPURI constructs an otpauth://totp/ URI whose secret query parameter
// is the unpadded RFC 4648 base32 encoding of the raw UTF-8 bytes of secret,
// matching Better Auth's `createOTP` so standard authenticator apps produce
// identical codes.
func BuildTOTPURI(secret, issuer, accountName string) string {
	b32Secret := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString([]byte(secret))
	label := url.PathEscape(issuer) + ":" + url.PathEscape(accountName)
	q := url.Values{}
	q.Set("secret", b32Secret)
	q.Set("issuer", issuer)
	q.Set("digits", fmt.Sprintf("%d", DefaultTOTPDigits))
	q.Set("period", fmt.Sprintf("%d", DefaultTOTPPeriod))
	return fmt.Sprintf("otpauth://totp/%s?%s", label, q.Encode())
}

// GenerateBackupCodes generates count alphanumeric backup codes of 10 characters each.
func GenerateBackupCodes(count int) ([]string, error) {
	if count <= 0 {
		return nil, errors.New("backup code count must be positive")
	}
	codes := make([]string, count)
	for i := 0; i < count; i++ {
		code, err := randomFromAlphabet(alnumAlphabet, DefaultBackupCodeLen)
		if err != nil {
			return nil, err
		}
		codes[i] = code
	}
	return codes, nil
}

// MatchBackupCode returns the index of provided in codes, or -1 if absent.
// Every code is compared in constant time without early exit on match.
func MatchBackupCode(codes []string, provided string) int {
	candidate := []byte(provided)
	index := -1
	for i, code := range codes {
		current := []byte(code)
		if len(current) == len(candidate) &&
			subtle.ConstantTimeCompare(current, candidate) == 1 &&
			index < 0 {
			index = i
		}
	}
	return index
}

func stripWhitespace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if !unicode.IsSpace(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func isASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
