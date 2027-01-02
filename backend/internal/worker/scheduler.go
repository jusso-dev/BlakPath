package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/hibiken/asynq"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	schedulerPrefix = "bp:scheduled:"

	// Default periodic intervals matching worker/scheduler.ts.
	DefaultAuditVerifyInterval       = 1 * time.Hour
	DefaultRetentionSweepInterval    = 24 * time.Hour
	DefaultReminderSweepInterval     = 15 * time.Minute
	DefaultWebhookSweepInterval      = 15 * time.Minute
	DefaultKeyHealthInterval         = 5 * time.Minute
	DefaultEvidenceScanSweepInterval = 5 * time.Minute
	DefaultExportSweepInterval       = 15 * time.Minute
	DefaultOutlookSyncSweepInterval  = 10 * time.Minute
	DefaultScheduleSyncInterval      = 5 * time.Minute
)

// SchedulerIntervals configures periodic maintenance intervals.
type SchedulerIntervals struct {
	AuditVerify       time.Duration
	RetentionSweep    time.Duration
	ReminderSweep     time.Duration
	WebhookSweep      time.Duration
	KeyHealth         time.Duration
	EvidenceScanSweep time.Duration
	ExportSweep       time.Duration
	OutlookSyncSweep  time.Duration
	Sync              time.Duration
}

// DefaultSchedulerIntervals returns the standard maintenance schedule intervals.
func DefaultSchedulerIntervals() SchedulerIntervals {
	return SchedulerIntervals{
		AuditVerify:       DefaultAuditVerifyInterval,
		RetentionSweep:    DefaultRetentionSweepInterval,
		ReminderSweep:     DefaultReminderSweepInterval,
		WebhookSweep:      DefaultWebhookSweepInterval,
		KeyHealth:         DefaultKeyHealthInterval,
		EvidenceScanSweep: DefaultEvidenceScanSweepInterval,
		ExportSweep:       DefaultExportSweepInterval,
		OutlookSyncSweep:  DefaultOutlookSyncSweepInterval,
		Sync:              DefaultScheduleSyncInterval,
	}
}

// TenantSchedulerID builds a deterministic non-PII schedule key for one queue and org.
func TenantSchedulerID(queue, orgID string) string {
	return fmt.Sprintf("%s%s:%s", schedulerPrefix, queue, orgID)
}

func cronSpecForInterval(d time.Duration) string {
	if d < time.Minute {
		d = time.Minute
	}
	return "@every " + d.Round(time.Second).String()
}

type asynqRegistrar interface {
	Register(cronspec string, task *asynq.Task, opts ...asynq.Option) (string, error)
	Unregister(entryID string) error
	Start() error
	Shutdown()
}

// ReconcileResult reports how many periodic entries were reconciled.
type ReconcileResult struct {
	ActiveTenants int
	Registered    int
	Removed       int
}

// Scheduler manages durable periodic maintenance schedules across active
// organisations plus the platform audit chain.
type Scheduler struct {
	registrar asynqRegistrar
	pool      *pgxpool.Pool
	intervals SchedulerIntervals
	logger    *slog.Logger

	mu      sync.Mutex
	entries map[string]string // logical key -> asynq entryID
}

// NewScheduler constructs a Scheduler backed by asynq.Scheduler over redisURL.
func NewScheduler(redisURL string, pool *pgxpool.Pool, intervals SchedulerIntervals, logger *slog.Logger) (*Scheduler, error) {
	opt, err := ParseRedisOpt(redisURL)
	if err != nil {
		return nil, err
	}
	if logger == nil {
		logger = slog.Default()
	}
	intervals = fillDefaultIntervals(intervals)
	as := asynq.NewScheduler(opt, &asynq.SchedulerOpts{
		Location: time.UTC,
	})
	return &Scheduler{
		registrar: as,
		pool:      pool,
		intervals: intervals,
		logger:    logger,
		entries:   make(map[string]string),
	}, nil
}

// NewSchedulerWithRegistrar constructs a Scheduler over a mock registrar (for tests).
func NewSchedulerWithRegistrar(registrar asynqRegistrar, intervals SchedulerIntervals, logger *slog.Logger) *Scheduler {
	if logger == nil {
		logger = slog.Default()
	}
	return &Scheduler{
		registrar: registrar,
		intervals: fillDefaultIntervals(intervals),
		logger:    logger,
		entries:   make(map[string]string),
	}
}

func fillDefaultIntervals(in SchedulerIntervals) SchedulerIntervals {
	def := DefaultSchedulerIntervals()
	if in.AuditVerify <= 0 {
		in.AuditVerify = def.AuditVerify
	}
	if in.RetentionSweep <= 0 {
		in.RetentionSweep = def.RetentionSweep
	}
	if in.ReminderSweep <= 0 {
		in.ReminderSweep = def.ReminderSweep
	}
	if in.WebhookSweep <= 0 {
		in.WebhookSweep = def.WebhookSweep
	}
	if in.KeyHealth <= 0 {
		in.KeyHealth = def.KeyHealth
	}
	if in.EvidenceScanSweep <= 0 {
		in.EvidenceScanSweep = def.EvidenceScanSweep
	}
	if in.ExportSweep <= 0 {
		in.ExportSweep = def.ExportSweep
	}
	if in.OutlookSyncSweep <= 0 {
		in.OutlookSyncSweep = def.OutlookSyncSweep
	}
	if in.Sync <= 0 {
		in.Sync = def.Sync
	}
	return in
}

