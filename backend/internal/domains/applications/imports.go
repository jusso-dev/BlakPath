package applications

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/hibiken/asynq"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/permissions"
	"github.com/jusso-dev/BlakPath/backend/internal/tenantcrypto"
)

const (
	// MaxSyncImportRows is the maximum batch size executed synchronously on
	// POST /api/imports/applications when async is not explicitly requested.
	MaxSyncImportRows = 100
	// MaxImportRows is the maximum batch size accepted by legacy import v2
	// (dry-run preview and async background jobs).
	MaxImportRows = 5000
	// ImportChunkSize is the number of rows the background worker commits before
	// checkpointing progress to import_jobs.
	ImportChunkSize = 100

	maxImportJSONBodyBytes  = 5 * 1024 * 1024
	maxStoredImportFailures = 500

	// LegacyProvenanceNote is attached to every imported historical status,
	// legacy decision rationale, and legacy pre-BlakPath certificate so nothing
	// is ever presented as software-determined.
	LegacyProvenanceNote = "Imported legacy human record (issued before BlakPath)"

	// LegacySigningAlgorithm and LegacySigningKeyID mark pre-BlakPath imported
	// certificates so public verification distinguishes them from BlakPath-sealed
	// certificates.
	LegacySigningAlgorithm = "LEGACY_PRE_BLAKPATH"
	LegacySigningKeyID     = "issued-before-blakpath"
	LegacyPayloadVersion   = "legacy"

	importQueueName = "import"
	importTaskType  = "import:applications"
)

// ImportEnqueuer is an optional extension of QueueEnqueuer implemented by
// *worker.Enqueuer and test doubles for enqueueing IDs-only import jobs.
type ImportEnqueuer interface {
	EnqueueApplicationImport(ctx context.Context, orgID, importJobID, correlationID string) error
}

// ImportFailure reports a client-safe validation or creation failure for one row.
type ImportFailure struct {
	Index int    `json:"index"`
	Error string `json:"error"`
}

// ImportResult is returned by synchronous POST /api/imports/applications and dry-run previews.
type ImportResult struct {
	DryRun   bool            `json:"dryRun"`
	Total    int             `json:"total"`
	Created  int             `json:"created"`
	Skipped  int             `json:"skipped"`
	Failures []ImportFailure `json:"failures"`
}

// ImportJob represents the client-safe progress view of a background import job.
// Never exposes sealed_payload or row PII.
type ImportJob struct {
	ID              string          `json:"id"`
	JobID           string          `json:"jobId"`
	OrganisationID  string          `json:"organisationId"`
	CreatedByUserID *string         `json:"createdByUserId"`
	Async           bool            `json:"async"`
	Status          string          `json:"status"`
	Total           int             `json:"total"`
	Processed       int             `json:"processed"`
	Created         int             `json:"created"`
	Skipped         int             `json:"skipped"`
	Failed          int             `json:"failed"`
	Failures        []ImportFailure `json:"failures"`
	LastError       *string         `json:"lastError,omitempty"`
	StartedAt       *time.Time      `json:"startedAt"`
	CompletedAt     *time.Time      `json:"completedAt"`
	CreatedAt       time.Time       `json:"createdAt"`
	UpdatedAt       time.Time       `json:"updatedAt"`
}

// ImportJobListResult is returned by GET /api/imports/applications/jobs.
type ImportJobListResult struct {
	Jobs []ImportJob `json:"jobs"`
}

// ImportApplicationRow extends CreateApplicationInput with optional historical
// status and pre-BlakPath legacy certificate metadata.
type ImportApplicationRow struct {
	ApplicantName           string         `json:"applicantName"`
	ApplicantUserID         *string        `json:"applicantUserId,omitempty"`
	ClientID                *string        `json:"clientId,omitempty"`
	Priority                string         `json:"priority,omitempty"`
	Intake                  map[string]any `json:"intake,omitempty"`
	ExternalReference       *string        `json:"externalReference,omitempty"`
	HistoricalStatus        *string        `json:"historicalStatus,omitempty"`
	LegacyCertificateNumber *string        `json:"legacyCertificateNumber,omitempty"`
	LegacyIssuedAt          *string        `json:"legacyIssuedAt,omitempty"`
	LegacyIssuedBy          *string        `json:"legacyIssuedBy,omitempty"`
}

// ImportApplicationsInput validates a batch of up to 5,000 legacy intake rows.
type ImportApplicationsInput struct {
	Rows   []ImportApplicationRow `json:"rows"`
	DryRun bool                   `json:"dryRun"`
	Async  bool                   `json:"async,omitempty"`
}

type parsedHistoricalRow struct {
	applicantName       string
	extRef              *string
	priority            string
	appStatus           ApplicationStatus
	decisionOutcome     string
	canonicalHistorical string
	isHistorical        bool
	legacyCertNumber    string
	legacyIssuedAt      *time.Time
	legacyIssuedBy      string
}

func parseLegacyIssuedAt(raw *string) (*time.Time, error) {
	if raw == nil {
		return nil, nil
	}
	trimmed := strings.TrimSpace(*raw)
	if trimmed == "" {
		return nil, nil
	}
	if len(trimmed) > 64 || hasControlChars(trimmed) {
		return nil, db.NewAppError(400, "INVALID_LEGACY_DATE", "Legacy issued date must be YYYY-MM-DD or RFC3339.")
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02"} {
		if parsed, err := time.Parse(layout, trimmed); err == nil {
			utc := parsed.UTC()
			return &utc, nil
		}
	}
	return nil, db.NewAppError(400, "INVALID_LEGACY_DATE", "Legacy issued date must be YYYY-MM-DD or RFC3339.")
}

