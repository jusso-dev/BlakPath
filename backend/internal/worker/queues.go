// Package worker implements BlakPath's Asynq background job enqueuer,
// pre-processor security gates, queue handlers, and periodic scheduler.
//
// PRODUCT INVARIANT: Nothing in this worker ever scores, ranks, predicts,
// infers, auto-approves, or auto-rejects Aboriginality.
package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/hibiken/asynq"

	"github.com/jusso-dev/BlakPath/backend/internal/db"
)

// All 15 BlakPath Asynq queues (14 operational queues + DLQ tracking queue).
const (
	QueueMalwareScan        = "malware-scan"
	QueueEmail              = "email"
	QueueNotification       = "notification"
	QueueAuditVerify        = "audit-verify"
	QueueRetention          = "retention"
	QueueExport             = "export"
	QueueImport             = "import"
	QueueWebhook            = "webhook"
	QueueReminder           = "reminder"
	QueueOutlookSync        = "outlook-sync"
	QueueEncryptionBackfill = "encryption-backfill"
	QueueKeyHealth          = "key-health"
	QueueKeyRewrap          = "key-rewrap"
	QueueAuthEmail          = "auth-email"
	QueueMalwareScanDLQ     = "malware-scan-dlq"
)

// AllQueues lists all 15 registered queues in stable priority order.
var AllQueues = []string{
	QueueAuthEmail,
	QueueEmail,
	QueueNotification,
	QueueMalwareScan,
	QueueWebhook,
	QueueExport,
	QueueImport,
	QueueReminder,
	QueueOutlookSync,
	QueueKeyHealth,
	QueueKeyRewrap,
	QueueAuditVerify,
	QueueRetention,
	QueueEncryptionBackfill,
	QueueMalwareScanDLQ,
}

// DefaultQueueWeights returns the Asynq queue priority map covering all 15 queues.
func DefaultQueueWeights() map[string]int {
	return map[string]int{
		QueueAuthEmail:          6,
		QueueEmail:              5,
		QueueNotification:       4,
		QueueMalwareScan:        5,
		QueueWebhook:            4,
		QueueExport:             3,
		QueueImport:             3,
		QueueReminder:           3,
		QueueOutlookSync:        3,
		QueueKeyHealth:          5,
		QueueKeyRewrap:          2,
		QueueAuditVerify:        3,
		QueueRetention:          2,
		QueueEncryptionBackfill: 1,
		QueueMalwareScanDLQ:     2,
	}
}

// Task type identifiers routed through the Asynq ServeMux.
const (
	TaskMalwareScan           = "malware-scan:scan"
	TaskMalwareScanSweep      = "malware-scan:sweep"
	TaskMalwareScanDLQ        = "malware-scan-dlq:record"
	TaskEmailDeliver          = "email:deliver"
	TaskEmailInvitation       = "email:invitation"
	TaskEmailLetter           = "email:letter"
	TaskNotificationSend      = "notification:send"
	TaskAuditVerify           = "audit-verify:verify"
	TaskRetentionSweep        = "retention:sweep"
	TaskExportGenerate        = "export:generate"
	TaskExportSweep           = "export:sweep"
	TaskImportApplications    = "import:applications"
	TaskWebhookDeliver        = "webhook:deliver"
	TaskWebhookSweep          = "webhook:sweep"
	TaskReminderSweep         = "reminder:sweep"
	TaskOutlookSyncSweep      = "outlook-sync:sweep"
	TaskOutlookSyncConnection = "outlook-sync:connection"
	TaskOutlookSyncPush       = "outlook-sync:push"
	TaskEncryptionBackfill    = "encryption-backfill:batch"
	TaskKeyHealthCheck        = "key-health:check"
	TaskKeyRewrap             = "key-rewrap:run"
	TaskAuthEmailReset        = "auth-email:password-reset"
)

// PlatformChainID is the sentinel organisationId for platform-level audit-verify jobs.
const PlatformChainID = "platform"

// DefaultShutdownGrace is the 25-second graceful drain window on SIGTERM/SIGINT.
const DefaultShutdownGrace = 25 * time.Second

