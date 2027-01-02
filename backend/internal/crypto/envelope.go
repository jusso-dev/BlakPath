package crypto

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	kmstypes "github.com/aws/aws-sdk-go-v2/service/kms/types"
	"github.com/aws/smithy-go"
)

const (
	// EnvelopeVersion is the current tenant-bound AES-256-GCM envelope format.
	EnvelopeVersion = 2

	envelopeKeyBytes = 32
	envelopeIVBytes  = 12
	envelopeTagBytes = 16
	localWrapVersion = 1
	localHKDFSalt    = "blakpath.local-kms.v1"

	// LocalPlatformARN is the synthetic platform ARN used only by LocalKeyProvider.
	LocalPlatformARN = "arn:aws:kms:ap-southeast-2:000000000000:key/platform-local"
	// DevTenantKeyARN is the synthetic tenant ARN for local development, CI, and seeds.
	DevTenantKeyARN = "arn:aws:kms:ap-southeast-2:000000000000:key/tenant-local"
	// PlatformOrganisationID is the sentinel org id for platform-owned ciphertext.
	PlatformOrganisationID = "platform"
	// BlindIndexPurpose is the KMS encryption context purpose for blind-index keys.
	BlindIndexPurpose = "blind-index"

	// DEKCacheMaxTTL is the hard ceiling (5 minutes) for cached unwrapped DEKs.
	DEKCacheMaxTTL     = 5 * time.Minute
	DEKCacheDefaultUse = 64
	DEKCacheDefaultMax = 500
)

// DevLocalKey is the public, non-secret 32-byte root for local development and
// CI when ENCRYPTION_LOCAL_KEY is unset. Production refuses LocalKeyProvider.
var DevLocalKey = []byte("blakpath-dev-local-envelope-key!")

var keyARNPattern = regexp.MustCompile(`^arn:aws:kms:([a-z0-9-]+):(\d{12}):key/[A-Za-z0-9-]+$`)

// FieldBinding identifies the table, column, and row bound into AES-GCM AAD.
type FieldBinding struct {
	Table  string
	Column string
	RowID  string
}

// EncryptionContext is the KMS encryption context carried by every v2 envelope.
type EncryptionContext struct {
	OrgID   string `json:"org_id"`
	Purpose string `json:"purpose"`
}

// ToMap returns a fresh string map suitable for AWS KMS EncryptionContext.
func (c EncryptionContext) ToMap() map[string]string {
	return map[string]string{
		"org_id":  c.OrgID,
		"purpose": c.Purpose,
	}
}

// EncryptedFieldV1 represents legacy single-master-key ciphertext (read-only for migration).
type EncryptedFieldV1 struct {
	V          int    `json:"v"`
	IV         string `json:"iv"`
	Tag        string `json:"tag"`
	WrappedDEK string `json:"wrappedDek"`
	Ciphertext string `json:"ciphertext"`
}

// EncryptedFieldV2 represents the current tenant-bound envelope ciphertext.
// Struct field order matches TypeScript `serializeEnvelope` verbatim.
type EncryptedFieldV2 struct {
	V          int               `json:"v"`
	Kid        string            `json:"kid"`
	Ctx        EncryptionContext `json:"ctx"`
	IV         string            `json:"iv"`
	Tag        string            `json:"tag"`
	WrappedDEK string            `json:"wrappedDek"`
	Ciphertext string            `json:"ciphertext"`
}

// KMSKeyAccessError indicates AWS KMS refused a key operation (access denied,
// disabled, or invalid state). Callers must fail closed and mark the tenant
// key unavailable.
type KMSKeyAccessError struct {
	KMSError string
}

func (e *KMSKeyAccessError) Error() string {
	return fmt.Sprintf("KMS refused the key (%s)", e.KMSError)
}

// TenantKeyUnavailableError signals fail-closed denial for a tenant whose CMK
// cannot wrap or unwrap data. Callers map HTTPStatus to HTTP 423 or 503.
type TenantKeyUnavailableError struct {
	OrganisationID string
	HTTPStatus     int
}

func (e *TenantKeyUnavailableError) Error() string {
	return "TENANT_KEY_UNAVAILABLE"
}

// AsKMSKeyAccessError extracts a KMSKeyAccessError from err or translates AWS
// SDK v2 KMS access/state exceptions into one.
func AsKMSKeyAccessError(err error) (*KMSKeyAccessError, bool) {
	if err == nil {
		return nil, false
	}
	var accessErr *KMSKeyAccessError
	if errors.As(err, &accessErr) {
		return accessErr, true
	}
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		code := apiErr.ErrorCode()
		for _, candidate := range []string{
			"AccessDeniedException",
			"DisabledException",
			"KMSInvalidStateException",
		} {
			if code == candidate || strings.HasSuffix(code, "#"+candidate) {
				return &KMSKeyAccessError{KMSError: candidate}, true
			}
		}
	}
	return nil, false
}

// ZeroBytes overwrites b with zero bytes.
func ZeroBytes(b []byte) {
	clear(b)
}

// KidFor formats a v2 envelope key identifier as "<arn>#<version>".
func KidFor(keyARN string, keyVersion int) string {
	return fmt.Sprintf("%s#%d", keyARN, keyVersion)
}

