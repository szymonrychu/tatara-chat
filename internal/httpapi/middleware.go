package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"runtime/debug"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/szymonrychu/tatara-chat/internal/auth"
)

// routePattern returns the chi-matched templated route (e.g. "/rooms/{id}/messages")
// for the request, or "unmatched" when no route matched. Using the templated
// pattern instead of the concrete path keeps metric label cardinality bounded.
func routePattern(r *http.Request) string {
	if rctx := chi.RouteContext(r.Context()); rctx != nil {
		if p := rctx.RoutePattern(); p != "" {
			return p
		}
	}
	return "unmatched"
}

type ctxKey int

const requestIDKey ctxKey = 0

// RequestIDFromContext retrieves the request ID from the context.
func RequestIDFromContext(ctx context.Context) string {
	v, _ := ctx.Value(requestIDKey).(string)
	return v
}

// requestIDSafe matches hex digits, alphanumerics, and hyphens - safe for headers and logs.
var requestIDSafe = regexp.MustCompile(`^[a-zA-Z0-9\-]+$`)

// RequestID is a middleware that assigns a unique request ID to each request.
// If the incoming request carries an X-Request-Id header, that value is used,
// provided it is at most 128 bytes and contains only safe characters
// (alphanumeric and hyphens). Invalid values are replaced with a generated id.
func RequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Request-Id")
		if id == "" || len(id) > 128 || !requestIDSafe.MatchString(id) {
			var b [8]byte
			_, _ = rand.Read(b[:])
			id = hex.EncodeToString(b[:])
		}
		w.Header().Set("X-Request-Id", id)
		ctx := context.WithValue(r.Context(), requestIDKey, id)
		ctx = auth.WithRequestID(ctx, id)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (s *statusRecorder) WriteHeader(c int) {
	if s.wroteHeader {
		return
	}
	s.wroteHeader = true
	s.status = c
	s.ResponseWriter.WriteHeader(c)
}

// Flush delegates to the underlying writer when it implements http.Flusher.
func (s *statusRecorder) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// NewRecover returns a middleware that catches panics, logs the recovered value
// and stack at ERROR using the provided logger, increments the panicsTotal
// counter, and returns a 500. http.ErrAbortHandler is re-panicked so the
// server's own handling is preserved. Capturing logger and counter per-router
// avoids shared mutable package-level state across multiple router instances.
func NewRecover(logger *slog.Logger, panicsTotal *prometheus.CounterVec) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				rec := recover()
				if rec == nil {
					return
				}
				if rec == http.ErrAbortHandler {
					panic(rec)
				}
				logger.ErrorContext(r.Context(), "panic recovered",
					"request_id", RequestIDFromContext(r.Context()),
					"panic", rec,
					"stack", string(debug.Stack()),
				)
				if panicsTotal != nil {
					panicsTotal.WithLabelValues().Inc()
				}
				WriteError(w, http.StatusInternalServerError, "internal error")
			}()
			next.ServeHTTP(w, r)
		})
	}
}

// AccessLog returns a middleware that logs each request using the given slog.Logger.
// "route" is the bounded chi route pattern; "path" is the raw URL path. If auth
// claims are present in the context (i.e. the request passed through the auth
// middleware) the user subject is included as "user".
func AccessLog(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			rec := &statusRecorder{ResponseWriter: w, status: 200}
			next.ServeHTTP(rec, r)
			user := ""
			if claims, ok := auth.ClaimsFromContext(r.Context()); ok {
				user = claims.Subject
			}
			logger.Info("http",
				"request_id", RequestIDFromContext(r.Context()),
				"user", user,
				"route", routePattern(r),
				"path", r.URL.Path,
				"method", r.Method,
				"status", rec.status,
				"duration_ms", time.Since(start).Milliseconds(),
			)
		})
	}
}

// Metrics tracks HTTP request counts, durations, in-flight counts, and panics via Prometheus.
type Metrics struct {
	reqTotal    *prometheus.CounterVec
	reqDur      *prometheus.HistogramVec
	inFlight    prometheus.Gauge
	panicsTotal *prometheus.CounterVec
}

// mustOrExisting registers c with reg. If reg already holds a collector with
// the same descriptor(s) (AlreadyRegisteredError), the previously registered
// collector is returned so callers share the existing one rather than panicking.
func mustOrExisting[C prometheus.Collector](reg prometheus.Registerer, c C) C {
	if err := reg.Register(c); err != nil {
		var are prometheus.AlreadyRegisteredError
		if errors.As(err, &are) {
			if existing, ok := are.ExistingCollector.(C); ok {
				return existing
			}
		}
		panic(err)
	}
	return c
}

// NewMetrics creates and registers HTTP metrics with the given Prometheus registerer.
// If a collector with the same name was already registered on reg (e.g. a second
// router sharing the same registry), the existing collector is reused instead of
// panicking.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{}
	m.reqTotal = mustOrExisting(reg, prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "http_requests_total",
		Help: "Count of HTTP requests by route, method, status.",
	}, []string{"route", "method", "status"}))
	m.reqDur = mustOrExisting(reg, prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "http_request_duration_seconds",
		Help:    "HTTP request duration.",
		Buckets: prometheus.DefBuckets,
	}, []string{"route"}))
	m.inFlight = mustOrExisting(reg, prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "http_in_flight",
		Help: "In-flight HTTP requests.",
	}))
	m.panicsTotal = mustOrExisting(reg, prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "panics_total",
		Help: "Count of panics recovered by the Recover middleware.",
	}, []string{}))
	return m
}

// Middleware returns an http.Handler middleware that records request metrics.
func (m *Metrics) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.inFlight.Inc()
		defer m.inFlight.Dec()
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: 200}
		next.ServeHTTP(rec, r)
		route := routePattern(r)
		m.reqTotal.WithLabelValues(route, r.Method, strconv.Itoa(rec.status)).Inc()
		m.reqDur.WithLabelValues(route).Observe(time.Since(start).Seconds())
	})
}
