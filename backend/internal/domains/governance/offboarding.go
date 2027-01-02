package governance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/config"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
)

// PRODUCT INVARIANT: BlakPath NEVER determines, scores, ranks, predicts,
// infers, auto-approves, or auto-rejects Aboriginality. Tenant offboarding
// removes operational custody of records for a closed organisation and issues
// a non-PII destruction certificate; it never creates an identity judgement.

const (
	offboardingMinReasonRunes  = 5
	offboardingMaxReasonRunes  = 500
	offboardingS3DeleteLimit   = 1000
	offboardingMaxDeletePasses = 10
)

// OffboardingObjectPurger removes every stored object version and delete marker
// under a strictly validated tenant prefix (`{orgID}/`) in an S3 bucket.
type OffboardingObjectPurger interface {
	PurgePrefixVersions(ctx context.Context, bucket, prefix string) (int, error)
}

// s3PrefixAPI is the narrow AWS SDK v2 S3 surface required for prefix version
// purging. Satisfied by *s3.Client and mockable in unit tests.
type s3PrefixAPI interface {
	ListObjectVersions(ctx context.Context, params *s3.ListObjectVersionsInput, optFns ...func(*s3.Options)) (*s3.ListObjectVersionsOutput, error)
	DeleteObjects(ctx context.Context, params *s3.DeleteObjectsInput, optFns ...func(*s3.Options)) (*s3.DeleteObjectsOutput, error)
}

// S3PrefixPurger implements OffboardingObjectPurger against AWS S3 or a local
// S3-compatible endpoint (MinIO). It refuses any prefix that is not a single
// validated tenant UUID namespace (`<uuid>/`).
type S3PrefixPurger struct {
	api s3PrefixAPI
}

// NewS3PrefixPurger constructs an S3PrefixPurger from application config.
func NewS3PrefixPurger(ctx context.Context, cfg *config.Config) (*S3PrefixPurger, error) {
	if cfg == nil {
		return nil, errors.New("S3PrefixPurger requires non-nil config")
	}
	region := cfg.S3Region
	if region == "" {
		region = "ap-southeast-2"
	}

	var loadOpts []func(*awsconfig.LoadOptions) error
	loadOpts = append(loadOpts, awsconfig.WithRegion(region))
	if cfg.S3AccessKeyID != "" && cfg.S3SecretAccessKey != "" {
		loadOpts = append(loadOpts, awsconfig.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(cfg.S3AccessKeyID, cfg.S3SecretAccessKey, ""),
		))
	}

	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, loadOpts...)
	if err != nil {
		return nil, fmt.Errorf("load aws config for offboarding purger: %w", err)
	}

	client := s3.NewFromConfig(awsCfg, func(o *s3.Options) {
		if cfg.S3Endpoint != "" {
			o.BaseEndpoint = aws.String(cfg.S3Endpoint)
			o.UsePathStyle = true
		}
		if cfg.S3ForcePathStyle {
			o.UsePathStyle = true
		}
	})
	return &S3PrefixPurger{api: client}, nil
}

// NewS3PrefixPurgerFromS3Client wraps an existing AWS SDK v2 *s3.Client.
func NewS3PrefixPurgerFromS3Client(client *s3.Client) *S3PrefixPurger {
	return &S3PrefixPurger{api: client}
}

func newS3PrefixPurgerFromAPI(api s3PrefixAPI) *S3PrefixPurger {
	return &S3PrefixPurger{api: api}
}

// validateOffboardingPrefix enforces that prefix is strictly "<uuid>/" so a
// bucket-wide or cross-tenant purge can never occur.
func validateOffboardingPrefix(prefix string) error {
	if prefix == "" || !strings.HasSuffix(prefix, "/") {
		return errors.New("offboarding S3 prefix must be '<organisation_uuid>/'")
	}
	orgSegment := strings.TrimSuffix(prefix, "/")
	if strings.Contains(orgSegment, "/") || strings.Contains(orgSegment, "..") || !db.IsUUID(orgSegment) {
		return errors.New("offboarding S3 prefix must be a single valid organisation UUID followed by '/'")
	}
	return nil
}

