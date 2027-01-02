package forms

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/config"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
	"github.com/jusso-dev/BlakPath/backend/internal/storage"
	"github.com/jusso-dev/BlakPath/backend/internal/tenantcrypto"
)

// PRODUCT INVARIANT: forms only collect information a human provides.
// Nothing here scores, ranks, predicts, or determines a person's Aboriginality.

const (
	// MaxEvidenceBytes is the 25 MiB upload ceiling matching src/domains/evidence/status.ts.
	MaxEvidenceBytes = 25 * 1024 * 1024
)

var allowedEvidenceContentTypes = map[string]bool{
	"application/pdf":    true,
	"image/jpeg":         true,
	"image/png":          true,
	"image/tiff":         true,
	"image/heic":         true,
	"image/heif":         true,
	"application/msword": true,
	"application/vnd.openxmlformats-officedocument.wordprocessingml.document": true,
}

var operationalOrgStatuses = map[string]bool{
	"draft":      true,
	"onboarding": true,
	"active":     true,
}

// ObjectStore is the narrow S3 surface required by public form file uploads.
// Satisfied by *storage.S3Client.
type ObjectStore interface {
	QuarantineBucket() string
	PresignUpload(ctx context.Context, params storage.PresignUploadParams) (*storage.PresignedUpload, error)
	HeadObject(ctx context.Context, params storage.HeadObjectParams) (*storage.HeadObjectResult, error)
}

// ErrFormTokenInvalid returns the non-leaking 404 for any bad/expired/used/revoked token.
func ErrFormTokenInvalid() *db.AppError {
	return db.NewAppError(404, "FORM_TOKEN_INVALID", "This form link is invalid or has expired.")
}

// ErrFormResponseAlreadyLinked returns 409 when a response already has a case.
func ErrFormResponseAlreadyLinked() *db.AppError {
	return db.NewAppError(409, "FORM_RESPONSE_ALREADY_LINKED", "This response is already linked to a case.")
}

// ErrFormNoticeStale returns 409 when the respondent acknowledged an older collection notice.
func ErrFormNoticeStale() *db.AppError {
	return db.NewAppError(
		409,
		"STALE_PRIVACY_NOTICE",
		"The collection notice was updated while you were completing this form. Save your draft and reload the page to review and acknowledge the updated notice.",
	)
}

// ErrEvidenceUploadIncomplete returns 409 when the quarantine object is missing or mismatched.
func ErrEvidenceUploadIncomplete() *db.AppError {
	return db.NewAppError(409, "EVIDENCE_UPLOAD_INCOMPLETE", "Upload incomplete")
}

// FormRow represents a row from the `forms` table.
type FormRow struct {
	ID              string      `json:"id"`
	OrganisationID  string      `json:"organisationId"`
	Title           string      `json:"title"`
	Description     *string     `json:"description"`
	Fields          []FormField `json:"fields"`
	Status          string      `json:"status"`
	ApplicationID   *string     `json:"applicationId"`
	CreatedByUserID *string     `json:"createdByUserId"`
	CreatedAt       time.Time   `json:"createdAt"`
	UpdatedAt       time.Time   `json:"updatedAt"`
	Version         time.Time   `json:"version"`
	DeletedAt       *time.Time  `json:"deletedAt"`
}

// FormInvitation is the API-safe representation of a `form_invitations` row.
// `token_seal` and `draft_answers` are deliberately never exposed here.
type FormInvitation struct {
	ID             string     `json:"id"`
	OrganisationID string     `json:"organisationId"`
	FormID         string     `json:"formId"`
	TokenHash      string     `json:"tokenHash"`
	RecipientName  *string    `json:"recipientName"`
	RecipientEmail *string    `json:"recipientEmail"`
	Status         string     `json:"status"`
	ExpiresAt      *time.Time `json:"expiresAt"`
	SentByUserID   *string    `json:"sentByUserId"`
	OpenedAt       *time.Time `json:"openedAt"`
	CompletedAt    *time.Time `json:"completedAt"`
	DraftSavedAt   *time.Time `json:"draftSavedAt"`
	DraftExpiresAt *time.Time `json:"draftExpiresAt"`
	CreatedAt      time.Time  `json:"createdAt"`
	UpdatedAt      time.Time  `json:"updatedAt"`
}

// FormResponseRow is a decrypted row from `form_responses`.
type FormResponseRow struct {
	ID                   string         `json:"id"`
	OrganisationID       string         `json:"organisationId"`
	FormID               string         `json:"formId"`
	InvitationID         *string        `json:"invitationId"`
	Answers              map[string]any `json:"answers"`
	ApplicationID        *string        `json:"applicationId"`
	RespondentName       *string        `json:"respondentName"`
	RespondentEmail      *string        `json:"respondentEmail"`
	SubmittedAt          time.Time      `json:"submittedAt"`
	IPAddress            *string        `json:"ipAddress"`
	NoticeAcknowledgedAt *time.Time     `json:"noticeAcknowledgedAt"`
	NoticeVersion        *string        `json:"noticeVersion"`
	NoticeSHA256         *string        `json:"noticeSha256"`
	AnonymisedAt         *time.Time     `json:"anonymisedAt"`
	CreatedAt            time.Time      `json:"createdAt"`
	UpdatedAt            time.Time      `json:"updatedAt"`
	DeletedAt            *time.Time     `json:"deletedAt"`
}

// PublicFormDraft holds decrypted partial answers for a live invitation token.
type PublicFormDraft struct {
	Answers   map[string]any `json:"answers"`
	ExpiresAt string         `json:"expiresAt"`
}

// PublicFormConsentWording is the organisation's APP 5 collection notice.
type PublicFormConsentWording struct {
	Title   *string `json:"title"`
	Body    string  `json:"body"`
	Version *string `json:"version"`
	SHA256  string  `json:"sha256"`
}

// PublicForm is the recipient-facing view of a form loaded via token.
type PublicForm struct {
	FormID         string                    `json:"formId"`
	Title          string                    `json:"title"`
	Description    *string                   `json:"description"`
	Fields         []FormField               `json:"fields"`
	Draft          *PublicFormDraft          `json:"draft"`
	ConsentWording *PublicFormConsentWording `json:"consentWording"`
}

// CaseFormResponse is a submitted form response attached to an application.
type CaseFormResponse struct {
	ID                   string         `json:"id"`
	FormID               string         `json:"formId"`
	FormTitle            string         `json:"formTitle"`
	Fields               []FormField    `json:"fields"`
	RespondentName       *string        `json:"respondentName"`
	RespondentEmail      *string        `json:"respondentEmail"`
	SubmittedAt          time.Time      `json:"submittedAt"`
	Answers              map[string]any `json:"answers"`
	NoticeAcknowledgedAt *time.Time     `json:"noticeAcknowledgedAt"`
	NoticeVersion        *string        `json:"noticeVersion"`
	NoticeSHA256         *string        `json:"noticeSha256"`
}

// CreateFormInput is the payload for POST /api/forms.
type CreateFormInput struct {
	Title         string  `json:"title"`
	Description   *string `json:"description"`
	ApplicationID *string `json:"applicationId"`
}

// UpdateFormInput is the payload for PATCH /api/forms/{id}.
type UpdateFormInput struct {
	Title        *string         `json:"title"`
	Description  json.RawMessage `json:"description"`
	Fields       *[]FormField    `json:"fields"`
	SeenRevision *string         `json:"seenRevision"`
}

// CreateInvitationInput is the payload for POST /api/forms/{id}/invitations.
type CreateInvitationInput struct {
	RecipientName  *string `json:"recipientName"`
	RecipientEmail *string `json:"recipientEmail"`
	ExpiresInDays  *int    `json:"expiresInDays"`
}

// CreatedInvitation bundles a newly minted invitation and its one-time raw token.
type CreatedInvitation struct {
	Invitation FormInvitation `json:"invitation"`
	Token      string         `json:"-"`
	Path       string         `json:"path"`
	URL        string         `json:"url"`
}

// LinkResponseInput is the payload for POST /api/forms/{id}/responses/{responseId}/case.
type LinkResponseInput struct {
	ApplicationID *string `json:"applicationId"`
	Reference     *string `json:"reference"`
}

