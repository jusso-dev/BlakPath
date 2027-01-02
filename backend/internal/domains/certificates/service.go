package certificates

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/pdf"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
	"github.com/jusso-dev/BlakPath/backend/internal/storage"
)

var (
	certificateReadPerms = []string{
		string(permissions.PermCertificateGenerate),
		string(permissions.PermCertificateSign),
		string(permissions.PermCertificateRevoke),
		string(permissions.PermApplicationReadAny),
	}

	verifyLookupPolicy = middleware.RateLimitPolicy{
		Scope:      "cert-verify-lookup",
		WindowSec:  60,
		IPMax:      60,
		SubjectMax: 60,
	}
	verifyHolderPolicy = middleware.RateLimitPolicy{
		Scope:      "cert-verify-holder",
		WindowSec:  600,
		IPMax:      15,
		SubjectMax: 30,
	}
)

type certificateFullRow struct {
	CertificateItem
	HolderBindingSalt *string
	HolderNameHash    *string
	HolderDOBHash     *string
	VersionText       string
}

const certSelectCols = `
	id, organisation_id, application_id, decision_id, template_id,
	supersedes_certificate_id, superseded_by_certificate_id, reference, status,
	pdf_object_key, sha256, payload_version,
	holder_binding_salt, holder_name_hash, holder_dob_hash,
	payload_hash, signature, signing_algorithm, signing_key_id,
	verification_code, signed_by_user_id, signed_at,
	revoked_by_user_id, revoked_at, revoked_reason,
	created_at, updated_at, version, deleted_at, version::text`

func scanCertificateFull(row pgx.Row) (certificateFullRow, error) {
	var c certificateFullRow
	err := row.Scan(
		&c.ID, &c.OrganisationID, &c.ApplicationID, &c.DecisionID, &c.TemplateID,
		&c.SupersedesCertificateID, &c.SupersededByCertificateID, &c.Reference, &c.Status,
		&c.PDFObjectKey, &c.SHA256, &c.PayloadVersion,
		&c.HolderBindingSalt, &c.HolderNameHash, &c.HolderDOBHash,
		&c.PayloadHash, &c.Signature, &c.SigningAlgorithm, &c.SigningKeyID,
		&c.VerificationCode, &c.SignedByUserID, &c.SignedAt,
		&c.RevokedByUserID, &c.RevokedAt, &c.RevokedReason,
		&c.CreatedAt, &c.UpdatedAt, &c.Version, &c.DeletedAt, &c.VersionText,
	)
	return c, err
}

// MakeCertificateReference builds `CERT-<YYYY>-<8HEX>` from a UUID and Sydney year.
func MakeCertificateReference(id string, year int) string {
	clean := strings.ReplaceAll(id, "-", "")
	tail := clean
	if len(tail) > 8 {
		tail = tail[len(tail)-8:]
	}
	return fmt.Sprintf("CERT-%d-%s", year, strings.ToUpper(tail))
}

func sydneyYear(now time.Time) int {
	loc, err := time.LoadLocation("Australia/Sydney")
	if err != nil {
		return now.UTC().Year()
	}
	return now.In(loc).Year()
}

