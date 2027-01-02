package worker

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hibiken/asynq"

	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/email"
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
