package tenancy

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
)

const (
	keyValidationPurpose    = "key_validation"
	keyHealthPurpose        = "key_health"
	keyHandshakeNegativeOrg = "blakpath-handshake-negative"
)

type publicOrganisationKey struct {
	CustodyMode       string     `json:"custodyMode"`
	KMSKeyARN         string     `json:"kmsKeyArn"`
	KeyVersion        int        `json:"keyVersion"`
	Status            string     `json:"status"`
	ValidationStatus  string     `json:"validationStatus"`
	ValidationFailure *string    `json:"validationFailure"`
	ValidatedAt       *time.Time `json:"validatedAt"`
	LastHealthAt      *time.Time `json:"lastHealthAt"`
	LastHealthState   *string    `json:"lastHealthState"`
	Escrow            bool       `json:"escrow"`
}

type orgKeyRecord struct {
	ID                     string
	OrganisationID         string
	CustodyMode            string
	KMSKeyARN              string
	KeyVersion             int
	Status                 string
	ValidationStatus       string
	ValidationFailure      *string
	ValidatedAt            *time.Time
	LastHealthAt           *time.Time
	LastHealthState        *string
	Escrow                 bool
	EscrowConsentReference *string
	EscrowPackageDigest    *string
}

func (r *orgKeyRecord) toPublic() publicOrganisationKey {
	return publicOrganisationKey{
		CustodyMode:       r.CustodyMode,
		KMSKeyARN:         r.KMSKeyARN,
		KeyVersion:        r.KeyVersion,
		Status:            r.Status,
		ValidationStatus:  r.ValidationStatus,
		ValidationFailure: r.ValidationFailure,
		ValidatedAt:       r.ValidatedAt,
		LastHealthAt:      r.LastHealthAt,
		LastHealthState:   r.LastHealthState,
		Escrow:            r.Escrow,
	}
}

func (r *orgKeyRecord) auditMeta() *audit.MetaInput {
	return &audit.MetaInput{
		Data: map[string]any{
			"organisationId":         r.OrganisationID,
			"custodyMode":            r.CustodyMode,
			"keyVersion":             r.KeyVersion,
			"status":                 r.Status,
			"validationStatus":       r.ValidationStatus,
			"escrow":                 r.Escrow,
			"escrowConsentReference": r.EscrowConsentReference,
			"escrowPackageDigest":    r.EscrowPackageDigest,
			"kmsKeyArn":              r.KMSKeyARN,
		},
		Allow: []string{
			"organisationId", "custodyMode", "keyVersion", "status",
			"validationStatus", "escrow", "escrowConsentReference",
			"escrowPackageDigest", "kmsKeyArn",
		},
	}
}

