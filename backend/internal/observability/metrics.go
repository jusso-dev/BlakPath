// Package observability provides Prometheus-compatible HTTP RED metrics,
// background worker/queue metrics, and AWS CloudWatch EMF / metric-filter
// compatible structured JSON logging with strict zero-PII guarantees.
package observability

import (
	"fmt"
	"io"
	"log/slog"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// HTTPDurationBucketsMs defines the latency histogram upper bounds in
// milliseconds for HTTP requests and worker job execution.
var HTTPDurationBucketsMs = []float64{
	10, 25, 50, 100, 250, 500, 1000, 2500, 5000,
}

// WorkerJobOutcome classifies a worker job execution for metrics.
type WorkerJobOutcome string

const (
	// WorkerJobProcessed records a job that completed successfully.
	WorkerJobProcessed WorkerJobOutcome = "processed"
	// WorkerJobFailed records a job attempt that failed.
	WorkerJobFailed WorkerJobOutcome = "failed"
	// WorkerJobRetried records a job scheduled for retry.
	WorkerJobRetried WorkerJobOutcome = "retried"
)

// MetricUnit matches AWS CloudWatch standard metric units.
type MetricUnit string

const (
	UnitCount        MetricUnit = "Count"
	UnitMilliseconds MetricUnit = "Milliseconds"
	UnitPercent      MetricUnit = "Percent"
	UnitBytes        MetricUnit = "Bytes"
	UnitNone         MetricUnit = "None"
)

// UnmatchedRoute is the fallback route label when chi does not match a route
// pattern. Raw request URLs are never recorded as metric labels.
const UnmatchedRoute = "unmatched"

const (
	maxLabelLen       = 128
	defaultNamespace  = "BlakPath"
	maxMetricLogDims  = 8
	microsPerMillisec = 1000.0
)

// MetricEvent describes a structured CloudWatch-compatible metric log record.
type MetricEvent struct {
	Signal     string
	Metric     string
	Value      float64
	Unit       MetricUnit
	Component  string
	Dimensions map[string]string
}

type httpReqKey struct {
	method      string
	route       string
	statusClass string
}

type httpRouteKey struct {
	method string
	route  string
}

type durationHistogram struct {
	// buckets[i] counts observations <= HTTPDurationBucketsMs[i];
	// the final slot counts all observations (+Inf).
	buckets   []atomic.Uint64
	count     atomic.Uint64
	sumMicros atomic.Uint64
}

func newDurationHistogram() *durationHistogram {
	return &durationHistogram{
		buckets: make([]atomic.Uint64, len(HTTPDurationBucketsMs)+1),
	}
}

func (h *durationHistogram) observe(d time.Duration) {
	if d < 0 {
		d = 0
	}
	ms := float64(d) / float64(time.Millisecond)
	for i, bound := range HTTPDurationBucketsMs {
		if ms <= bound {
			h.buckets[i].Add(1)
		}
	}
	h.buckets[len(HTTPDurationBucketsMs)].Add(1)
	h.count.Add(1)
	h.sumMicros.Add(uint64(d / time.Microsecond))
}

type workerQueueStats struct {
	processed atomic.Uint64
	failed    atomic.Uint64
	retried   atomic.Uint64
	duration  *durationHistogram
}

func newWorkerQueueStats() *workerQueueStats {
	return &workerQueueStats{
		duration: newDurationHistogram(),
	}
}

// Registry is a concurrency-safe in-memory collector for HTTP RED metrics and
// worker queue metrics. It has no external dependencies and renders standard
// Prometheus text exposition format 0.0.4.
type Registry struct {
	mu            sync.RWMutex
	httpRequests  map[httpReqKey]*atomic.Uint64
	httpErrors    map[httpRouteKey]*atomic.Uint64
	httpDurations map[httpRouteKey]*durationHistogram
	workerQueues  map[string]*workerQueueStats
}

// NewRegistry initializes an empty metrics Registry.
func NewRegistry() *Registry {
	return &Registry{
		httpRequests:  make(map[httpReqKey]*atomic.Uint64),
		httpErrors:    make(map[httpRouteKey]*atomic.Uint64),
		httpDurations: make(map[httpRouteKey]*durationHistogram),
		workerQueues:  make(map[string]*workerQueueStats),
	}
}

// StatusClass maps an HTTP status code to its low-cardinality class label
// ("2xx", "3xx", "4xx", "5xx", "1xx", or "other").
func StatusClass(code int) string {
	switch {
	case code >= 200 && code <= 299:
		return "2xx"
	case code >= 300 && code <= 399:
		return "3xx"
	case code >= 400 && code <= 499:
		return "4xx"
	case code >= 500 && code <= 599:
		return "5xx"
	case code >= 100 && code <= 199:
		return "1xx"
	default:
		return "other"
	}
}

// NormalizeRoutePattern returns a safe, low-cardinality route pattern label.
// Empty patterns return UnmatchedRoute; query strings are always stripped.
func NormalizeRoutePattern(pattern string) string {
	trimmed := strings.TrimSpace(pattern)
	if idx := strings.IndexByte(trimmed, '?'); idx >= 0 {
		trimmed = trimmed[:idx]
	}
	if trimmed == "" {
		return UnmatchedRoute
	}
	if len(trimmed) > maxLabelLen {
		return trimmed[:maxLabelLen]
	}
	return trimmed
}

func normalizeMethod(method string) string {
	upper := strings.ToUpper(strings.TrimSpace(method))
	switch upper {
	case "GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS":
		return upper
	default:
		return "OTHER"
	}
}

func normalizeQueue(queue string) string {
	trimmed := strings.TrimSpace(queue)
	if trimmed == "" {
		return "unknown"
	}
	if len(trimmed) > maxLabelLen {
		return trimmed[:maxLabelLen]
	}
	return trimmed
}

// RecordHTTP records one HTTP request's RED metrics (rate, 5xx errors, and
// duration histogram in milliseconds) keyed strictly by method + chi route
// pattern + status class.
func (r *Registry) RecordHTTP(method, routePattern string, statusCode int, duration time.Duration) {
	if r == nil {
		return
	}
	m := normalizeMethod(method)
	route := NormalizeRoutePattern(routePattern)
	sc := StatusClass(statusCode)

	reqCounter := r.getOrCreateHTTPRequestCounter(httpReqKey{
		method:      m,
		route:       route,
		statusClass: sc,
	})
	reqCounter.Add(1)

	routeKey := httpRouteKey{method: m, route: route}
	if statusCode >= 500 && statusCode <= 599 {
		r.getOrCreateHTTPErrorCounter(routeKey).Add(1)
	}
	r.getOrCreateHTTPDuration(routeKey).observe(duration)
}

// RecordWorkerJob records one worker job execution for queue by outcome
// (processed, failed, or retried) and duration in milliseconds.
func (r *Registry) RecordWorkerJob(queue string, outcome WorkerJobOutcome, duration time.Duration) {
	if r == nil {
		return
	}
	q := normalizeQueue(queue)
	stats := r.getOrCreateWorkerQueue(q)
	switch outcome {
	case WorkerJobProcessed:
		stats.processed.Add(1)
	case WorkerJobFailed:
		stats.failed.Add(1)
	case WorkerJobRetried:
		stats.retried.Add(1)
	default:
		stats.processed.Add(1)
	}
	stats.duration.observe(duration)
}

// RecordWorkerProcessed records a successfully processed worker job.
func (r *Registry) RecordWorkerProcessed(queue string, duration time.Duration) {
	r.RecordWorkerJob(queue, WorkerJobProcessed, duration)
}

// RecordWorkerFailed records a failed worker job attempt.
func (r *Registry) RecordWorkerFailed(queue string, duration time.Duration) {
	r.RecordWorkerJob(queue, WorkerJobFailed, duration)
}

// RecordWorkerRetried records a retried worker job attempt.
func (r *Registry) RecordWorkerRetried(queue string, duration time.Duration) {
	r.RecordWorkerJob(queue, WorkerJobRetried, duration)
}

func (r *Registry) getOrCreateHTTPRequestCounter(k httpReqKey) *atomic.Uint64 {
	r.mu.RLock()
	c, ok := r.httpRequests[k]
	r.mu.RUnlock()
	if ok {
		return c
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if c, ok = r.httpRequests[k]; ok {
		return c
	}
	c = &atomic.Uint64{}
	r.httpRequests[k] = c
	return c
}

func (r *Registry) getOrCreateHTTPErrorCounter(k httpRouteKey) *atomic.Uint64 {
	r.mu.RLock()
	c, ok := r.httpErrors[k]
	r.mu.RUnlock()
	if ok {
		return c
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if c, ok = r.httpErrors[k]; ok {
		return c
	}
	c = &atomic.Uint64{}
	r.httpErrors[k] = c
	return c
}

func (r *Registry) getOrCreateHTTPDuration(k httpRouteKey) *durationHistogram {
	r.mu.RLock()
	h, ok := r.httpDurations[k]
	r.mu.RUnlock()
	if ok {
		return h
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if h, ok = r.httpDurations[k]; ok {
		return h
	}
	h = newDurationHistogram()
	r.httpDurations[k] = h
	return h
}

func (r *Registry) getOrCreateWorkerQueue(queue string) *workerQueueStats {
	r.mu.RLock()
	s, ok := r.workerQueues[queue]
	r.mu.RUnlock()
	if ok {
		return s
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if s, ok = r.workerQueues[queue]; ok {
		return s
	}
	s = newWorkerQueueStats()
	r.workerQueues[queue] = s
	return s
}

func escapePromLabel(v string) string {
	var b strings.Builder
	b.Grow(len(v))
	for i := 0; i < len(v); i++ {
		switch v[i] {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		default:
			b.WriteByte(v[i])
		}
	}
	return b.String()
}

func formatFloat(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "0"
	}
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// WritePrometheus writes all collected HTTP and worker metrics in Prometheus
// text exposition format (version 0.0.4) with deterministic label ordering.
func (r *Registry) WritePrometheus(w io.Writer) error {
	if w == nil {
		return nil
	}

	type reqEntry struct {
		key httpReqKey
		val uint64
	}
	type errEntry struct {
		key httpRouteKey
		val uint64
	}
	type histSnap struct {
		buckets []uint64
		sumMs   float64
		count   uint64
	}
	type httpHistEntry struct {
		key  httpRouteKey
		snap histSnap
	}
	type workerEntry struct {
		queue     string
		processed uint64
		failed    uint64
		retried   uint64
		duration  histSnap
	}

	snapshotHist := func(h *durationHistogram) histSnap {
		b := make([]uint64, len(h.buckets))
		for i := range h.buckets {
			b[i] = h.buckets[i].Load()
		}
		return histSnap{
			buckets: b,
			sumMs:   float64(h.sumMicros.Load()) / microsPerMillisec,
			count:   h.count.Load(),
		}
	}

	var (
		reqs    []reqEntry
		errs    []errEntry
		hists   []httpHistEntry
		workers []workerEntry
	)

	if r != nil {
		r.mu.RLock()
		reqs = make([]reqEntry, 0, len(r.httpRequests))
		for k, v := range r.httpRequests {
			reqs = append(reqs, reqEntry{key: k, val: v.Load()})
		}
		errs = make([]errEntry, 0, len(r.httpErrors))
		for k, v := range r.httpErrors {
			errs = append(errs, errEntry{key: k, val: v.Load()})
		}
		hists = make([]httpHistEntry, 0, len(r.httpDurations))
		for k, h := range r.httpDurations {
			hists = append(hists, httpHistEntry{key: k, snap: snapshotHist(h)})
		}
		workers = make([]workerEntry, 0, len(r.workerQueues))
		for q, s := range r.workerQueues {
			workers = append(workers, workerEntry{
				queue:     q,
				processed: s.processed.Load(),
				failed:    s.failed.Load(),
				retried:   s.retried.Load(),
				duration:  snapshotHist(s.duration),
			})
		}
		r.mu.RUnlock()
	}

	sort.Slice(reqs, func(i, j int) bool {
		if reqs[i].key.method != reqs[j].key.method {
			return reqs[i].key.method < reqs[j].key.method
		}
		if reqs[i].key.route != reqs[j].key.route {
			return reqs[i].key.route < reqs[j].key.route
		}
		return reqs[i].key.statusClass < reqs[j].key.statusClass
	})
	sort.Slice(errs, func(i, j int) bool {
		if errs[i].key.method != errs[j].key.method {
			return errs[i].key.method < errs[j].key.method
		}
		return errs[i].key.route < errs[j].key.route
	})
	sort.Slice(hists, func(i, j int) bool {
		if hists[i].key.method != hists[j].key.method {
			return hists[i].key.method < hists[j].key.method
		}
		return hists[i].key.route < hists[j].key.route
	})
	sort.Slice(workers, func(i, j int) bool {
		return workers[i].queue < workers[j].queue
	})

	var b strings.Builder

	b.WriteString("# HELP blakpath_http_requests_total Total HTTP requests by method, route pattern, and status class.\n")
	b.WriteString("# TYPE blakpath_http_requests_total counter\n")
	for _, e := range reqs {
		fmt.Fprintf(&b, "blakpath_http_requests_total{method=\"%s\",route=\"%s\",status_class=\"%s\"} %d\n",
			escapePromLabel(e.key.method),
			escapePromLabel(e.key.route),
			escapePromLabel(e.key.statusClass),
			e.val,
		)
	}

	b.WriteString("# HELP blakpath_http_errors_total Total HTTP 5xx server error responses by method and route pattern.\n")
	b.WriteString("# TYPE blakpath_http_errors_total counter\n")
	for _, e := range errs {
		fmt.Fprintf(&b, "blakpath_http_errors_total{method=\"%s\",route=\"%s\"} %d\n",
			escapePromLabel(e.key.method),
			escapePromLabel(e.key.route),
			e.val,
		)
	}

	b.WriteString("# HELP blakpath_http_request_duration_ms HTTP request duration distribution in milliseconds.\n")
	b.WriteString("# TYPE blakpath_http_request_duration_ms histogram\n")
	for _, e := range hists {
		m := escapePromLabel(e.key.method)
		rt := escapePromLabel(e.key.route)
		for i, bound := range HTTPDurationBucketsMs {
			fmt.Fprintf(&b, "blakpath_http_request_duration_ms_bucket{method=\"%s\",route=\"%s\",le=\"%s\"} %d\n",
				m, rt, formatFloat(bound), e.snap.buckets[i])
		}
		fmt.Fprintf(&b, "blakpath_http_request_duration_ms_bucket{method=\"%s\",route=\"%s\",le=\"+Inf\"} %d\n",
			m, rt, e.snap.buckets[len(HTTPDurationBucketsMs)])
		fmt.Fprintf(&b, "blakpath_http_request_duration_ms_sum{method=\"%s\",route=\"%s\"} %s\n",
			m, rt, formatFloat(e.snap.sumMs))
		fmt.Fprintf(&b, "blakpath_http_request_duration_ms_count{method=\"%s\",route=\"%s\"} %d\n",
			m, rt, e.snap.count)
	}

	b.WriteString("# HELP blakpath_worker_jobs_processed_total Total worker jobs processed successfully by queue.\n")
	b.WriteString("# TYPE blakpath_worker_jobs_processed_total counter\n")
	for _, e := range workers {
		fmt.Fprintf(&b, "blakpath_worker_jobs_processed_total{queue=\"%s\"} %d\n",
			escapePromLabel(e.queue), e.processed)
	}

	b.WriteString("# HELP blakpath_worker_jobs_failed_total Total worker job attempts failed by queue.\n")
	b.WriteString("# TYPE blakpath_worker_jobs_failed_total counter\n")
	for _, e := range workers {
		fmt.Fprintf(&b, "blakpath_worker_jobs_failed_total{queue=\"%s\"} %d\n",
			escapePromLabel(e.queue), e.failed)
	}

	b.WriteString("# HELP blakpath_worker_jobs_retried_total Total worker job attempts retried by queue.\n")
	b.WriteString("# TYPE blakpath_worker_jobs_retried_total counter\n")
	for _, e := range workers {
		fmt.Fprintf(&b, "blakpath_worker_jobs_retried_total{queue=\"%s\"} %d\n",
			escapePromLabel(e.queue), e.retried)
	}

	b.WriteString("# HELP blakpath_worker_job_duration_ms Worker job execution duration distribution in milliseconds.\n")
	b.WriteString("# TYPE blakpath_worker_job_duration_ms histogram\n")
	for _, e := range workers {
		q := escapePromLabel(e.queue)
		for i, bound := range HTTPDurationBucketsMs {
			fmt.Fprintf(&b, "blakpath_worker_job_duration_ms_bucket{queue=\"%s\",le=\"%s\"} %d\n",
				q, formatFloat(bound), e.duration.buckets[i])
		}
		fmt.Fprintf(&b, "blakpath_worker_job_duration_ms_bucket{queue=\"%s\",le=\"+Inf\"} %d\n",
			q, e.duration.buckets[len(HTTPDurationBucketsMs)])
		fmt.Fprintf(&b, "blakpath_worker_job_duration_ms_sum{queue=\"%s\"} %s\n",
			q, formatFloat(e.duration.sumMs))
		fmt.Fprintf(&b, "blakpath_worker_job_duration_ms_count{queue=\"%s\"} %d\n",
			q, e.duration.count)
	}

	_, err := io.WriteString(w, b.String())
	return err
}

// allowedDimensionKeys restricts EmitMetricLog dimensions to low-cardinality,
// non-PII operational labels so user identifiers, emails, tokens, or raw paths
// can never enter CloudWatch metrics or logs.
var allowedDimensionKeys = map[string]struct{}{
	"route":        {},
	"method":       {},
	"status_class": {},
	"queue":        {},
	"outcome":      {},
	"task":         {},
	"environment":  {},
}

// EmitMetricLog writes a structured JSON log record compatible with both AWS
// CloudWatch Embedded Metric Format (EMF) and CloudWatch Logs metric filters.
// It enforces zero PII by allowlisting only safe low-cardinality dimensions.
func EmitMetricLog(logger *slog.Logger, event MetricEvent) {
	if logger == nil {
		return
	}
	signal := strings.TrimSpace(event.Signal)
	if signal == "" {
		signal = "operational_metric"
	}
	metric := strings.TrimSpace(event.Metric)
	if metric == "" {
		return
	}
	unit := event.Unit
	if unit == "" {
		unit = UnitCount
	}
	component := strings.TrimSpace(event.Component)
	if component == "" {
		component = "backend"
	}
	value := event.Value
	if math.IsNaN(value) || math.IsInf(value, 0) {
		value = 0
	}

	dimKeys := []string{"component"}
	safeDims := make([]slog.Attr, 0, len(event.Dimensions))
	if len(event.Dimensions) > 0 {
		keys := make([]string, 0, len(event.Dimensions))
		for k := range event.Dimensions {
			if _, ok := allowedDimensionKeys[k]; ok {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		if len(keys) > maxMetricLogDims {
			keys = keys[:maxMetricLogDims]
		}
		for _, k := range keys {
			v := strings.TrimSpace(event.Dimensions[k])
			if v == "" {
				continue
			}
			if k == "route" {
				v = NormalizeRoutePattern(v)
			} else if len(v) > maxLabelLen {
				v = v[:maxLabelLen]
			}
			dimKeys = append(dimKeys, k)
			safeDims = append(safeDims, slog.String(k, v))
		}
	}

	emf := map[string]any{
		"Timestamp": time.Now().UTC().UnixMilli(),
		"CloudWatchMetrics": []map[string]any{
			{
				"Namespace":  defaultNamespace,
				"Dimensions": [][]string{dimKeys},
				"Metrics": []map[string]string{
					{
						"Name": metric,
						"Unit": string(unit),
					},
				},
			},
		},
	}

	attrs := make([]any, 0, 7+len(safeDims))
	attrs = append(attrs,
		slog.Any("_aws", emf),
		slog.String("signal", signal),
		slog.String("metric", metric),
		slog.Float64("value", value),
		slog.String("unit", string(unit)),
		slog.String("component", component),
		slog.Float64(metric, value),
	)
	for _, d := range safeDims {
		attrs = append(attrs, d)
	}

	logger.Info("metric", attrs...)
}
