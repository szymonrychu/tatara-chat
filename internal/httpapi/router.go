package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"sync/atomic"

	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Config holds the router dependencies.
type Config struct {
	Chat       func(chi.Router)                // chat.Handler.Routes
	Verify     func(http.Handler) http.Handler // auth middleware; nil disables auth (tests only)
	Logger     *slog.Logger
	Registry   *prometheus.Registry
	ReadyCheck func(context.Context) error
	// Draining, when set to true, causes /readyz to return 503 immediately so
	// the load balancer steers traffic away before the drain completes. The
	// caller should set it to true at the very start of graceful shutdown.
	// NewRouter allocates a new atomic.Bool if nil.
	Draining *atomic.Bool
}

// NewRouter builds the chi router. Middleware order: request-id -> recover ->
// access-log -> http-metrics -> (auth on API routes). /healthz, /readyz, and
// /metrics are excluded from auth.
func NewRouter(cfg Config) *chi.Mux {
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Registry == nil {
		cfg.Registry = prometheus.NewRegistry()
	}
	if cfg.Draining == nil {
		cfg.Draining = &atomic.Bool{}
	}
	metrics := NewMetrics(cfg.Registry)

	r := chi.NewRouter()
	r.Use(RequestID)
	r.Use(NewRecover(cfg.Logger, metrics.panicsTotal))
	r.Use(AccessLog(cfg.Logger))
	r.Use(metrics.Middleware)

	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	r.Get("/readyz", func(w http.ResponseWriter, req *http.Request) {
		if cfg.Draining.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if cfg.ReadyCheck != nil {
			if err := cfg.ReadyCheck(req.Context()); err != nil {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
		}
		w.WriteHeader(http.StatusOK)
	})
	r.Handle("/metrics", promhttp.HandlerFor(cfg.Registry, promhttp.HandlerOpts{}))

	r.Group(func(r chi.Router) {
		if cfg.Verify != nil {
			r.Use(cfg.Verify)
		}
		if cfg.Chat != nil {
			cfg.Chat(r)
		}
	})
	return r
}