// TaskQueue maps every registered task type to its owning queue name.
var TaskQueue = map[string]string{
	TaskMalwareScan:           QueueMalwareScan,
	TaskMalwareScanSweep:      QueueMalwareScan,
	TaskMalwareScanDLQ:        QueueMalwareScanDLQ,
	TaskEmailDeliver:          QueueEmail,
	TaskEmailInvitation:       QueueEmail,
	TaskEmailLetter:           QueueEmail,
	TaskNotificationSend:      QueueNotification,
	TaskAuditVerify:           QueueAuditVerify,
	TaskRetentionSweep:        QueueRetention,
	TaskExportGenerate:        QueueExport,
	TaskExportSweep:           QueueExport,
	TaskImportApplications:    QueueImport,
	TaskWebhookDeliver:        QueueWebhook,
	TaskWebhookSweep:          QueueWebhook,
	TaskReminderSweep:         QueueReminder,
	TaskOutlookSyncSweep:      QueueOutlookSync,
	TaskOutlookSyncConnection: QueueOutlookSync,
	TaskOutlookSyncPush:       QueueOutlookSync,
	TaskEncryptionBackfill:    QueueEncryptionBackfill,
	TaskKeyHealthCheck:        QueueKeyHealth,
	TaskKeyRewrap:             QueueKeyRewrap,
	TaskAuthEmailReset:        QueueAuthEmail,
}

// ParseRedisOpt parses a REDIS_URL into an asynq.RedisConnOpt.
func ParseRedisOpt(redisURL string) (asynq.RedisConnOpt, error) {
	if redisURL == "" {
		return nil, errors.New("worker: REDIS_URL is required")
	}
	return asynq.ParseRedisURI(redisURL)
}

// TenantPayload is the base IDs-only payload shared by tenant-scoped jobs.
type TenantPayload struct {
	OrganisationID string `json:"organisationId"`
	CorrelationID  string `json:"correlationId"`
}

// MalwareScanPayload identifies an evidence row to scan in quarantine.
type MalwareScanPayload struct {
	OrganisationID string `json:"organisationId"`
	CorrelationID  string `json:"correlationId"`
	EvidenceID     string `json:"evidenceId"`
}

// MalwareScanDLQPayload records an exhausted malware scan for operator alert tracking.
type MalwareScanDLQPayload struct {
	OrganisationID string `json:"organisationId"`
	CorrelationID  string `json:"correlationId"`
	EvidenceID     string `json:"evidenceId"`
}

// EmailPayload identifies a sealed correspondence_messages row by ID only.
type EmailPayload struct {
	OrganisationID  string `json:"organisationId"`
	CorrelationID   string `json:"correlationId"`
	MessageID       string `json:"messageId,omitempty"`
	LetterMessageID string `json:"letterMessageId,omitempty"`
	InvitationID    string `json:"invitationId,omitempty"`
	Kind            string `json:"kind,omitempty"` // "membership" | "form"
}

// NotificationPayload identifies an in-app notification row to email.
type NotificationPayload struct {
	OrganisationID string `json:"organisationId"`
	CorrelationID  string `json:"correlationId"`
	NotificationID string `json:"notificationId"`
}

// AuditVerifyPayload triggers chain verification for one tenant or the platform chain.
type AuditVerifyPayload struct {
	OrganisationID string `json:"organisationId"`
	CorrelationID  string `json:"correlationId"`
	PlatformChain  bool   `json:"platformChain,omitempty"`
}

// ExportPayload triggers CSV export generation for one export_requests row.
type ExportPayload struct {
	OrganisationID  string `json:"organisationId"`
	CorrelationID   string `json:"correlationId"`
	ExportRequestID string `json:"exportRequestId"`
}

// ImportApplicationsPayload identifies one tenant import_jobs row by ID only.
type ImportApplicationsPayload struct {
	OrganisationID string `json:"organisationId"`
	CorrelationID  string `json:"correlationId"`
	ImportJobID    string `json:"importJobId"`
}

