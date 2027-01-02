package integrations

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jusso-dev/BlakPath/backend/internal/audit"
	"github.com/jusso-dev/BlakPath/backend/internal/crypto"
	"github.com/jusso-dev/BlakPath/backend/internal/db"
	"github.com/jusso-dev/BlakPath/backend/internal/email"
	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
	"github.com/jusso-dev/BlakPath/backend/internal/storage"
)

const (
	// MaxCSPReportBytes bounds inbound CSP report payloads (8 KiB).
	MaxCSPReportBytes = 8_192

	readinessCacheTTL   = 5 * time.Second
	dependencyTimeout   = 2 * time.Second
	clamAVProbeTimeout  = 500 * time.Millisecond
	maxEmailEventsBytes = 256 * 1024
)

// DependencyResult reports coarse reachability and round-trip latency for one dependency.
type DependencyResult struct {
	Status    string `json:"status"`
	LatencyMs int64  `json:"latencyMs,omitempty"`
}

// ReadinessChecks holds the per-dependency probe results.
type ReadinessChecks struct {
	Database DependencyResult `json:"database"`
	Redis    DependencyResult `json:"redis"`
	Storage  DependencyResult `json:"storage"`
	ClamAV   DependencyResult `json:"clamav"`
}

// ReadinessReport aggregates core datastore readiness and scanner visibility.
type ReadinessReport struct {
	Ready  bool            `json:"ready"`
	Checks ReadinessChecks `json:"checks"`
}

type cachedReadiness struct {
	expiresAt time.Time
	report    ReadinessReport
}

// ResetReadinessCache drops the per-handler cached readiness report (for tests).
func (h *Handler) ResetReadinessCache() {
	h.readinessMu.Lock()
	h.readinessEntry = nil
	h.readinessMu.Unlock()
}

func timedCheck(ctx context.Context, timeout time.Duration, fn func(context.Context) error) DependencyResult {
	start := time.Now()
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	err := fn(cctx)
	elapsed := time.Since(start).Milliseconds()
	if err != nil {
		return DependencyResult{Status: "down", LatencyMs: elapsed}
	}
	return DependencyResult{Status: "up", LatencyMs: elapsed}
}

func (h *Handler) checkDatabase(ctx context.Context) DependencyResult {
	if h.dbCheck != nil {
		return timedCheck(ctx, dependencyTimeout, h.dbCheck)
	}
	if h.pool == nil {
		return DependencyResult{Status: "down"}
	}
	return timedCheck(ctx, dependencyTimeout, func(c context.Context) error {
		var one int
		return h.pool.QueryRow(c, "SELECT 1").Scan(&one)
	})
}

func (h *Handler) checkRedis(ctx context.Context) DependencyResult {
	if h.redisCheck != nil {
		return timedCheck(ctx, dependencyTimeout, h.redisCheck)
	}
	if h.redis == nil {
		return DependencyResult{Status: "down"}
	}
	return timedCheck(ctx, dependencyTimeout, func(c context.Context) error {
		return h.redis.Ping(c).Err()
	})
}

func (h *Handler) checkStorage(ctx context.Context) (DependencyResult, bool) {
	if h.storageCheck != nil {
		return timedCheck(ctx, dependencyTimeout, h.storageCheck), true
	}
	if h.s3 == nil {
		return DependencyResult{Status: "unknown"}, false
	}
	return timedCheck(ctx, dependencyTimeout, func(c context.Context) error {
		return h.s3.CheckHealth(c)
	}), true
}

func (h *Handler) checkClamAV(ctx context.Context) DependencyResult {
	if h.clamAVCheck != nil {
		return timedCheck(ctx, clamAVProbeTimeout, h.clamAVCheck)
	}
	if h.cfg == nil || h.cfg.ClamAVHost == "" {
		return DependencyResult{Status: "unknown"}
	}
	return timedCheck(ctx, clamAVProbeTimeout, func(c context.Context) error {
		return storage.Ping(c, h.cfg.ClamAVHost, h.cfg.ClamAVPort)
	})
}