// PurgePrefixVersions deletes every object version and delete marker whose key
// starts with prefix in bucket, returning the total number of versions/markers
// removed. Fails closed on malformed prefixes or partial delete errors.
func (p *S3PrefixPurger) PurgePrefixVersions(ctx context.Context, bucket, prefix string) (int, error) {
	if p == nil || p.api == nil {
		return 0, errors.New("offboarding S3 purger is not initialised")
	}
	if strings.TrimSpace(bucket) == "" {
		return 0, errors.New("offboarding S3 bucket is required")
	}
	if err := validateOffboardingPrefix(prefix); err != nil {
		return 0, err
	}

	totalDeleted := 0
	for pass := 0; pass < offboardingMaxDeletePasses; pass++ {
		objs, err := p.listPrefixObjects(ctx, bucket, prefix)
		if err != nil {
			return totalDeleted, err
		}
		if len(objs) == 0 {
			return totalDeleted, nil
		}

		for offset := 0; offset < len(objs); offset += offboardingS3DeleteLimit {
			end := offset + offboardingS3DeleteLimit
			if end > len(objs) {
				end = len(objs)
			}
			chunk := objs[offset:end]
			out, err := p.api.DeleteObjects(ctx, &s3.DeleteObjectsInput{
				Bucket: aws.String(bucket),
				Delete: &types.Delete{
					Objects: chunk,
					Quiet:   aws.Bool(false),
				},
			})
			if err != nil {
				return totalDeleted, fmt.Errorf("delete S3 object versions in bucket %s: %w", bucket, err)
			}
			if len(out.Errors) > 0 {
				code := aws.ToString(out.Errors[0].Code)
				if code == "" {
					code = "DeleteError"
				}
				return totalDeleted, fmt.Errorf("failed to delete %d S3 object version(s) in bucket %s (%s)", len(out.Errors), bucket, code)
			}
			totalDeleted += len(chunk)
		}
	}

	remaining, err := p.listPrefixObjects(ctx, bucket, prefix)
	if err != nil {
		return totalDeleted, err
	}
	if len(remaining) > 0 {
		return totalDeleted, fmt.Errorf("%d S3 object version(s) remain under tenant prefix in bucket %s", len(remaining), bucket)
	}
	return totalDeleted, nil
}

func (p *S3PrefixPurger) listPrefixObjects(ctx context.Context, bucket, prefix string) ([]types.ObjectIdentifier, error) {
	var objs []types.ObjectIdentifier
	var keyMarker, versionIDMarker *string

	for {
		out, err := p.api.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{
			Bucket:          aws.String(bucket),
			Prefix:          aws.String(prefix),
			KeyMarker:       keyMarker,
			VersionIdMarker: versionIDMarker,
		})
		if err != nil {
			return nil, fmt.Errorf("list S3 object versions in bucket %s: %w", bucket, err)
		}
		for _, v := range out.Versions {
			key := aws.ToString(v.Key)
			if !strings.HasPrefix(key, prefix) {
				continue
			}
			id := types.ObjectIdentifier{Key: aws.String(key)}
			if vid := aws.ToString(v.VersionId); vid != "" {
				id.VersionId = aws.String(vid)
			}
			objs = append(objs, id)
		}
		for _, dm := range out.DeleteMarkers {
			key := aws.ToString(dm.Key)
			if !strings.HasPrefix(key, prefix) {
				continue
			}
			id := types.ObjectIdentifier{Key: aws.String(key)}
			if vid := aws.ToString(dm.VersionId); vid != "" {
				id.VersionId = aws.String(vid)
			}
			objs = append(objs, id)
		}
		if !aws.ToBool(out.IsTruncated) || out.NextKeyMarker == nil {
			break
		}
		keyMarker = out.NextKeyMarker
		versionIDMarker = out.NextVersionIdMarker
	}
	return objs, nil
}

