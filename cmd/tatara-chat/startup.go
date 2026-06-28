package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/szymonrychu/tatara-chat/internal/chat"
)

// Startup DB bring-up tuning. A transient Postgres outage (cnpg failover,
// rolling restart, or simply chat starting before Postgres) must not crash-loop
// the pod, so the first connect + migrate is retried with capped exponential
// backoff up to a bounded budget (cfg.DBConnectTimeout) rather than exiting on
// the first failure.
const (
	startupInitialBackoff = 1 * time.Second
	startupMaxBackoff     = 30 * time.Second
	startupPingTimeout    = 5 * time.Second
)

// errStartupPending is returned by the readiness check while the startup DB
// bring-up is still running, so /readyz reports NotReady (503) and the pod is
// held out of Service endpoints instead of crash-looping.
var errStartupPending = errors.New("db startup in progress")

// gatedReadyz wraps the DB ping check so /readyz reports NotReady until the
// startup bring-up (connect + migrate) has completed, then defers to ping. This
// stops the pod passing readiness before the schema exists, and keeps runtime DB
// blips on the existing ping path (readiness flaps, container is not restarted).
func gatedReadyz(ready *atomic.Bool, ping func(context.Context) error) func(context.Context) error {
	return func(ctx context.Context) error {
		if !ready.Load() {
			return errStartupPending
		}
		return ping(ctx)
	}
}

// connectAndMigrate makes the first real connection (sql.Open is lazy) with a
// bounded ping, then applies the idempotent migrations. Both honor ctx.
func connectAndMigrate(ctx context.Context, db *sql.DB) error {
	pctx, cancel := context.WithTimeout(ctx, startupPingTimeout)
	defer cancel()
	if err := db.PingContext(pctx); err != nil {
		return fmt.Errorf("ping: %w", err)
	}
	if err := chat.Migrate(ctx, db); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	return nil
}

// dbStartup retries connect with capped exponential backoff until the database
// is reachable and migrated, holding the pod NotReady (not crash-looping)
// meanwhile.
type dbStartup struct {
	budget   time.Duration
	initial  time.Duration
	max      time.Duration
	connect  func(context.Context) error
	log      *slog.Logger
	ready    *atomic.Bool
	failures prometheus.Counter
}

// run retries s.connect with capped exponential backoff until it succeeds (then
// flips ready=true so /readyz starts returning 200 and returns nil) or the
// budget is exhausted (returns the last error so the process exits non-zero and
// a genuine outage still surfaces). It honors ctx: a shutdown signal during
// startup returns ctx.Err() promptly instead of retrying for the full budget.
func (s dbStartup) run(ctx context.Context) error {
	bctx, cancel := context.WithTimeout(ctx, s.budget)
	defer cancel()

	backoff := s.initial
	for attempt := 1; ; attempt++ {
		err := s.connect(bctx)
		if err == nil {
			s.ready.Store(true)
			s.log.Info("db: connect+migrate succeeded, serving readiness", "attempt", attempt)
			return nil
		}
		if s.failures != nil {
			s.failures.Inc()
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if bctx.Err() != nil {
			return fmt.Errorf("db: not ready after %s and %d attempt(s): %w", s.budget, attempt, err)
		}
		s.log.Warn("db: connect+migrate failed, retrying", "attempt", attempt, "retry_in", backoff.String(), "error", err)
		select {
		case <-bctx.Done():
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("db: not ready after %s and %d attempt(s): %w", s.budget, attempt, err)
		case <-time.After(backoff):
		}
		backoff *= 2
		if backoff > s.max {
			backoff = s.max
		}
	}
}
