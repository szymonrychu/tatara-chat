package main

import (
	"context"
)

type pinger interface {
	PingContext(ctx context.Context) error
}

// readyzFunc returns a readiness check that pings the database.
func readyzFunc(db pinger) func(context.Context) error {
	return func(ctx context.Context) error {
		return db.PingContext(ctx)
	}
}
