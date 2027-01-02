package observability

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// TraceparentHeader is the canonical W3C Trace Context HTTP header name.
	TraceparentHeader = "traceparent"

	defaultBatchSize     = 64
	defaultFlushInterval = 5 * time.Second
	defaultQueueSize     = 512
	defaultExportTimeout = 5 * time.Second
	maxSpanNameLen       = 128
	maxSpanAttrValueLen  = 256
	maxStatusMessageLen  = 128

	instrumentationScopeName    = "github.com/jusso-dev/BlakPath/backend/internal/observability"
	instrumentationScopeVersion = "1.0.0"

	traceFlagSampled byte = 0x01
)

// SpanKind matches the OpenTelemetry OTLP Span.SpanKind enum values.
type SpanKind int

const (
	SpanKindUnspecified SpanKind = 0
	SpanKindInternal    SpanKind = 1
	SpanKindServer      SpanKind = 2
	SpanKindClient      SpanKind = 3
	SpanKindProducer    SpanKind = 4
	SpanKindConsumer    SpanKind = 5
)

// StatusCode matches the OpenTelemetry OTLP Status.StatusCode enum values.
type StatusCode int

const (
	StatusUnset StatusCode = 0
	StatusOK    StatusCode = 1
	StatusError StatusCode = 2
)

// TraceContext holds W3C Trace Context identifiers propagated across requests
// and child spans.
type TraceContext struct {
	TraceID string
	SpanID  string
	Flags   byte
}

// IsValid reports whether TraceID (32 hex) and SpanID (16 hex) are valid
// non-zero W3C Trace Context identifiers.
func (tc TraceContext) IsValid() bool {
	return isValidHexID(tc.TraceID, 32) && isValidHexID(tc.SpanID, 16)
}

// IsSampled reports whether the sampled flag (bit 0) is set.
func (tc TraceContext) IsSampled() bool {
	return tc.Flags&traceFlagSampled != 0
}

type traceContextKey struct{}

// ContextWithTrace attaches a W3C TraceContext to ctx.
func ContextWithTrace(ctx context.Context, tc TraceContext) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, traceContextKey{}, tc)
}

// TraceFromContext extracts the W3C TraceContext from ctx, if present and valid.
func TraceFromContext(ctx context.Context) (TraceContext, bool) {
	if ctx == nil {
		return TraceContext{}, false
	}
	tc, ok := ctx.Value(traceContextKey{}).(TraceContext)
	if !ok || !tc.IsValid() {
		return TraceContext{}, false
	}
	return tc, true
}

// TraceIDFromContext returns the active 32-hex trace ID or "" if absent.
func TraceIDFromContext(ctx context.Context) string {
	tc, ok := TraceFromContext(ctx)
	if !ok {
		return ""
	}
	return tc.TraceID
}

// ParseTraceparent parses a W3C Trace Context `traceparent` header of the form
// `00-<32hex-traceID>-<16hex-spanID>-<2hex-flags>`. All-zero trace or span IDs
// and malformed values are rejected.
func ParseTraceparent(header string) (TraceContext, bool) {
	trimmed := strings.TrimSpace(header)
	if trimmed == "" {
		return TraceContext{}, false
	}
	parts := strings.Split(trimmed, "-")
	if len(parts) != 4 {
		return TraceContext{}, false
	}
	version, traceID, spanID, flagsHex := parts[0], parts[1], parts[2], parts[3]
	if version != "00" {
		return TraceContext{}, false
	}
	if !isValidHexID(traceID, 32) || !isValidHexID(spanID, 16) {
		return TraceContext{}, false
	}
	if len(flagsHex) != 2 || !isLowerHex(flagsHex) {
		return TraceContext{}, false
	}
	flagsBytes, err := hex.DecodeString(flagsHex)
	if err != nil || len(flagsBytes) != 1 {
		return TraceContext{}, false
	}
	return TraceContext{
		TraceID: traceID,
		SpanID:  spanID,
		Flags:   flagsBytes[0],
	}, true
}

// FormatTraceparent formats a valid TraceContext into a W3C `traceparent`
// header value (`00-<traceID>-<spanID>-<flags>`). Invalid contexts return "".
func FormatTraceparent(tc TraceContext) string {
	if !tc.IsValid() {
		return ""
	}
	return fmt.Sprintf("00-%s-%s-%02x", tc.TraceID, tc.SpanID, tc.Flags)
}

func isLowerHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func isValidHexID(s string, expectedLen int) bool {
	if len(s) != expectedLen || !isLowerHex(s) {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] != '0' {
			return true
		}
	}
	return false
}

func newRandomHexID(byteLen int) string {
	buf := make([]byte, byteLen)
	for attempt := 0; attempt < 8; attempt++ {
		if _, err := rand.Read(buf); err != nil {
			continue
		}
		allZero := true
		for _, b := range buf {
			if b != 0 {
				allZero = false
				break
			}
		}
		if !allZero {
			return hex.EncodeToString(buf)
		}
	}
	// Fallback if crypto/rand ever returned all zeros (practically impossible).
	buf[byteLen-1] = 1
	return hex.EncodeToString(buf)
}

// SpanAttr represents a typed key-value attribute candidate on a span.
// Only keys in AllowedSpanAttributeKeys are retained on exported spans.
type SpanAttr struct {
	Key   string
	Value any
}

// StringAttr creates a string span attribute.
func StringAttr(key, value string) SpanAttr {
	return SpanAttr{Key: key, Value: value}
}

// IntAttr creates an integer span attribute.
func IntAttr(key string, value int) SpanAttr {
	return SpanAttr{Key: key, Value: int64(value)}
}

// BoolAttr creates a boolean span attribute.
func BoolAttr(key string, value bool) SpanAttr {
	return SpanAttr{Key: key, Value: value}
}

// allowedSpanAttributeKeys is the strict non-PII allowlist for span attributes.
// Any attribute key not in this set (such as applicant.name, email, dob,
// evidence.content, raw URLs, or tokens) is dropped before a span can ever
// leave the process.
var allowedSpanAttributeKeys = map[string]struct{}{
	"http.request.method":       {},
	"http.route":                {},
	"http.response.status_code": {},
	"blakpath.queue":            {},
	"blakpath.task":             {},
	"blakpath.outcome":          {},
	"blakpath.service":          {},
	"service.name":              {},
	"deployment.environment":    {},
	"error.type":                {},
}

// IsAllowedSpanAttribute reports whether key is permitted by the strict
// non-PII span attribute allowlist.
func IsAllowedSpanAttribute(key string) bool {
	_, ok := allowedSpanAttributeKeys[key]
	return ok
}

// TracerConfig configures a lightweight stdlib-only OTLP/HTTP JSON Tracer.
type TracerConfig struct {
	Endpoint      string
	Headers       map[string]string
	ServiceName   string
	Environment   string
	Disabled      bool
	BatchSize     int
	FlushInterval time.Duration
	QueueSize     int
	ExportTimeout time.Duration
	HTTPClient    *http.Client
}

// Tracer creates W3C-compatible spans and asynchronously batches them over
// OTLP/HTTP JSON (`POST /v1/traces`) when configured with an endpoint.
// When Endpoint is empty or Disabled is true, Tracer operates in zero-network
// no-op export mode while still generating and propagating W3C Trace Context.
type Tracer struct {
	serviceName   string
	environment   string
	tracesURL     string
	headers       map[string]string
	exportEnabled bool
	batchSize     int
	flushInterval time.Duration
	exportTimeout time.Duration
	client        *http.Client
	logger        *slog.Logger

	queue          chan otlpSpan
	stopCh         chan struct{}
	doneCh         chan struct{}
	shutdownOnce   sync.Once
	shutdownCtxMu  sync.Mutex
	shutdownCtx    context.Context
	droppedSpans   atomic.Uint64
	exportedSpans  atomic.Uint64
	exportFailures atomic.Uint64
}

var (
	noopTracer    = NewTracer(TracerConfig{ServiceName: "blakpath"}, nil)
	defaultTracer atomic.Pointer[Tracer]
)

// SetDefaultTracer registers the process-wide default tracer used by HTTP
// middleware and worker processors when an explicit tracer is not injected.
func SetDefaultTracer(t *Tracer) {
	defaultTracer.Store(t)
}

// DefaultTracer returns the process-wide default tracer, or a lightweight
// no-op tracer if none has been registered.
func DefaultTracer() *Tracer {
	if t := defaultTracer.Load(); t != nil {
		return t
	}
	return noopTracer
}

