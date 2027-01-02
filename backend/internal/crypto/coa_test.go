package crypto

import (
	"context"
	stdcrypto "crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/kms"
	kmstypes "github.com/aws/aws-sdk-go-v2/service/kms/types"
)

func TestCanonicalCoAPayloadsExactKeyOrder(t *testing.T) {
	v1, err := CanonicalCoAPayloadV1(CoAPayloadV1{
		CertificateID:    "cert-1",
		OrganisationID:   "org-1",
		Reference:        "CERT-2026-ABCD1234",
		ApplicationID:    "app-1",
		DecisionID:       "dec-1",
		Outcome:          "confirmed",
		VerificationCode: "code123",
		SignedAt:         "2026-06-01T00:00:00.000Z",
	})
	if err != nil {
		t.Fatalf("CanonicalCoAPayloadV1: %v", err)
	}
	wantV1 := `{"v":1,"certificateId":"cert-1","organisationId":"org-1","reference":"CERT-2026-ABCD1234","applicationId":"app-1","decisionId":"dec-1","outcome":"confirmed","verificationCode":"code123","signedAt":"2026-06-01T00:00:00.000Z"}`
	if v1 != wantV1 {
		t.Fatalf("CanonicalCoAPayloadV1 mismatch:\n got: %s\nwant: %s", v1, wantV1)
	}

	// V2 with null DOB hash
	v2NullDOB, err := CanonicalCoAPayloadV2(CoAPayloadV2{
		CertificateID:    "cert-1",
		OrganisationID:   "org-1",
		Reference:        "CERT-2026-ABCD1234",
		ApplicationID:    "app-1",
		DecisionID:       "dec-1",
		Outcome:          "confirmed",
		VerificationCode: "code123",
		SignedAt:         "2026-06-01T00:00:00.000Z",
		HolderNameHash:   "nhash",
		HolderDOBHash:    nil,
		PDFSHA256:        "pdfhash",
	})
	if err != nil {
		t.Fatalf("CanonicalCoAPayloadV2: %v", err)
	}
	wantV2Null := `{"v":2,"certificateId":"cert-1","organisationId":"org-1","reference":"CERT-2026-ABCD1234","applicationId":"app-1","decisionId":"dec-1","outcome":"confirmed","verificationCode":"code123","signedAt":"2026-06-01T00:00:00.000Z","holderNameHash":"nhash","holderDobHash":null,"pdfSha256":"pdfhash"}`
	if v2NullDOB != wantV2Null {
		t.Fatalf("CanonicalCoAPayloadV2 (null dob) mismatch:\n got: %s\nwant: %s", v2NullDOB, wantV2Null)
	}

	dobHash := "dhash"
	v2WithDOB, err := CanonicalCoAPayloadV2(CoAPayloadV2{
		CertificateID:    "cert-1",
		OrganisationID:   "org-1",
		Reference:        "CERT-2026-ABCD1234",
		ApplicationID:    "app-1",
		DecisionID:       "dec-1",
		Outcome:          "confirmed",
		VerificationCode: "code123",
		SignedAt:         "2026-06-01T00:00:00.000Z",
		HolderNameHash:   "nhash",
		HolderDOBHash:    &dobHash,
		PDFSHA256:        "pdfhash",
	})
	if err != nil {
		t.Fatalf("CanonicalCoAPayloadV2: %v", err)
	}
	if !strings.Contains(v2WithDOB, `"holderDobHash":"dhash","pdfSha256":"pdfhash"}`) {
		t.Fatalf("unexpected v2 payload with dobHash: %s", v2WithDOB)
	}
}

