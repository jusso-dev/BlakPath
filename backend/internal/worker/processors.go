package worker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/hibiken/asynq"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/config"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/applications"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/integrations"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/meetings"
	"github.com/jusso-dev/BlakPath/backend/internal/domains/outlook"
	"github.com/jusso-dev/BlakPath/backend/internal/email"
	"github.com/jusso-dev/BlakPath/backend/internal/observability"
	"github.com/jusso-dev/BlakPath/backend/internal/storage"
	"github.com/jusso-dev/BlakPath/backend/internal/tenantcrypto"
)

const (
	webhookMaxAttempts             = 8
	webhookRequestTimeout          = 10 * time.Second
	exportTTL                      = 7 * 24 * time.Hour
	defaultExportHeartbeatInterval = 30 * time.Second
	exportClaimStaleWindow         = 15 * time.Minute
	backfillBatchSize              = 100
	anonymisedPlaceholder          = "[ANONYMISED]"
	keyValidationPurpose           = "key-validation"
	clamScanTimeout                = 30 * time.Second
)

// ScanStreamFunc abstracts storage.ScanStream for unit tests.
type ScanStreamFunc func(ctx context.Context, host string, port int, r io.Reader, timeout time.Duration) (storage.ScanVerdict, error)

// Deps configures the worker Processor and Server.
type Deps struct {
	Pool     *pgxpool.Pool
	Config   *config.Config
	S3       *storage.S3Client
	Crypto   *tenantcrypto.Service
	Email    *email.Sender
	Enqueuer *Enqueuer
	Logger   *slog.Logger
	Metrics  *observability.Registry
	Tracer   *observability.Tracer

	// Optional overrides for unit tests.
	Now                     func() time.Time
	OrgLoader               OrgStatusLoader
	KeyLoader               KeyStatusLoader
	ScanStream              ScanStreamFunc
	WebhookHTTPClient       *http.Client
	HostResolver            integrations.HostResolver
	OutlookService          *outlook.Service
	ExportHeartbeatInterval time.Duration
}

// Processor implements all 15 Asynq queue handlers and pre-processor gates.
type Processor struct {
	pool                    *pgxpool.Pool
	cfg                     *config.Config
	s3                      *storage.S3Client
	crypto                  *tenantcrypto.Service
	email                   *email.Sender
	enqueuer                *Enqueuer
	outlook                 *outlook.Service
	logger                  *slog.Logger
	metrics                 *observability.Registry
	tracer                  *observability.Tracer
	nowFn                   func() time.Time
	orgLoader               OrgStatusLoader
	keyLoader               KeyStatusLoader
	scanStream              ScanStreamFunc
	webhookHTTP             *http.Client
	resolver                integrations.HostResolver
	exportHeartbeatInterval time.Duration
}

// NewProcessor creates a Processor with production defaults.
func NewProcessor(deps Deps) *Processor {
	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}
	metrics := deps.Metrics
	if metrics == nil {
		metrics = observability.NewRegistry()
	}
	nowFn := deps.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	orgLoader := deps.OrgLoader
	if orgLoader == nil && deps.Pool != nil {
		orgLoader = PoolOrgStatusLoader(deps.Pool)
	}
	keyLoader := deps.KeyLoader
	if keyLoader == nil && deps.Pool != nil {
		pool := deps.Pool
		keyLoader = func(ctx context.Context, orgID string) (*string, error) {
			var status string
			err := db.ScopeFor(pool, orgID).QueryRow(
				ctx,
				`SELECT status FROM organisation_keys WHERE organisation_id = $1 LIMIT 1`,
				orgID,
			).Scan(&status)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, nil
			}
			if err != nil {
				return nil, err
			}
			return &status, nil
		}
	}
	scanFn := deps.ScanStream
	if scanFn == nil {
		scanFn = storage.ScanStream
	}
	resolver := deps.HostResolver
	if resolver == nil {
		resolver = integrations.DefaultHostResolver
	}
	denyCIDRs := ""
	if deps.Config != nil {
		denyCIDRs = deps.Config.WebhookDenyCIDRs
	}
	webhookClient := deps.WebhookHTTPClient
	if webhookClient == nil {
		webhookClient = NewSafeWebhookHTTPClient(denyCIDRs, resolver)
	}
	outlookSvc := deps.OutlookService
	if outlookSvc == nil && deps.Pool != nil {
		var enqueueConn outlook.EnqueueConnectionSyncFunc
		if deps.Enqueuer != nil {
			enq := deps.Enqueuer
			enqueueConn = func(ctx context.Context, orgID, connID, syncMode, corrID string) error {
				return enq.EnqueueOutlookSyncConnection(ctx, orgID, connID, syncMode, corrID)
			}
		}
		outlookSvc = outlook.NewService(outlook.ServiceOptions{
			Pool:            deps.Pool,
			Config:          deps.Config,
			Crypto:          deps.Crypto,
			EnqueueConnSync: enqueueConn,
			Logger:          logger,
			Now:             nowFn,
		})
	}

	hbInterval := deps.ExportHeartbeatInterval
	if hbInterval <= 0 {
		hbInterval = defaultExportHeartbeatInterval
	}

	return &Processor{
		pool:                    deps.Pool,
		cfg:                     deps.Config,
		s3:                      deps.S3,
		crypto:                  deps.Crypto,
		email:                   deps.Email,
		enqueuer:                deps.Enqueuer,
		outlook:                 outlookSvc,
		logger:                  logger,
		metrics:                 metrics,
		tracer:                  deps.Tracer,
		nowFn:                   nowFn,
		orgLoader:               orgLoader,
		keyLoader:               keyLoader,
		scanStream:              scanFn,
		webhookHTTP:             webhookClient,
		resolver:                resolver,
		exportHeartbeatInterval: hbInterval,
	}
}

