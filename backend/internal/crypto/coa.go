package crypto

import (
	"context"
	stdcrypto "crypto"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/aws/aws-sdk-go-v2/service/kms"
	kmstypes "github.com/aws/aws-sdk-go-v2/service/kms/types"
	"golang.org/x/text/unicode/norm"
)

const (
	// CoAAlgorithmECDSASHA256 signs/verifies ASN.1 DER ECDSA over SHA-256.
	CoAAlgorithmECDSASHA256 = "ECDSA_SHA_256"
	// CoAAlgorithmRSASSAPSSSHA256 signs/verifies RSA-PSS over SHA-256 with saltLength=32.
	CoAAlgorithmRSASSAPSSSHA256 = "RSASSA_PSS_SHA_256"
	// LocalDevKeyID is recorded for seals created with COA_SIGNING_LOCAL_KEY_PEM.
	LocalDevKeyID = "local-dev-key"

	rsaPSSSaltLength = 32
)

var (
	kmsSigningKeyARNPattern = regexp.MustCompile(`^arn:aws[a-z-]*:kms:[a-z0-9-]+:\d{12}:key/(?:mrk-[0-9a-f]{32}|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$`)
	isoDatePattern          = regexp.MustCompile(`^(\d{4})-(\d{2})-(\d{2})$`)
	auDatePattern           = regexp.MustCompile(`^(\d{1,2})/(\d{1,2})/(\d{4})$`)
)

// CoAPayloadV1 represents the version-1 canonical certificate payload.
// Field order MUST remain unchanged so previously sealed certificates verify.
type CoAPayloadV1 struct {
	V                int    `json:"v"`
	CertificateID    string `json:"certificateId"`
	OrganisationID   string `json:"organisationId"`
	Reference        string `json:"reference"`
	ApplicationID    string `json:"applicationId"`
	DecisionID       string `json:"decisionId"`
	Outcome          string `json:"outcome"`
	VerificationCode string `json:"verificationCode"`
	SignedAt         string `json:"signedAt"`
}

// CanonicalCoAPayloadV1 serialises a version-1 CoA payload with exact key order
// matching TypeScript `canonicalCoaPayload`.
func CanonicalCoAPayloadV1(input CoAPayloadV1) (string, error) {
	input.V = 1
	return marshalNoEscape(input)
}

// CoAPayloadV2 represents the version-2 canonical certificate payload.
// Field order MUST remain unchanged so sealed certificates verify offline.
type CoAPayloadV2 struct {
	V                int     `json:"v"`
	CertificateID    string  `json:"certificateId"`
	OrganisationID   string  `json:"organisationId"`
	Reference        string  `json:"reference"`
	ApplicationID    string  `json:"applicationId"`
	DecisionID       string  `json:"decisionId"`
	Outcome          string  `json:"outcome"`
	VerificationCode string  `json:"verificationCode"`
	SignedAt         string  `json:"signedAt"`
	HolderNameHash   string  `json:"holderNameHash"`
	HolderDOBHash    *string `json:"holderDobHash"`
	PDFSHA256        string  `json:"pdfSha256"`
}

// CanonicalCoAPayloadV2 serialises a version-2 CoA payload with exact key order
// matching TypeScript `canonicalCoaPayloadV2`.
func CanonicalCoAPayloadV2(input CoAPayloadV2) (string, error) {
	input.V = 2
	return marshalNoEscape(input)
}

// CoAPayloadHash returns the lowercase SHA-256 hex digest of a canonical payload.
func CoAPayloadHash(canonical string) string {
	return SHA256Hex(canonical)
}

// HolderBinding holds the random salt and salted SHA-256 hashes sealed into a
// version-2 certificate payload. Neither name nor date of birth is sealed raw.
type HolderBinding struct {
	Salt     string
	NameHash string
	DOBHash  *string
}

// HolderBindingStatus is the outcome of comparing verifier-typed details with
// sealed holder hashes. It never determines Aboriginality or returns stored PII.
type HolderBindingStatus string

const (
	HolderMatch         HolderBindingStatus = "match"
	HolderMatchNameOnly HolderBindingStatus = "match_name_only"
	HolderNoMatch       HolderBindingStatus = "no_match"
	HolderUnbound       HolderBindingStatus = "unbound"
)