// PublicFileUploadInput is the payload for POST /api/public/forms/{token}/files.
type PublicFileUploadInput struct {
	FileName    string `json:"fileName"`
	ContentType string `json:"contentType"`
	SizeBytes   int64  `json:"sizeBytes"`
	FieldKey    string `json:"fieldKey"`
}

// PublicFileUploadResult is returned on 201 from POST /api/public/forms/{token}/files.
type PublicFileUploadResult struct {
	EvidenceID string                `json:"evidenceId"`
	Upload     PublicPresignedUpload `json:"upload"`
}

// PublicPresignedUpload carries the presigned PUT URL and exact headers.
type PublicPresignedUpload struct {
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
}

// NoticeAcknowledgementInput is the APP 5 notice acknowledgement sent on public submit.
type NoticeAcknowledgementInput struct {
	Acknowledged *bool   `json:"acknowledged"`
	Version      *string `json:"version"`
	SHA256       string  `json:"sha256"`
}

// Service implements staff and public custom form operations.
type Service struct {
	pool                   *pgxpool.Pool
	cfg                    *config.Config
	crypto                 *tenantcrypto.Service
	store                  ObjectStore
	enqueueInvitationEmail func(ctx context.Context, orgID, invitationID, correlationID string) error
	enqueueEvidenceScan    func(ctx context.Context, orgID, evidenceID, correlationID string) error
}

// ServiceOptions configures optional collaborators for Service.
type ServiceOptions struct {
	Pool                   *pgxpool.Pool
	Config                 *config.Config
	Crypto                 *tenantcrypto.Service
	Store                  ObjectStore
	EnqueueInvitationEmail func(ctx context.Context, orgID, invitationID, correlationID string) error
	EnqueueEvidenceScan    func(ctx context.Context, orgID, evidenceID, correlationID string) error
}

// NewService constructs a forms Service.
func NewService(opts ServiceOptions) *Service {
	return &Service{
		pool:                   opts.Pool,
		cfg:                    opts.Config,
		crypto:                 opts.Crypto,
		store:                  opts.Store,
		enqueueInvitationEmail: opts.EnqueueInvitationEmail,
		enqueueEvidenceScan:    opts.EnqueueEvidenceScan,
	}
}

func requireFormManage(tc *db.TenantContext) error {
	if tc == nil {
		return db.ErrForbidden()
	}
	if tc.HasPermission(string(permissions.PermApplicationReadAny)) ||
		tc.HasPermission(string(permissions.PermApplicationUpdateIntake)) {
		return nil
	}
	return db.ErrForbidden()
}

func scanFormRow(row pgx.Row, versionTextOut *string) (FormRow, error) {
	var (
		f         FormRow
		fieldsRaw []byte
		verText   string
	)
	var err error
	if versionTextOut != nil {
		err = row.Scan(
			&f.ID, &f.OrganisationID, &f.Title, &f.Description, &fieldsRaw,
			&f.Status, &f.ApplicationID, &f.CreatedByUserID,
			&f.CreatedAt, &f.UpdatedAt, &f.Version, &f.DeletedAt, &verText,
		)
		*versionTextOut = verText
	} else {
		err = row.Scan(
			&f.ID, &f.OrganisationID, &f.Title, &f.Description, &fieldsRaw,
			&f.Status, &f.ApplicationID, &f.CreatedByUserID,
			&f.CreatedAt, &f.UpdatedAt, &f.Version, &f.DeletedAt,
		)
	}
	if err != nil {
		return FormRow{}, err
	}
	f.Fields = ParseFieldsJSON(fieldsRaw)
	return f, nil
}

func scanInvitationRow(row pgx.Row) (FormInvitation, error) {
	var inv FormInvitation
	err := row.Scan(
		&inv.ID, &inv.OrganisationID, &inv.FormID, &inv.TokenHash,
		&inv.RecipientName, &inv.RecipientEmail, &inv.Status, &inv.ExpiresAt,
		&inv.SentByUserID, &inv.OpenedAt, &inv.CompletedAt,
		&inv.DraftSavedAt, &inv.DraftExpiresAt, &inv.CreatedAt, &inv.UpdatedAt,
	)
	return inv, err
}

func (s *Service) loadFormClaim(ctx context.Context, scope *db.TenantScope, id string) (FormRow, string, bool, error) {
	if !db.IsUUID(id) {
		return FormRow{}, "", false, nil
	}
	var verText string
	f, err := scanFormRow(scope.QueryRow(ctx, `
		SELECT id, organisation_id, title, description, fields, status,
		       application_id, created_by_user_id, created_at, updated_at,
		       version, deleted_at, version::text
		FROM forms
		WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
		LIMIT 1
	`, scope.OrgID, id), &verText)
	if errors.Is(err, pgx.ErrNoRows) {
		return FormRow{}, "", false, nil
	}
	if err != nil {
		return FormRow{}, "", false, err
	}
	if err := scope.AssertOwned(f.OrganisationID); err != nil {
		return FormRow{}, "", false, err
	}
	return f, verText, true, nil
}

// ListForms returns all non-deleted forms for the active organisation.
func (s *Service) ListForms(ctx context.Context) ([]FormRow, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireFormManage(tc); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, s.pool)
	if err != nil {
		return nil, err
	}
	rows, err := scope.Query(ctx, `
		SELECT id, organisation_id, title, description, fields, status,
		       application_id, created_by_user_id, created_at, updated_at,
		       version, deleted_at
		FROM forms
		WHERE organisation_id = $1 AND deleted_at IS NULL
		ORDER BY created_at DESC
	`, scope.OrgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]FormRow, 0)
	for rows.Next() {
		f, err := scanFormRow(rows, nil)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// GetForm loads a single non-deleted form in the active organisation.
func (s *Service) GetForm(ctx context.Context, formID string) (FormRow, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return FormRow{}, err
	}
	if err := requireFormManage(tc); err != nil {
		return FormRow{}, err
	}
	scope, err := db.ScopeFromContext(ctx, s.pool)
	if err != nil {
		return FormRow{}, err
	}
	f, _, found, err := s.loadFormClaim(ctx, scope, formID)
	if err != nil {
		return FormRow{}, err
	}
	if !found {
		return FormRow{}, db.ErrForbidden()
	}
	return f, nil
}

// CreateForm creates a new draft form in the active organisation.
func (s *Service) CreateForm(ctx context.Context, input CreateFormInput) (FormRow, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return FormRow{}, err
	}
	if err := requireFormManage(tc); err != nil {
		return FormRow{}, err
	}
	title := strings.TrimSpace(input.Title)
	if title == "" || utf8.RuneCountInString(title) > 200 {
		return FormRow{}, db.ErrValidation()
	}
	var desc *string
	if input.Description != nil {
		d := strings.TrimSpace(*input.Description)
		if utf8.RuneCountInString(d) > 2000 {
			return FormRow{}, db.ErrValidation()
		}
		desc = &d
	}
	scope, err := db.ScopeFromContext(ctx, s.pool)
	if err != nil {
		return FormRow{}, err
	}
	var appID *string
	if input.ApplicationID != nil && *input.ApplicationID != "" {
		if !db.IsUUID(*input.ApplicationID) {
			return FormRow{}, db.ErrValidation()
		}
		var ownedOrg string
		err := scope.QueryRow(ctx, `
			SELECT organisation_id FROM applications
			WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
			LIMIT 1
		`, scope.OrgID, *input.ApplicationID).Scan(&ownedOrg)
		if errors.Is(err, pgx.ErrNoRows) {
			return FormRow{}, db.ErrForbidden()
		}
		if err != nil {
			return FormRow{}, err
		}
		if err := scope.AssertOwned(ownedOrg); err != nil {
			return FormRow{}, err
		}
		v := *input.ApplicationID
		appID = &v
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return FormRow{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	id := db.NewUUIDv7()
	created, err := scanFormRow(tx.QueryRow(ctx, `
		INSERT INTO forms (id, organisation_id, title, description, application_id, created_by_user_id, fields, status)
		VALUES ($1, $2, $3, $4, $5, $6, '[]'::jsonb, 'draft')
		RETURNING id, organisation_id, title, description, fields, status,
		          application_id, created_by_user_id, created_at, updated_at,
		          version, deleted_at
	`, id, scope.OrgID, title, desc, appID, tc.UserID), nil)
	if err != nil {
		return FormRow{}, err
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "form.created",
		ResourceType: "form",
		ResourceID:   &created.ID,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data:  map[string]any{"title": created.Title},
			Allow: []string{"title"},
		},
	}); err != nil {
		return FormRow{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return FormRow{}, err
	}
	return created, nil
}