// NewSafeWebhookHTTPClient creates an HTTP client that checks SSRF rules at
// dial time and refuses to follow 3xx redirects.
func NewSafeWebhookHTTPClient(denyCIDRs string, resolver integrations.HostResolver) *http.Client {
	return &http.Client{
		Timeout: webhookRequestTimeout,
		Transport: &http.Transport{
			DialContext:         integrations.SafeDialContext(denyCIDRs, resolver),
			TLSHandshakeTimeout: 5 * time.Second,
			MaxIdleConns:        32,
			IdleConnTimeout:     30 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func (p *Processor) now() time.Time {
	if p != nil && p.nowFn != nil {
		return p.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (p *Processor) denyCIDRs() string {
	if p != nil && p.cfg != nil {
		return p.cfg.WebhookDenyCIDRs
	}
	return ""
}

// Metrics returns the observability Registry collecting worker queue metrics.
func (p *Processor) Metrics() *observability.Registry {
	if p == nil {
		return nil
	}
	return p.metrics
}

// ServeMux builds an *asynq.ServeMux wiring all 15 queues through observability
// instrumentation and the mandatory pre-processor gates.
func (p *Processor) ServeMux() *asynq.ServeMux {
	mux := asynq.NewServeMux()
	mux.Use(p.observabilityMiddleware)
	mux.Use(p.gateMiddleware)

	mux.HandleFunc(TaskMalwareScan, p.handleMalwareScan)
	mux.HandleFunc(TaskMalwareScanSweep, p.handleMalwareScanSweep)
	mux.HandleFunc(TaskMalwareScanDLQ, p.handleMalwareScanDLQ)
	mux.HandleFunc(TaskEmailDeliver, p.handleEmail)
	mux.HandleFunc(TaskEmailInvitation, p.handleEmail)
	mux.HandleFunc(TaskEmailLetter, p.handleEmail)
	mux.HandleFunc(TaskNotificationSend, p.handleNotification)
	mux.HandleFunc(TaskAuditVerify, p.handleAuditVerify)
	mux.HandleFunc(TaskRetentionSweep, p.handleRetentionSweep)
	mux.HandleFunc(TaskExportGenerate, p.handleExportGenerate)
	mux.HandleFunc(TaskExportSweep, p.handleExportSweep)
	mux.HandleFunc(TaskImportApplications, p.handleImportApplications)
	mux.HandleFunc(TaskWebhookDeliver, p.handleWebhookDeliver)
	mux.HandleFunc(TaskWebhookSweep, p.handleWebhookSweep)
	mux.HandleFunc(TaskReminderSweep, p.handleReminderSweep)
	mux.HandleFunc(TaskOutlookSyncSweep, p.handleOutlookSyncSweep)
	mux.HandleFunc(TaskOutlookSyncConnection, p.handleOutlookSyncConnection)
	mux.HandleFunc(TaskOutlookSyncPush, p.handleOutlookSyncPush)
	mux.HandleFunc(TaskEncryptionBackfill, p.handleEncryptionBackfill)
	mux.HandleFunc(TaskKeyHealthCheck, p.handleKeyHealthCheck)
	mux.HandleFunc(TaskKeyRewrap, p.handleKeyRewrap)
	mux.HandleFunc(TaskAuthEmailReset, p.handleAuthEmailReset)

	return mux
}

func (p *Processor) activeTracer() *observability.Tracer {
	if p != nil && p.tracer != nil {
		return p.tracer
	}
	return observability.DefaultTracer()
}

func (p *Processor) observabilityMiddleware(next asynq.Handler) asynq.Handler {
	return asynq.HandlerFunc(func(ctx context.Context, task *asynq.Task) error {
		queue := TaskQueue[task.Type()]
		if queue == "" {
			queue = "unknown"
		}

		ctx, span := p.activeTracer().StartSpan(
			ctx,
			"worker."+task.Type(),
			observability.SpanKindConsumer,
			observability.StringAttr("blakpath.queue", queue),
			observability.StringAttr("blakpath.task", task.Type()),
			observability.StringAttr("blakpath.service", "worker"),
		)
		defer span.End(observability.StatusError, "panic")

		start := time.Now()
		err := next.ProcessTask(ctx, task)
		duration := time.Since(start)

		outcome := observability.WorkerJobProcessed
		countMetric := "WorkerJobsProcessed"
		if err != nil {
			retried, hasRetry := asynq.GetRetryCount(ctx)
			maxRetry, hasMax := asynq.GetMaxRetry(ctx)
			if errors.Is(err, ErrTenantKeyPaused) || (hasRetry && hasMax && maxRetry > 0 && retried < maxRetry) {
				outcome = observability.WorkerJobRetried
				countMetric = "WorkerJobsRetried"
			} else {
				outcome = observability.WorkerJobFailed
				countMetric = "WorkerJobsFailed"
			}
		}

		span.SetAttributes(observability.StringAttr("blakpath.outcome", string(outcome)))
		if err != nil {
			errType := "task_failed"
			if outcome == observability.WorkerJobRetried {
				errType = "task_retried"
			}
			span.SetAttributes(observability.StringAttr("error.type", errType))
			span.End(observability.StatusError, errType)
		} else {
			span.End(observability.StatusOK, "")
		}

		if p.metrics != nil {
			p.metrics.RecordWorkerJob(queue, outcome, duration)
		}

		durationMs := math.Round(float64(duration)/float64(time.Millisecond)*100) / 100
		dims := map[string]string{
			"queue":   queue,
			"task":    task.Type(),
			"outcome": string(outcome),
		}
		observability.EmitMetricLog(p.logger, observability.MetricEvent{
			Signal:     "worker_job_completed",
			Metric:     "WorkerJobDurationMs",
			Value:      durationMs,
			Unit:       observability.UnitMilliseconds,
			Component:  "worker",
			Dimensions: dims,
		})
		observability.EmitMetricLog(p.logger, observability.MetricEvent{
			Signal:     "worker_job_completed",
			Metric:     countMetric,
			Value:      1,
			Unit:       observability.UnitCount,
			Component:  "worker",
			Dimensions: dims,
		})

		return err
	})
}

func (p *Processor) gateMiddleware(next asynq.Handler) asynq.Handler {
	return asynq.HandlerFunc(func(ctx context.Context, task *asynq.Task) error {
		queue := TaskQueue[task.Type()]
		if queue == "" {
			queue = QueueEmail
		}
		res, err := RunPreProcessorGates(ctx, queue, task.Payload(), p.orgLoader, p.keyLoader)
		if err != nil {
			return err
		}
		if res.Drop {
			p.recordDroppedJob(ctx, queue, task.Type(), res)
			return nil
		}
		if res.Pause {
			p.logger.Info("pausing tenant job while encryption key is non-active",
				slog.String("queue", queue),
				slog.String("task", task.Type()),
				slog.String("organisationId", res.OrganisationID),
			)
			return ErrTenantKeyPaused
		}
		return next.ProcessTask(ctx, task)
	})
}

func (p *Processor) recordDroppedJob(ctx context.Context, queue, taskType string, res PreProcessResult) {
	p.logger.Warn("dropping rejected background job",
		slog.String("queue", queue),
		slog.String("task", taskType),
		slog.String("reason", res.Reason),
	)
	if p.pool == nil || queue == QueueAuthEmail {
		return
	}
	role := "worker"
	reason := res.Reason
	var corrPtr *string
	if res.CorrelationID != "" {
		c := res.CorrelationID
		corrPtr = &c
	}
	ev := audit.EventInput{
		Action:        "job.rejected",
		ResourceType:  "job",
		Result:        audit.ResultDenied,
		Reason:        &reason,
		ActingRole:    &role,
		CorrelationID: corrPtr,
		After: &audit.MetaInput{
			Data:  map[string]any{"queue": queue, "status": res.OrgStatus},
			Allow: []string{"queue", "status"},
		},
	}
	if res.Reason == "organisation_not_active" && db.IsUUID(res.OrganisationID) {
		org := res.OrganisationID
		ev.OrganisationID = &org
		_, _ = audit.RecordAudit(ctx, db.ScopeFor(p.pool, org), ev)
		return
	}
	ev.PlatformEvent = true
	_, _ = audit.RecordAudit(ctx, p.pool, ev)
}

// Server wraps an Asynq server and its Processor for clean lifecycle control.
type Server struct {
	asynqServer *asynq.Server
	mux         *asynq.ServeMux
	processor   *Processor
	logger      *slog.Logger
}

// NewServer creates a configured Asynq Server serving all 13 queues.
func NewServer(redisURL string, deps Deps) (*Server, error) {
	opt, err := ParseRedisOpt(redisURL)
	if err != nil {
		return nil, err
	}
	proc := NewProcessor(deps)
	concurrency := config.DefaultWorkerPoolMax
	if deps.Config != nil && deps.Config.DatabaseWorkerPoolMax > 0 {
		concurrency = deps.Config.DatabaseWorkerPoolMax
	}

	srv := asynq.NewServer(opt, asynq.Config{
		Concurrency:     concurrency,
		Queues:          DefaultQueueWeights(),
		ShutdownTimeout: DefaultShutdownGrace,
		RetryDelayFunc: func(n int, e error, t *asynq.Task) time.Duration {
			if errors.Is(e, ErrTenantKeyPaused) {
				return TenantKeyPauseDelay
			}
			return RetryDelayForTask(n, t.Type())
		},
		ErrorHandler: asynq.ErrorHandlerFunc(func(ctx context.Context, task *asynq.Task, err error) {
			retried, _ := asynq.GetRetryCount(ctx)
			maxRetry, _ := asynq.GetMaxRetry(ctx)
			exhausted := maxRetry > 0 && retried >= maxRetry
			signal := "queue_job_failure"
			if exhausted {
				signal = "queue_job_exhausted"
			}
			proc.logger.Error("worker task failed",
				slog.String("task", task.Type()),
				slog.String("signal", signal),
				slog.Bool("alert", exhausted),
				slog.Int("retried", retried),
				slog.Int("maxRetry", maxRetry),
				slog.String("err", err.Error()),
			)
			if exhausted && task.Type() == TaskMalwareScan && proc.enqueuer != nil {
				var p MalwareScanPayload
				if json.Unmarshal(task.Payload(), &p) == nil && p.OrganisationID != "" && p.EvidenceID != "" {
					_ = proc.enqueuer.EnqueueMalwareScanDLQ(ctx, p.OrganisationID, p.EvidenceID, p.CorrelationID)
				}
			}
		}),
	})

	return &Server{
		asynqServer: srv,
		mux:         proc.ServeMux(),
		processor:   proc,
		logger:      proc.logger,
	}, nil
}

// RetryDelayForTask computes backoff delays by task type (long backoff for
// webhooks and malware scans, exponential for general tasks).
func RetryDelayForTask(attempt int, taskType string) time.Duration {
	if attempt < 0 {
		attempt = 0
	}
	switch taskType {
	case TaskWebhookDeliver:
		// 1m, 5m, 15m, 1h, 2h, 4h, 8h, 12h
		schedule := []time.Duration{
			1 * time.Minute,
			5 * time.Minute,
			15 * time.Minute,
			1 * time.Hour,
			2 * time.Hour,
			4 * time.Hour,
			8 * time.Hour,
			12 * time.Hour,
		}
		if attempt >= len(schedule) {
			return schedule[len(schedule)-1]
		}
		return schedule[attempt]
	case TaskMalwareScan:
		// 15s, 30s, 1m, 2m, 5m, capped at 10m so scans survive brief ClamAV restarts.
		d := 15 * time.Second * time.Duration(1<<min(attempt, 6))
		if d > 10*time.Minute {
			return 10 * time.Minute
		}
		return d
	default:
		d := 2 * time.Second * time.Duration(1<<min(attempt, 8))
		if d > 15*time.Minute {
			return 15 * time.Minute
		}
		return d
	}
}

// Metrics returns the observability Registry attached to the server's processor.
func (s *Server) Metrics() *observability.Registry {
	if s == nil || s.processor == nil {
		return nil
	}
	return s.processor.Metrics()
}

// Start launches the Asynq worker server without blocking.
func (s *Server) Start() error {
	return s.asynqServer.Start(s.mux)
}

// Shutdown drains in-flight tasks cleanly up to ShutdownTimeout.
func (s *Server) Shutdown() {
	if s != nil && s.asynqServer != nil {
		s.asynqServer.Shutdown()
	}
}

// ---------------------------------------------------------------------------
// 1. Malware scan + sweep + DLQ
// ---------------------------------------------------------------------------

func (p *Processor) handleMalwareScan(ctx context.Context, task *asynq.Task) error {
	var payload MalwareScanPayload
	if err := json.Unmarshal(task.Payload(), &payload); err != nil || payload.EvidenceID == "" {
		return nil
	}
	if p.pool == nil || p.s3 == nil || p.cfg == nil {
		return errors.New("malware scan dependencies unavailable")
	}

	scope := db.ScopeFor(p.pool, payload.OrganisationID)

	var (
		status        string
		quarantineKey *string
		declaredCT    string
	)
	err := scope.QueryRow(ctx,
		`SELECT status, quarantine_key, declared_content_type
		 FROM evidence
		 WHERE organisation_id = $1 AND id = $2 AND deleted_at IS NULL
		 LIMIT 1`,
		payload.OrganisationID, payload.EvidenceID,
	).Scan(&status, &quarantineKey, &declaredCT)
	if errors.Is(err, pgx.ErrNoRows) || status != "quarantined" || quarantineKey == nil || *quarantineKey == "" {
		return nil
	}
	if err != nil {
		return err
	}

	head, err := p.s3.HeadObject(ctx, storage.HeadObjectParams{
		Bucket: p.s3.QuarantineBucket(),
		Key:    *quarantineKey,
		OrgID:  payload.OrganisationID,
	})
	if err != nil {
		return err
	}

	stream, err := p.s3.GetObjectStream(ctx, storage.GetObjectParams{
		Bucket:  p.s3.QuarantineBucket(),
		Key:     *quarantineKey,
		OrgID:   payload.OrganisationID,
		IfMatch: head.ETag,
	})
	if err != nil {
		return err
	}
	defer func() { _ = stream.Close() }()

	hasher := sha256.New()
	tee := io.TeeReader(stream, hasher)

	// FAIL-SECURE: any ClamAV outage or protocol error returns an error so Asynq
	// retries and the file is NEVER promoted unscanned.
	verdict, err := p.scanStream(ctx, p.cfg.ClamAVHost, p.cfg.ClamAVPort, tee, clamScanTimeout)
	if err != nil {
		return err
	}

	sumHex := hex.EncodeToString(hasher.Sum(nil))
	now := p.now()
	role := "system"

	if !verdict.Clean {
		tx, err := scope.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(ctx) }()

		if _, err := tx.Exec(ctx,
			`UPDATE evidence
			 SET status = 'infected', sha256 = $1, scan_result = 'infected',
			     scan_signature = $2, scanned_at = $3, updated_at = $3
			 WHERE organisation_id = $4 AND id = $5 AND status = 'quarantined'`,
			sumHex, verdict.Signature, now, payload.OrganisationID, payload.EvidenceID,
		); err != nil {
			return err
		}
		if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
			Action:         "evidence.scan_infected",
			ResourceType:   "evidence",
			ResourceID:     &payload.EvidenceID,
			Result:         audit.ResultSuccess,
			OrganisationID: &payload.OrganisationID,
			ActingRole:     &role,
			CorrelationID:  &payload.CorrelationID,
		}); err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		_ = p.s3.DeleteObject(ctx, p.s3.QuarantineBucket(), *quarantineKey)
		_ = integrations.EmitWebhookEvent(ctx, p.pool, p.enqueuer, payload.OrganisationID, "evidence.scan_infected", map[string]any{
			"evidenceId": payload.EvidenceID,
		}, payload.CorrelationID)
		return nil
	}

	contentType := declaredCT
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	_, promotedKey, err := p.s3.MoveQuarantineToEvidence(ctx, storage.MoveToEvidenceParams{
		OrgID:       payload.OrganisationID,
		Key:         *quarantineKey,
		ContentType: contentType,
		IfMatch:     head.ETag,
	})
	if err != nil {
		return err
	}

	tx, err := scope.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx,
		`UPDATE evidence
		 SET status = 'clean', evidence_key = $1, detected_content_type = $2,
		     sha256 = $3, scan_result = 'clean', scanned_at = $4, updated_at = $4
		 WHERE organisation_id = $5 AND id = $6 AND status = 'quarantined'`,
		promotedKey, contentType, sumHex, now, payload.OrganisationID, payload.EvidenceID,
	); err != nil {
		return err
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:         "evidence.scan_clean",
		ResourceType:   "evidence",
		ResourceID:     &payload.EvidenceID,
		Result:         audit.ResultSuccess,
		OrganisationID: &payload.OrganisationID,
		ActingRole:     &role,
		CorrelationID:  &payload.CorrelationID,
	}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (p *Processor) handleMalwareScanSweep(ctx context.Context, task *asynq.Task) error {
	var payload TenantPayload
	if err := json.Unmarshal(task.Payload(), &payload); err != nil {
		return nil
	}
	if p.pool == nil || p.enqueuer == nil {
		return nil
	}
	scope := db.ScopeFor(p.pool, payload.OrganisationID)
	cutoff := p.now().Add(-5 * time.Minute)
	rows, err := scope.Query(ctx,
		`SELECT id FROM evidence
		 WHERE organisation_id = $1 AND status = 'quarantined' AND deleted_at IS NULL AND updated_at < $2
		 ORDER BY updated_at ASC
		 LIMIT 100`,
		payload.OrganisationID, cutoff,
	)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		_ = p.enqueuer.EnqueueMalwareScan(ctx, payload.OrganisationID, id, payload.CorrelationID)
	}
	return nil
}

func (p *Processor) handleMalwareScanDLQ(ctx context.Context, task *asynq.Task) error {
	var payload MalwareScanDLQPayload
	if err := json.Unmarshal(task.Payload(), &payload); err != nil {
		return nil
	}
	p.logger.Error("malware scan retries exhausted; evidence remains quarantined",
		slog.String("signal", "malware_scan_dead_lettered"),
		slog.Bool("alert", true),
		slog.String("organisationId", payload.OrganisationID),
		slog.String("evidenceId", payload.EvidenceID),
	)
	if p.pool != nil && db.IsUUID(payload.OrganisationID) {
		role := "worker"
		reason := "malware_scan.retries_exhausted"
		_, _ = audit.RecordAudit(ctx, db.ScopeFor(p.pool, payload.OrganisationID), audit.EventInput{
			Action:         "evidence.scan_failed",
			ResourceType:   "evidence",
			ResourceID:     &payload.EvidenceID,
			Result:         audit.ResultFailure,
			Reason:         &reason,
			OrganisationID: &payload.OrganisationID,
			ActingRole:     &role,
			CorrelationID:  &payload.CorrelationID,
		})
	}
	return nil
}

// ---------------------------------------------------------------------------
// 2. Email / letter / invitation delivery
// ---------------------------------------------------------------------------

func (p *Processor) handleEmail(ctx context.Context, task *asynq.Task) error {
	var payload EmailPayload
	if err := json.Unmarshal(task.Payload(), &payload); err != nil {
		return nil
	}
	if p.pool == nil || p.email == nil || p.crypto == nil {
		return errors.New("email worker dependencies unavailable")
	}

	if payload.InvitationID != "" && payload.Kind != "" {
		return p.deliverInvitationEmail(ctx, payload)
	}

	msgID := payload.LetterMessageID
	isLetter := msgID != ""
	if !isLetter {
		msgID = payload.MessageID
	}
	if msgID == "" {
		return nil
	}

	scope := db.ScopeFor(p.pool, payload.OrganisationID)

	var (
		encRecipient string
		encSubject   string
		encText      string
		encHTML      *string
	)
	err := scope.QueryRow(ctx,
		`SELECT recipient, subject, text_body, html_body
		 FROM correspondence_messages
		 WHERE organisation_id = $1 AND id = $2
		 LIMIT 1`,
		payload.OrganisationID, msgID,
	).Scan(&encRecipient, &encSubject, &encText, &encHTML)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}

	to, err := p.crypto.OpenField(ctx, payload.OrganisationID, "correspondence_messages", "recipient", msgID, encRecipient)
	if err != nil {
		return err
	}
	subject, err := p.crypto.OpenField(ctx, payload.OrganisationID, "correspondence_messages", "subject", msgID, encSubject)
	if err != nil {
		return err
	}
	textBody, err := p.crypto.OpenField(ctx, payload.OrganisationID, "correspondence_messages", "text_body", msgID, encText)
	if err != nil {
		return err
	}
	htmlPtr, err := p.crypto.OpenOptionalField(ctx, payload.OrganisationID, "correspondence_messages", "html_body", msgID, encHTML)
	if err != nil {
		return err
	}
	htmlBody := ""
	if htmlPtr != nil {
		htmlBody = *htmlPtr
	}

	if err := p.email.Send(ctx, email.SendInput{
		To:      to,
		Subject: subject,
		Text:    textBody,
		HTML:    htmlBody,
	}); err != nil {
		return err
	}

	if isLetter {
		_, _ = scope.Exec(ctx,
			`UPDATE correspondence_messages SET awaiting_delivery = false, updated_at = $1
			 WHERE organisation_id = $2 AND id = $3`,
			p.now(), payload.OrganisationID, msgID,
		)
	} else {
		_, _ = scope.Exec(ctx,
			`DELETE FROM correspondence_messages WHERE organisation_id = $1 AND id = $2`,
			payload.OrganisationID, msgID,
		)
	}
	return nil
}

