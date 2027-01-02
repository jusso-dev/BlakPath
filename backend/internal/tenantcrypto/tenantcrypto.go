// Package tenantcrypto resolves tenant encryption scopes, blind-index HMAC keys,
// and active-key custody checks backed by the `organisation_keys` table.
package tenantcrypto

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jusso-dev/BlakPath/backend/internal/config"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
)

// KeyRow holds the active custody material for one organisation.
type KeyRow struct {
	ID                   string
	OrganisationID       string
	CustodyMode          string
	KMSKeyARN            string
	KeyVersion           int
	PreviousKMSKeyARN    *string
	PreviousKeyVersion   *int
	Status               string
	BlindIndexWrappedDEK *string
}

// Service manages tenant envelope scopes, blind-index keys, and storage key checks.
type Service struct {
	pool     *pgxpool.Pool
	cfg      *config.Config
	provider crypto.KeyProvider
	cache    *crypto.DEKCache
}

// NewService constructs a tenant crypto service from the shared pool and config.
func NewService(pool *pgxpool.Pool, cfg *config.Config, provider crypto.KeyProvider) *Service {
	if provider == nil {
		var err error
		provider, err = crypto.NewKeyProviderFromEnv(context.Background(), cfg.IsProduction())
		if err != nil {
			// Fallback to dev local key in non-production only; production must fail closed.
			if !cfg.IsProduction() {
				provider, _ = crypto.NewLocalKeyProvider(crypto.DevLocalKey)
			}
		}
	}
	return &Service{
		pool:     pool,
		cfg:      cfg,
		provider: provider,
		cache:    crypto.SharedDEKCache(),
	}
}

// Provider returns the underlying key provider.
func (s *Service) Provider() crypto.KeyProvider {
	return s.provider
}

// EvictOrganisation removes all cached DEKs for an organisation.
func (s *Service) EvictOrganisation(orgID string) {
	if s.cache != nil {
		s.cache.EvictOrganisation(orgID)
	}
}