// NormalizeHolderName applies NFKC normalisation, trims whitespace, collapses
// internal whitespace runs to a single ASCII space, and lowercases.
func NormalizeHolderName(name string) string {
	nfkc := norm.NFKC.String(name)
	trimmed := strings.TrimSpace(nfkc)
	if trimmed == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(trimmed))
	inSpace := false
	for _, r := range trimmed {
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
	return strings.ToLower(b.String())
}

// NormalizeHolderDOB accepts ISO `YYYY-MM-DD` or Australian `D/M/YYYY` calendar
// dates and returns the canonical `YYYY-MM-DD` string. Anything else returns
// ("", false).
func NormalizeHolderDOB(value string) (string, bool) {
	trimmed := strings.TrimSpace(value)
	if m := isoDatePattern.FindStringSubmatch(trimmed); len(m) == 4 {
		y, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		return validISODate(y, mo, d)
	}
	if m := auDatePattern.FindStringSubmatch(trimmed); len(m) == 4 {
		d, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		y, _ := strconv.Atoi(m[3])
		return validISODate(y, mo, d)
	}
	return "", false
}

func validISODate(year, month, day int) (string, bool) {
	if month < 1 || month > 12 || day < 1 || day > 31 {
		return "", false
	}
	t := time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
	if t.Year() != year || int(t.Month()) != month || t.Day() != day {
		return "", false
	}
	return fmt.Sprintf("%04d-%02d-%02d", year, month, day), true
}

// DateOfBirthFromIntake extracts and normalises a DOB from organisation intake
// JSON (`dateOfBirth` or `date_of_birth`), if present and valid.
func DateOfBirthFromIntake(intake map[string]any) (string, bool) {
	if intake == nil {
		return "", false
	}
	for _, key := range []string{"dateOfBirth", "date_of_birth"} {
		raw, ok := intake[key].(string)
		if !ok {
			continue
		}
		if normalized, valid := NormalizeHolderDOB(raw); valid {
			return normalized, true
		}
	}
	return "", false
}

func saltedHolderHash(salt, label, value string) string {
	h := sha256.New()
	h.Write([]byte(salt))
	h.Write([]byte("\n" + label + "\n"))
	h.Write([]byte(value))
	return hex.EncodeToString(h.Sum(nil))
}

// HashHolderName computes the salted SHA-256 hex digest of a holder name.
func HashHolderName(salt, name string) string {
	return saltedHolderHash(salt, "name", NormalizeHolderName(name))
}

// HashHolderDOB computes the salted SHA-256 hex digest of a holder DOB.
func HashHolderDOB(salt, dob string) (string, error) {
	normalized, ok := NormalizeHolderDOB(dob)
	if !ok {
		return "", errors.New("holder date of birth is not a calendar date")
	}
	return saltedHolderHash(salt, "dob", normalized), nil
}

// CreateHolderBinding generates a 32-byte random hex salt and computes the
// sealed holder name hash (and optional DOB hash when dateOfBirth is valid).
func CreateHolderBinding(name string, dateOfBirth *string) (HolderBinding, error) {
	normalizedName := NormalizeHolderName(name)
	if normalizedName == "" {
		return HolderBinding{}, errors.New("holder name is empty")
	}
	saltBytes := make([]byte, 32)
	if _, err := rand.Read(saltBytes); err != nil {
		return HolderBinding{}, fmt.Errorf("generate holder salt: %w", err)
	}
	salt := hex.EncodeToString(saltBytes)
	binding := HolderBinding{
		Salt:     salt,
		NameHash: saltedHolderHash(salt, "name", normalizedName),
	}
	if dateOfBirth != nil && *dateOfBirth != "" {
		if normalizedDOB, ok := NormalizeHolderDOB(*dateOfBirth); ok {
			dobHash := saltedHolderHash(salt, "dob", normalizedDOB)
			binding.DOBHash = &dobHash
		}
	}
	return binding, nil
}

