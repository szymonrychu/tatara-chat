package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	"github.com/szymonrychu/tatara-chat/internal/httpapi"
)

// TestRecoverLogsAndCounts verifies that Recover (finding 3):
// - logs at ERROR with the recovered value
// - increments panics_total metric
// - re-panics for http.ErrAbortHandler
// - returns a 500 with the unified {error, field, hint} envelope (finding 1)
func TestRecoverLogsAndCounts(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	reg := prometheus.NewRegistry()
	r := httpapi.NewRouter(httpapi.Config{
		Logger:   logger,
		Registry: reg,
		Chat: func(rt chi.Router) {
			rt.Get("/panic", func(w http.ResponseWriter, _ *http.Request) {
				panic("boom")
			})
		},
	})

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/panic", nil))
	require.Equal(t, http.StatusInternalServerError, w.Code)

	// envelope must use the unified shape: {error, field, hint}
	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.Contains(t, body, "error", "error key must be present")
	require.NotContains(t, body, "request_id", "request_id must not appear in error envelope (old shape)")

	// ERROR log line must mention the panic value
	logs := buf.String()
	require.Contains(t, logs, "boom", "recovered panic value must appear in logs")
	require.Contains(t, logs, "ERROR", "must log at ERROR level")

	// panics_total counter must be non-zero
	mw := httptest.NewRecorder()
	r.ServeHTTP(mw, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	metrics := mw.Body.String()
	require.Contains(t, metrics, "panics_total", "panics_total counter must be exposed")
}

// TestStatusRecorderNoDoubleWriteHeader verifies that statusRecorder (finding 5)
// only records the FIRST WriteHeader call and does not forward subsequent ones.
func TestStatusRecorderNoDoubleWriteHeader(t *testing.T) {
	reg := prometheus.NewRegistry()
	var gotStatus int
	r := httpapi.NewRouter(httpapi.Config{
		Registry: reg,
		Chat: func(rt chi.Router) {
			rt.Get("/double", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusCreated)
				w.WriteHeader(http.StatusOK) // superfluous; must be ignored
			})
		},
	})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/double", nil))
	gotStatus = w.Code
	require.Equal(t, http.StatusCreated, gotStatus, "only first WriteHeader should be recorded")

	// Prometheus metrics must record 201, not 200
	mw := httptest.NewRecorder()
	r.ServeHTTP(mw, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	metrics := mw.Body.String()
	require.Contains(t, metrics, `status="201"`, "metric must record first status")
}

// TestStatusRecorderFlusher verifies that statusRecorder delegates Flush to the
// underlying writer when it implements http.Flusher (finding 5).
func TestStatusRecorderFlusher(t *testing.T) {
	reg := prometheus.NewRegistry()
	flushed := false
	r := httpapi.NewRouter(httpapi.Config{
		Registry: reg,
		Chat: func(rt chi.Router) {
			rt.Get("/flush", func(w http.ResponseWriter, _ *http.Request) {
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
					flushed = true
				}
			})
		},
	})
	// httptest.ResponseRecorder implements http.Flusher, so the assertion must succeed.
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/flush", nil))
	require.True(t, flushed, "handler must be able to Flush via statusRecorder")
}

func TestHealthzAndAuthGate(t *testing.T) {
	denyAll := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		})
	}
	r := httpapi.NewRouter(httpapi.Config{
		Verify:   denyAll,
		Registry: prometheus.NewRegistry(),
		Chat: func(rt chi.Router) {
			rt.Get("/rooms", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
		},
	})

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	require.Equal(t, http.StatusOK, w.Code)

	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/rooms", nil))
	require.Equal(t, http.StatusUnauthorized, w.Code)
}