func parseHistoricalStatus(raw *string, hasLegacyCert bool) (ApplicationStatus, string, string, bool, error) {
	norm := ""
	if raw != nil {
		norm = strings.ToLower(strings.TrimSpace(*raw))
	}
	switch norm {
	case "":
		if hasLegacyCert {
			return StatusDecided, "confirmed", "approved", true, nil
		}
		return StatusDraft, "", "", false, nil
	case "draft":
		if hasLegacyCert {
			return StatusDecided, "confirmed", "approved", true, nil
		}
		return StatusDraft, "", "draft", true, nil
	case "submitted":
		return StatusSubmitted, "", "submitted", true, nil
	case "under_review", "in_review":
		return StatusInReview, "", "under_review", true, nil
	case "intake_review":
		return StatusIntakeReview, "", "intake_review", true, nil
	case "awaiting_evidence":
		return StatusAwaitingEvidence, "", "awaiting_evidence", true, nil
	case "ready_for_committee":
		return StatusReadyForCommittee, "", "ready_for_committee", true, nil
	case "in_committee":
		return StatusInCommittee, "", "in_committee", true, nil
	case "approved", "confirmed":
		return StatusDecided, "confirmed", "approved", true, nil
	case "not_approved", "not_confirmed":
		if hasLegacyCert {
			return "", "", "", false, db.NewAppError(400, "INVALID_LEGACY_CERT_STATUS", "Legacy certificate cannot be attached to a not_approved record.")
		}
		return StatusDecided, "not_confirmed", "not_approved", true, nil
	case "withdrawn":
		if hasLegacyCert {
			return "", "", "", false, db.NewAppError(400, "INVALID_LEGACY_CERT_STATUS", "Legacy certificate cannot be attached to a withdrawn record.")
		}
		return StatusWithdrawn, "", "withdrawn", true, nil
	case "closed":
		return StatusClosed, "", "closed", true, nil
	default:
		return "", "", "", false, db.NewAppError(400, "INVALID_HISTORICAL_STATUS", "Historical status is not recognised.")
	}
}

func validateImportRow(row ImportApplicationRow) (*parsedHistoricalRow, error) {
	applicantName, err := validateApplicantName(row.ApplicantName)
	if err != nil {
		return nil, err
	}
	extRef, err := validateExternalRef(row.ExternalReference)
	if err != nil {
		return nil, err
	}
	priority := strings.TrimSpace(row.Priority)
	if priority == "" {
		priority = "normal"
	}
	if !IsValidPriority(priority) {
		return nil, db.ErrInvalidRequest()
	}
	if row.ApplicantUserID != nil && *row.ApplicantUserID != "" && !db.IsUUID(*row.ApplicantUserID) {
		return nil, db.ErrInvalidRequest()
	}
	if row.ClientID != nil && *row.ClientID != "" && !db.IsUUID(*row.ClientID) {
		return nil, db.ErrInvalidRequest()
	}

	certNum := ""
	if row.LegacyCertificateNumber != nil {
		certNum = strings.TrimSpace(*row.LegacyCertificateNumber)
		if len(certNum) > 120 || hasControlChars(certNum) {
			return nil, db.NewAppError(400, "INVALID_LEGACY_CERT_NUMBER", "Legacy certificate number is invalid.")
		}
	}

	issuedAt, err := parseLegacyIssuedAt(row.LegacyIssuedAt)
	if err != nil {
		return nil, err
	}

	issuedBy := ""
	if row.LegacyIssuedBy != nil {
		issuedBy = strings.TrimSpace(*row.LegacyIssuedBy)
		if len(issuedBy) > 200 || hasControlChars(issuedBy) {
			return nil, db.NewAppError(400, "INVALID_LEGACY_ISSUED_BY", "Legacy issuer name is invalid.")
		}
	}

	appStatus, decisionOutcome, canonicalHist, isHist, err := parseHistoricalStatus(row.HistoricalStatus, certNum != "")
	if err != nil {
		return nil, err
	}

	return &parsedHistoricalRow{
		applicantName:       applicantName,
		extRef:              extRef,
		priority:            priority,
		appStatus:           appStatus,
		decisionOutcome:     decisionOutcome,
		canonicalHistorical: canonicalHist,
		isHistorical:        isHist || certNum != "" || issuedAt != nil || issuedBy != "",
		legacyCertNumber:    certNum,
		legacyIssuedAt:      issuedAt,
		legacyIssuedBy:      issuedBy,
	}, nil
}

func clientSafeRowError(err error) string {
	if _, ok := permissions.IsAuthorizationError(err); ok {
		return "Not permitted for this row."
	}
	if appErr, ok := db.AsAppError(err); ok {
		switch appErr.Code {
		case "INVALID_HISTORICAL_STATUS":
			return "Historical status must be draft, submitted, under_review, approved, not_approved, withdrawn, or closed."
		case "INVALID_LEGACY_DATE":
			return "Legacy issued date must be a valid YYYY-MM-DD or ISO-8601 date."
		case "INVALID_LEGACY_CERT_NUMBER":
			return "Legacy certificate number must be 120 characters or fewer without control characters."
		case "INVALID_LEGACY_ISSUED_BY":
			return "Legacy issuer must be 200 characters or fewer without control characters."
		case "INVALID_LEGACY_CERT_STATUS":
			return "Legacy certificate cannot be attached to a not_approved or withdrawn record."
		case "LEGACY_CERTIFICATE_CONFLICT":
			return "Legacy certificate number already exists."
		}
		if appErr.HTTPStatus == 400 {
			return "Row contains invalid fields."
		}
		if appErr.HTTPStatus == 403 {
			return "Not permitted for this row."
		}
	}
	return "Could not import this row."
}

func isCertificateRefUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code == "23505" && pgErr.ConstraintName == "certificates_org_reference_unique"
	}
	return false
}

func (h *Handler) requireStaffImporter(ctx context.Context) (*db.TenantContext, *db.TenantScope, error) {
	tc, err := db.RequireTenantContext(ctx)
	if err != nil {
		return nil, nil, err
	}
	if err := requirePerm(tc, permissions.PermApplicationCreate); err != nil {
		return nil, nil, err
	}
	// Staff-only: bulk legacy intake is never permitted for applicant-only roles.
	if isApplicantOnlyRoleSet(tc.Roles) {
		return nil, nil, permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
	}
	scope, err := db.ScopeFromContext(ctx, h.Pool)
	if err != nil {
		return nil, nil, err
	}
	return tc, scope, nil
}

func loadExistingExternalRefs(ctx context.Context, q db.DBTX, orgID string, extRefs []string) (map[string]bool, error) {
	seen := make(map[string]bool)
	if len(extRefs) == 0 {
		return seen, nil
	}
	rows, err := q.Query(ctx,
		`SELECT external_reference
		 FROM applications
		 WHERE organisation_id = $1
		   AND external_reference = ANY($2::text[])
		   AND deleted_at IS NULL`,
		orgID, extRefs,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var ref *string
		if err := rows.Scan(&ref); err != nil {
			return nil, err
		}
		if ref != nil && *ref != "" {
			seen[*ref] = true
		}
	}
	return seen, rows.Err()
}

func loadExistingCertificateRefs(ctx context.Context, q db.DBTX, orgID string, certRefs []string) (map[string]bool, error) {
	seen := make(map[string]bool)
	if len(certRefs) == 0 {
		return seen, nil
	}
	rows, err := q.Query(ctx,
		`SELECT reference
		 FROM certificates
		 WHERE organisation_id = $1
		   AND reference = ANY($2::text[])
		   AND deleted_at IS NULL`,
		orgID, certRefs,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			return nil, err
		}
		if ref != "" {
			seen[ref] = true
		}
	}
	return seen, rows.Err()
}

func collectBatchRefs(rows []ImportApplicationRow) (extRefs []string, certRefs []string) {
	extSet := make(map[string]bool)
	certSet := make(map[string]bool)
	for _, row := range rows {
		if row.ExternalReference != nil {
			trimmed := strings.TrimSpace(*row.ExternalReference)
			if trimmed != "" && !extSet[trimmed] {
				extSet[trimmed] = true
				extRefs = append(extRefs, trimmed)
			}
		}
		if row.LegacyCertificateNumber != nil {
			trimmed := strings.TrimSpace(*row.LegacyCertificateNumber)
			if trimmed != "" && !certSet[trimmed] {
				certSet[trimmed] = true
				certRefs = append(certRefs, trimmed)
			}
		}
	}
	return extRefs, certRefs
}

type importActor struct {
	orgID         string
	userID        *string
	actingRole    *string
	correlationID *string
}

