package crypto

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/kms"
	kmstypes "github.com/aws/aws-sdk-go-v2/service/kms/types"
	"github.com/aws/smithy-go"
)

func TestFieldAADFormat(t *testing.T) {
	aad, err := FieldAAD("applications", "applicant_name", "row-1", "org-1")
	if err != nil {
		t.Fatalf("FieldAAD error: %v", err)
	}
	want := "blakpath-aad-v2|12:applications|14:applicant_name|5:row-1|5:org-1"
	if string(aad) != want {
		t.Fatalf("FieldAAD = %q, want %q", string(aad), want)
	}

	// Empty component fails closed.
	if _, err := FieldAAD("", "col", "row", "org"); err == nil {
		t.Fatal("expected error for empty table")
	}
	if _, err := FieldAAD("tbl", "col", "row", ""); err == nil {
		t.Fatal("expected error for empty org")
	}

	// Boundary-shift resistance: ("a|b","c") != ("a","b|c").
	a1, _ := FieldAAD("a|b", "c", "r", "o")
	a2, _ := FieldAAD("a", "b|c", "r", "o")
	if bytes.Equal(a1, a2) {
		t.Fatal("length-prefixed AAD collided on delimiter shift")
	}
}

func TestEnvelopeV2AndV1NodeInterop(t *testing.T) {
	ctx := context.Background()
	provider, err := NewLocalKeyProvider(DevLocalKey)
	if err != nil {
		t.Fatalf("NewLocalKeyProvider: %v", err)
	}
	cache, err := NewDEKCache(DEKCacheOptions{TTL: time.Minute, MaxUses: 64})
	if err != nil {
		t.Fatalf("NewDEKCache: %v", err)
	}

	const (
		orgID       = "01950000-0000-7000-8000-000000000001"
		rowID       = "01950000-0000-7000-8000-000000000002"
		nodeV2      = `{"v":2,"kid":"arn:aws:kms:ap-southeast-2:000000000000:key/tenant-local#1","ctx":{"org_id":"01950000-0000-7000-8000-000000000001","purpose":"field"},"iv":"IiIiIiIiIiIiIiIi","tag":"etPTc1he6cB5a1LwVp4iww==","wrappedDek":"AREREREREREREREREW7D4irGZqlIBxS07HCrS+iRDjA5Q3TFTdEFXKOrO5eWNZ9+euVUXW5RnHBUQx/Srw==","ciphertext":"enfGu5upV7/lyNybSRJBCKqrhSAYNYo="}`
		v1MasterB64 = "d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3c="
		nodeV1      = `{"v":1,"iv":"RERERERERERERERE","tag":"dEsPEbk+jCGlkS4/tT7bmg==","wrappedDek":"MzMzMzMzMzMzMzMzB9PdV01oVpgFGI+Qlsdx04WjXntaXS3XpKDCqnaNJd01Us/ISNit47wDZqy7rMDx","ciphertext":"fXy/3p3WQRiLDKlr4uT1gq8GsA=="}`
	)

	scope, err := NewEnvelopeScope(EnvelopeScopeConfig{
		OrganisationID: orgID,
		KeyARN:         DevTenantKeyARN,
		KeyVersion:     1,
		Provider:       provider,
		Cache:          cache,
		MasterKeyB64:   v1MasterB64,
	})
	if err != nil {
		t.Fatalf("NewEnvelopeScope: %v", err)
	}

	binding := FieldBinding{Table: "applications", Column: "applicant_name", RowID: rowID}

	// Decrypt Node.js-produced v2 envelope
	pt, err := OpenField(ctx, scope, binding, nodeV2)
	if err != nil {
		t.Fatalf("OpenField(nodeV2): %v", err)
	}
	if pt != "Aunty Mary Ngarrindjeri" {
		t.Fatalf("OpenField(nodeV2) = %q, want %q", pt, "Aunty Mary Ngarrindjeri")
	}

	// Swapped row ID fails closed via AAD mismatch
	if _, err := OpenField(ctx, scope, FieldBinding{Table: "applications", Column: "applicant_name", RowID: "other-row"}, nodeV2); err == nil {
		t.Fatal("expected AAD mismatch when row ID differs")
	}

	// Swapped organisation fails closed
	otherScope, _ := NewEnvelopeScope(EnvelopeScopeConfig{
		OrganisationID: "01950000-0000-7000-8000-999999999999",
		KeyARN:         DevTenantKeyARN,
		KeyVersion:     1,
		Provider:       provider,
		Cache:          cache,
	})
	if _, err := OpenField(ctx, otherScope, binding, nodeV2); err == nil {
		t.Fatal("expected cross-organisation decrypt to fail closed")
	}

	// Decrypt Node.js-produced legacy v1 envelope
	ptV1, err := OpenField(ctx, scope, binding, nodeV1)
	if err != nil {
		t.Fatalf("OpenField(nodeV1): %v", err)
	}
	if ptV1 != "legacy-secret-value" {
		t.Fatalf("OpenField(nodeV1) = %q, want %q", ptV1, "legacy-secret-value")
	}
}