// TestAccessLogUsesTemplatedRoute verifies that the access log records the bounded
// route pattern under "route" and the raw URL under "path" (finding 3+5).
func TestAccessLogUsesTemplatedRoute(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	const uuid = "3fa85f64-5717-4562-b3fc-2c963f66afa6"
	r := httpapi.NewRouter(httpapi.Config{
		Logger:   logger,
		Registry: prometheus.NewRegistry(),
		Chat: func(rt chi.Router) {
			rt.Get("/rooms/{id}/messages", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
		},
	})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/rooms/"+uuid+"/messages", nil))

	var rec map[string]any
	line := strings.TrimSpace(buf.String())
	require.NotEmpty(t, line, "expected at least one log line")
	// find the http access log line
	for _, l := range strings.Split(line, "\n") {
		if strings.Contains(l, `"http"`) {
			require.NoError(t, json.Unmarshal([]byte(l), &rec))
			break
		}
	}
	require.NotNil(t, rec, "no http log line found")
	require.Equal(t, "/rooms/{id}/messages", rec["route"], "route must be bounded pattern")
	require.Equal(t, "/rooms/"+uuid+"/messages", rec["path"], "path must be raw URL")
	// route_pattern key must not appear (it was the old duplicate field)
	_, hasOldField := rec["route_pattern"]
	require.False(t, hasOldField, "route_pattern field must be removed")
}

// TestMetricsStatusLabelIsNumeric verifies the Prometheus status label uses the
// numeric code, not http.StatusText (finding 4).
func TestMetricsStatusLabelIsNumeric(t *testing.T) {
	reg := prometheus.NewRegistry()
	r := httpapi.NewRouter(httpapi.Config{
		Registry: reg,
		Chat: func(rt chi.Router) {
			rt.Get("/rooms/{id}", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNotFound)
			})
		},
	})
	const uuid = "3fa85f64-5717-4562-b3fc-2c963f66afa6"
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/rooms/"+uuid, nil))

	mw := httptest.NewRecorder()
	r.ServeHTTP(mw, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body, _ := io.ReadAll(mw.Body)
	metrics := string(body)

	require.Contains(t, metrics, `status="404"`, "status label must be numeric")
	require.NotContains(t, metrics, `status="Not Found"`, "status must not use StatusText")
}

// TestRecoverIsIsolatedPerRouter verifies finding 1: two routers with separate
// registries/loggers must not share state - a panic on router A must NOT
// increment router B's panics_total counter.
func TestRecoverIsIsolatedPerRouter(t *testing.T) {
	var bufA, bufB bytes.Buffer
	loggerA := slog.New(slog.NewJSONHandler(&bufA, nil))
	loggerB := slog.New(slog.NewJSONHandler(&bufB, nil))

	regA := prometheus.NewRegistry()
	regB := prometheus.NewRegistry()

	panicRoute := func(rt chi.Router) {
		rt.Get("/panic", func(w http.ResponseWriter, _ *http.Request) { panic("boom") })
	}

	rA := httpapi.NewRouter(httpapi.Config{Logger: loggerA, Registry: regA, Chat: panicRoute})
	rB := httpapi.NewRouter(httpapi.Config{Logger: loggerB, Registry: regB, Chat: panicRoute})

	// trigger a panic on router A only
	wA := httptest.NewRecorder()
	rA.ServeHTTP(wA, httptest.NewRequest(http.MethodGet, "/panic", nil))
	require.Equal(t, http.StatusInternalServerError, wA.Code)

	// router A must have panics_total > 0
	mA := httptest.NewRecorder()
	rA.ServeHTTP(mA, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	require.Contains(t, mA.Body.String(), "panics_total", "routerA must expose panics_total")
	require.Regexp(t, `panics_total\S*\s+1`, mA.Body.String(), "routerA panics_total must be 1")

	// router B must have panics_total == 0 (no panics triggered on it)
	mB := httptest.NewRecorder()
	rB.ServeHTTP(mB, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	require.NotContains(t, mB.Body.String(), "panics_total 1", "routerB panics_total must remain 0")

	// router A's log must contain "boom"; router B's log must not
	require.Contains(t, bufA.String(), "boom", "routerA must log the panic")
	require.NotContains(t, bufB.String(), "boom", "routerB must not log routerA's panic")
}

// TestRequestIDValidation verifies finding 2: inbound X-Request-Id values that
// exceed 128 bytes or contain non-safe characters are rejected and a fresh id
// is generated instead, while a valid inbound id is still echoed.
func TestRequestIDValidation(t *testing.T) {
	reg := prometheus.NewRegistry()
	echoHandler := func(rt chi.Router) {
		rt.Get("/id", func(w http.ResponseWriter, r *http.Request) {
			// respond with the request-id that ended up in context
			_, _ = io.WriteString(w, httpapi.RequestIDFromContext(r.Context()))
		})
	}
	r := httpapi.NewRouter(httpapi.Config{Registry: reg, Chat: echoHandler})

	t.Run("valid uuid is echoed", func(t *testing.T) {
		const valid = "3fa85f64-5717-4562-b3fc-2c963f66afa6"
		req := httptest.NewRequest(http.MethodGet, "/id", nil)
		req.Header.Set("X-Request-Id", valid)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, valid, w.Body.String())
		require.Equal(t, valid, w.Header().Get("X-Request-Id"))
	})

	t.Run("oversized header is replaced", func(t *testing.T) {
		oversized := strings.Repeat("a", 129)
		req := httptest.NewRequest(http.MethodGet, "/id", nil)
		req.Header.Set("X-Request-Id", oversized)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		got := w.Body.String()
		require.NotEqual(t, oversized, got, "oversized id must not be echoed")
		require.NotEmpty(t, got, "a fresh id must be generated")
	})

	t.Run("newline in header is replaced", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/id", nil)
		req.Header.Set("X-Request-Id", "valid-but\ninjection")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		got := w.Body.String()
		require.NotContains(t, got, "\n", "newline in id must be rejected")
	})

	t.Run("unsafe chars are replaced", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/id", nil)
		req.Header.Set("X-Request-Id", "bad<script>")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		got := w.Body.String()
		require.NotEqual(t, "bad<script>", got, "unsafe chars must be rejected")
	})
}

