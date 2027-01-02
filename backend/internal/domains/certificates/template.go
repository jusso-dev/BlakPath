package certificates

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
	"github.com/jusso-dev/BlakPath/backend/internal/storage"
)

const (
	// CertificateLogoMaxBytes caps decoded certificate logo uploads at 512 KiB.
	CertificateLogoMaxBytes = 512 * 1024

	unprintableTextMessage = "Use plain text the certificate font can print."
	invalidLogoMessage     = "Logo must be a PNG or JPEG under 512 KB."
)

type certificateTemplateRow struct {
	ID              string
	OrganisationID  string
	TemplateVersion int
	Wording         string
	SignatoryName   string
	SignatoryRole   string
	LogoObjectKey   *string
	LogoContentType *string
	LogoSHA256      *string
	ContentHash     string
	CreatedByUserID *string
	CreatedAt       time.Time
}

func (r certificateTemplateRow) toView() CertificateTemplateView {
	return CertificateTemplateView{
		ID:            r.ID,
		Version:       r.TemplateVersion,
		Wording:       r.Wording,
		SignatoryName: r.SignatoryName,
		SignatoryRole: r.SignatoryRole,
		HasLogo:       r.LogoObjectKey != nil && *r.LogoObjectKey != "",
		ContentHash:   r.ContentHash,
		PublishedAt:   r.CreatedAt.UTC().Format("2006-01-02T15:04:05.000Z"),
	}
}

var certPunctuationReplacer = strings.NewReplacer(
	"\u2018", "'",
	"\u2019", "'",
	"\u201C", `"`,
	"\u201D", `"`,
	"\u2013", "-",
	"\u2014", "-",
	"\u2026", "...",
	"\u00A0", " ",
	"\r\n", "\n",
	"\r", "\n",
)

// NormalizeCertificateText flattens smart punctuation and line endings.
func NormalizeCertificateText(value string) string {
	return certPunctuationReplacer.Replace(value)
}

// IsCertificatePrintable reports whether every rune is supported by the Noto Sans certificate font.
func IsCertificatePrintable(value string) bool {
	for _, r := range value {
		if r == '\n' {
			continue
		}
		if (r >= 0x0020 && r <= 0x007E) ||
			(r >= 0x00A0 && r <= 0x024F) ||
			(r >= 0x0300 && r <= 0x036F) ||
			(r >= 0x1E00 && r <= 0x1EFF) {
			continue
		}
		return false
	}
	return true
}

// DetectLogoType sniffs PNG or JPEG from magic bytes (never trusts declared MIME).
func DetectLogoType(data []byte) string {
	if len(data) >= 8 &&
		data[0] == 0x89 && data[1] == 0x50 && data[2] == 0x4E && data[3] == 0x47 &&
		data[4] == 0x0D && data[5] == 0x0A && data[6] == 0x1A && data[7] == 0x0A {
		return "image/png"
	}
	if len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF {
		return "image/jpeg"
	}
	return ""
}

