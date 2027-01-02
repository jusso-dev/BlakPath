package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hibiken/asynq"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/config"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/email"
	"github.com/jusso-dev/BlakPath/backend/internal/observability"
	"github.com/jusso-dev/BlakPath/backend/internal/tenantcrypto"
)

func strPtr(s string) *string { return &s }

type mockTaskClient struct {
	mu    sync.Mutex
	tasks []*asynq.Task
}

func (m *mockTaskClient) EnqueueContext(_ context.Context, task *asynq.Task, _ ...asynq.Option) (*asynq.TaskInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tasks = append(m.tasks, task)
	return &asynq.TaskInfo{ID: "mock-task"}, nil
}

func (m *mockTaskClient) Close() error { return nil }

type mockRegistrar struct {
	mu          sync.Mutex
	nextID      int
	registered  map[string]*asynq.Task
	unregCalled int
	started     bool
	shutdown    bool
}

func newMockRegistrar() *mockRegistrar {
	return &mockRegistrar{registered: make(map[string]*asynq.Task)}
}

func (m *mockRegistrar) Register(_ string, task *asynq.Task, _ ...asynq.Option) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextID++
	id := "entry-" + string(rune('a'+m.nextID))
	m.registered[id] = task
	return id, nil
}

func (m *mockRegistrar) Unregister(entryID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.registered, entryID)
	m.unregCalled++
	return nil
}

func (m *mockRegistrar) Start() error {
	m.started = true
	return nil
}

func (m *mockRegistrar) Shutdown() {
	m.shutdown = true
}

func TestAll15QueuesRegistered(t *testing.T) {
	if len(AllQueues) != 15 {
		t.Fatalf("len(AllQueues) = %d, want 15", len(AllQueues))
	}
	weights := DefaultQueueWeights()
	if len(weights) != 15 {
		t.Fatalf("len(DefaultQueueWeights) = %d, want 15", len(weights))
	}
	for _, q := range AllQueues {
		if weights[q] <= 0 {
			t.Errorf("queue %q missing positive weight", q)
		}
	}
}

func TestIDsOnlyPayloadValidation(t *testing.T) {
	orgID := db.NewUUIDv7()
	evID := db.NewUUIDv7()

	validPayloads := []struct {
		queue string
		body  string
	}{
		{QueueMalwareScan, `{"organisationId":"` + orgID + `","correlationId":"corr-1","evidenceId":"` + evID + `"}`},
		{QueueImport, `{"organisationId":"` + orgID + `","correlationId":"corr-1","importJobId":"` + evID + `"}`},
		{QueueEmail, `{"organisationId":"` + orgID + `","correlationId":"corr-1","invitationId":"` + evID + `","kind":"membership"}`},
		{QueueEncryptionBackfill, `{"organisationId":"` + orgID + `","correlationId":"corr-1","cursor":"` + evID + `"}`},
		{QueueOutlookSync, `{"organisationId":"` + orgID + `","correlationId":"corr-1","connectionId":"` + evID + `","syncMode":"webhook"}`},
		{QueueOutlookSync, `{"organisationId":"` + orgID + `","correlationId":"corr-1","entityType":"calendar_event","entityId":"` + evID + `","syncMode":"upsert"}`},
		{QueueAuditVerify, `{"organisationId":"platform","correlationId":"bp:scheduled:audit-verify:platform","platformChain":true}`},
	}
	for _, tc := range validPayloads {
		if err := ValidateTenantPayload(tc.queue, []byte(tc.body)); err != nil {
			t.Errorf("expected valid payload on %s, got err=%v", tc.queue, err)
		}
	}

	invalidPayloads := []struct {
		name  string
		queue string
		body  string
	}{
		{"PII email field", QueueEmail, `{"organisationId":"` + orgID + `","correlationId":"c1","email":"person@example.test"}`},
		{"PII rows on import queue", QueueImport, `{"organisationId":"` + orgID + `","correlationId":"c1","importJobId":"` + evID + `","rows":[{"applicantName":"Jane"}]}`},
		{"PII applicantName field", QueueNotification, `{"organisationId":"` + orgID + `","correlationId":"c1","applicantName":"Jane"}`},
		{"PII body field", QueueEmail, `{"organisationId":"` + orgID + `","correlationId":"c1","body":"secret link"}`},
		{"non-UUID orgId on tenant queue", QueueWebhook, `{"organisationId":"not-a-uuid","correlationId":"c1","deliveryId":"` + evID + `"}`},
		{"platform sentinel rejected on non-audit queue", QueueRetention, `{"organisationId":"platform","correlationId":"c1","platformChain":true}`},
		{"missing correlationId", QueueRetention, `{"organisationId":"` + orgID + `"}`},
		{"invalid email kind", QueueEmail, `{"organisationId":"` + orgID + `","correlationId":"c1","invitationId":"` + evID + `","kind":"reset"}`},
		{"invalid outlook syncMode", QueueOutlookSync, `{"organisationId":"` + orgID + `","correlationId":"c1","connectionId":"` + evID + `","syncMode":"arbitrary"}`},
		{"invalid outlook entityType", QueueOutlookSync, `{"organisationId":"` + orgID + `","correlationId":"c1","entityType":"applicant","entityId":"` + evID + `"}`},
		{"PII subject on outlook queue", QueueOutlookSync, `{"organisationId":"` + orgID + `","correlationId":"c1","connectionId":"` + evID + `","subject":"Confidential Meeting"}`},
	}
	for _, tc := range invalidPayloads {
		if err := ValidateTenantPayload(tc.queue, []byte(tc.body)); err == nil {
			t.Errorf("case %q: expected payload rejection, got nil", tc.name)
		}
	}
}

func TestPreProcessorGatesAndKeyHealthExemption(t *testing.T) {
	orgID := db.NewUUIDv7()
	tenantPayload := []byte(`{"organisationId":"` + orgID + `","correlationId":"corr-1"}`)
	platformAuditPayload := []byte(`{"organisationId":"platform","correlationId":"sched-1","platformChain":true}`)

	activeOrg := func(context.Context, string) (string, bool, error) { return "active", true, nil }
	suspendedOrg := func(context.Context, string) (string, bool, error) { return "suspended", true, nil }
	missingOrg := func(context.Context, string) (string, bool, error) { return "", false, nil }
	disabledKey := func(context.Context, string) (*string, error) { return strPtr("disabled"), nil }
	activeKey := func(context.Context, string) (*string, error) { return strPtr("active"), nil }
	preEnrollKey := func(context.Context, string) (*string, error) { return nil, nil }

	t.Run("drops suspended and missing organisations", func(t *testing.T) {
		res, err := RunPreProcessorGates(context.Background(), QueueWebhook, tenantPayload, suspendedOrg, activeKey)
		if err != nil || !res.Drop || res.Reason != "organisation_not_active" {
			t.Fatalf("suspended org res=%+v err=%v", res, err)
		}
		res2, err := RunPreProcessorGates(context.Background(), QueueWebhook, tenantPayload, missingOrg, activeKey)
		if err != nil || !res2.Drop || res2.Reason != "organisation_not_found" {
			t.Fatalf("missing org res=%+v err=%v", res2, err)
		}
	})

	t.Run("pauses regular tenant jobs when tenant key is disabled", func(t *testing.T) {
		res, err := RunPreProcessorGates(context.Background(), QueueMalwareScan, tenantPayload, activeOrg, disabledKey)
		if err != nil || !res.Pause || res.Allow {
			t.Fatalf("expected pause when key disabled, got res=%+v err=%v", res, err)
		}
	})

	t.Run("exempts key-health from tenant key gate so key-health never deadlocks", func(t *testing.T) {
		if !IsExemptFromKeyGate(QueueKeyHealth, tenantPayload) {
			t.Fatalf("expected QueueKeyHealth to be exempt from key gate")
		}
		res, err := RunPreProcessorGates(context.Background(), QueueKeyHealth, tenantPayload, activeOrg, disabledKey)
		if err != nil || !res.Allow || res.Pause {
			t.Fatalf("key-health must run even when tenant key is disabled, got res=%+v err=%v", res, err)
		}
	})

	t.Run("exempts platform audit-verify from org and key gates", func(t *testing.T) {
		if !IsExemptFromKeyGate(QueueAuditVerify, platformAuditPayload) {
			t.Fatalf("expected platform audit-verify to be exempt from key gate")
		}
		res, err := RunPreProcessorGates(context.Background(), QueueAuditVerify, platformAuditPayload, missingOrg, disabledKey)
		if err != nil || !res.Allow {
			t.Fatalf("platform audit-verify must bypass tenant gates, got res=%+v err=%v", res, err)
		}
	})

	t.Run("allows pre-enrolment org (no key row yet) and draft/onboarding/active orgs", func(t *testing.T) {
		for _, st := range []string{"draft", "onboarding", "active"} {
			loader := func(context.Context, string) (string, bool, error) { return st, true, nil }
			res, err := RunPreProcessorGates(context.Background(), QueueEmail, tenantPayload, loader, preEnrollKey)
			if err != nil || !res.Allow {
				t.Fatalf("status=%s expected Allow, got res=%+v err=%v", st, res, err)
			}
		}
	})
}