// Reconcile synchronises registered periodic tasks so every active orgID (plus
// the platform audit chain) has up-to-date schedules and any inactive org's
// schedules are unregistered.
func (s *Scheduler) Reconcile(activeOrgIDs []string) (ReconcileResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	type desiredEntry struct {
		key      string
		spec     string
		taskType string
		queue    string
		payload  []byte
		maxRetry int
	}

	desired := make(map[string]desiredEntry)
	addEntry := func(key, spec, taskType, queue string, payloadObj any, maxRetry int) error {
		b, err := json.Marshal(payloadObj)
		if err != nil {
			return err
		}
		desired[key] = desiredEntry{
			key:      key,
			spec:     spec,
			taskType: taskType,
			queue:    queue,
			payload:  b,
			maxRetry: maxRetry,
		}
		return nil
	}

	// Platform audit chain schedule (organisation_id IS NULL).
	platKey := TenantSchedulerID(QueueAuditVerify, PlatformChainID)
	if err := addEntry(
		platKey,
		cronSpecForInterval(s.intervals.AuditVerify),
		TaskAuditVerify,
		QueueAuditVerify,
		AuditVerifyPayload{
			OrganisationID: PlatformChainID,
			CorrelationID:  platKey,
			PlatformChain:  true,
		},
		3,
	); err != nil {
		return ReconcileResult{}, err
	}

	seen := make(map[string]struct{}, len(activeOrgIDs))
	uniqueOrgs := make([]string, 0, len(activeOrgIDs))
	for _, orgID := range activeOrgIDs {
		if orgID == "" {
			continue
		}
		if _, dup := seen[orgID]; dup {
			continue
		}
		seen[orgID] = struct{}{}
		uniqueOrgs = append(uniqueOrgs, orgID)
	}

	for _, orgID := range uniqueOrgs {
		tenantJobs := []struct {
			queue    string
			taskType string
			every    time.Duration
			maxRetry int
		}{
			{QueueAuditVerify, TaskAuditVerify, s.intervals.AuditVerify, 3},
			{QueueRetention, TaskRetentionSweep, s.intervals.RetentionSweep, 3},
			{QueueReminder, TaskReminderSweep, s.intervals.ReminderSweep, 3},
			{QueueWebhook, TaskWebhookSweep, s.intervals.WebhookSweep, 3},
			{QueueKeyHealth, TaskKeyHealthCheck, s.intervals.KeyHealth, 3},
			{QueueMalwareScan, TaskMalwareScanSweep, s.intervals.EvidenceScanSweep, 3},
			{QueueExport, TaskExportSweep, s.intervals.ExportSweep, 3},
			{QueueOutlookSync, TaskOutlookSyncSweep, s.intervals.OutlookSyncSweep, 3},
		}
		for _, tj := range tenantJobs {
			key := TenantSchedulerID(tj.queue, orgID)
			if err := addEntry(
				key,
				cronSpecForInterval(tj.every),
				tj.taskType,
				tj.queue,
				TenantPayload{OrganisationID: orgID, CorrelationID: key},
				tj.maxRetry,
			); err != nil {
				return ReconcileResult{}, err
			}
		}
	}

	var res ReconcileResult
	res.ActiveTenants = len(uniqueOrgs)

	// Unregister schedules for organisations that are no longer active.
	for key, entryID := range s.entries {
		if _, ok := desired[key]; !ok {
			if err := s.registrar.Unregister(entryID); err != nil {
				return res, err
			}
			delete(s.entries, key)
			res.Removed++
		}
	}

	// Register missing schedules.
	for key, d := range desired {
		if _, exists := s.entries[key]; exists {
			continue
		}
		entryID, err := s.registrar.Register(
			d.spec,
			asynq.NewTask(d.taskType, d.payload),
			asynq.Queue(d.queue),
			asynq.MaxRetry(d.maxRetry),
		)
		if err != nil {
			return res, err
		}
		s.entries[key] = entryID
		res.Registered++
	}

	return res, nil
}

// SyncFromDB queries active organisations from Postgres and reconciles schedules.
func (s *Scheduler) SyncFromDB(ctx context.Context) (ReconcileResult, error) {
	if s.pool == nil {
		return s.Reconcile(nil)
	}
	rows, err := s.pool.Query(ctx, `SELECT id FROM organisations WHERE status = 'active'`)
	if err != nil {
		return ReconcileResult{}, err
	}
	var orgIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return ReconcileResult{}, err
		}
		orgIDs = append(orgIDs, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return ReconcileResult{}, err
	}
	return s.Reconcile(orgIDs)
}

// Start reconciles active tenant schedules immediately, starts the Asynq
// scheduler, and launches a periodic reconciliation goroutine stopped when ctx
// is cancelled.
func (s *Scheduler) Start(ctx context.Context) error {
	report, err := s.SyncFromDB(ctx)
	if err != nil {
		return err
	}
	s.logger.Info("tenant maintenance schedules synchronised",
		slog.Int("activeTenants", report.ActiveTenants),
		slog.Int("registered", report.Registered),
		slog.Int("removed", report.Removed),
	)
	if err := s.registrar.Start(); err != nil {
		return err
	}

	go func() {
		ticker := time.NewTicker(s.intervals.Sync)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if next, err := s.SyncFromDB(ctx); err != nil {
					s.logger.Error("tenant schedule synchronisation failed", slog.String("err", err.Error()))
				} else if next.Registered > 0 || next.Removed > 0 {
					s.logger.Info("tenant maintenance schedules updated",
						slog.Int("activeTenants", next.ActiveTenants),
						slog.Int("registered", next.Registered),
						slog.Int("removed", next.Removed),
					)
				}
			}
		}
	}()
	return nil
}

// Shutdown stops the Asynq scheduler gracefully.
func (s *Scheduler) Shutdown() {
	if s != nil && s.registrar != nil {
		s.registrar.Shutdown()
	}
}