func (h *Handler) probeReadiness(ctx context.Context) ReadinessReport {
	var (
		wg            sync.WaitGroup
		dbRes         DependencyResult
		redisRes      DependencyResult
		storageRes    DependencyResult
		storageActive bool
		clamRes       DependencyResult
	)
	wg.Add(4)
	go func() { defer wg.Done(); dbRes = h.checkDatabase(ctx) }()
	go func() { defer wg.Done(); redisRes = h.checkRedis(ctx) }()
	go func() { defer wg.Done(); storageRes, storageActive = h.checkStorage(ctx) }()
	go func() { defer wg.Done(); clamRes = h.checkClamAV(ctx) }()
	wg.Wait()

	ready := dbRes.Status == "up" && redisRes.Status == "up" && (!storageActive || storageRes.Status == "up")
	if !ready {
		h.logger.Warn("Readiness check reported a dependency down",
			slog.String("signal", "readiness_dependency_down"),
			slog.Bool("alert", true),
			slog.String("database", dbRes.Status),
			slog.String("redis", redisRes.Status),
			slog.String("storage", storageRes.Status),
			slog.String("clamav", clamRes.Status),
		)
	}
	if clamRes.Status == "down" {
		h.logger.Warn("ClamAV unavailable; evidence remains quarantined",
			slog.String("signal", "clamav_unavailable"),
			slog.Bool("alert", true),
			slog.String("clamav", clamRes.Status),
		)
	}
	return ReadinessReport{
		Ready: ready,
		Checks: ReadinessChecks{
			Database: dbRes,
			Redis:    redisRes,
			Storage:  storageRes,
			ClamAV:   clamRes,
		},
	}
}

func (h *Handler) getReadinessReport(ctx context.Context) ReadinessReport {
	now := h.now()
	h.readinessMu.Lock()
	if h.readinessEntry != nil && now.Before(h.readinessEntry.expiresAt) {
		rep := h.readinessEntry.report
		h.readinessMu.Unlock()
		return rep
	}
	if h.readinessInflight != nil {
		ch := h.readinessInflight
		h.readinessMu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return h.probeReadiness(ctx)
		}
		h.readinessMu.Lock()
		if h.readinessEntry != nil {
			rep := h.readinessEntry.report
			h.readinessMu.Unlock()
			return rep
		}
		h.readinessMu.Unlock()
		return h.probeReadiness(ctx)
	}
	ch := make(chan struct{})
	h.readinessInflight = ch
	h.readinessMu.Unlock()

	rep := h.probeReadiness(ctx)

	h.readinessMu.Lock()
	h.readinessEntry = &cachedReadiness{
		expiresAt: h.now().Add(readinessCacheTTL),
		report:    rep,
	}
	h.readinessInflight = nil
	close(ch)
	h.readinessMu.Unlock()
	return rep
}

// GET /api/live — liveness probe (no dependency checks).
func (h *Handler) handleLive(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	middleware.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// GET /api/ready — readiness probe checking Postgres, Redis, and storage.
func (h *Handler) handleReady(w http.ResponseWriter, r *http.Request) {
	rep := h.getReadinessReport(r.Context())
	status := http.StatusOK
	label := "ready"
	if !rep.Ready {
		status = http.StatusServiceUnavailable
		label = "not_ready"
	}
	w.Header().Set("Cache-Control", "no-store")
	middleware.WriteJSON(w, status, map[string]any{
		"status": label,
		"checks": rep.Checks,
	})
}

// GET /api/health — internal operator health report; refused through public edge.
func (h *Handler) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if middleware.ArrivedThroughEdge(r) {
		middleware.WriteJSON(w, http.StatusForbidden, map[string]string{"error": "Forbidden"})
		return
	}
	rep := h.getReadinessReport(r.Context())
	healthy := rep.Ready && rep.Checks.Storage.Status != "down"
	status := http.StatusOK
	label := "healthy"
	if !healthy {
		status = http.StatusServiceUnavailable
		label = "degraded"
	}
	middleware.WriteJSON(w, status, map[string]any{
		"status":  label,
		"service": h.serviceName(),
		"region":  h.region(),
		"time":    h.now().Format(time.RFC3339Nano),
		"checks":  rep.Checks,
	})
}

var acceptedCSPContentTypes = map[string]struct{}{
	"application/csp-report":   {},
	"application/reports+json": {},
	"application/json":         {},
}

func extractMediaType(header string) string {
	if idx := strings.IndexByte(header, ';'); idx >= 0 {
		header = header[:idx]
	}
	return strings.ToLower(strings.TrimSpace(header))
}

// ExtractCSPDirectives extracts only violated/effective directive names from
// legacy CSP reports or Reporting API arrays — never URLs or bearer tokens.
func ExtractCSPDirectives(raw []byte) ([]string, error) {
	var payload any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	var out []string
	switch v := payload.(type) {
	case []any:
		for _, item := range v {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			body, ok := m["body"].(map[string]any)
			if !ok {
				continue
			}
			if d, ok := body["effectiveDirective"].(string); ok && d != "" {
				out = append(out, d)
			} else if d, ok := body["violatedDirective"].(string); ok && d != "" {
				out = append(out, d)
			}
		}
	case map[string]any:
		if rep, ok := v["csp-report"].(map[string]any); ok {
			if d, ok := rep["effective-directive"].(string); ok && d != "" {
				out = append(out, d)
			} else if d, ok := rep["violated-directive"].(string); ok && d != "" {
				out = append(out, d)
			}
		}
	}
	return out, nil
}