// VerifyHolderBinding compares verifier-supplied name (and optional DOB)
// against sealed holder hashes without revealing which field differed:
//   - "unbound": salt or nameHash is missing (e.g. v1 certificate)
//   - "match": name matches, and DOB matches if both supplied and sealed
//   - "match_name_only": name matches, verifier supplied a DOB, but no DOB was sealed
//   - "no_match": details did not match (or supplied DOB is invalid when DOB is sealed)
func VerifyHolderBinding(salt, nameHash string, dobHash *string, inputName string, inputDOB *string) HolderBindingStatus {
	if salt == "" || nameHash == "" {
		return HolderUnbound
	}
	nameOK := ConstantTimeEqual(HashHolderName(salt, inputName), nameHash)

	suppliedDOB := ""
	if inputDOB != nil {
		suppliedDOB = strings.TrimSpace(*inputDOB)
	}
	hasSealedDOB := dobHash != nil && *dobHash != ""

	if suppliedDOB == "" {
		if nameOK {
			return HolderMatch
		}
		return HolderNoMatch
	}
	if !hasSealedDOB {
		if nameOK {
			return HolderMatchNameOnly
		}
		return HolderNoMatch
	}

	normalizedDOB, validDOB := NormalizeHolderDOB(suppliedDOB)
	if !validDOB {
		return HolderNoMatch
	}
	dobOK := ConstantTimeEqual(saltedHolderHash(salt, "dob", normalizedDOB), *dobHash)
	if nameOK && dobOK {
		return HolderMatch
	}
	return HolderNoMatch
}

// IsKMSKeyARN reports whether value is a resolved AWS KMS key ARN (including
// multi-Region `mrk-` keys), never an alias.
func IsKMSKeyARN(value string) bool {
	return kmsSigningKeyARNPattern.MatchString(value)
}

// SPKIFingerprint returns the lowercase SHA-256 hex fingerprint of a base64
// DER SubjectPublicKeyInfo.
func SPKIFingerprint(spkiB64 string) (string, error) {
	der, err := base64.StdEncoding.DecodeString(spkiB64)
	if err != nil {
		return "", fmt.Errorf("decode spki base64: %w", err)
	}
	return SHA256BytesHex(der), nil
}

// CoASigningPublicKey represents the public half of a KMS signing key stored
// in the `signing_keys` table for offline verification.
type CoASigningPublicKey struct {
	KeyID             string
	KeySpec           string
	SPKIB64           string
	FingerprintSHA256 string
}

// CoASignature is the result of signing a canonical CoA payload.
type CoASignature struct {
	SignatureB64 string
	Algorithm    string
	KeyID        string
	PayloadHash  string
	// PublicKey is non-nil for KMS seals (caller persists before sealing).
	PublicKey *CoASigningPublicKey
}

// KMSSignAPI is the subset of the AWS SDK v2 KMS client used for CoA signing.
type KMSSignAPI interface {
	GetPublicKey(ctx context.Context, params *kms.GetPublicKeyInput, optFns ...func(*kms.Options)) (*kms.GetPublicKeyOutput, error)
	Sign(ctx context.Context, params *kms.SignInput, optFns ...func(*kms.Options)) (*kms.SignOutput, error)
}

// CoASignerConfig configures SignCoAPayload.
type CoASignerConfig struct {
	// LocalKeyPEM is a PEM-encoded ECDSA or RSA private key for non-production only.
	LocalKeyPEM string
	// KMSKeyID is a KMS key ID, ARN, or alias for production signing.
	KMSKeyID string
	// Algorithm optionally pins ECDSA_SHA_256 or RSASSA_PSS_SHA_256.
	Algorithm string
	// IsProduction refuses LocalKeyPEM when true.
	IsProduction bool
	// KMSClient is required when signing with KMSKeyID.
	KMSClient KMSSignAPI
}

func parsePrivateKeyPEM(raw string) (stdcrypto.Signer, error) {
	pemStr := raw
	if !strings.Contains(pemStr, "\n") {
		pemStr = strings.ReplaceAll(pemStr, `\n`, "\n")
	}
	block, _ := pem.Decode([]byte(pemStr))
	if block == nil {
		return nil, errors.New("failed to decode private key PEM")
	}
	if key, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		signer, ok := key.(stdcrypto.Signer)
		if !ok {
			return nil, errors.New("unsupported PKCS#8 private key type")
		}
		return signer, nil
	}
	if key, err := x509.ParseECPrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	return nil, errors.New("unsupported private key PEM format")
}

// PublicKeySPKIFromPrivatePEM derives the base64 DER SPKI public key from a
// local private key PEM (useful for tests and local verification).
func PublicKeySPKIFromPrivatePEM(rawPEM string) (string, error) {
	signer, err := parsePrivateKeyPEM(rawPEM)
	if err != nil {
		return "", err
	}
	der, err := x509.MarshalPKIXPublicKey(signer.Public())
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(der), nil
}