// ParseKid parses a v2 envelope kid of the form "<arn>#<version>".
func ParseKid(kid string) (arn string, version int, err error) {
	split := strings.LastIndexByte(kid, '#')
	if split <= 0 || split == len(kid)-1 {
		return "", 0, errors.New("malformed key id")
	}
	v, parseErr := strconv.Atoi(kid[split+1:])
	if parseErr != nil || v < 1 {
		return "", 0, errors.New("malformed key id")
	}
	return kid[:split], v, nil
}

// ParseKeyARN validates a KMS CMK or XKS key ARN and returns its region and account ID.
func ParseKeyARN(arn string) (region, accountID string, err error) {
	m := keyARNPattern.FindStringSubmatch(arn)
	if len(m) != 3 {
		return "", "", errors.New("KMS key ARN is not a valid CMK or external key store key ARN")
	}
	return m[1], m[2], nil
}

// FieldAAD builds the length-prefixed AES-GCM additional authenticated data:
//
//	blakpath-aad-v2|<len>:<table>|<len>:<col>|<len>:<rowID>|<len>:<orgID>
func FieldAAD(table, col, rowID, orgID string) ([]byte, error) {
	parts := [4]string{table, col, rowID, orgID}
	for _, p := range parts {
		if len(p) == 0 {
			return nil, errors.New("field binding is incomplete")
		}
	}
	var b strings.Builder
	b.WriteString("blakpath-aad-v2")
	for _, p := range parts {
		b.WriteByte('|')
		b.WriteString(strconv.Itoa(len(p)))
		b.WriteByte(':')
		b.WriteString(p)
	}
	return []byte(b.String()), nil
}

// CanonicalContext serialises an encryption context map in sorted key=value\n
// form, matching TypeScript `canonicalContext`.
func CanonicalContext(encCtx map[string]string) []byte {
	keys := make([]string, 0, len(encCtx))
	for k := range encCtx {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(encCtx[k])
	}
	return []byte(b.String())
}