// WebhookPayload triggers signed HTTPS delivery for one webhook_deliveries row.
type WebhookPayload struct {
	OrganisationID string `json:"organisationId"`
	CorrelationID  string `json:"correlationId"`
	DeliveryID     string `json:"deliveryId"`
}

// EncryptionBackfillPayload advances one batch of tenant plaintext sealing.
type EncryptionBackfillPayload struct {
	OrganisationID string `json:"organisationId"`
	CorrelationID  string `json:"correlationId"`
	Cursor         string `json:"cursor,omitempty"`
}

// KeyRewrapPayload drives a resumable CMK replacement job.
type KeyRewrapPayload struct {
	OrganisationID string `json:"organisationId"`
	CorrelationID  string `json:"correlationId"`
	RewrapID       string `json:"rewrapId"`
}

// OutlookSyncConnectionPayload identifies one Outlook Calendar connection to sync (IDs-only).
type OutlookSyncConnectionPayload struct {
	OrganisationID string `json:"organisationId"`
	CorrelationID  string `json:"correlationId"`
	ConnectionID   string `json:"connectionId"`
	SyncMode       string `json:"syncMode,omitempty"` // "delta" | "full" | "webhook"
}

// OutlookSyncPushPayload identifies one local calendar event or committee meeting
// to push to active Outlook connections in the organisation (IDs-only).
type OutlookSyncPushPayload struct {
	OrganisationID string `json:"organisationId"`
	CorrelationID  string `json:"correlationId"`
	EntityType     string `json:"entityType"` // "calendar_event" | "meeting"
	EntityID       string `json:"entityId"`
	SyncMode       string `json:"syncMode,omitempty"` // "upsert" | "delete"
}

// AuthEmailPayload delivers a password-reset email (non-tenant auth-email queue).
type AuthEmailPayload struct {
	Kind string `json:"kind"` // "password-reset"
	To   string `json:"to"`
	Name string `json:"name"`
	URL  string `json:"url"`
}

type taskClient interface {
	EnqueueContext(ctx context.Context, task *asynq.Task, opts ...asynq.Option) (*asynq.TaskInfo, error)
	Close() error
}

// Enqueuer validates payloads against the IDs-only invariant and enqueues tasks
// onto Asynq Redis queues.
type Enqueuer struct {
	client taskClient
}

// NewEnqueuer opens an Asynq client connected to redisURL.
func NewEnqueuer(redisURL string) (*Enqueuer, error) {
	opt, err := ParseRedisOpt(redisURL)
	if err != nil {
		return nil, err
	}
	return &Enqueuer{client: asynq.NewClient(opt)}, nil
}

// NewEnqueuerWithClient wraps a custom Asynq client (used by tests).
func NewEnqueuerWithClient(client taskClient) *Enqueuer {
	return &Enqueuer{client: client}
}

// Close releases the underlying Redis client connection.
func (e *Enqueuer) Close() error {
	if e == nil || e.client == nil {
		return nil
	}
	return e.client.Close()
}

// EnqueueTenantTask validates payload as IDs-only before sending taskType to queue.
func (e *Enqueuer) EnqueueTenantTask(ctx context.Context, queue, taskType string, payload any, opts ...asynq.Option) (*asynq.TaskInfo, error) {
	if e == nil || e.client == nil {
		return nil, errors.New("worker: enqueuer client is not configured")
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal task payload: %w", err)
	}
	if err := ValidateTenantPayload(queue, raw); err != nil {
		return nil, err
	}
	allOpts := append([]asynq.Option{asynq.Queue(queue)}, opts...)
	task := asynq.NewTask(taskType, raw)
	return e.client.EnqueueContext(ctx, task, allOpts...)
}

// EnqueueMalwareScan enqueues an evidence malware scan job (up to 24 retries).
func (e *Enqueuer) EnqueueMalwareScan(ctx context.Context, orgID, evidenceID, correlationID string) error {
	if correlationID == "" {
		correlationID = db.NewUUIDv7()
	}
	_, err := e.EnqueueTenantTask(ctx, QueueMalwareScan, TaskMalwareScan, MalwareScanPayload{
		OrganisationID: orgID,
		CorrelationID:  correlationID,
		EvidenceID:     evidenceID,
	}, asynq.MaxRetry(24), asynq.TaskID("scan-"+evidenceID))
	return err
}