// POST /api/csp-report — accepts CSP reports <= 8KB, logs directives only, returns 204.
func (h *Handler) handleCSPReport(w http.ResponseWriter, r *http.Request) {
	mt := extractMediaType(r.Header.Get("Content-Type"))
	if _, ok := acceptedCSPContentTypes[mt]; !ok {
		w.WriteHeader(http.StatusUnsupportedMediaType)
		return
	}
	if r.ContentLength > MaxCSPReportBytes {
		h.logger.Warn("discarded oversized CSP report", slog.String("event", "csp_report_oversize"))
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, MaxCSPReportBytes+1))
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if len(raw) > MaxCSPReportBytes {
		h.logger.Warn("discarded oversized CSP report", slog.String("event", "csp_report_oversize"))
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		return
	}
	directives, err := ExtractCSPDirectives(raw)
	if err != nil {
		h.logger.Warn("discarded unreadable CSP report", slog.String("event", "csp_report_unparsed"))
	} else if len(directives) > 0 {
		h.logger.Warn("content security policy report",
			slog.String("event", "csp_report"),
			slog.Any("directives", directives),
		)
	}
	w.WriteHeader(http.StatusNoContent)
}

type sesEventPayload struct {
	EventType        string `json:"eventType"`
	NotificationType string `json:"notificationType"`
	Mail             *struct {
		MessageID string `json:"messageId"`
	} `json:"mail,omitempty"`
	Bounce *struct {
		BounceType        string `json:"bounceType"`
		BouncedRecipients []struct {
			EmailAddress string `json:"emailAddress"`
		} `json:"bouncedRecipients"`
	} `json:"bounce,omitempty"`
	Complaint *struct {
		ComplainedRecipients []struct {
			EmailAddress string `json:"emailAddress"`
		} `json:"complainedRecipients"`
	} `json:"complaint,omitempty"`
}

// SuppressionTarget describes a single email address to suppress.
type SuppressionTarget struct {
	Address string
	Kind    string // "bounce" | "complaint"
}

// ParseSESNotification parses the inner SES JSON message and extracts
// permanent-bounce or complaint suppression targets.
func ParseSESNotification(raw string) (notifType string, sourceMessageID string, targets []SuppressionTarget, ok bool) {
	var ev sesEventPayload
	if err := json.Unmarshal([]byte(raw), &ev); err != nil {
		return "", "", nil, false
	}
	notifType = ev.EventType
	if notifType == "" {
		notifType = ev.NotificationType
	}
	if notifType == "" {
		return "", "", nil, false
	}
	if ev.Mail != nil {
		sourceMessageID = ev.Mail.MessageID
	}
	switch notifType {
	case "Bounce":
		if ev.Bounce != nil && ev.Bounce.BounceType == "Permanent" {
			for _, rcpt := range ev.Bounce.BouncedRecipients {
				addr := strings.TrimSpace(rcpt.EmailAddress)
				if addr != "" {
					targets = append(targets, SuppressionTarget{Address: addr, Kind: "bounce"})
				}
			}
		}
	case "Complaint":
		if ev.Complaint != nil {
			for _, rcpt := range ev.Complaint.ComplainedRecipients {
				addr := strings.TrimSpace(rcpt.EmailAddress)
				if addr != "" {
					targets = append(targets, SuppressionTarget{Address: addr, Kind: "complaint"})
				}
			}
		}
	}
	return notifType, sourceMessageID, targets, true
}