// UpdateForm updates a form's title, description, and/or fields with optimistic
// seenRevision and row-version checks.
func (s *Service) UpdateForm(ctx context.Context, formID string, input UpdateFormInput) (FormRow, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return FormRow{}, err
	}
	if err := requireFormManage(tc); err != nil {
		return FormRow{}, err
	}

	hasTitle := input.Title != nil
	hasDesc := len(input.Description) > 0
	hasFields := input.Fields != nil
	if !hasTitle && !hasDesc && !hasFields {
		return FormRow{}, db.ErrValidation()
	}
	if input.SeenRevision != nil && len(*input.SeenRevision) > 64 {
		return FormRow{}, db.ErrValidation()
	}

	var newTitle string
	if hasTitle {
		newTitle = strings.TrimSpace(*input.Title)
		if newTitle == "" || utf8.RuneCountInString(newTitle) > 200 {
			return FormRow{}, db.ErrValidation()
		}
	}
	var newDesc *string
	if hasDesc {
		if string(input.Description) != "null" {
			var d string
			if err := json.Unmarshal(input.Description, &d); err != nil {
				return FormRow{}, db.ErrValidation()
			}
			d = strings.TrimSpace(d)
			if utf8.RuneCountInString(d) > 2000 {
				return FormRow{}, db.ErrValidation()
			}
			newDesc = &d
		}
	}
	var fieldsJSON []byte
	if hasFields {
		validated, err := ValidateFormFields(*input.Fields)
		if err != nil {
			return FormRow{}, db.ErrValidation()
		}
		fieldsJSON, err = json.Marshal(validated)
		if err != nil {
			return FormRow{}, err
		}
	}

	scope, err := db.ScopeFromContext(ctx, s.pool)
	if err != nil {
		return FormRow{}, err
	}
	existing, verText, found, err := s.loadFormClaim(ctx, scope, formID)
	if err != nil {
		return FormRow{}, err
	}
	if !found {
		return FormRow{}, db.ErrForbidden()
	}

	const changedMsg = "Someone else changed this form after you opened it."
	if input.SeenRevision != nil && *input.SeenRevision != FormRevision(existing.Title, existing.Description, existing.Fields) {
		return FormRow{}, db.ErrConcurrencyConflict(changedMsg)
	}

	finalTitle := existing.Title
	if hasTitle {
		finalTitle = newTitle
	}
	finalDesc := existing.Description
	if hasDesc {
		finalDesc = newDesc
	}
	if !hasFields {
		fieldsJSON, err = json.Marshal(existing.Fields)
		if err != nil {
			return FormRow{}, err
		}
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return FormRow{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	updated, err := scanFormRow(tx.QueryRow(ctx, `
		UPDATE forms
		SET title = $1, description = $2, fields = $3::jsonb,
		    updated_at = now(), version = clock_timestamp()
		WHERE organisation_id = $4 AND id = $5 AND version = $6::timestamptz AND deleted_at IS NULL
		RETURNING id, organisation_id, title, description, fields, status,
		          application_id, created_by_user_id, created_at, updated_at,
		          version, deleted_at
	`, finalTitle, finalDesc, string(fieldsJSON), scope.OrgID, formID, verText), nil)
	if errors.Is(err, pgx.ErrNoRows) {
		return FormRow{}, db.ErrConcurrencyConflict(changedMsg)
	}
	if err != nil {
		return FormRow{}, err
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "form.updated",
		ResourceType: "form",
		ResourceID:   &formID,
		Result:       audit.ResultSuccess,
	}); err != nil {
		return FormRow{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return FormRow{}, err
	}
	return updated, nil
}

// SetFormStatus transitions a form's status to "published" or "closed".
func (s *Service) SetFormStatus(ctx context.Context, formID, status string) (FormRow, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return FormRow{}, err
	}
	if err := requireFormManage(tc); err != nil {
		return FormRow{}, err
	}
	var action string
	switch status {
	case "published":
		action = "form.published"
	case "closed":
		action = "form.closed"
	default:
		return FormRow{}, db.ErrValidation()
	}

	scope, err := db.ScopeFromContext(ctx, s.pool)
	if err != nil {
		return FormRow{}, err
	}
	existing, verText, found, err := s.loadFormClaim(ctx, scope, formID)
	if err != nil {
		return FormRow{}, err
	}
	if !found {
		return FormRow{}, db.ErrForbidden()
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return FormRow{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	updated, err := scanFormRow(tx.QueryRow(ctx, `
		UPDATE forms
		SET status = $1, updated_at = now(), version = clock_timestamp()
		WHERE organisation_id = $2 AND id = $3 AND status = $4 AND version = $5::timestamptz AND deleted_at IS NULL
		RETURNING id, organisation_id, title, description, fields, status,
		          application_id, created_by_user_id, created_at, updated_at,
		          version, deleted_at
	`, status, scope.OrgID, formID, existing.Status, verText), nil)
	if errors.Is(err, pgx.ErrNoRows) {
		return FormRow{}, db.ErrConcurrencyConflict("This form changed while you were working. Refresh and try again.")
	}
	if err != nil {
		return FormRow{}, err
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       action,
		ResourceType: "form",
		ResourceID:   &formID,
		Result:       audit.ResultSuccess,
	}); err != nil {
		return FormRow{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return FormRow{}, err
	}
	return updated, nil
}

// ListInvitations lists all invitations for a form in the active organisation.
func (s *Service) ListInvitations(ctx context.Context, formID string) ([]FormInvitation, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireFormManage(tc); err != nil {
		return nil, err
	}
	if !db.IsUUID(formID) {
		return nil, db.ErrForbidden()
	}
	scope, err := db.ScopeFromContext(ctx, s.pool)
	if err != nil {
		return nil, err
	}
	rows, err := scope.Query(ctx, `
		SELECT id, organisation_id, form_id, token_hash, recipient_name, recipient_email,
		       status, expires_at, sent_by_user_id, opened_at, completed_at,
		       draft_saved_at, draft_expires_at, created_at, updated_at
		FROM form_invitations
		WHERE organisation_id = $1 AND form_id = $2
		ORDER BY created_at DESC
	`, scope.OrgID, formID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]FormInvitation, 0)
	for rows.Next() {
		inv, err := scanInvitationRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, inv)
	}
	return out, rows.Err()
}