// NewTracerFromEnv constructs a Tracer from standard OpenTelemetry environment
// variables:
//   - OTEL_TRACES_ENABLED ("false" or "0" disables exporting)
//   - OTEL_EXPORTER_OTLP_TRACES_ENDPOINT / OTEL_EXPORTER_OTLP_ENDPOINT
//   - OTEL_EXPORTER_OTLP_HEADERS (comma-separated key=value pairs)
//   - OTEL_SERVICE_NAME (falls back to defaultServiceName)
//   - DEPLOYMENT_ENVIRONMENT / NODE_ENV
func NewTracerFromEnv(defaultServiceName string, logger *slog.Logger) *Tracer {
	enabledEnv := strings.TrimSpace(os.Getenv("OTEL_TRACES_ENABLED"))
	disabled := strings.EqualFold(enabledEnv, "false") || enabledEnv == "0"

	endpoint := strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"))
	if endpoint == "" {
		endpoint = strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"))
	}

	serviceName := strings.TrimSpace(os.Getenv("OTEL_SERVICE_NAME"))
	if serviceName == "" {
		serviceName = strings.TrimSpace(defaultServiceName)
	}
	if serviceName == "" {
		serviceName = "blakpath"
	}

	env := strings.TrimSpace(os.Getenv("DEPLOYMENT_ENVIRONMENT"))
	if env == "" {
		env = strings.TrimSpace(os.Getenv("NODE_ENV"))
	}

	headers := parseOTLPHeaders(os.Getenv("OTEL_EXPORTER_OTLP_HEADERS"))

	return NewTracer(TracerConfig{
		Endpoint:    endpoint,
		Headers:     headers,
		ServiceName: serviceName,
		Environment: env,
		Disabled:    disabled,
	}, logger)
}

// NewTracer constructs a Tracer from an explicit TracerConfig.
func NewTracer(cfg TracerConfig, logger *slog.Logger) *Tracer {
	serviceName := sanitizeString(cfg.ServiceName, maxSpanAttrValueLen)
	if serviceName == "" {
		serviceName = "blakpath"
	}
	env := sanitizeString(cfg.Environment, maxSpanAttrValueLen)

	batchSize := cfg.BatchSize
	if batchSize <= 0 {
		batchSize = defaultBatchSize
	}
	flushInterval := cfg.FlushInterval
	if flushInterval <= 0 {
		flushInterval = defaultFlushInterval
	}
	queueSize := cfg.QueueSize
	if queueSize <= 0 {
		queueSize = defaultQueueSize
	}
	exportTimeout := cfg.ExportTimeout
	if exportTimeout <= 0 {
		exportTimeout = defaultExportTimeout
	}

	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: exportTimeout}
	}

	t := &Tracer{
		serviceName:   serviceName,
		environment:   env,
		batchSize:     batchSize,
		flushInterval: flushInterval,
		exportTimeout: exportTimeout,
		client:        client,
		logger:        logger,
	}

	rawEndpoint := strings.TrimSpace(cfg.Endpoint)
	if cfg.Disabled || rawEndpoint == "" {
		return t
	}

	tracesURL, err := resolveTracesURL(rawEndpoint)
	if err != nil {
		if logger != nil {
			logger.Warn("invalid OTLP endpoint; tracing exporter disabled",
				slog.String("component", "observability"),
				slog.String("reason", err.Error()),
			)
		}
		return t
	}

	if len(cfg.Headers) > 0 {
		t.headers = make(map[string]string, len(cfg.Headers))
		for k, v := range cfg.Headers {
			ck := strings.TrimSpace(k)
			cv := strings.TrimSpace(v)
			if ck != "" && cv != "" {
				t.headers[ck] = cv
			}
		}
	}

	t.tracesURL = tracesURL
	t.exportEnabled = true
	t.queue = make(chan otlpSpan, queueSize)
	t.stopCh = make(chan struct{})
	t.doneCh = make(chan struct{})

	go t.runExporter()

	if logger != nil {
		logger.Info("OTLP trace exporter initialised",
			slog.String("component", "observability"),
			slog.String("serviceName", t.serviceName),
		)
	}

	return t
}

func resolveTracesURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("malformed URL")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("unsupported URL scheme %q (expected http or https)", u.Scheme)
	}
	if u.Host == "" {
		return "", fmt.Errorf("missing host in OTLP endpoint")
	}
	u.RawQuery = ""
	u.Fragment = ""
	trimmedPath := strings.TrimRight(u.Path, "/")
	if !strings.HasSuffix(trimmedPath, "/v1/traces") {
		u.Path = trimmedPath + "/v1/traces"
	} else {
		u.Path = trimmedPath
	}
	return u.String(), nil
}