// TemplateContentHash computes the canonical SHA-256 hash of a template version
// matching TypeScript `templateContentHash` (exact JSON key order, no HTML escaping).
func TemplateContentHash(wording, signatoryName, signatoryRole string, logoSHA256 *string) string {
	payload := struct {
		Wording       string  `json:"wording"`
		SignatoryName string  `json:"signatoryName"`
		SignatoryRole string  `json:"signatoryRole"`
		LogoSHA256    *string `json:"logoSha256"`
	}{
		Wording:       wording,
		SignatoryName: signatoryName,
		SignatoryRole: signatoryRole,
		LogoSHA256:    logoSHA256,
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(payload)
	b := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func validatePrintableField(raw string, minLen, maxLen int) (string, error) {
	cleaned := strings.TrimSpace(NormalizeCertificateText(raw))
	n := utf8.RuneCountInString(cleaned)
	if n < minLen || n > maxLen {
		return "", db.ErrValidation("Invalid request")
	}
	if !IsCertificatePrintable(cleaned) {
		return "", db.ErrValidation(unprintableTextMessage)
	}
	return cleaned, nil
}

func (h *Handler) loadCurrentTemplate(ctx context.Context, scope *db.TenantScope) (*certificateTemplateRow, error) {
	var row certificateTemplateRow
	err := scope.QueryRow(ctx,
		`SELECT id, organisation_id, template_version, wording, signatory_name, signatory_role,
		        logo_object_key, logo_content_type, logo_sha256, content_hash, created_by_user_id, created_at
		 FROM certificate_templates
		 WHERE organisation_id = $1
		 ORDER BY template_version DESC
		 LIMIT 1`,
		scope.OrgID,
	).Scan(
		&row.ID, &row.OrganisationID, &row.TemplateVersion, &row.Wording, &row.SignatoryName,
		&row.SignatoryRole, &row.LogoObjectKey, &row.LogoContentType, &row.LogoSHA256,
		&row.ContentHash, &row.CreatedByUserID, &row.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := scope.AssertOwned(row.OrganisationID); err != nil {
		return nil, err
	}
	return &row, nil
}

// GetCertificateTemplate returns the active organisation's latest published template (or nil).
func (h *Handler) GetCertificateTemplate(ctx context.Context) (*CertificateTemplateView, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if !tc.HasPermission(string(permissions.PermTenantConfigure)) {
		return nil, db.ErrForbidden()
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	row, err := h.loadCurrentTemplate(ctx, scope)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, nil
	}
	view := row.toView()
	return &view, nil
}

// PublishCertificateTemplate publishes a new immutable certificate template version
// when wording, signatory, or logo changed; identical content returns unchanged: true.
func (h *Handler) PublishCertificateTemplate(ctx context.Context, input PublishTemplateInput) (*PublishTemplateResult, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if !tc.HasPermission(string(permissions.PermTenantConfigure)) {
		return nil, db.ErrForbidden()
	}

	wording, err := validatePrintableField(input.Wording, 20, 1200)
	if err != nil {
		return nil, err
	}
	signatoryName, err := validatePrintableField(input.SignatoryName, 1, 200)
	if err != nil {
		return nil, err
	}
	signatoryRole, err := validatePrintableField(input.SignatoryRole, 1, 200)
	if err != nil {
		return nil, err
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	current, err := h.loadCurrentTemplate(ctx, scope)
	if err != nil {
		return nil, err
	}

	var (
		logoBytes       []byte
		logoContentType *string
		logoSHA256      *string
		logoObjectKey   *string
	)
	if input.LogoBase64 != nil && strings.TrimSpace(*input.LogoBase64) != "" {
		b64 := strings.TrimSpace(*input.LogoBase64)
		if len(b64) > 700_000 {
			return nil, db.NewAppError(400, "CERTIFICATE_TEMPLATE_INPUT", invalidLogoMessage)
		}
		decoded, err := base64.StdEncoding.DecodeString(b64)
		if err != nil || len(decoded) == 0 || len(decoded) > CertificateLogoMaxBytes {
			return nil, db.NewAppError(400, "CERTIFICATE_TEMPLATE_INPUT", invalidLogoMessage)
		}
		ct := DetectLogoType(decoded)
		if ct == "" {
			return nil, db.NewAppError(400, "CERTIFICATE_TEMPLATE_INPUT", invalidLogoMessage)
		}
		sum := sha256.Sum256(decoded)
		hashHex := hex.EncodeToString(sum[:])
		logoBytes = decoded
		logoContentType = &ct
		logoSHA256 = &hashHex
	} else if !input.ClearLogo && current != nil {
		logoContentType = current.LogoContentType
		logoSHA256 = current.LogoSHA256
		logoObjectKey = current.LogoObjectKey
	}

	contentHash := TemplateContentHash(wording, signatoryName, signatoryRole, logoSHA256)
	if current != nil && current.ContentHash == contentHash {
		return &PublishTemplateResult{
			Template:  current.toView(),
			Unchanged: true,
		}, nil
	}

	nextVersion := 1
	if current != nil {
		nextVersion = current.TemplateVersion + 1
	}

	id := db.NewUUIDv7()
	if len(logoBytes) > 0 && logoContentType != nil {
		ext := "jpg"
		if *logoContentType == "image/png" {
			ext = "png"
		}
		key, err := storage.ObjectKey(scope.OrgID, "certificate-logos", id+"."+ext)
		if err != nil {
			return nil, err
		}
		if h.Storage == nil {
			return nil, db.NewAppError(500, "INTERNAL_ERROR", "Internal error")
		}
		if err := h.Storage.PutObjectBytes(ctx, storage.PutObjectParams{
			Bucket:      h.Storage.EvidenceBucket(),
			Key:         key,
			Body:        logoBytes,
			ContentType: *logoContentType,
			OrgID:       scope.OrgID,
		}); err != nil {
			return nil, err
		}
		logoObjectKey = &key
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var created certificateTemplateRow
	err = tx.QueryRow(ctx,
		`INSERT INTO certificate_templates (
			id, organisation_id, template_version, wording, signatory_name, signatory_role,
			logo_object_key, logo_content_type, logo_sha256, content_hash, created_by_user_id
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		RETURNING id, organisation_id, template_version, wording, signatory_name, signatory_role,
		          logo_object_key, logo_content_type, logo_sha256, content_hash, created_by_user_id, created_at`,
		id, scope.OrgID, nextVersion, wording, signatoryName, signatoryRole,
		logoObjectKey, logoContentType, logoSHA256, contentHash, tc.UserID,
	).Scan(
		&created.ID, &created.OrganisationID, &created.TemplateVersion, &created.Wording,
		&created.SignatoryName, &created.SignatoryRole, &created.LogoObjectKey,
		&created.LogoContentType, &created.LogoSHA256, &created.ContentHash,
		&created.CreatedByUserID, &created.CreatedAt,
	)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "certificate_templates_org_version_unique" {
			return nil, db.ErrConcurrencyConflict("The certificate template changed. Refresh and try again.")
		}
		return nil, err
	}

	var beforeMeta *audit.MetaInput
	if current != nil {
		beforeMeta = &audit.MetaInput{
			Data:  map[string]any{"version": current.TemplateVersion, "contentHash": current.ContentHash},
			Allow: []string{"version", "contentHash"},
		}
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "certificate.template_published",
		ResourceType: "certificate_template",
		ResourceID:   &created.ID,
		Result:       audit.ResultSuccess,
		Before:       beforeMeta,
		After: &audit.MetaInput{
			Data:  map[string]any{"version": created.TemplateVersion, "contentHash": created.ContentHash},
			Allow: []string{"version", "contentHash"},
		},
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &PublishTemplateResult{
		Template:  created.toView(),
		Unchanged: false,
	}, nil
}