func (h *Handler) importSingleApplicationRow(
	ctx context.Context,
	actor importActor,
	row ImportApplicationRow,
	parsed *parsedHistoricalRow,
) error {
	now := h.now()
	effectiveAt := now
	if parsed.legacyIssuedAt != nil {
		effectiveAt = *parsed.legacyIssuedAt
	}

	// Validate optional clientId and applicantUserId within org scope.
	var clientID *string
	if row.ClientID != nil && *row.ClientID != "" {
		var resolved string
		err := h.Pool.QueryRow(ctx,
			`SELECT id FROM clients
			 WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
			 LIMIT 1`,
			actor.orgID, *row.ClientID,
		).Scan(&resolved)
		if errors.Is(err, pgx.ErrNoRows) {
			return permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
		}
		if err != nil {
			return err
		}
		clientID = &resolved
	}

	var applicantUserID *string
	if row.ApplicantUserID != nil && *row.ApplicantUserID != "" {
		uid := *row.ApplicantUserID
		if actor.userID == nil || uid != *actor.userID {
			var memberID string
			err := h.Pool.QueryRow(ctx,
				`SELECT id FROM memberships
				 WHERE organisation_id = $1 AND user_id = $2 AND status = 'active'
				 LIMIT 1`,
				actor.orgID, uid,
			).Scan(&memberID)
			if errors.Is(err, pgx.ErrNoRows) {
				return permissions.NewAuthorizationError(permissions.ErrCodePolicyDenied)
			}
			if err != nil {
				return err
			}
		}
		applicantUserID = &uid
	}

	appID := db.NewUUIDv7()
	reference := MakeApplicationReference(appID, now)

	sealedName, err := h.Crypto.SealField(ctx, actor.orgID, "applications", "applicant_name", appID, parsed.applicantName)
	if err != nil {
		return err
	}

	// Build intake map: preserve caller intake and attach legacyImport provenance
	// metadata when historical status or legacy certificate fields are supplied.
	var intakeMap map[string]any
	if row.Intake != nil {
		intakeMap = make(map[string]any, len(row.Intake)+1)
		for k, v := range row.Intake {
			intakeMap[k] = v
		}
	}
	if parsed.isHistorical {
		if intakeMap == nil {
			intakeMap = make(map[string]any, 1)
		}
		legacyMeta := map[string]any{
			"provenance":           LegacyProvenanceNote,
			"issuedBeforeBlakPath": true,
		}
		if parsed.canonicalHistorical != "" {
			legacyMeta["historicalStatus"] = parsed.canonicalHistorical
		}
		if parsed.legacyCertNumber != "" {
			legacyMeta["legacyCertificateNumber"] = parsed.legacyCertNumber
		}
		if parsed.legacyIssuedAt != nil {
			legacyMeta["legacyIssuedAt"] = parsed.legacyIssuedAt.UTC().Format(time.RFC3339)
		}
		if parsed.legacyIssuedBy != "" {
			legacyMeta["legacyIssuedBy"] = parsed.legacyIssuedBy
		}
		intakeMap["legacyImport"] = legacyMeta
	}

	var sealedIntake *string
	if intakeMap != nil {
		s, err := h.Crypto.SealJSON(ctx, actor.orgID, "applications", "intake", appID, intakeMap)
		if err != nil {
			return err
		}
		sealedIntake = &s
	}

	bidxKey, err := h.Crypto.BlindIndexKey(ctx, actor.orgID)
	if err != nil {
		return err
	}
	referenceBidx := crypto.BlindIndex(bidxKey, reference)
	applicantNameBidx := crypto.BlindIndex(bidxKey, parsed.applicantName)
	applicantNameTokenBidx := crypto.BlindIndexTokens(bidxKey, parsed.applicantName)
	crypto.ZeroBytes(bidxKey)

	var submittedAt, decidedAt, withdrawnAt, closedAt *time.Time
	var withdrawnReason *string
	switch parsed.appStatus {
	case StatusSubmitted, StatusIntakeReview, StatusAwaitingEvidence, StatusInReview, StatusReadyForCommittee, StatusInCommittee:
		t := effectiveAt
		submittedAt = &t
	case StatusDecided:
		t := effectiveAt
		submittedAt = &t
		decidedAt = &t
	case StatusWithdrawn:
		t := effectiveAt
		withdrawnAt = &t
		reason := LegacyProvenanceNote
		withdrawnReason = &reason
	case StatusClosed:
		t := effectiveAt
		closedAt = &t
	}

	tx, err := h.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx,
		`INSERT INTO applications (
			id, organisation_id, reference, external_reference,
			applicant_name, applicant_user_id, client_id, priority,
			intake, reference_bidx, applicant_name_bidx, applicant_name_token_bidx,
			created_by_user_id, status,
			submitted_at, decided_at, withdrawn_at, withdrawn_reason, closed_at
		) VALUES (
			$1, $2, $3, $4,
			$5, $6, $7, $8,
			$9::jsonb, $10, $11, $12,
			$13, $14,
			$15, $16, $17, $18, $19
		)`,
		appID, actor.orgID, reference, parsed.extRef,
		sealedName, applicantUserID, clientID, parsed.priority,
		sealedIntake, referenceBidx, applicantNameBidx, applicantNameTokenBidx,
		actor.userID, string(parsed.appStatus),
		submittedAt, decidedAt, withdrawnAt, withdrawnReason, closedAt,
	); err != nil {
		if isExternalRefUniqueViolation(err) {
			return db.NewAppError(409, "EXTERNAL_REFERENCE_CONFLICT", "An application with this external reference already exists.")
		}
		return err
	}

	historyID := db.NewUUIDv7()
	historyAction := "create"
	var historyNote *string
	if parsed.isHistorical {
		historyAction = "legacy_import"
		note := LegacyProvenanceNote
		historyNote = &note
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO application_status_history (
			id, organisation_id, application_id, from_status, to_status, action, actor_user_id, note
		) VALUES ($1, $2, $3, NULL, $4, $5, $6, $7)`,
		historyID, actor.orgID, appID, string(parsed.appStatus), historyAction, actor.userID, historyNote,
	); err != nil {
		return err
	}

	var decisionID string
	if parsed.decisionOutcome != "" {
		decisionID = db.NewUUIDv7()
		rationale := LegacyProvenanceNote
		if parsed.legacyIssuedBy != "" {
			rationale = rationale + " — issued by " + parsed.legacyIssuedBy
		}
		sealedRationale, err := h.Crypto.SealOptionalField(ctx, actor.orgID, "decisions", "rationale", decisionID, &rationale)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO decisions (
				id, organisation_id, application_id, proposed_by_user_id,
				proposed_outcome, rationale, status, final_outcome,
				finalised_by_user_id, finalised_at
			) VALUES ($1, $2, $3, $4, $5, $6, 'finalised', $7, NULL, $8)`,
			decisionID, actor.orgID, appID, actor.userID,
			parsed.decisionOutcome, sealedRationale, parsed.decisionOutcome,
			effectiveAt,
		); err != nil {
			return err
		}
	}

	if parsed.legacyCertNumber != "" {
		certID := db.NewUUIDv7()
		verificationCode, err := crypto.GenerateVerificationCode()
		if err != nil {
			return err
		}
		provPayload := map[string]any{
			"provenance":              LegacyProvenanceNote,
			"issuedBeforeBlakPath":    true,
			"legacyCertificateNumber": parsed.legacyCertNumber,
			"legacyIssuedAt":          effectiveAt.UTC().Format(time.RFC3339),
		}
		if parsed.legacyIssuedBy != "" {
			provPayload["legacyIssuedBy"] = parsed.legacyIssuedBy
		}
		provBytes, err := json.Marshal(provPayload)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO certificates (
				id, organisation_id, application_id, decision_id,
				reference, status, payload_version,
				signing_algorithm, signing_key_id,
				verification_code, signed_by_user_id, signed_at,
				legacy_provenance
			) VALUES (
				$1, $2, $3, $4,
				$5, 'signed', $6,
				$7, $8,
				$9, NULL, $10,
				$11::jsonb
			)`,
			certID, actor.orgID, appID, decisionID,
			parsed.legacyCertNumber, LegacyPayloadVersion,
			LegacySigningAlgorithm, LegacySigningKeyID,
			verificationCode, effectiveAt,
			string(provBytes),
		); err != nil {
			if isCertificateRefUniqueViolation(err) {
				return db.NewAppError(409, "LEGACY_CERTIFICATE_CONFLICT", "Legacy certificate number already exists.")
			}
			return err
		}

		certResID := certID
		orgIDCopy := actor.orgID
		if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
			Action:         "certificate.legacy_imported",
			ResourceType:   "certificate",
			ResourceID:     &certResID,
			Result:         audit.ResultSuccess,
			OrganisationID: &orgIDCopy,
			ActorUserID:    actor.userID,
			ActingRole:     actor.actingRole,
			CorrelationID:  actor.correlationID,
			After: &audit.MetaInput{
				Data: map[string]any{
					"reference":            parsed.legacyCertNumber,
					"issuedBeforeBlakPath": true,
				},
				Allow: []string{"reference", "issuedBeforeBlakPath"},
			},
		}); err != nil {
			return err
		}
	}

	resID := appID
	orgIDCopy := actor.orgID
	afterData := map[string]any{
		"reference": reference,
		"status":    string(parsed.appStatus),
		"priority":  parsed.priority,
		"clientId":  clientID,
	}
	afterAllow := []string{"reference", "status", "priority", "clientId"}
	if parsed.isHistorical {
		afterData["legacyImport"] = true
		afterAllow = append(afterAllow, "legacyImport")
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:         "application.created",
		ResourceType:   "application",
		ResourceID:     &resID,
		Result:         audit.ResultSuccess,
		OrganisationID: &orgIDCopy,
		ActorUserID:    actor.userID,
		ActingRole:     actor.actingRole,
		CorrelationID:  actor.correlationID,
		After: &audit.MetaInput{
			Data:  afterData,
			Allow: afterAllow,
		},
	}); err != nil {
		return err
	}

	return tx.Commit(ctx)
}

// RunApplicationImport validates up to 5,000 rows in dry-run mode or imports up
// to 100 rows synchronously. Staff-only: refuses applicant-only roles.
// Idempotent when rows supply externalReference.
func (h *Handler) RunApplicationImport(ctx context.Context, input ImportApplicationsInput) (*ImportResult, error) {
	tc, scope, err := h.requireStaffImporter(ctx)
	if err != nil {
		return nil, err
	}
	maxRows := MaxSyncImportRows
	if input.DryRun {
		maxRows = MaxImportRows
	}
	if len(input.Rows) < 1 || len(input.Rows) > maxRows {
		return nil, db.ErrInvalidRequest()
	}
	if !input.DryRun {
		if err := scope.AssertWritable(); err != nil {
			return nil, err
		}
	}

	extRefs, certRefs := collectBatchRefs(input.Rows)
	seenRefs, err := loadExistingExternalRefs(ctx, scope, scope.OrgID, extRefs)
	if err != nil {
		return nil, err
	}
	seenCertRefs, err := loadExistingCertificateRefs(ctx, scope, scope.OrgID, certRefs)
	if err != nil {
		return nil, err
	}

	failures := make([]ImportFailure, 0)
	created := 0
	skipped := 0
	actor := importActor{
		orgID:  scope.OrgID,
		userID: &tc.UserID,
	}

	for i, row := range input.Rows {
		parsed, err := validateImportRow(row)
		if err != nil {
			failures = append(failures, ImportFailure{
				Index: i,
				Error: clientSafeRowError(err),
			})
			continue
		}

		extRef := ""
		if parsed.extRef != nil {
			extRef = *parsed.extRef
		}

		if input.DryRun {
			if extRef != "" {
				if seenRefs[extRef] {
					skipped++
					continue
				}
				seenRefs[extRef] = true
			}
			if parsed.legacyCertNumber != "" {
				if seenCertRefs[parsed.legacyCertNumber] {
					failures = append(failures, ImportFailure{
						Index: i,
						Error: "Legacy certificate number already exists.",
					})
					continue
				}
				seenCertRefs[parsed.legacyCertNumber] = true
			}
			continue
		}

		if extRef != "" && seenRefs[extRef] {
			skipped++
			continue
		}

		if err := h.importSingleApplicationRow(ctx, actor, row, parsed); err != nil {
			if appErr, ok := db.AsAppError(err); ok && appErr.Code == "EXTERNAL_REFERENCE_CONFLICT" && extRef != "" {
				seenRefs[extRef] = true
				skipped++
				continue
			}
			failures = append(failures, ImportFailure{
				Index: i,
				Error: clientSafeRowError(err),
			})
			continue
		}
		created++
		if extRef != "" {
			seenRefs[extRef] = true
		}
		if parsed.legacyCertNumber != "" {
			seenCertRefs[parsed.legacyCertNumber] = true
		}
	}

	auditResult := audit.ResultSuccess
	if len(failures) > 0 {
		auditResult = audit.ResultFailure
	}
	auditReason := "import.committed"
	if input.DryRun {
		auditReason = "import.dry_run"
	}
	auditData := map[string]any{
		"created": created,
		"total":   len(input.Rows),
	}
	auditAllow := []string{"created", "total"}
	if len(extRefs) > 0 {
		auditData["skipped"] = skipped
		auditAllow = append(auditAllow, "skipped")
	}

	if _, err := audit.RecordAudit(ctx, h.Pool, audit.EventInput{
		Action:       "import.completed",
		ResourceType: "import",
		Result:       auditResult,
		Reason:       &auditReason,
		After:        &audit.MetaInput{Data: auditData, Allow: auditAllow},
	}); err != nil {
		return nil, err
	}

	return &ImportResult{
		DryRun:   input.DryRun,
		Total:    len(input.Rows),
		Created:  created,
		Skipped:  skipped,
		Failures: failures,
	}, nil
}

const importJobSelectCols = `
	id, organisation_id, created_by_user_id, status,
	total_rows, processed_rows, created_count, skipped_count, failed_count,
	error_summary_json, last_error, started_at, completed_at, created_at, updated_at
`

func scanImportJob(row pgx.Row) (*ImportJob, error) {
	var (
		j          ImportJob
		rawSummary []byte
	)
	if err := row.Scan(
		&j.ID, &j.OrganisationID, &j.CreatedByUserID, &j.Status,
		&j.Total, &j.Processed, &j.Created, &j.Skipped, &j.Failed,
		&rawSummary, &j.LastError, &j.StartedAt, &j.CompletedAt, &j.CreatedAt, &j.UpdatedAt,
	); err != nil {
		return nil, err
	}
	j.JobID = j.ID
	j.Async = true
	j.Failures = make([]ImportFailure, 0)
	if len(rawSummary) > 0 && string(rawSummary) != "null" {
		_ = json.Unmarshal(rawSummary, &j.Failures)
	}
	return &j, nil
}

func (h *Handler) enqueueImportJob(ctx context.Context, orgID, jobID, correlationID string) error {
	if correlationID == "" {
		correlationID = db.NewUUIDv7()
	}
	if impEnq, ok := h.Enqueuer.(ImportEnqueuer); ok && impEnq != nil {
		return impEnq.EnqueueApplicationImport(ctx, orgID, jobID, correlationID)
	}
	if h.Config == nil || strings.TrimSpace(h.Config.RedisURL) == "" {
		return nil
	}
	opt, err := asynq.ParseRedisURI(h.Config.RedisURL)
	if err != nil {
		return err
	}
	client := asynq.NewClient(opt)
	defer func() { _ = client.Close() }()

	// IDs-only payload invariant: never put row data or PII in Redis.
	raw, err := json.Marshal(struct {
		OrganisationID string `json:"organisationId"`
		CorrelationID  string `json:"correlationId"`
		ImportJobID    string `json:"importJobId"`
	}{
		OrganisationID: orgID,
		CorrelationID:  correlationID,
		ImportJobID:    jobID,
	})
	if err != nil {
		return err
	}
	task := asynq.NewTask(importTaskType, raw)
	_, err = client.EnqueueContext(ctx, task,
		asynq.Queue(importQueueName),
		asynq.MaxRetry(3),
		asynq.TaskID("import-"+jobID),
	)
	return err
}

// CreateImportJob validates upfront, seals staged rows under tenant crypto in
// `import_jobs`, and enqueues an IDs-only task onto the Asynq `import` queue.
func (h *Handler) CreateImportJob(ctx context.Context, rows []ImportApplicationRow) (*ImportJob, error) {
	tc, scope, err := h.requireStaffImporter(ctx)
	if err != nil {
		return nil, err
	}
	if len(rows) < 1 || len(rows) > MaxImportRows {
		return nil, db.ErrInvalidRequest()
	}
	if err := scope.AssertWritable(); err != nil {
		return nil, err
	}

	jobID := db.NewUUIDv7()
	sealedPayload, err := h.Crypto.SealJSON(ctx, scope.OrgID, "import_jobs", "sealed_payload", jobID, rows)
	if err != nil {
		return nil, err
	}

	now := h.now()
	emptySummary := "[]"

	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	job, err := scanImportJob(tx.QueryRow(ctx,
		`INSERT INTO import_jobs (
			id, organisation_id, created_by_user_id, status,
			total_rows, processed_rows, created_count, skipped_count, failed_count,
			error_summary_json, sealed_payload, created_at, updated_at
		) VALUES (
			$1, $2, $3, 'queued',
			$4, 0, 0, 0, 0,
			$5::jsonb, $6, $7, $7
		)
		RETURNING `+importJobSelectCols,
		jobID, scope.OrgID, tc.UserID,
		len(rows), emptySummary, sealedPayload, now,
	))
	if err != nil {
		return nil, err
	}

	reason := "import.queued"
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:       "import.queued",
		ResourceType: "import",
		ResourceID:   &jobID,
		Result:       audit.ResultSuccess,
		Reason:       &reason,
		After: &audit.MetaInput{
			Data:  map[string]any{"total": len(rows)},
			Allow: []string{"total"},
		},
	}); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	corrID := middleware.GetCorrelationID(ctx)
	if err := h.enqueueImportJob(ctx, scope.OrgID, jobID, corrID); err != nil {
		// Leave job queued/failed cleanly rather than returning a ghost success.
		errMsg := "Could not schedule background import."
		_, _ = h.Pool.Exec(ctx,
			`UPDATE import_jobs SET status = 'failed', last_error = $1, sealed_payload = NULL, completed_at = $2, updated_at = $2
			 WHERE organisation_id = $3 AND id = $4`,
			errMsg, h.now(), scope.OrgID, jobID,
		)
		return nil, err
	}

	return job, nil
}

// ListImportJobs returns recent import jobs for the authenticated staff tenant.
func (h *Handler) ListImportJobs(ctx context.Context) (*ImportJobListResult, error) {
	_, scope, err := h.requireStaffImporter(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := scope.Query(ctx,
		`SELECT `+importJobSelectCols+`
		 FROM import_jobs
		 WHERE organisation_id = $1
		 ORDER BY created_at DESC
		 LIMIT 50`,
		scope.OrgID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	jobs := make([]ImportJob, 0)
	for rows.Next() {
		j, err := scanImportJob(rows)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, *j)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return &ImportJobListResult{Jobs: jobs}, nil
}

// GetImportJob returns a single tenant-scoped import job by ID.
func (h *Handler) GetImportJob(ctx context.Context, jobID string) (*ImportJob, error) {
	_, scope, err := h.requireStaffImporter(ctx)
	if err != nil {
		return nil, err
	}
	if !db.IsUUID(jobID) {
		return nil, db.ErrForbidden()
	}
	job, err := scanImportJob(scope.QueryRow(ctx,
		`SELECT `+importJobSelectCols+`
		 FROM import_jobs
		 WHERE organisation_id = $1 AND id = $2
		 LIMIT 1`,
		scope.OrgID, jobID,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrForbidden()
	}
	if err != nil {
		return nil, err
	}
	return job, nil
}

// ProcessImportJob executes one background import_jobs row in 100-row chunks,
// updating progress after each chunk, maintaining idempotency on
// externalReference, and scrubbing sealed_payload upon completion.
func ProcessImportJob(
	ctx context.Context,
	pool *pgxpool.Pool,
	cryptoSvc *tenantcrypto.Service,
	orgID, jobID, correlationID string,
	nowFn func() time.Time,
) error {
	if pool == nil || cryptoSvc == nil {
		return errors.New("import job dependencies unavailable")
	}
	if !db.IsUUID(orgID) || !db.IsUUID(jobID) {
		return nil
	}
	if nowFn == nil {
		nowFn = time.Now
	}
	now := func() time.Time { return nowFn().UTC() }

	var (
		status        string
		createdBy     *string
		totalRows     int
		processedRows int
		createdCount  int
		skippedCount  int
		failedCount   int
		rawSummary    []byte
		sealedPayload *string
	)
	err := pool.QueryRow(ctx,
		`SELECT status, created_by_user_id, total_rows, processed_rows,
		        created_count, skipped_count, failed_count,
		        error_summary_json, sealed_payload
		 FROM import_jobs
		 WHERE organisation_id = $1 AND id = $2
		 LIMIT 1`,
		orgID, jobID,
	).Scan(
		&status, &createdBy, &totalRows, &processedRows,
		&createdCount, &skippedCount, &failedCount,
		&rawSummary, &sealedPayload,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if status == "completed" || status == "failed" {
		return nil
	}

	markFailed := func(msg string) error {
		ts := now()
		_, uErr := pool.Exec(ctx,
			`UPDATE import_jobs
			 SET status = 'failed', last_error = $1, sealed_payload = NULL,
			     completed_at = $2, updated_at = $2
			 WHERE organisation_id = $3 AND id = $4`,
			msg, ts, orgID, jobID,
		)
		return uErr
	}

	if sealedPayload == nil || *sealedPayload == "" {
		return markFailed("Staged import payload is missing.")
	}

	ts := now()
	if _, err := pool.Exec(ctx,
		`UPDATE import_jobs
		 SET status = 'processing', started_at = COALESCE(started_at, $1), updated_at = $1
		 WHERE organisation_id = $2 AND id = $3 AND status IN ('queued', 'processing')`,
		ts, orgID, jobID,
	); err != nil {
		return err
	}

	var rows []ImportApplicationRow
	if err := cryptoSvc.OpenJSON(ctx, orgID, "import_jobs", "sealed_payload", jobID, []byte(*sealedPayload), &rows); err != nil {
		if appErr, ok := db.AsAppError(err); ok && appErr.Code == "TENANT_KEY_UNAVAILABLE" {
			return err
		}
		return markFailed("Could not read staged import payload.")
	}

	failures := make([]ImportFailure, 0)
	if len(rawSummary) > 0 && string(rawSummary) != "null" {
		_ = json.Unmarshal(rawSummary, &failures)
	}

	h := &Handler{
		Pool:   pool,
		Crypto: cryptoSvc,
		Now:    nowFn,
	}
	workerRole := "worker"
	var corrPtr *string
	if correlationID != "" {
		c := correlationID
		corrPtr = &c
	}
	actor := importActor{
		orgID:         orgID,
		userID:        createdBy,
		actingRole:    &workerRole,
		correlationID: corrPtr,
	}

	startIdx := processedRows
	if startIdx < 0 {
		startIdx = 0
	}
	if startIdx > len(rows) {
		startIdx = len(rows)
	}

	for chunkStart := startIdx; chunkStart < len(rows); chunkStart += ImportChunkSize {
		chunkEnd := chunkStart + ImportChunkSize
		if chunkEnd > len(rows) {
			chunkEnd = len(rows)
		}
		chunk := rows[chunkStart:chunkEnd]

		extRefs, _ := collectBatchRefs(chunk)
		seenRefs, err := loadExistingExternalRefs(ctx, pool, orgID, extRefs)
		if err != nil {
			return err
		}

		for offset, row := range chunk {
			globalIdx := chunkStart + offset
			parsed, valErr := validateImportRow(row)
			if valErr != nil {
				failedCount++
				if len(failures) < maxStoredImportFailures {
					failures = append(failures, ImportFailure{
						Index: globalIdx,
						Error: clientSafeRowError(valErr),
					})
				}
				continue
			}

			extRef := ""
			if parsed.extRef != nil {
				extRef = *parsed.extRef
			}
			if extRef != "" && seenRefs[extRef] {
				skippedCount++
				continue
			}

			if err := h.importSingleApplicationRow(ctx, actor, row, parsed); err != nil {
				if appErr, ok := db.AsAppError(err); ok {
					if appErr.Code == "EXTERNAL_REFERENCE_CONFLICT" && extRef != "" {
						seenRefs[extRef] = true
						skippedCount++
						continue
					}
					if appErr.Code == "TENANT_KEY_UNAVAILABLE" {
						// Persist progress up to this point and retry later when key returns.
						return err
					}
				}
				failedCount++
				if len(failures) < maxStoredImportFailures {
					failures = append(failures, ImportFailure{
						Index: globalIdx,
						Error: clientSafeRowError(err),
					})
				}
				continue
			}
			createdCount++
			if extRef != "" {
				seenRefs[extRef] = true
			}
		}

		processedRows = chunkEnd
		summaryBytes, _ := json.Marshal(failures)
		if _, err := pool.Exec(ctx,
			`UPDATE import_jobs
			 SET processed_rows = $1,
			     created_count = $2,
			     skipped_count = $3,
			     failed_count = $4,
			     error_summary_json = $5::jsonb,
			     updated_at = $6
			 WHERE organisation_id = $7 AND id = $8`,
			processedRows, createdCount, skippedCount, failedCount,
			string(summaryBytes), now(), orgID, jobID,
		); err != nil {
			return err
		}
	}

	doneAt := now()
	summaryBytes, _ := json.Marshal(failures)
	if _, err := pool.Exec(ctx,
		`UPDATE import_jobs
		 SET status = 'completed',
		     total_rows = $1,
		     processed_rows = $2,
		     created_count = $3,
		     skipped_count = $4,
		     failed_count = $5,
		     error_summary_json = $6::jsonb,
		     sealed_payload = NULL,
		     completed_at = $7,
		     updated_at = $7
		 WHERE organisation_id = $8 AND id = $9`,
		len(rows), processedRows, createdCount, skippedCount, failedCount,
		string(summaryBytes), doneAt, orgID, jobID,
	); err != nil {
		return err
	}

	auditResult := audit.ResultSuccess
	if failedCount > 0 {
		auditResult = audit.ResultFailure
	}
	auditReason := "import.committed_async"
	orgIDCopy := orgID
	jobIDCopy := jobID
	_, err = audit.RecordAudit(ctx, pool, audit.EventInput{
		Action:         "import.completed",
		ResourceType:   "import",
		ResourceID:     &jobIDCopy,
		Result:         auditResult,
		Reason:         &auditReason,
		OrganisationID: &orgIDCopy,
		ActorUserID:    createdBy,
		ActingRole:     &workerRole,
		CorrelationID:  corrPtr,
		After: &audit.MetaInput{
			Data: map[string]any{
				"created": createdCount,
				"skipped": skippedCount,
				"failed":  failedCount,
				"total":   len(rows),
			},
			Allow: []string{"created", "skipped", "failed", "total"},
		},
	})
	return err
}

func decodeImportJSON(r *http.Request, dest any) error {
	if r == nil || r.Body == nil {
		return db.ErrInvalidRequest()
	}
	defer r.Body.Close()
	limited := io.LimitReader(r.Body, maxImportJSONBodyBytes+1)
	raw, err := io.ReadAll(limited)
	if err != nil {
		return db.ErrInvalidRequest()
	}
	if len(raw) == 0 || len(raw) > maxImportJSONBodyBytes {
		return db.ErrInvalidRequest()
	}
	if err := json.Unmarshal(raw, dest); err != nil {
		return db.ErrInvalidRequest()
	}
	return nil
}

func (h *Handler) handleImportApplications(w http.ResponseWriter, r *http.Request) {
	var input ImportApplicationsInput
	if err := decodeImportJSON(r, &input); err != nil {
		writeDomainError(w, r, err)
		return
	}
	if !input.DryRun && (input.Async || len(input.Rows) > MaxSyncImportRows) {
		job, err := h.CreateImportJob(r.Context(), input.Rows)
		if err != nil {
			writeDomainError(w, r, err)
			return
		}
		middleware.WriteJSON(w, http.StatusAccepted, job)
		return
	}
	res, err := h.RunApplicationImport(r.Context(), input)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusCreated, res)
}

func (h *Handler) handleCreateImportJob(w http.ResponseWriter, r *http.Request) {
	var input ImportApplicationsInput
	if err := decodeImportJSON(r, &input); err != nil {
		writeDomainError(w, r, err)
		return
	}
	job, err := h.CreateImportJob(r.Context(), input.Rows)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusAccepted, job)
}

func (h *Handler) handleListImportJobs(w http.ResponseWriter, r *http.Request) {
	res, err := h.ListImportJobs(r.Context())
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) handleGetImportJob(w http.ResponseWriter, r *http.Request) {
	jobID := chi.URLParam(r, "id")
	res, err := h.GetImportJob(r.Context(), jobID)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	middleware.WriteJSON(w, http.StatusOK, res)
}