func TestSealOpenFieldAndJSONAndPlaintextPassthrough(t *testing.T) {
	ctx := context.Background()
	provider, _ := NewLocalKeyProvider(DevLocalKey)
	cache, _ := NewDEKCache(DEKCacheOptions{TTL: time.Minute, MaxUses: 10})
	scope, _ := NewEnvelopeScope(EnvelopeScopeConfig{
		OrganisationID: "org-abc",
		KeyARN:         DevTenantKeyARN,
		KeyVersion:     2,
		Provider:       provider,
		Cache:          cache,
	})
	binding := FieldBinding{Table: "applications", Column: "intake", RowID: "app-1"}

	// Plaintext not starting with `{"v":` returns verbatim.
	for _, legacy := range []string{"plain text", "", `{"name":"Unencrypted JSON"}`} {
		got, err := OpenField(ctx, scope, binding, legacy)
		if err != nil || got != legacy {
			t.Fatalf("OpenField(%q) = (%q, %v), want verbatim", legacy, got, err)
		}
	}

	// SealField / OpenField roundtrip
	sealed, err := SealField(ctx, scope, binding, "Sensitive <cultural & family> notes")
	if err != nil {
		t.Fatalf("SealField: %v", err)
	}
	if !strings.HasPrefix(sealed, `{"v":2,"kid":"`) {
		t.Fatalf("sealed envelope has unexpected prefix: %s", sealed)
	}
	opened, err := OpenField(ctx, scope, binding, sealed)
	if err != nil || opened != "Sensitive <cultural & family> notes" {
		t.Fatalf("OpenField roundtrip = (%q, %v)", opened, err)
	}

	// SealJSON / OpenJSON roundtrip + Postgres JSONB key-reordered compatibility
	type intake struct {
		Name        string `json:"name"`
		DateOfBirth string `json:"dateOfBirth"`
	}
	orig := intake{Name: "Aunty Mary", DateOfBirth: "1975-06-15"}
	sealedJSON, err := SealJSON(ctx, scope, binding, orig)
	if err != nil {
		t.Fatalf("SealJSON: %v", err)
	}

	var decoded intake
	if err := OpenJSON(ctx, scope, binding, sealedJSON, &decoded); err != nil {
		t.Fatalf("OpenJSON(sealed): %v", err)
	}
	if decoded != orig {
		t.Fatalf("OpenJSON decoded %+v, want %+v", decoded, orig)
	}

	// Simulate Postgres JSONB reformatting (alphabetical keys + spaces)
	var rawMap map[string]any
	if err := json.Unmarshal([]byte(sealedJSON), &rawMap); err != nil {
		t.Fatal(err)
	}
	reordered, _ := json.Marshal(rawMap) // keys sorted alphabetically: ciphertext, ctx, iv, kid, tag, v, wrappedDek
	var decodedJSONB intake
	if err := OpenJSON(ctx, scope, binding, string(reordered), &decodedJSONB); err != nil {
		t.Fatalf("OpenJSON(jsonb-reordered): %v", err)
	}
	if decodedJSONB != orig {
		t.Fatalf("OpenJSON(jsonb) decoded %+v, want %+v", decodedJSONB, orig)
	}

	// Unencrypted legacy JSON passes through OpenJSON verbatim
	var legacyDecoded intake
	if err := OpenJSON(ctx, scope, binding, `{"name":"Legacy","dateOfBirth":"1980-01-01"}`, &legacyDecoded); err != nil {
		t.Fatalf("OpenJSON(legacy): %v", err)
	}
	if legacyDecoded.Name != "Legacy" || legacyDecoded.DateOfBirth != "1980-01-01" {
		t.Fatalf("OpenJSON(legacy) got %+v", legacyDecoded)
	}
}

