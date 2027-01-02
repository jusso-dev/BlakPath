package crypto

import (
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestTOTPBetterAuthVector(t *testing.T) {
	// Cross-checked against Node src/lib/auth/totp.ts (raw UTF-8 secret bytes).
	const (
		secret   = "test-better-auth-secret-32chars!"
		counter  = uint64(57000000)
		wantCode = "021969"
	)

	if got := HOTP(secret, counter, 6); got != wantCode {
		t.Fatalf("HOTP = %q, want %q", got, wantCode)
	}

	at := time.Unix(int64(counter)*30+15, 0)
	if got := GenerateTOTP(secret, at); got != wantCode {
		t.Fatalf("GenerateTOTP = %q, want %q", got, wantCode)
	}

	// Exact step and formatted with spaces
	if !VerifyTOTP(secret, wantCode, at) {
		t.Fatal("VerifyTOTP rejected valid code at exact step")
	}
	if !VerifyTOTP(secret, " 021 969 ", at) {
		t.Fatal("VerifyTOTP rejected whitespace-formatted valid code")
	}

	// ±1 step window accepted
	if !VerifyTOTP(secret, wantCode, at.Add(30*time.Second)) {
		t.Fatal("VerifyTOTP rejected code from -1 step")
	}
	if !VerifyTOTP(secret, wantCode, at.Add(-30*time.Second)) {
		t.Fatal("VerifyTOTP rejected code from +1 step")
	}

	// ±2 step window rejected
	if VerifyTOTP(secret, wantCode, at.Add(60*time.Second)) {
		t.Fatal("VerifyTOTP accepted code outside +1 window")
	}
	if VerifyTOTP(secret, wantCode, at.Add(-60*time.Second)) {
		t.Fatal("VerifyTOTP accepted code outside -1 window")
	}

	// Bad inputs rejected
	for _, bad := range []string{"", "12345", "1234567", "abcdef", "000000"} {
		if VerifyTOTP(secret, bad, at) {
			t.Fatalf("VerifyTOTP accepted invalid code %q", bad)
		}
	}
}

func TestGenerateTOTPSecretAndURI(t *testing.T) {
	sec, err := GenerateTOTPSecret()
	if err != nil {
		t.Fatalf("GenerateTOTPSecret: %v", err)
	}
	if len(sec) != 32 {
		t.Fatalf("len(secret) = %d, want 32", len(sec))
	}
	if !regexp.MustCompile(`^[A-Za-z0-9_-]{32}$`).MatchString(sec) {
		t.Fatalf("unexpected secret chars: %q", sec)
	}

	uri := BuildTOTPURI(sec, "BlakPath", "staff@example.org.au")
	if !strings.HasPrefix(uri, "otpauth://totp/BlakPath:staff@example.org.au?") {
		t.Fatalf("unexpected otpauth URI: %s", uri)
	}
	if !strings.Contains(uri, "digits=6") || !strings.Contains(uri, "period=30") || !strings.Contains(uri, "issuer=BlakPath") {
		t.Fatalf("otpauth URI missing required params: %s", uri)
	}
}

func TestBackupCodes(t *testing.T) {
	codes, err := GenerateBackupCodes(10)
	if err != nil {
		t.Fatalf("GenerateBackupCodes(10): %v", err)
	}
	if len(codes) != 10 {
		t.Fatalf("len(codes) = %d, want 10", len(codes))
	}
	seen := make(map[string]bool)
	re := regexp.MustCompile(`^[A-Za-z0-9]{10}$`)
	for _, c := range codes {
		if !re.MatchString(c) {
			t.Fatalf("invalid backup code format: %q", c)
		}
		if seen[c] {
			t.Fatalf("duplicate backup code: %q", c)
		}
		seen[c] = true
	}

	if idx := MatchBackupCode(codes, codes[0]); idx != 0 {
		t.Fatalf("MatchBackupCode(first) = %d, want 0", idx)
	}
	if idx := MatchBackupCode(codes, codes[7]); idx != 7 {
		t.Fatalf("MatchBackupCode(7) = %d, want 7", idx)
	}
	if idx := MatchBackupCode(codes, "not-a-code"); idx != -1 {
		t.Fatalf("MatchBackupCode(missing) = %d, want -1", idx)
	}
	// Duplicate entry returns first index
	if idx := MatchBackupCode([]string{"a", "b", "b"}, "b"); idx != 1 {
		t.Fatalf("MatchBackupCode(dup) = %d, want 1", idx)
	}
}
