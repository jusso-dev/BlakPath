package tenantcrypto

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jusso-dev/BlakPath/backend/internal/config"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
)

const defaultTestDSN = "postgres://blakpath:blakpath@127.0.0.1:5432/blakpath"

func openTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = defaultTestDSN
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	cfg := &config.Config{
		DatabaseURL:     dsn,
		DatabasePoolMax: 4,
	}
	pool, err := db.NewPool(ctx, cfg, db.RoleWeb)
	if err != nil {
		t.Skipf("Postgres not reachable at %s: %v", dsn, err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func newTestLocalProvider(t *testing.T) *crypto.LocalKeyProvider {
	t.Helper()
	p, err := crypto.NewLocalKeyProvider(crypto.DevLocalKey)
	if err != nil {
		t.Fatalf("NewLocalKeyProvider: %v", err)
	}
	return p
}

func newFreshDEKCache(t *testing.T) *crypto.DEKCache {
	t.Helper()
	c, err := crypto.NewDEKCache(crypto.DEKCacheOptions{
		TTL:        time.Minute,
		MaxUses:    16,
		MaxEntries: 64,
	})
	if err != nil {
		t.Fatalf("NewDEKCache: %v", err)
	}
	return c
}

// seedEphemeralOrg creates an isolated organisation (and optional organisation_keys row)
// that is automatically deleted on test cleanup.
func seedEphemeralOrg(t *testing.T, pool *pgxpool.Pool, keyStatus, keyARN string) string {
	t.Helper()
	ctx := context.Background()
	orgID := db.NewUUIDv7()
	slug := "tc-test-" + orgID

	if _, err := pool.Exec(ctx, `
		INSERT INTO organisations (id, legal_name, slug, status)
		VALUES ($1, $2, $3, 'active')
	`, orgID, "TenantCrypto Test Org "+orgID[:8], slug); err != nil {
		t.Fatalf("insert ephemeral organisation: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = pool.Exec(cleanupCtx, `DELETE FROM organisations WHERE id = $1`, orgID)
	})

	if keyStatus != "" {
		if keyARN == "" {
			keyARN = crypto.DevTenantKeyARN
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO organisation_keys (id, organisation_id, custody_mode, kms_key_arn, key_version, status)
			VALUES ($1, $2, 'blakpath_managed', $3, 1, $4::organisation_key_status)
		`, db.NewUUIDv7(), orgID, keyARN, keyStatus); err != nil {
			t.Fatalf("insert ephemeral organisation_keys (status=%s): %v", keyStatus, err)
		}
	}
	return orgID
}

func TestLocalEnvelopeFieldAndOptionalRoundtrips(t *testing.T) {
	ctx := context.Background()
	provider := newTestLocalProvider(t)
	cache := newFreshDEKCache(t)
	orgA := db.NewUUIDv7()
	rowID := db.NewUUIDv7()

	scopeA, err := crypto.NewEnvelopeScope(crypto.EnvelopeScopeConfig{
		OrganisationID: orgA,
		KeyARN:         crypto.DevTenantKeyARN,
		KeyVersion:     1,
		Purpose:        "field",
		Provider:       provider,
		Cache:          cache,
	})
	if err != nil {
		t.Fatalf("NewEnvelopeScope: %v", err)
	}

	binding := crypto.FieldBinding{Table: "applications", Column: "applicant_name", RowID: rowID}
	plaintext := "Aunty Kirra Wiradjuri <sensitive&chars>"

	sealed, err := crypto.SealField(ctx, scopeA, binding, plaintext)
	if err != nil {
		t.Fatalf("SealField: %v", err)
	}
	if !crypto.IsEnvelopeString(sealed) || !strings.HasPrefix(sealed, `{"v":2,`) {
		t.Fatalf("expected v2 envelope prefix, got %q", sealed)
	}
	if strings.Contains(sealed, "Kirra") || strings.Contains(sealed, "Wiradjuri") {
		t.Fatalf("sealed envelope leaked plaintext: %q", sealed)
	}

	opened, err := crypto.OpenField(ctx, scopeA, binding, sealed)
	if err != nil {
		t.Fatalf("OpenField: %v", err)
	}
	if opened != plaintext {
		t.Fatalf("OpenField = %q, want %q", opened, plaintext)
	}

	// JSON roundtrip.
	type payload struct {
		Phone string   `json:"phone"`
		Tags  []string `json:"tags"`
	}
	jsonBinding := crypto.FieldBinding{Table: "form_responses", Column: "answers", RowID: rowID}
	want := payload{Phone: "+61 400 123 456", Tags: []string{"elder", "priority"}}
	sealedJSON, err := crypto.SealJSON(ctx, scopeA, jsonBinding, want)
	if err != nil {
		t.Fatalf("SealJSON: %v", err)
	}
	if strings.Contains(sealedJSON, "+61 400") {
		t.Fatalf("SealJSON leaked plaintext: %q", sealedJSON)
	}
	var got payload
	if err := crypto.OpenJSON(ctx, scopeA, jsonBinding, sealedJSON, &got); err != nil {
		t.Fatalf("OpenJSON: %v", err)
	}
	if got.Phone != want.Phone || len(got.Tags) != len(want.Tags) || got.Tags[0] != "elder" {
		t.Fatalf("OpenJSON = %+v, want %+v", got, want)
	}

	// Nil optional fields and legacy plaintext passthrough on Service without DB hit.
	svc := NewService(nil, &config.Config{NodeEnv: "test"}, provider)
	if svc.Provider() != provider {
		t.Fatal("Provider() did not return injected provider")
	}
	nilSealed, err := svc.SealOptionalField(ctx, orgA, "clients", "notes", rowID, nil)
	if err != nil || nilSealed != nil {
		t.Fatalf("SealOptionalField(nil) = (%v, %v), want (nil, nil)", nilSealed, err)
	}
	nilOpened, err := svc.OpenOptionalField(ctx, orgA, "clients", "notes", rowID, nil)
	if err != nil || nilOpened != nil {
		t.Fatalf("OpenOptionalField(nil) = (%v, %v), want (nil, nil)", nilOpened, err)
	}
	legacy, err := svc.OpenField(ctx, orgA, "clients", "notes", rowID, "legacy unencrypted note")
	if err != nil || legacy != "legacy unencrypted note" {
		t.Fatalf("OpenField(legacy) = (%q, %v), want verbatim legacy text", legacy, err)
	}
	var emptyDest map[string]any
	if err := svc.OpenJSON(ctx, orgA, "clients", "meta", rowID, nil, &emptyDest); err != nil {
		t.Fatalf("OpenJSON(nil) = %v, want nil", err)
	}
}

func TestCrossTenantAADv2IsolationSameLocalKey(t *testing.T) {
	ctx := context.Background()
	// Both orgs share the exact same LocalKeyProvider root AND the exact same KMS ARN.
	provider := newTestLocalProvider(t)
	cache := newFreshDEKCache(t)
	orgA := db.NewUUIDv7()
	orgB := db.NewUUIDv7()
	rowID := db.NewUUIDv7()

	scopeA, err := crypto.NewEnvelopeScope(crypto.EnvelopeScopeConfig{
		OrganisationID: orgA,
		KeyARN:         crypto.DevTenantKeyARN,
		KeyVersion:     1,
		Purpose:        "field",
		Provider:       provider,
		Cache:          cache,
	})
	if err != nil {
		t.Fatalf("NewEnvelopeScope(orgA): %v", err)
	}
	scopeB, err := crypto.NewEnvelopeScope(crypto.EnvelopeScopeConfig{
		OrganisationID: orgB,
		KeyARN:         crypto.DevTenantKeyARN,
		KeyVersion:     1,
		Purpose:        "field",
		Provider:       provider,
		Cache:          cache,
	})
	if err != nil {
		t.Fatalf("NewEnvelopeScope(orgB): %v", err)
	}

	binding := crypto.FieldBinding{Table: "applications", Column: "applicant_name", RowID: rowID}
	sealed, err := crypto.SealField(ctx, scopeA, binding, "Top Secret Org A Applicant")
	if err != nil {
		t.Fatalf("SealField(orgA): %v", err)
	}

	// Direct cross-tenant open MUST fail.
	if opened, err := crypto.OpenField(ctx, scopeB, binding, sealed); err == nil {
		t.Fatalf("cross-tenant OpenField unexpectedly succeeded with %q", opened)
	}

	// Even if an attacker rewrites the unauthenticated JSON envelope ctx.org_id to orgB,
	// decryption MUST still fail because both the wrapped DEK encryption context AND
	// AES-256-GCM AAD v2 cryptographically bind org_id.
	var env crypto.EncryptedFieldV2
	if err := json.Unmarshal([]byte(sealed), &env); err != nil {
		t.Fatalf("unmarshal envelope: %v", err)
	}
	env.Ctx.OrgID = orgB
	forged, err := crypto.SerializeEnvelope(env)
	if err != nil {
		t.Fatalf("SerializeEnvelope: %v", err)
	}
	if opened, err := crypto.OpenField(ctx, scopeB, binding, forged); err == nil {
		t.Fatalf("forged ctx.org_id OpenField unexpectedly succeeded with %q", opened)
	}
}

func TestCrossTableColumnRecordAADBinding(t *testing.T) {
	ctx := context.Background()
	provider := newTestLocalProvider(t)
	cache := newFreshDEKCache(t)
	orgA := db.NewUUIDv7()
	id1 := db.NewUUIDv7()
	id2 := db.NewUUIDv7()

	scopeA, err := crypto.NewEnvelopeScope(crypto.EnvelopeScopeConfig{
		OrganisationID: orgA,
		KeyARN:         crypto.DevTenantKeyARN,
		KeyVersion:     1,
		Purpose:        "field",
		Provider:       provider,
		Cache:          cache,
	})
	if err != nil {
		t.Fatalf("NewEnvelopeScope: %v", err)
	}

	origBinding := crypto.FieldBinding{Table: "tableA", Column: "colA", RowID: id1}
	sealed, err := crypto.SealField(ctx, scopeA, origBinding, "bound secret value")
	if err != nil {
		t.Fatalf("SealField: %v", err)
	}

	// Sanity check: exact binding succeeds.
	got, err := crypto.OpenField(ctx, scopeA, origBinding, sealed)
	if err != nil || got != "bound secret value" {
		t.Fatalf("exact binding failed: got=%q err=%v", got, err)
	}

	// Mismatched table, column, or record ID MUST fail AES-GCM authentication.
	mismatches := []struct {
		name    string
		binding crypto.FieldBinding
	}{
		{"different_table", crypto.FieldBinding{Table: "tableB", Column: "colA", RowID: id1}},
		{"different_column", crypto.FieldBinding{Table: "tableA", Column: "colB", RowID: id1}},
		{"different_record_id", crypto.FieldBinding{Table: "tableA", Column: "colA", RowID: id2}},
		{"prefix_collision_attack", crypto.FieldBinding{Table: "table", Column: "AcolA", RowID: id1}},
	}
	for _, tc := range mismatches {
		t.Run(tc.name, func(t *testing.T) {
			if pt, err := crypto.OpenField(ctx, scopeA, tc.binding, sealed); err == nil {
				t.Fatalf("OpenField succeeded with mismatched %s binding: got %q", tc.name, pt)
			}
		})
	}
}

func TestBlindIndexCrossOrgIsolation(t *testing.T) {
	ctx := context.Background()
	provider := newTestLocalProvider(t)
	orgA := db.NewUUIDv7()
	orgB := db.NewUUIDv7()

	ctxA := crypto.EncryptionContext{OrgID: orgA, Purpose: crypto.BlindIndexPurpose}.ToMap()
	ctxB := crypto.EncryptionContext{OrgID: orgB, Purpose: crypto.BlindIndexPurpose}.ToMap()

	genA, err := provider.GenerateDataKey(ctx, crypto.DevTenantKeyARN, ctxA)
	if err != nil {
		t.Fatalf("GenerateDataKey(orgA): %v", err)
	}
	defer crypto.ZeroBytes(genA.Plaintext)

	genB, err := provider.GenerateDataKey(ctx, crypto.DevTenantKeyARN, ctxB)
	if err != nil {
		t.Fatalf("GenerateDataKey(orgB): %v", err)
	}
	defer crypto.ZeroBytes(genB.Plaintext)

	// Org B MUST NOT be able to unwrap org A's blind-index DEK.
	if _, err := provider.DecryptDataKey(ctx, crypto.DevTenantKeyARN, genA.CiphertextBlob, ctxB); err == nil {
		t.Fatal("orgB unexpectedly unwrapped orgA blind-index DEK")
	}

	plaintext := "  Jane   Doe  "
	idxA := crypto.BlindIndex(genA.Plaintext, plaintext)
	idxB := crypto.BlindIndex(genB.Plaintext, plaintext)
	if idxA == "" || idxB == "" {
		t.Fatalf("expected non-empty blind indexes, got %q and %q", idxA, idxB)
	}
	if idxA == idxB {
		t.Fatalf("blind index collided across orgs: %q", idxA)
	}
	// Normalisation determinism within the same org.
	if idxA != crypto.BlindIndex(genA.Plaintext, "jane doe") {
		t.Fatal("blind index should be deterministic for normalised equivalent plaintext within same org")
	}

	// Token blind indexes MUST also be completely disjoint across orgs.
	toksA := crypto.BlindIndexTokens(genA.Plaintext, "Jane Marie Doe")
	toksB := crypto.BlindIndexTokens(genB.Plaintext, "Jane Marie Doe")
	setA := make(map[string]struct{}, len(toksA))
	for _, tok := range toksA {
		setA[tok] = struct{}{}
	}
	for _, tok := range toksB {
		if _, dup := setA[tok]; dup {
			t.Fatalf("blind index token leaked/collided across orgs: %q", tok)
		}
	}
}

func TestKeyUnavailabilityAndRevocationFailClosed(t *testing.T) {
	ctx := context.Background()

	t.Run("production_nil_provider_fails_closed", func(t *testing.T) {
		// In production, setting ENCRYPTION_LOCAL_KEY forces NewKeyProviderFromEnv to refuse
		// and NewService must leave provider == nil (never falling back to DevLocalKey).
		t.Setenv("ENCRYPTION_LOCAL_KEY", base64.StdEncoding.EncodeToString(crypto.DevLocalKey))
		svc := NewService(nil, &config.Config{NodeEnv: "production"}, nil)
		if svc.Provider() != nil {
			t.Fatal("expected nil provider in production when ENCRYPTION_LOCAL_KEY is set")
		}

		orgID := db.NewUUIDv7()
		rowID := db.NewUUIDv7()
		sampleEnv := `{"v":2,"kid":"arn:aws:kms:ap-southeast-2:000000000000:key/tenant-local#1","ctx":{"org_id":"` + orgID + `","purpose":"field"},"iv":"AAAAAAAAAAAAAAAA","tag":"AAAAAAAAAAAAAAAAAAAAAA==","wrappedDek":"AAAA","ciphertext":"AAAA"}`

		if _, err := svc.ScopeForOrganisation(ctx, orgID); !errors.Is(err, db.ErrTenantKeyUnavailable()) {
			t.Fatalf("ScopeForOrganisation = %v, want ErrTenantKeyUnavailable", err)
		}
		if _, err := svc.SealField(ctx, orgID, "applications", "applicant_name", rowID, "secret"); !errors.Is(err, db.ErrTenantKeyUnavailable()) {
			t.Fatalf("SealField = %v, want ErrTenantKeyUnavailable", err)
		}
		if pt, err := svc.OpenField(ctx, orgID, "applications", "applicant_name", rowID, sampleEnv); !errors.Is(err, db.ErrTenantKeyUnavailable()) || pt != "" {
			t.Fatalf("OpenField = (%q, %v), want (\"\", ErrTenantKeyUnavailable)", pt, err)
		}
		val := "optional secret"
		if _, err := svc.SealOptionalField(ctx, orgID, "applications", "notes", rowID, &val); !errors.Is(err, db.ErrTenantKeyUnavailable()) {
			t.Fatalf("SealOptionalField = %v, want ErrTenantKeyUnavailable", err)
		}
		if _, err := svc.OpenOptionalField(ctx, orgID, "applications", "notes", rowID, &sampleEnv); !errors.Is(err, db.ErrTenantKeyUnavailable()) {
			t.Fatalf("OpenOptionalField = %v, want ErrTenantKeyUnavailable", err)
		}
		if _, err := svc.SealJSON(ctx, orgID, "applications", "meta", rowID, map[string]string{"a": "b"}); !errors.Is(err, db.ErrTenantKeyUnavailable()) {
			t.Fatalf("SealJSON = %v, want ErrTenantKeyUnavailable", err)
		}
		var dest map[string]string
		if err := svc.OpenJSON(ctx, orgID, "applications", "meta", rowID, []byte(sampleEnv), &dest); !errors.Is(err, db.ErrTenantKeyUnavailable()) {
			t.Fatalf("OpenJSON = %v, want ErrTenantKeyUnavailable", err)
		}
		if _, err := svc.BlindIndexKey(ctx, orgID); !errors.Is(err, db.ErrTenantKeyUnavailable()) {
			t.Fatalf("BlindIndexKey = %v, want ErrTenantKeyUnavailable", err)
		}
	})

	t.Run("provider_disabled_and_deleted_key_fails_closed", func(t *testing.T) {
		provider := newTestLocalProvider(t)
		cache := newFreshDEKCache(t)
		orgID := db.NewUUIDv7()
		rowID := db.NewUUIDv7()
		keyARN := "arn:aws:kms:ap-southeast-2:123456789012:key/org-revocation-test"

		var unavailableCallbacks int
		scope, err := crypto.NewEnvelopeScope(crypto.EnvelopeScopeConfig{
			OrganisationID: orgID,
			KeyARN:         keyARN,
			KeyVersion:     1,
			Purpose:        "field",
			Provider:       provider,
			Cache:          cache,
			OnUnavailable: func(_ context.Context, _ string) {
				unavailableCallbacks++
				cache.EvictOrganisation(orgID)
			},
		})
		if err != nil {
			t.Fatalf("NewEnvelopeScope: %v", err)
		}

		binding := crypto.FieldBinding{Table: "clients", Column: "display_name", RowID: rowID}
		sealed, err := crypto.SealField(ctx, scope, binding, "Protected Name")
		if err != nil {
			t.Fatalf("SealField before disable: %v", err)
		}

		for _, reason := range []string{"disabled", "deleted"} {
			if err := provider.DisableKey(keyARN, reason); err != nil {
				t.Fatalf("DisableKey(%s): %v", reason, err)
			}
			cache.EvictOrganisation(orgID)

			// Seal MUST fail closed with *crypto.TenantKeyUnavailableError.
			if _, err := crypto.SealField(ctx, scope, binding, "New Secret"); err == nil {
				t.Fatalf("SealField succeeded while key was %s", reason)
			} else {
				var unavail *crypto.TenantKeyUnavailableError
				if !errors.As(err, &unavail) || unavail.OrganisationID != orgID || unavail.HTTPStatus != 503 {
					t.Fatalf("SealField(%s) err = %T (%v), want *crypto.TenantKeyUnavailableError(503)", reason, err, err)
				}
			}

			// Open MUST fail closed (never returning ciphertext or plaintext).
			if pt, err := crypto.OpenField(ctx, scope, binding, sealed); err == nil || pt != "" {
				t.Fatalf("OpenField(%s) = (%q, %v), want empty plaintext and error", reason, pt, err)
			} else {
				var unavail *crypto.TenantKeyUnavailableError
				if !errors.As(err, &unavail) || unavail.OrganisationID != orgID {
					t.Fatalf("OpenField(%s) err = %T (%v), want *crypto.TenantKeyUnavailableError", reason, err, err)
				}
			}
		}

		if unavailableCallbacks < 4 {
			t.Fatalf("expected OnUnavailable callback on each KMS denial, got %d", unavailableCallbacks)
		}

		// Re-enabling restores decryption.
		provider.EnableKey(keyARN)
		restored, err := crypto.OpenField(ctx, scope, binding, sealed)
		if err != nil || restored != "Protected Name" {
			t.Fatalf("OpenField after EnableKey = (%q, %v), want Protected Name", restored, err)
		}
	})
}

func TestServicePostgresIntegration(t *testing.T) {
	pool := openTestPool(t)
	ctx := context.Background()
	provider := newTestLocalProvider(t)
	svc := NewService(pool, &config.Config{NodeEnv: "test"}, provider)

	orgA := seedEphemeralOrg(t, pool, "active", crypto.DevTenantKeyARN)
	orgB := seedEphemeralOrg(t, pool, "active", crypto.DevTenantKeyARN)
	t.Cleanup(func() {
		svc.EvictOrganisation(orgA)
		svc.EvictOrganisation(orgB)
	})

	t.Run("service_seal_open_fields_optional_and_json", func(t *testing.T) {
		rowID := db.NewUUIDv7()
		sealed, err := svc.SealField(ctx, orgA, "applications", "applicant_name", rowID, "Service Roundtrip Value")
		if err != nil {
			t.Fatalf("Service.SealField: %v", err)
		}
		opened, err := svc.OpenField(ctx, orgA, "applications", "applicant_name", rowID, sealed)
		if err != nil || opened != "Service Roundtrip Value" {
			t.Fatalf("Service.OpenField = (%q, %v)", opened, err)
		}

		optIn := "Optional Email <test@example.org>"
		sealedOpt, err := svc.SealOptionalField(ctx, orgA, "clients", "contact_email", rowID, &optIn)
		if err != nil || sealedOpt == nil {
			t.Fatalf("Service.SealOptionalField: (%v, %v)", sealedOpt, err)
		}
		openedOpt, err := svc.OpenOptionalField(ctx, orgA, "clients", "contact_email", rowID, sealedOpt)
		if err != nil || openedOpt == nil || *openedOpt != optIn {
			t.Fatalf("Service.OpenOptionalField = (%v, %v), want %q", openedOpt, err, optIn)
		}

		sealedJSON, err := svc.SealJSON(ctx, orgA, "form_responses", "answers", rowID, map[string]string{"q1": "yes"})
		if err != nil {
			t.Fatalf("Service.SealJSON: %v", err)
		}
		var out map[string]string
		if err := svc.OpenJSON(ctx, orgA, "form_responses", "answers", rowID, []byte(sealedJSON), &out); err != nil {
			t.Fatalf("Service.OpenJSON: %v", err)
		}
		if out["q1"] != "yes" {
			t.Fatalf("Service.OpenJSON out = %v", out)
		}

		// Cross-tenant and cross-binding refusal via Service.
		if _, err := svc.OpenField(ctx, orgB, "applications", "applicant_name", rowID, sealed); err == nil {
			t.Fatal("Service.OpenField allowed orgB to decrypt orgA ciphertext")
		}
		if _, err := svc.OpenField(ctx, orgA, "clients", "applicant_name", rowID, sealed); err == nil {
			t.Fatal("Service.OpenField allowed wrong table")
		}
		if _, err := svc.OpenField(ctx, orgA, "applications", "other_col", rowID, sealed); err == nil {
			t.Fatal("Service.OpenField allowed wrong column")
		}
		if _, err := svc.OpenField(ctx, orgA, "applications", "applicant_name", db.NewUUIDv7(), sealed); err == nil {
			t.Fatal("Service.OpenField allowed wrong record ID")
		}
	})

	t.Run("service_blind_index_persistence_and_isolation", func(t *testing.T) {
		keyA1, err := svc.BlindIndexKey(ctx, orgA)
		if err != nil {
			t.Fatalf("BlindIndexKey(orgA) first call: %v", err)
		}
		defer crypto.ZeroBytes(keyA1)

		// Second call must decrypt the CAS-persisted wrapped DEK and return identical key bytes.
		keyA2, err := svc.BlindIndexKey(ctx, orgA)
		if err != nil {
			t.Fatalf("BlindIndexKey(orgA) reload: %v", err)
		}
		defer crypto.ZeroBytes(keyA2)

		keyB, err := svc.BlindIndexKey(ctx, orgB)
		if err != nil {
			t.Fatalf("BlindIndexKey(orgB): %v", err)
		}
		defer crypto.ZeroBytes(keyB)

		if crypto.BlindIndex(keyA1, "Same Applicant") != crypto.BlindIndex(keyA2, "Same Applicant") {
			t.Fatal("persisted BlindIndexKey did not reproduce identical digest on reload")
		}
		if crypto.BlindIndex(keyA1, "Same Applicant") == crypto.BlindIndex(keyB, "Same Applicant") {
			t.Fatal("BlindIndex collided between orgA and orgB")
		}
	})

	t.Run("service_locked_unavailable_and_missing_key_statuses", func(t *testing.T) {
		rowID := db.NewUUIDv7()

		for _, status := range []string{"disabled", "pending_deletion", "pending_validation"} {
			t.Run("status_"+status, func(t *testing.T) {
				lockedOrg := seedEphemeralOrg(t, pool, status, crypto.DevTenantKeyARN)
				if _, err := svc.RequireActiveKey(ctx, lockedOrg); !errors.Is(err, db.ErrTenantKeyLocked()) {
					t.Fatalf("RequireActiveKey(%s) = %v, want ErrTenantKeyLocked(423)", status, err)
				}
				if _, err := svc.ScopeForOrganisation(ctx, lockedOrg); !errors.Is(err, db.ErrTenantKeyLocked()) {
					t.Fatalf("ScopeForOrganisation(%s) = %v, want ErrTenantKeyLocked(423)", status, err)
				}
				if _, err := svc.SealField(ctx, lockedOrg, "applications", "applicant_name", rowID, "secret"); !errors.Is(err, db.ErrTenantKeyLocked()) {
					t.Fatalf("SealField(%s) = %v, want ErrTenantKeyLocked(423)", status, err)
				}
				if _, err := svc.BlindIndexKey(ctx, lockedOrg); !errors.Is(err, db.ErrTenantKeyLocked()) {
					t.Fatalf("BlindIndexKey(%s) = %v, want ErrTenantKeyLocked(423)", status, err)
				}
				appErr, ok := db.AsAppError(func() error { _, e := svc.ScopeForOrganisation(ctx, lockedOrg); return e }())
				if !ok || appErr.HTTPStatus != 423 || appErr.Code != "TENANT_KEY_LOCKED" {
					t.Fatalf("unexpected AppError for %s: %+v", status, appErr)
				}
			})
		}

		t.Run("status_unavailable", func(t *testing.T) {
			unavailOrg := seedEphemeralOrg(t, pool, "unavailable", crypto.DevTenantKeyARN)
			if _, err := svc.RequireActiveKey(ctx, unavailOrg); !errors.Is(err, db.ErrTenantKeyUnavailable()) {
				t.Fatalf("RequireActiveKey(unavailable) = %v, want ErrTenantKeyUnavailable(503)", err)
			}
			if _, err := svc.ScopeForOrganisation(ctx, unavailOrg); !errors.Is(err, db.ErrTenantKeyUnavailable()) {
				t.Fatalf("ScopeForOrganisation(unavailable) = %v, want ErrTenantKeyUnavailable(503)", err)
			}
			if _, err := svc.BlindIndexKey(ctx, unavailOrg); !errors.Is(err, db.ErrTenantKeyUnavailable()) {
				t.Fatalf("BlindIndexKey(unavailable) = %v, want ErrTenantKeyUnavailable(503)", err)
			}
		})

		t.Run("missing_key_row_fails_closed_in_production", func(t *testing.T) {
			noKeyOrg := seedEphemeralOrg(t, pool, "", "")
			prodSvc := NewService(pool, &config.Config{NodeEnv: "production"}, provider)
			if _, err := prodSvc.RequireActiveKey(ctx, noKeyOrg); !errors.Is(err, db.ErrTenantKeyUnavailable()) {
				t.Fatalf("prod RequireActiveKey(missing) = %v, want ErrTenantKeyUnavailable(503)", err)
			}
			if _, err := prodSvc.ScopeForOrganisation(ctx, noKeyOrg); !errors.Is(err, db.ErrTenantKeyUnavailable()) {
				t.Fatalf("prod ScopeForOrganisation(missing) = %v, want ErrTenantKeyUnavailable(503)", err)
			}
			if _, err := prodSvc.BlindIndexKey(ctx, noKeyOrg); !errors.Is(err, db.ErrTenantKeyUnavailable()) {
				t.Fatalf("prod BlindIndexKey(missing) = %v, want ErrTenantKeyUnavailable(503)", err)
			}
		})
	})
}