func TestHolderNormalisationAndBinding(t *testing.T) {
	// NFKC fullwidth + multi-whitespace + uppercase -> normalised lowercase
	if got := NormalizeHolderName("  Ｍａｒｙ\t\nO’Connor  "); got != "mary o’connor" {
		t.Fatalf("NormalizeHolderName = %q", got)
	}

	// Cross-checked against Node holder-binding.ts vectors
	const (
		salt         = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		wantNameHash = "a0903f8a43f97e04a022dde8b10ec668d4cdde90cfbe963a74124afef2d5810a"
		wantDOBHash  = "ee91ec688bc47485c636c76532248eb14720a86139f3d164b1b74f05a35224c3"
	)
	if got := HashHolderName(salt, "  Mary   O’Connor "); got != wantNameHash {
		t.Fatalf("HashHolderName = %q, want %q", got, wantNameHash)
	}
	dobHash, err := HashHolderDOB(salt, "7/3/1985")
	if err != nil || dobHash != wantDOBHash {
		t.Fatalf("HashHolderDOB = (%q, %v), want (%q, nil)", dobHash, err, wantDOBHash)
	}

	// DOB normalisation edge cases
	validCases := map[string]string{
		"1985-03-07":   "1985-03-07",
		"7/3/1985":     "1985-03-07",
		"29/02/2000":   "2000-02-29",
		" 01/12/1999 ": "1999-12-01",
	}
	for raw, want := range validCases {
		got, ok := NormalizeHolderDOB(raw)
		if !ok || got != want {
			t.Fatalf("NormalizeHolderDOB(%q) = (%q, %v), want (%q, true)", raw, got, ok, want)
		}
	}
	for _, invalid := range []string{"", "2023-02-29", "31/04/2020", "1985/03/07", "not-a-date"} {
		if _, ok := NormalizeHolderDOB(invalid); ok {
			t.Fatalf("NormalizeHolderDOB(%q) unexpectedly valid", invalid)
		}
	}

	// CreateHolderBinding + VerifyHolderBinding all 4 outcomes
	dob := "7/3/1985"
	withDOB, err := CreateHolderBinding("Mary O’Connor", &dob)
	if err != nil {
		t.Fatalf("CreateHolderBinding(withDOB): %v", err)
	}
	if withDOB.DOBHash == nil {
		t.Fatal("expected non-nil DOBHash")
	}
	wrongDOB := "1985-03-08"
	isoDOB := "1985-03-07"
	if s := VerifyHolderBinding(withDOB.Salt, withDOB.NameHash, withDOB.DOBHash, "MARY   O’CONNOR", &isoDOB); s != HolderMatch {
		t.Fatalf("expected match, got %s", s)
	}
	if s := VerifyHolderBinding(withDOB.Salt, withDOB.NameHash, withDOB.DOBHash, "Mary O’Connor", nil); s != HolderMatch {
		t.Fatalf("expected match without supplied DOB, got %s", s)
	}
	if s := VerifyHolderBinding(withDOB.Salt, withDOB.NameHash, withDOB.DOBHash, "Mary O’Connor", &wrongDOB); s != HolderNoMatch {
		t.Fatalf("expected no_match on wrong DOB, got %s", s)
	}
	if s := VerifyHolderBinding(withDOB.Salt, withDOB.NameHash, withDOB.DOBHash, "Other Person", &isoDOB); s != HolderNoMatch {
		t.Fatalf("expected no_match on wrong name, got %s", s)
	}

	// Name-only binding -> match_name_only when verifier supplies a DOB
	nameOnly, err := CreateHolderBinding("Mary O’Connor", nil)
	if err != nil {
		t.Fatalf("CreateHolderBinding(nameOnly): %v", err)
	}
	if nameOnly.DOBHash != nil {
		t.Fatal("expected nil DOBHash")
	}
	if s := VerifyHolderBinding(nameOnly.Salt, nameOnly.NameHash, nil, "Mary O’Connor", &isoDOB); s != HolderMatchNameOnly {
		t.Fatalf("expected match_name_only, got %s", s)
	}
	if s := VerifyHolderBinding(nameOnly.Salt, nameOnly.NameHash, nil, "Wrong Name", &isoDOB); s != HolderNoMatch {
		t.Fatalf("expected no_match when name wrong, got %s", s)
	}

	// Unbound (v1 cert without holder binding)
	if s := VerifyHolderBinding("", "", nil, "Mary O’Connor", nil); s != HolderUnbound {
		t.Fatalf("expected unbound, got %s", s)
	}
}

