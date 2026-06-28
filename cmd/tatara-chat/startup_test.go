package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(io.Discard, nil))
}

// TestGatedReadyzPendingUntilReady verifies /readyz reports NotReady (and never
// touches the DB) until the startup bring-up flips ready, then defers to ping.
func TestGatedReadyzPendingUntilReady(t *testing.T) {
	var ready atomic.Bool
	var pingRet error
	pingCalls := 0
	ping := func(context.Context) error { pingCalls++; return pingRet }
	fn := gatedReadyz(&ready, ping)

	require.ErrorIs(t, fn(context.Background()), errStartupPending)
	require.Zero(t, pingCalls, "ping must not run until startup completes")

	ready.Store(true)
	require.NoError(t, fn(context.Background()))

	pingRet = errors.New("db gone")
	require.ErrorIs(t, fn(context.Background()), pingRet, "after startup, readyz must defer to the ping result")
	require.Equal(t, 2, pingCalls)
}

// TestDBStartupSucceedsAfterRetries verifies a transient outage (connect fails a
// few times then succeeds) does not crash-loop: run retries, flips ready, counts
// each failed attempt, and returns nil.
func TestDBStartupSucceedsAfterRetries(t *testing.T) {
	var ready atomic.Bool
	failures := prometheus.NewCounter(prometheus.CounterOpts{Name: "test_db_startup_failures_total"})

	attempts := 0
	connect := func(context.Context) error {
		attempts++
		if attempts < 3 {
			return errors.New("connection refused")
		}
		return nil
	}
	s := dbStartup{
		budget:   5 * time.Second,
		initial:  time.Millisecond,
		max:      5 * time.Millisecond,
		connect:  connect,
		log:      testLogger(),
		ready:    &ready,
		failures: failures,
	}

	require.NoError(t, s.run(context.Background()))
	assert.True(t, ready.Load(), "ready must be set after a successful connect")
	assert.Equal(t, 3, attempts)
	assert.Equal(t, float64(2), testutil.ToFloat64(failures), "two failed attempts must be counted")
}

// TestDBStartupBudgetExhausted verifies that a sustained outage eventually gives
// up after the budget so a genuine outage still surfaces (process exits), and
// the last connect error is wrapped for diagnosis.
func TestDBStartupBudgetExhausted(t *testing.T) {
	var ready atomic.Bool
	sentinel := errors.New("connection refused")
	connect := func(context.Context) error { return sentinel }
	s := dbStartup{
		budget:  30 * time.Millisecond,
		initial: time.Millisecond,
		max:     5 * time.Millisecond,
		connect: connect,
		log:     testLogger(),
		ready:   &ready,
	}

	err := s.run(context.Background())
	require.Error(t, err)
	require.ErrorIs(t, err, sentinel, "the budget-exhausted error must wrap the last connect failure")
	assert.False(t, ready.Load(), "ready must stay false when the DB never comes back")
}

// TestDBStartupContextCancel verifies a shutdown signal during startup returns
// ctx.Err() promptly rather than retrying for the full budget.
func TestDBStartupContextCancel(t *testing.T) {
	var ready atomic.Bool
	connect := func(context.Context) error { return errors.New("connection refused") }
	s := dbStartup{
		budget:  10 * time.Second, // large: cancel, not budget, must end the loop
		initial: 100 * time.Millisecond,
		max:     time.Second,
		connect: connect,
		log:     testLogger(),
		ready:   &ready,
	}

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()

	start := time.Now()
	err := s.run(ctx)
	require.ErrorIs(t, err, context.Canceled)
	assert.Less(t, time.Since(start), 2*time.Second, "cancel must end the loop well before the budget")
	assert.False(t, ready.Load())
}