func (h *Handler) loadOrgKeyRecord(ctx context.Context, exec db.DBTX, orgID string) (*orgKeyRecord, error) {
	var r orgKeyRecord
	err := exec.QueryRow(ctx, `
		SELECT id, organisation_id, custody_mode::text, kms_key_arn, key_version,
		       status::text, validation_status::text, validation_failure, validated_at,
		       last_health_at, last_health_state, escrow, escrow_consent_reference,
		       escrow_package_digest
		FROM organisation_keys
		WHERE organisation_id = $1
		LIMIT 1
	`, orgID).Scan(
		&r.ID, &r.OrganisationID, &r.CustodyMode, &r.KMSKeyARN, &r.KeyVersion,
		&r.Status, &r.ValidationStatus, &r.ValidationFailure, &r.ValidatedAt,
		&r.LastHealthAt, &r.LastHealthState, &r.Escrow, &r.EscrowConsentReference,
		&r.EscrowPackageDigest,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func (h *Handler) handleGetOrganisationKey(w http.ResponseWriter, r *http.Request) {
	tc, err := requirePerm(r.Context(), permissions.PermTenantConfigure)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	rec, err := h.loadOrgKeyRecord(r.Context(), h.Pool, tc.OrganisationID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if rec == nil {
		middleware.WriteJSON(w, http.StatusOK, map[string]any{"key": nil})
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"key": rec.toPublic()})
}

type localPolicyWrapper struct {
	inner crypto.KeyProvider
	orgID string
}

func (w *localPolicyWrapper) GenerateDataKey(ctx context.Context, keyARN string, encCtx map[string]string) (*crypto.GeneratedDataKey, error) {
	if encCtx["org_id"] != w.orgID {
		return nil, &crypto.KMSKeyAccessError{KMSError: "AccessDeniedException"}
	}
	return w.inner.GenerateDataKey(ctx, keyARN, encCtx)
}

func (w *localPolicyWrapper) DecryptDataKey(ctx context.Context, keyARN string, blob []byte, encCtx map[string]string) ([]byte, error) {
	return w.inner.DecryptDataKey(ctx, keyARN, blob, encCtx)
}

func (w *localPolicyWrapper) EncryptDataKey(ctx context.Context, keyARN string, dek []byte, encCtx map[string]string) ([]byte, error) {
	if encCtx["org_id"] != w.orgID {
		return nil, &crypto.KMSKeyAccessError{KMSError: "AccessDeniedException"}
	}
	return w.inner.EncryptDataKey(ctx, keyARN, dek, encCtx)
}

func runKeyHandshake(ctx context.Context, provider crypto.KeyProvider, keyARN, orgID string) (canaryB64 *string, failureCode *string) {
	fail := func(code string) (*string, *string) {
		return nil, &code
	}
	if provider == nil || orgID == keyHandshakeNegativeOrg {
		return fail("unexpected_error")
	}

	// Wrap LocalKeyProvider with per-org policy stand-in; real AWS KMS enforces its key policy directly.
	if _, isKMS := provider.(*crypto.KMSKeyProvider); !isKMS {
		provider = &localPolicyWrapper{inner: provider, orgID: orgID}
	}

	expectedCtx := map[string]string{"org_id": orgID, "purpose": keyValidationPurpose}
	foreignCtx := map[string]string{"org_id": keyHandshakeNegativeOrg, "purpose": keyValidationPurpose}

	gen, err := provider.GenerateDataKey(ctx, keyARN, expectedCtx)
	if err != nil {
		return fail("unexpected_error")
	}
	defer crypto.ZeroBytes(gen.Plaintext)

	opened, err := provider.DecryptDataKey(ctx, keyARN, gen.CiphertextBlob, expectedCtx)
	if err != nil {
		return fail("unexpected_error")
	}
	defer crypto.ZeroBytes(opened)

	if len(gen.Plaintext) != len(opened) || subtle.ConstantTimeCompare(gen.Plaintext, opened) != 1 {
		return fail("round_trip_mismatch")
	}

	// Negative test 1: decrypt with a different org_id must be refused.
	if leaked, decErr := provider.DecryptDataKey(ctx, keyARN, gen.CiphertextBlob, foreignCtx); decErr == nil {
		crypto.ZeroBytes(leaked)
		return fail("wrong_context_allowed")
	}
	// Negative test 2: generate with a different org_id must be refused by key policy.
	if leakedGen, genErr := provider.GenerateDataKey(ctx, keyARN, foreignCtx); genErr == nil {
		crypto.ZeroBytes(leakedGen.Plaintext)
		return fail("wrong_context_allowed")
	}

	b64 := base64.StdEncoding.EncodeToString(gen.CiphertextBlob)
	return &b64, nil
}

func (h *Handler) handleSubmitOrganisationKey(w http.ResponseWriter, r *http.Request) {
	tc, err := requirePerm(r.Context(), permissions.PermTenantConfigure)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	_, scope, err := requireWritableScope(r.Context(), h.Pool)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	var req struct {
		KMSKeyARN   string `json:"kmsKeyArn"`
		CustodyMode string `json:"custodyMode"`
	}
	if err := decodeJSON(r, &req); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	req.KMSKeyARN = strings.TrimSpace(req.KMSKeyARN)
	if len(req.KMSKeyARN) < 20 || len(req.KMSKeyARN) > 256 {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	switch req.CustodyMode {
	case "blakpath_managed", "client_owned", "client_owned_escrow":
	default:
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}

	region, _, err := crypto.ParseKeyARN(req.KMSKeyARN)
	if err != nil || (h.Config.AppRegion != "" && region != h.Config.AppRegion) {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}

	ctx := r.Context()
	existing, err := h.loadOrgKeyRecord(ctx, h.Pool, tc.OrganisationID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	// Never overwrite an already active, validated CMK via onboarding submission — use key rotation.
	if existing != nil && existing.Status == "active" && existing.ValidationStatus == "passed" {
		middleware.WriteError(w, r, db.NewAppError(http.StatusConflict, "KEY_ALREADY_ACTIVE", "An active validated key already exists for this organisation"))
		return
	}

	now := h.now()
	tx, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var keyID string
	auditAction := "key.registered"
	if existing == nil {
		keyID = db.NewUUIDv7()
		_, err = tx.Exec(ctx, `
			INSERT INTO organisation_keys (
				id, organisation_id, custody_mode, kms_key_arn, key_version,
				status, validation_status, escrow, created_at, updated_at
			) VALUES ($1, $2, $3::key_custody_mode, $4, 1, 'pending_validation', 'pending', false, $5, $5)
		`, keyID, tc.OrganisationID, req.CustodyMode, req.KMSKeyARN, now)
	} else {
		keyID = existing.ID
		auditAction = "key.rotated"
		_, err = tx.Exec(ctx, `
			UPDATE organisation_keys
			SET custody_mode = $1::key_custody_mode,
			    kms_key_arn = $2,
			    key_version = key_version + 1,
			    status = 'pending_validation',
			    validation_status = 'pending',
			    escrow = false,
			    validated_at = NULL,
			    validation_failure = NULL,
			    canary_ciphertext = NULL,
			    rotated_at = $3,
			    updated_at = $3
			WHERE organisation_id = $4
		`, req.CustodyMode, req.KMSKeyARN, now, tc.OrganisationID)
	}
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	pendingRec, err := h.loadOrgKeyRecord(ctx, tx, tc.OrganisationID)
	if err != nil || pendingRec == nil {
		middleware.WriteError(w, r, err)
		return
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:        auditAction,
		ResourceType:  "organisation_key",
		ResourceID:    &keyID,
		Result:        audit.ResultSuccess,
		PlatformEvent: true,
		After:         pendingRec.auditMeta(),
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	// Run handshake against provider outside the DB transaction.
	canaryB64, failureCode := runKeyHandshake(ctx, h.TenantCrypto.Provider(), req.KMSKeyARN, tc.OrganisationID)
	passed := failureCode == nil

	valStatus := "failed"
	nextStatus := "pending_validation"
	var validatedAt *time.Time
	valAction := "key.validation_failed"
	valResult := audit.ResultFailure
	if passed {
		valStatus = "passed"
		nextStatus = "active"
		t := h.now()
		validatedAt = &t
		valAction = "key.validation_passed"
		valResult = audit.ResultSuccess
	}

	tx2, err := scope.Begin(ctx)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	defer func() { _ = tx2.Rollback(ctx) }()

	_, err = tx2.Exec(ctx, `
		UPDATE organisation_keys
		SET status = $1::organisation_key_status,
		    validation_status = $2::organisation_key_validation_status,
		    validated_at = $3,
		    validation_failure = $4,
		    canary_ciphertext = $5,
		    updated_at = $6
		WHERE organisation_id = $7
	`, nextStatus, valStatus, validatedAt, failureCode, canaryB64, h.now(), tc.OrganisationID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	finalRec, err := h.loadOrgKeyRecord(ctx, tx2, tc.OrganisationID)
	if err != nil || finalRec == nil {
		middleware.WriteError(w, r, err)
		return
	}
	if _, err := audit.RecordAudit(ctx, tx2, audit.EventInput{
		Action:        valAction,
		ResourceType:  "organisation_key",
		ResourceID:    &finalRec.ID,
		Result:        valResult,
		Reason:        failureCode,
		PlatformEvent: true,
		After:         finalRec.auditMeta(),
	}); err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if err := tx2.Commit(ctx); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	h.TenantCrypto.EvictOrganisation(tc.OrganisationID)
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"key": finalRec.toPublic()})
}

func (h *Handler) handleKeyHealthCheck(w http.ResponseWriter, r *http.Request) {
	tc, err := requirePerm(r.Context(), permissions.PermTenantConfigure)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if _, _, err := requireWritableScope(r.Context(), h.Pool); err != nil {
		middleware.WriteError(w, r, err)
		return
	}

	var req struct {
		Restore bool `json:"restore"`
	}
	// Empty body is permitted on health-check.
	_ = decodeJSON(r, &req)

	ctx := r.Context()
	checkedAt := h.now()
	rec, err := h.loadOrgKeyRecord(ctx, h.Pool, tc.OrganisationID)
	if err != nil {
		middleware.WriteError(w, r, err)
		return
	}
	if rec == nil {
		failure := "no_key"
		middleware.WriteJSON(w, http.StatusOK, map[string]any{
			"ok":        false,
			"checkedAt": audit.ToISOTimestamp(checkedAt),
			"failure":   failure,
			"restored":  false,
		})
		return
	}

	provider := h.TenantCrypto.Provider()
	encCtx := map[string]string{
		"org_id":  rec.OrganisationID,
		"purpose": keyHealthPurpose,
	}

	var failure *string
	setFail := func(code string) { failure = &code }

	if provider == nil {
		setFail("error")
	} else {
		gen, genErr := provider.GenerateDataKey(ctx, rec.KMSKeyARN, encCtx)
		if genErr != nil {
			if accessErr, ok := crypto.AsKMSKeyAccessError(genErr); ok {
				setFail(accessErr.KMSError)
				h.markKeyUnavailable(ctx, rec, accessErr.KMSError)
			} else {
				setFail("error")
			}
		} else {
			defer crypto.ZeroBytes(gen.Plaintext)
			unwrapped, decErr := provider.DecryptDataKey(ctx, rec.KMSKeyARN, gen.CiphertextBlob, encCtx)
			if decErr != nil {
				if accessErr, ok := crypto.AsKMSKeyAccessError(decErr); ok {
					setFail(accessErr.KMSError)
					h.markKeyUnavailable(ctx, rec, accessErr.KMSError)
				} else {
					setFail("error")
				}
			} else {
				defer crypto.ZeroBytes(unwrapped)
				if gen.KeyID != rec.KMSKeyARN || len(gen.Plaintext) != len(unwrapped) || subtle.ConstantTimeCompare(gen.Plaintext, unwrapped) != 1 {
					setFail("mismatch")
				}
			}
		}
	}

	ok := failure == nil
	restored := false
	if ok && req.Restore && rec.Status == "unavailable" && rec.ValidationStatus == "passed" {
		tag, err := h.Pool.Exec(ctx, `
			UPDATE organisation_keys
			SET status = 'active', last_health_at = $1, last_health_state = 'Enabled', updated_at = $1
			WHERE organisation_id = $2 AND status = 'unavailable' AND validation_status = 'passed'
		`, checkedAt, tc.OrganisationID)
		if err == nil && tag.RowsAffected() == 1 {
			restored = true
			h.TenantCrypto.EvictOrganisation(tc.OrganisationID)
			afterRec := *rec
			afterRec.Status = "active"
			reason := "key.health_ok"
			_, _ = audit.RecordAudit(ctx, h.Pool, audit.EventInput{
				Action:        "key.status_changed",
				ResourceType:  "organisation_key",
				ResourceID:    &rec.ID,
				Result:        audit.ResultSuccess,
				Reason:        &reason,
				PlatformEvent: true,
				After:         afterRec.auditMeta(),
			})
		}
	} else if ok {
		_, _ = h.Pool.Exec(ctx, `
			UPDATE organisation_keys
			SET last_health_at = $1, last_health_state = 'Enabled', updated_at = $1
			WHERE organisation_id = $2
		`, checkedAt, tc.OrganisationID)
	}

	auditResult := audit.ResultSuccess
	if !ok {
		auditResult = audit.ResultFailure
	}
	_, _ = audit.RecordAudit(ctx, h.Pool, audit.EventInput{
		Action:        "key.health_checked",
		ResourceType:  "organisation_key",
		ResourceID:    &rec.ID,
		Result:        auditResult,
		Reason:        failure,
		PlatformEvent: true,
		After: &audit.MetaInput{
			Data: map[string]any{
				"organisationId": rec.OrganisationID,
				"keyVersion":     rec.KeyVersion,
				"kmsKeyArn":      rec.KMSKeyARN,
			},
			Allow: []string{"organisationId", "keyVersion", "kmsKeyArn"},
		},
	})

	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":        ok,
		"checkedAt": audit.ToISOTimestamp(checkedAt),
		"failure":   failure,
		"restored":  restored,
	})
}

func (h *Handler) markKeyUnavailable(ctx context.Context, rec *orgKeyRecord, kmsErr string) {
	now := h.now()
	tag, err := h.Pool.Exec(ctx, `
		UPDATE organisation_keys
		SET status = 'unavailable', last_health_at = $1, last_health_state = $2, updated_at = $1
		WHERE organisation_id = $3 AND status <> 'unavailable'
	`, now, kmsErr, rec.OrganisationID)
	if err == nil && tag.RowsAffected() == 1 {
		h.TenantCrypto.EvictOrganisation(rec.OrganisationID)
		afterRec := *rec
		afterRec.Status = "unavailable"
		reason := "key.kms_refused"
		_, _ = audit.RecordAudit(ctx, h.Pool, audit.EventInput{
			Action:        "key.unavailable",
			ResourceType:  "organisation_key",
			ResourceID:    &rec.ID,
			Result:        audit.ResultFailure,
			Reason:        &reason,
			PlatformEvent: true,
			After:         afterRec.auditMeta(),
		})
	}
}
