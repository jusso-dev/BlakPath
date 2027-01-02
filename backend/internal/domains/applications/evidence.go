package applications

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/pdf"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
	"github.com/jusso-dev/BlakPath/backend/internal/storage"
)

const (
	// MaxEvidenceBytes is the maximum accepted upload size (25 MiB).
	MaxEvidenceBytes int64 = 25 * 1024 * 1024

	portalLinkDays          = 14
	storedPortalPlaceholder = "the secure link sent with this letter"
)

// AllowedContentTypes is the exact pre-upload MIME allowlist matching src/domains/evidence/status.ts.
var AllowedContentTypes = map[string]bool{
	"application/pdf":    true,
	"image/jpeg":         true,
	"image/png":          true,
	"image/tiff":         true,
	"image/heic":         true,
	"image/heif":         true,
	"application/msword": true,
	"application/vnd.openxmlformats-officedocument.wordprocessingml.document": true,
}

var validReceiptChannels = map[string]bool{
	"post":      true,
	"in_person": true,
	"email":     true,
	"other":     true,
}

var (
	isoDateRe      = regexp.MustCompile(`^(\d{4})-(\d{2})-(\d{2})$`)
	simpleEmailRe  = regexp.MustCompile(`^[^\s@]+@[^\s@]+\.[^\s@]+$`)
	mergeTokenRe   = regexp.MustCompile(`\{\{\s*([^{}]{1,60})\s*\}\}`)
	sydneyLocation = func() *time.Location {
		loc, err := time.LoadLocation("Australia/Sydney")
		if err != nil {
			return time.FixedZone("AEST", 10*3600)
		}
		return loc
	}()
)

// Evidence scan lifecycle statuses.
const (
	EvidenceStatusPending     = "pending"
	EvidenceStatusQuarantined = "quarantined"
	EvidenceStatusClean       = "clean"
	EvidenceStatusInfected    = "infected"
	EvidenceStatusRejected    = "rejected"
)

// IsAllowedContentType reports whether ct is on the evidence upload allowlist.
func IsAllowedContentType(ct string) bool {
	return AllowedContentTypes[ct]
}

// IsServableEvidence reports whether an evidence status may be downloaded (`clean` only).
func IsServableEvidence(status string) bool {
	return status == EvidenceStatusClean
}

// IsTerminalEvidenceStatus reports whether status is a settled terminal scan state
// (`infected`, `clean`, or `rejected`) that must never be overwritten by a late
// or duplicate scan callback.
func IsTerminalEvidenceStatus(status string) bool {
	switch status {
	case EvidenceStatusInfected, EvidenceStatusClean, EvidenceStatusRejected:
		return true
	default:
		return false
	}
}

// CanSettleEvidenceScan reports whether an evidence row in currentStatus may
// transition to targetStatus via a scan settle callback. Only `quarantined`
// rows may settle; terminal rows (especially `infected`) can NEVER be
// overwritten to `rejected` or `clean`.
func CanSettleEvidenceScan(currentStatus, targetStatus string) bool {
	if currentStatus != EvidenceStatusQuarantined {
		return false
	}
	return IsTerminalEvidenceStatus(targetStatus)
}

// EvidenceScanSettleInput describes the scan verdict applied when settling a
// quarantined evidence row.
type EvidenceScanSettleInput struct {
	Status              string
	EvidenceKey         *string
	DetectedContentType *string
	SHA256              *string
	ScanResult          *string
	ScanSignature       *string
	ScannedAt           time.Time
}

type evidenceRowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// SettleEvidenceScan atomically transitions an evidence row from `quarantined`
// to a terminal scan status (`infected`, `clean`, or `rejected`).
// Because the SQL predicate requires `status = 'quarantined'`, a late or
// duplicate callback can NEVER overwrite an `infected` row to `rejected` or
// `clean` (or alter any other already-settled row). Returns (ev, true, nil) on
// a transition, or (nil, false, nil) if the row was already settled or missing.
func SettleEvidenceScan(ctx context.Context, q evidenceRowQuerier, orgID, evidenceID string, input EvidenceScanSettleInput) (*Evidence, bool, error) {
	if !db.IsUUID(orgID) || !db.IsUUID(evidenceID) {
		return nil, false, db.ErrInvalidRequest()
	}
	if !IsTerminalEvidenceStatus(input.Status) {
		return nil, false, db.ErrInvalidRequest()
	}
	if input.Status == EvidenceStatusClean && (input.EvidenceKey == nil || strings.TrimSpace(*input.EvidenceKey) == "") {
		return nil, false, db.ErrInvalidRequest()
	}
	scannedAt := input.ScannedAt
	if scannedAt.IsZero() {
		scannedAt = time.Now().UTC()
	}
	scanResult := input.ScanResult
	if scanResult == nil {
		s := input.Status
		scanResult = &s
	}

	ev, err := scanEvidence(q.QueryRow(ctx,
		`UPDATE evidence
		 SET status = $1,
		     evidence_key = COALESCE($2, evidence_key),
		     detected_content_type = COALESCE($3, detected_content_type),
		     sha256 = COALESCE($4, sha256),
		     scan_result = $5,
		     scan_signature = COALESCE($6, scan_signature),
		     scanned_at = $7,
		     updated_at = $7
		 WHERE organisation_id = $8
		   AND id = $9
		   AND status = 'quarantined'
		   AND deleted_at IS NULL
		 RETURNING `+evidenceSelectCols,
		input.Status,
		input.EvidenceKey,
		input.DetectedContentType,
		input.SHA256,
		scanResult,
		input.ScanSignature,
		scannedAt,
		orgID,
		evidenceID,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return ev, true, nil
}

// Evidence represents a row from the `evidence` table.
type Evidence struct {
	ID                     string     `json:"id"`
	OrganisationID         string     `json:"organisationId"`
	ApplicationID          *string    `json:"applicationId"`
	FormInvitationID       *string    `json:"formInvitationId"`
	UploadedByUserID       *string    `json:"uploadedByUserId"`
	ReceiptChannel         *string    `json:"receiptChannel"`
	ReceivedOn             *string    `json:"receivedOn"`
	FulfilsRequestID       *string    `json:"fulfilsRequestId"`
	FileName               string     `json:"fileName"`
	DeclaredContentType    string     `json:"declaredContentType"`
	DetectedContentType    *string    `json:"detectedContentType"`
	SizeBytes              int64      `json:"sizeBytes"`
	Status                 string     `json:"status"`
	QuarantineKey          *string    `json:"quarantineKey"`
	EvidenceKey            *string    `json:"evidenceKey"`
	SHA256                 *string    `json:"sha256"`
	ScanResult             *string    `json:"scanResult"`
	ScanSignature          *string    `json:"scanSignature"`
	ScannedAt              *time.Time `json:"scannedAt"`
	Classification         *string    `json:"classification"`
	ClassifiedByUserID     *string    `json:"classifiedByUserId"`
	ClassifiedAt           *time.Time `json:"classifiedAt"`
	ContainsDeceasedPerson bool       `json:"containsDeceasedPerson"`
	AnonymisedAt           *time.Time `json:"anonymisedAt"`
	CreatedAt              time.Time  `json:"createdAt"`
	UpdatedAt              time.Time  `json:"updatedAt"`
	Version                time.Time  `json:"version"`
	DeletedAt              *time.Time `json:"deletedAt"`
}

// EvidenceRequest represents a row from `evidence_requests`.
type EvidenceRequest struct {
	ID                string     `json:"id"`
	OrganisationID    string     `json:"organisationId"`
	ApplicationID     string     `json:"applicationId"`
	RequestedByUserID *string    `json:"requestedByUserId"`
	Description       string     `json:"description"`
	Status            string     `json:"status"`
	DueAt             *time.Time `json:"dueAt"`
	FulfilledAt       *time.Time `json:"fulfilledAt"`
	CancelledAt       *time.Time `json:"cancelledAt"`
	OverdueNotifiedAt *time.Time `json:"overdueNotifiedAt"`
	CreatedAt         time.Time  `json:"createdAt"`
	UpdatedAt         time.Time  `json:"updatedAt"`
}

// PresignedUploadResponse matches the JSON shape returned by POST /api/applications/{id}/evidence.
type PresignedUploadResponse struct {
	URL       string            `json:"url"`
	Headers   map[string]string `json:"headers"`
	Bucket    string            `json:"bucket"`
	Key       string            `json:"key"`
	ExpiresIn int               `json:"expiresIn"`
}

// RequestUploadInput validates a presigned evidence upload request.
type RequestUploadInput struct {
	FileName               string  `json:"fileName"`
	ContentType            string  `json:"contentType"`
	SizeBytes              int64   `json:"sizeBytes"`
	FulfilsRequestID       *string `json:"fulfilsRequestId"`
	ReceiptChannel         *string `json:"receiptChannel"`
	ReceivedOn             *string `json:"receivedOn"`
	ContainsDeceasedPerson *bool   `json:"containsDeceasedPerson"`
}

// ClassifyEvidenceInput validates classification and deceased-person flag updates.
type ClassifyEvidenceInput struct {
	Classification         *string `json:"classification"`
	ContainsDeceasedPerson *bool   `json:"containsDeceasedPerson"`
}

// RequestEvidenceInput validates staff requests for further evidence.
type RequestEvidenceInput struct {
	Description string  `json:"description"`
	DueAt       *string `json:"dueAt"`
}

// NotifyEvidenceRequestInput validates POST /api/applications/{id}/evidence-requests/{requestId}/notify.
type NotifyEvidenceRequestInput struct {
	Channel        string  `json:"channel"`
	TemplateID     *string `json:"templateId"`
	RecipientEmail *string `json:"recipientEmail"`
}

// CorrespondenceItem represents a decrypted correspondence_items row.
type CorrespondenceItem struct {
	ID                string     `json:"id"`
	OrganisationID    string     `json:"organisationId"`
	ApplicationID     string     `json:"applicationId"`
	TemplateID        *string    `json:"templateId"`
	Kind              string     `json:"kind"`
	Channel           string     `json:"channel"`
	Status            string     `json:"status"`
	SubjectTemplate   string     `json:"subjectTemplate"`
	BodyTemplate      string     `json:"bodyTemplate"`
	RenderedSubject   *string    `json:"renderedSubject"`
	RenderedBody      *string    `json:"renderedBody"`
	RecipientName     *string    `json:"recipientName"`
	RecipientEmail    *string    `json:"recipientEmail"`
	MessageID         *string    `json:"messageId"`
	DecisionID        *string    `json:"decisionId"`
	EvidenceRequestID *string    `json:"evidenceRequestId"`
	CertificateID     *string    `json:"certificateId"`
	DueAt             *time.Time `json:"dueAt"`
	PortalTokenHash   *string    `json:"portalTokenHash"`
	PortalExpiresAt   *time.Time `json:"portalExpiresAt"`
	PDFObjectKey      *string    `json:"pdfObjectKey"`
	SentByUserID      *string    `json:"sentByUserId"`
	SentAt            *time.Time `json:"sentAt"`
	CreatedByUserID   *string    `json:"createdByUserId"`
	CreatedAt         time.Time  `json:"createdAt"`
	UpdatedAt         time.Time  `json:"updatedAt"`
}

const evidenceSelectCols = `
	id, organisation_id, application_id, form_invitation_id, uploaded_by_user_id,
	receipt_channel, to_char(received_on, 'YYYY-MM-DD'), fulfils_request_id, file_name,
	declared_content_type, detected_content_type, size_bytes, status,
	quarantine_key, evidence_key, sha256, scan_result, scan_signature, scanned_at,
	classification, classified_by_user_id, classified_at, contains_deceased_person,
	anonymised_at, created_at, updated_at, version, deleted_at
`

func scanEvidence(row pgx.Row) (*Evidence, error) {
	var e Evidence
	err := row.Scan(
		&e.ID, &e.OrganisationID, &e.ApplicationID, &e.FormInvitationID, &e.UploadedByUserID,
		&e.ReceiptChannel, &e.ReceivedOn, &e.FulfilsRequestID, &e.FileName,
		&e.DeclaredContentType, &e.DetectedContentType, &e.SizeBytes, &e.Status,
		&e.QuarantineKey, &e.EvidenceKey, &e.SHA256, &e.ScanResult, &e.ScanSignature, &e.ScannedAt,
		&e.Classification, &e.ClassifiedByUserID, &e.ClassifiedAt, &e.ContainsDeceasedPerson,
		&e.AnonymisedAt, &e.CreatedAt, &e.UpdatedAt, &e.Version, &e.DeletedAt,
	)
	if err != nil {
		return nil, err
	}
	return &e, nil
}

func validateEvidenceFileName(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len([]rune(trimmed)) > 255 {
		return "", db.ErrInvalidRequest()
	}
	if strings.Contains(trimmed, "/") || strings.Contains(trimmed, "\\") || strings.Contains(trimmed, "..") || hasControlChars(trimmed) {
		return "", db.ErrInvalidRequest()
	}
	return trimmed, nil
}

func validateReceivedOn(raw string, now time.Time) error {
	if !isoDateRe.MatchString(raw) {
		return db.ErrInvalidRequest()
	}
	t, err := time.Parse("2006-01-02", raw)
	if err != nil || t.Format("2006-01-02") != raw {
		return db.ErrInvalidRequest()
	}
	latest := now.In(sydneyLocation).Format("2006-01-02")
	if raw > latest {
		return db.ErrInvalidRequest()
	}
	return nil
}

// UploadMode identifies whether an evidence upload is applicant-own or staff on-behalf.
type UploadMode string

const (
	UploadModeOwn             UploadMode = "own"
	UploadModeOnBehalf        UploadMode = "on-behalf"
	UploadModeReceiptRequired UploadMode = "receipt-required"
)

// DecideEvidenceUpload determines upload authority after application read policy passes.
func DecideEvidenceUpload(tc *db.TenantContext, isApplicant bool, receiptChannel, receivedOn *string) (UploadMode, error) {
	hasChannel := receiptChannel != nil && *receiptChannel != ""
	hasDate := receivedOn != nil && *receivedOn != ""
	if hasChannel || hasDate {
		if !tc.HasPermission(string(permissions.PermEvidenceUploadOnBehalf)) {
			return "", permissions.NewAuthorizationError(permissions.ErrCodePermissionDenied)
		}
		if !hasChannel || !validReceiptChannels[*receiptChannel] || !hasDate {
			return UploadModeReceiptRequired, nil
		}
		return UploadModeOnBehalf, nil
	}
	if tc.HasPermission(string(permissions.PermEvidenceUploadOwn)) && isApplicant {
		return UploadModeOwn, nil
	}
	if tc.HasPermission(string(permissions.PermEvidenceUploadOnBehalf)) {
		return UploadModeReceiptRequired, nil
	}
	if tc.HasPermission(string(permissions.PermEvidenceUploadOwn)) {
		return "", permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}
	return "", permissions.NewAuthorizationError(permissions.ErrCodePermissionDenied)
}

func assertCanCompleteEvidenceUpload(tc *db.TenantContext, row *Evidence) error {
	if row.UploadedByUserID == nil || *row.UploadedByUserID != tc.UserID {
		return permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}
	if row.ReceiptChannel != nil && *row.ReceiptChannel != "" {
		if !tc.HasPermission(string(permissions.PermEvidenceUploadOnBehalf)) {
			return permissions.NewAuthorizationError(permissions.ErrCodePermissionDenied)
		}
		return nil
	}
	if !tc.HasPermission(string(permissions.PermEvidenceUploadOwn)) {
		return permissions.NewAuthorizationError(permissions.ErrCodePermissionDenied)
	}
	return nil
}

func (h *Handler) loadEvidence(ctx context.Context, scope *db.TenantScope, id string) (*Evidence, error) {
	if !db.IsUUID(id) {
		return nil, nil
	}
	ev, err := scanEvidence(scope.QueryRow(ctx,
		`SELECT `+evidenceSelectCols+`
		 FROM evidence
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
	return ev, nil
}

// RequestUpload creates a pending evidence row and returns a presigned quarantine PUT URL.
func (h *Handler) RequestUpload(ctx context.Context, applicationID string, input RequestUploadInput) (*Evidence, *PresignedUploadResponse, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, nil, err
	}
	if err := requireAnyPerm(tc, permissions.PermEvidenceUploadOwn, permissions.PermEvidenceUploadOnBehalf); err != nil {
		return nil, nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, nil, err
	}
	if err := scope.AssertWritable(); err != nil {
		return nil, nil, err
	}

	fileName, err := validateEvidenceFileName(input.FileName)
	if err != nil {
		return nil, nil, err
	}
	if !IsAllowedContentType(input.ContentType) {
		return nil, nil, db.ErrInvalidRequest()
	}
	if input.SizeBytes <= 0 || input.SizeBytes > MaxEvidenceBytes {
		return nil, nil, db.ErrInvalidRequest()
	}
	if input.FulfilsRequestID != nil && *input.FulfilsRequestID != "" && !db.IsUUID(*input.FulfilsRequestID) {
		return nil, nil, db.ErrInvalidRequest()
	}

	hasChannel := input.ReceiptChannel != nil && *input.ReceiptChannel != ""
	hasDate := input.ReceivedOn != nil && *input.ReceivedOn != ""
	if hasChannel != hasDate {
		return nil, nil, db.ErrInvalidRequest()
	}
	if hasChannel && !validReceiptChannels[*input.ReceiptChannel] {
		return nil, nil, db.ErrInvalidRequest()
	}
	if hasDate {
		if err := validateReceivedOn(*input.ReceivedOn, h.now()); err != nil {
			return nil, nil, err
		}
	}

	detail, err := h.GetApplication(ctx, applicationID)
	if err != nil {
		return nil, nil, err
	}
	isApplicant := detail.Application.ApplicantUserID != nil && *detail.Application.ApplicantUserID == tc.UserID
	mode, err := DecideEvidenceUpload(tc, isApplicant, input.ReceiptChannel, input.ReceivedOn)
	if err != nil {
		return nil, nil, err
	}
	if mode == UploadModeReceiptRequired {
		return nil, nil, db.ErrInvalidRequest()
	}

	var fulfilsReqID *string
	if input.FulfilsRequestID != nil && *input.FulfilsRequestID != "" {
		var rid string
		err := scope.QueryRow(ctx,
			`SELECT id FROM evidence_requests
			 WHERE organisation_id = $1 AND id = $2 AND application_id = $3
			 LIMIT 1`,
			scope.OrgID, *input.FulfilsRequestID, applicationID,
		).Scan(&rid)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
		}
		if err != nil {
			return nil, nil, err
		}
		fulfilsReqID = &rid
	}

	id := db.NewUUIDv7()
	key, err := storage.ObjectKey(scope.OrgID, "applications", applicationID, "evidence", id)
	if err != nil {
		return nil, nil, db.ErrInvalidRequest()
	}

	var recChannel, recDate *string
	if mode == UploadModeOnBehalf {
		recChannel = input.ReceiptChannel
		recDate = input.ReceivedOn
	}
	containsDeceased := false
	if input.ContainsDeceasedPerson != nil {
		containsDeceased = *input.ContainsDeceasedPerson
	}

	if h.Storage == nil {
		return nil, nil, db.NewAppError(503, "STORAGE_UNAVAILABLE", "Object storage is not configured")
	}
	presigned, err := h.Storage.PresignUpload(ctx, storage.PresignUploadParams{
		OrgID:         scope.OrgID,
		Key:           key,
		ContentType:   input.ContentType,
		ContentLength: input.SizeBytes,
	})
	if err != nil {
		return nil, nil, err
	}

	ev, err := scanEvidence(scope.QueryRow(ctx,
		`INSERT INTO evidence (
			id, organisation_id, application_id, uploaded_by_user_id,
			fulfils_request_id, file_name, declared_content_type, size_bytes,
			status, quarantine_key, receipt_channel, received_on, contains_deceased_person
		) VALUES (
			$1, $2, $3, $4,
			$5, $6, $7, $8,
			'pending', $9, $10, $11::date, $12
		)
		RETURNING `+evidenceSelectCols,
		id, scope.OrgID, applicationID, tc.UserID,
		fulfilsReqID, fileName, input.ContentType, input.SizeBytes,
		key, recChannel, recDate, containsDeceased,
	))
	if err != nil {
		return nil, nil, err
	}

	uploadResp := &PresignedUploadResponse{
		URL:       presigned.URL,
		Headers:   presigned.Headers,
		Bucket:    presigned.Bucket,
		Key:       presigned.Key,
		ExpiresIn: presigned.ExpiresIn,
	}
	return ev, uploadResp, nil
}

// CompleteUpload transitions an evidence row from pending -> quarantined after
// verifying the uploaded bytes in the quarantine bucket, then enqueues a malware scan.
func (h *Handler) CompleteUpload(ctx context.Context, evidenceID string) (*Evidence, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	if err := scope.AssertWritable(); err != nil {
		return nil, err
	}

	existing, err := h.loadEvidence(ctx, scope, evidenceID)
	if err != nil {
		return nil, err
	}
	if existing == nil {
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}
	if err := assertCanCompleteEvidenceUpload(tc, existing); err != nil {
		return nil, err
	}
	if existing.Status != "pending" {
		return existing, nil
	}
	if existing.QuarantineKey == nil || *existing.QuarantineKey == "" {
		return nil, db.NewAppError(409, "EVIDENCE_UPLOAD_INCOMPLETE", "Upload incomplete")
	}

	if h.Storage != nil {
		head, err := h.Storage.HeadObject(ctx, storage.HeadObjectParams{
			Bucket: h.Storage.QuarantineBucket(),
			Key:    *existing.QuarantineKey,
			OrgID:  scope.OrgID,
		})
		if err != nil {
			if storage.IsMissingObject(err) {
				return nil, db.NewAppError(409, "EVIDENCE_UPLOAD_INCOMPLETE", "Upload incomplete")
			}
			return nil, err
		}
		if head == nil || head.ContentLength != existing.SizeBytes {
			return nil, db.NewAppError(409, "EVIDENCE_UPLOAD_INCOMPLETE", "Upload incomplete")
		}
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	saved, err := scanEvidence(tx.QueryRow(ctx,
		`UPDATE evidence
		 SET status = 'quarantined', updated_at = now()
		 WHERE organisation_id = $1 AND id = $2 AND status = 'pending' AND deleted_at IS NULL
		 RETURNING `+evidenceSelectCols,
		scope.OrgID, evidenceID,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		_ = tx.Rollback(ctx)
		reloaded, rErr := h.loadEvidence(ctx, scope, evidenceID)
		if rErr != nil {
			return nil, rErr
		}
		if reloaded != nil {
			return reloaded, nil
		}
		return existing, nil
	}
	if err != nil {
		return nil, err
	}

	afterData := map[string]any{"applicationId": saved.ApplicationID}
	afterAllow := []string{"applicationId"}
	if saved.ReceiptChannel != nil && *saved.ReceiptChannel != "" {
		afterData["receiptChannel"] = *saved.ReceiptChannel
		afterData["receivedOn"] = saved.ReceivedOn
		afterAllow = append(afterAllow, "receiptChannel", "receivedOn")
	}
	if saved.ContainsDeceasedPerson {
		afterData["containsDeceasedPerson"] = true
		afterAllow = append(afterAllow, "containsDeceasedPerson")
	}

	resID := evidenceID
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "evidence.uploaded",
		ResourceType: "evidence",
		ResourceID:   &resID,
		Result:       audit.ResultSuccess,
		After:        &audit.MetaInput{Data: afterData, Allow: afterAllow},
	}); err != nil {
		return nil, err
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "evidence.scan_started",
		ResourceType: "evidence",
		ResourceID:   &resID,
		Result:       audit.ResultSuccess,
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	if h.Enqueuer != nil {
		// Best-effort enqueue: if Redis is down, row remains quarantined for sweeper.
		_ = h.Enqueuer.EnqueueMalwareScan(ctx, scope.OrgID, evidenceID, tc.CorrelationID)
	}
	return saved, nil
}

// GetDownloadURL mints a short-lived presigned GET URL for a CLEAN evidence item.
// Quarantined, infected, pending, or rejected items ALWAYS fail closed with 403 Forbidden.
func (h *Handler) GetDownloadURL(ctx context.Context, evidenceID string) (string, int, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return "", 0, err
	}
	if err := requirePerm(tc, permissions.PermEvidenceDownload); err != nil {
		return "", 0, err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return "", 0, err
	}

	row, err := h.loadEvidence(ctx, scope, evidenceID)
	if err != nil {
		return "", 0, err
	}
	if row == nil {
		return "", 0, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}
	if row.ApplicationID != nil && *row.ApplicationID != "" {
		if _, err := h.GetApplication(ctx, *row.ApplicationID); err != nil {
			return "", 0, err
		}
	}

	if !IsServableEvidence(row.Status) || row.EvidenceKey == nil || *row.EvidenceKey == "" {
		resID := evidenceID
		reason := "evidence.not_servable"
		_, _ = audit.RecordAudit(ctx, h.Pool, audit.EventInput{
			Action:       "evidence.downloaded",
			ResourceType: "evidence",
			ResourceID:   &resID,
			Result:       audit.ResultDenied,
			Reason:       &reason,
		})
		return "", 0, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}

	if h.Storage == nil {
		return "", 0, db.NewAppError(503, "STORAGE_UNAVAILABLE", "Object storage is not configured")
	}
	signed, err := h.Storage.PresignDownload(ctx, storage.PresignDownloadParams{
		OrgID:    scope.OrgID,
		Key:      *row.EvidenceKey,
		FileName: row.FileName,
	})
	if err != nil {
		return "", 0, err
	}

	resID := evidenceID
	if _, err := audit.RecordAudit(ctx, h.Pool, audit.EventInput{
		Action:       "evidence.downloaded",
		ResourceType: "evidence",
		ResourceID:   &resID,
		Result:       audit.ResultSuccess,
	}); err != nil {
		return "", 0, err
	}

	return signed.URL, signed.ExpiresIn, nil
}

// ClassifyEvidence updates administrative document classification and/or deceased-person flag.
func (h *Handler) ClassifyEvidence(ctx context.Context, evidenceID string, input ClassifyEvidenceInput) (*Evidence, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermEvidenceClassify); err != nil {
		return nil, err
	}
	if !db.IsUUID(evidenceID) {
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}
	if input.Classification == nil && input.ContainsDeceasedPerson == nil {
		return nil, db.ErrInvalidRequest()
	}
	var cleanClass *string
	if input.Classification != nil {
		t := strings.TrimSpace(*input.Classification)
		if t == "" || len([]rune(t)) > 120 {
			return nil, db.ErrInvalidRequest()
		}
		cleanClass = &t
	}

	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	if err := scope.AssertWritable(); err != nil {
		return nil, err
	}

	preflight, err := h.loadEvidence(ctx, scope, evidenceID)
	if err != nil {
		return nil, err
	}
	if preflight == nil {
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}
	if preflight.ApplicationID != nil && *preflight.ApplicationID != "" {
		if _, err := h.GetApplication(ctx, *preflight.ApplicationID); err != nil {
			return nil, err
		}
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	existing, err := scanEvidence(tx.QueryRow(ctx,
		`SELECT `+evidenceSelectCols+`
		 FROM evidence
		 WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
		 FOR UPDATE`,
		scope.OrgID, evidenceID,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}
	if err != nil {
		return nil, err
	}

	setClauses := []string{"updated_at = now()"}
	args := []any{}
	argIdx := 1
	nextArg := func(v any) string {
		n := argIdx
		argIdx++
		args = append(args, v)
		return fmt.Sprintf("$%d", n)
	}
	if cleanClass != nil {
		setClauses = append(setClauses,
			"classification = "+nextArg(*cleanClass),
			"classified_by_user_id = "+nextArg(tc.UserID),
			"classified_at = "+nextArg(h.now()),
		)
	}
	if input.ContainsDeceasedPerson != nil {
		setClauses = append(setClauses, "contains_deceased_person = "+nextArg(*input.ContainsDeceasedPerson))
	}

	pOrg := nextArg(scope.OrgID)
	pID := nextArg(evidenceID)

	saved, err := scanEvidence(tx.QueryRow(ctx,
		`UPDATE evidence SET `+strings.Join(setClauses, ", ")+`
		 WHERE organisation_id = `+pOrg+` AND id = `+pID+` AND deleted_at IS NULL
		 RETURNING `+evidenceSelectCols,
		args...,
	))
	if err != nil {
		return nil, err
	}

	resID := evidenceID
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "evidence.classified",
		ResourceType: "evidence",
		ResourceID:   &resID,
		Result:       audit.ResultSuccess,
		Before: &audit.MetaInput{
			Data: map[string]any{
				"classification":         existing.Classification,
				"containsDeceasedPerson": existing.ContainsDeceasedPerson,
			},
			Allow: []string{"classification", "containsDeceasedPerson"},
		},
		After: &audit.MetaInput{
			Data: map[string]any{
				"classification":         saved.Classification,
				"containsDeceasedPerson": saved.ContainsDeceasedPerson,
			},
			Allow: []string{"classification", "containsDeceasedPerson"},
		},
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return saved, nil
}

// RequestFurtherEvidence creates an open evidence_requests row on a readable case.
func (h *Handler) RequestFurtherEvidence(ctx context.Context, applicationID string, input RequestEvidenceInput) (*EvidenceRequest, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermEvidenceRequest); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	if err := scope.AssertWritable(); err != nil {
		return nil, err
	}

	desc := strings.TrimSpace(input.Description)
	if desc == "" || len([]rune(desc)) > 2000 {
		return nil, db.ErrInvalidRequest()
	}
	var dueAt *time.Time
	if input.DueAt != nil && strings.TrimSpace(*input.DueAt) != "" {
		raw := strings.TrimSpace(*input.DueAt)
		parsed, err := parseFlexibleTime(raw)
		if err != nil {
			return nil, db.ErrInvalidRequest()
		}
		dueAt = &parsed
	}

	if _, err := h.GetApplication(ctx, applicationID); err != nil {
		return nil, err
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	reqID := db.NewUUIDv7()
	var er EvidenceRequest
	err = tx.QueryRow(ctx,
		`INSERT INTO evidence_requests (
			id, organisation_id, application_id, requested_by_user_id,
			description, due_at, status
		) VALUES ($1, $2, $3, $4, $5, $6, 'open')
		RETURNING id, organisation_id, application_id, requested_by_user_id,
		          description, status, due_at, fulfilled_at, cancelled_at,
		          overdue_notified_at, created_at, updated_at`,
		reqID, scope.OrgID, applicationID, tc.UserID, desc, dueAt,
	).Scan(
		&er.ID, &er.OrganisationID, &er.ApplicationID, &er.RequestedByUserID,
		&er.Description, &er.Status, &er.DueAt, &er.FulfilledAt, &er.CancelledAt,
		&er.OverdueNotifiedAt, &er.CreatedAt, &er.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}

	resID := er.ID
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "evidence.requested",
		ResourceType: "evidence",
		ResourceID:   &resID,
		Result:       audit.ResultSuccess,
		After: &audit.MetaInput{
			Data:  map[string]any{"applicationId": applicationID},
			Allow: []string{"applicationId"},
		},
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &er, nil
}

// ListEvidenceForApplication returns live evidence rows for a readable case.
func (h *Handler) ListEvidenceForApplication(ctx context.Context, applicationID string) ([]Evidence, error) {
	if _, err := h.GetApplication(ctx, applicationID); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	rows, err := scope.Query(ctx,
		`SELECT `+evidenceSelectCols+`
		 FROM evidence
		 WHERE organisation_id = $1 AND application_id = $2 AND deleted_at IS NULL
		 ORDER BY created_at DESC`,
		scope.OrgID, applicationID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Evidence, 0)
	for rows.Next() {
		ev, err := scanEvidence(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *ev)
	}
	return out, rows.Err()
}

// ListEvidenceRequestsForApplication returns evidence requests for a readable case.
func (h *Handler) ListEvidenceRequestsForApplication(ctx context.Context, applicationID string) ([]EvidenceRequest, error) {
	if _, err := h.GetApplication(ctx, applicationID); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	rows, err := scope.Query(ctx,
		`SELECT id, organisation_id, application_id, requested_by_user_id,
		        description, status, due_at, fulfilled_at, cancelled_at,
		        overdue_notified_at, created_at, updated_at
		 FROM evidence_requests
		 WHERE organisation_id = $1 AND application_id = $2
		 ORDER BY created_at DESC`,
		scope.OrgID, applicationID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]EvidenceRequest, 0)
	for rows.Next() {
		var er EvidenceRequest
		if err := rows.Scan(
			&er.ID, &er.OrganisationID, &er.ApplicationID, &er.RequestedByUserID,
			&er.Description, &er.Status, &er.DueAt, &er.FulfilledAt, &er.CancelledAt,
			&er.OverdueNotifiedAt, &er.CreatedAt, &er.UpdatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, er)
	}
	return out, rows.Err()
}

func parseFlexibleTime(raw string) (time.Time, error) {
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05", "2006-01-02"} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, errors.New("invalid timestamp")
}

func formatSydneyLongDate(t time.Time) string {
	return t.In(sydneyLocation).Format("2 January 2006")
}

func emailFromIntake(intake map[string]any) *string {
	if intake == nil {
		return nil
	}
	for _, key := range []string{"email", "contactEmail", "applicantEmail"} {
		if v, ok := intake[key].(string); ok {
			trimmed := strings.TrimSpace(v)
			if len(trimmed) <= 320 && simpleEmailRe.MatchString(trimmed) {
				return &trimmed
			}
		}
	}
	return nil
}

func renderMerge(template string, values map[string]string) string {
	return mergeTokenRe.ReplaceAllStringFunc(template, func(full string) string {
		m := mergeTokenRe.FindStringSubmatch(full)
		if len(m) < 2 {
			return full
		}
		name := strings.TrimSpace(m[1])
		if val, ok := values[name]; ok {
			return val
		}
		return full
	})
}

const (
	starterEvidenceSubject = "More information for application {{application.reference}}"
	starterEvidenceBody    = "Dear {{applicant.name}},\n\n{{organisation.name}} needs more information for application {{application.reference}}.\n\nPlease provide:\n{{evidence.summary}}\n\nPlease provide it by {{evidence.due_date}}.\n\nYou can read this request at {{portal.url}}."
)

// SendEvidenceRequestNotice creates and sends a correspondence item notifying
// the applicant of an evidence request (explicit human act, requires step-up).
func (h *Handler) SendEvidenceRequestNotice(
	ctx context.Context,
	applicationID, evidenceRequestID string,
	input NotifyEvidenceRequestInput,
) (*CorrespondenceItem, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermCorrespondenceSend); err != nil {
		return nil, err
	}
	if err := requirePerm(tc, permissions.PermEvidenceRequest); err != nil {
		return nil, err
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, err
	}
	if err := scope.AssertWritable(); err != nil {
		return nil, err
	}

	channel := input.Channel
	if channel == "" {
		channel = "email"
	}
	if channel != "email" && channel != "letter" {
		return nil, db.ErrInvalidRequest()
	}
	if input.TemplateID != nil && *input.TemplateID != "" && !db.IsUUID(*input.TemplateID) {
		return nil, db.ErrInvalidRequest()
	}
	var recipientEmail *string
	if input.RecipientEmail != nil && strings.TrimSpace(*input.RecipientEmail) != "" {
		em := strings.TrimSpace(*input.RecipientEmail)
		if len(em) > 320 || !simpleEmailRe.MatchString(em) {
			return nil, db.ErrInvalidRequest()
		}
		recipientEmail = &em
	}
	if !db.IsUUID(evidenceRequestID) {
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}

	detail, err := h.GetApplication(ctx, applicationID)
	if err != nil {
		return nil, err
	}
	app := detail.Application
	if app.CommunicationsPausedAt != nil {
		return nil, db.NewAppError(409, "CORRESPONDENCE_COMMUNICATIONS_PAUSED", "Outbound communications are paused on this application.")
	}

	var evReq EvidenceRequest
	err = scope.QueryRow(ctx,
		`SELECT id, organisation_id, application_id, requested_by_user_id,
		        description, status, due_at, fulfilled_at, cancelled_at,
		        overdue_notified_at, created_at, updated_at
		 FROM evidence_requests
		 WHERE organisation_id = $1 AND id = $2 AND application_id = $3
		 LIMIT 1`,
		scope.OrgID, evidenceRequestID, applicationID,
	).Scan(
		&evReq.ID, &evReq.OrganisationID, &evReq.ApplicationID, &evReq.RequestedByUserID,
		&evReq.Description, &evReq.Status, &evReq.DueAt, &evReq.FulfilledAt, &evReq.CancelledAt,
		&evReq.OverdueNotifiedAt, &evReq.CreatedAt, &evReq.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}
	if err != nil {
		return nil, err
	}
	if evReq.DueAt == nil {
		return nil, db.NewAppError(409, "CORRESPONDENCE_EVIDENCE_DUE_DATE_REQUIRED", "An evidence request requires a due date before it can be sent.")
	}

	// Resolve recipient email if not explicitly provided
	if recipientEmail == nil && app.ApplicantUserID != nil {
		var uEmail string
		if err := scope.QueryRow(ctx, `SELECT email FROM users WHERE id = $1 LIMIT 1`, *app.ApplicantUserID).Scan(&uEmail); err == nil && strings.TrimSpace(uEmail) != "" {
			t := strings.TrimSpace(uEmail)
			recipientEmail = &t
		}
	}
	if recipientEmail == nil {
		recipientEmail = emailFromIntake(app.Intake)
	}
	if channel == "email" && recipientEmail == nil {
		return nil, db.NewAppError(409, "CORRESPONDENCE_RECIPIENT_EMAIL_REQUIRED", "A recipient email address is required to send by email.")
	}

	if channel == "email" && recipientEmail != nil {
		addrHash := crypto.SHA256Hex(strings.ToLower(strings.TrimSpace(*recipientEmail)))
		var suppressed bool
		err := scope.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM email_suppressions WHERE address_hash = $1 AND cleared_at IS NULL)`,
			addrHash,
		).Scan(&suppressed)
		if err != nil {
			return nil, err
		}
		if suppressed {
			return nil, db.NewAppError(409, "CORRESPONDENCE_EMAIL_SUPPRESSED", "This email address is currently suppressed from delivery.")
		}
	}

	// Resolve template (requested templateId, else active org template, else starter)
	var templateID *string
	subjectTemplate := starterEvidenceSubject
	bodyTemplate := starterEvidenceBody
	if input.TemplateID != nil && *input.TemplateID != "" {
		var tid, rawSubj, rawBody string
		err := scope.QueryRow(ctx,
			`SELECT id, subject_template, body_template
			 FROM correspondence_templates
			 WHERE organisation_id = $1 AND id = $2 AND kind = 'evidence_request'
			 LIMIT 1`,
			scope.OrgID, *input.TemplateID,
		).Scan(&tid, &rawSubj, &rawBody)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
		}
		if err != nil {
			return nil, err
		}
		subjectTemplate, err = h.Crypto.OpenField(ctx, scope.OrgID, "correspondence_templates", "subject_template", tid, rawSubj)
		if err != nil {
			return nil, err
		}
		bodyTemplate, err = h.Crypto.OpenField(ctx, scope.OrgID, "correspondence_templates", "body_template", tid, rawBody)
		if err != nil {
			return nil, err
		}
		templateID = &tid
	} else {
		var tid, rawSubj, rawBody string
		err := scope.QueryRow(ctx,
			`SELECT id, subject_template, body_template
			 FROM correspondence_templates
			 WHERE organisation_id = $1 AND kind = 'evidence_request' AND active = true
			 ORDER BY created_at ASC
			 LIMIT 1`,
			scope.OrgID,
		).Scan(&tid, &rawSubj, &rawBody)
		if err == nil {
			if s, sErr := h.Crypto.OpenField(ctx, scope.OrgID, "correspondence_templates", "subject_template", tid, rawSubj); sErr == nil {
				subjectTemplate = s
			}
			if b, bErr := h.Crypto.OpenField(ctx, scope.OrgID, "correspondence_templates", "body_template", tid, rawBody); bErr == nil {
				bodyTemplate = b
			}
			templateID = &tid
		}
	}

	orgName := "Organisation"
	var legalName string
	var tradingName *string
	if err := scope.QueryRow(ctx, `SELECT legal_name, trading_name FROM organisations WHERE id = $1 LIMIT 1`, scope.OrgID).Scan(&legalName, &tradingName); err == nil {
		if tradingName != nil && strings.TrimSpace(*tradingName) != "" {
			orgName = *tradingName
		} else if strings.TrimSpace(legalName) != "" {
			orgName = legalName
		}
	}

	token, err := crypto.NanoID(36)
	if err != nil {
		return nil, err
	}
	tokenHash := crypto.SHA256Hex(token)
	appURL := "http://localhost:3000"
	if h.Config != nil && h.Config.AppURL != "" {
		appURL = strings.TrimRight(h.Config.AppURL, "/")
	}
	portalURL := appURL + "/c/" + token
	now := h.now()
	expiresAt := now.Add(portalLinkDays * 24 * time.Hour)
	dueDateStr := formatSydneyLongDate(*evReq.DueAt)
	expiresOnStr := formatSydneyLongDate(expiresAt)

	deliveryValues := map[string]string{
		"applicant.name":        app.ApplicantName,
		"application.reference": app.Reference,
		"organisation.name":     orgName,
		"evidence.due_date":     dueDateStr,
		"evidence.summary":      evReq.Description,
		"portal.url":            portalURL,
	}
	storedValues := map[string]string{
		"applicant.name":        app.ApplicantName,
		"application.reference": app.Reference,
		"organisation.name":     orgName,
		"evidence.due_date":     dueDateStr,
		"evidence.summary":      evReq.Description,
		"portal.url":            storedPortalPlaceholder,
	}

	renderedSubject := renderMerge(subjectTemplate, storedValues)
	renderedBody := renderMerge(bodyTemplate, storedValues)
	deliverySubject := renderMerge(subjectTemplate, deliveryValues)
	deliveryBody := renderMerge(bodyTemplate, deliveryValues)

	itemID := db.NewUUIDv7()
	var pdfObjectKey *string
	if channel == "letter" && h.Storage != nil {
		pdfBytes, err := pdf.RenderLetterPDF(pdf.LetterRenderInput{
			OrganisationName:     orgName,
			Subject:              deliverySubject,
			Body:                 deliveryBody,
			ApplicationReference: app.Reference,
		})
		if err != nil {
			return nil, err
		}
		key, err := storage.ObjectKey(scope.OrgID, "correspondence", fmt.Sprintf("%s-%s.pdf", itemID, tokenHash[:12]))
		if err != nil {
			return nil, err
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
		pdfObjectKey = &key
	}

	sealedSubjTmpl, err := h.Crypto.SealField(ctx, scope.OrgID, "correspondence_items", "subject_template", itemID, subjectTemplate)
	if err != nil {
		return nil, err
	}
	sealedBodyTmpl, err := h.Crypto.SealField(ctx, scope.OrgID, "correspondence_items", "body_template", itemID, bodyTemplate)
	if err != nil {
		return nil, err
	}
	sealedRendSubj, err := h.Crypto.SealField(ctx, scope.OrgID, "correspondence_items", "rendered_subject", itemID, renderedSubject)
	if err != nil {
		return nil, err
	}
	sealedRendBody, err := h.Crypto.SealField(ctx, scope.OrgID, "correspondence_items", "rendered_body", itemID, renderedBody)
	if err != nil {
		return nil, err
	}
	recName := app.ApplicantName
	sealedRecName, err := h.Crypto.SealOptionalField(ctx, scope.OrgID, "correspondence_items", "recipient_name", itemID, &recName)
	if err != nil {
		return nil, err
	}
	sealedRecEmail, err := h.Crypto.SealOptionalField(ctx, scope.OrgID, "correspondence_items", "recipient_email", itemID, recipientEmail)
	if err != nil {
		return nil, err
	}

	var msgID *string
	var sealedMsgRecipient, sealedMsgSubject, sealedMsgText string
	if channel == "email" && recipientEmail != nil {
		mid := db.NewUUIDv7()
		msgID = &mid
		minSubj := fmt.Sprintf("Update on application %s", app.Reference)
		minText := strings.Join([]string{
			fmt.Sprintf("%s has an update about application %s.", orgName, app.Reference),
			"",
			fmt.Sprintf("Please provide the requested information by %s.", dueDateStr),
			"",
			"Open the secure link below to read the letter. This email does not include the detail.",
			fmt.Sprintf("The link expires on %s.", expiresOnStr),
			"",
			portalURL,
			"",
			orgName,
		}, "\n")
		sealedMsgRecipient, err = h.Crypto.SealField(ctx, scope.OrgID, "correspondence_messages", "recipient", mid, *recipientEmail)
		if err != nil {
			return nil, err
		}
		sealedMsgSubject, err = h.Crypto.SealField(ctx, scope.OrgID, "correspondence_messages", "subject", mid, minSubj)
		if err != nil {
			return nil, err
		}
		sealedMsgText, err = h.Crypto.SealField(ctx, scope.OrgID, "correspondence_messages", "text_body", mid, minText)
		if err != nil {
			return nil, err
		}
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if msgID != nil {
		if _, err := tx.Exec(ctx,
			`INSERT INTO correspondence_messages (
				id, organisation_id, recipient, subject, text_body, html_body, awaiting_delivery
			) VALUES ($1, $2, $3, $4, $5, NULL, true)`,
			*msgID, scope.OrgID, sealedMsgRecipient, sealedMsgSubject, sealedMsgText,
		); err != nil {
			return nil, err
		}
	}

	var item CorrespondenceItem
	err = tx.QueryRow(ctx,
		`INSERT INTO correspondence_items (
			id, organisation_id, application_id, template_id, kind, channel, status,
			subject_template, body_template, rendered_subject, rendered_body,
			recipient_name, recipient_email, message_id, evidence_request_id, due_at,
			portal_token_hash, portal_expires_at, pdf_object_key,
			sent_by_user_id, sent_at, created_by_user_id
		) VALUES (
			$1, $2, $3, $4, 'evidence_request', $5, 'sent',
			$6, $7, $8, $9,
			$10, $11, $12, $13, $14,
			$15, $16, $17,
			$18, $19, $20
		)
		RETURNING id, organisation_id, application_id, template_id, kind, channel, status,
		          subject_template, body_template, rendered_subject, rendered_body,
		          recipient_name, recipient_email, message_id, decision_id, evidence_request_id,
		          certificate_id, due_at, portal_token_hash, portal_expires_at, pdf_object_key,
		          sent_by_user_id, sent_at, created_by_user_id, created_at, updated_at`,
		itemID, scope.OrgID, applicationID, templateID, channel,
		sealedSubjTmpl, sealedBodyTmpl, sealedRendSubj, sealedRendBody,
		sealedRecName, sealedRecEmail, msgID, evidenceRequestID, evReq.DueAt,
		tokenHash, expiresAt, pdfObjectKey,
		tc.UserID, now, tc.UserID,
	).Scan(
		&item.ID, &item.OrganisationID, &item.ApplicationID, &item.TemplateID,
		&item.Kind, &item.Channel, &item.Status,
		&item.SubjectTemplate, &item.BodyTemplate, &item.RenderedSubject, &item.RenderedBody,
		&item.RecipientName, &item.RecipientEmail, &item.MessageID, &item.DecisionID, &item.EvidenceRequestID,
		&item.CertificateID, &item.DueAt, &item.PortalTokenHash, &item.PortalExpiresAt, &item.PDFObjectKey,
		&item.SentByUserID, &item.SentAt, &item.CreatedByUserID, &item.CreatedAt, &item.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}

	resID := item.ID
	meta := &audit.MetaInput{
		Data:  map[string]any{"kind": "evidence_request", "channel": channel, "applicationId": applicationID},
		Allow: []string{"kind", "channel", "applicationId"},
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "correspondence.drafted",
		ResourceType: "correspondence",
		ResourceID:   &resID,
		Result:       audit.ResultSuccess,
		After:        meta,
	}); err != nil {
		return nil, err
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "correspondence.sent",
		ResourceType: "correspondence",
		ResourceID:   &resID,
		Result:       audit.ResultSuccess,
		After:        meta,
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	if msgID != nil && h.Enqueuer != nil {
		_ = h.Enqueuer.EnqueueEmailDelivery(ctx, scope.OrgID, *msgID, tc.CorrelationID)
	}

	item.SubjectTemplate = subjectTemplate
	item.BodyTemplate = bodyTemplate
	item.RenderedSubject = &renderedSubject
	item.RenderedBody = &renderedBody
	item.RecipientName = &recName
	item.RecipientEmail = recipientEmail
	return &item, nil
}

// ---------------------------------------------------------------------------
// HTTP Handlers
// ---------------------------------------------------------------------------

func (h *Handler) handleRequestUpload(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var input RequestUploadInput
	if err := decodeJSON(r, &input); err != nil {
		writeDomainError(w, r, err)
		return
	}
	ev, upload, err := h.RequestUpload(r.Context(), id, input)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusCreated, map[string]any{
		"evidence": ev,
		"upload":   upload,
	})
}

func (h *Handler) handleCompleteUpload(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	ev, err := h.CompleteUpload(r.Context(), id)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{"evidence": ev})
}

func (h *Handler) handleDownloadEvidence(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	url, _, err := h.GetDownloadURL(r.Context(), id)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		middleware.WriteJSON(w, http.StatusOK, map[string]string{"url": url})
		return
	}
	http.Redirect(w, r, url, http.StatusFound)
}

func (h *Handler) handleClassifyEvidence(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var input ClassifyEvidenceInput
	if err := decodeJSON(r, &input); err != nil {
		writeDomainError(w, r, err)
		return
	}
	ev, err := h.ClassifyEvidence(r.Context(), id, input)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, map[string]any{
		"evidence": map[string]any{
			"id":                     ev.ID,
			"classification":         ev.Classification,
			"containsDeceasedPerson": ev.ContainsDeceasedPerson,
		},
	})
}

func (h *Handler) handleRequestEvidence(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var input RequestEvidenceInput
	if err := decodeJSON(r, &input); err != nil {
		writeDomainError(w, r, err)
		return
	}
	er, err := h.RequestFurtherEvidence(r.Context(), id, input)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusCreated, map[string]any{"evidenceRequest": er})
}

func (h *Handler) handleNotifyEvidenceRequest(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	requestID := chi.URLParam(r, "requestId")
	var input NotifyEvidenceRequestInput
	if err := decodeJSON(r, &input); err != nil {
		writeDomainError(w, r, err)
		return
	}
	item, err := h.SendEvidenceRequestNotice(r.Context(), id, requestID, input)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusCreated, map[string]any{"correspondence": item})
}