// OffboardingResult contains strictly non-PII counts and custody references
// produced by ExecuteTenantOffboarding.
type OffboardingResult struct {
	OrganisationID            string           `json:"organisationId"`
	DestructionCertificateID  string           `json:"destructionCertificateId"`
	PurgedS3EvidenceObjects   int              `json:"purgedS3EvidenceObjects"`
	PurgedS3QuarantineObjects int              `json:"purgedS3QuarantineObjects"`
	PurgedTableCounts         map[string]int64 `json:"purgedTableCounts"`
	PreservedAuditEvents      int64            `json:"preservedAuditEvents"`
	PreservedConsentRecords   int64            `json:"preservedConsentRecords"`
	KMSKeyARN                 string           `json:"kmsKeyArn"`
	KeyVersion                int              `json:"keyVersion"`
	CompletedAt               time.Time        `json:"completedAt"`
}

// destructionCertificatePayload is the strictly non-PII JSONB document stored
// in destruction_certificates.certificate.
type destructionCertificatePayload struct {
	SchemaVersion             int              `json:"schemaVersion"`
	OrganisationID            string           `json:"organisationId"`
	Reason                    string           `json:"reason"`
	PurgedS3EvidenceObjects   int              `json:"purgedS3EvidenceObjects"`
	PurgedS3QuarantineObjects int              `json:"purgedS3QuarantineObjects"`
	PurgedTables              []string         `json:"purgedTables"`
	PurgedTableCounts         map[string]int64 `json:"purgedTableCounts"`
	TotalPurgedRows           int64            `json:"totalPurgedRows"`
	PreservedAuditEvents      int64            `json:"preservedAuditEvents"`
	PreservedConsentRecords   int64            `json:"preservedConsentRecords"`
	PreservedLedgers          []string         `json:"preservedLedgers"`
	CompletedAt               string           `json:"completedAt"`
}

type offboardingAuditMeta struct {
	actingRole    *string
	sessionID     *string
	correlationID *string
	requestID     *string
	ipAddress     *string
	userAgent     *string
}

// offboardingDeleteOrder enumerates every operational tenant-scoped table in
// foreign-key-safe deletion order. Append-only statutory ledgers
// (`audit_events`, `audit_integrity_checkpoints`, `consent_records`),
// `destruction_certificates`, `organisation_keys` (key custody metadata), and
// `organisations` (kept in `closed` status) are intentionally excluded.
var offboardingDeleteOrder = []string{
	"outlook_calendar_sync_runs",
	"outlook_calendar_sync_items",
	"outlook_calendar_oauth_states",
	"outlook_calendar_connections",
	"calendar_event_reminders",
	"calendar_event_attendees",
	"calendar_events",
	"webhook_deliveries",
	"webhook_endpoints",
	"api_keys",
	"scim_credentials",
	"organisation_sso_providers",
	"export_requests",
	"import_jobs",
	"notifications",
	"tasks",
	"correspondence_items",
	"correspondence_messages",
	"correspondence_templates",
	"certificates",
	"certificate_templates",
	"decision_votes",
	"decisions",
	"conflict_declarations",
	"meeting_attendance",
	"meeting_agenda_items",
	"meetings",
	"review_comments",
	"reviews",
	"form_responses",
	"evidence",
	"evidence_requests",
	"form_invitations",
	"forms",
	"family_links",
	"application_notes",
	"application_status_history",
	"application_assignments",
	"rights_requests",
	"applications",
	"representative_authorisations",
	"clients",
	"team_memberships",
	"group_memberships",
	"groups",
	"membership_invitations",
	"teams",
	"disposal_authority_signoffs",
	"destruction_register",
	"retention_policies",
	"legal_holds",
	"user_dashboard_layouts",
	"encryption_backfill_runs",
	"organisation_domains",
	"organisation_settings",
	"organisation_key_rewraps",
	"tenant_encrypted_fields",
	"break_glass_requests",
	"feature_flags",
	"ai_governance_approvals",
	"memberships",
	"roles",
}

