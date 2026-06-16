package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

type pinger interface {
	PingContext(ctx context.Context) error
}

const readyzTimeout = 3 * time.Second

// readyzFunc returns a readiness check that pings the database with a bounded timeout.
// It increments readyz_failures_total on each failed ping so readiness flaps are
// alertable from Prometheus (hard rule 13).
func readyzFunc(db pinger, log *slog.Logger, reg prometheus.Registerer) func(context.Context) error {
	failures := prometheus.NewCounter(prometheus.CounterOpts{
		Name: "readyz_failures_total",
		Help: "Count of failed readiness probe DB pings.",
	})
	reg.MustRegister(failures)
	return func(ctx context.Context) error {
		tctx, cancel := context.WithTimeout(ctx, readyzTimeout)
		defer cancel()
		if err := db.PingContext(tctx); err != nil {
			failures.Inc()
			log.Warn("readyz db ping failed", "error", err)
			return err
		}
		return nil
	}
}
