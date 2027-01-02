// Package certificates implements BlakPath's Confirmation of Aboriginality
// certificate templates, draft PDF generation, cryptographic signing (KMS or
// local dev key), revocation, re-issue, and offline public verification.
//
// PRODUCT INVARIANT: a certificate attests a decision authorised humans made
// and recorded. Nothing here computes, scores, ranks, predicts, or determines
// Aboriginality.
package certificates

import (
	"context"
	"time"

	"github.com/jusso-dev/BlakPath/backend/internal/storage"
)

// ObjectStore is the narrow subset of storage.S3Client used by certificates so
// tests can substitute an in-memory store without requiring live S3.
type ObjectStore interface {
	EvidenceBucket() string
	PutObjectBytes(ctx context.Context, params storage.PutObjectParams) error
	GetObjectBytes(ctx context.Context, params storage.GetObjectParams) ([]byte, error)
	PresignDownload(ctx context.Context, params storage.PresignDownloadParams) (*storage.PresignedDownload, error)
}

// CertificateTemplateView is the public/settings projection of a published template.
type CertificateTemplateView struct {
	ID            string `json:"id"`
	Version       int    `json:"version"`
	Wording       string `json:"wording"`
	SignatoryName string `json:"signatoryName"`
	SignatoryRole string `json:"signatoryRole"`
	HasLogo       bool   `json:"hasLogo"`
	ContentHash   string `json:"contentHash"`
	PublishedAt   string `json:"publishedAt"`
}

// PublishTemplateInput is the request body for POST /api/settings/certificate-template.
type PublishTemplateInput struct {
	Wording       string  `json:"wording"`
	SignatoryName string  `json:"signatoryName"`
	SignatoryRole string  `json:"signatoryRole"`
	LogoBase64    *string `json:"logoBase64"`
	ClearLogo     bool    `json:"clearLogo"`
}

// PublishTemplateResult is returned by POST /api/settings/certificate-template.
type PublishTemplateResult struct {
	Template  CertificateTemplateView `json:"template"`
	Unchanged bool                    `json:"unchanged"`
}

// CertificateItem is the staff-facing projection of a certificate row.
// Holder binding salt and hashes are deliberately omitted from JSON output.
type CertificateItem struct {
	ID                        string     `json:"id"`
	OrganisationID            string     `json:"organisationId"`
	ApplicationID             string     `json:"applicationId"`
	DecisionID                string     `json:"decisionId"`
	TemplateID                *string    `json:"templateId"`
	SupersedesCertificateID   *string    `json:"supersedesCertificateId"`
	SupersededByCertificateID *string    `json:"supersededByCertificateId"`
	Reference                 string     `json:"reference"`
	Status                    string     `json:"status"`
	PDFObjectKey              *string    `json:"pdfObjectKey"`
	SHA256                    *string    `json:"sha256"`
	PayloadVersion            string     `json:"payloadVersion"`
	PayloadHash               *string    `json:"payloadHash"`
	Signature                 *string    `json:"signature"`
	SigningAlgorithm          *string    `json:"signingAlgorithm"`
	SigningKeyID              *string    `json:"signingKeyId"`
	VerificationCode          string     `json:"verificationCode"`
	SignedByUserID            *string    `json:"signedByUserId"`
	SignedAt                  *time.Time `json:"signedAt"`
	RevokedByUserID           *string    `json:"revokedByUserId"`
	RevokedAt                 *time.Time `json:"revokedAt"`
	RevokedReason             *string    `json:"revokedReason"`
	CreatedAt                 time.Time  `json:"createdAt"`
	UpdatedAt                 time.Time  `json:"updatedAt"`
	Version                   time.Time  `json:"version"`
	DeletedAt                 *time.Time `json:"deletedAt"`
}

// GenerateCertificateInput is the request payload for POST /api/certificates.
type GenerateCertificateInput struct {
	DecisionID string `json:"decisionId"`
}

// RevokeCertificateInput is the request payload for POST /api/certificates/{id}/revoke.
type RevokeCertificateInput struct {
	Reason string `json:"reason"`
}

// CheckHolderInput is the request payload for POST /api/public/verify/{code}.
type CheckHolderInput struct {
	Name        string  `json:"name"`
	DateOfBirth *string `json:"dateOfBirth"`
}

// PublicCertificateView is the ONLY projection returned on public verification.
// Never includes applicant name, date of birth, revoke reason, or replacement code.
type PublicCertificateView struct {
	Valid                bool    `json:"valid"`
	Reference            string  `json:"reference"`
	OrganisationName     string  `json:"organisationName"`
	Status               string  `json:"status"`
	SignedOn             *string `json:"signedOn"`
	SignatureValid       bool    `json:"signatureValid"`
	PayloadIntact        bool    `json:"payloadIntact"`
	HolderBound          bool    `json:"holderBound"`
	IssuedBeforeBlakPath bool    `json:"issuedBeforeBlakPath,omitempty"`
	ProvenanceNote       string  `json:"provenanceNote,omitempty"`
}

// CertificateLookup is returned by VerifyCertificate for pagedata and callers.
type CertificateLookup struct {
	Status       string                 `json:"status"` // "ok" | "not_found" | "rate_limited"
	Verification *PublicCertificateView `json:"verification,omitempty"`
}