// ExecuteTenantOffboarding performs the fail-closed tenant offboarding purge
// and destruction-certificate ceremony for a closed organisation:
//
//  1. Validates orgID (UUID) and reason (5..500 characters).
//  2. Refuses with 409 (ORG_NOT_CLOSED) unless organisations.status == 'closed'.
//  3. Refuses with 409 (OFFBOARDING_BLOCKED_LEGAL_HOLD) if any active
//     legal_holds row (released_at IS NULL) exists for the organisation.
//  4. Loads current organisation_keys custody metadata (or "none"/0).
//  5. Purges all S3 object versions under strictly validated prefix
//     `{orgID}/` in both evidenceBucket and quarantineBucket (failing fast
//     before mutating the database).
//  6. Inside a tenant-scoped transaction (`db.ScopeFor`), re-checks preconditions
//     under advisory locks, deletes operational tenant rows in FK-safe order
//     while preserving append-only `audit_events`, `audit_integrity_checkpoints`,
//     `consent_records`, and `destruction_certificates`, inserts a non-PII
//     `destruction_certificates` row, and appends a platform-chain
//     `organisation.offboarded` audit event.
func ExecuteTenantOffboarding(
	ctx context.Context,
	pool *pgxpool.Pool,
	purger OffboardingObjectPurger,
	evidenceBucket string,
	quarantineBucket string,
	orgID string,
	actorUserID string,
	reason string,
) (*OffboardingResult, error) {
	return executeTenantOffboarding(ctx, pool, purger, evidenceBucket, quarantineBucket, orgID, actorUserID, reason, nil)
}