// CreateInvitation mints a nanoid(36) token, stores its SHA-256 hash and sealed
// copy, audits the event, and returns the raw token exactly once.
func (s *Service) CreateInvitation(ctx context.Context, formID string, input CreateInvitationInput) (CreatedInvitation, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return CreatedInvitation{}, err
	}
	if err := requireFormManage(tc); err != nil {
		return CreatedInvitation{}, err
	}

	var recipientName *string
	if input.RecipientName != nil {
		n := strings.TrimSpace(*input.RecipientName)
		if n == "" || utf8.RuneCountInString(n) > 200 {
			return CreatedInvitation{}, db.ErrValidation()
		}
		recipientName = &n
	}
	var recipientEmail *string
	if input.RecipientEmail != nil {
		e := strings.TrimSpace(*input.RecipientEmail)
		if !isValidEmail(e) {
			return CreatedInvitation{}, db.ErrValidation()
		}
		recipientEmail = &e
	}
	days := 14
	if input.ExpiresInDays != nil {
		days = *input.ExpiresInDays
	}
	if days < 1 || days > 90 {
		return CreatedInvitation{}, db.ErrValidation()
	}

	scope, err := db.ScopeFromContext(ctx, s.pool)
	if err != nil {
		return CreatedInvitation{}, err
	}
	if _, _, found, err := s.loadFormClaim(ctx, scope, formID); err != nil {
		return CreatedInvitation{}, err
	} else if !found {
		return CreatedInvitation{}, db.ErrForbidden()
	}

	rawToken, err := crypto.NanoID(36)
	if err != nil {
		return CreatedInvitation{}, err
	}
	tokenHash := crypto.SHA256Hex(rawToken)
	expiresAt := time.Now().UTC().Add(time.Duration(days) * 24 * time.Hour)
	invID := db.NewUUIDv7()

	var tokenSeal *string
	if s.crypto != nil {
		sealed, err := s.crypto.SealField(ctx, scope.OrgID, "form_invitations", "token_seal", invID, rawToken)
		if err != nil {
			return CreatedInvitation{}, err
		}
		tokenSeal = &sealed
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return CreatedInvitation{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	inv, err := scanInvitationRow(tx.QueryRow(ctx, `
		INSERT INTO form_invitations (
			id, organisation_id, form_id, token_hash, token_seal,
			recipient_name, recipient_email, sent_by_user_id, status, expires_at
		) VALUES ($1, $2, $3, $4, $5::jsonb, $6, $7, $8, 'pending', $9)
		RETURNING id, organisation_id, form_id, token_hash, recipient_name, recipient_email,
		          status, expires_at, sent_by_user_id, opened_at, completed_at,
		          draft_saved_at, draft_expires_at, created_at, updated_at
	`, invID, scope.OrgID, formID, tokenHash, tokenSeal, recipientName, recipientEmail, tc.UserID, expiresAt))
	if err != nil {
		return CreatedInvitation{}, err
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "form.invitation_sent",
		ResourceType: "form_invitation",
		ResourceID:   &inv.ID,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data:  map[string]any{"formId": formID},
			Allow: []string{"formId"},
		},
	}); err != nil {
		return CreatedInvitation{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return CreatedInvitation{}, err
	}

	if recipientEmail != nil && s.enqueueInvitationEmail != nil {
		if err := s.enqueueInvitationEmail(ctx, scope.OrgID, inv.ID, tc.CorrelationID); err != nil {
			if s.cfg != nil && s.cfg.IsDevelopment() {
				return CreatedInvitation{}, err
			}
		}
	}

	path := "/form/" + rawToken
	base := "http://localhost:3000"
	if s.cfg != nil && s.cfg.AppURL != "" {
		base = strings.TrimRight(s.cfg.AppURL, "/")
	}
	return CreatedInvitation{
		Invitation: inv,
		Token:      rawToken,
		Path:       path,
		URL:        base + path,
	}, nil
}

// RevokeInvitation marks a pending or opened invitation revoked and clears token_seal.
func (s *Service) RevokeInvitation(ctx context.Context, invitationID string) (FormInvitation, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return FormInvitation{}, err
	}
	if err := requireFormManage(tc); err != nil {
		return FormInvitation{}, err
	}
	if !db.IsUUID(invitationID) {
		return FormInvitation{}, db.ErrForbidden()
	}

	scope, err := db.ScopeFromContext(ctx, s.pool)
	if err != nil {
		return FormInvitation{}, err
	}
	var existingOrg string
	err = scope.QueryRow(ctx, `
		SELECT organisation_id FROM form_invitations
		WHERE organisation_id = $1 AND id = $2
		LIMIT 1
	`, scope.OrgID, invitationID).Scan(&existingOrg)
	if errors.Is(err, pgx.ErrNoRows) {
		return FormInvitation{}, db.ErrForbidden()
	}
	if err != nil {
		return FormInvitation{}, err
	}
	if err := scope.AssertOwned(existingOrg); err != nil {
		return FormInvitation{}, err
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return FormInvitation{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	inv, err := scanInvitationRow(tx.QueryRow(ctx, `
		UPDATE form_invitations
		SET status = 'revoked', token_seal = NULL, updated_at = now()
		WHERE organisation_id = $1 AND id = $2 AND status IN ('pending', 'opened')
		RETURNING id, organisation_id, form_id, token_hash, recipient_name, recipient_email,
		          status, expires_at, sent_by_user_id, opened_at, completed_at,
		          draft_saved_at, draft_expires_at, created_at, updated_at
	`, scope.OrgID, invitationID))
	if errors.Is(err, pgx.ErrNoRows) {
		return FormInvitation{}, db.ErrConcurrencyConflict("This invitation can no longer be revoked.")
	}
	if err != nil {
		return FormInvitation{}, err
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "form.invitation_revoked",
		ResourceType: "form_invitation",
		ResourceID:   &invitationID,
		Result:       audit.ResultSuccess,
	}); err != nil {
		return FormInvitation{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return FormInvitation{}, err
	}
	return inv, nil
}

// ListResponses lists and decrypts all non-deleted responses for a form.
func (s *Service) ListResponses(ctx context.Context, formID string) ([]FormResponseRow, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireFormManage(tc); err != nil {
		return nil, err
	}
	if !db.IsUUID(formID) {
		return nil, db.ErrForbidden()
	}
	scope, err := db.ScopeFromContext(ctx, s.pool)
	if err != nil {
		return nil, err
	}
	rows, err := scope.Query(ctx, `
		SELECT id, organisation_id, form_id, invitation_id, answers, application_id,
		       respondent_name, respondent_email, submitted_at, ip_address,
		       notice_acknowledged_at, notice_version, notice_sha256,
		       anonymised_at, created_at, updated_at, deleted_at
		FROM form_responses
		WHERE organisation_id = $1 AND form_id = $2 AND deleted_at IS NULL
		ORDER BY submitted_at DESC
	`, scope.OrgID, formID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]FormResponseRow, 0)
	for rows.Next() {
		var (
			r          FormResponseRow
			answersRaw []byte
		)
		if err := rows.Scan(
			&r.ID, &r.OrganisationID, &r.FormID, &r.InvitationID, &answersRaw, &r.ApplicationID,
			&r.RespondentName, &r.RespondentEmail, &r.SubmittedAt, &r.IPAddress,
			&r.NoticeAcknowledgedAt, &r.NoticeVersion, &r.NoticeSHA256,
			&r.AnonymisedAt, &r.CreatedAt, &r.UpdatedAt, &r.DeletedAt,
		); err != nil {
			return nil, err
		}
		if err := s.openResponseFields(ctx, scope.OrgID, &r, answersRaw); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Service) openResponseFields(ctx context.Context, orgID string, r *FormResponseRow, answersRaw []byte) error {
	r.Answers = make(map[string]any)
	if len(answersRaw) > 0 {
		if s.crypto != nil {
			var decoded any
			if err := s.crypto.OpenJSON(ctx, orgID, "form_responses", "answers", r.ID, answersRaw, &decoded); err != nil {
				return err
			}
			if m, ok := decoded.(map[string]any); ok {
				r.Answers = m
			}
		} else {
			_ = json.Unmarshal(answersRaw, &r.Answers)
		}
	}
	if r.RespondentEmail != nil && s.crypto != nil {
		opened, err := s.crypto.OpenOptionalField(ctx, orgID, "form_responses", "respondent_email", r.ID, r.RespondentEmail)
		if err != nil {
			return err
		}
		r.RespondentEmail = opened
	}
	return nil
}

// ListResponsesForApplication lists responses linked to an application.
// The caller should have already verified access to the application.
func (s *Service) ListResponsesForApplication(ctx context.Context, applicationID string) ([]CaseFormResponse, error) {
	if _, err := db.RequireTenantContext(ctx); err != nil {
		return nil, err
	}
	if !db.IsUUID(applicationID) {
		return nil, db.ErrForbidden()
	}
	scope, err := db.ScopeFromContext(ctx, s.pool)
	if err != nil {
		return nil, err
	}
	rows, err := scope.Query(ctx, `
		SELECT r.id, r.form_id, f.title, f.fields, r.respondent_name, r.respondent_email,
		       r.submitted_at, r.answers, r.notice_acknowledged_at, r.notice_version, r.notice_sha256
		FROM form_responses r
		INNER JOIN forms f ON f.id = r.form_id AND f.organisation_id = r.organisation_id
		WHERE r.organisation_id = $1 AND r.application_id = $2 AND r.deleted_at IS NULL
		ORDER BY r.submitted_at DESC
	`, scope.OrgID, applicationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]CaseFormResponse, 0)
	for rows.Next() {
		var (
			item       CaseFormResponse
			fieldsRaw  []byte
			answersRaw []byte
		)
		if err := rows.Scan(
			&item.ID, &item.FormID, &item.FormTitle, &fieldsRaw,
			&item.RespondentName, &item.RespondentEmail, &item.SubmittedAt,
			&answersRaw, &item.NoticeAcknowledgedAt, &item.NoticeVersion, &item.NoticeSHA256,
		); err != nil {
			return nil, err
		}
		item.Fields = ParseFieldsJSON(fieldsRaw)
		tmp := FormResponseRow{ID: item.ID, RespondentEmail: item.RespondentEmail}
		if err := s.openResponseFields(ctx, scope.OrgID, &tmp, answersRaw); err != nil {
			return nil, err
		}
		item.Answers = tmp.Answers
		item.RespondentEmail = tmp.RespondentEmail
		out = append(out, item)
	}
	return out, rows.Err()
}

