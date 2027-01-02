package observability

import (
	"bufio"
	"errors"
	"log/slog"
	"math"
	"net"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/jusso-dev/BlakPath/backend/internal/middleware"
)

const prometheusContentType = "text/plain; version=0.0.4; charset=utf-8"

type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (sr *statusRecorder) WriteHeader(code int) {
	if sr.wroteHeader {
		return
	}
	sr.status = code
	sr.wroteHeader = true
	sr.ResponseWriter.WriteHeader(code)
}

func (sr *statusRecorder) Write(p []byte) (int, error) {
	if !sr.wroteHeader {
		sr.WriteHeader(http.StatusOK)
	}
	return sr.ResponseWriter.Write(p)
}

func (sr *statusRecorder) Flush() {
	if f, ok := sr.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (sr *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := sr.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("observability: response writer does not support hijacking")
	}
	return h.Hijack()
}

func (sr *statusRecorder) Unwrap() http.ResponseWriter {
	return sr.ResponseWriter
}

func routePatternFromRequest(r *http.Request) string {
	if r == nil {
		return UnmatchedRoute
	}
	rctx := chi.RouteContext(r.Context())
	if rctx == nil {
		return UnmatchedRoute
	}
	return NormalizeRoutePattern(rctx.RoutePattern())
}

// HTTPMiddleware records route-level HTTP RED metrics on reg and emits a
// structured, PII-free request completion log on logger (method, chi route
// pattern, status, durationMs, requestId — never query strings, raw URLs,
// tokens, emails, or request bodies).
func HTTPMiddleware(reg *Registry, logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			rec := &statusRecorder{
				ResponseWriter: w,
				status:         http.StatusOK,
			}

			next.ServeHTTP(rec, r)

			duration := time.Since(start)
			route := routePatternFromRequest(r)
			method := normalizeMethod(r.Method)
			status := rec.status

			if reg != nil {
				reg.RecordHTTP(method, route, status, duration)
			}

			if logger != nil {
				durationMs := math.Round(float64(duration)/float64(time.Millisecond)*100) / 100
				attrs := []any{
					slog.String("signal", "http_request"),
					slog.String("component", "web"),
					slog.String("method", method),
					slog.String("route", route),
					slog.Int("status", status),
					slog.String("statusClass", StatusClass(status)),
					slog.Float64("durationMs", durationMs),
					slog.String("requestId", middleware.GetRequestID(r.Context())),
				}
				if corrID := middleware.GetCorrelationID(r.Context()); corrID != "" {
					attrs = append(attrs, slog.String("correlationId", corrID))
				}
				switch {
				case status >= http.StatusInternalServerError:
					logger.Error("http request completed", attrs...)
				case status >= http.StatusBadRequest:
					logger.Warn("http request completed", attrs...)
				default:
					logger.Info("http request completed", attrs...)
				}
			}
		})
	}
}

// MetricsHandler serves internal Prometheus text exposition format metrics for
// GET /api/metrics with Cache-Control: no-store. Requests arriving through the
// public Cloudflare edge (cf-connecting-ip or cf-ray) are refused with 403
// Forbidden, matching /api/health.
func MetricsHandler(reg *Registry) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if middleware.ArrivedThroughEdge(r) {
			middleware.WriteJSON(w, http.StatusForbidden, map[string]string{"error": "Forbidden"})
			return
		}
		w.Header().Set("Content-Type", prometheusContentType)
		w.WriteHeader(http.StatusOK)
		_ = reg.WritePrometheus(w)
	}
}