// POST /api/email/events — AWS SNS bounce/complaint webhook.
func (h *Handler) handleEmailEvents(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if h.limiter != nil {
		ip := middleware.ClientIPForLimits(r, h.cfg)
		if ok, retry := h.limiter.LimitIP(ctx, middleware.RequestLimits.EmailEvents, ip); !ok {
			middleware.WriteError(w, r, db.ErrRateLimited(retry))
			return
		}
		if sec := r.Header.Get(email.WebhookSecretHeader); sec != "" {
			if ok, retry := h.limiter.LimitSubject(ctx, middleware.RequestLimits.EmailEvents, sec); !ok {
				middleware.WriteError(w, r, db.ErrRateLimited(retry))
				return
			}
		}
	}

	if h.cfg == nil || h.cfg.EmailWebhookSecret == "" || h.cfg.EmailSNSTopicARN == "" {
		middleware.WriteError(w, r, db.NewAppError(http.StatusServiceUnavailable, "NOT_CONFIGURED", "Not configured"))
		return
	}

	if r.URL.Query().Has("secret") {
		h.logger.Warn("email events rejected", slog.String("reason", "query"))
		middleware.WriteJSON(w, http.StatusForbidden, map[string]string{"error": "Forbidden"})
		return
	}

	headerSecret := r.Header.Get(email.WebhookSecretHeader)
	if !email.WebhookSecretMatches(headerSecret, h.cfg.EmailWebhookSecret) {
		middleware.WriteJSON(w, http.StatusForbidden, map[string]string{"error": "Forbidden"})
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, maxEmailEventsBytes+1))
	if err != nil || len(body) == 0 || len(body) > maxEmailEventsBytes {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}

	if h.snsVerifier == nil {
		middleware.WriteError(w, r, db.NewAppError(http.StatusServiceUnavailable, "NOT_CONFIGURED", "Not configured"))
		return
	}
	env, err := h.snsVerifier.VerifyRequest(ctx, headerSecret, body)
	if err != nil {
		switch {
		case errors.Is(err, email.ErrInvalidWebhookSecret),
			errors.Is(err, email.ErrInvalidCertURL),
			errors.Is(err, email.ErrInvalidSNSSignature),
			errors.Is(err, email.ErrTopicARNMismatch):
			h.logger.Warn("email events rejected", slog.String("reason", "sns_verify"))
			middleware.WriteJSON(w, http.StatusForbidden, map[string]string{"error": "Forbidden"})
		default:
			middleware.WriteError(w, r, db.ErrValidation())
		}
		return
	}

	if env.Type == "SubscriptionConfirmation" && env.SubscribeURL != nil && *env.SubscribeURL != "" {
		if !email.IsAllowedSubscribeURL(*env.SubscribeURL) {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, *env.SubscribeURL, nil)
		if err != nil {
			middleware.WriteError(w, r, db.ErrValidation())
			return
		}
		resp, err := h.httpClient.Do(req)
		if err != nil {
			h.logger.Error("email events subscription confirm failed")
			middleware.WriteError(w, r, db.NewAppError(http.StatusBadGateway, "UPSTREAM_UNAVAILABLE", "Upstream unavailable"))
			return
		}
		_ = resp.Body.Close()
		h.logger.Info("email events subscription confirmed")
		middleware.WriteJSON(w, http.StatusOK, map[string]bool{"confirmed": true})
		return
	}

	if env.Type != "Notification" || env.Message == nil {
		middleware.WriteJSON(w, http.StatusOK, map[string]bool{"received": true})
		return
	}

	notifType, sourceMsgID, targets, ok := ParseSESNotification(*env.Message)
	if !ok {
		middleware.WriteError(w, r, db.ErrValidation())
		return
	}
	if notifType != "Bounce" && notifType != "Complaint" {
		middleware.WriteJSON(w, http.StatusOK, map[string]bool{"received": true})
		return
	}

	for _, t := range targets {
		if err := h.recordEmailSuppression(ctx, t.Address, t.Kind, sourceMsgID); err != nil {
			h.logger.Error("failed to record email suppression")
		}
	}
	h.logger.Info("email suppressions recorded", slog.Int("count", len(targets)))
	middleware.WriteJSON(w, http.StatusOK, map[string]int{"suppressed": len(targets)})
}

func (h *Handler) recordEmailSuppression(ctx context.Context, address, kind, sourceMessageID string) error {
	if h.pool == nil {
		return nil
	}
	addrHash := crypto.SHA256Hex(strings.ToLower(strings.TrimSpace(address)))
	var existingID string
	err := h.pool.QueryRow(ctx,
		`SELECT id FROM email_suppressions WHERE address_hash = $1 AND cleared_at IS NULL LIMIT 1`,
		addrHash,
	).Scan(&existingID)
	if err == nil && existingID != "" {
		return nil // idempotent
	}

	tx, err := h.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	id := db.NewUUIDv7()
	var srcPtr *string
	if sourceMessageID != "" {
		s := sourceMessageID
		if len(s) > 200 {
			s = s[:200]
		}
		srcPtr = &s
	}
	if kind != "complaint" {
		kind = "bounce"
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO email_suppressions (id, address_hash, kind, source_message_id)
		 VALUES ($1, $2, $3, $4)`,
		id, addrHash, kind, srcPtr,
	); err != nil {
		return err
	}
	if _, err := audit.RecordAudit(ctx, tx, audit.EventInput{
		Action:        "email.suppressed",
		ResourceType:  "email_suppression",
		ResourceID:    &id,
		Result:        audit.ResultSuccess,
		PlatformEvent: true,
	}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