func TestLocalKeyProviderDisableAndRewrap(t *testing.T) {
	ctx := context.Background()
	provider, _ := NewLocalKeyProvider(DevLocalKey)
	oldARN := "arn:aws:kms:ap-southeast-2:000000000000:key/tenant-old"
	newARN := "arn:aws:kms:ap-southeast-2:000000000000:key/tenant-new"
	encCtx := map[string]string{"org_id": "org-1", "purpose": "field"}

	gen, err := provider.GenerateDataKey(ctx, oldARN, encCtx)
	if err != nil {
		t.Fatalf("GenerateDataKey: %v", err)
	}
	defer ZeroBytes(gen.Plaintext)

	// Re-wrap under newARN via EncryptDataKey
	rewrapped, err := provider.EncryptDataKey(ctx, newARN, gen.Plaintext, encCtx)
	if err != nil {
		t.Fatalf("EncryptDataKey: %v", err)
	}
	unwrapped, err := provider.DecryptDataKey(ctx, newARN, rewrapped, encCtx)
	if err != nil {
		t.Fatalf("DecryptDataKey(newARN): %v", err)
	}
	defer ZeroBytes(unwrapped)
	if !bytes.Equal(unwrapped, gen.Plaintext) {
		t.Fatal("rewrapped DEK mismatch")
	}

	// Wrong context fails closed
	if _, err := provider.DecryptDataKey(ctx, newARN, rewrapped, map[string]string{"org_id": "org-2", "purpose": "field"}); err == nil {
		t.Fatal("expected decrypt with wrong encryption context to fail")
	}

	// Disabled key returns KMSKeyAccessError and triggers cache eviction + TenantKeyUnavailableError
	if err := provider.DisableKey(oldARN, "disabled"); err != nil {
		t.Fatal(err)
	}
	_, err = provider.DecryptDataKey(ctx, oldARN, gen.CiphertextBlob, encCtx)
	accessErr, ok := AsKMSKeyAccessError(err)
	if !ok || accessErr.KMSError != "DisabledException" {
		t.Fatalf("expected DisabledException KMSKeyAccessError, got %v", err)
	}

	provider.EnableKey(oldARN)
	if _, err := provider.DecryptDataKey(ctx, oldARN, gen.CiphertextBlob, encCtx); err != nil {
		t.Fatalf("expected re-enabled key to decrypt, got %v", err)
	}
}

func TestDEKCacheTTLUsesCapacityZeroingAndEvictOrg(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var evictedBuffers [][]byte

	// Refuses TTL > 5 minutes
	if _, err := NewDEKCache(DEKCacheOptions{TTL: 6 * time.Minute, MaxUses: 10}); err == nil {
		t.Fatal("expected NewDEKCache to reject TTL > 5m")
	}

	cache, err := NewDEKCache(DEKCacheOptions{
		TTL:        5 * time.Minute,
		MaxUses:    2,
		MaxEntries: 2,
		Now:        func() time.Time { return now },
		OnEvict:    func(zeroed []byte) { evictedBuffers = append(evictedBuffers, zeroed) },
	})
	if err != nil {
		t.Fatalf("NewDEKCache: %v", err)
	}

	dek1 := bytes.Repeat([]byte{0xAA}, 32)
	dek2 := bytes.Repeat([]byte{0xBB}, 32)
	dek3 := bytes.Repeat([]byte{0xCC}, 32)

	cache.Set("k1", dek1, "org-1")
	cache.Set("k2", dek2, "org-2")

	// Max uses = 2: first two gets succeed, second get evicts and zeroes
	if got := cache.Get("k1"); !bytes.Equal(got, dek1) {
		t.Fatal("first Get(k1) failed")
	}
	if got := cache.Get("k1"); !bytes.Equal(got, dek1) {
		t.Fatal("second Get(k1) failed")
	}
	if got := cache.Get("k1"); got != nil {
		t.Fatal("expected k1 to be evicted after MaxUses")
	}
	if len(evictedBuffers) != 1 {
		t.Fatalf("expected 1 eviction callback, got %d", len(evictedBuffers))
	}
	for _, b := range evictedBuffers[0] {
		if b != 0 {
			t.Fatal("evicted DEK buffer was not zeroed")
		}
	}

	// Capacity eviction (maxEntries=2)
	cache.Set("k1", dek1, "org-1")
	cache.Set("k3", dek3, "org-1") // evicts k2 (oldest)
	if cache.Get("k2") != nil {
		t.Fatal("expected oldest entry k2 to be evicted on capacity overflow")
	}

	// EvictOrganisation clears all entries for org-1
	cache.EvictOrganisation("org-1")
	if cache.Len() != 0 {
		t.Fatalf("expected empty cache after EvictOrganisation, got %d", cache.Len())
	}

	// TTL expiry
	cache.Set("ttl-key", dek1, "org-1")
	now = now.Add(5 * time.Minute)
	if cache.Get("ttl-key") != nil {
		t.Fatal("expected entry to expire at TTL boundary")
	}
}

