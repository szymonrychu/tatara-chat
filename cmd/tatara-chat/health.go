package main

import (
	"context"
	"log/slog"
	"time"
)

type pinger interface {
	PingContext(ctx context.Context) error
}

const readyzTimeout = 3 * time.Second

// readyzFunc returns a readiness check that pings the database with a bounded timeout.
func readyzFunc(db pinger, log *slog.Logger) func(context.Context) error {
	return func(ctx context.Context) error {
		tctx, cancel := context.WithTimeout(ctx, readyzTimeout)
		defer cancel()
		if err := db.PingContext(tctx); err != nil {
			log.Warn("readyz db ping failed", "error", err)
			return err
		}
		return nil
	}
}