// CreateCaseFromResponse creates a new draft application from a submitted form
// response and links both the response and any form evidence to the new case.
func (s *Service) CreateCaseFromResponse(ctx context.Context, formID, responseID string) (string, string, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return "", "", err
	}
	if err := requireFormManage(tc); err != nil {
		return "", "", err
	}
	if !tc.HasPermission(string(permissions.PermApplicationCreate)) {
		return "", "", db.ErrForbidden()
	}

	scope, err := db.ScopeFromContext(ctx, s.pool)
	if err != nil {
		return "", "", err
	}
	resp, found, err := s.loadResponseForForm(ctx, scope, formID, responseID)
	if err != nil {
		return "", "", err
	}
	if !found {
		return "", "", db.ErrForbidden()
	}
	if resp.ApplicationID != nil {
		return "", "", ErrFormResponseAlreadyLinked()
	}

	rawName := "Form response"
	if resp.RespondentName != nil && strings.TrimSpace(*resp.RespondentName) != "" {
		rawName = strings.TrimSpace(*resp.RespondentName)
	} else if resp.RespondentEmail != nil && strings.TrimSpace(*resp.RespondentEmail) != "" {
		rawName = strings.TrimSpace(*resp.RespondentEmail)
	}
	if runes := []rune(rawName); len(runes) > 200 {
		rawName = string(runes[:200])
	}

	appID := db.NewUUIDv7()
	reference := makeApplicationReference(appID)

	sealedName := rawName
	var refBidx, nameBidx *string
	var nameTokens []string
	if s.crypto != nil {
		sealedName, err = s.crypto.SealField(ctx, scope.OrgID, "applications", "applicant_name", appID, rawName)
		if err != nil {
			return "", "", err
		}
		bidxKey, err := s.crypto.BlindIndexKey(ctx, scope.OrgID)
		if err != nil {
			return "", "", err
		}
		defer crypto.ZeroBytes(bidxKey)
		rb := crypto.BlindIndex(bidxKey, reference)
		nb := crypto.BlindIndex(bidxKey, rawName)
		refBidx = &rb
		nameBidx = &nb
		nameTokens = crypto.BlindIndexTokens(bidxKey, rawName)
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `
		INSERT INTO applications (
			id, organisation_id, reference, reference_bidx, applicant_name,
			applicant_name_bidx, applicant_name_token_bidx, status, priority, created_by_user_id
		) VALUES ($1, $2, $3, $4, $5, $6, $7, 'draft', 'normal', $8)
	`, appID, scope.OrgID, reference, refBidx, sealedName, nameBidx, nameTokens, tc.UserID); err != nil {
		return "", "", err
	}

	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "application.created",
		ResourceType: "application",
		ResourceID:   &appID,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data:  map[string]any{"status": "draft", "priority": "normal"},
			Allow: []string{"status", "priority"},
		},
	}); err != nil {
		return "", "", err
	}

	if err := s.linkResponseInTx(ctx, tx, scope.OrgID, resp, appID, audit.EventInput{
		Action:       "form.response_case_created",
		ResourceType: "form_response",
		ResourceID:   &resp.ID,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data:  map[string]any{"applicationId": appID, "formId": formID},
			Allow: []string{"applicationId", "formId"},
		},
	}); err != nil {
		return "", "", err
	}

	if err := tx.Commit(ctx); err != nil {
		return "", "", err
	}
	return appID, reference, nil
}

