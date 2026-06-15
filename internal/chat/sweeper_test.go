package chat_test

import (
	"context"
	"errors"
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
