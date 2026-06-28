package main

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

type pinger interface {
	PingContext(ctx context.Context) error
}

const readyzTimeout = 3 * time.Second

// readyzTolerance is the number of consecutive failed runtime readiness pings
// tolerated before /readyz reports NotReady. With the kubelet readiness probe
// period of 10s, tolerating one failed ping gives a short grace window so a
// single transient DB blip (one that recovers within a probe cycle) does not
// flip the pod NotReady or emit a 503. A genuine outage still flips NotReady on
// the next probe, and the kubelet's own failureThreshold applies on top of this.
const readyzTolerance = 1

// readyzFunc returns a readiness check that pings the database with a bounded timeout.
// It increments readyz_failures_total on each failed ping and readyz_checks_total on
// every probe so current unready vs recovered state is derivable (hard rule 13).
func readyzFunc(db pinger, log *slog.Logger, reg prometheus.Registerer) func(context.Context) error {
	failures := prometheus.NewCounter(prometheus.CounterOpts{
		Name: "readyz_failures_total",
		Help: "Count of failed readiness probe DB pings.",
	})
	checks := prometheus.NewCounter(prometheus.CounterOpts{
		Name: "readyz_checks_total",
		Help: "Count of all readiness probe DB pings (success + failure).",
	})
	reg.MustRegister(failures, checks)
	return func(ctx context.Context) error {
		tctx, cancel := context.WithTimeout(ctx, readyzTimeout)
		defer cancel()
		checks.Inc()
		if err := db.PingContext(tctx); err != nil {
			failures.Inc()
			log.Warn("readyz db ping failed", "error", err)
			return err
		}
		return nil
	}
}

// tolerantReadyz wraps a readiness check so a short run of consecutive failures
// is tolerated (the probe still reports Ready) before /readyz flips to NotReady.
// This stops a single transient DB ping blip from emitting a 503 and flapping
// the pod NotReady. readyz_failures_total (in readyzFunc) keeps counting every
// failed ping; readyz_not_ready_total here counts only the episodes where the
// tolerance was exceeded and /readyz actually went NotReady (hard rule 13).
func tolerantReadyz(check func(context.Context) error, tolerate int, log *slog.Logger, reg prometheus.Registerer) func(context.Context) error {
	flips := prometheus.NewCounter(prometheus.CounterOpts{
		Name: "readyz_not_ready_total",
		Help: "Count of episodes where /readyz flipped to NotReady after consecutive ping failures exceeded the tolerance.",
	})
	reg.MustRegister(flips)
	var consecutive atomic.Int64
	return func(ctx context.Context) error {
		if err := check(ctx); err != nil {
			n := consecutive.Add(1)
			if int(n) <= tolerate {
				return nil // single transient blip tolerated; keep reporting Ready
			}
			if int(n) == tolerate+1 {
				flips.Inc()
				log.Warn("readyz NotReady: consecutive ping failures exceeded tolerance",
					"consecutive_failures", n, "tolerate", tolerate, "error", err)
			}
			return err
		}
		if consecutive.Swap(0) > int64(tolerate) {
			log.Info("readyz recovered: db ping succeeded, reporting Ready again")
		}
		return nil
	}
}
