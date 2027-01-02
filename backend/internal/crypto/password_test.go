package crypto

import (
	"errors"
	"strings"
	"testing"
)

func TestHashAndVerifyPassword(t *testing.T) {
	pw := "Correct-Horse-Battery-Staple-2026!"
	hash1, err := HashPassword(pw)
	if err != nil {
		t.Fatalf("HashPassword failed: %v", err)
	}
	hash2, err := HashPassword(pw)
	if err != nil {
		t.Fatalf("HashPassword second call failed: %v", err)
	}
	if hash1 == hash2 {
		t.Fatal("expected distinct salts to produce distinct hashes")
	}
	if !strings.HasPrefix(hash1, "$argon2id$v=19$m=19456,t=2,p=1$") {
		t.Fatalf("unexpected PHC prefix: %s", hash1)
	}

	ok, err := VerifyPassword(pw, hash1)
	if err != nil || !ok {
		t.Fatalf("VerifyPassword(correct) = (%v, %v), want (true, nil)", ok, err)
	}

	ok, err = VerifyPassword("wrong-password", hash1)
	if err != nil || ok {
		t.Fatalf("VerifyPassword(wrong) = (%v, %v), want (false, nil)", ok, err)
	}
}

func TestVerifyPasswordNodeRSArgon2Vector(t *testing.T) {
	// Real PHC hash produced by @node-rs/argon2 with {algorithm:2, memoryCost:19456, timeCost:2, parallelism:1, outputLen:32}.
	const (
		password = "Correct-Horse-Battery-Staple-2026!"
		nodeHash = "$argon2id$v=19$m=19456,t=2,p=1$vOQuH6SNpeeeKzCjJAkEKQ$W2A4/LsXqwFiiujv6PPWcZkrI0pg3wF1j1DCKP0S9rk"
	)

	ok, err := VerifyPassword(password, nodeHash)
	if err != nil || !ok {
		t.Fatalf("VerifyPassword against @node-rs/argon2 vector = (%v, %v), want (true, nil)", ok, err)
	}

	ok, err = VerifyPassword(password+"x", nodeHash)
	if err != nil || ok {
		t.Fatalf("VerifyPassword with wrong password = (%v, %v), want (false, nil)", ok, err)
	}
}

func TestVerifyPasswordMalformedHashes(t *testing.T) {
	cases := []struct {
		name    string
		encoded string
		wantErr error
	}{
		{"empty", "", ErrInvalidPasswordHash},
		{"wrong_alg", "$argon2i$v=19$m=19456,t=2,p=1$vOQuH6SNpeeeKzCjJAkEKQ$W2A4/LsXqwFiiujv6PPWcZkrI0pg3wF1j1DCKP0S9rk", ErrInvalidPasswordHash},
		{"bad_version", "$argon2id$v=18$m=19456,t=2,p=1$vOQuH6SNpeeeKzCjJAkEKQ$W2A4/LsXqwFiiujv6PPWcZkrI0pg3wF1j1DCKP0S9rk", ErrUnsupportedVersion},
		{"bad_params", "$argon2id$v=19$m=0,t=2,p=1$vOQuH6SNpeeeKzCjJAkEKQ$W2A4/LsXqwFiiujv6PPWcZkrI0pg3wF1j1DCKP0S9rk", ErrInvalidPasswordHash},
		{"missing_part", "$argon2id$v=19$m=19456,t=2,p=1$vOQuH6SNpeeeKzCjJAkEKQ", ErrInvalidPasswordHash},
		{"excessive_memory", "$argon2id$v=19$m=9999999,t=2,p=1$vOQuH6SNpeeeKzCjJAkEKQ$W2A4/LsXqwFiiujv6PPWcZkrI0pg3wF1j1DCKP0S9rk", ErrInvalidPasswordHash},
		{"short_salt", "$argon2id$v=19$m=19456,t=2,p=1$AAAA$W2A4/LsXqwFiiujv6PPWcZkrI0pg3wF1j1DCKP0S9rk", ErrInvalidPasswordHash},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ok, err := VerifyPassword("anything", tc.encoded)
			if ok || !errors.Is(err, tc.wantErr) {
				t.Fatalf("VerifyPassword(%q) = (%v, %v), want (false, %v)", tc.encoded, ok, err, tc.wantErr)
			}
		})
	}
}