func TestEnqueuerValidatesIDsOnlyAndEnqueues(t *testing.T) {
	mc := &mockTaskClient{}
	enq := NewEnqueuerWithClient(mc)
	orgID := db.NewUUIDv7()
	id := db.NewUUIDv7()

	// Refuses PII payload at enqueue time.
	_, err := enq.EnqueueTenantTask(context.Background(), QueueEmail, TaskEmailDeliver, map[string]any{
		"organisationId": orgID,
		"correlationId":  "c1",
		"recipientEmail": "pii@example.test",
	})
	if !errors.Is(err, ErrPayloadInvalid) {
		t.Fatalf("expected ErrPayloadInvalid for PII payload, got %v", err)
	}

	if err := enq.EnqueueWebhookDelivery(context.Background(), orgID, id, "corr-w"); err != nil {
		t.Fatalf("EnqueueWebhookDelivery: %v", err)
	}
	if err := enq.EnqueueMalwareScan(context.Background(), orgID, id, "corr-m"); err != nil {
		t.Fatalf("EnqueueMalwareScan: %v", err)
	}
	if err := enq.EnqueueMalwareScanDLQ(context.Background(), orgID, id, "corr-dlq"); err != nil {
		t.Fatalf("EnqueueMalwareScanDLQ: %v", err)
	}
	if err := enq.EnqueueApplicationImport(context.Background(), orgID, id, "corr-imp"); err != nil {
		t.Fatalf("EnqueueApplicationImport: %v", err)
	}
	if err := enq.EnqueueOutlookSyncConnection(context.Background(), orgID, id, "webhook", "corr-out-conn"); err != nil {
		t.Fatalf("EnqueueOutlookSyncConnection: %v", err)
	}
	if err := enq.EnqueueOutlookSyncPush(context.Background(), orgID, "calendar_event", id, false, "corr-out-push"); err != nil {
		t.Fatalf("EnqueueOutlookSyncPush: %v", err)
	}
	if err := enq.EnqueueAuthEmail(context.Background(), AuthEmailPayload{
		Kind: "password-reset",
		To:   "user@example.test",
		Name: "Alex",
		URL:  "https://app.example/reset?token=abc",
	}); err != nil {
		t.Fatalf("EnqueueAuthEmail: %v", err)
	}
	if len(mc.tasks) != 7 {
		t.Fatalf("enqueued tasks = %d, want 7", len(mc.tasks))
	}
}

func TestServeMuxGateMiddlewareAndAuthEmailHandler(t *testing.T) {
	orgID := db.NewUUIDv7()
	tenantPayload, _ := json.Marshal(TenantPayload{OrganisationID: orgID, CorrelationID: "c1"})

	// 1) Paused tenant key returns ErrTenantKeyPaused (including import queue!)
	procPaused := NewProcessor(Deps{
		OrgLoader: func(context.Context, string) (string, bool, error) { return "active", true, nil },
		KeyLoader: func(context.Context, string) (*string, error) { return strPtr("disabled"), nil },
	})
	mux := procPaused.ServeMux()
	err := mux.ProcessTask(context.Background(), asynq.NewTask(TaskRetentionSweep, tenantPayload))
	if !errors.Is(err, ErrTenantKeyPaused) {
		t.Fatalf("paused task err = %v, want ErrTenantKeyPaused", err)
	}
	importPayload, _ := json.Marshal(ImportApplicationsPayload{
		OrganisationID: orgID,
		CorrelationID:  "c-imp",
		ImportJobID:    db.NewUUIDv7(),
	})
	if err := mux.ProcessTask(context.Background(), asynq.NewTask(TaskImportApplications, importPayload)); !errors.Is(err, ErrTenantKeyPaused) {
		t.Fatalf("paused import task err = %v, want ErrTenantKeyPaused", err)
	}

	// 2) Inactive org drops silently (nil) without invoking handler
	procSuspended := NewProcessor(Deps{
		OrgLoader: func(context.Context, string) (string, bool, error) { return "suspended", true, nil },
		KeyLoader: func(context.Context, string) (*string, error) { return strPtr("active"), nil },
	})
	if err := procSuspended.ServeMux().ProcessTask(context.Background(), asynq.NewTask(TaskRetentionSweep, tenantPayload)); err != nil {
		t.Fatalf("suspended org task should drop with nil, got %v", err)
	}
	if err := procSuspended.ServeMux().ProcessTask(context.Background(), asynq.NewTask(TaskImportApplications, importPayload)); err != nil {
		t.Fatalf("suspended org import task should drop with nil, got %v", err)
	}

	// 3) auth-email delivers password reset over local mock SMTP listener
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	receivedCh := make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = conn.Write([]byte("220 mock ESMTP\r\n"))
		buf := make([]byte, 4096)
		var transcript strings.Builder
		for {
			_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			n, rErr := conn.Read(buf)
			if n > 0 {
				chunk := string(buf[:n])
				transcript.WriteString(chunk)
				switch {
				case strings.Contains(chunk, "EHLO"), strings.Contains(chunk, "HELO"):
					_, _ = conn.Write([]byte("250 OK\r\n"))
				case strings.Contains(chunk, "MAIL FROM"):
					_, _ = conn.Write([]byte("250 OK\r\n"))
				case strings.Contains(chunk, "RCPT TO"):
					_, _ = conn.Write([]byte("250 OK\r\n"))
				case strings.Contains(chunk, "DATA"):
					_, _ = conn.Write([]byte("354 End data\r\n"))
				case strings.Contains(chunk, "\r\n.\r\n"):
					_, _ = conn.Write([]byte("250 Queued\r\n"))
				case strings.Contains(chunk, "QUIT"):
					_, _ = conn.Write([]byte("221 Bye\r\n"))
					receivedCh <- transcript.String()
					return
				}
			}
			if rErr != nil {
				receivedCh <- transcript.String()
				return
			}
		}
	}()

	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port := 0
	for _, ch := range portStr {
		port = port*10 + int(ch-'0')
	}
	sender, err := email.NewSender(context.Background(), email.Config{
		Transport: email.TransportSMTP,
		NodeEnv:   "test",
		SMTPHost:  host,
		SMTPPort:  port,
		From:      "BlakPath <no-reply@blakpath.local>",
	}, nil, nil)
	if err != nil {
		t.Fatalf("NewSender: %v", err)
	}

	procAuth := NewProcessor(Deps{Email: sender})
	rawAuth, _ := json.Marshal(AuthEmailPayload{
		Kind: "password-reset",
		To:   "alex@example.test",
		Name: "Alex",
		URL:  "https://app.example/reset?token=xyz",
	})
	if err := procAuth.ServeMux().ProcessTask(context.Background(), asynq.NewTask(TaskAuthEmailReset, rawAuth)); err != nil {
		t.Fatalf("auth-email ProcessTask failed: %v", err)
	}
	select {
	case msg := <-receivedCh:
		if !strings.Contains(msg, "Reset your BlakPath password") {
			t.Fatalf("SMTP transcript missing reset subject: %q", msg)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for mock SMTP delivery")
	}
}

func TestSchedulerReconciliation(t *testing.T) {
	reg := newMockRegistrar()
	sched := NewSchedulerWithRegistrar(reg, DefaultSchedulerIntervals(), nil)

	orgA := db.NewUUIDv7()
	orgB := db.NewUUIDv7()

	// 2 active orgs -> 1 platform audit + 2*8 tenant schedules = 17 entries
	res1, err := sched.Reconcile([]string{orgA, orgB, orgA})
	if err != nil {
		t.Fatalf("Reconcile 1: %v", err)
	}
	if res1.ActiveTenants != 2 || res1.Registered != 17 || res1.Removed != 0 {
		t.Fatalf("Reconcile 1 = %+v, want ActiveTenants=2 Registered=17 Removed=0", res1)
	}

	// Re-running with same set is idempotent.
	res2, err := sched.Reconcile([]string{orgA, orgB})
	if err != nil {
		t.Fatalf("Reconcile 2: %v", err)
	}
	if res2.Registered != 0 || res2.Removed != 0 {
		t.Fatalf("Reconcile 2 = %+v, want 0 registered/removed", res2)
	}

	// Suspending orgB unregisters its 8 schedules while keeping platform + orgA (9 total).
	res3, err := sched.Reconcile([]string{orgA})
	if err != nil {
		t.Fatalf("Reconcile 3: %v", err)
	}
	if res3.Removed != 8 || len(reg.registered) != 9 {
		t.Fatalf("Reconcile 3 = %+v len=%d, want Removed=8 len=9", res3, len(reg.registered))
	}
}

func TestSafeCSVCellAndRetryBackoff(t *testing.T) {
	for _, dangerous := range []string{"=SUM(A1)", "+cmd", "-1+1", "@SUM", "\tfoo", "\rbar"} {
		got := SafeCSVCell(dangerous)
		if !strings.HasPrefix(got, "'") {
			t.Errorf("SafeCSVCell(%q) = %q, expected leading quote", dangerous, got)
		}
	}
	if SafeCSVCell("Normal Name") != "Normal Name" {
		t.Fatalf("unexpected escaping of safe string")
	}

	if d := RetryDelayForTask(0, TaskWebhookDeliver); d != 1*time.Minute {
		t.Fatalf("webhook attempt 0 delay = %v, want 1m", d)
	}
	if d := RetryDelayForTask(7, TaskWebhookDeliver); d != 12*time.Hour {
		t.Fatalf("webhook attempt 7 delay = %v, want 12h", d)
	}
	if d := RetryDelayForTask(0, TaskMalwareScan); d != 15*time.Second {
		t.Fatalf("scan attempt 0 delay = %v, want 15s", d)
	}
}

func openWorkerTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://blakpath:blakpath@127.0.0.1:5432/blakpath"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pool, err := db.NewPool(ctx, &config.Config{DatabaseURL: dsn, DatabasePoolMax: 5}, db.RoleWorker)
	if err != nil {
		t.Skipf("Postgres not available: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestWorkerObservabilityMetricsAndEMFLogs(t *testing.T) {
	reg := observability.NewRegistry()
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))

	orgID := db.NewUUIDv7()
	activeOrg := func(context.Context, string) (string, bool, error) { return "active", true, nil }
	activeKey := func(context.Context, string) (*string, error) { return strPtr("active"), nil }
	disabledKey := func(context.Context, string) (*string, error) { return strPtr("disabled"), nil }

	// 1. Processed task (reminder sweep with nil pool completes cleanly -> processed)
	procOK := NewProcessor(Deps{
		Logger:    logger,
		Metrics:   reg,
		OrgLoader: activeOrg,
		KeyLoader: activeKey,
	})
	remPayload, _ := json.Marshal(TenantPayload{OrganisationID: orgID, CorrelationID: "corr-obs-1"})
	if err := procOK.ServeMux().ProcessTask(context.Background(), asynq.NewTask(TaskReminderSweep, remPayload)); err != nil {
		t.Fatalf("reminder task failed: %v", err)
	}

	// 2. Paused task (disabled tenant key -> ErrTenantKeyPaused -> retried)
	procPaused := NewProcessor(Deps{
		Logger:    logger,
		Metrics:   reg,
		OrgLoader: activeOrg,
		KeyLoader: disabledKey,
	})
	retPayload, _ := json.Marshal(TenantPayload{OrganisationID: orgID, CorrelationID: "corr-obs-2"})
	if err := procPaused.ServeMux().ProcessTask(context.Background(), asynq.NewTask(TaskRetentionSweep, retPayload)); !errors.Is(err, ErrTenantKeyPaused) {
		t.Fatalf("expected ErrTenantKeyPaused, got %v", err)
	}

	// 3. Failed task (auth-email with nil email sender -> failed; must NEVER log recipient PII!)
	procFail := NewProcessor(Deps{
		Logger:  logger,
		Metrics: reg,
	})
	secretEmail := "sensitive-person@example.test"
	secretResetURL := "https://app.example/reset?token=super-secret-reset-token-999"
	authPayload, _ := json.Marshal(AuthEmailPayload{
		Kind: "password-reset",
		To:   secretEmail,
		Name: "Sensitive Applicant Name",
		URL:  secretResetURL,
	})
	if err := procFail.ServeMux().ProcessTask(context.Background(), asynq.NewTask(TaskAuthEmailReset, authPayload)); err == nil {
		t.Fatalf("expected auth-email failure when Email sender is nil")
	}

	var promBuf bytes.Buffer
	if err := reg.WritePrometheus(&promBuf); err != nil {
		t.Fatalf("WritePrometheus: %v", err)
	}
	prom := promBuf.String()
	for _, want := range []string{
		`blakpath_worker_jobs_processed_total{queue="reminder"} 1`,
		`blakpath_worker_job_duration_ms_count{queue="reminder"} 1`,
		`blakpath_worker_jobs_retried_total{queue="retention"} 1`,
		`blakpath_worker_job_duration_ms_count{queue="retention"} 1`,
		`blakpath_worker_jobs_failed_total{queue="auth-email"} 1`,
		`blakpath_worker_job_duration_ms_count{queue="auth-email"} 1`,
	} {
		if !strings.Contains(prom, want) {
			t.Errorf("Prometheus output missing %q\nfull output:\n%s", want, prom)
		}
	}

	logs := logBuf.String()
	for _, pii := range []string{secretEmail, "super-secret-reset-token-999", "Sensitive Applicant Name"} {
		if strings.Contains(logs, pii) {
			t.Fatalf("worker observability logs leaked PII %q:\n%s", pii, logs)
		}
		if strings.Contains(prom, pii) {
			t.Fatalf("worker Prometheus metrics leaked PII %q:\n%s", pii, prom)
		}
	}

	// Verify CloudWatch EMF structured metric records exist for processed, retried, and failed outcomes.
	foundMetrics := make(map[string]bool)
	for _, line := range strings.Split(strings.TrimSpace(logs), "\n") {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			continue
		}
		if rec["signal"] != "worker_job_completed" {
			continue
		}
		if _, ok := rec["_aws"].(map[string]any); !ok {
			t.Errorf("metric log missing _aws CloudWatch EMF block: %v", rec)
		}
		if rec["component"] != "worker" {
			t.Errorf("metric log component = %v, want worker", rec["component"])
		}
		m, _ := rec["metric"].(string)
		q, _ := rec["queue"].(string)
		o, _ := rec["outcome"].(string)
		foundMetrics[m+":"+q+":"+o] = true
	}
	for _, key := range []string{
		"WorkerJobDurationMs:reminder:processed",
		"WorkerJobsProcessed:reminder:processed",
		"WorkerJobDurationMs:retention:retried",
		"WorkerJobsRetried:retention:retried",
		"WorkerJobDurationMs:auth-email:failed",
		"WorkerJobsFailed:auth-email:failed",
	} {
		if !foundMetrics[key] {
			t.Errorf("missing expected CloudWatch EMF metric event %q; saw %v", key, foundMetrics)
		}
	}
}