// EnqueueMalwareScanDLQ records a dead-lettered malware scan onto malware-scan-dlq.
func (e *Enqueuer) EnqueueMalwareScanDLQ(ctx context.Context, orgID, evidenceID, correlationID string) error {
	if correlationID == "" {
		correlationID = db.NewUUIDv7()
	}
	_, err := e.EnqueueTenantTask(ctx, QueueMalwareScanDLQ, TaskMalwareScanDLQ, MalwareScanDLQPayload{
		OrganisationID: orgID,
		CorrelationID:  correlationID,
		EvidenceID:     evidenceID,
	}, asynq.MaxRetry(3))
	return err
}

// EnqueueWebhookDelivery implements integrations.WebhookEnqueuer.
func (e *Enqueuer) EnqueueWebhookDelivery(ctx context.Context, orgID, deliveryID, correlationID string) error {
	if correlationID == "" {
		correlationID = db.NewUUIDv7()
	}
	_, err := e.EnqueueTenantTask(ctx, QueueWebhook, TaskWebhookDeliver, WebhookPayload{
		OrganisationID: orgID,
		CorrelationID:  correlationID,
		DeliveryID:     deliveryID,
	}, asynq.MaxRetry(8), asynq.TaskID("webhook-"+deliveryID))
	return err
}

// EnqueueNotificationEmail enqueues a generic notification email job.
func (e *Enqueuer) EnqueueNotificationEmail(ctx context.Context, orgID, notificationID, correlationID string) error {
	if correlationID == "" {
		correlationID = db.NewUUIDv7()
	}
	_, err := e.EnqueueTenantTask(ctx, QueueNotification, TaskNotificationSend, NotificationPayload{
		OrganisationID: orgID,
		CorrelationID:  correlationID,
		NotificationID: notificationID,
	}, asynq.MaxRetry(5), asynq.TaskID("notif-"+notificationID))
	return err
}

// EnqueueLetterEmail enqueues a sealed correspondence letter delivery job.
func (e *Enqueuer) EnqueueLetterEmail(ctx context.Context, orgID, letterMessageID, correlationID string) error {
	if correlationID == "" {
		correlationID = db.NewUUIDv7()
	}
	_, err := e.EnqueueTenantTask(ctx, QueueEmail, TaskEmailLetter, EmailPayload{
		OrganisationID:  orgID,
		CorrelationID:   correlationID,
		LetterMessageID: letterMessageID,
	}, asynq.MaxRetry(5))
	return err
}

// EnqueueInvitationEmail enqueues a membership or form invitation delivery job.
func (e *Enqueuer) EnqueueInvitationEmail(ctx context.Context, orgID, kind, invitationID, correlationID string) error {
	if correlationID == "" {
		correlationID = db.NewUUIDv7()
	}
	_, err := e.EnqueueTenantTask(ctx, QueueEmail, TaskEmailInvitation, EmailPayload{
		OrganisationID: orgID,
		CorrelationID:  correlationID,
		InvitationID:   invitationID,
		Kind:           kind,
	}, asynq.MaxRetry(5))
	return err
}

// EnqueueExportGenerate enqueues a CSV export generation job.
func (e *Enqueuer) EnqueueExportGenerate(ctx context.Context, orgID, exportRequestID, correlationID string) error {
	if correlationID == "" {
		correlationID = db.NewUUIDv7()
	}
	_, err := e.EnqueueTenantTask(ctx, QueueExport, TaskExportGenerate, ExportPayload{
		OrganisationID:  orgID,
		CorrelationID:   correlationID,
		ExportRequestID: exportRequestID,
	}, asynq.MaxRetry(3), asynq.TaskID("export-"+exportRequestID))
	return err
}