func executeTenantOffboarding(
	ctx context.Context,
	pool *pgxpool.Pool,
	purger OffboardingObjectPurger,
	evidenceBucket string,
	quarantineBucket string,
	orgID string,
	actorUserID string,
	reason string,
	auditMeta *offboardingAuditMeta,
) (*OffboardingResult, error) {
	if pool == nil {
		return nil, errors.New("ExecuteTenantOffboarding requires a non-nil database pool")
	}
	if !db.IsUUID(orgID) {
		return nil, db.ErrValidation()
	}
	if actorUserID != "" && !db.IsUUID(actorUserID) {
		return nil, db.ErrValidation()
	}
	trimmedReason := strings.TrimSpace(reason)
	reasonLen := utf8.RuneCountInString(trimmedReason)
	if reasonLen < offboardingMinReasonRunes || reasonLen > offboardingMaxReasonRunes {
		return nil, db.NewAppError(400, "VALIDATION_ERROR", "Offboarding reason must be between 5 and 500 characters.")
	}

	// Precondition 1: organisation must exist and already be in `closed` status.
	var status string
	err := pool.QueryRow(ctx, `SELECT status FROM organisations WHERE id = $1 LIMIT 1`, orgID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrNotFound()
	}
	if err != nil {
		return nil, err
	}
	if status != "closed" {
		return nil, db.NewAppError(409, "ORG_NOT_CLOSED", "Organisation must be in closed status before offboarding purge can run.")
	}

	// Precondition 2: zero active legal holds (RLS-scoped query).
	scope := db.ScopeFor(pool, orgID)
	var activeHolds int64
	if err := scope.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM legal_holds
		WHERE organisation_id = $1 AND released_at IS NULL
	`, orgID).Scan(&activeHolds); err != nil {
		return nil, err
	}
	if activeHolds > 0 {
		return nil, db.NewAppError(409, "OFFBOARDING_BLOCKED_LEGAL_HOLD", "Offboarding is blocked while active legal holds exist for this organisation.")
	}

	// Load current tenant CMK custody reference (fallback to "none"/0 if none).
	kmsKeyARN := "none"
	keyVersion := 0
	err = scope.QueryRow(ctx, `
		SELECT kms_key_arn, key_version
		FROM organisation_keys
		WHERE organisation_id = $1
		LIMIT 1
	`, orgID).Scan(&kmsKeyARN, &keyVersion)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}

	// Step 5: Purge S3 object versions under strictly validated `{orgID}/`
	// prefix in BOTH evidence and quarantine buckets BEFORE mutating the DB.
	prefix := orgID + "/"
	if err := validateOffboardingPrefix(prefix); err != nil {
		return nil, err
	}

	var purgedEvidence, purgedQuarantine int
	if purger != nil {
		if b := strings.TrimSpace(evidenceBucket); b != "" {
			n, err := purger.PurgePrefixVersions(ctx, b, prefix)
			if err != nil {
				return nil, fmt.Errorf("purge evidence bucket: %w", err)
			}
			purgedEvidence = n
		}
		if b := strings.TrimSpace(quarantineBucket); b != "" {
			n, err := purger.PurgePrefixVersions(ctx, b, prefix)
			if err != nil {
				return nil, fmt.Errorf("purge quarantine bucket: %w", err)
			}
			purgedQuarantine = n
		}
	}

	// Step 6: Tenant-scoped DB purge, destruction certificate, and platform audit.
	tx, err := scope.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Serialise against concurrent offboarding or retention sweeps for this org.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "tenant-offboarding:"+orgID); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "retention-disposal:"+orgID); err != nil {
		return nil, err
	}

	// Re-verify preconditions inside the locked transaction to eliminate TOCTOU races.
	var lockedStatus string
	err = tx.QueryRow(ctx, `SELECT status FROM organisations WHERE id = $1 FOR UPDATE`, orgID).Scan(&lockedStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, db.ErrNotFound()
	}
	if err != nil {
		return nil, err
	}
	if lockedStatus != "closed" {
		return nil, db.NewAppError(409, "ORG_NOT_CLOSED", "Organisation must be in closed status before offboarding purge can run.")
	}

	var lockedHolds int64
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM legal_holds
		WHERE organisation_id = $1 AND released_at IS NULL
	`, orgID).Scan(&lockedHolds); err != nil {
		return nil, err
	}
	if lockedHolds > 0 {
		return nil, db.NewAppError(409, "OFFBOARDING_BLOCKED_LEGAL_HOLD", "Offboarding is blocked while active legal holds exist for this organisation.")
	}

	// Count preserved append-only statutory ledgers (NEVER deleted).
	var preservedAuditEvents int64
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM audit_events WHERE organisation_id = $1`, orgID).Scan(&preservedAuditEvents); err != nil {
		return nil, err
	}
	var preservedConsentRecords int64
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM consent_records WHERE organisation_id = $1`, orgID).Scan(&preservedConsentRecords); err != nil {
		return nil, err
	}

	// Purge tenant operational rows in FK-safe order.
	purgedCounts := make(map[string]int64, len(offboardingDeleteOrder))
	var totalPurgedRows int64
	for _, table := range offboardingDeleteOrder {
		var rowsDeleted int64
		if table == "clients" {
			// consent_records.client_id references clients(id) ON DELETE CASCADE,
			// while the append-only trigger (0060/0061) rejects DELETE on
			// consent_records while the organisation row exists. Delete all
			// unreferenced clients and scrub PII from any client stub pinned by
			// a preserved consent_records row.
			tag, err := tx.Exec(ctx, `
				DELETE FROM clients
				WHERE organisation_id = $1
				  AND NOT EXISTS (
				      SELECT 1 FROM consent_records cr
				      WHERE cr.organisation_id = $1 AND cr.client_id = clients.id
				  )
			`, orgID)
			if err != nil {
				return nil, fmt.Errorf("purge table %s: %w", table, err)
			}
			rowsDeleted = tag.RowsAffected()

			if _, err := tx.Exec(ctx, `
				UPDATE clients
				SET display_name = '[offboarded]',
				    contact_email = NULL,
				    contact_phone = NULL,
				    linked_user_id = NULL,
				    assigned_team_id = NULL,
				    notes = NULL,
				    deleted_at = COALESCE(deleted_at, now()),
				    updated_at = now()
				WHERE organisation_id = $1
			`, orgID); err != nil {
				return nil, fmt.Errorf("scrub consent-pinned %s: %w", table, err)
			}
		} else {
			// Table identifier comes exclusively from compile-time constant offboardingDeleteOrder.
			tag, err := tx.Exec(ctx, `DELETE FROM `+table+` WHERE organisation_id = $1`, orgID)
			if err != nil {
				return nil, fmt.Errorf("purge table %s: %w", table, err)
			}
			rowsDeleted = tag.RowsAffected()
		}
		purgedCounts[table] = rowsDeleted
		totalPurgedRows += rowsDeleted
	}

	completedAt := time.Now().UTC()
	certID := db.NewUUIDv7()
	tablesCopy := make([]string, len(offboardingDeleteOrder))
	copy(tablesCopy, offboardingDeleteOrder)

	certPayload := destructionCertificatePayload{
		SchemaVersion:             1,
		OrganisationID:            orgID,
		Reason:                    trimmedReason,
		PurgedS3EvidenceObjects:   purgedEvidence,
		PurgedS3QuarantineObjects: purgedQuarantine,
		PurgedTables:              tablesCopy,
		PurgedTableCounts:         purgedCounts,
		TotalPurgedRows:           totalPurgedRows,
		PreservedAuditEvents:      preservedAuditEvents,
		PreservedConsentRecords:   preservedConsentRecords,
		PreservedLedgers: []string{
			"audit_events",
			"audit_integrity_checkpoints",
			"consent_records",
			"destruction_certificates",
		},
		CompletedAt: completedAt.Format(time.RFC3339),
	}
	certJSON, err := json.Marshal(certPayload)
	if err != nil {
		return nil, fmt.Errorf("marshal destruction certificate: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO destruction_certificates (
			id, organisation_id, kms_key_arn, key_version, certificate, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5::jsonb, $6, $6)
	`, certID, orgID, kmsKeyARN, keyVersion, string(certJSON), completedAt); err != nil {
		return nil, fmt.Errorf("insert destruction certificate: %w", err)
	}

	auditReason := "organisation.offboarded"
	evInput := audit.EventInput{
		Action:        "organisation.offboarded",
		ResourceType:  "organisation",
		ResourceID:    &orgID,
		Result:        audit.ResultSuccess,
		Reason:        &auditReason,
		PlatformEvent: true,
		After: &audit.MetaInput{
			Data: map[string]any{
				"destructionCertificateId":  certID,
				"purgedS3EvidenceObjects":   purgedEvidence,
				"purgedS3QuarantineObjects": purgedQuarantine,
				"totalPurgedRows":           totalPurgedRows,
				"purgedTableCount":          len(offboardingDeleteOrder),
				"preservedAuditEvents":      preservedAuditEvents,
				"preservedConsentRecords":   preservedConsentRecords,
				"keyVersion":                keyVersion,
				"completedAt":               completedAt.Format(time.RFC3339),
			},
			Allow: []string{
				"destructionCertificateId",
				"purgedS3EvidenceObjects",
				"purgedS3QuarantineObjects",
				"totalPurgedRows",
				"purgedTableCount",
				"preservedAuditEvents",
				"preservedConsentRecords",
				"keyVersion",
				"completedAt",
			},
		},
	}
	if actorUserID != "" {
		uid := actorUserID
		evInput.ActorUserID = &uid
	}
	if auditMeta != nil {
		evInput.ActingRole = auditMeta.actingRole
		evInput.SessionID = auditMeta.sessionID
		evInput.CorrelationID = auditMeta.correlationID
		evInput.RequestID = auditMeta.requestID
		evInput.IPAddress = auditMeta.ipAddress
		evInput.UserAgent = auditMeta.userAgent
	}

	if _, err := audit.RecordAudit(ctx, tx, evInput); err != nil {
		return nil, fmt.Errorf("record offboarding audit event: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return &OffboardingResult{
		OrganisationID:            orgID,
		DestructionCertificateID:  certID,
		PurgedS3EvidenceObjects:   purgedEvidence,
		PurgedS3QuarantineObjects: purgedQuarantine,
		PurgedTableCounts:         purgedCounts,
		PreservedAuditEvents:      preservedAuditEvents,
		PreservedConsentRecords:   preservedConsentRecords,
		KMSKeyARN:                 kmsKeyARN,
		KeyVersion:                keyVersion,
		CompletedAt:               completedAt,
	}, nil
}