func TestKeyRewrapTargetsAndOutlookTokenRotation(t *testing.T) {
	// 1. Declarative coverage assertions (always run, no DB required).
	wantCols := map[string][]string{
		"applications":                  {"applicant_name"},
		"outlook_calendar_connections":  {"access_token_enc", "refresh_token_enc", "delta_link_enc"},
		"outlook_calendar_oauth_states": {"code_verifier_enc"},
	}
	if len(KeyRewrapTargets) < len(wantCols) {
		t.Fatalf("len(KeyRewrapTargets) = %d, want at least %d", len(KeyRewrapTargets), len(wantCols))
	}
	seen := make(map[string]map[string]bool)
	for _, target := range KeyRewrapTargets {
		cols := make(map[string]bool)
		for _, c := range target.Columns {
			cols[c.Name] = true
		}
		seen[target.Table] = cols
	}
	for table, cols := range wantCols {
		got, ok := seen[table]
		if !ok {
			t.Fatalf("KeyRewrapTargets missing table %q", table)
		}
		for _, col := range cols {
			if !got[col] {
				t.Errorf("KeyRewrapTargets[%q] missing column %q", table, col)
			}
		}
	}

	// Cursor parser backward compatibility & table-prefixed resume.
	uid := db.NewUUIDv7()
	if idx, id := parseKeyRewrapCursor(""); idx != 0 || id != "" {
		t.Fatalf("empty cursor = (%d, %q), want (0, \"\")", idx, id)
	}
	if idx, id := parseKeyRewrapCursor(uid); idx != 0 || id != uid {
		t.Fatalf("legacy uuid cursor = (%d, %q), want (0, %q)", idx, id, uid)
	}
	if idx, id := parseKeyRewrapCursor(formatKeyRewrapCursor("outlook_calendar_connections", uid)); idx != 1 || id != uid {
		t.Fatalf("outlook_calendar_connections cursor = (%d, %q), want (1, %q)", idx, id, uid)
	}
	if idx, id := parseKeyRewrapCursor(formatKeyRewrapCursor("outlook_calendar_oauth_states", uid)); idx != 2 || id != uid {
		t.Fatalf("outlook_calendar_oauth_states cursor = (%d, %q), want (2, %q)", idx, id, uid)
	}

	// 2. End-to-end Postgres CMK rotation test verifying Outlook tokens & PKCE verifier re-wrap cleanly.
	pool := openWorkerTestPool(t)
	ctx := context.Background()

	orgID := db.NewUUIDv7()
	userID1 := db.NewUUIDv7()
	userID2 := db.NewUUIDv7()
	appID := db.NewUUIDv7()
	connID1 := db.NewUUIDv7()
	connID2 := db.NewUUIDv7()
	stateID := db.NewUUIDv7()
	rewrapID := db.NewUUIDv7()

	keyARNv1 := "arn:aws:kms:ap-southeast-2:123456789012:key/11111111-1111-4111-8111-111111111111"
	keyARNv2 := "arn:aws:kms:ap-southeast-2:123456789012:key/22222222-2222-4222-8222-222222222222"

	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM organisations WHERE id = $1`, orgID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = ANY($1::uuid[])`, []string{userID1, userID2})
	})

	if _, err := pool.Exec(ctx,
		`INSERT INTO organisations (id, legal_name, slug, status)
		 VALUES ($1, 'Rewrap Test Org', $2, 'active')`,
		orgID, "rewrap-org-"+orgID[len(orgID)-8:],
	); err != nil {
		t.Fatalf("insert org: %v", err)
	}
	for i, uid := range []string{userID1, userID2} {
		if _, err := pool.Exec(ctx,
			`INSERT INTO users (id, name, email, email_verified)
			 VALUES ($1, $2, $3, true)`,
			uid, "Rewrap User", "rewrap-"+string(rune('a'+i))+"-"+uid[len(uid)-6:]+"@example.test",
		); err != nil {
			t.Fatalf("insert user: %v", err)
		}
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO organisation_keys (id, organisation_id, custody_mode, kms_key_arn, key_version, status, validation_status)
		 VALUES ($1, $2, 'client_owned', $3, 1, 'active', 'passed')`,
		db.NewUUIDv7(), orgID, keyARNv1,
	); err != nil {
		t.Fatalf("insert org key v1: %v", err)
	}

	prov, err := crypto.NewLocalKeyProvider(crypto.DevLocalKey)
	if err != nil {
		t.Fatalf("NewLocalKeyProvider: %v", err)
	}
	tcSvc := tenantcrypto.NewService(pool, &config.Config{NodeEnv: "test"}, prov)

	origName := "Narelle Yorta Yorta"
	origAccess1 := "ms-access-token-1-secret"
	origRefresh1 := "ms-refresh-token-1-secret"
	origDelta1 := "https://graph.microsoft.com/v1.0/me/calendars/delta?$deltatoken=abc123"
	origAccess2 := "ms-access-token-2-secret"
	origRefresh2 := "ms-refresh-token-2-secret"
	origVerifier := "pkce-code-verifier-secret-xyz"

	sealedNameV1, err := tcSvc.SealField(ctx, orgID, "applications", "applicant_name", appID, origName)
	if err != nil {
		t.Fatalf("seal applicant_name v1: %v", err)
	}
	sealedAccess1V1, err := tcSvc.SealField(ctx, orgID, "outlook_calendar_connections", "access_token_enc", connID1, origAccess1)
	if err != nil {
		t.Fatalf("seal access_token_enc 1 v1: %v", err)
	}
	sealedRefresh1V1, err := tcSvc.SealField(ctx, orgID, "outlook_calendar_connections", "refresh_token_enc", connID1, origRefresh1)
	if err != nil {
		t.Fatalf("seal refresh_token_enc 1 v1: %v", err)
	}
	sealedDelta1V1, err := tcSvc.SealField(ctx, orgID, "outlook_calendar_connections", "delta_link_enc", connID1, origDelta1)
	if err != nil {
		t.Fatalf("seal delta_link_enc 1 v1: %v", err)
	}
	sealedAccess2V1, err := tcSvc.SealField(ctx, orgID, "outlook_calendar_connections", "access_token_enc", connID2, origAccess2)
	if err != nil {
		t.Fatalf("seal access_token_enc 2 v1: %v", err)
	}
	sealedRefresh2V1, err := tcSvc.SealField(ctx, orgID, "outlook_calendar_connections", "refresh_token_enc", connID2, origRefresh2)
	if err != nil {
		t.Fatalf("seal refresh_token_enc 2 v1: %v", err)
	}
	sealedVerifierV1, err := tcSvc.SealField(ctx, orgID, "outlook_calendar_oauth_states", "code_verifier_enc", stateID, origVerifier)
	if err != nil {
		t.Fatalf("seal code_verifier_enc v1: %v", err)
	}

	if _, err := pool.Exec(ctx,
		`INSERT INTO applications (id, organisation_id, reference, applicant_name, status, priority)
		 VALUES ($1, $2, 'APP-REWRAP-1', $3, 'draft', 'normal')`,
		appID, orgID, sealedNameV1,
	); err != nil {
		t.Fatalf("insert application: %v", err)
	}

	now := time.Now().UTC()
	if _, err := pool.Exec(ctx,
		`INSERT INTO outlook_calendar_connections (
			id, organisation_id, user_id, microsoft_user_id,
			access_token_enc, refresh_token_enc, token_expires_at, scopes,
			outlook_calendar_id, outlook_calendar_name, delta_link_enc
		) VALUES
			($1, $2, $3, 'ms-user-1', $4, $5, $6, 'Calendars.ReadWrite', 'cal-1', 'Calendar', $7),
			($8, $2, $9, 'ms-user-2', $10, $11, $6, 'Calendars.ReadWrite', 'cal-2', 'Calendar', NULL)`,
		connID1, orgID, userID1, sealedAccess1V1, sealedRefresh1V1, now.Add(time.Hour), sealedDelta1V1,
		connID2, userID2, sealedAccess2V1, sealedRefresh2V1,
	); err != nil {
		t.Fatalf("insert outlook_calendar_connections: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO outlook_calendar_oauth_states (
			id, organisation_id, user_id, state_hash, code_verifier_enc, return_path, expires_at
		) VALUES ($1, $2, $3, $4, $5, '/meetings', $6)`,
		stateID, orgID, userID1, crypto.SHA256Hex("state-"+stateID), sealedVerifierV1, now.Add(15*time.Minute),
	); err != nil {
		t.Fatalf("insert outlook_calendar_oauth_states: %v", err)
	}

	// Rotate org CMK from keyARNv1 -> keyARNv2 (retaining previous_kms_key_arn during rewrap).
	if _, err := pool.Exec(ctx,
		`UPDATE organisation_keys
		 SET kms_key_arn = $1, key_version = 2,
		     previous_kms_key_arn = $2, previous_key_version = 1,
		     updated_at = $3
		 WHERE organisation_id = $4`,
		keyARNv2, keyARNv1, now, orgID,
	); err != nil {
		t.Fatalf("rotate org key to v2: %v", err)
	}
	tcSvc.EvictOrganisation(orgID)

	if _, err := pool.Exec(ctx,
		`INSERT INTO organisation_key_rewraps (
			id, organisation_id, from_kms_key_arn, from_key_version, to_kms_key_arn, to_key_version, status, phase
		) VALUES ($1, $2, $3, 1, $4, 2, 'running', 'fields')`,
		rewrapID, orgID, keyARNv1, keyARNv2,
	); err != nil {
		t.Fatalf("insert organisation_key_rewraps: %v", err)
	}

	proc := NewProcessor(Deps{
		Pool:   pool,
		Crypto: tcSvc,
	})
	rewrapPayload, _ := json.Marshal(KeyRewrapPayload{
		OrganisationID: orgID,
		CorrelationID:  "corr-rewrap-1",
		RewrapID:       rewrapID,
	})
	if err := proc.ServeMux().ProcessTask(ctx, asynq.NewTask(TaskKeyRewrap, rewrapPayload)); err != nil {
		t.Fatalf("handleKeyRewrap failed: %v", err)
	}

	var (
		rwStatus string
		rwPhase  string
		rwDone   int
		rwCursor *string
	)
	if err := pool.QueryRow(ctx,
		`SELECT status::text, phase, fields_done, field_cursor
		 FROM organisation_key_rewraps
		 WHERE organisation_id = $1 AND id = $2`,
		orgID, rewrapID,
	).Scan(&rwStatus, &rwPhase, &rwDone, &rwCursor); err != nil {
		t.Fatalf("read rewrap row: %v", err)
	}
	// 1 application + 3 fields on conn1 + 2 fields on conn2 + 1 oauth state = 7 fields
	if rwStatus != "completed" || rwPhase != "done" || rwDone != 7 || rwCursor != nil {
		t.Fatalf("rewrap state = (status=%q phase=%q done=%d cursor=%v), want (completed, done, 7, nil)", rwStatus, rwPhase, rwDone, rwCursor)
	}

	// Revoke old CMK (keyARNv1) and clear DEK cache — every re-wrapped column MUST still decrypt via keyARNv2!
	if err := prov.DisableKey(keyARNv1, "disabled"); err != nil {
		t.Fatalf("DisableKey v1: %v", err)
	}
	tcSvc.EvictOrganisation(orgID)

	var gotNameEnc string
	if err := pool.QueryRow(ctx, `SELECT applicant_name FROM applications WHERE id = $1`, appID).Scan(&gotNameEnc); err != nil {
		t.Fatalf("read app: %v", err)
	}
	if gotNameEnc == sealedNameV1 {
		t.Fatalf("applications.applicant_name was not re-wrapped")
	}
	if pt, err := tcSvc.OpenField(ctx, orgID, "applications", "applicant_name", appID, gotNameEnc); err != nil || pt != origName {
		t.Fatalf("open re-wrapped applicant_name = (%q, %v), want (%q, nil)", pt, err, origName)
	}

	var gotAccess1, gotRefresh1 string
	var gotDelta1 *string
	if err := pool.QueryRow(ctx,
		`SELECT access_token_enc, refresh_token_enc, delta_link_enc
		 FROM outlook_calendar_connections WHERE id = $1`, connID1,
	).Scan(&gotAccess1, &gotRefresh1, &gotDelta1); err != nil {
		t.Fatalf("read conn1: %v", err)
	}
	if gotAccess1 == sealedAccess1V1 || gotRefresh1 == sealedRefresh1V1 || gotDelta1 == nil || *gotDelta1 == sealedDelta1V1 {
		t.Fatalf("conn1 Outlook tokens were not re-wrapped")
	}
	if pt, err := tcSvc.OpenField(ctx, orgID, "outlook_calendar_connections", "access_token_enc", connID1, gotAccess1); err != nil || pt != origAccess1 {
		t.Fatalf("open re-wrapped access_token_enc 1 = (%q, %v)", pt, err)
	}
	if pt, err := tcSvc.OpenField(ctx, orgID, "outlook_calendar_connections", "refresh_token_enc", connID1, gotRefresh1); err != nil || pt != origRefresh1 {
		t.Fatalf("open re-wrapped refresh_token_enc 1 = (%q, %v)", pt, err)
	}
	if pt, err := tcSvc.OpenField(ctx, orgID, "outlook_calendar_connections", "delta_link_enc", connID1, *gotDelta1); err != nil || pt != origDelta1 {
		t.Fatalf("open re-wrapped delta_link_enc 1 = (%q, %v)", pt, err)
	}

	var gotAccess2, gotRefresh2 string
	var gotDelta2 *string
	if err := pool.QueryRow(ctx,
		`SELECT access_token_enc, refresh_token_enc, delta_link_enc
		 FROM outlook_calendar_connections WHERE id = $1`, connID2,
	).Scan(&gotAccess2, &gotRefresh2, &gotDelta2); err != nil {
		t.Fatalf("read conn2: %v", err)
	}
	if gotDelta2 != nil {
		t.Fatalf("expected NULL delta_link_enc on conn2 to stay NULL, got %q", *gotDelta2)
	}
	if pt, err := tcSvc.OpenField(ctx, orgID, "outlook_calendar_connections", "access_token_enc", connID2, gotAccess2); err != nil || pt != origAccess2 {
		t.Fatalf("open re-wrapped access_token_enc 2 = (%q, %v)", pt, err)
	}
	if pt, err := tcSvc.OpenField(ctx, orgID, "outlook_calendar_connections", "refresh_token_enc", connID2, gotRefresh2); err != nil || pt != origRefresh2 {
		t.Fatalf("open re-wrapped refresh_token_enc 2 = (%q, %v)", pt, err)
	}

	var gotVerifierEnc string
	if err := pool.QueryRow(ctx,
		`SELECT code_verifier_enc FROM outlook_calendar_oauth_states WHERE id = $1`, stateID,
	).Scan(&gotVerifierEnc); err != nil {
		t.Fatalf("read oauth state: %v", err)
	}
	if gotVerifierEnc == sealedVerifierV1 {
		t.Fatalf("outlook_calendar_oauth_states.code_verifier_enc was not re-wrapped")
	}
	if pt, err := tcSvc.OpenField(ctx, orgID, "outlook_calendar_oauth_states", "code_verifier_enc", stateID, gotVerifierEnc); err != nil || pt != origVerifier {
		t.Fatalf("open re-wrapped code_verifier_enc = (%q, %v), want (%q, nil)", pt, err, origVerifier)
	}
}