func parseOTLPHeaders(raw string) map[string]string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	out := make(map[string]string)
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		k, v, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if decoded, err := url.QueryUnescape(v); err == nil {
			v = decoded
		}
		if k != "" && v != "" {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ExportEnabled reports whether this tracer exports spans over OTLP/HTTP.
func (t *Tracer) ExportEnabled() bool {
	return t != nil && t.exportEnabled
}

// DroppedSpans returns the number of spans dropped because the bounded export
// queue was full or the tracer was shutting down.
func (t *Tracer) DroppedSpans() uint64 {
	if t == nil {
		return 0
	}
	return t.droppedSpans.Load()
}

// ExportedSpans returns the number of spans successfully accepted by the OTLP
// collector.
func (t *Tracer) ExportedSpans() uint64 {
	if t == nil {
		return 0
	}
	return t.exportedSpans.Load()
}

// Span represents an active in-flight trace span.
type Span struct {
	tracer       *Tracer
	traceID      string
	spanID       string
	parentSpanID string
	flags        byte
	kind         SpanKind
	startTime    time.Time

	mu      sync.Mutex
	name    string
	attrs   map[string]any
	endOnce sync.Once
}

// TraceID returns the span's 32-hex W3C trace identifier.
func (s *Span) TraceID() string {
	if s == nil {
		return ""
	}
	return s.traceID
}

// SpanID returns the span's 16-hex W3C span identifier.
func (s *Span) SpanID() string {
	if s == nil {
		return ""
	}
	return s.spanID
}

// ParentSpanID returns the parent span's 16-hex identifier, or "" for root spans.
func (s *Span) ParentSpanID() string {
	if s == nil {
		return ""
	}
	return s.parentSpanID
}

// TraceContext returns the span's W3C TraceContext for outbound propagation.
func (s *Span) TraceContext() TraceContext {
	if s == nil {
		return TraceContext{}
	}
	return TraceContext{
		TraceID: s.traceID,
		SpanID:  s.spanID,
		Flags:   s.flags,
	}
}

// SetName updates the span's operational name (e.g. after chi matches a route).
func (s *Span) SetName(name string) {
	if s == nil {
		return
	}
	clean := sanitizeString(name, maxSpanNameLen)
	if clean == "" {
		return
	}
	s.mu.Lock()
	s.name = clean
	s.mu.Unlock()
}

// SetAttributes adds allowlisted operational attributes to the span.
// Any key outside allowedSpanAttributeKeys is silently stripped so PII can
// never be recorded or exported.
func (s *Span) SetAttributes(attrs ...SpanAttr) {
	if s == nil || len(attrs) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.attrs == nil {
		s.attrs = make(map[string]any, len(attrs))
	}
	for _, a := range attrs {
		if !IsAllowedSpanAttribute(a.Key) {
			continue
		}
		if v, ok := sanitizeAttrValue(a.Key, a.Value); ok {
			s.attrs[a.Key] = v
		}
	}
}

// StartSpan starts a new span linked to any parent TraceContext on ctx,
// attaches the new span's TraceContext to the returned context, and records
// any allowlisted attributes.
func (t *Tracer) StartSpan(ctx context.Context, name string, kind SpanKind, attrs ...SpanAttr) (context.Context, *Span) {
	if ctx == nil {
		ctx = context.Background()
	}
	if t == nil {
		t = noopTracer
	}

	var traceID, parentSpanID string
	flags := traceFlagSampled
	if parent, ok := TraceFromContext(ctx); ok {
		traceID = parent.TraceID
		parentSpanID = parent.SpanID
		flags = parent.Flags
	} else {
		traceID = newRandomHexID(16)
	}
	spanID := newRandomHexID(8)

	cleanName := sanitizeString(name, maxSpanNameLen)
	if cleanName == "" {
		cleanName = "unnamed"
	}

	s := &Span{
		tracer:       t,
		traceID:      traceID,
		spanID:       spanID,
		parentSpanID: parentSpanID,
		flags:        flags,
		kind:         kind,
		startTime:    time.Now().UTC(),
		name:         cleanName,
	}
	if len(attrs) > 0 {
		s.SetAttributes(attrs...)
	}

	nextCtx := ContextWithTrace(ctx, s.TraceContext())
	return nextCtx, s
}

// End finishes the span and enqueues it for asynchronous OTLP/HTTP export.
// Calling End more than once is a safe no-op.
func (s *Span) End(statusCode StatusCode, errMsg string) {
	if s == nil {
		return
	}
	s.endOnce.Do(func() {
		t := s.tracer
		if t == nil || !t.exportEnabled {
			return
		}
		endTime := time.Now().UTC()
		if endTime.Before(s.startTime) {
			endTime = s.startTime
		}

		s.mu.Lock()
		name := s.name
		attrs := make([]otlpKeyValue, 0, len(s.attrs))
		if len(s.attrs) > 0 {
			keys := make([]string, 0, len(s.attrs))
			for k := range s.attrs {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				if kv, ok := toOTLPKeyValue(k, s.attrs[k]); ok {
					attrs = append(attrs, kv)
				}
			}
		}
		s.mu.Unlock()

		var status *otlpStatus
		cleanMsg := sanitizeString(errMsg, maxStatusMessageLen)
		if statusCode != StatusUnset || cleanMsg != "" {
			status = &otlpStatus{
				Code:    int(statusCode),
				Message: cleanMsg,
			}
		}

		rec := otlpSpan{
			TraceID:           s.traceID,
			SpanID:            s.spanID,
			ParentSpanID:      s.parentSpanID,
			Name:              name,
			Kind:              int(s.kind),
			StartTimeUnixNano: strconv.FormatInt(s.startTime.UnixNano(), 10),
			EndTimeUnixNano:   strconv.FormatInt(endTime.UnixNano(), 10),
			Attributes:        attrs,
			Status:            status,
		}

		t.enqueue(rec)
	})
}

func (t *Tracer) enqueue(rec otlpSpan) {
	select {
	case <-t.stopCh:
		t.droppedSpans.Add(1)
		return
	default:
	}
	select {
	case t.queue <- rec:
	case <-t.stopCh:
		t.droppedSpans.Add(1)
	default:
		t.droppedSpans.Add(1)
	}
}

// Shutdown flushes all queued spans and stops the background exporter worker.
// It is idempotent and safe to call multiple times or on a no-op/nil Tracer.
func (t *Tracer) Shutdown(ctx context.Context) error {
	if t == nil || !t.exportEnabled {
		return nil
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), t.exportTimeout)
		defer cancel()
	}

	t.shutdownOnce.Do(func() {
		t.shutdownCtxMu.Lock()
		t.shutdownCtx = ctx
		t.shutdownCtxMu.Unlock()
		close(t.stopCh)
	})

	select {
	case <-t.doneCh:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (t *Tracer) getShutdownCtx() context.Context {
	t.shutdownCtxMu.Lock()
	ctx := t.shutdownCtx
	t.shutdownCtxMu.Unlock()
	if ctx != nil {
		return ctx
	}
	return context.Background()
}

func (t *Tracer) runExporter() {
	defer close(t.doneCh)

	ticker := time.NewTicker(t.flushInterval)
	defer ticker.Stop()

	batch := make([]otlpSpan, 0, t.batchSize)

	flush := func(ctx context.Context) {
		if len(batch) == 0 {
			return
		}
		t.exportBatch(ctx, batch)
		batch = batch[:0]
	}

	for {
		select {
		case sp := <-t.queue:
			batch = append(batch, sp)
			if len(batch) >= t.batchSize {
				flush(context.Background())
			}
		case <-ticker.C:
			flush(context.Background())
		case <-t.stopCh:
			sctx := t.getShutdownCtx()
			for {
				select {
				case sp := <-t.queue:
					batch = append(batch, sp)
					if len(batch) >= t.batchSize {
						flush(sctx)
					}
				default:
					flush(sctx)
					return
				}
			}
		}
	}
}

func (t *Tracer) exportBatch(parentCtx context.Context, spans []otlpSpan) {
	if len(spans) == 0 {
		return
	}
	payload := otlpExportTraceRequest{
		ResourceSpans: []otlpResourceSpans{
			{
				Resource: otlpResource{
					Attributes: t.resourceAttributes(),
				},
				ScopeSpans: []otlpScopeSpans{
					{
						Scope: otlpInstrumentationScope{
							Name:    instrumentationScopeName,
							Version: instrumentationScopeVersion,
						},
						Spans: spans,
					},
				},
			},
		},
	}

	body, err := json.Marshal(payload)
	if err != nil {
		t.exportFailures.Add(1)
		return
	}

	ctx, cancel := context.WithTimeout(parentCtx, t.exportTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.tracesURL, bytes.NewReader(body))
	if err != nil {
		t.exportFailures.Add(1)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range t.headers {
		req.Header.Set(k, v)
	}

	resp, err := t.client.Do(req)
	if err != nil {
		t.exportFailures.Add(1)
		if t.logger != nil {
			t.logger.Warn("OTLP trace export failed",
				slog.String("component", "observability"),
				slog.Int("spanCount", len(spans)),
			)
		}
		return
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		t.exportFailures.Add(1)
		if t.logger != nil {
			t.logger.Warn("OTLP collector rejected trace batch",
				slog.String("component", "observability"),
				slog.Int("status", resp.StatusCode),
				slog.Int("spanCount", len(spans)),
			)
		}
		return
	}

	t.exportedSpans.Add(uint64(len(spans)))
}

func (t *Tracer) resourceAttributes() []otlpKeyValue {
	attrs := []otlpKeyValue{
		{
			Key:   "service.name",
			Value: otlpAnyValue{StringValue: &t.serviceName},
		},
	}
	if t.environment != "" {
		env := t.environment
		attrs = append(attrs, otlpKeyValue{
			Key:   "deployment.environment",
			Value: otlpAnyValue{StringValue: &env},
		})
	}
	return attrs
}

func sanitizeString(v string, maxLen int) string {
	trimmed := strings.TrimSpace(v)
	if trimmed == "" {
		return ""
	}
	trimmed = strings.NewReplacer("\r", " ", "\n", " ").Replace(trimmed)
	if len(trimmed) > maxLen {
		return trimmed[:maxLen]
	}
	return trimmed
}

func sanitizeAttrValue(key string, val any) (any, bool) {
	switch v := val.(type) {
	case string:
		if key == "http.route" {
			return NormalizeRoutePattern(v), true
		}
		clean := sanitizeString(v, maxSpanAttrValueLen)
		if clean == "" {
			return nil, false
		}
		return clean, true
	case int:
		return int64(v), true
	case int32:
		return int64(v), true
	case int64:
		return v, true
	case bool:
		return v, true
	default:
		return nil, false
	}
}

func toOTLPKeyValue(key string, val any) (otlpKeyValue, bool) {
	switch v := val.(type) {
	case string:
		s := v
		return otlpKeyValue{Key: key, Value: otlpAnyValue{StringValue: &s}}, true
	case int64:
		s := strconv.FormatInt(v, 10)
		return otlpKeyValue{Key: key, Value: otlpAnyValue{IntValue: &s}}, true
	case bool:
		b := v
		return otlpKeyValue{Key: key, Value: otlpAnyValue{BoolValue: &b}}, true
	default:
		return otlpKeyValue{}, false
	}
}

// OTLP/HTTP JSON wire structures (opentelemetry-proto trace/v1).

type otlpExportTraceRequest struct {
	ResourceSpans []otlpResourceSpans `json:"resourceSpans"`
}

type otlpResourceSpans struct {
	Resource   otlpResource     `json:"resource"`
	ScopeSpans []otlpScopeSpans `json:"scopeSpans"`
}

type otlpResource struct {
	Attributes []otlpKeyValue `json:"attributes,omitempty"`
}

type otlpScopeSpans struct {
	Scope otlpInstrumentationScope `json:"scope"`
	Spans []otlpSpan               `json:"spans"`
}

type otlpInstrumentationScope struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}

type otlpSpan struct {
	TraceID           string         `json:"traceId"`
	SpanID            string         `json:"spanId"`
	ParentSpanID      string         `json:"parentSpanId,omitempty"`
	Name              string         `json:"name"`
	Kind              int            `json:"kind"`
	StartTimeUnixNano string         `json:"startTimeUnixNano"`
	EndTimeUnixNano   string         `json:"endTimeUnixNano"`
	Attributes        []otlpKeyValue `json:"attributes,omitempty"`
	Status            *otlpStatus    `json:"status,omitempty"`
}

type otlpStatus struct {
	Message string `json:"message,omitempty"`
	Code    int    `json:"code"`
}

type otlpKeyValue struct {
	Key   string       `json:"key"`
	Value otlpAnyValue `json:"value"`
}

type otlpAnyValue struct {
	StringValue *string `json:"stringValue,omitempty"`
	IntValue    *string `json:"intValue,omitempty"`
	BoolValue   *bool   `json:"boolValue,omitempty"`
}