func resolveCoAAlgorithm(pub any, requested string) (string, error) {
	if requested != "" {
		if requested != CoAAlgorithmECDSASHA256 && requested != CoAAlgorithmRSASSAPSSSHA256 {
			return "", fmt.Errorf("unsupported CoA signing algorithm: %s", requested)
		}
		return requested, nil
	}
	switch pub.(type) {
	case *rsa.PublicKey:
		return CoAAlgorithmRSASSAPSSSHA256, nil
	case *ecdsa.PublicKey:
		return CoAAlgorithmECDSASHA256, nil
	default:
		return "", errors.New("unsupported public key type for CoA signing")
	}
}

// FetchKMSSigningPublicKey resolves a KMS key ID or alias to its concrete ARN
// and SPKI public key. Never call this on the public verification path.
func FetchKMSSigningPublicKey(ctx context.Context, client KMSSignAPI, keyIDOrAlias string) (*CoASigningPublicKey, error) {
	if client == nil {
		return nil, errors.New("KMS client is required")
	}
	out, err := client.GetPublicKey(ctx, &kms.GetPublicKeyInput{KeyId: &keyIDOrAlias})
	if err != nil {
		return nil, err
	}
	if len(out.PublicKey) == 0 {
		return nil, errors.New("KMS returned no public key")
	}
	if out.KeyId == nil || !IsKMSKeyARN(*out.KeyId) {
		return nil, errors.New("KMS GetPublicKey did not return a key ARN")
	}
	if out.KeyUsage != "" && out.KeyUsage != kmstypes.KeyUsageTypeSignVerify {
		return nil, fmt.Errorf("KMS key %s is not a SIGN_VERIFY key", *out.KeyId)
	}
	spkiB64 := base64.StdEncoding.EncodeToString(out.PublicKey)
	spec := "UNKNOWN"
	if out.KeySpec != "" {
		spec = string(out.KeySpec)
	}
	return &CoASigningPublicKey{
		KeyID:             *out.KeyId,
		KeySpec:           spec,
		SPKIB64:           spkiB64,
		FingerprintSHA256: SHA256BytesHex(out.PublicKey),
	}, nil
}

// SignCoAPayload signs a canonical CoA payload using either a local PEM key
// (non-production only) or AWS KMS. Production refuses LocalKeyPEM.
func SignCoAPayload(ctx context.Context, canonical string, cfg CoASignerConfig) (*CoASignature, error) {
	payloadHash := CoAPayloadHash(canonical)

	if cfg.LocalKeyPEM != "" {
		if cfg.IsProduction {
			return nil, errors.New("COA_SIGNING_LOCAL_KEY_PEM is refused in production — configure KMS")
		}
		signer, err := parsePrivateKeyPEM(cfg.LocalKeyPEM)
		if err != nil {
			return nil, err
		}
		alg, err := resolveCoAAlgorithm(signer.Public(), cfg.Algorithm)
		if err != nil {
			return nil, err
		}
		digest := sha256.Sum256([]byte(canonical))
		var sig []byte
		switch k := signer.(type) {
		case *ecdsa.PrivateKey:
			if alg != CoAAlgorithmECDSASHA256 {
				return nil, fmt.Errorf("ECDSA key incompatible with algorithm %s", alg)
			}
			sig, err = ecdsa.SignASN1(rand.Reader, k, digest[:])
		case *rsa.PrivateKey:
			if alg != CoAAlgorithmRSASSAPSSSHA256 {
				return nil, fmt.Errorf("RSA key incompatible with algorithm %s", alg)
			}
			sig, err = rsa.SignPSS(rand.Reader, k, stdcrypto.SHA256, digest[:], &rsa.PSSOptions{
				SaltLength: rsaPSSSaltLength,
				Hash:       stdcrypto.SHA256,
			})
		default:
			return nil, errors.New("unsupported local signing key type")
		}
		if err != nil {
			return nil, fmt.Errorf("sign CoA payload locally: %w", err)
		}
		return &CoASignature{
			SignatureB64: base64.StdEncoding.EncodeToString(sig),
			Algorithm:    alg,
			KeyID:        LocalDevKeyID,
			PayloadHash:  payloadHash,
			PublicKey:    nil,
		}, nil
	}

	if cfg.KMSKeyID == "" {
		return nil, errors.New("CoA signing is not configured: set COA_SIGNING_KEY_ID (KMS) or, for local development only, COA_SIGNING_LOCAL_KEY_PEM")
	}
	if cfg.KMSClient == nil {
		return nil, errors.New("KMS client is required for KMS CoA signing")
	}

	pubKeyInfo, err := FetchKMSSigningPublicKey(ctx, cfg.KMSClient, cfg.KMSKeyID)
	if err != nil {
		return nil, err
	}
	pubDER, err := base64.StdEncoding.DecodeString(pubKeyInfo.SPKIB64)
	if err != nil {
		return nil, err
	}
	pub, err := x509.ParsePKIXPublicKey(pubDER)
	if err != nil {
		return nil, fmt.Errorf("parse KMS public key SPKI: %w", err)
	}
	alg, err := resolveCoAAlgorithm(pub, cfg.Algorithm)
	if err != nil {
		return nil, err
	}

	signOut, err := cfg.KMSClient.Sign(ctx, &kms.SignInput{
		KeyId:            &pubKeyInfo.KeyID,
		Message:          []byte(canonical),
		MessageType:      kmstypes.MessageTypeRaw,
		SigningAlgorithm: kmstypes.SigningAlgorithmSpec(alg),
	})
	if err != nil {
		return nil, err
	}
	if len(signOut.Signature) == 0 {
		return nil, errors.New("KMS signing returned no signature")
	}
	if signOut.KeyId == nil || !IsKMSKeyARN(*signOut.KeyId) || *signOut.KeyId != pubKeyInfo.KeyID {
		return nil, errors.New("KMS Sign did not report the resolved signing key ARN")
	}
	if !verifyWithPublicKey(pub, alg, canonical, signOut.Signature) {
		return nil, errors.New("KMS signature does not verify against the key public half")
	}

	return &CoASignature{
		SignatureB64: base64.StdEncoding.EncodeToString(signOut.Signature),
		Algorithm:    alg,
		KeyID:        *signOut.KeyId,
		PayloadHash:  payloadHash,
		PublicKey:    pubKeyInfo,
	}, nil
}