func TestSweepCalendarRemindersDeterministicOrderingAnd7DayWindow(t *testing.T) {
	pool := openWorkerTestPool(t)
	ctx := context.Background()

	orgID := db.NewUUIDv7()
	userID := db.NewUUIDv7()
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM organisations WHERE id = $1`, orgID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})

	if _, err := pool.Exec(ctx,
		`INSERT INTO organisations (id, legal_name, slug, status)
		 VALUES ($1, 'Reminder Sweep Org', $2, 'active')`,
		orgID, "rem-sweep-"+orgID[len(orgID)-8:],
	); err != nil {
		t.Fatalf("insert org: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, name, email, email_verified)
		 VALUES ($1, 'Reminder Staff', $2, true)`,
		userID, "rem-staff-"+userID[len(userID)-6:]+"@example.test",
	); err != nil {
		t.Fatalf("insert user: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Second)

	// Event B (trigger = now - 1h) inserted FIRST so table scan order differs from trigger order.
	eventB := db.NewUUIDv7()
	remB := db.NewUUIDv7()
	// Event A (6 days out, 7-day lead -> trigger = now - 24h, earliest!) inserted SECOND.
	eventA := db.NewUUIDv7()
	remA := db.NewUUIDv7()
	// Event C (10 days out, 7-day lead -> trigger = now + 3d, NOT due yet!)
	eventC := db.NewUUIDv7()
	remC := db.NewUUIDv7()

	for _, ev := range []struct {
		id      string
		remID   string
		title   string
		startAt time.Time
		leadMin int
	}{
		{eventB, remB, "Soon Event", now.Add(2 * time.Hour), 180},
		{eventA, remA, "Six Day Event", now.Add(6 * 24 * time.Hour), 10080},
		{eventC, remC, "Ten Day Event", now.Add(10 * 24 * time.Hour), 10080},
	} {
		if _, err := pool.Exec(ctx,
			`INSERT INTO calendar_events (id, organisation_id, title, start_at, status, created_by_user_id)
			 VALUES ($1, $2, $3, $4, 'scheduled', $5)`,
			ev.id, orgID, ev.title, ev.startAt, userID,
		); err != nil {
			t.Fatalf("insert event %s: %v", ev.title, err)
		}
		if _, err := pool.Exec(ctx,
			`INSERT INTO calendar_event_reminders (id, organisation_id, event_id, minutes_before, channel)
			 VALUES ($1, $2, $3, $4, 'in_app')`,
			ev.remID, orgID, ev.id, ev.leadMin,
		); err != nil {
			t.Fatalf("insert reminder %s: %v", ev.title, err)
		}
	}

	mc := &mockTaskClient{}
	proc := NewProcessor(Deps{
		Pool:     pool,
		Enqueuer: NewEnqueuerWithClient(mc),
	})

	if err := proc.sweepCalendarReminders(ctx, orgID, "corr-rem-order", now); err != nil {
		t.Fatalf("sweepCalendarReminders: %v", err)
	}

	if len(mc.tasks) != 2 {
		t.Fatalf("enqueued notifications = %d, want 2 (Event A 7-day lead + Event B)", len(mc.tasks))
	}

	// Map enqueued notification IDs back to resource_id to verify deterministic trigger order (A before B).
	enqueuedEvents := make([]string, 0, len(mc.tasks))
	for _, task := range mc.tasks {
		var p NotificationPayload
		if err := json.Unmarshal(task.Payload(), &p); err != nil {
			t.Fatalf("decode notification payload: %v", err)
		}
		var resID string
		if err := pool.QueryRow(ctx, `SELECT resource_id FROM notifications WHERE id = $1`, p.NotificationID).Scan(&resID); err != nil {
			t.Fatalf("lookup notification %s: %v", p.NotificationID, err)
		}
		enqueuedEvents = append(enqueuedEvents, resID)
	}
	if enqueuedEvents[0] != eventA || enqueuedEvents[1] != eventB {
		t.Fatalf("reminder dispatch order = %v, want [%s (6d/7d-lead) %s (2h/3h-lead)]", enqueuedEvents, eventA, eventB)
	}

	var sentA, sentB, sentC *time.Time
	_ = pool.QueryRow(ctx, `SELECT sent_at FROM calendar_event_reminders WHERE id = $1`, remA).Scan(&sentA)
	_ = pool.QueryRow(ctx, `SELECT sent_at FROM calendar_event_reminders WHERE id = $1`, remB).Scan(&sentB)
	_ = pool.QueryRow(ctx, `SELECT sent_at FROM calendar_event_reminders WHERE id = $1`, remC).Scan(&sentC)
	if sentA == nil || sentB == nil {
		t.Fatalf("expected remA and remB marked sent, got sentA=%v sentB=%v", sentA, sentB)
	}
	if sentC != nil {
		t.Fatalf("expected future remC to remain unsent, got sentC=%v", sentC)
	}
}

func TestExportClaimHeartbeatAdvancesUpdatedAtAndStopsCleanly(t *testing.T) {
	pool := openWorkerTestPool(t)
	ctx := context.Background()

	orgID := db.NewUUIDv7()
	exportID := db.NewUUIDv7()
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM organisations WHERE id = $1`, orgID)
	})

	if _, err := pool.Exec(ctx,
		`INSERT INTO organisations (id, legal_name, slug, status)
		 VALUES ($1, 'Export Heartbeat Org', $2, 'active')`,
		orgID, "exp-hb-"+orgID[len(orgID)-8:],
	); err != nil {
		t.Fatalf("insert org: %v", err)
	}

	staleAt := time.Now().UTC().Add(-20 * time.Minute)
	if _, err := pool.Exec(ctx,
		`INSERT INTO export_requests (
			id, organisation_id, type, status, started_at, attempts, created_at, updated_at
		) VALUES ($1, $2, 'applications', 'processing', $3, 1, $3, $3)`,
		exportID, orgID, staleAt,
	); err != nil {
		t.Fatalf("insert export_request: %v", err)
	}

	proc := NewProcessor(Deps{
		Pool:                    pool,
		ExportHeartbeatInterval: 25 * time.Millisecond,
	})

	hbCtx, cancel := context.WithCancel(ctx)
	stop := proc.startExportHeartbeat(hbCtx, orgID, exportID)
	defer stop()

	// Wait for heartbeat to advance updated_at past staleAt and advance across ticks.
	readUpdatedAt := func() time.Time {
		t.Helper()
		var ts time.Time
		if err := pool.QueryRow(ctx,
			`SELECT updated_at FROM export_requests WHERE organisation_id = $1 AND id = $2`,
			orgID, exportID,
		).Scan(&ts); err != nil {
			t.Fatalf("select updated_at: %v", err)
		}
		return ts
	}

	deadline := time.Now().Add(2 * time.Second)
	var firstBeat time.Time
	for time.Now().Before(deadline) {
		ts := readUpdatedAt()
		if ts.After(staleAt.Add(time.Minute)) {
			firstBeat = ts
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if firstBeat.IsZero() {
		t.Fatalf("export heartbeat did not advance updated_at from %v", staleAt)
	}

	// Confirm a subsequent tick continues advancing updated_at while processing.
	var secondBeat time.Time
	deadline2 := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline2) {
		ts := readUpdatedAt()
		if ts.After(firstBeat) {
			secondBeat = ts
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if secondBeat.IsZero() {
		t.Fatalf("export heartbeat did not continue advancing updated_at beyond %v", firstBeat)
	}

	// While heartbeat keeps updated_at fresh, a stale-reclaim query must NOT steal the export
	// even though started_at is 20 minutes old (> 15m stale window).
	now := time.Now().UTC()
	tag, err := pool.Exec(ctx,
		`UPDATE export_requests
		 SET status = 'processing', started_at = $1, attempts = attempts + 1, updated_at = $1
		 WHERE organisation_id = $2 AND id = $3
		   AND (status = 'pending' OR (status = 'processing' AND updated_at < $4))`,
		now, orgID, exportID, now.Add(-exportClaimStaleWindow),
	)
	if err != nil {
		t.Fatalf("stale reclaim check: %v", err)
	}
	if tag.RowsAffected() != 0 {
		t.Fatalf("expected active heartbeating export not to be stolen, got RowsAffected=%d", tag.RowsAffected())
	}

	// Cancel context and stop cleanly; updated_at must stop advancing.
	cancel()
	stop()
	frozen := readUpdatedAt()
	time.Sleep(120 * time.Millisecond)
	afterStop := readUpdatedAt()
	if !afterStop.Equal(frozen) {
		t.Fatalf("heartbeat kept updating after cancel/stop: before=%v after=%v", frozen, afterStop)
	}

	// Once status transitions out of 'processing' (e.g. 'ready'), a running heartbeat must not touch updated_at.
	readyAt := time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Microsecond)
	if _, err := pool.Exec(ctx,
		`UPDATE export_requests SET status = 'ready', updated_at = $1 WHERE organisation_id = $2 AND id = $3`,
		readyAt, orgID, exportID,
	); err != nil {
		t.Fatalf("mark export ready: %v", err)
	}
	stop2 := proc.startExportHeartbeat(ctx, orgID, exportID)
	time.Sleep(100 * time.Millisecond)
	stop2()
	readyAfter := readUpdatedAt()
	if !readyAfter.Equal(readyAt) {
		t.Fatalf("heartbeat modified updated_at on non-processing export: want=%v got=%v", readyAt, readyAfter)
	}
}

func TestWorkerProcessorsRunUnderNoBypassRLSRole(t *testing.T) {
	adminPool := openWorkerTestPool(t)
	ctx := context.Background()

	baseDSN := os.Getenv("DATABASE_URL")
	if baseDSN == "" {
		baseDSN = "postgres://blakpath:blakpath@127.0.0.1:5432/blakpath"
	}

	var hasFn bool
	if err := adminPool.QueryRow(ctx, `SELECT to_regprocedure('public.blakpath_current_org_id()') IS NOT NULL`).Scan(&hasFn); err != nil {
		t.Fatalf("check blakpath_current_org_id(): %v", err)
	}
	if !hasFn {
		t.Skip("migration 0062 (blakpath_current_org_id) not applied in target database")
	}

	parsedURL, err := url.Parse(baseDSN)
	if err != nil {
		t.Fatalf("parse DATABASE_URL: %v", err)
	}
	dbName := strings.TrimPrefix(parsedURL.Path, "/")
	if dbName == "" {
		t.Fatalf("DATABASE_URL %q missing database name", baseDSN)
	}

	const roleName = "blakpath_worker_rls_itest"
	rolePassword := "worker_rls_" + strings.ReplaceAll(db.NewUUIDv7(), "-", "")
	roleIdent := pgx.Identifier{roleName}.Sanitize()
	dbIdent := pgx.Identifier{dbName}.Sanitize()

	// Clean up any stale role left by an interrupted prior run, then recreate.
	_, _ = adminPool.Exec(ctx, fmt.Sprintf(`REVOKE ALL PRIVILEGES ON DATABASE %s FROM %s`, dbIdent, roleIdent))
	_, _ = adminPool.Exec(ctx, fmt.Sprintf(`DROP OWNED BY %s`, roleIdent))
	_, _ = adminPool.Exec(ctx, fmt.Sprintf(`DROP ROLE IF EXISTS %s`, roleIdent))

	if _, err := adminPool.Exec(ctx, fmt.Sprintf(
		`CREATE ROLE %s LOGIN PASSWORD '%s' NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS`,
		roleIdent, rolePassword,
	)); err != nil {
		t.Fatalf("create NOBYPASSRLS role %s: %v", roleName, err)
	}

	// Register role cleanup BEFORE opening appPool (t.Cleanup runs LIFO so
	// appPool.Close runs first and drops active connections before DROP ROLE).
	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, _ = adminPool.Exec(cleanCtx, fmt.Sprintf(`REVOKE ALL PRIVILEGES ON DATABASE %s FROM %s`, dbIdent, roleIdent))
		_, _ = adminPool.Exec(cleanCtx, fmt.Sprintf(`DROP OWNED BY %s`, roleIdent))
		_, _ = adminPool.Exec(cleanCtx, fmt.Sprintf(`DROP ROLE IF EXISTS %s`, roleIdent))
	})

	grants := []string{
		fmt.Sprintf(`GRANT CONNECT ON DATABASE %s TO %s`, dbIdent, roleIdent),
		fmt.Sprintf(`GRANT USAGE ON SCHEMA public TO %s`, roleIdent),
		fmt.Sprintf(`GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO %s`, roleIdent),
		fmt.Sprintf(`GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO %s`, roleIdent),
		// Match realistic blakpath_app grants: audit tables are append-only (SELECT, INSERT only).
		fmt.Sprintf(`REVOKE UPDATE, DELETE ON public.audit_events, public.audit_integrity_checkpoints FROM %s`, roleIdent),
		fmt.Sprintf(`GRANT EXECUTE ON FUNCTION public.blakpath_current_org_id() TO %s`, roleIdent),
	}
	for _, stmt := range grants {
		if _, err := adminPool.Exec(ctx, stmt); err != nil {
			t.Fatalf("grant statement %q failed: %v", stmt, err)
		}
	}

	roleURL := *parsedURL
	roleURL.User = url.UserPassword(roleName, rolePassword)
	appPool, err := db.NewPool(ctx, &config.Config{
		DatabaseURL:           roleURL.String(),
		DatabaseWorkerPoolMax: 4,
	}, db.RoleWorker)
	if err != nil {
		t.Fatalf("connect worker appPool as %s: %v", roleName, err)
	}
	t.Cleanup(appPool.Close)

	// Prove the worker pool is genuinely connected as a non-superuser NOBYPASSRLS role
	// with append-only audit grants.
	var (
		gotUser   string
		isSuper   bool
		bypassRLS bool
		audSel    bool
		audIns    bool
		audUpd    bool
		audDel    bool
		ckptSel   bool
		ckptIns   bool
		ckptUpd   bool
		ckptDel   bool
	)
	if err := appPool.QueryRow(ctx, `
		SELECT current_user,
		       r.rolsuper,
		       r.rolbypassrls,
		       has_table_privilege(current_user, 'public.audit_events', 'SELECT'),
		       has_table_privilege(current_user, 'public.audit_events', 'INSERT'),
		       has_table_privilege(current_user, 'public.audit_events', 'UPDATE'),
		       has_table_privilege(current_user, 'public.audit_events', 'DELETE'),
		       has_table_privilege(current_user, 'public.audit_integrity_checkpoints', 'SELECT'),
		       has_table_privilege(current_user, 'public.audit_integrity_checkpoints', 'INSERT'),
		       has_table_privilege(current_user, 'public.audit_integrity_checkpoints', 'UPDATE'),
		       has_table_privilege(current_user, 'public.audit_integrity_checkpoints', 'DELETE')
		FROM pg_roles r
		WHERE r.rolname = current_user
	`).Scan(&gotUser, &isSuper, &bypassRLS, &audSel, &audIns, &audUpd, &audDel, &ckptSel, &ckptIns, &ckptUpd, &ckptDel); err != nil {
		t.Fatalf("inspect worker appPool role privileges: %v", err)
	}
	if gotUser != roleName || isSuper || bypassRLS {
		t.Fatalf("unexpected appPool role: user=%q super=%v bypassrls=%v", gotUser, isSuper, bypassRLS)
	}
	if !audSel || !audIns || audUpd || audDel {
		t.Fatalf("audit_events privileges mismatch: sel=%v ins=%v upd=%v del=%v", audSel, audIns, audUpd, audDel)
	}
	if !ckptSel || !ckptIns || ckptUpd || ckptDel {
		t.Fatalf("audit_integrity_checkpoints privileges mismatch: sel=%v ins=%v upd=%v del=%v", ckptSel, ckptIns, ckptUpd, ckptDel)
	}

	now := time.Now().UTC().Truncate(time.Second)
	suffix := strings.ReplaceAll(db.NewUUIDv7(), "-", "")
	suffix = suffix[len(suffix)-8:]

	type orgSeed struct {
		orgID            string
		userID           string
		appID            string
		eventID          string
		reminderID       string
		endpointID       string
		deliveryID       string
		expiredExportID  string
		expiredExportKey string
		processingExpID  string
		evidenceID       string
		auditStartHash   string
		auditEndHash     string
		auditEventCount  int
	}

	seedOrg := func(label string, auditCount int) orgSeed {
		t.Helper()
		s := orgSeed{
			orgID:           db.NewUUIDv7(),
			userID:          db.NewUUIDv7(),
			appID:           db.NewUUIDv7(),
			eventID:         db.NewUUIDv7(),
			reminderID:      db.NewUUIDv7(),
			endpointID:      db.NewUUIDv7(),
			deliveryID:      db.NewUUIDv7(),
			expiredExportID: db.NewUUIDv7(),
			processingExpID: db.NewUUIDv7(),
			evidenceID:      db.NewUUIDv7(),
			auditEventCount: auditCount,
		}
		s.expiredExportKey = fmt.Sprintf("%s/exports/%s.csv", s.orgID, s.expiredExportID)

		if _, err := adminPool.Exec(ctx,
			`INSERT INTO organisations (id, legal_name, slug, status)
			 VALUES ($1, $2, $3, 'active')`,
			s.orgID, "Worker RLS Org "+label, fmt.Sprintf("worker-rls-%s-%s", label, suffix),
		); err != nil {
			t.Fatalf("seed org %s: %v", label, err)
		}
		if _, err := adminPool.Exec(ctx,
			`INSERT INTO users (id, name, email, email_verified)
			 VALUES ($1, $2, $3, true)`,
			s.userID, "Worker RLS User "+label, fmt.Sprintf("worker-rls-%s-%s@example.test", label, suffix),
		); err != nil {
			t.Fatalf("seed user %s: %v", label, err)
		}
		if _, err := adminPool.Exec(ctx,
			`INSERT INTO organisation_keys (id, organisation_id, custody_mode, kms_key_arn, key_version, status, validation_status)
			 VALUES ($1, $2, 'client_owned', $3, 1, 'active', 'passed')`,
			db.NewUUIDv7(), s.orgID, fmt.Sprintf("arn:aws:kms:ap-southeast-2:123456789012:key/worker-rls-%s-%s", label, suffix),
		); err != nil {
			t.Fatalf("seed organisation_keys %s: %v", label, err)
		}
		if _, err := adminPool.Exec(ctx,
			`INSERT INTO applications (id, organisation_id, reference, applicant_name, status, priority)
			 VALUES ($1, $2, $3, $4, 'draft', 'normal')`,
			s.appID, s.orgID, fmt.Sprintf("WRLS-%s-%s", label, suffix), "Worker RLS Applicant "+label,
		); err != nil {
			t.Fatalf("seed application %s: %v", label, err)
		}

		// 1. Due 7-day calendar reminder (event 6 days out with 7-day lead -> trigger 24h ago).
		if _, err := adminPool.Exec(ctx,
			`INSERT INTO calendar_events (id, organisation_id, title, start_at, status, created_by_user_id)
			 VALUES ($1, $2, $3, $4, 'scheduled', $5)`,
			s.eventID, s.orgID, "7-Day Lead Event "+label, now.Add(6*24*time.Hour), s.userID,
		); err != nil {
			t.Fatalf("seed calendar_event %s: %v", label, err)
		}
		if _, err := adminPool.Exec(ctx,
			`INSERT INTO calendar_event_reminders (id, organisation_id, event_id, minutes_before, channel)
			 VALUES ($1, $2, $3, 10080, 'in_app')`,
			s.reminderID, s.orgID, s.eventID,
		); err != nil {
			t.Fatalf("seed calendar_event_reminder %s: %v", label, err)
		}

		// 2. Stale pending webhook delivery (> 5m old).
		if _, err := adminPool.Exec(ctx,
			`INSERT INTO webhook_endpoints (id, organisation_id, url, secret, events, active)
			 VALUES ($1, $2, 'https://hooks.example.test/rls', '{"v":1,"alg":"aes-256-gcm","ct":"dummy"}', '["application.created"]'::jsonb, true)`,
			s.endpointID, s.orgID,
		); err != nil {
			t.Fatalf("seed webhook_endpoint %s: %v", label, err)
		}
		staleTime := now.Add(-15 * time.Minute)
		if _, err := adminPool.Exec(ctx,
			`INSERT INTO webhook_deliveries (id, organisation_id, endpoint_id, event, payload, status, created_at, updated_at)
			 VALUES ($1, $2, $3, 'application.created', '{"ok":true}'::jsonb, 'pending', $4, $4)`,
			s.deliveryID, s.orgID, s.endpointID, staleTime,
		); err != nil {
			t.Fatalf("seed webhook_delivery %s: %v", label, err)
		}

		// 3. Expired ready export request (for handleExportSweep) + stale processing export (for heartbeat).
		if _, err := adminPool.Exec(ctx,
			`INSERT INTO export_requests (id, organisation_id, type, status, object_key, expires_at, created_at, updated_at)
			 VALUES ($1, $2, 'applications', 'ready', $3, $4, $5, $5)`,
			s.expiredExportID, s.orgID, s.expiredExportKey, now.Add(-1*time.Hour), staleTime,
		); err != nil {
			t.Fatalf("seed expired export_request %s: %v", label, err)
		}
		processingStale := now.Add(-20 * time.Minute)
		if _, err := adminPool.Exec(ctx,
			`INSERT INTO export_requests (id, organisation_id, type, status, started_at, attempts, created_at, updated_at)
			 VALUES ($1, $2, 'applications', 'processing', $3, 1, $3, $3)`,
			s.processingExpID, s.orgID, processingStale,
		); err != nil {
			t.Fatalf("seed processing export_request %s: %v", label, err)
		}

		// 4. Stuck quarantined evidence (> 5m old).
		if _, err := adminPool.Exec(ctx,
			`INSERT INTO evidence (id, organisation_id, application_id, file_name, declared_content_type, size_bytes, status, quarantine_key, created_at, updated_at)
			 VALUES ($1, $2, $3, 'doc.pdf', 'application/pdf', 1024, 'quarantined', $4, $5, $5)`,
			s.evidenceID, s.orgID, s.appID, fmt.Sprintf("%s/quarantine/%s", s.orgID, s.evidenceID), staleTime,
		); err != nil {
			t.Fatalf("seed evidence %s: %v", label, err)
		}

		// 5. Valid tenant audit chain (append via audit.RecordAudit using adminPool).
		role := "system"
		for i := 0; i < auditCount; i++ {
			rec, err := audit.RecordAudit(ctx, adminPool, audit.EventInput{
				Action:         fmt.Sprintf("worker.rls_test_%d", i),
				ResourceType:   "application",
				ResourceID:     &s.appID,
				Result:         audit.ResultSuccess,
				OrganisationID: &s.orgID,
				ActingRole:     &role,
			})
			if err != nil {
				t.Fatalf("seed audit event %d for %s: %v", i, label, err)
			}
			if i == 0 {
				s.auditStartHash = rec.Hash
			}
			s.auditEndHash = rec.Hash
		}

		return s
	}

	orgA := seedOrg("a", 2)
	orgB := seedOrg("b", 3)

	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, _ = adminPool.Exec(cleanCtx, `DELETE FROM organisations WHERE id = ANY($1::uuid[])`, []string{orgA.orgID, orgB.orgID})
		_, _ = adminPool.Exec(cleanCtx, `DELETE FROM users WHERE id = ANY($1::uuid[])`, []string{orgA.userID, orgB.userID})
	})

	// Sanity-check: raw unscoped queries on appPool fail closed (0 rows visible under RLS).
	for _, table := range []string{"calendar_event_reminders", "webhook_deliveries", "export_requests", "evidence"} {
		var count int
		if err := appPool.QueryRow(ctx, `SELECT COUNT(*) FROM `+table).Scan(&count); err != nil {
			t.Fatalf("raw appPool count %s: %v", table, err)
		}
		if count != 0 {
			t.Fatalf("raw appPool saw %d rows in %s without app.org_id, want 0 (fail-closed RLS)", count, table)
		}
	}

	mc := &mockTaskClient{}
	drainTasks := func() []*asynq.Task {
		mc.mu.Lock()
		defer mc.mu.Unlock()
		out := append([]*asynq.Task(nil), mc.tasks...)
		mc.tasks = nil
		return out
	}

	proc := NewProcessor(Deps{
		Pool:                    appPool,
		Enqueuer:                NewEnqueuerWithClient(mc),
		Now:                     func() time.Time { return now },
		ExportHeartbeatInterval: 20 * time.Millisecond,
	})
	mux := proc.ServeMux()

	tenantPayloadA, _ := json.Marshal(TenantPayload{
		OrganisationID: orgA.orgID,
		CorrelationID:  "corr-worker-rls-a",
	})

	t.Run("handleReminderSweep", func(t *testing.T) {
		drainTasks()
		if err := mux.ProcessTask(ctx, asynq.NewTask(TaskReminderSweep, tenantPayloadA)); err != nil {
			t.Fatalf("handleReminderSweep under NOBYPASSRLS failed: %v", err)
		}

		tasks := drainTasks()
		if len(tasks) != 1 {
			t.Fatalf("enqueued tasks = %d, want 1 (Org A reminder only)", len(tasks))
		}
		if tasks[0].Type() != TaskNotificationSend {
			t.Fatalf("task type = %q, want %q", tasks[0].Type(), TaskNotificationSend)
		}
		var np NotificationPayload
		if err := json.Unmarshal(tasks[0].Payload(), &np); err != nil {
			t.Fatalf("decode notification payload: %v", err)
		}
		if np.OrganisationID != orgA.orgID {
			t.Fatalf("notification org = %q, want %q", np.OrganisationID, orgA.orgID)
		}

		var resID string
		if err := adminPool.QueryRow(ctx, `SELECT resource_id FROM notifications WHERE id = $1`, np.NotificationID).Scan(&resID); err != nil {
			t.Fatalf("read notification %s: %v", np.NotificationID, err)
		}
		if resID != orgA.eventID {
			t.Fatalf("notification resource_id = %q, want orgA event %q", resID, orgA.eventID)
		}

		var sentA, sentB *time.Time
		if err := adminPool.QueryRow(ctx, `SELECT sent_at FROM calendar_event_reminders WHERE id = $1`, orgA.reminderID).Scan(&sentA); err != nil {
			t.Fatalf("read orgA reminder: %v", err)
		}
		if err := adminPool.QueryRow(ctx, `SELECT sent_at FROM calendar_event_reminders WHERE id = $1`, orgB.reminderID).Scan(&sentB); err != nil {
			t.Fatalf("read orgB reminder: %v", err)
		}
		if sentA == nil {
			t.Fatalf("expected Org A reminder marked sent_at")
		}
		if sentB != nil {
			t.Fatalf("Org B reminder was unexpectedly mutated: sent_at=%v", sentB)
		}
		var orgBNotifs int
		if err := adminPool.QueryRow(ctx, `SELECT COUNT(*) FROM notifications WHERE organisation_id = $1`, orgB.orgID).Scan(&orgBNotifs); err != nil {
			t.Fatalf("count orgB notifications: %v", err)
		}
		if orgBNotifs != 0 {
			t.Fatalf("Org B notifications = %d, want 0", orgBNotifs)
		}
	})

	t.Run("handleWebhookSweep", func(t *testing.T) {
		drainTasks()
		if err := mux.ProcessTask(ctx, asynq.NewTask(TaskWebhookSweep, tenantPayloadA)); err != nil {
			t.Fatalf("handleWebhookSweep under NOBYPASSRLS failed: %v", err)
		}

		tasks := drainTasks()
		if len(tasks) != 1 {
			t.Fatalf("enqueued webhook tasks = %d, want 1 (Org A delivery only)", len(tasks))
		}
		if tasks[0].Type() != TaskWebhookDeliver {
			t.Fatalf("task type = %q, want %q", tasks[0].Type(), TaskWebhookDeliver)
		}
		var wp WebhookPayload
		if err := json.Unmarshal(tasks[0].Payload(), &wp); err != nil {
			t.Fatalf("decode webhook payload: %v", err)
		}
		if wp.OrganisationID != orgA.orgID || wp.DeliveryID != orgA.deliveryID {
			t.Fatalf("enqueued webhook = (%s, %s), want (%s, %s) and never orgB (%s)",
				wp.OrganisationID, wp.DeliveryID, orgA.orgID, orgA.deliveryID, orgB.deliveryID)
		}
	})

	t.Run("handleExportSweep_and_heartbeat", func(t *testing.T) {
		if err := mux.ProcessTask(ctx, asynq.NewTask(TaskExportSweep, tenantPayloadA)); err != nil {
			t.Fatalf("handleExportSweep under NOBYPASSRLS failed: %v", err)
		}

		var (
			statusA, statusB string
			keyA, keyB       *string
		)
		if err := adminPool.QueryRow(ctx, `SELECT status::text, object_key FROM export_requests WHERE id = $1`, orgA.expiredExportID).Scan(&statusA, &keyA); err != nil {
			t.Fatalf("read orgA export: %v", err)
		}
		if err := adminPool.QueryRow(ctx, `SELECT status::text, object_key FROM export_requests WHERE id = $1`, orgB.expiredExportID).Scan(&statusB, &keyB); err != nil {
			t.Fatalf("read orgB export: %v", err)
		}
		if statusA != "expired" || keyA != nil {
			t.Fatalf("Org A expired export = (status=%q, key=%v), want (expired, nil)", statusA, keyA)
		}
		if statusB != "ready" || keyB == nil || *keyB != orgB.expiredExportKey {
			t.Fatalf("Org B export was unexpectedly mutated: status=%q key=%v", statusB, keyB)
		}

		// Also verify the export claim heartbeat goroutine advances Org A's updated_at
		// cleanly under NOBYPASSRLS without touching Org B's processing export.
		var beforeB time.Time
		if err := adminPool.QueryRow(ctx, `SELECT updated_at FROM export_requests WHERE id = $1`, orgB.processingExpID).Scan(&beforeB); err != nil {
			t.Fatalf("read orgB processing export before heartbeat: %v", err)
		}
		stopHB := proc.startExportHeartbeat(ctx, orgA.orgID, orgA.processingExpID)
		deadline := time.Now().Add(2 * time.Second)
		advanced := false
		for time.Now().Before(deadline) {
			var ts time.Time
			if err := adminPool.QueryRow(ctx, `SELECT updated_at FROM export_requests WHERE id = $1`, orgA.processingExpID).Scan(&ts); err != nil {
				stopHB()
				t.Fatalf("read orgA processing export during heartbeat: %v", err)
			}
			if ts.After(now.Add(-5 * time.Minute)) {
				advanced = true
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		stopHB()
		if !advanced {
			t.Fatalf("export heartbeat did not advance Org A updated_at under NOBYPASSRLS")
		}
		var afterB time.Time
		if err := adminPool.QueryRow(ctx, `SELECT updated_at FROM export_requests WHERE id = $1`, orgB.processingExpID).Scan(&afterB); err != nil {
			t.Fatalf("read orgB processing export after heartbeat: %v", err)
		}
		if !afterB.Equal(beforeB) {
			t.Fatalf("Org B processing export updated_at changed: before=%v after=%v", beforeB, afterB)
		}
	})

	t.Run("handleMalwareScanSweep", func(t *testing.T) {
		drainTasks()
		if err := mux.ProcessTask(ctx, asynq.NewTask(TaskMalwareScanSweep, tenantPayloadA)); err != nil {
			t.Fatalf("handleMalwareScanSweep under NOBYPASSRLS failed: %v", err)
		}

		tasks := drainTasks()
		if len(tasks) != 1 {
			t.Fatalf("enqueued malware scan tasks = %d, want 1 (Org A quarantined evidence only)", len(tasks))
		}
		if tasks[0].Type() != TaskMalwareScan {
			t.Fatalf("task type = %q, want %q", tasks[0].Type(), TaskMalwareScan)
		}
		var mp MalwareScanPayload
		if err := json.Unmarshal(tasks[0].Payload(), &mp); err != nil {
			t.Fatalf("decode malware scan payload: %v", err)
		}
		if mp.OrganisationID != orgA.orgID || mp.EvidenceID != orgA.evidenceID {
			t.Fatalf("enqueued malware scan = (%s, %s), want (%s, %s) and never orgB (%s)",
				mp.OrganisationID, mp.EvidenceID, orgA.orgID, orgA.evidenceID, orgB.evidenceID)
		}
	})

	t.Run("handleAuditVerify", func(t *testing.T) {
		auditPayloadA, _ := json.Marshal(AuditVerifyPayload{
			OrganisationID: orgA.orgID,
			CorrelationID:  "corr-worker-rls-audit-a",
		})
		if err := mux.ProcessTask(ctx, asynq.NewTask(TaskAuditVerify, auditPayloadA)); err != nil {
			t.Fatalf("handleAuditVerify under NOBYPASSRLS failed: %v", err)
		}

		var (
			eventCount int
			startHash  string
			endHash    string
			verifiedAt *time.Time
		)
		if err := adminPool.QueryRow(ctx,
			`SELECT event_count, start_hash, end_hash, verified_at
			 FROM audit_integrity_checkpoints
			 WHERE organisation_id = $1
			 ORDER BY period_end DESC LIMIT 1`,
			orgA.orgID,
		).Scan(&eventCount, &startHash, &endHash, &verifiedAt); err != nil {
			t.Fatalf("read Org A audit_integrity_checkpoints: %v", err)
		}
		if eventCount != orgA.auditEventCount || startHash != orgA.auditStartHash || endHash != orgA.auditEndHash || verifiedAt == nil {
			t.Fatalf("Org A checkpoint = (count=%d start=%q end=%q verifiedAt=%v), want (count=%d start=%q end=%q non-nil)",
				eventCount, startHash, endHash, verifiedAt, orgA.auditEventCount, orgA.auditStartHash, orgA.auditEndHash)
		}

		var orgBCheckpoints int
		if err := adminPool.QueryRow(ctx,
			`SELECT COUNT(*) FROM audit_integrity_checkpoints WHERE organisation_id = $1`,
			orgB.orgID,
		).Scan(&orgBCheckpoints); err != nil {
			t.Fatalf("count Org B checkpoints: %v", err)
		}
		if orgBCheckpoints != 0 {
			t.Fatalf("Org B audit_integrity_checkpoints = %d, want 0", orgBCheckpoints)
		}
	})
}