func (p *Processor) deliverInvitationEmail(ctx context.Context, payload EmailPayload) error {
	appURL := "http://localhost:3000"
	if p.cfg != nil && p.cfg.AppURL != "" {
		appURL = strings.TrimRight(p.cfg.AppURL, "/")
	}
	scope := db.ScopeFor(p.pool, payload.OrganisationID)

	switch payload.Kind {
	case "membership":
		var (
			toEmail   string
			orgName   string
			roleName  string
			tokenSeal []byte
			status    string
		)
		err := scope.QueryRow(ctx,
			`SELECT mi.email, o.legal_name, r.name, mi.token_seal, mi.status
			 FROM membership_invitations mi
			 INNER JOIN organisations o ON o.id = mi.organisation_id
			 INNER JOIN roles r ON r.id = mi.role_id
			 WHERE mi.organisation_id = $1 AND mi.id = $2
			 LIMIT 1`,
			payload.OrganisationID, payload.InvitationID,
		).Scan(&toEmail, &orgName, &roleName, &tokenSeal, &status)
		if errors.Is(err, pgx.ErrNoRows) || status != "pending" || len(tokenSeal) == 0 {
			return nil
		}
		if err != nil {
			return err
		}
		var rawToken string
		if err := p.crypto.OpenJSON(ctx, payload.OrganisationID, "membership_invitations", "token_seal", payload.InvitationID, tokenSeal, &rawToken); err != nil {
			return err
		}
		tmpl := email.MembershipInvitationEmail(orgName, roleName, appURL+"/invitations/accept?token="+rawToken)
		if err := p.email.Send(ctx, email.SendInput{To: toEmail, Subject: tmpl.Subject, Text: tmpl.Text}); err != nil {
			return err
		}
		_, _ = scope.Exec(ctx,
			`UPDATE membership_invitations SET token_seal = NULL, last_sent_at = $1, updated_at = $1
			 WHERE organisation_id = $2 AND id = $3`,
			p.now(), payload.OrganisationID, payload.InvitationID,
		)
		return nil

	case "form":
		var (
			rcptName  *string
			rcptEmail *string
			formTitle string
			tokenSeal []byte
			status    string
		)
		err := scope.QueryRow(ctx,
			`SELECT fi.recipient_name, fi.recipient_email, f.title, fi.token_seal, fi.status
			 FROM form_invitations fi
			 INNER JOIN forms f ON f.id = fi.form_id
			 WHERE fi.organisation_id = $1 AND fi.id = $2
			 LIMIT 1`,
			payload.OrganisationID, payload.InvitationID,
		).Scan(&rcptName, &rcptEmail, &formTitle, &tokenSeal, &status)
		if errors.Is(err, pgx.ErrNoRows) || status != "pending" || len(tokenSeal) == 0 || rcptEmail == nil || *rcptEmail == "" {
			return nil
		}
		if err != nil {
			return err
		}
		var rawToken string
		if err := p.crypto.OpenJSON(ctx, payload.OrganisationID, "form_invitations", "token_seal", payload.InvitationID, tokenSeal, &rawToken); err != nil {
			return err
		}
		name := ""
		if rcptName != nil {
			name = *rcptName
		}
		tmpl := email.FormInvitationEmail(name, formTitle, appURL+"/forms/complete/"+rawToken)
		if err := p.email.Send(ctx, email.SendInput{To: *rcptEmail, Subject: tmpl.Subject, Text: tmpl.Text}); err != nil {
			return err
		}
		_, _ = scope.Exec(ctx,
			`UPDATE form_invitations SET token_seal = NULL, updated_at = $1
			 WHERE organisation_id = $2 AND id = $3`,
			p.now(), payload.OrganisationID, payload.InvitationID,
		)
		return nil
	default:
		return nil
	}
}

// ---------------------------------------------------------------------------
// 3. Generic notification email (zero case PII)
// ---------------------------------------------------------------------------

func (p *Processor) handleNotification(ctx context.Context, task *asynq.Task) error {
	var payload NotificationPayload
	if err := json.Unmarshal(task.Payload(), &payload); err != nil || payload.NotificationID == "" {
		return nil
	}
	if p.pool == nil || p.email == nil {
		return errors.New("notification dependencies unavailable")
	}
	scope := db.ScopeFor(p.pool, payload.OrganisationID)

	var (
		userID       string
		notifType    string
		resourceType *string
		resourceID   *string
		emailedAt    *time.Time
	)
	err := scope.QueryRow(ctx,
		`SELECT user_id, type, resource_type, resource_id, emailed_at
		 FROM notifications
		 WHERE organisation_id = $1 AND id = $2
		 LIMIT 1`,
		payload.OrganisationID, payload.NotificationID,
	).Scan(&userID, &notifType, &resourceType, &resourceID, &emailedAt)
	if errors.Is(err, pgx.ErrNoRows) || emailedAt != nil {
		return nil
	}
	if err != nil {
		return err
	}

	var wantsEmail bool
	err = scope.QueryRow(ctx,
		`SELECT email_notifications
		 FROM memberships
		 WHERE organisation_id = $1 AND user_id = $2 AND status = 'active'
		 LIMIT 1`,
		payload.OrganisationID, userID,
	).Scan(&wantsEmail)
	if errors.Is(err, pgx.ErrNoRows) || !wantsEmail {
		return nil
	}
	if err != nil {
		return err
	}

	var userEmail, userName string
	err = p.pool.QueryRow(ctx, `SELECT email, name FROM users WHERE id = $1 LIMIT 1`, userID).Scan(&userEmail, &userName)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}

	startsAt := ""
	if notifType == "calendar-reminder" && resourceType != nil && *resourceType == "calendar_event" && resourceID != nil && *resourceID != "" {
		var (
			evStart time.Time
			evTZ    string
		)
		if err := scope.QueryRow(ctx,
			`SELECT start_at, timezone FROM calendar_events WHERE organisation_id = $1 AND id = $2 LIMIT 1`,
			payload.OrganisationID, *resourceID,
		).Scan(&evStart, &evTZ); err == nil {
			loc, loadErr := time.LoadLocation(evTZ)
			if loadErr != nil {
				loc = time.UTC
			}
			startsAt = evStart.In(loc).Format("Mon 2 Jan 2006 at 3:04 pm MST")
		}
	}

	appURL := "http://localhost:3000"
	if p.cfg != nil && p.cfg.AppURL != "" {
		appURL = p.cfg.AppURL
	}
	tmpl := email.NotificationEmail(userName, notifType, appURL, startsAt)
	if err := p.email.Send(ctx, email.SendInput{To: userEmail, Subject: tmpl.Subject, Text: tmpl.Text}); err != nil {
		return err
	}

	_, err = scope.Exec(ctx,
		`UPDATE notifications SET emailed_at = $1, updated_at = $1
		 WHERE organisation_id = $2 AND id = $3 AND emailed_at IS NULL`,
		p.now(), payload.OrganisationID, payload.NotificationID,
	)
	return err
}

// ---------------------------------------------------------------------------
// 4. Audit chain verification
// ---------------------------------------------------------------------------