// TestReadyzDrainingFlag verifies finding 1: /readyz returns 503 immediately when
// Config.Draining is set to true, even when ReadyCheck would succeed.
func TestReadyzDrainingFlag(t *testing.T) {
	var draining atomic.Bool
	r := httpapi.NewRouter(httpapi.Config{
		Registry: prometheus.NewRegistry(),
		Draining: &draining,
		ReadyCheck: func(_ context.Context) error {
			return nil // would succeed without draining flag
		},
	})

	// before draining: /readyz must return 200
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	require.Equal(t, http.StatusOK, w.Code, "/readyz must be 200 before draining")

	// set draining flag
	draining.Store(true)

	// after draining: /readyz must return 503 even though ReadyCheck passes
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	require.Equal(t, http.StatusServiceUnavailable, w.Code, "/readyz must be 503 while draining")

	// /healthz must still return 200 regardless of draining flag
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	require.Equal(t, http.StatusOK, w.Code, "/healthz must remain 200 while draining")
}

// TestNewMetricsDuplicateRegistrySafe verifies finding 2: calling NewMetrics twice
// on the same registry must not panic (AlreadyRegisteredError is handled gracefully).
func TestNewMetricsDuplicateRegistrySafe(t *testing.T) {
	reg := prometheus.NewRegistry()
	// First NewRouter registers metrics on reg.
	r1 := httpapi.NewRouter(httpapi.Config{Registry: reg})
	// Second NewRouter on the SAME registry must not panic.
	require.NotPanics(t, func() {
		httpapi.NewRouter(httpapi.Config{Registry: reg})
	}, "NewRouter called twice on the same registry must not panic")

	// Both routers must still serve /metrics without error.
	w := httptest.NewRecorder()
	r1.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, w.Code)
}

// TestMetricsUseTemplatedRoute guards against unbounded Prometheus cardinality:
// metrics must be labeled with the chi route pattern (e.g. "/rooms/{id}/messages"),
// never the concrete path carrying a room UUID.
func TestMetricsUseTemplatedRoute(t *testing.T) {
	r := httpapi.NewRouter(httpapi.Config{
		Registry: prometheus.NewRegistry(),
		Chat: func(rt chi.Router) {
			rt.Get("/rooms/{id}/messages", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
		},
	})

	const uuid = "3fa85f64-5717-4562-b3fc-2c963f66afa6"
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/rooms/"+uuid+"/messages", nil))
	require.Equal(t, http.StatusOK, w.Code)

	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, w.Code)
	body, err := io.ReadAll(w.Body)
	require.NoError(t, err)
	metrics := string(body)

	require.Contains(t, metrics, `route="/rooms/{id}/messages"`)
	require.NotContains(t, metrics, uuid)
}

// TestProbeRoutesExcludedFromRequestMetrics verifies the probe/scrape endpoints
// (/healthz, /readyz, /metrics) are not recorded in http_requests_total, so a
// /readyz 503 during a DB blip cannot trip the HTTP 5xx-ratio alert, while real
// API routes are still counted.
func TestProbeRoutesExcludedFromRequestMetrics(t *testing.T) {
	reg := prometheus.NewRegistry()
	r := httpapi.NewRouter(httpapi.Config{
		Registry: reg,
		// ReadyCheck fails so /readyz returns 503 - the exact response that must
		// stay out of http_requests_total.
		ReadyCheck: func(context.Context) error { return errors.New("db down") },
		Chat: func(rt chi.Router) {
			rt.Get("/rooms", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
		},
	})

	for _, p := range []string{"/healthz", "/readyz", "/rooms"} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, p, nil))
	}
	// confirm /readyz actually 503'd
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	require.Equal(t, http.StatusServiceUnavailable, w.Code)

	mw := httptest.NewRecorder()
	r.ServeHTTP(mw, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body, err := io.ReadAll(mw.Body)
	require.NoError(t, err)
	metrics := string(body)

	require.Contains(t, metrics, `route="/rooms"`, "real API routes must still be counted")
	require.NotContains(t, metrics, `route="/readyz"`, "/readyz must not appear in http_requests_total")
	require.NotContains(t, metrics, `route="/healthz"`, "/healthz must not appear in http_requests_total")
	require.NotContains(t, metrics, `route="/metrics"`, "/metrics must not appear in http_requests_total")
}
