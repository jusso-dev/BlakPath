package crypto

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
)

// OWASP-aligned Argon2id parameters matching BlakPath's @node-rs/argon2
// configuration (algorithm=2 / argon2id, m=19456, t=2, p=1, outputLen=32).
const (
	Argon2Memory  uint32 = 19456
	Argon2Time    uint32 = 2
	Argon2Threads uint8  = 1
	Argon2KeyLen  uint32 = 32
	Argon2SaltLen        = 16

	// Safety bounds when verifying PHC strings loaded from external storage.
	maxVerifyMemory  uint32 = 512 * 1024 // 512 MiB
	maxVerifyTime    uint32 = 64
	maxVerifyThreads uint8  = 16
	minVerifyKeyLen         = 16
	maxVerifyKeyLen         = 128
	minVerifySaltLen        = 8
	maxVerifySaltLen        = 64
)

var (
	ErrInvalidPasswordHash = errors.New("invalid argon2id PHC hash format")
	ErrUnsupportedVersion  = errors.New("unsupported argon2 version")
)

// HashPassword hashes a plaintext password with Argon2id and returns a standard
// PHC string compatible with @node-rs/argon2:
//
//	$argon2id$v=19$m=19456,t=2,p=1$<raw-std-b64-salt>$<raw-std-b64-hash>
func HashPassword(password string) (string, error) {
	salt := make([]byte, Argon2SaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate argon2 salt: %w", err)
	}

	derived := argon2.IDKey([]byte(password), salt, Argon2Time, Argon2Memory, Argon2Threads, Argon2KeyLen)
	defer clear(derived)

	b64Salt := base64.RawStdEncoding.EncodeToString(salt)
	b64Hash := base64.RawStdEncoding.EncodeToString(derived)

	return fmt.Sprintf(
		"$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version,
		Argon2Memory,
		Argon2Time,
		Argon2Threads,
		b64Salt,
		b64Hash,
	), nil
}

// VerifyPassword verifies a plaintext password against a PHC-encoded Argon2id
// hash (including rows previously hashed by @node-rs/argon2).
func VerifyPassword(password, encodedHash string) (bool, error) {
	// Expected format: $argon2id$v=19$m=...,t=...,p=...$<salt>$<hash>
	parts := strings.Split(encodedHash, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" {
		return false, ErrInvalidPasswordHash
	}

	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || parts[2] != fmt.Sprintf("v=%d", version) {
		return false, ErrInvalidPasswordHash
	}
	if version != argon2.Version {
		return false, ErrUnsupportedVersion
	}

	memory, iterations, threads, err := parseArgon2Params(parts[3])
	if err != nil {
		return false, err
	}

	salt, err := decodePHCBase64(parts[4])
	if err != nil || len(salt) < minVerifySaltLen || len(salt) > maxVerifySaltLen {
		return false, ErrInvalidPasswordHash
	}

	expectedHash, err := decodePHCBase64(parts[5])
	if err != nil || len(expectedHash) < minVerifyKeyLen || len(expectedHash) > maxVerifyKeyLen {
		return false, ErrInvalidPasswordHash
	}

	derived := argon2.IDKey(
		[]byte(password),
		salt,
		iterations,
		memory,
		threads,
		uint32(len(expectedHash)),
	)
	defer clear(derived)

	return subtle.ConstantTimeCompare(derived, expectedHash) == 1, nil
}

func parseArgon2Params(raw string) (memory, iterations uint32, threads uint8, err error) {
	fields := strings.Split(raw, ",")
	if len(fields) != 3 {
		return 0, 0, 0, ErrInvalidPasswordHash
	}

	var seenM, seenT, seenP bool
	for _, f := range fields {
		k, v, ok := strings.Cut(f, "=")
		if !ok {
			return 0, 0, 0, ErrInvalidPasswordHash
		}
		n, parseErr := strconv.ParseUint(v, 10, 32)
		if parseErr != nil || n == 0 {
			return 0, 0, 0, ErrInvalidPasswordHash
		}
		switch k {
		case "m":
			if seenM || uint32(n) > maxVerifyMemory {
				return 0, 0, 0, ErrInvalidPasswordHash
			}
			memory = uint32(n)
			seenM = true
		case "t":
			if seenT || uint32(n) > maxVerifyTime {
				return 0, 0, 0, ErrInvalidPasswordHash
			}
			iterations = uint32(n)
			seenT = true
		case "p":
			if seenP || n > uint64(maxVerifyThreads) {
				return 0, 0, 0, ErrInvalidPasswordHash
			}
			threads = uint8(n)
			seenP = true
		default:
			return 0, 0, 0, ErrInvalidPasswordHash
		}
	}

	if !seenM || !seenT || !seenP {
		return 0, 0, 0, ErrInvalidPasswordHash
	}
	return memory, iterations, threads, nil
}

// decodePHCBase64 decodes standard base64 without padding (standard PHC),
// falling back to padded standard base64 if trailing '=' characters are present.
func decodePHCBase64(s string) ([]byte, error) {
	if strings.ContainsRune(s, '=') {
		return base64.StdEncoding.DecodeString(s)
	}
	return base64.RawStdEncoding.DecodeString(s)
}