type fakeKMSAPI struct {
	local *LocalKeyProvider
	err   error
}

func (f *fakeKMSAPI) GenerateDataKey(ctx context.Context, in *kms.GenerateDataKeyInput, _ ...func(*kms.Options)) (*kms.GenerateDataKeyOutput, error) {
	if f.err != nil {
		return nil, f.err
	}
	gen, err := f.local.GenerateDataKey(ctx, *in.KeyId, in.EncryptionContext)
	if err != nil {
		return nil, err
	}
	return &kms.GenerateDataKeyOutput{
		Plaintext:      gen.Plaintext,
		CiphertextBlob: gen.CiphertextBlob,
		KeyId:          &gen.KeyID,
	}, nil
}

func (f *fakeKMSAPI) Decrypt(ctx context.Context, in *kms.DecryptInput, _ ...func(*kms.Options)) (*kms.DecryptOutput, error) {
	if f.err != nil {
		return nil, f.err
	}
	pt, err := f.local.DecryptDataKey(ctx, *in.KeyId, in.CiphertextBlob, in.EncryptionContext)
	if err != nil {
		return nil, err
	}
	return &kms.DecryptOutput{Plaintext: pt, KeyId: in.KeyId}, nil
}

func (f *fakeKMSAPI) Encrypt(ctx context.Context, in *kms.EncryptInput, _ ...func(*kms.Options)) (*kms.EncryptOutput, error) {
	if f.err != nil {
		return nil, f.err
	}
	blob, err := f.local.EncryptDataKey(ctx, *in.KeyId, in.Plaintext, in.EncryptionContext)
	if err != nil {
		return nil, err
	}
	return &kms.EncryptOutput{CiphertextBlob: blob, KeyId: in.KeyId}, nil
}

func (f *fakeKMSAPI) DescribeKey(_ context.Context, _ *kms.DescribeKeyInput, _ ...func(*kms.Options)) (*kms.DescribeKeyOutput, error) {
	if f.err != nil {
		return nil, f.err
	}
	return &kms.DescribeKeyOutput{
		KeyMetadata: &kmstypes.KeyMetadata{
			KeyState: kmstypes.KeyStateEnabled,
			Enabled:  true,
		},
	}, nil
}

func TestKMSKeyProviderMockAndErrors(t *testing.T) {
	ctx := context.Background()
	local, _ := NewLocalKeyProvider(DevLocalKey)
	mock := &fakeKMSAPI{local: local}
	kmsProv := NewKMSKeyProvider(mock, "ap-southeast-2")

	arn := "arn:aws:kms:ap-southeast-2:123456789012:key/12345678-1234-1234-1234-123456789012"
	encCtx := map[string]string{"org_id": "org-1", "purpose": "field"}

	gen, err := kmsProv.GenerateDataKey(ctx, arn, encCtx)
	if err != nil {
		t.Fatalf("KMS GenerateDataKey: %v", err)
	}
	pt, err := kmsProv.DecryptDataKey(ctx, arn, gen.CiphertextBlob, encCtx)
	if err != nil || !bytes.Equal(pt, gen.Plaintext) {
		t.Fatalf("KMS DecryptDataKey mismatch: err=%v", err)
	}
	wrapped, err := kmsProv.EncryptDataKey(ctx, arn, gen.Plaintext, encCtx)
	if err != nil || len(wrapped) == 0 {
		t.Fatalf("KMS EncryptDataKey failed: %v", err)
	}
	state, enabled, err := kmsProv.DescribeKey(ctx, arn)
	if err != nil || state != "Enabled" || !enabled {
		t.Fatalf("DescribeKey = (%q, %v, %v)", state, enabled, err)
	}

	// Wrong region rejected
	wrongRegionARN := "arn:aws:kms:us-east-1:123456789012:key/12345678-1234-1234-1234-123456789012"
	if _, err := kmsProv.GenerateDataKey(ctx, wrongRegionARN, encCtx); err == nil {
		t.Fatal("expected cross-region ARN to be rejected")
	}

	// AWS AccessDeniedException translated to KMSKeyAccessError
	mock.err = &smithy.GenericAPIError{Code: "AccessDeniedException", Message: "denied"}
	_, err = kmsProv.GenerateDataKey(ctx, arn, encCtx)
	var accessErr *KMSKeyAccessError
	if !errors.As(err, &accessErr) || accessErr.KMSError != "AccessDeniedException" {
		t.Fatalf("expected KMSKeyAccessError(AccessDeniedException), got %v", err)
	}
}