// AttachResponseToCase links a form response (and its form evidence) to an existing case.
func (s *Service) AttachResponseToCase(ctx context.Context, formID, responseID string, input LinkResponseInput) (string, string, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return "", "", err
	}
	if err := requireFormManage(tc); err != nil {
		return "", "", err
	}
	if input.ApplicationID != nil && !db.IsUUID(*input.ApplicationID) {
		return "", "", db.ErrValidation()
	}
	if input.Reference != nil {
		ref := strings.TrimSpace(*input.Reference)
		if !appRefPattern.MatchString(ref) {
			return "", "", db.ErrValidation()
		}
		input.Reference = &ref
	}

	scope, err := db.ScopeFromContext(ctx, s.pool)
	if err != nil {
		return "", "", err
	}
	resp, found, err := s.loadResponseForForm(ctx, scope, formID, responseID)
	if err != nil {
		return "", "", err
	}
	if !found {
		return "", "", db.ErrForbidden()
	}
	if resp.ApplicationID != nil {
		return "", "", ErrFormResponseAlreadyLinked()
	}

	var appID, appRef string
	if input.ApplicationID != nil {
		err = scope.QueryRow(ctx, `
			SELECT id, reference FROM applications
			WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
			LIMIT 1
		`, scope.OrgID, *input.ApplicationID).Scan(&appID, &appRef)
	} else if input.Reference != nil {
		err = scope.QueryRow(ctx, `
			SELECT id, reference FROM applications
			WHERE organisation_id = $1 AND reference = $2 AND deleted_at IS NULL
			LIMIT 1
		`, scope.OrgID, *input.Reference).Scan(&appID, &appRef)
	} else {
		return "", "", db.ErrForbidden()
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", db.ErrForbidden()
	}
	if err != nil {
		return "", "", err
	}

	// Confirm the actor may read this case (read-any, or assigned/own).
	if !tc.HasPermission(string(permissions.PermApplicationReadAny)) {
		var allowed bool
		err := scope.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM applications a
				WHERE a.organisation_id = $1 AND a.id = $2 AND a.deleted_at IS NULL
				  AND (
				    a.applicant_user_id = $3
				    OR EXISTS (
				      SELECT 1 FROM application_assignments aa
				      WHERE aa.organisation_id = a.organisation_id
				        AND aa.application_id = a.id
				        AND aa.assignee_user_id = $3
				        AND aa.status = 'active'
				    )
				  )
			)
		`, scope.OrgID, appID, tc.UserID).Scan(&allowed)
		if err != nil {
			return "", "", err
		}
		if !allowed {
			return "", "", db.ErrForbidden()
		}
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := s.linkResponseInTx(ctx, tx, scope.OrgID, resp, appID, audit.EventInput{
		Action:       "form.response_attached",
		ResourceType: "form_response",
		ResourceID:   &resp.ID,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data:  map[string]any{"applicationId": appID, "formId": formID},
			Allow: []string{"applicationId", "formId"},
		},
	}); err != nil {
		return "", "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", "", err
	}
	return appID, appRef, nil
}

func (s *Service) linkResponseInTx(ctx context.Context, tx pgx.Tx, orgID string, resp FormResponseRow, appID string, ev audit.EventInput) error {
	tag, err := tx.Exec(ctx, `
		UPDATE form_responses
		SET application_id = $1, updated_at = now()
		WHERE organisation_id = $2 AND id = $3 AND application_id IS NULL
	`, appID, orgID, resp.ID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrFormResponseAlreadyLinked()
	}
	if resp.InvitationID != nil {
		if _, err := tx.Exec(ctx, `
			UPDATE evidence
			SET application_id = $1, updated_at = now()
			WHERE organisation_id = $2 AND form_invitation_id = $3 AND application_id IS NULL AND deleted_at IS NULL
		`, appID, orgID, *resp.InvitationID); err != nil {
			return err
		}
	}
	_, err = audit.RecordAudit(ctx, tx, ev)
	return err
}

func (s *Service) loadResponseForForm(ctx context.Context, scope *db.TenantScope, formID, responseID string) (FormResponseRow, bool, error) {
	if !db.IsUUID(formID) || !db.IsUUID(responseID) {
		return FormResponseRow{}, false, nil
	}
	var (
		r          FormResponseRow
		answersRaw []byte
	)
	err := scope.QueryRow(ctx, `
		SELECT id, organisation_id, form_id, invitation_id, answers, application_id,
		       respondent_name, respondent_email, submitted_at, ip_address,
		       notice_acknowledged_at, notice_version, notice_sha256,
		       anonymised_at, created_at, updated_at, deleted_at
		FROM form_responses
		WHERE organisation_id = $1 AND id = $2 AND form_id = $3
		LIMIT 1
	`, scope.OrgID, responseID, formID).Scan(
		&r.ID, &r.OrganisationID, &r.FormID, &r.InvitationID, &answersRaw, &r.ApplicationID,
		&r.RespondentName, &r.RespondentEmail, &r.SubmittedAt, &r.IPAddress,
		&r.NoticeAcknowledgedAt, &r.NoticeVersion, &r.NoticeSHA256,
		&r.AnonymisedAt, &r.CreatedAt, &r.UpdatedAt, &r.DeletedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return FormResponseRow{}, false, nil
	}
	if err != nil {
		return FormResponseRow{}, false, err
	}
	if err := scope.AssertOwned(r.OrganisationID); err != nil {
		return FormResponseRow{}, false, err
	}
	if err := s.openResponseFields(ctx, scope.OrgID, &r, answersRaw); err != nil {
		return FormResponseRow{}, false, err
	}
	return r, true, nil
}

func makeApplicationReference(id string) string {
	year := time.Now().UTC().Year()
	compact := strings.ReplaceAll(id, "-", "")
	tail := compact
	if len(compact) >= 6 {
		tail = compact[len(compact)-6:]
	}
	return fmt.Sprintf("APP-%d-%s", year, strings.ToUpper(tail))
}

/* ---------------------------------------------------------------------------
 * Public tokenised form flows (UNAUTHENTICATED — token is the capability)
 * ------------------------------------------------------------------------- */

type resolvedInvitation struct {
	inv      FormInvitation
	draftRaw []byte
	form     FormRow
	fields   []FormField
}

func (s *Service) resolveUsableInvitation(ctx context.Context, rawToken string) (*resolvedInvitation, error) {
	if rawToken == "" {
		return nil, ErrFormTokenInvalid()
	}
	hash := crypto.SHA256Hex(rawToken)

	// Resolve routing organisation_id via minimal SECURITY DEFINER helper, then
	// perform all reads under db.ScopeFor(pool, orgID) (RLS-enforced).
	var resolvedOrgID *string
	if err := s.pool.QueryRow(ctx, `SELECT public.blakpath_lookup_form_invitation_org($1)::text`, hash).Scan(&resolvedOrgID); err != nil {
		return nil, err
	}
	if resolvedOrgID == nil || *resolvedOrgID == "" {
		return nil, ErrFormTokenInvalid()
	}

	scope := db.ScopeFor(s.pool, *resolvedOrgID)
	var (
		inv      FormInvitation
		draftRaw []byte
	)
	err := scope.QueryRow(ctx, `
		SELECT id, organisation_id, form_id, token_hash, recipient_name, recipient_email,
		       status, expires_at, sent_by_user_id, opened_at, completed_at,
		       draft_saved_at, draft_expires_at, created_at, updated_at, draft_answers
		FROM form_invitations
		WHERE organisation_id = $1 AND token_hash = $2
		LIMIT 1
	`, *resolvedOrgID, hash).Scan(
		&inv.ID, &inv.OrganisationID, &inv.FormID, &inv.TokenHash,
		&inv.RecipientName, &inv.RecipientEmail, &inv.Status, &inv.ExpiresAt,
		&inv.SentByUserID, &inv.OpenedAt, &inv.CompletedAt,
		&inv.DraftSavedAt, &inv.DraftExpiresAt, &inv.CreatedAt, &inv.UpdatedAt, &draftRaw,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrFormTokenInvalid()
	}
	if err != nil {
		return nil, err
	}
	if inv.Status == "revoked" || inv.Status == "completed" {
		return nil, ErrFormTokenInvalid()
	}
	if inv.ExpiresAt != nil && inv.ExpiresAt.Before(time.Now().UTC()) {
		return nil, ErrFormTokenInvalid()
	}

	form, err := scanFormRow(scope.QueryRow(ctx, `
		SELECT id, organisation_id, title, description, fields, status,
		       application_id, created_by_user_id, created_at, updated_at,
		       version, deleted_at
		FROM forms
		WHERE id = $1 AND organisation_id = $2 AND deleted_at IS NULL
		LIMIT 1
	`, inv.FormID, inv.OrganisationID), nil)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && form.Status != "published") {
		return nil, ErrFormTokenInvalid()
	}
	if err != nil {
		return nil, err
	}

	var orgStatus string
	err = s.pool.QueryRow(ctx, `SELECT status FROM organisations WHERE id = $1 LIMIT 1`, inv.OrganisationID).Scan(&orgStatus)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !operationalOrgStatuses[orgStatus]) {
		return nil, db.ErrForbidden()
	}
	if err != nil {
		return nil, err
	}

	return &resolvedInvitation{
		inv:      inv,
		draftRaw: draftRaw,
		form:     form,
		fields:   form.Fields,
	}, nil
}

type storedConsentWording struct {
	Title   *string `json:"title"`
	Body    string  `json:"body"`
	Version *string `json:"version"`
}

func (s *Service) readPublicConsentWording(ctx context.Context, orgID string) (*storedConsentWording, error) {
	var raw []byte
	err := db.ScopeFor(s.pool, orgID).QueryRow(ctx, `
		SELECT consent_wording FROM organisation_settings WHERE organisation_id = $1 LIMIT 1
	`, orgID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) || len(raw) == 0 {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var w storedConsentWording
	if err := json.Unmarshal(raw, &w); err != nil {
		return nil, nil
	}
	if strings.TrimSpace(w.Body) == "" {
		return nil, nil
	}
	return &w, nil
}

// GetPublicForm resolves a public form link by token, marks a pending invitation
// as opened (with audit), restores any live draft, and returns the PublicForm view.
func (s *Service) GetPublicForm(ctx context.Context, rawToken string) (*PublicForm, error) {
	resolved, err := s.resolveUsableInvitation(ctx, rawToken)
	if err != nil {
		return nil, err
	}

	if resolved.inv.Status == "pending" {
		tx, err := db.ScopeFor(s.pool, resolved.inv.OrganisationID).Begin(ctx)
		if err != nil {
			return nil, err
		}
		defer func() { _ = tx.Rollback(ctx) }()

		tag, err := tx.Exec(ctx, `
			UPDATE form_invitations
			SET status = 'opened', opened_at = now(), updated_at = now()
			WHERE id = $1 AND organisation_id = $2 AND status = 'pending'
		`, resolved.inv.ID, resolved.inv.OrganisationID)
		if err != nil {
			return nil, err
		}
		if tag.RowsAffected() > 0 {
			orgID := resolved.inv.OrganisationID
			role := "public"
			empty := ""
			if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
				Action:         "form.invitation_opened",
				ResourceType:   "form_invitation",
				ResourceID:     &resolved.inv.ID,
				Result:         audit.ResultSuccess,
				OrganisationID: &orgID,
				ActorUserID:    &empty,
				ActingRole:     &role,
				SessionID:      &empty,
			}); err != nil {
				return nil, err
			}
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, err
		}
	}

	var draft *PublicFormDraft
	if DraftIsCurrent(resolved.inv.DraftExpiresAt, time.Now().UTC()) && len(resolved.draftRaw) > 0 {
		var stored any
		if s.crypto != nil {
			if err := s.crypto.OpenJSON(ctx, resolved.inv.OrganisationID, "form_invitations", "draft_answers", resolved.inv.ID, resolved.draftRaw, &stored); err != nil {
				return nil, err
			}
		} else {
			_ = json.Unmarshal(resolved.draftRaw, &stored)
		}
		if validated, ok := ValidateDraft(resolved.fields, stored); ok && len(validated) > 0 {
			draft = &PublicFormDraft{
				Answers:   validated,
				ExpiresAt: resolved.inv.DraftExpiresAt.UTC().Format("2006-01-02T15:04:05.000Z"),
			}
		}
	}

	consent, err := s.readPublicConsentWording(ctx, resolved.form.OrganisationID)
	if err != nil {
		return nil, err
	}
	var consentView *PublicFormConsentWording
	if consent != nil {
		consentView = &PublicFormConsentWording{
			Title:   consent.Title,
			Body:    consent.Body,
			Version: consent.Version,
			SHA256:  HashConsentWording(consent.Title, consent.Version, consent.Body),
		}
	}

	return &PublicForm{
		FormID:         resolved.form.ID,
		Title:          resolved.form.Title,
		Description:    resolved.form.Description,
		Fields:         resolved.fields,
		Draft:          draft,
		ConsentWording: consentView,
	}, nil
}

// GetPublicForm is a convenience package-level helper for pagedata callers.
func GetPublicForm(ctx context.Context, pool *pgxpool.Pool, cfg *config.Config, tc *tenantcrypto.Service, rawToken string) (*PublicForm, error) {
	svc := NewService(ServiceOptions{Pool: pool, Config: cfg, Crypto: tc})
	return svc.GetPublicForm(ctx, rawToken)
}

// SavePublicDraft validates and seals partial answers against the invitation token.
func (s *Service) SavePublicDraft(ctx context.Context, rawToken string, rawAnswers any) (string, error) {
	resolved, err := s.resolveUsableInvitation(ctx, rawToken)
	if err != nil {
		return "", err
	}
	validated, ok := ValidateDraft(resolved.fields, rawAnswers)
	if !ok {
		return "", db.NewAppError(400, "VALIDATION_ERROR", "Some answers are invalid.")
	}

	now := time.Now().UTC()
	expiresAt := now.Add(14 * 24 * time.Hour)
	if resolved.inv.ExpiresAt != nil {
		expiresAt = *resolved.inv.ExpiresAt
	}
	if !DraftIsCurrent(&expiresAt, now) {
		return "", ErrFormTokenInvalid()
	}

	var draftJSON string
	if s.crypto != nil {
		draftJSON, err = s.crypto.SealJSON(ctx, resolved.inv.OrganisationID, "form_invitations", "draft_answers", resolved.inv.ID, validated)
		if err != nil {
			return "", err
		}
	} else {
		b, err := json.Marshal(validated)
		if err != nil {
			return "", err
		}
		draftJSON = string(b)
	}

	tx, err := db.ScopeFor(s.pool, resolved.inv.OrganisationID).Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, `
		UPDATE form_invitations
		SET draft_answers = $1::jsonb, draft_saved_at = now(), draft_expires_at = $2, updated_at = now()
		WHERE id = $3 AND organisation_id = $4 AND status IN ('pending', 'opened')
	`, draftJSON, expiresAt, resolved.inv.ID, resolved.inv.OrganisationID)
	if err != nil {
		return "", err
	}
	if tag.RowsAffected() == 0 {
		return "", ErrFormTokenInvalid()
	}

	orgID := resolved.inv.OrganisationID
	role := "public"
	empty := ""
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:         "form.draft_saved",
		ResourceType:   "form_invitation",
		ResourceID:     &resolved.inv.ID,
		Result:         audit.ResultSuccess,
		OrganisationID: &orgID,
		ActorUserID:    &empty,
		ActingRole:     &role,
		SessionID:      &empty,
		After: &audit.MetaInput{
			Data:  map[string]any{"formId": resolved.form.ID},
			Allow: []string{"formId"},
		},
	}); err != nil {
		return "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return expiresAt.UTC().Format("2006-01-02T15:04:05.000Z"), nil
}

func validateSafeFileName(name string) (string, bool) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || utf8.RuneCountInString(trimmed) > 255 {
		return "", false
	}
	if strings.Contains(trimmed, "/") || strings.Contains(trimmed, "\\") || strings.Contains(trimmed, "..") {
		return "", false
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] < 32 {
			return "", false
		}
	}
	return trimmed, true
}

func (s *Service) applicationInOrg(ctx context.Context, applicationID *string, orgID string) (*string, error) {
	if applicationID == nil || *applicationID == "" {
		return nil, nil
	}
	var id string
	err := db.ScopeFor(s.pool, orgID).QueryRow(ctx, `
		SELECT id FROM applications
		WHERE id = $1 AND organisation_id = $2 AND deleted_at IS NULL
		LIMIT 1
	`, *applicationID, orgID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &id, nil
}

// RequestPublicFileUpload presigns a quarantine upload for a file field on a public form.
func (s *Service) RequestPublicFileUpload(ctx context.Context, rawToken string, input PublicFileUploadInput) (PublicFileUploadResult, error) {
	resolved, err := s.resolveUsableInvitation(ctx, rawToken)
	if err != nil {
		return PublicFileUploadResult{}, err
	}
	fileName, ok := validateSafeFileName(input.FileName)
	if !ok || !allowedEvidenceContentTypes[input.ContentType] ||
		input.SizeBytes <= 0 || input.SizeBytes > MaxEvidenceBytes ||
		!fieldKeyPattern.MatchString(input.FieldKey) {
		return PublicFileUploadResult{}, db.NewAppError(400, "VALIDATION_ERROR", "This file could not be accepted.")
	}

	var matched bool
	for _, f := range resolved.fields {
		if f.Key == input.FieldKey && f.Type == "file" {
			matched = true
			break
		}
	}
	if !matched {
		return PublicFileUploadResult{}, db.NewAppError(400, "VALIDATION_ERROR", "This file could not be accepted.")
	}
	if s.store == nil {
		return PublicFileUploadResult{}, errors.New("object storage is not configured")
	}

	appID, err := s.applicationInOrg(ctx, resolved.form.ApplicationID, resolved.inv.OrganisationID)
	if err != nil {
		return PublicFileUploadResult{}, err
	}

	evID := db.NewUUIDv7()
	var key string
	if appID != nil {
		key, err = storage.ObjectKey(resolved.inv.OrganisationID, "applications", *appID, "evidence", evID)
	} else {
		key, err = storage.ObjectKey(resolved.inv.OrganisationID, "forms", resolved.inv.ID, "evidence", evID)
	}
	if err != nil {
		return PublicFileUploadResult{}, err
	}

	if _, err := db.ScopeFor(s.pool, resolved.inv.OrganisationID).Exec(ctx, `
		INSERT INTO evidence (
			id, organisation_id, application_id, form_invitation_id,
			uploaded_by_user_id, file_name, declared_content_type,
			size_bytes, status, quarantine_key
		) VALUES ($1, $2, $3, $4, NULL, $5, $6, $7, 'pending', $8)
	`, evID, resolved.inv.OrganisationID, appID, resolved.inv.ID,
		fileName, input.ContentType, input.SizeBytes, key); err != nil {
		return PublicFileUploadResult{}, err
	}

	signed, err := s.store.PresignUpload(ctx, storage.PresignUploadParams{
		OrgID:         resolved.inv.OrganisationID,
		Key:           key,
		ContentType:   input.ContentType,
		ContentLength: input.SizeBytes,
	})
	if err != nil {
		return PublicFileUploadResult{}, err
	}

	return PublicFileUploadResult{
		EvidenceID: evID,
		Upload: PublicPresignedUpload{
			URL:     signed.URL,
			Headers: signed.Headers,
		},
	}, nil
}

// CompletePublicFileUpload verifies the object landed in quarantine, transitions
// evidence from pending -> quarantined, audits, and triggers the malware scan.
func (s *Service) CompletePublicFileUpload(ctx context.Context, rawToken, evidenceID, correlationID string) error {
	resolved, err := s.resolveUsableInvitation(ctx, rawToken)
	if err != nil {
		return err
	}
	if !db.IsUUID(evidenceID) {
		return db.NewAppError(400, "VALIDATION_ERROR", "This file could not be accepted.")
	}

	scope := db.ScopeFor(s.pool, resolved.inv.OrganisationID)
	var (
		status        string
		sizeBytes     int64
		quarantineKey *string
		appID         *string
	)
	err = scope.QueryRow(ctx, `
		SELECT status, size_bytes, quarantine_key, application_id
		FROM evidence
		WHERE organisation_id = $1 AND id = $2 AND form_invitation_id = $3 AND deleted_at IS NULL
		LIMIT 1
	`, resolved.inv.OrganisationID, evidenceID, resolved.inv.ID).Scan(&status, &sizeBytes, &quarantineKey, &appID)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.NewAppError(400, "VALIDATION_ERROR", "This file could not be accepted.")
	}
	if err != nil {
		return err
	}
	if status != "pending" {
		return nil
	}
	if quarantineKey == nil || *quarantineKey == "" || s.store == nil {
		return ErrEvidenceUploadIncomplete()
	}

	head, err := s.store.HeadObject(ctx, storage.HeadObjectParams{
		Bucket: s.store.QuarantineBucket(),
		Key:    *quarantineKey,
		OrgID:  resolved.inv.OrganisationID,
	})
	if err != nil {
		if storage.IsMissingObject(err) {
			return ErrEvidenceUploadIncomplete()
		}
		return err
	}
	if head == nil || head.ContentLength <= 0 || head.ContentLength != sizeBytes || head.ContentLength > MaxEvidenceBytes {
		return ErrEvidenceUploadIncomplete()
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, `
		UPDATE evidence
		SET status = 'quarantined', updated_at = now()
		WHERE organisation_id = $1 AND id = $2 AND status = 'pending'
	`, resolved.inv.OrganisationID, evidenceID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return nil
	}

	orgID := resolved.inv.OrganisationID
	role := "public"
	empty := ""
	if correlationID == "" {
		correlationID = db.NewUUIDv7()
	}
	afterData := map[string]any{"formInvitationId": resolved.inv.ID}
	if appID != nil {
		afterData["applicationId"] = *appID
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:         "evidence.uploaded",
		ResourceType:   "evidence",
		ResourceID:     &evidenceID,
		Result:         audit.ResultSuccess,
		OrganisationID: &orgID,
		ActorUserID:    &empty,
		ActingRole:     &role,
		SessionID:      &empty,
		CorrelationID:  &correlationID,
		After: &audit.MetaInput{
			Data:  afterData,
			Allow: []string{"applicationId", "formInvitationId"},
		},
	}); err != nil {
		return err
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:         "evidence.scan_started",
		ResourceType:   "evidence",
		ResourceID:     &evidenceID,
		Result:         audit.ResultSuccess,
		OrganisationID: &orgID,
		ActorUserID:    &empty,
		ActingRole:     &role,
		SessionID:      &empty,
		CorrelationID:  &correlationID,
	}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}

	if s.enqueueEvidenceScan != nil {
		_ = s.enqueueEvidenceScan(ctx, orgID, evidenceID, correlationID)
	}
	return nil
}

// SubmitPublicResponse validates answers against the form's fields, verifies
// any referenced file uploads and APP 5 collection notice acknowledgement,
// marks the invitation completed (clearing token_seal and draft), and writes
// the sealed response to form_responses.
func (s *Service) SubmitPublicResponse(
	ctx context.Context,
	rawToken string,
	rawAnswers any,
	ipAddress string,
	noticeAck *NoticeAcknowledgementInput,
) error {
	resolved, err := s.resolveUsableInvitation(ctx, rawToken)
	if err != nil {
		return err
	}

	validated, ok := ValidateResponse(resolved.fields, rawAnswers)
	if !ok {
		return db.NewAppError(400, "VALIDATION_ERROR", "Some answers are invalid.")
	}

	scope := db.ScopeFor(s.pool, resolved.inv.OrganisationID)
	// Verify any file-field answers belong to this invitation and are submittable.
	for _, field := range resolved.fields {
		if field.Type != "file" {
			continue
		}
		v, present := validated[field.Key]
		if !present || v == nil {
			continue
		}
		evID, ok := v.(string)
		if !ok || !db.IsUUID(evID) {
			return db.NewAppError(400, "VALIDATION_ERROR", "Some answers are invalid.")
		}
		var evStatus string
		err := scope.QueryRow(ctx, `
			SELECT status FROM evidence
			WHERE id = $1 AND organisation_id = $2 AND form_invitation_id = $3 AND deleted_at IS NULL
			LIMIT 1
		`, evID, resolved.inv.OrganisationID, resolved.inv.ID).Scan(&evStatus)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && !IsSubmittableFormFileStatus(evStatus)) {
			return db.NewAppError(400, "VALIDATION_ERROR", "Some answers are invalid.")
		}
		if err != nil {
			return err
		}
	}

	// Verify APP 5 collection notice acknowledgement when published.
	consent, err := s.readPublicConsentWording(ctx, resolved.form.OrganisationID)
	if err != nil {
		return err
	}
	var (
		noticeAckAt   *time.Time
		noticeVersion *string
		noticeSHA256  *string
	)
	if consent != nil {
		expectedSHA := HashConsentWording(consent.Title, consent.Version, consent.Body)
		if noticeAck == nil || noticeAck.Acknowledged == nil || !*noticeAck.Acknowledged ||
			!sha256HexPattern.MatchString(noticeAck.SHA256) {
			return db.NewAppError(400, "VALIDATION_ERROR", "Some answers are invalid.")
		}
		gotVer := ""
		if noticeAck.Version != nil {
			gotVer = *noticeAck.Version
		}
		expVer := ""
		if consent.Version != nil {
			expVer = *consent.Version
		}
		if noticeAck.SHA256 != expectedSHA || gotVer != expVer {
			return ErrFormNoticeStale()
		}
		now := time.Now().UTC()
		noticeAckAt = &now
		noticeVersion = consent.Version
		noticeSHA256 = &expectedSHA
	}

	appID, err := s.applicationInOrg(ctx, resolved.form.ApplicationID, resolved.inv.OrganisationID)
	if err != nil {
		return err
	}

	responseID := db.NewUUIDv7()
	var (
		answersJSON string
		sealedEmail *string
	)
	if s.crypto != nil {
		answersJSON, err = s.crypto.SealJSON(ctx, resolved.inv.OrganisationID, "form_responses", "answers", responseID, validated)
		if err != nil {
			return err
		}
		sealedEmail, err = s.crypto.SealOptionalField(ctx, resolved.inv.OrganisationID, "form_responses", "respondent_email", responseID, resolved.inv.RecipientEmail)
		if err != nil {
			return err
		}
	} else {
		b, err := json.Marshal(validated)
		if err != nil {
			return err
		}
		answersJSON = string(b)
		sealedEmail = resolved.inv.RecipientEmail
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, `
		UPDATE form_invitations
		SET status = 'completed', completed_at = now(), token_seal = NULL,
		    draft_answers = NULL, draft_saved_at = NULL, draft_expires_at = NULL,
		    updated_at = now()
		WHERE id = $1 AND organisation_id = $2 AND status IN ('pending', 'opened')
	`, resolved.inv.ID, resolved.inv.OrganisationID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return db.ErrConcurrencyConflict("This form was already submitted.")
	}

	var ipPtr *string
	if ipAddress != "" {
		ipPtr = &ipAddress
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO form_responses (
			id, organisation_id, form_id, invitation_id, application_id,
			answers, respondent_name, respondent_email, ip_address,
			notice_acknowledged_at, notice_version, notice_sha256
		) VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7, $8, $9, $10, $11, $12)
	`, responseID, resolved.inv.OrganisationID, resolved.form.ID, resolved.inv.ID, appID,
		answersJSON, resolved.inv.RecipientName, sealedEmail, ipPtr,
		noticeAckAt, noticeVersion, noticeSHA256); err != nil {
		return err
	}

	orgID := resolved.inv.OrganisationID
	role := "public"
	empty := ""
	ev := audit.EventInput{
		Action:         "form.response_submitted",
		ResourceType:   "form_response",
		ResourceID:     &resolved.inv.ID,
		Result:         audit.ResultSuccess,
		OrganisationID: &orgID,
		ActorUserID:    &empty,
		ActingRole:     &role,
		SessionID:      &empty,
		IPAddress:      ipPtr,
	}
	auditData := make(map[string]any)
	var allow []string
	if appID != nil {
		auditData["applicationId"] = *appID
		allow = append(allow, "applicationId")
	}
	if noticeSHA256 != nil {
		auditData["noticeVersion"] = noticeVersion
		auditData["noticeSha256"] = *noticeSHA256
		allow = append(allow, "noticeVersion", "noticeSha256")
	}
	if len(allow) > 0 {
		ev.After = &audit.MetaInput{Data: auditData, Allow: allow}
	}
	if _, err := audit.RecordAudit(ctx, tx, ev); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