// EnqueueApplicationImport enqueues an IDs-only legacy application import job.
func (e *Enqueuer) EnqueueApplicationImport(ctx context.Context, orgID, importJobID, correlationID string) error {
	if correlationID == "" {
		correlationID = db.NewUUIDv7()
	}
	_, err := e.EnqueueTenantTask(ctx, QueueImport, TaskImportApplications, ImportApplicationsPayload{
		OrganisationID: orgID,
		CorrelationID:  correlationID,
		ImportJobID:    importJobID,
	}, asynq.MaxRetry(3), asynq.TaskID("import-"+importJobID))
	return err
}

// EnqueueEncryptionBackfill enqueues the next encryption backfill cursor batch.
func (e *Enqueuer) EnqueueEncryptionBackfill(ctx context.Context, orgID, cursor, correlationID string) error {
	if correlationID == "" {
		correlationID = db.NewUUIDv7()
	}
	_, err := e.EnqueueTenantTask(ctx, QueueEncryptionBackfill, TaskEncryptionBackfill, EncryptionBackfillPayload{
		OrganisationID: orgID,
		CorrelationID:  correlationID,
		Cursor:         cursor,
	}, asynq.MaxRetry(5))
	return err
}

// EnqueueKeyRewrap enqueues a CMK replacement re-wrap job.
func (e *Enqueuer) EnqueueKeyRewrap(ctx context.Context, orgID, rewrapID, correlationID string) error {
	if correlationID == "" {
		correlationID = db.NewUUIDv7()
	}
	_, err := e.EnqueueTenantTask(ctx, QueueKeyRewrap, TaskKeyRewrap, KeyRewrapPayload{
		OrganisationID: orgID,
		CorrelationID:  correlationID,
		RewrapID:       rewrapID,
	}, asynq.MaxRetry(5), asynq.TaskID("rewrap-"+rewrapID))
	return err
}

// EnqueueOutlookSyncConnection enqueues an IDs-only bilateral sync job for one
// Outlook Calendar connection.
func (e *Enqueuer) EnqueueOutlookSyncConnection(ctx context.Context, orgID, connectionID, syncMode, correlationID string) error {
	if correlationID == "" {
		correlationID = db.NewUUIDv7()
	}
	if syncMode == "" {
		syncMode = "delta"
	}
	_, err := e.EnqueueTenantTask(ctx, QueueOutlookSync, TaskOutlookSyncConnection, OutlookSyncConnectionPayload{
		OrganisationID: orgID,
		CorrelationID:  correlationID,
		ConnectionID:   connectionID,
		SyncMode:       syncMode,
	}, asynq.MaxRetry(5))
	return err
}

// EnqueueOutlookSyncPush enqueues an IDs-only outbound push job for a single
// BlakPath calendar_event or meeting change.
func (e *Enqueuer) EnqueueOutlookSyncPush(ctx context.Context, orgID, entityType, entityID string, deleted bool, correlationID string) error {
	if correlationID == "" {
		correlationID = db.NewUUIDv7()
	}
	mode := "upsert"
	if deleted {
		mode = "delete"
	}
	_, err := e.EnqueueTenantTask(ctx, QueueOutlookSync, TaskOutlookSyncPush, OutlookSyncPushPayload{
		OrganisationID: orgID,
		CorrelationID:  correlationID,
		EntityType:     entityType,
		EntityID:       entityID,
		SyncMode:       mode,
	}, asynq.MaxRetry(5))
	return err
}

// EnqueueAuthEmail enqueues a password-reset email on the auth-email queue.
func (e *Enqueuer) EnqueueAuthEmail(ctx context.Context, payload AuthEmailPayload) error {
	if e == nil || e.client == nil {
		return errors.New("worker: enqueuer client is not configured")
	}
	if err := ValidateAuthEmailPayload(payload); err != nil {
		return err
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	task := asynq.NewTask(TaskAuthEmailReset, raw)
	_, err = e.client.EnqueueContext(ctx, task, asynq.Queue(QueueAuthEmail), asynq.MaxRetry(5))
	return err
}