func decodeAuditMetaJSON(raw []byte) (map[string]any, error) {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

func equalOptionalStr(a, b *string) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

// verifyTenantAuditChain walks a tenant's audit_events chain via a tenant-scoped
// db.TenantScope so PostgreSQL FORCE ROW LEVEL SECURITY (`app.org_id`) permits
// reading the organisation's events under a NOBYPASSRLS application role.
func verifyTenantAuditChain(ctx context.Context, scope *db.TenantScope, orgID string) (*audit.VerifyChainResult, error) {
	orgCopy := orgID
	res := &audit.VerifyChainResult{
		OrganisationID: &orgCopy,
		OK:             true,
	}

	type rowRecord struct {
		ID             string
		OrganisationID *string
		Timestamp      time.Time
		ActorUserID    *string
		ActingRole     *string
		SessionID      *string
		Action         string
		ResourceType   string
		ResourceID     *string
		Result         string
		Reason         *string
		IPAddress      *string
		UserAgent      *string
		CorrelationID  *string
		RequestID      *string
		BeforeMetaRaw  []byte
		AfterMetaRaw   []byte
		PrevHash       *string
		Hash           string
	}

	const selectCols = `
		id, organisation_id, timestamp, actor_user_id, acting_role,
		session_id, action, resource_type, resource_id, result,
		reason, ip_address, user_agent, correlation_id, request_id,
		before_meta, after_meta, prev_hash, hash`

	var (
		expectedPrevHash *string
		cursorTS         *time.Time
		cursorID         string
		index            int
	)

	for {
		var (
			rows pgx.Rows
			err  error
		)
		if cursorTS == nil {
			rows, err = scope.Query(ctx,
				`SELECT `+selectCols+` FROM audit_events
				 WHERE organisation_id = $1
				 ORDER BY timestamp ASC, id ASC
				 LIMIT $2`,
				orgID, audit.DefaultVerifyPageSize,
			)
		} else {
			rows, err = scope.Query(ctx,
				`SELECT `+selectCols+` FROM audit_events
				 WHERE organisation_id = $1
				   AND (timestamp > $2 OR (timestamp = $2 AND id > $3))
				 ORDER BY timestamp ASC, id ASC
				 LIMIT $4`,
				orgID, *cursorTS, cursorID, audit.DefaultVerifyPageSize,
			)
		}
		if err != nil {
			return nil, fmt.Errorf("audit: load page: %w", err)
		}

		page := make([]rowRecord, 0, audit.DefaultVerifyPageSize)
		for rows.Next() {
			var r rowRecord
			if err := rows.Scan(
				&r.ID, &r.OrganisationID, &r.Timestamp, &r.ActorUserID, &r.ActingRole,
				&r.SessionID, &r.Action, &r.ResourceType, &r.ResourceID, &r.Result,
				&r.Reason, &r.IPAddress, &r.UserAgent, &r.CorrelationID, &r.RequestID,
				&r.BeforeMetaRaw, &r.AfterMetaRaw, &r.PrevHash, &r.Hash,
			); err != nil {
				rows.Close()
				return nil, fmt.Errorf("audit: scan row: %w", err)
			}
			page = append(page, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("audit: iterate rows: %w", err)
		}
		if len(page) == 0 {
			break
		}

		for _, r := range page {
			beforeMeta, err := decodeAuditMetaJSON(r.BeforeMetaRaw)
			if err != nil {
				return nil, fmt.Errorf("decode before_meta for event %s: %w", r.ID, err)
			}
			afterMeta, err := decodeAuditMetaJSON(r.AfterMetaRaw)
			if err != nil {
				return nil, fmt.Errorf("decode after_meta for event %s: %w", r.ID, err)
			}
			hashable := audit.HashableAuditEvent{
				ID:             r.ID,
				OrganisationID: r.OrganisationID,
				Timestamp:      audit.ToISOTimestamp(r.Timestamp),
				ActorUserID:    r.ActorUserID,
				ActingRole:     r.ActingRole,
				SessionID:      r.SessionID,
				Action:         r.Action,
				ResourceType:   r.ResourceType,
				ResourceID:     r.ResourceID,
				Result:         r.Result,
				Reason:         r.Reason,
				IPAddress:      r.IPAddress,
				UserAgent:      r.UserAgent,
				CorrelationID:  r.CorrelationID,
				RequestID:      r.RequestID,
				BeforeMeta:     beforeMeta,
				AfterMeta:      afterMeta,
			}
			expectedHash, err := audit.ComputeEventHash(expectedPrevHash, hashable)
			if err != nil {
				return nil, err
			}

			h := r.Hash
			ts := r.Timestamp.UTC()
			if res.StartHash == nil {
				res.StartHash = &h
				tsCopy := ts
				res.PeriodStart = &tsCopy
			}
			res.EndHash = &h
			tsEnd := ts
			res.PeriodEnd = &tsEnd
			res.EventCount++

			if !equalOptionalStr(r.PrevHash, expectedPrevHash) {
				res.OK = false
				res.Divergence = &audit.ChainDivergence{
					EventID:          r.ID,
					Index:            index,
					Reason:           audit.DivergenceBrokenLink,
					ExpectedHash:     expectedHash,
					StoredHash:       r.Hash,
					ExpectedPrevHash: expectedPrevHash,
					StoredPrevHash:   r.PrevHash,
					Timestamp:        ts,
				}
				return res, nil
			}
			if r.Hash != expectedHash {
				res.OK = false
				res.Divergence = &audit.ChainDivergence{
					EventID:          r.ID,
					Index:            index,
					Reason:           audit.DivergenceHashMismatch,
					ExpectedHash:     expectedHash,
					StoredHash:       r.Hash,
					ExpectedPrevHash: expectedPrevHash,
					StoredPrevHash:   r.PrevHash,
					Timestamp:        ts,
				}
				return res, nil
			}

			nextPrev := r.Hash
			expectedPrevHash = &nextPrev
			index++
		}

		if len(page) < audit.DefaultVerifyPageSize {
			break
		}
		tail := page[len(page)-1]
		ts := tail.Timestamp
		cursorTS = &ts
		cursorID = tail.ID
	}

	return res, nil
}

func (p *Processor) handleAuditVerify(ctx context.Context, task *asynq.Task) error {
	var payload AuditVerifyPayload
	if err := json.Unmarshal(task.Payload(), &payload); err != nil {
		return nil
	}
	if p.pool == nil {
		return errors.New("audit verify db pool unavailable")
	}

	var (
		orgID *string
		scope *db.TenantScope
		res   *audit.VerifyChainResult
		err   error
	)
	chain := "tenant"
	if payload.PlatformChain && payload.OrganisationID == PlatformChainID {
		chain = "platform"
		res, err = audit.VerifyChain(ctx, p.pool, nil, nil)
	} else {
		id := payload.OrganisationID
		orgID = &id
		scope = db.ScopeFor(p.pool, id)
		res, err = verifyTenantAuditChain(ctx, scope, id)
	}
	if err != nil {
		return err
	}

	if !res.OK {
		eventID := ""
		reason := "unknown"
		index := -1
		if res.Divergence != nil {
			eventID = res.Divergence.EventID
			reason = string(res.Divergence.Reason)
			index = res.Divergence.Index
		}
		p.logger.Error("audit chain verification FAILED",
			slog.String("signal", "audit_integrity_failure"),
			slog.Bool("alert", true),
			slog.String("metric", "AuditIntegrityFailures"),
			slog.String("chain", chain),
			slog.String("eventId", eventID),
			slog.Int("index", index),
			slog.String("reason", reason),
			slog.Int("eventCount", res.EventCount),
		)
		// Do not retry — a tampered chain will not self-heal.
		return nil
	}

	if res.EventCount > 0 && res.StartHash != nil && res.EndHash != nil && res.PeriodStart != nil && res.PeriodEnd != nil {
		var latestEndHash string
		var qErr error
		if orgID == nil {
			qErr = p.pool.QueryRow(ctx,
				`SELECT end_hash FROM audit_integrity_checkpoints
				 WHERE organisation_id IS NULL ORDER BY period_end DESC LIMIT 1`,
			).Scan(&latestEndHash)
		} else {
			qErr = scope.QueryRow(ctx,
				`SELECT end_hash FROM audit_integrity_checkpoints
				 WHERE organisation_id = $1 ORDER BY period_end DESC LIMIT 1`,
				*orgID,
			).Scan(&latestEndHash)
		}
		if errors.Is(qErr, pgx.ErrNoRows) || latestEndHash != *res.EndHash {
			if orgID == nil {
				_, err = p.pool.Exec(ctx,
					`INSERT INTO audit_integrity_checkpoints (
						id, organisation_id, period_start, period_end,
						event_count, start_hash, end_hash, verified_at
					) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
					db.NewUUIDv7(), orgID, *res.PeriodStart, *res.PeriodEnd,
					res.EventCount, *res.StartHash, *res.EndHash, p.now(),
				)
			} else {
				_, err = scope.Exec(ctx,
					`INSERT INTO audit_integrity_checkpoints (
						id, organisation_id, period_start, period_end,
						event_count, start_hash, end_hash, verified_at
					) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
					db.NewUUIDv7(), orgID, *res.PeriodStart, *res.PeriodEnd,
					res.EventCount, *res.StartHash, *res.EndHash, p.now(),
				)
			}
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// 5. Retention sweep (respects legal holds, open rights requests & permanent policies)
// ---------------------------------------------------------------------------

func (p *Processor) handleRetentionSweep(ctx context.Context, task *asynq.Task) error {
	var payload TenantPayload
	if err := json.Unmarshal(task.Payload(), &payload); err != nil {
		return nil
	}
	if p.pool == nil {
		return errors.New("retention sweep db pool unavailable")
	}
	scope := db.ScopeFor(p.pool, payload.OrganisationID)

	type policyRow struct {
		id                   string
		resourceType         string
		disposalClass        *string
		jurisdiction         *string
		retentionDays        *int
		action               string
		disposalAuthorityRef *string
	}

	rows, err := scope.Query(ctx,
		`SELECT id, resource_type, disposal_class, jurisdiction, retention_days, action, disposal_authority_ref
		 FROM retention_policies
		 WHERE organisation_id = $1
		   AND active = true
		   AND deleted_at IS NULL
		   AND approved_by_user_id IS NOT NULL`,
		payload.OrganisationID,
	)
	if err != nil {
		return err
	}
	var policies []policyRow
	for rows.Next() {
		var pr policyRow
		if err := rows.Scan(
			&pr.id, &pr.resourceType, &pr.disposalClass, &pr.jurisdiction,
			&pr.retentionDays, &pr.action, &pr.disposalAuthorityRef,
		); err != nil {
			rows.Close()
			return err
		}
		policies = append(policies, pr)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	now := p.now()
	role := "system"

	for _, pol := range policies {
		// Permanent policies (action=retain or retentionDays=null) are never due.
		if pol.action == "retain" || pol.retentionDays == nil || *pol.retentionDays <= 0 {
			continue
		}
		cutoff := now.Add(-time.Duration(*pol.retentionDays) * 24 * time.Hour)

		if pol.action == "purge" {
			if pol.disposalAuthorityRef == nil || *pol.disposalAuthorityRef == "" ||
				pol.jurisdiction == nil || pol.disposalClass == nil {
				continue
			}
			var verified bool
			_ = scope.QueryRow(ctx,
				`SELECT EXISTS (
					SELECT 1 FROM disposal_authority_signoffs
					WHERE organisation_id = $1
					  AND jurisdiction = $2
					  AND disposal_class = $3
					  AND authority_reference = $4
					  AND permanent = false
					  AND superseded_at IS NULL
				)`,
				payload.OrganisationID, *pol.jurisdiction, *pol.disposalClass, *pol.disposalAuthorityRef,
			).Scan(&verified)
			if !verified {
				continue
			}
		}

		switch pol.resourceType {
		case "application":
			dueRows, err := scope.Query(ctx,
				`SELECT a.id FROM applications a
				 WHERE a.organisation_id = $1
				   AND a.deleted_at IS NULL
				   AND a.anonymised_at IS NULL
				   AND a.created_at < $2
				   AND a.decided_at IS NULL
				   AND NOT EXISTS (
				       SELECT 1 FROM legal_holds lh
				       WHERE lh.organisation_id = $1
				         AND lh.resource_type = 'application'
				         AND lh.resource_id = a.id::text
				         AND lh.released_at IS NULL
				   )
				   AND NOT EXISTS (
				       SELECT 1 FROM rights_requests rr
				       WHERE rr.organisation_id = $1
				         AND rr.application_id = a.id
				         AND rr.status IN ('received', 'in_review', 'awaiting_clarification')
				   )
				 LIMIT 200`,
				payload.OrganisationID, cutoff,
			)
			if err != nil {
				return err
			}
			var ids []string
			for dueRows.Next() {
				var id string
				if err := dueRows.Scan(&id); err == nil {
					ids = append(ids, id)
				}
			}
			dueRows.Close()

			for _, appID := range ids {
				tx, err := scope.Begin(ctx)
				if err != nil {
					return err
				}
				if pol.action == "anonymise" {
					sealedName := anonymisedPlaceholder
					if p.crypto != nil {
						if s, sErr := p.crypto.SealField(ctx, payload.OrganisationID, "applications", "applicant_name", appID, anonymisedPlaceholder); sErr == nil {
							sealedName = s
						}
					}
					if _, err := tx.Exec(ctx,
						`UPDATE applications
						 SET applicant_name = $1, applicant_name_bidx = NULL, applicant_name_token_bidx = NULL,
						     intake = NULL, anonymised_at = $2, updated_at = $2
						 WHERE organisation_id = $3 AND id = $4 AND anonymised_at IS NULL`,
						sealedName, now, payload.OrganisationID, appID,
					); err != nil {
						_ = tx.Rollback(ctx)
						continue
					}
					_, _ = audit.RecordAudit(ctx, tx, audit.EventInput{
						Action:         "retention.anonymised",
						ResourceType:   "application",
						ResourceID:     &appID,
						Result:         audit.ResultSuccess,
						OrganisationID: &payload.OrganisationID,
						ActingRole:     &role,
						CorrelationID:  &payload.CorrelationID,
					})
				} else if pol.action == "purge" {
					if _, err := tx.Exec(ctx,
						`UPDATE applications SET deleted_at = $1, updated_at = $1
						 WHERE organisation_id = $2 AND id = $3 AND deleted_at IS NULL`,
						now, payload.OrganisationID, appID,
					); err != nil {
						_ = tx.Rollback(ctx)
						continue
					}
					_, _ = tx.Exec(ctx,
						`INSERT INTO destruction_register (
							id, organisation_id, resource_type, resource_id,
							disposal_class, jurisdiction, authority_reference,
							policy_id, destroyed_at, correlation_id
						) VALUES ($1, $2, 'application', $3, $4, $5, $6, $7, $8, $9)`,
						db.NewUUIDv7(), payload.OrganisationID, appID,
						*pol.disposalClass, *pol.jurisdiction, *pol.disposalAuthorityRef,
						pol.id, now, payload.CorrelationID,
					)
					_, _ = audit.RecordAudit(ctx, tx, audit.EventInput{
						Action:         "retention.purged",
						ResourceType:   "application",
						ResourceID:     &appID,
						Result:         audit.ResultSuccess,
						OrganisationID: &payload.OrganisationID,
						ActingRole:     &role,
						CorrelationID:  &payload.CorrelationID,
					})
				}
				_ = tx.Commit(ctx)
			}
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// 6. CSV export generation + maintenance sweep
// ---------------------------------------------------------------------------

// SafeCSVCell neutralises spreadsheet formula injection (`=`, `+`, `-`, `@`, `\t`, `\r`).
func SafeCSVCell(val string) string {
	if val == "" {
		return ""
	}
	switch val[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + val
	default:
		return val
	}
}

// startExportHeartbeat periodically refreshes export_requests.updated_at while
// an export job is actively processing so stale-claim checks never steal or
// abandon a live long-running export. Calling the returned stop function (or
// cancelling ctx) terminates the goroutine cleanly and waits for it to exit.
func (p *Processor) startExportHeartbeat(ctx context.Context, orgID, exportID string) func() {
	if p == nil || p.pool == nil {
		return func() {}
	}
	interval := p.exportHeartbeatInterval
	if interval <= 0 {
		interval = defaultExportHeartbeatInterval
	}
	scope := db.ScopeFor(p.pool, orgID)
	hbCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-hbCtx.Done():
				return
			case <-ticker.C:
				if hbCtx.Err() != nil {
					return
				}
				if _, err := scope.Exec(hbCtx,
					`UPDATE export_requests
					 SET updated_at = now()
					 WHERE organisation_id = $1 AND id = $2 AND status = 'processing'`,
					orgID, exportID,
				); err != nil && hbCtx.Err() == nil {
					p.logger.Warn("export claim heartbeat failed",
						slog.String("organisationId", orgID),
						slog.String("exportRequestId", exportID),
						slog.String("err", err.Error()),
					)
				}
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			cancel()
			<-done
		})
	}
}

func (p *Processor) handleExportGenerate(ctx context.Context, task *asynq.Task) error {
	var payload ExportPayload
	if err := json.Unmarshal(task.Payload(), &payload); err != nil || payload.ExportRequestID == "" {
		return nil
	}
	if p.pool == nil || p.s3 == nil {
		return errors.New("export dependencies unavailable")
	}
	scope := db.ScopeFor(p.pool, payload.OrganisationID)

	now := p.now()
	var (
		reportType string
		attempts   int
	)
	err := scope.QueryRow(ctx,
		`UPDATE export_requests
		 SET status = 'processing', started_at = $1, attempts = attempts + 1, updated_at = $1
		 WHERE organisation_id = $2 AND id = $3
		   AND (status = 'pending' OR (status = 'processing' AND updated_at < $4))
		 RETURNING type, attempts`,
		now, payload.OrganisationID, payload.ExportRequestID, now.Add(-exportClaimStaleWindow),
	).Scan(&reportType, &attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}

	stopHeartbeat := p.startExportHeartbeat(ctx, payload.OrganisationID, payload.ExportRequestID)
	defer stopHeartbeat()

	var buf bytes.Buffer
	// UTF-8 BOM for Excel compatibility.
	buf.WriteString("\xef\xbb\xbf")
	w := csv.NewWriter(&buf)
	var rowCount int64

	switch reportType {
	case "applications":
		_ = w.Write([]string{"id", "reference", "applicantName", "status", "priority", "createdAt"})
		rows, err := scope.Query(ctx,
			`SELECT id, reference, applicant_name, status, priority, created_at
			 FROM applications
			 WHERE organisation_id = $1 AND deleted_at IS NULL
			 ORDER BY id DESC`,
			payload.OrganisationID,
		)
		if err != nil {
			p.markExportFailed(ctx, payload.OrganisationID, payload.ExportRequestID, "query_failed")
			return err
		}
		for rows.Next() {
			var (
				id, ref, storedName, status, priority string
				createdAt                             time.Time
			)
			if err := rows.Scan(&id, &ref, &storedName, &status, &priority, &createdAt); err != nil {
				rows.Close()
				p.markExportFailed(ctx, payload.OrganisationID, payload.ExportRequestID, "scan_failed")
				return err
			}
			name := storedName
			if p.crypto != nil {
				if opened, err := p.crypto.OpenField(ctx, payload.OrganisationID, "applications", "applicant_name", id, storedName); err == nil {
					name = opened
				}
			}
			_ = w.Write([]string{
				SafeCSVCell(id),
				SafeCSVCell(ref),
				SafeCSVCell(name),
				SafeCSVCell(status),
				SafeCSVCell(priority),
				SafeCSVCell(createdAt.UTC().Format(time.RFC3339)),
			})
			rowCount++
		}
		rows.Close()
	case "decisions":
		_ = w.Write([]string{"id", "applicationId", "proposedOutcome", "finalOutcome", "status", "finalisedAt"})
		rows, err := scope.Query(ctx,
			`SELECT id, application_id, proposed_outcome, final_outcome, status, finalised_at
			 FROM decisions
			 WHERE organisation_id = $1 AND deleted_at IS NULL
			 ORDER BY id DESC`,
			payload.OrganisationID,
		)
		if err != nil {
			p.markExportFailed(ctx, payload.OrganisationID, payload.ExportRequestID, "query_failed")
			return err
		}
		for rows.Next() {
			var (
				id, appID, proposed, status string
				finalOutcome                *string
				finalisedAt                 *time.Time
			)
			if err := rows.Scan(&id, &appID, &proposed, &finalOutcome, &status, &finalisedAt); err != nil {
				rows.Close()
				return err
			}
			fo := ""
			if finalOutcome != nil {
				fo = *finalOutcome
			}
			fa := ""
			if finalisedAt != nil {
				fa = finalisedAt.UTC().Format(time.RFC3339)
			}
			_ = w.Write([]string{
				SafeCSVCell(id), SafeCSVCell(appID), SafeCSVCell(proposed),
				SafeCSVCell(fo), SafeCSVCell(status), SafeCSVCell(fa),
			})
			rowCount++
		}
		rows.Close()
	default:
		p.markExportFailed(ctx, payload.OrganisationID, payload.ExportRequestID, "unsupported_type")
		return nil
	}

	w.Flush()
	if err := w.Error(); err != nil {
		p.markExportFailed(ctx, payload.OrganisationID, payload.ExportRequestID, "csv_encode_failed")
		return err
	}

	objKey, err := storage.ObjectKey(payload.OrganisationID, "exports", payload.ExportRequestID+".csv")
	if err != nil {
		p.markExportFailed(ctx, payload.OrganisationID, payload.ExportRequestID, "invalid_key")
		return err
	}
	if err := p.s3.PutObjectBytes(ctx, storage.PutObjectParams{
		Bucket:      p.s3.EvidenceBucket(),
		Key:         objKey,
		Body:        buf.Bytes(),
		ContentType: "text/csv; charset=utf-8",
		OrgID:       payload.OrganisationID,
		Lifecycle:   "export",
	}); err != nil {
		p.markExportFailed(ctx, payload.OrganisationID, payload.ExportRequestID, "storage_write_failed")
		return err
	}

	// Stop heartbeat before committing final 'ready' status so no concurrent
	// heartbeat update contends with the completion transaction.
	stopHeartbeat()

	doneAt := p.now()
	expiresAt := doneAt.Add(exportTTL)
	tx, err := scope.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx,
		`UPDATE export_requests
		 SET status = 'ready', object_key = $1, row_count = $2,
		     expires_at = $3, completed_at = $4, error = NULL, updated_at = $4
		 WHERE organisation_id = $5 AND id = $6 AND started_at = $7`,
		objKey, rowCount, expiresAt, doneAt, payload.OrganisationID, payload.ExportRequestID, now,
	); err != nil {
		return err
	}
	role := "system"
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:         "report.exported",
		ResourceType:   "export_request",
		ResourceID:     &payload.ExportRequestID,
		Result:         audit.ResultSuccess,
		OrganisationID: &payload.OrganisationID,
		ActingRole:     &role,
		CorrelationID:  &payload.CorrelationID,
	}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (p *Processor) markExportFailed(ctx context.Context, orgID, exportID, code string) {
	if p.pool == nil {
		return
	}
	_, _ = db.ScopeFor(p.pool, orgID).Exec(ctx,
		`UPDATE export_requests SET status = 'failed', error = $1, updated_at = $2
		 WHERE organisation_id = $3 AND id = $4`,
		code, p.now(), orgID, exportID,
	)
}

func (p *Processor) handleExportSweep(ctx context.Context, task *asynq.Task) error {
	var payload TenantPayload
	if err := json.Unmarshal(task.Payload(), &payload); err != nil {
		return nil
	}
	if p.pool == nil {
		return nil
	}
	scope := db.ScopeFor(p.pool, payload.OrganisationID)
	rows, err := scope.Query(ctx,
		`SELECT id, object_key FROM export_requests
		 WHERE organisation_id = $1 AND status = 'ready' AND expires_at < $2
		 LIMIT 100`,
		payload.OrganisationID, p.now(),
	)
	if err != nil {
		return err
	}
	type expiredRow struct {
		id  string
		key *string
	}
	var expired []expiredRow
	for rows.Next() {
		var r expiredRow
		if err := rows.Scan(&r.id, &r.key); err == nil {
			expired = append(expired, r)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	for _, ex := range expired {
		if p.s3 != nil && ex.key != nil && *ex.key != "" {
			_ = p.s3.DeleteAllObjectVersions(ctx, p.s3.EvidenceBucket(), *ex.key)
		}
		if _, err := scope.Exec(ctx,
			`UPDATE export_requests SET status = 'expired', object_key = NULL, updated_at = $1
			 WHERE organisation_id = $2 AND id = $3`,
			p.now(), payload.OrganisationID, ex.id,
		); err != nil {
			return err
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// 7. SSRF-checked HMAC webhook delivery + stale sweep
// ---------------------------------------------------------------------------

func (p *Processor) handleWebhookDeliver(ctx context.Context, task *asynq.Task) error {
	var payload WebhookPayload
	if err := json.Unmarshal(task.Payload(), &payload); err != nil || payload.DeliveryID == "" {
		return nil
	}
	if p.pool == nil || p.crypto == nil {
		return errors.New("webhook delivery dependencies unavailable")
	}
	scope := db.ScopeFor(p.pool, payload.OrganisationID)

	var (
		endpointID   string
		event        string
		eventPayload []byte
		status       string
		attempts     int
	)
	err := scope.QueryRow(ctx,
		`SELECT endpoint_id, event, payload, status, attempts
		 FROM webhook_deliveries
		 WHERE organisation_id = $1 AND id = $2
		 LIMIT 1`,
		payload.OrganisationID, payload.DeliveryID,
	).Scan(&endpointID, &event, &eventPayload, &status, &attempts)
	if errors.Is(err, pgx.ErrNoRows) || status != "pending" {
		return nil
	}
	if err != nil {
		return err
	}

	attempts++
	var (
		endpointURL  string
		sealedSecret string
		active       bool
		deletedAt    *time.Time
	)
	err = scope.QueryRow(ctx,
		`SELECT url, secret, active, deleted_at
		 FROM webhook_endpoints
		 WHERE organisation_id = $1 AND id = $2
		 LIMIT 1`,
		payload.OrganisationID, endpointID,
	).Scan(&endpointURL, &sealedSecret, &active, &deletedAt)
	if errors.Is(err, pgx.ErrNoRows) || !active || deletedAt != nil {
		_, _ = scope.Exec(ctx,
			`UPDATE webhook_deliveries SET status = 'failed', attempts = $1, last_error = 'endpoint unavailable', updated_at = $2
			 WHERE organisation_id = $3 AND id = $4`,
			attempts, p.now(), payload.OrganisationID, payload.DeliveryID,
		)
		return nil
	}
	if err != nil {
		return err
	}

	// Re-check destination URL & DNS before opening any connection.
	if _, err := integrations.AssertPublicHTTPSDestination(ctx, endpointURL, p.denyCIDRs(), p.resolver); err != nil {
		if errors.Is(err, integrations.ErrDestinationRejected) {
			p.settleWebhookDelivery(ctx, payload.OrganisationID, payload.DeliveryID, endpointID, payload.CorrelationID,
				"failed", attempts, nil, "destination not allowed", nil, "integration.call_failed", "webhook.destination_not_allowed")
			return nil
		}
		giveUp := attempts >= webhookMaxAttempts
		nextStatus := "pending"
		if giveUp {
			nextStatus = "failed"
		}
		p.settleWebhookDelivery(ctx, payload.OrganisationID, payload.DeliveryID, endpointID, payload.CorrelationID,
			nextStatus, attempts, nil, "network error", nil, "integration.call_failed", "webhook.network_error")
		if giveUp {
			return nil
		}
		return err
	}

	secret, err := p.crypto.OpenField(ctx, payload.OrganisationID, "webhook_endpoints", "secret", endpointID, sealedSecret)
	if err != nil {
		giveUp := attempts >= webhookMaxAttempts
		nextStatus := "pending"
		if giveUp {
			nextStatus = "failed"
		}
		p.settleWebhookDelivery(ctx, payload.OrganisationID, payload.DeliveryID, endpointID, payload.CorrelationID,
			nextStatus, attempts, nil, "endpoint secret unavailable", nil, "integration.call_failed", "webhook.secret_unavailable")
		if giveUp {
			return nil
		}
		return err
	}

	bodyBytes, err := json.Marshal(map[string]any{
		"id":        payload.DeliveryID,
		"event":     event,
		"payload":   json.RawMessage(eventPayload),
		"timestamp": p.now().Format(time.RFC3339Nano),
	})
	if err != nil {
		return err
	}
	sig := crypto.SignWebhookPayload(secret, string(bodyBytes))

	reqCtx, cancel := context.WithTimeout(ctx, webhookRequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpointURL, bytes.NewReader(bodyBytes))
	if err != nil {
		p.settleWebhookDelivery(ctx, payload.OrganisationID, payload.DeliveryID, endpointID, payload.CorrelationID,
			"failed", attempts, nil, "destination not allowed", nil, "integration.call_failed", "webhook.destination_not_allowed")
		return nil
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(crypto.WebhookSignatureHeader, sig)
	req.Header.Set("x-blakpath-event", event)
	req.Header.Set("x-blakpath-delivery", payload.DeliveryID)

	resp, err := p.webhookHTTP.Do(req)
	if err != nil {
		if errors.Is(err, integrations.ErrDestinationRejected) {
			p.settleWebhookDelivery(ctx, payload.OrganisationID, payload.DeliveryID, endpointID, payload.CorrelationID,
				"failed", attempts, nil, "destination not allowed", nil, "integration.call_failed", "webhook.destination_not_allowed")
			return nil
		}
		giveUp := attempts >= webhookMaxAttempts
		nextStatus := "pending"
		if giveUp {
			nextStatus = "failed"
		}
		p.settleWebhookDelivery(ctx, payload.OrganisationID, payload.DeliveryID, endpointID, payload.CorrelationID,
			nextStatus, attempts, nil, "network error", nil, "integration.call_failed", "webhook.network_error")
		if giveUp {
			return nil
		}
		return err
	}
	_ = resp.Body.Close()

	code := resp.StatusCode
	if code >= 200 && code < 300 {
		deliveredAt := p.now()
		p.settleWebhookDelivery(ctx, payload.OrganisationID, payload.DeliveryID, endpointID, payload.CorrelationID,
			"delivered", attempts, &code, "", &deliveredAt, "integration.call_succeeded", "")
		return nil
	}
	// 3xx redirects are never followed and are terminal failures.
	if code >= 300 && code < 400 {
		p.settleWebhookDelivery(ctx, payload.OrganisationID, payload.DeliveryID, endpointID, payload.CorrelationID,
			"failed", attempts, &code, "redirect not followed", nil, "integration.call_failed", "webhook.redirect_not_followed")
		return nil
	}
	giveUp := attempts >= webhookMaxAttempts
	nextStatus := "pending"
	if giveUp {
		nextStatus = "failed"
	}
	reason, _ := audit.AuditReason("webhook.http_status", fmt.Sprintf("%d", code))
	p.settleWebhookDelivery(ctx, payload.OrganisationID, payload.DeliveryID, endpointID, payload.CorrelationID,
		nextStatus, attempts, &code, fmt.Sprintf("HTTP %d", code), nil, "integration.call_failed", reason)
	if giveUp {
		return nil
	}
	return fmt.Errorf("webhook delivery failed: HTTP %d", code)
}

func (p *Processor) settleWebhookDelivery(
	ctx context.Context,
	orgID, deliveryID, endpointID, correlationID string,
	status string, attempts int, responseCode *int, lastErr string, deliveredAt *time.Time,
	auditAction, auditReason string,
) {
	tx, err := db.ScopeFor(p.pool, orgID).Begin(ctx)
	if err != nil {
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var errPtr *string
	if lastErr != "" {
		errPtr = &lastErr
	}
	_, _ = tx.Exec(ctx,
		`UPDATE webhook_deliveries
		 SET status = $1, attempts = $2, last_response_code = $3,
		     last_error = $4, delivered_at = $5, updated_at = $6
		 WHERE organisation_id = $7 AND id = $8`,
		status, attempts, responseCode, errPtr, deliveredAt, p.now(), orgID, deliveryID,
	)
	role := "system"
	res := audit.ResultSuccess
	if auditAction == "integration.call_failed" {
		res = audit.ResultFailure
	}
	var reasonPtr *string
	if auditReason != "" {
		reasonPtr = &auditReason
	}
	_, _ = audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:         auditAction,
		ResourceType:   "integration",
		ResourceID:     &endpointID,
		Result:         res,
		Reason:         reasonPtr,
		OrganisationID: &orgID,
		ActingRole:     &role,
		CorrelationID:  &correlationID,
	})
	_ = tx.Commit(ctx)
}

func (p *Processor) handleWebhookSweep(ctx context.Context, task *asynq.Task) error {
	var payload TenantPayload
	if err := json.Unmarshal(task.Payload(), &payload); err != nil {
		return nil
	}
	if p.pool == nil || p.enqueuer == nil {
		return nil
	}
	scope := db.ScopeFor(p.pool, payload.OrganisationID)
	cutoff := p.now().Add(-5 * time.Minute)
	rows, err := scope.Query(ctx,
		`SELECT id FROM webhook_deliveries
		 WHERE organisation_id = $1 AND status = 'pending' AND updated_at < $2
		 ORDER BY created_at ASC
		 LIMIT 100`,
		payload.OrganisationID, cutoff,
	)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		_ = p.enqueuer.EnqueueWebhookDelivery(ctx, payload.OrganisationID, id, payload.CorrelationID)
	}
	return nil
}

// ---------------------------------------------------------------------------
// 8. Reminder sweep (calendar reminders, overdue evidence, waiting letters/invites)
// ---------------------------------------------------------------------------

func (p *Processor) handleReminderSweep(ctx context.Context, task *asynq.Task) error {
	var payload TenantPayload
	if err := json.Unmarshal(task.Payload(), &payload); err != nil {
		return nil
	}
	if p.pool == nil {
		return nil
	}
	now := p.now()
	var firstErr error
	recordErr := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}

	// 1) Due calendar reminders
	recordErr(p.sweepCalendarReminders(ctx, payload.OrganisationID, payload.CorrelationID, now))
	// 2) Overdue open evidence requests
	recordErr(p.sweepOverdueEvidenceRequests(ctx, payload.OrganisationID, payload.CorrelationID, now))
	// 3) Waiting correspondence letters & pending invitations
	if p.enqueuer != nil {
		recordErr(p.sweepWaitingEmails(ctx, payload.OrganisationID, payload.CorrelationID))
	}

	return firstErr
}

const sweepDueCalendarRemindersSQL = `
SELECT r.id, r.organisation_id, r.event_id, e.created_by_user_id,
       e.start_at, e.end_at, e.all_day, e.rrule, e.exdate, e.timezone,
       e.status, e.deleted_at, r.minutes_before, r.channel, r.sent_at
FROM calendar_event_reminders r
INNER JOIN calendar_events e ON e.id = r.event_id
WHERE r.organisation_id = $1
  AND r.sent_at IS NULL
  AND e.status = 'scheduled'
  AND e.deleted_at IS NULL
  AND (
    (e.rrule IS NULL AND e.start_at <= ($2::timestamptz + interval '7 days') AND e.start_at - (r.minutes_before * interval '1 minute') <= $2::timestamptz)
    OR (e.rrule IS NOT NULL AND e.start_at <= ($2::timestamptz + interval '7 days'))
  )
ORDER BY (e.start_at - (r.minutes_before * interval '1 minute')) ASC, r.id ASC
LIMIT $3`

func (p *Processor) sweepCalendarReminders(ctx context.Context, orgID, correlationID string, now time.Time) error {
	const limit = 100
	scope := db.ScopeFor(p.pool, orgID)
	rows, err := scope.Query(ctx, sweepDueCalendarRemindersSQL, orgID, now.UTC(), limit)
	if err != nil {
		return err
	}
	var candidates []meetings.DueReminderCandidate
	for rows.Next() {
		var c meetings.DueReminderCandidate
		if err := rows.Scan(
			&c.ReminderID, &c.OrganisationID, &c.EventID, &c.CreatedByUserID,
			&c.EventStartAt, &c.EventEndAt, &c.EventAllDay, &c.EventRRule, &c.EventExDate, &c.EventTimezone,
			&c.EventStatus, &c.EventDeletedAt, &c.MinutesBefore, &c.Channel, &c.SentAt,
		); err != nil {
			rows.Close()
			return err
		}
		candidates = append(candidates, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	due := meetings.SelectDueReminders(candidates, now, limit)
	for _, rem := range due {
		if rem.CreatedByUserID != nil && *rem.CreatedByUserID != "" {
			notifID := db.NewUUIDv7()
			dedupe := fmt.Sprintf("calendar-reminder:%s:%s:%s", rem.EventID, *rem.CreatedByUserID, rem.OccurrenceStart.UTC().Format(time.RFC3339))
			var insertedID string
			err := scope.QueryRow(ctx,
				`INSERT INTO notifications (
					id, organisation_id, user_id, type, title, resource_type, resource_id, dedupe_key
				) VALUES ($1, $2, $3, 'calendar-reminder', 'Upcoming calendar event', 'calendar_event', $4, $5)
				ON CONFLICT (organisation_id, dedupe_key) DO NOTHING
				RETURNING id`,
				notifID, orgID, *rem.CreatedByUserID, rem.EventID, dedupe,
			).Scan(&insertedID)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if err == nil && insertedID != "" && p.enqueuer != nil {
				_ = p.enqueuer.EnqueueNotificationEmail(ctx, orgID, insertedID, correlationID)
			}
		}
		if _, err := scope.Exec(ctx,
			`UPDATE calendar_event_reminders SET sent_at = $1, updated_at = $1
			 WHERE organisation_id = $2 AND id = $3`,
			now, orgID, rem.ReminderID,
		); err != nil {
			return err
		}
	}
	return nil
}

func (p *Processor) sweepOverdueEvidenceRequests(ctx context.Context, orgID, correlationID string, now time.Time) error {
	scope := db.ScopeFor(p.pool, orgID)
	rows, err := scope.Query(ctx,
		`SELECT er.id, er.application_id, a.current_assignee_user_id
		 FROM evidence_requests er
		 INNER JOIN applications a ON a.id = er.application_id
		 WHERE er.organisation_id = $1
		   AND er.status = 'open'
		   AND er.due_at < $2
		   AND er.overdue_notified_at IS NULL
		   AND a.deleted_at IS NULL
		   AND a.communications_paused_at IS NULL
		 LIMIT 100`,
		orgID, now,
	)
	if err != nil {
		return err
	}
	type overdue struct {
		reqID      string
		appID      string
		assigneeID *string
	}
	var list []overdue
	for rows.Next() {
		var o overdue
		if err := rows.Scan(&o.reqID, &o.appID, &o.assigneeID); err == nil {
			list = append(list, o)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	for _, item := range list {
		tag, err := scope.Exec(ctx,
			`UPDATE evidence_requests SET overdue_notified_at = $1, updated_at = $1
			 WHERE organisation_id = $2 AND id = $3 AND overdue_notified_at IS NULL`,
			now, orgID, item.reqID,
		)
		if err != nil || tag.RowsAffected() == 0 {
			continue
		}
		if item.assigneeID != nil && *item.assigneeID != "" {
			notifID := db.NewUUIDv7()
			dedupe := "evidence-overdue:" + item.reqID
			var insertedID string
			if err := scope.QueryRow(ctx,
				`INSERT INTO notifications (
					id, organisation_id, user_id, type, title, resource_type, resource_id, dedupe_key
				) VALUES ($1, $2, $3, 'evidence.overdue', 'Evidence request overdue', 'application', $4, $5)
				ON CONFLICT (organisation_id, dedupe_key) DO NOTHING
				RETURNING id`,
				notifID, orgID, *item.assigneeID, item.appID, dedupe,
			).Scan(&insertedID); err == nil && insertedID != "" && p.enqueuer != nil {
				_ = p.enqueuer.EnqueueNotificationEmail(ctx, orgID, insertedID, correlationID)
			}
		}
	}
	return nil
}

func (p *Processor) sweepWaitingEmails(ctx context.Context, orgID, correlationID string) error {
	scope := db.ScopeFor(p.pool, orgID)

	rows, err := scope.Query(ctx,
		`SELECT id FROM correspondence_messages
		 WHERE organisation_id = $1 AND awaiting_delivery = true
		 ORDER BY created_at ASC LIMIT 50`,
		orgID,
	)
	if err != nil {
		return err
	}
	var letterIDs []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			letterIDs = append(letterIDs, id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range letterIDs {
		_ = p.enqueuer.EnqueueLetterEmail(ctx, orgID, id, correlationID)
	}

	invRows, err := scope.Query(ctx,
		`SELECT id FROM membership_invitations
		 WHERE organisation_id = $1 AND status = 'pending' AND token_seal IS NOT NULL
		 ORDER BY created_at ASC LIMIT 50`,
		orgID,
	)
	if err != nil {
		return err
	}
	var invIDs []string
	for invRows.Next() {
		var id string
		if invRows.Scan(&id) == nil {
			invIDs = append(invIDs, id)
		}
	}
	invRows.Close()
	if err := invRows.Err(); err != nil {
		return err
	}
	for _, id := range invIDs {
		_ = p.enqueuer.EnqueueInvitationEmail(ctx, orgID, "membership", id, correlationID)
	}
	return nil
}

// ---------------------------------------------------------------------------
// 9. Encryption backfill (legacy plaintext -> v2 tenant envelopes)
// ---------------------------------------------------------------------------

func (p *Processor) handleEncryptionBackfill(ctx context.Context, task *asynq.Task) error {
	var payload EncryptionBackfillPayload
	if err := json.Unmarshal(task.Payload(), &payload); err != nil {
		return nil
	}
	if p.pool == nil || p.crypto == nil {
		return errors.New("encryption backfill dependencies unavailable")
	}
	scope := db.ScopeFor(p.pool, payload.OrganisationID)

	var (
		rows pgx.Rows
		err  error
	)
	if payload.Cursor != "" && db.IsUUID(payload.Cursor) {
		rows, err = scope.Query(ctx,
			`SELECT id, applicant_name, reference FROM applications
			 WHERE organisation_id = $1 AND id > $2
			 ORDER BY id ASC LIMIT $3`,
			payload.OrganisationID, payload.Cursor, backfillBatchSize,
		)
	} else {
		rows, err = scope.Query(ctx,
			`SELECT id, applicant_name, reference FROM applications
			 WHERE organisation_id = $1
			 ORDER BY id ASC LIMIT $2`,
			payload.OrganisationID, backfillBatchSize,
		)
	}
	if err != nil {
		return err
	}

	type appRow struct {
		id, name, ref string
	}
	var batch []appRow
	for rows.Next() {
		var r appRow
		if err := rows.Scan(&r.id, &r.name, &r.ref); err == nil {
			batch = append(batch, r)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	bidxKey, bidxErr := p.crypto.BlindIndexKey(ctx, payload.OrganisationID)
	for _, r := range batch {
		if crypto.IsEnvelopeString(r.name) {
			continue
		}
		sealed, err := p.crypto.SealField(ctx, payload.OrganisationID, "applications", "applicant_name", r.id, r.name)
		if err != nil {
			return err
		}
		if bidxErr == nil && len(bidxKey) > 0 {
			nameBidx := crypto.BlindIndex(bidxKey, r.name)
			tokenBidx := crypto.BlindIndexTokens(bidxKey, r.name)
			refBidx := crypto.BlindIndex(bidxKey, r.ref)
			_, _ = scope.Exec(ctx,
				`UPDATE applications
				 SET applicant_name = $1, applicant_name_bidx = $2,
				     applicant_name_token_bidx = $3, reference_bidx = COALESCE(reference_bidx, $4),
				     updated_at = $5
				 WHERE organisation_id = $6 AND id = $7`,
				sealed, nameBidx, tokenBidx, refBidx, p.now(), payload.OrganisationID, r.id,
			)
		} else {
			_, _ = scope.Exec(ctx,
				`UPDATE applications SET applicant_name = $1, updated_at = $2
				 WHERE organisation_id = $3 AND id = $4`,
				sealed, p.now(), payload.OrganisationID, r.id,
			)
		}
	}

	if len(batch) == backfillBatchSize && p.enqueuer != nil {
		nextCursor := batch[len(batch)-1].id
		_ = p.enqueuer.EnqueueEncryptionBackfill(ctx, payload.OrganisationID, nextCursor, payload.CorrelationID)
	}
	return nil
}

// ---------------------------------------------------------------------------
// 10. Key health check (EXEMPT from tenant key gate — never deadlocks!)
// ---------------------------------------------------------------------------

func (p *Processor) handleKeyHealthCheck(ctx context.Context, task *asynq.Task) error {
	var payload TenantPayload
	if err := json.Unmarshal(task.Payload(), &payload); err != nil {
		return nil
	}
	if p.pool == nil || p.crypto == nil {
		return errors.New("key health dependencies unavailable")
	}
	scope := db.ScopeFor(p.pool, payload.OrganisationID)

	var (
		kmsKeyARN        string
		prevStatus       string
		validationStatus string
		canaryCiphertext *string
		lastHealthState  *string
	)
	err := scope.QueryRow(ctx,
		`SELECT kms_key_arn, status, validation_status, canary_ciphertext, last_health_state
		 FROM organisation_keys
		 WHERE organisation_id = $1
		 LIMIT 1`,
		payload.OrganisationID,
	).Scan(&kmsKeyARN, &prevStatus, &validationStatus, &canaryCiphertext, &lastHealthState)
	if errors.Is(err, pgx.ErrNoRows) || validationStatus != "passed" {
		return nil
	}
	if err != nil {
		return err
	}

	nextStatus := "active"
	nextState := "Enabled"
	if canaryCiphertext == nil || *canaryCiphertext == "" {
		nextStatus = "unavailable"
		nextState = "CanaryMissing"
	} else {
		blob, decErr := base64.StdEncoding.DecodeString(*canaryCiphertext)
		if decErr != nil {
			nextStatus = "unavailable"
			nextState = "CanaryInvalid"
		} else {
			encCtx := crypto.EncryptionContext{
				OrgID:   payload.OrganisationID,
				Purpose: keyValidationPurpose,
			}.ToMap()
			pt, err := p.crypto.Provider().DecryptDataKey(ctx, kmsKeyARN, blob, encCtx)
			if err != nil {
				var kmsErr *crypto.KMSKeyAccessError
				if errors.As(err, &kmsErr) {
					nextState = kmsErr.KMSError
					if kmsErr.KMSError == "DisabledException" {
						nextStatus = "disabled"
					} else {
						nextStatus = "unavailable"
					}
				} else {
					nextStatus = "unavailable"
					nextState = "DecryptFailed"
				}
				p.crypto.EvictOrganisation(payload.OrganisationID)
			} else {
				crypto.ZeroBytes(pt)
			}
		}
	}

	prevState := ""
	if lastHealthState != nil {
		prevState = *lastHealthState
	}
	alerted := prevState != nextState && !(prevState == "" && nextState == "Enabled")
	if alerted {
		p.logger.Warn("tenant encryption key health transition",
			slog.String("signal", "tenant_key_health_changed"),
			slog.Bool("alert", nextStatus != "active"),
			slog.String("organisationId", payload.OrganisationID),
			slog.String("previousState", prevState),
			slog.String("healthState", nextState),
			slog.String("status", nextStatus),
		)
	}

	now := p.now()
	_, err = scope.Exec(ctx,
		`UPDATE organisation_keys
		 SET status = $1, last_health_at = $2, last_health_state = $3, updated_at = $2
		 WHERE organisation_id = $4`,
		nextStatus, now, nextState, payload.OrganisationID,
	)
	return err
}

// ---------------------------------------------------------------------------
// 11. Key re-wrap (CMK replacement)
// ---------------------------------------------------------------------------

// KeyRewrapColumn describes one sealed text column within a KeyRewrapTarget.
type KeyRewrapColumn struct {
	Name     string
	Nullable bool
}

// KeyRewrapTarget describes one tenant-scoped table whose encrypted columns
// are re-wrapped during an organisation CMK rotation.
type KeyRewrapTarget struct {
	Table   string
	Columns []KeyRewrapColumn
}

// KeyRewrapTargets defines the deterministic order of tables and sealed
// columns re-wrapped by handleKeyRewrap during CMK rotation.
var KeyRewrapTargets = []KeyRewrapTarget{
	{
		Table: "applications",
		Columns: []KeyRewrapColumn{
			{Name: "applicant_name", Nullable: false},
		},
	},
	{
		Table: "outlook_calendar_connections",
		Columns: []KeyRewrapColumn{
			{Name: "access_token_enc", Nullable: false},
			{Name: "refresh_token_enc", Nullable: false},
			{Name: "delta_link_enc", Nullable: true},
		},
	},
	{
		Table: "outlook_calendar_oauth_states",
		Columns: []KeyRewrapColumn{
			{Name: "code_verifier_enc", Nullable: false},
		},
	},
}

func parseKeyRewrapCursor(cursor string) (targetIdx int, rowID string) {
	c := strings.TrimSpace(cursor)
	if c == "" {
		return 0, ""
	}
	// Legacy bare UUID cursor resumes on applications.
	if db.IsUUID(c) {
		return 0, c
	}
	table, id, ok := strings.Cut(c, ":")
	if !ok {
		return 0, ""
	}
	for i, target := range KeyRewrapTargets {
		if target.Table == table {
			if db.IsUUID(id) {
				return i, id
			}
			return i, ""
		}
	}
	return 0, ""
}

func formatKeyRewrapCursor(table, rowID string) string {
	return table + ":" + rowID
}

func (p *Processor) rewrapApplicationsBatch(ctx context.Context, orgID, rowCursor string) (rewrapped int, lastID string, batchLen int, err error) {
	scope := db.ScopeFor(p.pool, orgID)
	var rows pgx.Rows
	if rowCursor != "" && db.IsUUID(rowCursor) {
		rows, err = scope.Query(ctx,
			`SELECT id, applicant_name FROM applications
			 WHERE organisation_id = $1 AND id > $2
			 ORDER BY id ASC LIMIT $3`,
			orgID, rowCursor, backfillBatchSize,
		)
	} else {
		rows, err = scope.Query(ctx,
			`SELECT id, applicant_name FROM applications
			 WHERE organisation_id = $1
			 ORDER BY id ASC LIMIT $2`,
			orgID, backfillBatchSize,
		)
	}
	if err != nil {
		return 0, "", 0, err
	}
	type item struct{ id, val string }
	var batch []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.id, &it.val); err != nil {
			rows.Close()
			return 0, "", 0, err
		}
		batch = append(batch, it)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, "", 0, err
	}

	for _, it := range batch {
		pt, err := p.crypto.OpenField(ctx, orgID, "applications", "applicant_name", it.id, it.val)
		if err != nil {
			return rewrapped, lastID, len(batch), err
		}
		sealed, err := p.crypto.SealField(ctx, orgID, "applications", "applicant_name", it.id, pt)
		if err != nil {
			return rewrapped, lastID, len(batch), err
		}
		if _, err := scope.Exec(ctx,
			`UPDATE applications SET applicant_name = $1, updated_at = $2
			 WHERE organisation_id = $3 AND id = $4`,
			sealed, p.now(), orgID, it.id,
		); err != nil {
			return rewrapped, lastID, len(batch), err
		}
		rewrapped++
		lastID = it.id
	}
	return rewrapped, lastID, len(batch), nil
}

func (p *Processor) rewrapOutlookConnectionsBatch(ctx context.Context, orgID, rowCursor string) (rewrapped int, lastID string, batchLen int, err error) {
	scope := db.ScopeFor(p.pool, orgID)
	var rows pgx.Rows
	if rowCursor != "" && db.IsUUID(rowCursor) {
		rows, err = scope.Query(ctx,
			`SELECT id, access_token_enc, refresh_token_enc, delta_link_enc
			 FROM outlook_calendar_connections
			 WHERE organisation_id = $1 AND id > $2
			 ORDER BY id ASC LIMIT $3`,
			orgID, rowCursor, backfillBatchSize,
		)
	} else {
		rows, err = scope.Query(ctx,
			`SELECT id, access_token_enc, refresh_token_enc, delta_link_enc
			 FROM outlook_calendar_connections
			 WHERE organisation_id = $1
			 ORDER BY id ASC LIMIT $2`,
			orgID, backfillBatchSize,
		)
	}
	if err != nil {
		return 0, "", 0, err
	}
	type connItem struct {
		id         string
		accessEnc  string
		refreshEnc string
		deltaEnc   *string
	}
	var batch []connItem
	for rows.Next() {
		var it connItem
		if err := rows.Scan(&it.id, &it.accessEnc, &it.refreshEnc, &it.deltaEnc); err != nil {
			rows.Close()
			return 0, "", 0, err
		}
		batch = append(batch, it)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, "", 0, err
	}

	for _, it := range batch {
		accessPT, err := p.crypto.OpenField(ctx, orgID, "outlook_calendar_connections", "access_token_enc", it.id, it.accessEnc)
		if err != nil {
			return rewrapped, lastID, len(batch), err
		}
		newAccess, err := p.crypto.SealField(ctx, orgID, "outlook_calendar_connections", "access_token_enc", it.id, accessPT)
		if err != nil {
			return rewrapped, lastID, len(batch), err
		}

		refreshPT, err := p.crypto.OpenField(ctx, orgID, "outlook_calendar_connections", "refresh_token_enc", it.id, it.refreshEnc)
		if err != nil {
			return rewrapped, lastID, len(batch), err
		}
		newRefresh, err := p.crypto.SealField(ctx, orgID, "outlook_calendar_connections", "refresh_token_enc", it.id, refreshPT)
		if err != nil {
			return rewrapped, lastID, len(batch), err
		}

		fieldsInRow := 2
		var newDelta *string
		if it.deltaEnc != nil && *it.deltaEnc != "" {
			deltaPT, err := p.crypto.OpenField(ctx, orgID, "outlook_calendar_connections", "delta_link_enc", it.id, *it.deltaEnc)
			if err != nil {
				return rewrapped, lastID, len(batch), err
			}
			sealedDelta, err := p.crypto.SealField(ctx, orgID, "outlook_calendar_connections", "delta_link_enc", it.id, deltaPT)
			if err != nil {
				return rewrapped, lastID, len(batch), err
			}
			newDelta = &sealedDelta
			fieldsInRow++
		} else {
			newDelta = it.deltaEnc
		}

		if _, err := scope.Exec(ctx,
			`UPDATE outlook_calendar_connections
			 SET access_token_enc = $1, refresh_token_enc = $2, delta_link_enc = $3, updated_at = $4
			 WHERE organisation_id = $5 AND id = $6`,
			newAccess, newRefresh, newDelta, p.now(), orgID, it.id,
		); err != nil {
			return rewrapped, lastID, len(batch), err
		}
		rewrapped += fieldsInRow
		lastID = it.id
	}
	return rewrapped, lastID, len(batch), nil
}

func (p *Processor) rewrapOutlookOAuthStatesBatch(ctx context.Context, orgID, rowCursor string) (rewrapped int, lastID string, batchLen int, err error) {
	scope := db.ScopeFor(p.pool, orgID)
	var rows pgx.Rows
	if rowCursor != "" && db.IsUUID(rowCursor) {
		rows, err = scope.Query(ctx,
			`SELECT id, code_verifier_enc
			 FROM outlook_calendar_oauth_states
			 WHERE organisation_id = $1 AND id > $2
			 ORDER BY id ASC LIMIT $3`,
			orgID, rowCursor, backfillBatchSize,
		)
	} else {
		rows, err = scope.Query(ctx,
			`SELECT id, code_verifier_enc
			 FROM outlook_calendar_oauth_states
			 WHERE organisation_id = $1
			 ORDER BY id ASC LIMIT $2`,
			orgID, backfillBatchSize,
		)
	}
	if err != nil {
		return 0, "", 0, err
	}
	type stateItem struct{ id, verifierEnc string }
	var batch []stateItem
	for rows.Next() {
		var it stateItem
		if err := rows.Scan(&it.id, &it.verifierEnc); err != nil {
			rows.Close()
			return 0, "", 0, err
		}
		batch = append(batch, it)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, "", 0, err
	}

	for _, it := range batch {
		verifierPT, err := p.crypto.OpenField(ctx, orgID, "outlook_calendar_oauth_states", "code_verifier_enc", it.id, it.verifierEnc)
		if err != nil {
			return rewrapped, lastID, len(batch), err
		}
		newVerifier, err := p.crypto.SealField(ctx, orgID, "outlook_calendar_oauth_states", "code_verifier_enc", it.id, verifierPT)
		if err != nil {
			return rewrapped, lastID, len(batch), err
		}
		if _, err := scope.Exec(ctx,
			`UPDATE outlook_calendar_oauth_states
			 SET code_verifier_enc = $1
			 WHERE organisation_id = $2 AND id = $3`,
			newVerifier, orgID, it.id,
		); err != nil {
			return rewrapped, lastID, len(batch), err
		}
		rewrapped++
		lastID = it.id
	}
	return rewrapped, lastID, len(batch), nil
}

func (p *Processor) handleKeyRewrap(ctx context.Context, task *asynq.Task) error {
	var payload KeyRewrapPayload
	if err := json.Unmarshal(task.Payload(), &payload); err != nil || payload.RewrapID == "" {
		return nil
	}
	if p.pool == nil || p.crypto == nil {
		return errors.New("key rewrap dependencies unavailable")
	}
	scope := db.ScopeFor(p.pool, payload.OrganisationID)

	var (
		status      string
		phase       string
		fieldCursor *string
	)
	err := scope.QueryRow(ctx,
		`SELECT status, phase, field_cursor
		 FROM organisation_key_rewraps
		 WHERE organisation_id = $1 AND id = $2
		 LIMIT 1`,
		payload.OrganisationID, payload.RewrapID,
	).Scan(&status, &phase, &fieldCursor)
	if errors.Is(err, pgx.ErrNoRows) || status != "running" {
		return nil
	}
	if err != nil {
		return err
	}

	cursor := ""
	if fieldCursor != nil {
		cursor = *fieldCursor
	}
	targetIdx, rowCursor := parseKeyRewrapCursor(cursor)

	totalRewrapped := 0
	for i := targetIdx; i < len(KeyRewrapTargets); i++ {
		target := KeyRewrapTargets[i]
		cur := ""
		if i == targetIdx {
			cur = rowCursor
		}

		var (
			rewrapped int
			lastID    string
			batchLen  int
		)
		switch target.Table {
		case "applications":
			rewrapped, lastID, batchLen, err = p.rewrapApplicationsBatch(ctx, payload.OrganisationID, cur)
		case "outlook_calendar_connections":
			rewrapped, lastID, batchLen, err = p.rewrapOutlookConnectionsBatch(ctx, payload.OrganisationID, cur)
		case "outlook_calendar_oauth_states":
			rewrapped, lastID, batchLen, err = p.rewrapOutlookOAuthStatesBatch(ctx, payload.OrganisationID, cur)
		}
		if err != nil {
			return err
		}
		totalRewrapped += rewrapped

		if batchLen == backfillBatchSize && lastID != "" {
			nextCursor := formatKeyRewrapCursor(target.Table, lastID)
			_, err = scope.Exec(ctx,
				`UPDATE organisation_key_rewraps
				 SET fields_done = fields_done + $1, field_cursor = $2, updated_at = $3
				 WHERE organisation_id = $4 AND id = $5`,
				totalRewrapped, nextCursor, p.now(), payload.OrganisationID, payload.RewrapID,
			)
			if err != nil {
				return err
			}
			if p.enqueuer != nil {
				_ = p.enqueuer.EnqueueKeyRewrap(ctx, payload.OrganisationID, payload.RewrapID, payload.CorrelationID)
			}
			return nil
		}
	}

	now := p.now()
	_, err = scope.Exec(ctx,
		`UPDATE organisation_key_rewraps
		 SET fields_done = fields_done + $1, field_cursor = NULL, phase = 'done', status = 'completed',
		     finished_at = $2, updated_at = $2
		 WHERE organisation_id = $3 AND id = $4`,
		totalRewrapped, now, payload.OrganisationID, payload.RewrapID,
	)
	return err
}

// ---------------------------------------------------------------------------
// 12. Auth email (password reset)
// ---------------------------------------------------------------------------

func (p *Processor) handleAuthEmailReset(ctx context.Context, task *asynq.Task) error {
	var payload AuthEmailPayload
	if err := json.Unmarshal(task.Payload(), &payload); err != nil {
		return nil
	}
	if err := ValidateAuthEmailPayload(payload); err != nil {
		p.logger.Error("dropped malformed auth email job", slog.String("scope", "auth-email"))
		return nil
	}
	if p.email == nil {
		return errors.New("auth-email sender unavailable")
	}
	tmpl := email.PasswordResetEmail(payload.Name, payload.URL)
	return p.email.Send(ctx, email.SendInput{
		To:      payload.To,
		Subject: tmpl.Subject,
		Text:    tmpl.Text,
	})
}

// ---------------------------------------------------------------------------
// 13. Legacy application import (chunked, idempotent, tenant-encrypted staging)
// ---------------------------------------------------------------------------

func (p *Processor) handleImportApplications(ctx context.Context, task *asynq.Task) error {
	var payload ImportApplicationsPayload
	if err := json.Unmarshal(task.Payload(), &payload); err != nil || payload.ImportJobID == "" {
		return nil
	}
	if p.pool == nil || p.crypto == nil {
		return errors.New("import worker dependencies unavailable")
	}
	return applications.ProcessImportJob(
		ctx,
		p.pool,
		p.crypto,
		payload.OrganisationID,
		payload.ImportJobID,
		payload.CorrelationID,
		p.now,
	)
}

// ---------------------------------------------------------------------------
// 14. Microsoft Outlook Calendar bilateral sync (sweep, connection, push)
// ---------------------------------------------------------------------------

func (p *Processor) handleOutlookSyncSweep(ctx context.Context, task *asynq.Task) error {
	var payload TenantPayload
	if err := json.Unmarshal(task.Payload(), &payload); err != nil {
		return nil
	}
	if p.outlook == nil {
		return nil
	}
	return p.outlook.SweepOrganisation(ctx, payload.OrganisationID, payload.CorrelationID)
}

func (p *Processor) handleOutlookSyncConnection(ctx context.Context, task *asynq.Task) error {
	var payload OutlookSyncConnectionPayload
	if err := json.Unmarshal(task.Payload(), &payload); err != nil || payload.ConnectionID == "" {
		return nil
	}
	if p.outlook == nil {
		return nil
	}
	trigger := outlook.TriggerScheduled
	fullResync := false
	switch payload.SyncMode {
	case "webhook":
		trigger = outlook.TriggerWebhook
	case "full":
		trigger = outlook.TriggerInitial
		fullResync = true
	}
	_, err := p.outlook.SyncConnection(ctx, payload.OrganisationID, payload.ConnectionID, outlook.SyncOptions{
		Trigger:    trigger,
		FullResync: fullResync,
	})
	if errors.Is(err, outlook.ErrSyncInProgress) || errors.Is(err, outlook.ErrReauthRequired) {
		return nil
	}
	if appErr, ok := db.AsAppError(err); ok && (appErr.HTTPStatus == 404 || appErr.HTTPStatus == 409) {
		return nil
	}
	return err
}

func (p *Processor) handleOutlookSyncPush(ctx context.Context, task *asynq.Task) error {
	var payload OutlookSyncPushPayload
	if err := json.Unmarshal(task.Payload(), &payload); err != nil || payload.EntityID == "" {
		return nil
	}
	if p.outlook == nil {
		return nil
	}
	return p.outlook.PushLocalEntity(ctx, payload.OrganisationID, payload.EntityType, payload.EntityID, payload.SyncMode == "delete")
}