func (h *Handler) assertNotConflicted(ctx context.Context, orgID, applicationID, actorUserID string) error {
	rows, err := db.ScopeFor(h.Pool, orgID).Query(ctx,
		`SELECT declared_by_user_id FROM conflict_declarations
		 WHERE organisation_id = $1 AND application_id = $2 AND status <> 'cleared'`,
		orgID, applicationID,
	)
	if err != nil {
		return err
	}
	defer rows.Close()

	var conflicted []string
	for rows.Next() {
		var uid string
		if err := rows.Scan(&uid); err != nil {
			return err
		}
		conflicted = append(conflicted, uid)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := permissions.AssertNotConflicted(actorUserID, conflicted); err != nil {
		return db.ErrForbidden()
	}
	return nil
}

func (h *Handler) canReadApplication(ctx context.Context, scope *db.TenantScope, tc *db.TenantContext, applicationID string) (bool, error) {
	if !db.IsUUID(applicationID) {
		return false, nil
	}
	var (
		applicantUserID       *string
		currentAssigneeUserID *string
		clientID              *string
	)
	err := scope.QueryRow(ctx,
		`SELECT applicant_user_id, current_assignee_user_id, client_id
		 FROM applications
		 WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
		 LIMIT 1`,
		scope.OrgID, applicationID,
	).Scan(&applicantUserID, &currentAssigneeUserID, &clientID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	if tc.HasPermission(string(permissions.PermApplicationReadAny)) {
		return true, nil
	}
	if tc.HasPermission(string(permissions.PermApplicationReadAssigned)) {
		if currentAssigneeUserID != nil && *currentAssigneeUserID == tc.UserID {
			return true, nil
		}
		var assigned bool
		if err := scope.QueryRow(ctx,
			`SELECT EXISTS (
				SELECT 1 FROM application_assignments
				WHERE organisation_id = $1 AND application_id = $2
				  AND assignee_user_id = $3 AND status = 'active'
			)`,
			scope.OrgID, applicationID, tc.UserID,
		).Scan(&assigned); err == nil && assigned {
			return true, nil
		}
		if clientID != nil && *clientID != "" {
			var inTeam bool
			if err := scope.QueryRow(ctx,
				`SELECT EXISTS (
					SELECT 1 FROM clients c
					INNER JOIN team_memberships tm
						ON tm.organisation_id = c.organisation_id AND tm.team_id = c.assigned_team_id
					WHERE c.organisation_id = $1 AND c.id = $2 AND c.deleted_at IS NULL
					  AND tm.user_id = $3
				)`,
				scope.OrgID, *clientID, tc.UserID,
			).Scan(&inTeam); err == nil && inTeam {
				return true, nil
			}
		}
	}
	if tc.HasPermission(string(permissions.PermApplicationReadOwn)) {
		if applicantUserID != nil && *applicantUserID == tc.UserID {
			return true, nil
		}
	}
	return false, nil
}

func (h *Handler) openHolderDetails(ctx context.Context, orgID, appID, storedName string, storedIntake []byte) (name string, dob *string, err error) {
	name = storedName
	if h.Crypto != nil {
		name, err = h.Crypto.OpenField(ctx, orgID, "applications", "applicant_name", appID, storedName)
		if err != nil {
			return "", nil, err
		}
	}
	var intake map[string]any
	if len(storedIntake) > 0 && string(storedIntake) != "null" {
		if h.Crypto != nil {
			if err := h.Crypto.OpenJSON(ctx, orgID, "applications", "intake", appID, storedIntake, &intake); err != nil {
				// Fall back to direct JSON unmarshal for legacy unsealed JSONB objects.
				_ = json.Unmarshal(storedIntake, &intake)
			}
		} else {
			_ = json.Unmarshal(storedIntake, &intake)
		}
	}
	if normalizedDOB, ok := crypto.DateOfBirthFromIntake(intake); ok {
		dob = &normalizedDOB
	}
	return name, dob, nil
}

type renderedDraft struct {
	Key        string
	SHA256     string
	TemplateID string
}

func (h *Handler) renderDraftPDF(
	ctx context.Context,
	scope *db.TenantScope,
	certID, applicantName, reference, verificationCode, issuedOn string,
	meetingID *string,
	finalisedAt *time.Time,
) (*renderedDraft, error) {
	tmpl, err := h.loadCurrentTemplate(ctx, scope)
	if err != nil {
		return nil, err
	}
	if tmpl == nil {
		return nil, db.NewAppError(409, "CERTIFICATE_TEMPLATE_REQUIRED",
			"Publish a certificate template before generating a certificate.")
	}

	var legalName string
	var tradingName, abn *string
	if err := h.Pool.QueryRow(ctx,
		`SELECT legal_name, trading_name, abn FROM organisations WHERE id = $1 LIMIT 1`,
		scope.OrgID,
	).Scan(&legalName, &tradingName, &abn); err != nil {
		return nil, err
	}
	orgName := legalName
	if tradingName != nil && strings.TrimSpace(*tradingName) != "" {
		orgName = strings.TrimSpace(*tradingName)
	}

	var brandColor string
	var brandingRaw []byte
	if err := scope.QueryRow(ctx,
		`SELECT branding FROM organisation_settings WHERE organisation_id = $1 LIMIT 1`,
		scope.OrgID,
	).Scan(&brandingRaw); err == nil && len(brandingRaw) > 0 {
		var b struct {
			PrimaryColor string `json:"primaryColor"`
		}
		if json.Unmarshal(brandingRaw, &b) == nil {
			brandColor = b.PrimaryColor
		}
	}

	var meetingOn string
	if meetingID != nil && *meetingID != "" {
		var start time.Time
		if err := scope.QueryRow(ctx,
			`SELECT scheduled_start FROM meetings
			 WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL LIMIT 1`,
			scope.OrgID, *meetingID,
		).Scan(&start); err == nil {
			meetingOn = start.UTC().Format("2006-01-02")
		}
	}

	var logoPNG, logoJPEG []byte
	if tmpl.LogoObjectKey != nil && *tmpl.LogoObjectKey != "" && tmpl.LogoContentType != nil && h.Storage != nil {
		rawLogo, err := h.Storage.GetObjectBytes(ctx, storage.GetObjectParams{
			Bucket: h.Storage.EvidenceBucket(),
			Key:    *tmpl.LogoObjectKey,
			OrgID:  scope.OrgID,
		})
		if err != nil {
			return nil, err
		}
		switch *tmpl.LogoContentType {
		case "image/png":
			logoPNG = rawLogo
		case "image/jpeg":
			logoJPEG = rawLogo
		}
	}

	appURL := "http://localhost:3000"
	if h.Cfg != nil && h.Cfg.AppURL != "" {
		appURL = strings.TrimRight(h.Cfg.AppURL, "/")
	}

	abnStr := ""
	if abn != nil {
		abnStr = *abn
	}
	resOn := ""
	if finalisedAt != nil {
		resOn = finalisedAt.UTC().Format("2006-01-02")
	}

	pdfBytes, err := pdf.RenderCertificatePDF(pdf.CertificateRenderInput{
		OrganisationName: orgName,
		ApplicantName:    applicantName,
		Reference:        reference,
		VerificationCode: verificationCode,
		IssuedOn:         issuedOn,
		VerifyURL:        appURL + "/verify/" + verificationCode,
		BrandColor:       brandColor,
		ABN:              abnStr,
		Wording:          tmpl.Wording,
		SignatoryName:    tmpl.SignatoryName,
		SignatoryRole:    tmpl.SignatoryRole,
		MeetingOn:        meetingOn,
		ResolutionOn:     resOn,
		LogoPNG:          logoPNG,
		LogoJPEG:         logoJPEG,
	})
	if err != nil {
		return nil, err
	}

	key, err := storage.ObjectKey(scope.OrgID, "certificates", certID+".pdf")
	if err != nil {
		return nil, err
	}
	if h.Storage == nil {
		return nil, db.NewAppError(500, "INTERNAL_ERROR", "Internal error")
	}
	if err := h.Storage.PutObjectBytes(ctx, storage.PutObjectParams{
		Bucket:      h.Storage.EvidenceBucket(),
		Key:         key,
		Body:        pdfBytes,
		ContentType: "application/pdf",
		OrgID:       scope.OrgID,
	}); err != nil {
		return nil, err
	}

	return &renderedDraft{
		Key:        key,
		SHA256:     crypto.SHA256BytesHex(pdfBytes),
		TemplateID: tmpl.ID,
	}, nil
}

// ListCertificates lists non-deleted certificates for an application the actor may read.
func (h *Handler) ListCertificates(ctx context.Context, applicationID string) ([]CertificateItem, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if !db.IsUUID(applicationID) {
		return nil, db.ErrValidation("applicationId is required")
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	readable, err := h.canReadApplication(ctx, scope, tc, applicationID)
	if err != nil {
		return nil, err
	}
	if !readable {
		return nil, db.ErrForbidden()
	}

	rows, err := scope.Query(ctx,
		`SELECT `+certSelectCols+`
		 FROM certificates
		 WHERE organisation_id = $1 AND application_id = $2 AND deleted_at IS NULL
		 ORDER BY created_at DESC`,
		scope.OrgID, applicationID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := make([]CertificateItem, 0)
	for rows.Next() {
		full, err := scanCertificateFull(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, full.CertificateItem)
	}
	return items, rows.Err()
}

// GenerateCertificate creates a draft certificate PDF and DB row for a finalised, confirmed decision.
func (h *Handler) GenerateCertificate(ctx context.Context, input GenerateCertificateInput) (*CertificateItem, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if !tc.HasPermission(string(permissions.PermCertificateGenerate)) {
		return nil, db.ErrForbidden()
	}
	if !db.IsUUID(input.DecisionID) {
		return nil, db.ErrValidation("Invalid request")
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}

	var (
		decID        string
		decAppID     string
		decMeetingID *string
		decStatus    string
		decOutcome   *string
		decFinalised *time.Time
	)
	err = scope.QueryRow(ctx,
		`SELECT id, application_id, meeting_id, status, final_outcome, finalised_at
		 FROM decisions
		 WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
		 LIMIT 1`,
		scope.OrgID, input.DecisionID,
	).Scan(&decID, &decAppID, &decMeetingID, &decStatus, &decOutcome, &decFinalised)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrForbidden()
	}
	if err != nil {
		return nil, err
	}
	if decStatus != "finalised" || decOutcome == nil || *decOutcome != "confirmed" {
		return nil, db.ErrForbidden()
	}

	// Active COI check on the case before generating a certificate.
	if err := h.assertNotConflicted(ctx, scope.OrgID, decAppID, tc.UserID); err != nil {
		return nil, err
	}

	var (
		storedName   string
		storedIntake []byte
		appStatus    string
	)
	err = scope.QueryRow(ctx,
		`SELECT applicant_name, intake, status
		 FROM applications
		 WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
		 LIMIT 1`,
		scope.OrgID, decAppID,
	).Scan(&storedName, &storedIntake, &appStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrForbidden()
	}
	if err != nil {
		return nil, err
	}
	if appStatus != "decided" {
		return nil, db.ErrForbidden()
	}

	var liveCertID string
	err = scope.QueryRow(ctx,
		`SELECT id FROM certificates
		 WHERE organisation_id = $1 AND decision_id = $2
		   AND deleted_at IS NULL AND status <> 'revoked'
		 LIMIT 1`,
		scope.OrgID, decID,
	).Scan(&liveCertID)
	if err == nil {
		return nil, db.NewAppError(409, "CERTIFICATE_ALREADY_LIVE",
			"A live certificate already exists for this decision")
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}

	applicantName, dob, err := h.openHolderDetails(ctx, scope.OrgID, decAppID, storedName, storedIntake)
	if err != nil {
		return nil, err
	}
	binding, err := crypto.CreateHolderBinding(applicantName, dob)
	if err != nil {
		return nil, err
	}

	id := db.NewUUIDv7()
	now := time.Now().UTC()
	reference := MakeCertificateReference(id, sydneyYear(now))
	verificationCode, err := crypto.GenerateVerificationCode()
	if err != nil {
		return nil, err
	}

	rendered, err := h.renderDraftPDF(
		ctx, scope, id, applicantName, reference, verificationCode,
		now.Format("2006-01-02"), decMeetingID, decFinalised,
	)
	if err != nil {
		return nil, err
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	full, err := scanCertificateFull(tx.QueryRow(ctx,
		`INSERT INTO certificates (
			id, organisation_id, application_id, decision_id, template_id,
			reference, verification_code, status, pdf_object_key, sha256,
			holder_binding_salt, holder_name_hash, holder_dob_hash
		) VALUES ($1, $2, $3, $4, $5, $6, $7, 'draft', $8, $9, $10, $11, $12)
		RETURNING `+certSelectCols,
		id, scope.OrgID, decAppID, decID, rendered.TemplateID,
		reference, verificationCode, rendered.Key, rendered.SHA256,
		binding.Salt, binding.NameHash, binding.DOBHash,
	))
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "certificates_live_decision_unique" {
			return nil, db.NewAppError(409, "CERTIFICATE_ALREADY_LIVE",
				"A live certificate already exists for this decision")
		}
		return nil, err
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "certificate.generated",
		ResourceType: "certificate",
		ResourceID:   &id,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data:  map[string]any{"reference": reference, "decisionId": decID, "templateId": rendered.TemplateID},
			Allow: []string{"reference", "decisionId", "templateId"},
		},
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &full.CertificateItem, nil
}

func (h *Handler) loadCertificateClaim(ctx context.Context, scope *db.TenantScope, id string) (*certificateFullRow, error) {
	if !db.IsUUID(id) {
		return nil, nil
	}
	full, err := scanCertificateFull(scope.QueryRow(ctx,
		`SELECT `+certSelectCols+`
		 FROM certificates
		 WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
		 LIMIT 1`,
		scope.OrgID, id,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := scope.AssertOwned(full.OrganisationID); err != nil {
		return nil, err
	}
	return &full, nil
}

func (h *Handler) recordSigningKey(ctx context.Context, key *crypto.CoASigningPublicKey) error {
	if key == nil {
		return nil
	}
	if _, err := h.Pool.Exec(ctx,
		`INSERT INTO signing_keys (key_id, key_spec, public_key_spki, fingerprint_sha256)
		 VALUES ($1, $2, $3, $4)
		 ON CONFLICT (key_id) DO NOTHING`,
		key.KeyID, key.KeySpec, key.SPKIB64, key.FingerprintSHA256,
	); err != nil {
		return err
	}
	storedSPKI, storedFP, err := h.loadSigningKey(ctx, key.KeyID)
	if err != nil {
		return err
	}
	if storedSPKI == "" || storedSPKI != key.SPKIB64 || storedFP != key.FingerprintSHA256 {
		return fmt.Errorf("stored public key for %s does not match KMS — refusing to seal", key.KeyID)
	}
	return nil
}

func (h *Handler) loadSigningKey(ctx context.Context, keyID string) (spkiB64, fingerprint string, err error) {
	err = h.Pool.QueryRow(ctx,
		`SELECT public_key_spki, fingerprint_sha256 FROM signing_keys WHERE key_id = $1 LIMIT 1`,
		keyID,
	).Scan(&spkiB64, &fingerprint)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	fp, fpErr := crypto.SPKIFingerprint(spkiB64)
	if fpErr != nil || fp != fingerprint {
		return "", "", nil
	}
	return spkiB64, fingerprint, nil
}

// SignCertificate cryptographically seals a draft certificate (v2 payload).
func (h *Handler) SignCertificate(ctx context.Context, id string) (*CertificateItem, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if !tc.HasPermission(string(permissions.PermCertificateSign)) {
		return nil, db.ErrForbidden()
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	existing, err := h.loadCertificateClaim(ctx, scope, id)
	if err != nil {
		return nil, err
	}
	if existing == nil || existing.Status != "draft" {
		return nil, db.ErrForbidden()
	}

	// Active COI check on the case before signing.
	if err := h.assertNotConflicted(ctx, scope.OrgID, existing.ApplicationID, tc.UserID); err != nil {
		return nil, err
	}

	if existing.SHA256 == nil || *existing.SHA256 == "" {
		return nil, db.ErrForbidden()
	}

	var outcome *string
	_ = scope.QueryRow(ctx,
		`SELECT final_outcome FROM decisions WHERE organisation_id = $1 AND id = $2 LIMIT 1`,
		scope.OrgID, existing.DecisionID,
	).Scan(&outcome)
	outcomeStr := "unknown"
	if outcome != nil && *outcome != "" {
		outcomeStr = *outcome
	}

	var (
		salt     string
		nameHash string
		dobHash  *string
	)
	if existing.HolderBindingSalt != nil && *existing.HolderBindingSalt != "" &&
		existing.HolderNameHash != nil && *existing.HolderNameHash != "" {
		salt = *existing.HolderBindingSalt
		nameHash = *existing.HolderNameHash
		dobHash = existing.HolderDOBHash
	} else {
		var storedName string
		var storedIntake []byte
		err = scope.QueryRow(ctx,
			`SELECT applicant_name, intake FROM applications
			 WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL LIMIT 1`,
			scope.OrgID, existing.ApplicationID,
		).Scan(&storedName, &storedIntake)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, db.ErrForbidden()
		}
		if err != nil {
			return nil, err
		}
		applicantName, dob, err := h.openHolderDetails(ctx, scope.OrgID, existing.ApplicationID, storedName, storedIntake)
		if err != nil {
			return nil, err
		}
		binding, err := crypto.CreateHolderBinding(applicantName, dob)
		if err != nil {
			return nil, err
		}
		salt = binding.Salt
		nameHash = binding.NameHash
		dobHash = binding.DOBHash
	}

	signedAt := time.Now().UTC().Truncate(time.Millisecond)
	canonical, err := crypto.CanonicalCoAPayloadV2(crypto.CoAPayloadV2{
		V:                2,
		CertificateID:    id,
		OrganisationID:   tc.OrganisationID,
		Reference:        existing.Reference,
		ApplicationID:    existing.ApplicationID,
		DecisionID:       existing.DecisionID,
		Outcome:          outcomeStr,
		VerificationCode: existing.VerificationCode,
		SignedAt:         signedAt.Format("2006-01-02T15:04:05.000Z"),
		HolderNameHash:   nameHash,
		HolderDOBHash:    dobHash,
		PDFSHA256:        *existing.SHA256,
	})
	if err != nil {
		return nil, err
	}

	signerCfg := crypto.CoASignerConfig{
		KMSClient: h.KMSClient,
	}
	if h.Cfg != nil {
		signerCfg.LocalKeyPEM = h.Cfg.CoASigningLocalKeyPEM
		signerCfg.KMSKeyID = h.Cfg.CoASigningKeyID
		signerCfg.Algorithm = h.Cfg.CoASigningAlgorithm
		signerCfg.IsProduction = h.Cfg.IsProduction()
	}
	seal, err := crypto.SignCoAPayload(ctx, canonical, signerCfg)
	if err != nil {
		return nil, err
	}
	if seal.PublicKey != nil {
		if err := h.recordSigningKey(ctx, seal.PublicKey); err != nil {
			return nil, err
		}
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	signed, err := scanCertificateFull(tx.QueryRow(ctx,
		`UPDATE certificates
		 SET status = 'signed',
		     signed_by_user_id = $1,
		     signed_at = $2,
		     payload_version = '2',
		     payload_hash = $3,
		     signature = $4,
		     signing_algorithm = $5,
		     signing_key_id = $6,
		     holder_binding_salt = $7,
		     holder_name_hash = $8,
		     holder_dob_hash = $9,
		     version = clock_timestamp(),
		     updated_at = now()
		 WHERE organisation_id = $10 AND id = $11 AND status = 'draft' AND version = $12::timestamptz
		 RETURNING `+certSelectCols,
		tc.UserID, signedAt, seal.PayloadHash, seal.SignatureB64, seal.Algorithm, seal.KeyID,
		salt, nameHash, dobHash,
		scope.OrgID, id, existing.VersionText,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrConcurrencyConflict("This certificate was already signed or changed. Refresh and try again.")
	}
	if err != nil {
		return nil, err
	}

	reason := "certificate.sealed"
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "certificate.signed",
		ResourceType: "certificate",
		ResourceID:   &id,
		Result:       audit.ResultSuccess,
		Reason:       &reason,
		Before:       &audit.MetaInput{Data: map[string]any{"status": "draft"}, Allow: []string{"status"}},
		After:        &audit.MetaInput{Data: map[string]any{"status": "signed", "algorithm": seal.Algorithm}, Allow: []string{"status", "algorithm"}},
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	if h.EmitWebhook != nil {
		h.EmitWebhook(ctx, tc.OrganisationID, "certificate.signed", map[string]any{
			"certificateId": id,
			"reference":     signed.Reference,
			"applicationId": signed.ApplicationID,
		}, tc.CorrelationID)
	}
	return &signed.CertificateItem, nil
}

// RevokeCertificate revokes a signed certificate.
func (h *Handler) RevokeCertificate(ctx context.Context, id string, input RevokeCertificateInput) (*CertificateItem, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if !tc.HasPermission(string(permissions.PermCertificateRevoke)) {
		return nil, db.ErrForbidden()
	}
	reasonText := strings.TrimSpace(input.Reason)
	if reasonText == "" || len(reasonText) > 2000 {
		return nil, db.ErrValidation("Invalid request")
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	existing, err := h.loadCertificateClaim(ctx, scope, id)
	if err != nil {
		return nil, err
	}
	if existing == nil || existing.Status != "signed" {
		return nil, db.ErrForbidden()
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	revoked, err := scanCertificateFull(tx.QueryRow(ctx,
		`UPDATE certificates
		 SET status = 'revoked',
		     revoked_by_user_id = $1,
		     revoked_at = now(),
		     revoked_reason = $2,
		     version = clock_timestamp(),
		     updated_at = now()
		 WHERE organisation_id = $3 AND id = $4 AND status = 'signed' AND version = $5::timestamptz
		 RETURNING `+certSelectCols,
		tc.UserID, reasonText, scope.OrgID, id, existing.VersionText,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrConcurrencyConflict("This certificate was already revoked or changed. Refresh and try again.")
	}
	if err != nil {
		return nil, err
	}

	auditReasonStr := "certificate.revocation_reason"
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "certificate.revoked",
		ResourceType: "certificate",
		ResourceID:   &id,
		Result:       audit.ResultSuccess,
		Reason:       &auditReasonStr,
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	if h.EmitWebhook != nil {
		var revokedAt any
		if revoked.RevokedAt != nil {
			revokedAt = revoked.RevokedAt.UTC().Format("2006-01-02T15:04:05.000Z")
		}
		h.EmitWebhook(ctx, tc.OrganisationID, "certificate.revoked", map[string]any{
			"certificateId": id,
			"reference":     revoked.Reference,
			"applicationId": revoked.ApplicationID,
			"revokedAt":     revokedAt,
		}, tc.CorrelationID)
	}
	return &revoked.CertificateItem, nil
}

// ReissueCertificate revokes a signed certificate and inserts a linked replacement draft in one transaction.
func (h *Handler) ReissueCertificate(ctx context.Context, id string) (*CertificateItem, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if !tc.HasPermission(string(permissions.PermCertificateGenerate)) ||
		!tc.HasPermission(string(permissions.PermCertificateRevoke)) {
		return nil, db.ErrForbidden()
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	existing, err := h.loadCertificateClaim(ctx, scope, id)
	if err != nil {
		return nil, err
	}
	if existing == nil || existing.Status != "signed" {
		return nil, db.ErrForbidden()
	}

	if err := h.assertNotConflicted(ctx, scope.OrgID, existing.ApplicationID, tc.UserID); err != nil {
		return nil, err
	}

	var (
		decStatus    string
		decOutcome   *string
		decMeetingID *string
		decFinalised *time.Time
	)
	err = scope.QueryRow(ctx,
		`SELECT status, final_outcome, meeting_id, finalised_at
		 FROM decisions
		 WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL LIMIT 1`,
		scope.OrgID, existing.DecisionID,
	).Scan(&decStatus, &decOutcome, &decMeetingID, &decFinalised)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrForbidden()
	}
	if err != nil {
		return nil, err
	}
	if decStatus != "finalised" || decOutcome == nil || *decOutcome != "confirmed" {
		return nil, db.ErrForbidden()
	}

	var storedName string
	var storedIntake []byte
	err = scope.QueryRow(ctx,
		`SELECT applicant_name, intake FROM applications
		 WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL LIMIT 1`,
		scope.OrgID, existing.ApplicationID,
	).Scan(&storedName, &storedIntake)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrForbidden()
	}
	if err != nil {
		return nil, err
	}

	applicantName, dob, err := h.openHolderDetails(ctx, scope.OrgID, existing.ApplicationID, storedName, storedIntake)
	if err != nil {
		return nil, err
	}
	binding, err := crypto.CreateHolderBinding(applicantName, dob)
	if err != nil {
		return nil, err
	}

	newID := db.NewUUIDv7()
	now := time.Now().UTC()
	reference := MakeCertificateReference(newID, sydneyYear(now))
	verificationCode, err := crypto.GenerateVerificationCode()
	if err != nil {
		return nil, err
	}

	rendered, err := h.renderDraftPDF(
		ctx, scope, newID, applicantName, reference, verificationCode,
		now.Format("2006-01-02"), decMeetingID, decFinalised,
	)
	if err != nil {
		return nil, err
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	supersededReason := "Superseded by " + reference
	tag, err := tx.Exec(ctx,
		`UPDATE certificates
		 SET status = 'revoked',
		     revoked_by_user_id = $1,
		     revoked_at = $2,
		     revoked_reason = $3,
		     version = clock_timestamp(),
		     updated_at = now()
		 WHERE organisation_id = $4 AND id = $5 AND status = 'signed'
		   AND deleted_at IS NULL AND version = $6::timestamptz`,
		tc.UserID, now, supersededReason, scope.OrgID, existing.ID, existing.VersionText,
	)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, db.ErrConcurrencyConflict("This certificate was already revoked or changed. Refresh and try again.")
	}

	replacement, err := scanCertificateFull(tx.QueryRow(ctx,
		`INSERT INTO certificates (
			id, organisation_id, application_id, decision_id, template_id,
			supersedes_certificate_id, reference, verification_code, status,
			pdf_object_key, sha256, holder_binding_salt, holder_name_hash, holder_dob_hash
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'draft', $9, $10, $11, $12, $13)
		RETURNING `+certSelectCols,
		newID, scope.OrgID, existing.ApplicationID, existing.DecisionID, rendered.TemplateID,
		existing.ID, reference, verificationCode,
		rendered.Key, rendered.SHA256, binding.Salt, binding.NameHash, binding.DOBHash,
	))
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "certificates_live_decision_unique" {
			return nil, db.NewAppError(409, "CERTIFICATE_ALREADY_LIVE",
				"A live certificate already exists for this decision")
		}
		return nil, err
	}

	if _, err := tx.Exec(ctx,
		`UPDATE certificates SET superseded_by_certificate_id = $1, updated_at = now()
		 WHERE organisation_id = $2 AND id = $3`,
		newID, scope.OrgID, existing.ID,
	); err != nil {
		return nil, err
	}

	revokedReasonCode, _ := audit.AuditReason("certificate.superseded", newID)
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "certificate.revoked",
		ResourceType: "certificate",
		ResourceID:   &existing.ID,
		Result:       audit.ResultSuccess,
		Reason:       &revokedReasonCode,
	}); err != nil {
		return nil, err
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "certificate.generated",
		ResourceType: "certificate",
		ResourceID:   &newID,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data: map[string]any{
				"reference":  reference,
				"decisionId": existing.DecisionID,
				"templateId": rendered.TemplateID,
				"supersedes": existing.ID,
			},
			Allow: []string{"reference", "decisionId", "templateId", "supersedes"},
		},
	}); err != nil {
		return nil, err
	}
	reissueReasonCode, _ := audit.AuditReason("certificate.reissued", newID)
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "certificate.reissued",
		ResourceType: "certificate",
		ResourceID:   &existing.ID,
		Result:       audit.ResultSuccess,
		Reason:       &reissueReasonCode,
		Before:       &audit.MetaInput{Data: map[string]any{"status": "signed"}, Allow: []string{"status"}},
		After: &audit.MetaInput{
			Data: map[string]any{
				"status":       "revoked",
				"supersededBy": newID,
				"newReference": reference,
			},
			Allow: []string{"status", "supersededBy", "newReference"},
		},
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	if h.EmitWebhook != nil {
		h.EmitWebhook(ctx, tc.OrganisationID, "certificate.revoked", map[string]any{
			"certificateId":             existing.ID,
			"reference":                 existing.Reference,
			"applicationId":             existing.ApplicationID,
			"revokedAt":                 now.Format("2006-01-02T15:04:05.000Z"),
			"supersededByCertificateId": newID,
		}, tc.CorrelationID)
	}
	return &replacement.CertificateItem, nil
}

// GetPreviewURL mints an inline presigned URL for a draft certificate PDF.
func (h *Handler) GetPreviewURL(ctx context.Context, id string) (*storage.PresignedDownload, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	allowed := false
	for _, p := range certificateReadPerms {
		if tc.HasPermission(p) {
			allowed = true
			break
		}
	}
	if !allowed {
		return nil, db.ErrForbidden()
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	row, err := h.loadCertificateClaim(ctx, scope, id)
	if err != nil {
		return nil, err
	}
	if row == nil || row.Status != "draft" || row.PDFObjectKey == nil || *row.PDFObjectKey == "" {
		return nil, db.ErrForbidden()
	}
	if h.Storage == nil {
		return nil, db.NewAppError(500, "INTERNAL_ERROR", "Internal error")
	}
	signed, err := h.Storage.PresignDownload(ctx, storage.PresignDownloadParams{
		OrgID:       tc.OrganisationID,
		Key:         *row.PDFObjectKey,
		FileName:    row.Reference + "-preview.pdf",
		Disposition: "inline",
	})
	if err != nil {
		return nil, err
	}
	reason := "certificate.draft_preview"
	_, _ = audit.RecordAudit(ctx, h.Pool, audit.EventInput{
		Action:       "certificate.viewed",
		ResourceType: "certificate",
		ResourceID:   &id,
		Result:       audit.ResultSuccess,
		Reason:       &reason,
	})
	return signed, nil
}

// GetDownloadURL mints an attachment presigned URL for a signed, non-revoked certificate PDF.
func (h *Handler) GetDownloadURL(ctx context.Context, id string) (*storage.PresignedDownload, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	allowed := false
	for _, p := range certificateReadPerms {
		if tc.HasPermission(p) {
			allowed = true
			break
		}
	}
	if !allowed {
		return nil, db.ErrForbidden()
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	row, err := h.loadCertificateClaim(ctx, scope, id)
	if err != nil {
		return nil, err
	}
	if row == nil || row.Status != "signed" || row.PDFObjectKey == nil || *row.PDFObjectKey == "" {
		return nil, db.ErrForbidden()
	}
	if h.Storage == nil {
		return nil, db.NewAppError(500, "INTERNAL_ERROR", "Internal error")
	}
	signed, err := h.Storage.PresignDownload(ctx, storage.PresignDownloadParams{
		OrgID:    tc.OrganisationID,
		Key:      *row.PDFObjectKey,
		FileName: row.Reference + ".pdf",
	})
	if err != nil {
		return nil, err
	}
	_, _ = audit.RecordAudit(ctx, h.Pool, audit.EventInput{
		Action:       "certificate.downloaded",
		ResourceType: "certificate",
		ResourceID:   &id,
		Result:       audit.ResultSuccess,
	})
	return signed, nil
}

type sealCheckResult struct {
	PayloadIntact  bool
	SignatureValid bool
}

func (h *Handler) findCertificateByCode(ctx context.Context, code string) (*certificateFullRow, error) {
	var resolvedOrgID *string
	if err := h.Pool.QueryRow(ctx, `SELECT public.blakpath_lookup_certificate_verify_org($1)::text`, code).Scan(&resolvedOrgID); err != nil {
		return nil, err
	}
	if resolvedOrgID == nil || *resolvedOrgID == "" {
		return nil, nil
	}

	full, err := scanCertificateFull(db.ScopeFor(h.Pool, *resolvedOrgID).QueryRow(ctx,
		`SELECT `+certSelectCols+`
		 FROM certificates
		 WHERE organisation_id = $1 AND verification_code = $2 AND deleted_at IS NULL
		 LIMIT 1`,
		*resolvedOrgID, code,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &full, nil
}

func (h *Handler) checkSealOffline(ctx context.Context, cert *certificateFullRow) (sealCheckResult, error) {
	if cert.SignedAt == nil || cert.PayloadHash == nil || cert.Signature == nil ||
		cert.SigningAlgorithm == nil || cert.SigningKeyID == nil {
		return sealCheckResult{}, nil
	}

	var outcome *string
	_ = db.ScopeFor(h.Pool, cert.OrganisationID).QueryRow(ctx,
		`SELECT final_outcome FROM decisions WHERE organisation_id = $1 AND id = $2 LIMIT 1`,
		cert.OrganisationID, cert.DecisionID,
	).Scan(&outcome)
	outcomeStr := "unknown"
	if outcome != nil && *outcome != "" {
		outcomeStr = *outcome
	}

	signedAtISO := cert.SignedAt.UTC().Truncate(time.Millisecond).Format("2006-01-02T15:04:05.000Z")
	var canonical string
	var err error
	switch cert.PayloadVersion {
	case "1":
		canonical, err = crypto.CanonicalCoAPayloadV1(crypto.CoAPayloadV1{
			V:                1,
			CertificateID:    cert.ID,
			OrganisationID:   cert.OrganisationID,
			Reference:        cert.Reference,
			ApplicationID:    cert.ApplicationID,
			DecisionID:       cert.DecisionID,
			Outcome:          outcomeStr,
			VerificationCode: cert.VerificationCode,
			SignedAt:         signedAtISO,
		})
	case "2":
		if cert.HolderNameHash == nil || *cert.HolderNameHash == "" || cert.SHA256 == nil || *cert.SHA256 == "" {
			return sealCheckResult{}, nil
		}
		canonical, err = crypto.CanonicalCoAPayloadV2(crypto.CoAPayloadV2{
			V:                2,
			CertificateID:    cert.ID,
			OrganisationID:   cert.OrganisationID,
			Reference:        cert.Reference,
			ApplicationID:    cert.ApplicationID,
			DecisionID:       cert.DecisionID,
			Outcome:          outcomeStr,
			VerificationCode: cert.VerificationCode,
			SignedAt:         signedAtISO,
			HolderNameHash:   *cert.HolderNameHash,
			HolderDOBHash:    cert.HolderDOBHash,
			PDFSHA256:        *cert.SHA256,
		})
	default:
		return sealCheckResult{}, nil
	}
	if err != nil {
		return sealCheckResult{}, err
	}

	if crypto.CoAPayloadHash(canonical) != *cert.PayloadHash {
		return sealCheckResult{PayloadIntact: false, SignatureValid: false}, nil
	}

	var spki string
	if *cert.SigningKeyID != crypto.LocalDevKeyID {
		spki, _, err = h.loadSigningKey(ctx, *cert.SigningKeyID)
		if err != nil {
			return sealCheckResult{}, err
		}
	}

	localPEM := ""
	isProd := false
	if h.Cfg != nil {
		localPEM = h.Cfg.CoASigningLocalKeyPEM
		isProd = h.Cfg.IsProduction()
	}

	sigOK := crypto.VerifyCoASignature(crypto.VerifyCoAInput{
		Canonical:     canonical,
		SignatureB64:  *cert.Signature,
		Algorithm:     *cert.SigningAlgorithm,
		KeyID:         *cert.SigningKeyID,
		PublicKeySPKI: spki,
		LocalKeyPEM:   localPEM,
		IsProduction:  isProd,
	})
	return sealCheckResult{PayloadIntact: true, SignatureValid: sigOK}, nil
}

func (h *Handler) auditPublicVerification(ctx context.Context, orgID, certID *string, result, reason, ip, ua string) {
	if len(ua) > 512 {
		ua = ua[:512]
	}
	ev := audit.EventInput{
		Action:         "certificate.verified",
		ResourceType:   "certificate",
		ResourceID:     certID,
		Result:         result,
		Reason:         &reason,
		PlatformEvent:  orgID == nil,
		OrganisationID: orgID,
	}
	if ip != "" {
		ev.IPAddress = &ip
	}
	if ua != "" {
		ev.UserAgent = &ua
	}
	_, _ = audit.RecordAudit(ctx, h.Pool, ev)
}

func (h *Handler) effectiveLimiter() *middleware.RateLimiter {
	if h.Limiter != nil {
		return h.Limiter
	}
	h.fallbackOnce.Do(func() {
		h.fallbackLimiter = middleware.NewRateLimiter(middleware.NewMemoryCounterStore(nil), h.Cfg)
	})
	return h.fallbackLimiter
}

// VerifyCertificate performs offline public verification for `pagedata` and public callers.
// Never exposes applicant name, DOB, revoke reason, or replacement code.
func (h *Handler) VerifyCertificate(ctx context.Context, code, ip, ua string) (*CertificateLookup, error) {
	trimmed := strings.TrimSpace(code)
	if ok, _ := h.effectiveLimiter().LimitIP(ctx, verifyLookupPolicy, ip); !ok {
		return &CertificateLookup{Status: "rate_limited"}, nil
	}
	if trimmed == "" || len(trimmed) > 64 {
		h.auditPublicVerification(ctx, nil, nil, audit.ResultFailure, "not_found", ip, ua)
		return &CertificateLookup{Status: "not_found"}, nil
	}

	cert, err := h.findCertificateByCode(ctx, trimmed)
	if err != nil {
		return nil, err
	}
	if cert == nil {
		h.auditPublicVerification(ctx, nil, nil, audit.ResultFailure, "not_found", ip, ua)
		return &CertificateLookup{Status: "not_found"}, nil
	}

	var legalName string
	var tradingName *string
	orgName := "Unknown organisation"
	if err := h.Pool.QueryRow(ctx,
		`SELECT legal_name, trading_name FROM organisations WHERE id = $1 LIMIT 1`,
		cert.OrganisationID,
	).Scan(&legalName, &tradingName); err == nil {
		if tradingName != nil && strings.TrimSpace(*tradingName) != "" {
			orgName = strings.TrimSpace(*tradingName)
		} else if legalName != "" {
			orgName = legalName
		}
	}

	seal, err := h.checkSealOffline(ctx, cert)
	if err != nil {
		return nil, err
	}

	status := cert.Status
	if status == "revoked" && cert.SupersededByCertificateID != nil && *cert.SupersededByCertificateID != "" {
		status = "superseded"
	}
	var signedOn *string
	if cert.SignedAt != nil {
		s := cert.SignedAt.UTC().Format("2006-01-02")
		signedOn = &s
	}

	orgID := cert.OrganisationID
	certID := cert.ID
	h.auditPublicVerification(ctx, &orgID, &certID, audit.ResultSuccess, "lookup", ip, ua)

	isLegacy := cert.PayloadVersion == "legacy"
	valid := cert.Status == "signed" && seal.PayloadIntact && seal.SignatureValid
	provenanceNote := ""
	if isLegacy {
		valid = cert.Status == "signed"
		provenanceNote = "Issued before BlakPath — imported as a legacy organisation record."
	}

	return &CertificateLookup{
		Status: "ok",
		Verification: &PublicCertificateView{
			Valid:                valid,
			Reference:            cert.Reference,
			OrganisationName:     orgName,
			Status:               status,
			SignedOn:             signedOn,
			SignatureValid:       seal.SignatureValid,
			PayloadIntact:        seal.PayloadIntact,
			HolderBound:          cert.PayloadVersion == "2",
			IssuedBeforeBlakPath: isLegacy,
			ProvenanceNote:       provenanceNote,
		},
	}, nil
}

// CheckCertificateHolder compares verifier-supplied name/DOB against sealed holder hashes.
// Returns one of: "match", "match_name_only", "no_match", "unbound", "not_found", "rate_limited", "invalid".
func (h *Handler) CheckCertificateHolder(ctx context.Context, code string, input *CheckHolderInput, ip, ua string) (string, error) {
	trimmed := strings.TrimSpace(code)
	limitCode := trimmed
	if limitCode == "" {
		limitCode = "unknown"
	}
	if ok, _ := h.effectiveLimiter().EnforcePair(ctx, verifyHolderPolicy, ip, limitCode); !ok {
		return "rate_limited", nil
	}
	if input == nil || trimmed == "" || len(trimmed) > 64 {
		return "invalid", nil
	}
	name := strings.TrimSpace(input.Name)
	if name == "" || len(name) > 200 {
		return "invalid", nil
	}
	var dobPtr *string
	if input.DateOfBirth != nil {
		d := strings.TrimSpace(*input.DateOfBirth)
		if len(d) > 32 {
			return "invalid", nil
		}
		if d != "" {
			dobPtr = &d
		}
	}

	cert, err := h.findCertificateByCode(ctx, trimmed)
	if err != nil {
		return "", err
	}
	if cert == nil {
		h.auditPublicVerification(ctx, nil, nil, audit.ResultFailure, "not_found", ip, ua)
		return "not_found", nil
	}

	orgID := cert.OrganisationID
	certID := cert.ID
	sealed := cert.PayloadVersion == "2" &&
		cert.HolderBindingSalt != nil && *cert.HolderBindingSalt != "" &&
		cert.HolderNameHash != nil && *cert.HolderNameHash != "" &&
		(cert.Status == "signed" || cert.Status == "revoked")
	if !sealed {
		h.auditPublicVerification(ctx, &orgID, &certID, audit.ResultSuccess, "holder_unbound", ip, ua)
		return "unbound", nil
	}

	seal, err := h.checkSealOffline(ctx, cert)
	if err != nil {
		return "", err
	}
	if !seal.PayloadIntact || !seal.SignatureValid {
		h.auditPublicVerification(ctx, &orgID, &certID, audit.ResultSuccess, "holder_no_match", ip, ua)
		return "no_match", nil
	}

	status := crypto.VerifyHolderBinding(*cert.HolderBindingSalt, *cert.HolderNameHash, cert.HolderDOBHash, name, dobPtr)
	auditCode := "holder_no_match"
	if status == crypto.HolderMatch || status == crypto.HolderMatchNameOnly {
		auditCode = "holder_match"
	}
	h.auditPublicVerification(ctx, &orgID, &certID, audit.ResultSuccess, auditCode, ip, ua)
	return string(status), nil
}