func TestCoASignAndVerifyLocalECDSAAndRSA(t *testing.T) {
	ctx := context.Background()
	canonical := `{"v":1,"certificateId":"c1","organisationId":"o1","reference":"CERT-2026-12345678","applicationId":"a1","decisionId":"d1","outcome":"confirmed","verificationCode":"vc","signedAt":"2026-01-01T00:00:00Z"}`

	// 1. ECDSA P-256
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ecDER, err := x509.MarshalPKCS8PrivateKey(ecKey)
	if err != nil {
		t.Fatal(err)
	}
	ecPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: ecDER}))

	// Production must refuse local PEM
	if _, err := SignCoAPayload(ctx, canonical, CoASignerConfig{LocalKeyPEM: ecPEM, IsProduction: true}); err == nil {
		t.Fatal("expected production to refuse LocalKeyPEM")
	}

	// Support literal \n escaped PEM too
	escapedPEM := strings.ReplaceAll(ecPEM, "\n", `\n`)
	ecSig, err := SignCoAPayload(ctx, canonical, CoASignerConfig{LocalKeyPEM: escapedPEM})
	if err != nil {
		t.Fatalf("SignCoAPayload(ECDSA): %v", err)
	}
	if ecSig.Algorithm != CoAAlgorithmECDSASHA256 || ecSig.KeyID != LocalDevKeyID {
		t.Fatalf("unexpected ECDSA signature metadata: %+v", ecSig)
	}
	if ecSig.PayloadHash != CoAPayloadHash(canonical) {
		t.Fatal("payload hash mismatch")
	}

	// Verify with local PEM
	if !VerifyCoASignature(VerifyCoAInput{
		Canonical:    canonical,
		SignatureB64: ecSig.SignatureB64,
		Algorithm:    ecSig.Algorithm,
		KeyID:        ecSig.KeyID,
		LocalKeyPEM:  ecPEM,
	}) {
		t.Fatal("VerifyCoASignature(ECDSA local) failed")
	}
	// Verify offline with SPKI DER
	ecSPKI, err := PublicKeySPKIFromPrivatePEM(ecPEM)
	if err != nil {
		t.Fatal(err)
	}
	if !VerifyCoASignatureWithSPKI(canonical, ecSig.SignatureB64, ecSig.Algorithm, ecSPKI) {
		t.Fatal("VerifyCoASignatureWithSPKI(ECDSA) failed")
	}
	// Tampered payload fails
	if VerifyCoASignatureWithSPKI(canonical+" ", ecSig.SignatureB64, ecSig.Algorithm, ecSPKI) {
		t.Fatal("expected tampered payload to fail ECDSA verification")
	}
	// Fingerprint check
	fp, err := SPKIFingerprint(ecSPKI)
	if err != nil || len(fp) != 64 {
		t.Fatalf("SPKIFingerprint failed: (%q, %v)", fp, err)
	}

	// 2. RSA-2048 PSS (saltLength=32)
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	rsaDER := x509.MarshalPKCS1PrivateKey(rsaKey)
	rsaPEM := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: rsaDER}))

	rsaSig, err := SignCoAPayload(ctx, canonical, CoASignerConfig{LocalKeyPEM: rsaPEM})
	if err != nil {
		t.Fatalf("SignCoAPayload(RSA): %v", err)
	}
	if rsaSig.Algorithm != CoAAlgorithmRSASSAPSSSHA256 {
		t.Fatalf("expected RSASSA_PSS_SHA_256, got %s", rsaSig.Algorithm)
	}
	rsaSPKI, err := PublicKeySPKIFromPrivatePEM(rsaPEM)
	if err != nil {
		t.Fatal(err)
	}
	if !VerifyCoASignatureWithSPKI(canonical, rsaSig.SignatureB64, rsaSig.Algorithm, rsaSPKI) {
		t.Fatal("VerifyCoASignatureWithSPKI(RSA-PSS) failed")
	}
	if VerifyCoASignatureWithSPKI(canonical+"tamper", rsaSig.SignatureB64, rsaSig.Algorithm, rsaSPKI) {
		t.Fatal("expected tampered payload to fail RSA-PSS verification")
	}
}