// LoadKeyRow reads the organisation_keys row for orgID. Returns (nil, nil) if none exists.
func (s *Service) LoadKeyRow(ctx context.Context, orgID string) (*KeyRow, error) {
	var row KeyRow
	err := db.ScopeFor(s.pool, orgID).QueryRow(ctx, `
		SELECT id, organisation_id, custody_mode, kms_key_arn, key_version,
		       previous_kms_key_arn, previous_key_version, status, blind_index_wrapped_dek
		FROM organisation_keys
		WHERE organisation_id = $1
		LIMIT 1
	`, orgID).Scan(
		&row.ID, &row.OrganisationID, &row.CustodyMode, &row.KMSKeyARN, &row.KeyVersion,
		&row.PreviousKMSKeyARN, &row.PreviousKeyVersion, &row.Status, &row.BlindIndexWrappedDEK,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// RequireActiveKey implements storage.TenantKeyChecker and enforces active key custody.
func (s *Service) RequireActiveKey(ctx context.Context, orgID string) (string, error) {
	row, err := s.LoadKeyRow(ctx, orgID)
	if err != nil {
		return "", err
	}
	if row == nil {
		// In dev/test when an org has not yet enrolled a row, fall back to synthetic local ARN.
		if !s.cfg.IsProduction() {
			return crypto.DevTenantKeyARN, nil
		}
		return "", db.ErrTenantKeyUnavailable()
	}
	switch row.Status {
	case "active":
		return row.KMSKeyARN, nil
	case "disabled", "pending_deletion", "pending_validation":
		return "", db.ErrTenantKeyLocked()
	default:
		return "", db.ErrTenantKeyUnavailable()
	}
}

// ScopeForOrganisation returns a ready-to-use EnvelopeScope for sealing and opening fields.
func (s *Service) ScopeForOrganisation(ctx context.Context, orgID string) (*crypto.EnvelopeScope, error) {
	if s.provider == nil {
		return nil, db.ErrTenantKeyUnavailable()
	}
	row, err := s.LoadKeyRow(ctx, orgID)
	if err != nil {
		return nil, err
	}
	var kmsKeyARN, prevARN string
	keyVersion := 1
	if row == nil {
		if s.cfg.IsProduction() {
			return nil, db.ErrTenantKeyUnavailable()
		}
		kmsKeyARN = crypto.DevTenantKeyARN
	} else {
		switch row.Status {
		case "active":
			kmsKeyARN = row.KMSKeyARN
			keyVersion = row.KeyVersion
			if row.PreviousKMSKeyARN != nil {
				prevARN = *row.PreviousKMSKeyARN
			}
		case "disabled", "pending_deletion", "pending_validation":
			return nil, db.ErrTenantKeyLocked()
		default:
			return nil, db.ErrTenantKeyUnavailable()
		}
	}
	return crypto.NewEnvelopeScope(crypto.EnvelopeScopeConfig{
		OrganisationID: orgID,
		KeyARN:         kmsKeyARN,
		KeyVersion:     keyVersion,
		PreviousKeyARN: prevARN,
		Purpose:        "field",
		Provider:       s.provider,
		Cache:          s.cache,
		MasterKeyB64:   s.cfg.EncryptionMasterKey,
		OnUnavailable: func(_ context.Context, _ string) {
			s.EvictOrganisation(orgID)
		},
	})
}

// SealField encrypts a single text column for an organisation.
func (s *Service) SealField(ctx context.Context, orgID, table, col, rowID, plaintext string) (string, error) {
	scope, err := s.ScopeForOrganisation(ctx, orgID)
	if err != nil {
		return "", err
	}
	return crypto.SealField(ctx, scope, crypto.FieldBinding{Table: table, Column: col, RowID: rowID}, plaintext)
}

// OpenField decrypts a single text column (or returns legacy plaintext verbatim).
func (s *Service) OpenField(ctx context.Context, orgID, table, col, rowID, stored string) (string, error) {
	if !crypto.IsEnvelopeString(stored) {
		return stored, nil
	}
	scope, err := s.ScopeForOrganisation(ctx, orgID)
	if err != nil {
		return "", err
	}
	return crypto.OpenField(ctx, scope, crypto.FieldBinding{Table: table, Column: col, RowID: rowID}, stored)
}

// SealOptionalField seals a nullable text column.
func (s *Service) SealOptionalField(ctx context.Context, orgID, table, col, rowID string, val *string) (*string, error) {
	if val == nil {
		return nil, nil
	}
	sealed, err := s.SealField(ctx, orgID, table, col, rowID, *val)
	if err != nil {
		return nil, err
	}
	return &sealed, nil
}

// OpenOptionalField opens a nullable text column.
func (s *Service) OpenOptionalField(ctx context.Context, orgID, table, col, rowID string, stored *string) (*string, error) {
	if stored == nil {
		return nil, nil
	}
	opened, err := s.OpenField(ctx, orgID, table, col, rowID, *stored)
	if err != nil {
		return nil, err
	}
	return &opened, nil
}

// SealJSON encrypts a JSON value for a JSONB column.
func (s *Service) SealJSON(ctx context.Context, orgID, table, col, rowID string, value any) (string, error) {
	scope, err := s.ScopeForOrganisation(ctx, orgID)
	if err != nil {
		return "", err
	}
	return crypto.SealJSON(ctx, scope, crypto.FieldBinding{Table: table, Column: col, RowID: rowID}, value)
}

// OpenJSON decrypts a JSONB column value into dest.
func (s *Service) OpenJSON(ctx context.Context, orgID, table, col, rowID string, raw []byte, dest any) error {
	if len(raw) == 0 {
		return nil
	}
	scope, err := s.ScopeForOrganisation(ctx, orgID)
	if err != nil {
		return err
	}
	return crypto.OpenJSON(ctx, scope, crypto.FieldBinding{Table: table, Column: col, RowID: rowID}, string(raw), dest)
}

// BlindIndexKey returns the 32-byte HMAC key for an organisation's blind indexes,
// lazily generating and persisting it via CAS if absent.
func (s *Service) BlindIndexKey(ctx context.Context, orgID string) ([]byte, error) {
	if s.provider == nil {
		return nil, db.ErrTenantKeyUnavailable()
	}
	row, err := s.LoadKeyRow(ctx, orgID)
	if err != nil {
		return nil, err
	}
	encCtx := crypto.EncryptionContext{OrgID: orgID, Purpose: crypto.BlindIndexPurpose}.ToMap()
	if row == nil {
		if s.cfg.IsProduction() {
			return nil, db.ErrTenantKeyUnavailable()
		}
		// Deterministic dev fallback only if organisation_keys row is absent.
		gen, err := s.provider.GenerateDataKey(ctx, crypto.DevTenantKeyARN, encCtx)
		if err != nil {
			return nil, err
		}
		return gen.Plaintext, nil
	}
	if row.Status != "active" {
		if row.Status == "disabled" || row.Status == "pending_deletion" || row.Status == "pending_validation" {
			return nil, db.ErrTenantKeyLocked()
		}
		return nil, db.ErrTenantKeyUnavailable()
	}
	if row.BlindIndexWrappedDEK != nil && *row.BlindIndexWrappedDEK != "" {
		wrapped, err := base64.StdEncoding.DecodeString(*row.BlindIndexWrappedDEK)
		if err != nil {
			return nil, fmt.Errorf("decode blind_index_wrapped_dek: %w", err)
		}
		return s.provider.DecryptDataKey(ctx, row.KMSKeyARN, wrapped, encCtx)
	}
	gen, err := s.provider.GenerateDataKey(ctx, row.KMSKeyARN, encCtx)
	if err != nil {
		return nil, err
	}
	wrappedB64 := base64.StdEncoding.EncodeToString(gen.CiphertextBlob)
	tag, err := db.ScopeFor(s.pool, orgID).Exec(ctx, `
		UPDATE organisation_keys
		SET blind_index_wrapped_dek = $1, updated_at = now()
		WHERE organisation_id = $2 AND blind_index_wrapped_dek IS NULL
	`, wrappedB64, orgID)
	if err != nil {
		crypto.ZeroBytes(gen.Plaintext)
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		// Another request won the CAS; re-read and decrypt the winner's wrapped key.
		crypto.ZeroBytes(gen.Plaintext)
		reloaded, err := s.LoadKeyRow(ctx, orgID)
		if err != nil || reloaded == nil || reloaded.BlindIndexWrappedDEK == nil {
			return nil, fmt.Errorf("reload blind_index_wrapped_dek: %w", err)
		}
		wrapped, err := base64.StdEncoding.DecodeString(*reloaded.BlindIndexWrappedDEK)
		if err != nil {
			return nil, err
		}
		return s.provider.DecryptDataKey(ctx, reloaded.KMSKeyARN, wrapped, encCtx)
	}
	return gen.Plaintext, nil
}