// VerifyCoAInput provides the inputs for offline CoA signature verification.
type VerifyCoAInput struct {
	Canonical     string
	SignatureB64  string
	Algorithm     string
	KeyID         string
	PublicKeySPKI string
	// LocalKeyPEM is consulted only when KeyID == LocalDevKeyID and IsProduction is false.
	LocalKeyPEM  string
	IsProduction bool
}

// VerifyCoASignature verifies a CoA digital signature fully offline (never
// calls KMS). Fails closed when key material is missing or malformed.
func VerifyCoASignature(input VerifyCoAInput) bool {
	sig, err := base64.StdEncoding.DecodeString(input.SignatureB64)
	if err != nil || len(sig) == 0 {
		return false
	}

	var pub any
	if input.KeyID == LocalDevKeyID {
		if input.IsProduction || input.LocalKeyPEM == "" {
			return false
		}
		signer, err := parsePrivateKeyPEM(input.LocalKeyPEM)
		if err != nil {
			return false
		}
		pub = signer.Public()
	} else if input.PublicKeySPKI != "" {
		der, err := base64.StdEncoding.DecodeString(input.PublicKeySPKI)
		if err != nil {
			return false
		}
		pub, err = x509.ParsePKIXPublicKey(der)
		if err != nil {
			return false
		}
	} else {
		return false
	}

	return verifyWithPublicKey(pub, input.Algorithm, input.Canonical, sig)
}

// VerifyCoASignatureWithSPKI verifies a signature directly against a base64
// DER SubjectPublicKeyInfo public key.
func VerifyCoASignatureWithSPKI(canonical, signatureB64, algorithm, spkiB64 string) bool {
	return VerifyCoASignature(VerifyCoAInput{
		Canonical:     canonical,
		SignatureB64:  signatureB64,
		Algorithm:     algorithm,
		KeyID:         "spki",
		PublicKeySPKI: spkiB64,
	})
}

func verifyWithPublicKey(pub any, algorithm, canonical string, signature []byte) bool {
	digest := sha256.Sum256([]byte(canonical))
	switch k := pub.(type) {
	case *ecdsa.PublicKey:
		if algorithm != CoAAlgorithmECDSASHA256 {
			return false
		}
		return ecdsa.VerifyASN1(k, digest[:], signature)
	case *rsa.PublicKey:
		if algorithm != CoAAlgorithmRSASSAPSSSHA256 {
			return false
		}
		err := rsa.VerifyPSS(k, stdcrypto.SHA256, digest[:], signature, &rsa.PSSOptions{
			SaltLength: rsaPSSSaltLength,
			Hash:       stdcrypto.SHA256,
		})
		return err == nil
	default:
		return false
	}
}
