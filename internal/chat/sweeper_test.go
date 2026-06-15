package chat_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"

	"github.com/szymonrychu/tatara-chat/internal/chat"
)

type fakeSweepStore struct{ calls atomic.Int32 }

func (f *fakeSweepStore) ArchiveExpired(_ context.Context, _, _ time.Duration) (int, error) {
	f.calls.Add(1)
	return 1, nil
}

func (f *fakeSweepStore) PurgeArchived(_ context.Context, _ time.Duration) (int, error) {
	return 0, nil
}

func (f *fakeSweepStore) CountActiveRooms(_ context.Context) (int, error) { return 3, nil }

// failSweepStore fails ArchiveExpired on every sweep.
type failSweepStore struct{ calls atomic.Int32 }

func (f *failSweepStore) ArchiveExpired(_ context.Context, _, _ time.Duration) (int, error) {
	f.calls.Add(1)
	return 0, errors.New("boom")
}
func (f *failSweepStore) PurgeArchived(_ context.Context, _ time.Duration) (int, error) {
	return 0, nil
}
func (f *failSweepStore) CountActiveRooms(_ context.Context) (int, error) { return 0, nil }

func TestSweeperTicks(t *testing.T) {
	f := &fakeSweepStore{}
	sw := chat.NewSweeper(f, 24*time.Hour, 0, 0, 20*time.Millisecond, nil, chat.NewMetrics(prometheus.NewRegistry()))
	ctx, cancel := context.WithCancel(context.Background())
	sw.Start(ctx)
	require.Eventually(t, func() bool { return f.calls.Load() >= 2 }, time.Second, 5*time.Millisecond)
	cancel()
	sw.Wait()
}

// TestSweeperCountsRuns asserts each executed sweep increments the run counter.
func TestSweeperCountsRuns(t *testing.T) {
	f := &fakeSweepStore{}
	m := chat.NewMetrics(prometheus.NewRegistry())
	sw := chat.NewSweeper(f, 24*time.Hour, 0, 0, 20*time.Millisecond, nil, m)
	ctx, cancel := context.WithCancel(context.Background())
	sw.Start(ctx)
	require.Eventually(t, func() bool { return testutil.ToFloat64(m.SweeperRuns) >= 2 }, time.Second, 5*time.Millisecond)
	cancel()
	sw.Wait()
}

// TestSweeperCountsArchiveErrors asserts an ArchiveExpired failure increments
// chat_sweeper_errors_total{phase="archive"} instead of staying invisible.
func TestSweeperCountsArchiveErrors(t *testing.T) {
	f := &failSweepStore{}
	m := chat.NewMetrics(prometheus.NewRegistry())
	sw := chat.NewSweeper(f, 24*time.Hour, 0, 0, 20*time.Millisecond, nil, m)
	ctx, cancel := context.WithCancel(context.Background())
	sw.Start(ctx)
	require.Eventually(t, func() bool {
		return testutil.ToFloat64(m.SweeperErrors.WithLabelValues("archive")) >= 1
	}, time.Second, 5*time.Millisecond)
	cancel()
	sw.Wait()
}

// ctxCancelSweepStore has ArchiveExpired succeed but PurgeArchived and
// CountActiveRooms return ctx.Err() to simulate a mid-sweep cancellation.
type ctxCancelSweepStore struct {
	purgeCalls atomic.Int32
	countCalls atomic.Int32
}

func (f *ctxCancelSweepStore) ArchiveExpired(_ context.Context, _, _ time.Duration) (int, error) {
	return 0, nil
}
func (f *ctxCancelSweepStore) PurgeArchived(_ context.Context, _ time.Duration) (int, error) {
	f.purgeCalls.Add(1)
	return 0, context.Canceled
}
func (f *ctxCancelSweepStore) CountActiveRooms(_ context.Context) (int, error) {
	f.countCalls.Add(1)
	return 0, context.Canceled
}

// TestSweeperSuppressesCancelOnPurgeAndCount verifies that a context.Canceled
// error from PurgeArchived or CountActiveRooms does NOT emit a WARN log (it
// would be spurious shutdown noise). Finding 10.
func TestSweeperSuppressesCancelOnPurgeAndCount(t *testing.T) {
	f := &ctxCancelSweepStore{}
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	m := chat.NewMetrics(prometheus.NewRegistry())
	sw := chat.NewSweeper(f, 24*time.Hour, 0, time.Hour, 20*time.Millisecond, logger, m)
	ctx, cancel := context.WithCancel(context.Background())
	sw.Start(ctx)
	// Wait for at least one sweep to happen so PurgeArchived is called.
	require.Eventually(t, func() bool { return f.purgeCalls.Load() >= 1 }, time.Second, 5*time.Millisecond)
	cancel()
	sw.Wait()

	// No WARN log lines should have been written for the ctx cancel errors.
	require.Empty(t, buf.String(), "unexpected WARN log for context cancellation in sweeper: %s", buf.String())
}

// TestSweeperSweepsImmediately guards against the regression where the first
// sweep only ran one full interval after Start. With a 1h interval the ticker
// never fires within the assertion window, so a passing assertion proves the
// initial sweep happened at t=0.
func TestSweeperSweepsImmediately(t *testing.T) {
	f := &fakeSweepStore{}
	sw := chat.NewSweeper(f, 24*time.Hour, 0, 0, time.Hour, nil, chat.NewMetrics(prometheus.NewRegistry()))
	ctx, cancel := context.WithCancel(context.Background())
	sw.Start(ctx)
	require.Eventually(t, func() bool { return f.calls.Load() >= 1 }, time.Second, 5*time.Millisecond)
	cancel()
	sw.Wait()
}