// MarshalNoEscape marshals v to compact JSON without HTML-escaping `<`, `>`, `&`,
// matching JavaScript's `JSON.stringify`.
func marshalNoEscape(v any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

// SerializeEnvelope encodes a v2 envelope to JSON with stable key order
// starting with `{"v":2,`.
func SerializeEnvelope(field EncryptedFieldV2) (string, error) {
	return marshalNoEscape(field)
}

// SealRawField encrypts plaintext with a 32-byte DEK and AAD using AES-256-GCM.
func SealRawField(plaintext string, dek, aad []byte) (ivB64, tagB64, ciphertextB64 string, err error) {
	if len(dek) != envelopeKeyBytes {
		return "", "", "", errors.New("data key must be 32 bytes")
	}
	block, err := aes.NewCipher(dek)
	if err != nil {
		return "", "", "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", "", "", err
	}
	iv := make([]byte, envelopeIVBytes)
	if _, err := rand.Read(iv); err != nil {
		return "", "", "", fmt.Errorf("generate iv: %w", err)
	}
	sealed := gcm.Seal(nil, iv, []byte(plaintext), aad)
	ctLen := len(sealed) - envelopeTagBytes
	ct := sealed[:ctLen]
	tag := sealed[ctLen:]

	return base64.StdEncoding.EncodeToString(iv),
		base64.StdEncoding.EncodeToString(tag),
		base64.StdEncoding.EncodeToString(ct),
		nil
}

// OpenRawField decrypts AES-256-GCM ciphertext produced by SealRawField.
func OpenRawField(ivB64, tagB64, ciphertextB64 string, dek, aad []byte) (string, error) {
	if len(dek) != envelopeKeyBytes {
		return "", errors.New("data key must be 32 bytes")
	}
	iv, err := base64.StdEncoding.DecodeString(ivB64)
	if err != nil || len(iv) != envelopeIVBytes {
		return "", errors.New("invalid envelope iv")
	}
	tag, err := base64.StdEncoding.DecodeString(tagB64)
	if err != nil || len(tag) != envelopeTagBytes {
		return "", errors.New("invalid envelope tag")
	}
	ct, err := base64.StdEncoding.DecodeString(ciphertextB64)
	if err != nil {
		return "", errors.New("invalid envelope ciphertext")
	}
	pt, err := aesGCMDecrypt(dek, iv, tag, ct, aad)
	if err != nil {
		return "", err
	}
	return string(pt), nil
}

func aesGCMDecrypt(key, iv, tag, ciphertext, aad []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	combined := make([]byte, len(ciphertext)+len(tag))
	copy(combined, ciphertext)
	copy(combined[len(ciphertext):], tag)
	return gcm.Open(nil, iv, combined, aad)
}

// DecryptFieldV1 decrypts a legacy version-1 envelope using masterKeyB64 (or
// ENCRYPTION_MASTER_KEY from the environment when masterKeyB64 is empty).
// Migration-only: v1 has no AAD and no tenant binding.
func DecryptFieldV1(field EncryptedFieldV1, masterKeyB64 string) (string, error) {
	rawMaster := masterKeyB64
	if rawMaster == "" {
		rawMaster = os.Getenv("ENCRYPTION_MASTER_KEY")
	}
	if rawMaster == "" {
		return "", errors.New("ENCRYPTION_MASTER_KEY is required to read version 1 ciphertext")
	}
	kek, err := base64.StdEncoding.DecodeString(rawMaster)
	if err != nil || len(kek) != envelopeKeyBytes {
		return "", errors.New("ENCRYPTION_MASTER_KEY must decode to exactly 32 bytes")
	}
	defer clear(kek)

	wrapped, err := base64.StdEncoding.DecodeString(field.WrappedDEK)
	if err != nil || len(wrapped) < envelopeIVBytes+envelopeTagBytes {
		return "", errors.New("malformed wrapped DEK")
	}
	dek, err := aesGCMDecrypt(
		kek,
		wrapped[:envelopeIVBytes],
		wrapped[envelopeIVBytes:envelopeIVBytes+envelopeTagBytes],
		wrapped[envelopeIVBytes+envelopeTagBytes:],
		nil,
	)
	if err != nil {
		return "", fmt.Errorf("unwrap v1 DEK: %w", err)
	}
	defer clear(dek)
	if len(dek) != envelopeKeyBytes {
		return "", errors.New("unwrapped DEK has invalid length")
	}

	iv, err := base64.StdEncoding.DecodeString(field.IV)
	if err != nil || len(iv) != envelopeIVBytes {
		return "", errors.New("invalid v1 iv")
	}
	tag, err := base64.StdEncoding.DecodeString(field.Tag)
	if err != nil || len(tag) != envelopeTagBytes {
		return "", errors.New("invalid v1 tag")
	}
	ct, err := base64.StdEncoding.DecodeString(field.Ciphertext)
	if err != nil {
		return "", errors.New("invalid v1 ciphertext")
	}
	pt, err := aesGCMDecrypt(dek, iv, tag, ct, nil)
	if err != nil {
		return "", fmt.Errorf("decrypt v1 ciphertext: %w", err)
	}
	return string(pt), nil
}

// GeneratedDataKey is returned by KeyProvider.GenerateDataKey.
type GeneratedDataKey struct {
	// Plaintext is a 32-byte DEK. The caller must zero it after use.
	Plaintext []byte
	// CiphertextBlob is the opaque wrapped DEK.
	CiphertextBlob []byte
	// KeyID is the key ARN used by the provider.
	KeyID string
}

// KeyProvider wraps and unwraps 256-bit data encryption keys under a tenant CMK.
type KeyProvider interface {
	GenerateDataKey(ctx context.Context, keyARN string, encCtx map[string]string) (*GeneratedDataKey, error)
	DecryptDataKey(ctx context.Context, keyARN string, ciphertextBlob []byte, encCtx map[string]string) ([]byte, error)
	EncryptDataKey(ctx context.Context, keyARN string, plaintextDEK []byte, encCtx map[string]string) ([]byte, error)
}

// LocalKeyProvider is a deterministic, memory-only stand-in for AWS KMS used
// in local development and tests. It derives a per-ARN KEK via HKDF-SHA256
// (`salt="blakpath.local-kms.v1"`, `info=keyARN`) and binds the encryption
// context as AES-256-GCM AAD. Production must never construct this provider.
type LocalKeyProvider struct {
	root    []byte
	mu      sync.RWMutex
	blocked map[string]string // keyARN -> "disabled" | "deleted"
}

// NewLocalKeyProvider creates a LocalKeyProvider from a 32-byte root key.
func NewLocalKeyProvider(root []byte) (*LocalKeyProvider, error) {
	if len(root) != envelopeKeyBytes {
		return nil, errors.New("local key provider root must be 32 bytes")
	}
	copied := make([]byte, envelopeKeyBytes)
	copy(copied, root)
	return &LocalKeyProvider{
		root:    copied,
		blocked: make(map[string]string),
	}, nil
}

// DisableKey simulates KMS DisableKey ("disabled") or pending deletion ("deleted").
func (p *LocalKeyProvider) DisableKey(keyARN, reason string) error {
	if _, _, err := ParseKeyARN(keyARN); err != nil {
		return err
	}
	if reason == "" {
		reason = "disabled"
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.blocked[keyARN] = reason
	return nil
}

// EnableKey restores a previously disabled key ARN.
func (p *LocalKeyProvider) EnableKey(keyARN string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.blocked, keyARN)
}

func (p *LocalKeyProvider) assertUsable(keyARN string) error {
	if _, _, err := ParseKeyARN(keyARN); err != nil {
		return err
	}
	p.mu.RLock()
	reason := p.blocked[keyARN]
	p.mu.RUnlock()
	switch reason {
	case "disabled":
		return &KMSKeyAccessError{KMSError: "DisabledException"}
	case "deleted":
		return &KMSKeyAccessError{KMSError: "KMSInvalidStateException"}
	default:
		return nil
	}
}

func (p *LocalKeyProvider) kekFor(keyARN string) ([]byte, error) {
	return hkdf.Key(sha256.New, p.root, []byte(localHKDFSalt), keyARN, envelopeKeyBytes)
}

func (p *LocalKeyProvider) GenerateDataKey(_ context.Context, keyARN string, encCtx map[string]string) (*GeneratedDataKey, error) {
	if err := p.assertUsable(keyARN); err != nil {
		return nil, err
	}
	dek := make([]byte, envelopeKeyBytes)
	if _, err := rand.Read(dek); err != nil {
		return nil, fmt.Errorf("generate data key: %w", err)
	}
	kek, err := p.kekFor(keyARN)
	if err != nil {
		clear(dek)
		return nil, err
	}
	defer clear(kek)

	blob, err := localWrap(kek, dek, CanonicalContext(encCtx))
	if err != nil {
		clear(dek)
		return nil, err
	}
	return &GeneratedDataKey{
		Plaintext:      dek,
		CiphertextBlob: blob,
		KeyID:          keyARN,
	}, nil
}

func (p *LocalKeyProvider) DecryptDataKey(_ context.Context, keyARN string, ciphertextBlob []byte, encCtx map[string]string) ([]byte, error) {
	if err := p.assertUsable(keyARN); err != nil {
		return nil, err
	}
	kek, err := p.kekFor(keyARN)
	if err != nil {
		return nil, err
	}
	defer clear(kek)
	return localUnwrap(kek, ciphertextBlob, CanonicalContext(encCtx))
}

func (p *LocalKeyProvider) EncryptDataKey(_ context.Context, keyARN string, plaintextDEK []byte, encCtx map[string]string) ([]byte, error) {
	if err := p.assertUsable(keyARN); err != nil {
		return nil, err
	}
	if len(plaintextDEK) != envelopeKeyBytes {
		return nil, errors.New("data key must be 32 bytes")
	}
	kek, err := p.kekFor(keyARN)
	if err != nil {
		return nil, err
	}
	defer clear(kek)
	return localWrap(kek, plaintextDEK, CanonicalContext(encCtx))
}

func localWrap(kek, dek, aad []byte) ([]byte, error) {
	block, err := aes.NewCipher(kek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	iv := make([]byte, envelopeIVBytes)
	if _, err := rand.Read(iv); err != nil {
		return nil, err
	}
	sealed := gcm.Seal(nil, iv, dek, aad)
	ctLen := len(sealed) - envelopeTagBytes
	ct := sealed[:ctLen]
	tag := sealed[ctLen:]

	// Wire layout matches local-provider.ts: [version(1) | iv(12) | tag(16) | ct(...)]
	blob := make([]byte, 0, 1+envelopeIVBytes+envelopeTagBytes+len(ct))
	blob = append(blob, localWrapVersion)
	blob = append(blob, iv...)
	blob = append(blob, tag...)
	blob = append(blob, ct...)
	return blob, nil
}

func localUnwrap(kek, blob, aad []byte) ([]byte, error) {
	if len(blob) < 1+envelopeIVBytes+envelopeTagBytes || blob[0] != localWrapVersion {
		return nil, errors.New("malformed wrapped data key")
	}
	iv := blob[1 : 1+envelopeIVBytes]
	tag := blob[1+envelopeIVBytes : 1+envelopeIVBytes+envelopeTagBytes]
	ct := blob[1+envelopeIVBytes+envelopeTagBytes:]
	return aesGCMDecrypt(kek, iv, tag, ct, aad)
}

// KMSAPI is the subset of the AWS SDK v2 KMS client used by KMSKeyProvider.
type KMSAPI interface {
	GenerateDataKey(ctx context.Context, params *kms.GenerateDataKeyInput, optFns ...func(*kms.Options)) (*kms.GenerateDataKeyOutput, error)
	Decrypt(ctx context.Context, params *kms.DecryptInput, optFns ...func(*kms.Options)) (*kms.DecryptOutput, error)
	Encrypt(ctx context.Context, params *kms.EncryptInput, optFns ...func(*kms.Options)) (*kms.EncryptOutput, error)
	DescribeKey(ctx context.Context, params *kms.DescribeKeyInput, optFns ...func(*kms.Options)) (*kms.DescribeKeyOutput, error)
}

// KMSKeyProvider wraps and unwraps data keys using AWS KMS.
type KMSKeyProvider struct {
	client    KMSAPI
	appRegion string
}

// NewKMSKeyProvider constructs a KMSKeyProvider bound to an AWS KMS client and
// expected region (if appRegion is non-empty, cross-region ARNs are rejected).
func NewKMSKeyProvider(client KMSAPI, appRegion string) *KMSKeyProvider {
	return &KMSKeyProvider{client: client, appRegion: appRegion}
}

func (p *KMSKeyProvider) assertRegion(keyARN string) error {
	region, _, err := ParseKeyARN(keyARN)
	if err != nil {
		return err
	}
	if p.appRegion != "" && region != p.appRegion {
		return fmt.Errorf("KMS key region %s does not match %s", region, p.appRegion)
	}
	return nil
}

func cloneContextMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func (p *KMSKeyProvider) GenerateDataKey(ctx context.Context, keyARN string, encCtx map[string]string) (*GeneratedDataKey, error) {
	if err := p.assertRegion(keyARN); err != nil {
		return nil, err
	}
	out, err := p.client.GenerateDataKey(ctx, &kms.GenerateDataKeyInput{
		KeyId:             &keyARN,
		KeySpec:           kmstypes.DataKeySpecAes256,
		EncryptionContext: cloneContextMap(encCtx),
	})
	if err != nil {
		if access, ok := AsKMSKeyAccessError(err); ok {
			return nil, access
		}
		return nil, err
	}
	if len(out.Plaintext) == 0 || len(out.CiphertextBlob) == 0 {
		return nil, errors.New("KMS GenerateDataKey returned no data key")
	}
	pt := make([]byte, len(out.Plaintext))
	copy(pt, out.Plaintext)
	clear(out.Plaintext)
	blob := make([]byte, len(out.CiphertextBlob))
	copy(blob, out.CiphertextBlob)
	usedKeyID := keyARN
	if out.KeyId != nil && *out.KeyId != "" {
		usedKeyID = *out.KeyId
	}
	return &GeneratedDataKey{
		Plaintext:      pt,
		CiphertextBlob: blob,
		KeyID:          usedKeyID,
	}, nil
}

func (p *KMSKeyProvider) DecryptDataKey(ctx context.Context, keyARN string, ciphertextBlob []byte, encCtx map[string]string) ([]byte, error) {
	if err := p.assertRegion(keyARN); err != nil {
		return nil, err
	}
	out, err := p.client.Decrypt(ctx, &kms.DecryptInput{
		KeyId:             &keyARN,
		CiphertextBlob:    ciphertextBlob,
		EncryptionContext: cloneContextMap(encCtx),
	})
	if err != nil {
		if access, ok := AsKMSKeyAccessError(err); ok {
			return nil, access
		}
		return nil, err
	}
	if len(out.Plaintext) == 0 {
		return nil, errors.New("KMS Decrypt returned no data key")
	}
	pt := make([]byte, len(out.Plaintext))
	copy(pt, out.Plaintext)
	clear(out.Plaintext)
	return pt, nil
}

func (p *KMSKeyProvider) EncryptDataKey(ctx context.Context, keyARN string, plaintextDEK []byte, encCtx map[string]string) ([]byte, error) {
	if err := p.assertRegion(keyARN); err != nil {
		return nil, err
	}
	if len(plaintextDEK) != envelopeKeyBytes {
		return nil, errors.New("data key must be 32 bytes")
	}
	out, err := p.client.Encrypt(ctx, &kms.EncryptInput{
		KeyId:             &keyARN,
		Plaintext:         plaintextDEK,
		EncryptionContext: cloneContextMap(encCtx),
	})
	if err != nil {
		if access, ok := AsKMSKeyAccessError(err); ok {
			return nil, access
		}
		return nil, err
	}
	if len(out.CiphertextBlob) == 0 {
		return nil, errors.New("KMS Encrypt returned no ciphertext")
	}
	blob := make([]byte, len(out.CiphertextBlob))
	copy(blob, out.CiphertextBlob)
	return blob, nil
}

// DescribeKey queries KMS for the key's state and enabled flag.
func (p *KMSKeyProvider) DescribeKey(ctx context.Context, keyARN string) (keyState string, enabled bool, err error) {
	if err := p.assertRegion(keyARN); err != nil {
		return "", false, err
	}
	out, err := p.client.DescribeKey(ctx, &kms.DescribeKeyInput{KeyId: &keyARN})
	if err != nil {
		if access, ok := AsKMSKeyAccessError(err); ok {
			return "", false, access
		}
		return "", false, err
	}
	if out.KeyMetadata == nil || out.KeyMetadata.KeyState == "" {
		return "", false, errors.New("KMS DescribeKey returned no key state")
	}
	state := string(out.KeyMetadata.KeyState)
	return state, out.KeyMetadata.Enabled && state == "Enabled", nil
}

// NewKeyProviderFromEnv selects KMSKeyProvider in production (refusing
// ENCRYPTION_LOCAL_KEY and KMS_ENDPOINT) or LocalKeyProvider in non-production
// when neither KMS_ENDPOINT nor PLATFORM_KMS_KEY_ARN is set.
func NewKeyProviderFromEnv(ctx context.Context, isProd bool) (KeyProvider, error) {
	localKeyEnv := os.Getenv("ENCRYPTION_LOCAL_KEY")
	kmsEndpoint := os.Getenv("KMS_ENDPOINT")
	platformARN := os.Getenv("PLATFORM_KMS_KEY_ARN")
	appRegion := os.Getenv("APP_REGION")
	if appRegion == "" {
		appRegion = "ap-southeast-2"
	}

	if localKeyEnv != "" {
		if isProd {
			return nil, errors.New("ENCRYPTION_LOCAL_KEY is refused in production — configure KMS")
		}
		root, err := base64.StdEncoding.DecodeString(localKeyEnv)
		if err != nil || len(root) != envelopeKeyBytes {
			return nil, errors.New("ENCRYPTION_LOCAL_KEY must decode to exactly 32 bytes")
		}
		defer clear(root)
		return NewLocalKeyProvider(root)
	}

	if isProd {
		if kmsEndpoint != "" {
			return nil, errors.New("KMS_ENDPOINT is refused in production — configure KMS")
		}
		return newAWSKMSProvider(ctx, appRegion, "")
	}

	if kmsEndpoint != "" || platformARN != "" {
		return newAWSKMSProvider(ctx, appRegion, kmsEndpoint)
	}

	return NewLocalKeyProvider(DevLocalKey)
}

func newAWSKMSProvider(ctx context.Context, region, endpoint string) (*KMSKeyProvider, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
	if err != nil {
		return nil, fmt.Errorf("load aws config: %w", err)
	}
	var opts []func(*kms.Options)
	if endpoint != "" {
		ep := endpoint
		opts = append(opts, func(o *kms.Options) {
			o.BaseEndpoint = &ep
		})
	}
	return NewKMSKeyProvider(kms.NewFromConfig(cfg, opts...), region), nil
}

// DEKCacheOptions configures a process-local DEKCache.
type DEKCacheOptions struct {
	TTL        time.Duration
	MaxUses    int
	MaxEntries int
	Now        func() time.Time
	// OnEvict is called with the already-zeroed DEK slice after eviction.
	OnEvict func(zeroed []byte)
}

type dekCacheEntry struct {
	key       string
	dek       []byte
	orgID     string
	expiresAt time.Time
	uses      int
}

// DEKCache is a concurrency-safe, process-local cache of unwrapped data keys.
// Entries are never persisted and are zeroed upon eviction (TTL, max uses,
// capacity overflow, or tenant key revocation).
type DEKCache struct {
	mu         sync.Mutex
	entries    map[string]*dekCacheEntry
	order      []string // FIFO insertion order
	ttl        time.Duration
	maxUses    int
	maxEntries int
	now        func() time.Time
	onEvict    func(zeroed []byte)
}

// NewDEKCache creates a DEKCache enforcing the 5-minute TTL ceiling.
func NewDEKCache(opts DEKCacheOptions) (*DEKCache, error) {
	ttl := opts.TTL
	if ttl == 0 {
		ttl = DEKCacheMaxTTL
	}
	if ttl <= 0 {
		return nil, errors.New("DEK cache TTL must be positive")
	}
	if ttl > DEKCacheMaxTTL {
		return nil, errors.New("DEK cache TTL must be at most 5 minutes")
	}
	maxUses := opts.MaxUses
	if maxUses == 0 {
		maxUses = DEKCacheDefaultUse
	}
	if maxUses < 1 {
		return nil, errors.New("DEK cache max uses must be positive")
	}
	maxEntries := opts.MaxEntries
	if maxEntries == 0 {
		maxEntries = DEKCacheDefaultMax
	}
	if maxEntries < 1 {
		return nil, errors.New("DEK cache max entries must be positive")
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &DEKCache{
		entries:    make(map[string]*dekCacheEntry),
		ttl:        ttl,
		maxUses:    maxUses,
		maxEntries: maxEntries,
		now:        nowFn,
		onEvict:    opts.OnEvict,
	}, nil
}

// Get returns a fresh copy of the cached DEK if present, unexpired, and under
// MaxUses. The caller is responsible for zeroing the returned slice.
func (c *DEKCache) Get(key string) []byte {
	c.mu.Lock()
	defer c.mu.Unlock()

	entry, ok := c.entries[key]
	if !ok {
		return nil
	}
	if !c.now().Before(entry.expiresAt) || entry.uses >= c.maxUses {
		c.evictLocked(key)
		return nil
	}
	entry.uses++
	out := make([]byte, len(entry.dek))
	copy(out, entry.dek)
	if entry.uses >= c.maxUses {
		c.evictLocked(key)
	}
	return out
}

// Set caches a copy of dek for orgID, evicting the oldest entry if at capacity.
func (c *DEKCache) Set(key string, dek []byte, orgID string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.evictLocked(key)
	for len(c.entries) >= c.maxEntries && len(c.order) > 0 {
		oldest := c.order[0]
		c.evictLocked(oldest)
	}
	copied := make([]byte, len(dek))
	copy(copied, dek)
	c.entries[key] = &dekCacheEntry{
		key:       key,
		dek:       copied,
		orgID:     orgID,
		expiresAt: c.now().Add(c.ttl),
		uses:      0,
	}
	c.order = append(c.order, key)
}

// EvictOrganisation immediately removes and zeroes every cached DEK for orgID.
func (c *DEKCache) EvictOrganisation(orgID string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	var keys []string
	for k, e := range c.entries {
		if e.orgID == orgID {
			keys = append(keys, k)
		}
	}
	for _, k := range keys {
		c.evictLocked(k)
	}
}

// Len returns the number of currently cached entries.
func (c *DEKCache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

func (c *DEKCache) evictLocked(key string) {
	entry, ok := c.entries[key]
	if !ok {
		return
	}
	delete(c.entries, key)
	for i, k := range c.order {
		if k == key {
			c.order = append(c.order[:i], c.order[i+1:]...)
			break
		}
	}
	clear(entry.dek)
	if c.onEvict != nil {
		c.onEvict(entry.dek)
	}
}

var (
	sharedCacheOnce sync.Once
	sharedCacheInst *DEKCache
)

// SharedDEKCache returns the process-wide DEK cache (5m TTL, 64 max uses, 500 max entries).
func SharedDEKCache() *DEKCache {
	sharedCacheOnce.Do(func() {
		var err error
		sharedCacheInst, err = NewDEKCache(DEKCacheOptions{
			TTL:        DEKCacheMaxTTL,
			MaxUses:    DEKCacheDefaultUse,
			MaxEntries: DEKCacheDefaultMax,
		})
		if err != nil {
			panic(err)
		}
	})
	return sharedCacheInst
}

// DEKCacheKey derives the cache lookup key matching TypeScript `dekCacheKey`:
// SHA-256 hex of keyARN + "\x00" + canonicalContext + "\x00" + wrappedDEK.
func DEKCacheKey(keyARN string, encCtx map[string]string, wrappedDEK []byte) string {
	h := sha256.New()
	h.Write([]byte(keyARN))
	h.Write([]byte{0})
	h.Write(CanonicalContext(encCtx))
	h.Write([]byte{0})
	h.Write(wrappedDEK)
	return hex.EncodeToString(h.Sum(nil))
}

// EnvelopeScopeConfig configures an EnvelopeScope for one tenant or platform.
type EnvelopeScopeConfig struct {
	OrganisationID string
	KeyARN         string
	KeyVersion     int
	PreviousKeyARN string
	Purpose        string // defaults to "field"
	Provider       KeyProvider
	Cache          *DEKCache
	// MasterKeyB64 is an optional override for legacy v1 decryption.
	MasterKeyB64 string
	// OnUnavailable is invoked if KMS refuses key access.
	OnUnavailable func(ctx context.Context, kmsError string)
}

// EnvelopeScope encrypts and decrypts fields bound to a single organisation.
type EnvelopeScope struct {
	orgID          string
	keyARN         string
	keyVersion     int
	previousKeyARN string
	purpose        string
	provider       KeyProvider
	cache          *DEKCache
	masterKeyB64   string
	onUnavailable  func(ctx context.Context, kmsError string)
}

// NewEnvelopeScope constructs an EnvelopeScope.
func NewEnvelopeScope(cfg EnvelopeScopeConfig) (*EnvelopeScope, error) {
	if cfg.OrganisationID == "" {
		return nil, errors.New("organisation ID is required")
	}
	if cfg.KeyARN == "" {
		return nil, errors.New("key ARN is required")
	}
	if cfg.Provider == nil {
		return nil, errors.New("key provider is required")
	}
	ver := cfg.KeyVersion
	if ver < 1 {
		ver = 1
	}
	purpose := cfg.Purpose
	if purpose == "" {
		purpose = "field"
	}
	cache := cfg.Cache
	if cache == nil {
		cache = SharedDEKCache()
	}
	return &EnvelopeScope{
		orgID:          cfg.OrganisationID,
		keyARN:         cfg.KeyARN,
		keyVersion:     ver,
		previousKeyARN: cfg.PreviousKeyARN,
		purpose:        purpose,
		provider:       cfg.Provider,
		cache:          cache,
		masterKeyB64:   cfg.MasterKeyB64,
		onUnavailable:  cfg.OnUnavailable,
	}, nil
}

// OrganisationID returns the organisation bound to this scope.
func (s *EnvelopeScope) OrganisationID() string {
	return s.orgID
}

func (s *EnvelopeScope) encContext() EncryptionContext {
	return EncryptionContext{
		OrgID:   s.orgID,
		Purpose: s.purpose,
	}
}

func (s *EnvelopeScope) handleKMSError(ctx context.Context, err error) error {
	access, ok := AsKMSKeyAccessError(err)
	if !ok {
		return err
	}
	s.cache.EvictOrganisation(s.orgID)
	if s.onUnavailable != nil {
		s.onUnavailable(ctx, access.KMSError)
	}
	return &TenantKeyUnavailableError{
		OrganisationID: s.orgID,
		HTTPStatus:     503,
	}
}

// Encrypt seals plaintext under this organisation's active CMK with field AAD.
func (s *EnvelopeScope) Encrypt(ctx context.Context, plaintext string, binding FieldBinding) (*EncryptedFieldV2, error) {
	aad, err := FieldAAD(binding.Table, binding.Column, binding.RowID, s.orgID)
	if err != nil {
		return nil, err
	}
	encCtx := s.encContext()
	ctxMap := encCtx.ToMap()
	generated, err := s.provider.GenerateDataKey(ctx, s.keyARN, ctxMap)
	if err != nil {
		return nil, s.handleKMSError(ctx, err)
	}
	defer clear(generated.Plaintext)

	ivB64, tagB64, ctB64, err := SealRawField(plaintext, generated.Plaintext, aad)
	if err != nil {
		return nil, err
	}
	s.cache.Set(DEKCacheKey(s.keyARN, ctxMap, generated.CiphertextBlob), generated.Plaintext, s.orgID)

	return &EncryptedFieldV2{
		V:          EnvelopeVersion,
		Kid:        KidFor(s.keyARN, s.keyVersion),
		Ctx:        encCtx,
		IV:         ivB64,
		Tag:        tagB64,
		WrappedDEK: base64.StdEncoding.EncodeToString(generated.CiphertextBlob),
		Ciphertext: ctB64,
	}, nil
}

// DecryptV2 opens a parsed v2 envelope, enforcing organisation, purpose, key
// ARN, and AAD binding.
func (s *EnvelopeScope) DecryptV2(ctx context.Context, field EncryptedFieldV2, binding FieldBinding) (string, error) {
	if field.V != EnvelopeVersion || field.Kid == "" {
		return "", errors.New("not a valid v2 envelope")
	}
	if field.Ctx.OrgID != s.orgID || field.Ctx.Purpose != s.purpose {
		return "", errors.New("ciphertext does not belong to this organisation")
	}
	arn, _, err := ParseKid(field.Kid)
	if err != nil {
		return "", err
	}
	if arn != s.keyARN && (s.previousKeyARN == "" || arn != s.previousKeyARN) {
		return "", errors.New("ciphertext does not belong to this organisation")
	}
	aad, err := FieldAAD(binding.Table, binding.Column, binding.RowID, s.orgID)
	if err != nil {
		return "", err
	}
	wrapped, err := base64.StdEncoding.DecodeString(field.WrappedDEK)
	if err != nil {
		return "", errors.New("invalid wrapped DEK encoding")
	}
	ctxMap := s.encContext().ToMap()
	cacheKey := DEKCacheKey(arn, ctxMap, wrapped)
	dek := s.cache.Get(cacheKey)
	if dek == nil {
		dek, err = s.provider.DecryptDataKey(ctx, arn, wrapped, ctxMap)
		if err != nil {
			return "", s.handleKMSError(ctx, err)
		}
		s.cache.Set(cacheKey, dek, s.orgID)
	}
	defer clear(dek)
	return OpenRawField(field.IV, field.Tag, field.Ciphertext, dek, aad)
}

// IsEnvelopeString reports whether raw starts with the BlakPath envelope prefix `{"v":`.
func IsEnvelopeString(raw string) bool {
	return strings.HasPrefix(raw, `{"v":`)
}

// parseEnvelopeJSON attempts to parse raw JSON into either a v2 or v1 envelope.
// If strictPrefix is true, strings not starting with `{"v":` immediately return
// (nil, nil, false) — matching TypeScript `parseStoredEnvelope` for text columns.
func parseEnvelopeJSON(raw string, strictPrefix bool) (*EncryptedFieldV2, *EncryptedFieldV1, bool) {
	if strictPrefix && !IsEnvelopeString(raw) {
		return nil, nil, false
	}
	var probe struct {
		V          *int               `json:"v"`
		Kid        string             `json:"kid"`
		Ctx        *EncryptionContext `json:"ctx"`
		IV         string             `json:"iv"`
		Tag        string             `json:"tag"`
		WrappedDEK string             `json:"wrappedDek"`
		Ciphertext string             `json:"ciphertext"`
	}
	if err := json.Unmarshal([]byte(raw), &probe); err != nil {
		return nil, nil, false
	}
	if probe.V == nil || probe.IV == "" || probe.Tag == "" || probe.WrappedDEK == "" || probe.Ciphertext == "" {
		return nil, nil, false
	}
	switch *probe.V {
	case EnvelopeVersion:
		if probe.Kid == "" || probe.Ctx == nil {
			return nil, nil, false
		}
		return &EncryptedFieldV2{
			V:          EnvelopeVersion,
			Kid:        probe.Kid,
			Ctx:        *probe.Ctx,
			IV:         probe.IV,
			Tag:        probe.Tag,
			WrappedDEK: probe.WrappedDEK,
			Ciphertext: probe.Ciphertext,
		}, nil, true
	case 1:
		return nil, &EncryptedFieldV1{
			V:          1,
			IV:         probe.IV,
			Tag:        probe.Tag,
			WrappedDEK: probe.WrappedDEK,
			Ciphertext: probe.Ciphertext,
		}, true
	default:
		return nil, nil, false
	}
}

// SealField encrypts plaintext with scope and serialises the v2 envelope JSON
// string (always starting with `{"v":2,`).
func SealField(ctx context.Context, scope *EnvelopeScope, binding FieldBinding, plaintext string) (string, error) {
	env, err := scope.Encrypt(ctx, plaintext, binding)
	if err != nil {
		return "", err
	}
	return SerializeEnvelope(*env)
}

// OpenField decrypts a stored text field. If stored does not start with `{"v":`
// (or is not a valid envelope JSON), it is treated as legacy plaintext and
// returned verbatim. Both v2 and legacy v1 envelopes are decrypted.
func OpenField(ctx context.Context, scope *EnvelopeScope, binding FieldBinding, stored string) (string, error) {
	v2, v1, ok := parseEnvelopeJSON(stored, true)
	if !ok {
		return stored, nil
	}
	if v2 != nil {
		return scope.DecryptV2(ctx, *v2, binding)
	}
	return DecryptFieldV1(*v1, scope.masterKeyB64)
}

// SealJSON marshals value to JSON and seals it as a v2 envelope JSON string.
func SealJSON(ctx context.Context, scope *EnvelopeScope, binding FieldBinding, value any) (string, error) {
	rawJSON, err := marshalNoEscape(value)
	if err != nil {
		return "", fmt.Errorf("marshal json value: %w", err)
	}
	return SealField(ctx, scope, binding, rawJSON)
}

// OpenJSON opens a stored JSON/JSONB value and unmarshals it into dest.
// If stored is not a v1/v2 envelope (for example legacy plaintext JSONB or a
// string not starting with `{"v":`), stored is unmarshalled verbatim into dest.
func OpenJSON(ctx context.Context, scope *EnvelopeScope, binding FieldBinding, stored string, dest any) error {
	// Text-stored envelopes start with `{"v":`; Postgres JSONB columns may
	// reformat keys/whitespace, so we check envelope structure on JSON objects.
	trimmed := strings.TrimSpace(stored)
	var v2 *EncryptedFieldV2
	var v1 *EncryptedFieldV1
	var isEnv bool
	if strings.HasPrefix(trimmed, "{") {
		v2, v1, isEnv = parseEnvelopeJSON(trimmed, false)
	}
	if !isEnv {
		return json.Unmarshal([]byte(stored), dest)
	}
	var plaintext string
	var err error
	if v2 != nil {
		plaintext, err = scope.DecryptV2(ctx, *v2, binding)
	} else {
		plaintext, err = DecryptFieldV1(*v1, scope.masterKeyB64)
	}
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(plaintext), dest)
}