type fakeKMSSigner struct {
	keyARN string
	priv   *ecdsa.PrivateKey
}

func (f *fakeKMSSigner) GetPublicKey(_ context.Context, _ *kms.GetPublicKeyInput, _ ...func(*kms.Options)) (*kms.GetPublicKeyOutput, error) {
	der, err := x509.MarshalPKIXPublicKey(&f.priv.PublicKey)
	if err != nil {
		return nil, err
	}
	arn := f.keyARN
	return &kms.GetPublicKeyOutput{
		KeyId:     &arn,
		PublicKey: der,
		KeySpec:   kmstypes.KeySpecEccNistP256,
		KeyUsage:  kmstypes.KeyUsageTypeSignVerify,
	}, nil
}

func (f *fakeKMSSigner) Sign(_ context.Context, in *kms.SignInput, _ ...func(*kms.Options)) (*kms.SignOutput, error) {
	digest := sha256.Sum256(in.Message)
	sig, err := ecdsa.SignASN1(rand.Reader, f.priv, digest[:])
	if err != nil {
		return nil, err
	}
	arn := f.keyARN
	_ = stdcrypto.SHA256
	return &kms.SignOutput{
		KeyId:     &arn,
		Signature: sig,
	}, nil
}

func TestCoASignAndVerifyKMSFlow(t *testing.T) {
	ctx := context.Background()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	resolvedARN := "arn:aws:kms:ap-southeast-2:123456789012:key/12345678-1234-1234-1234-123456789012"
	if !IsKMSKeyARN(resolvedARN) {
		t.Fatal("IsKMSKeyARN rejected valid ARN")
	}
	if IsKMSKeyARN("alias/blakpath-coa") {
		t.Fatal("IsKMSKeyARN accepted an alias")
	}

	canonical := `{"v":2,"certificateId":"c1","organisationId":"o1","reference":"CERT-2026-12345678","applicationId":"a1","decisionId":"d1","outcome":"confirmed","verificationCode":"vc","signedAt":"2026-01-01T00:00:00Z","holderNameHash":"h","holderDobHash":null,"pdfSha256":"p"}`
	sig, err := SignCoAPayload(ctx, canonical, CoASignerConfig{
		KMSKeyID:     "alias/blakpath-coa",
		IsProduction: true,
		KMSClient:    &fakeKMSSigner{keyARN: resolvedARN, priv: priv},
	})
	if err != nil {
		t.Fatalf("SignCoAPayload(KMS): %v", err)
	}
	if sig.KeyID != resolvedARN || sig.PublicKey == nil || sig.PublicKey.KeyID != resolvedARN {
		t.Fatalf("unexpected KMS signature result: %+v", sig)
	}
	if !VerifyCoASignature(VerifyCoAInput{
		Canonical:     canonical,
		SignatureB64:  sig.SignatureB64,
		Algorithm:     sig.Algorithm,
		KeyID:         sig.KeyID,
		PublicKeySPKI: sig.PublicKey.SPKIB64,
		IsProduction:  true,
	}) {
		t.Fatal("offline verification of KMS seal failed")
	}
	// Missing public key fails closed
	if VerifyCoASignature(VerifyCoAInput{
		Canonical:    canonical,
		SignatureB64: sig.SignatureB64,
		Algorithm:    sig.Algorithm,
		KeyID:        sig.KeyID,
		IsProduction: true,
	}) {
		t.Fatal("expected verification without SPKI to fail closed")
	}
}
