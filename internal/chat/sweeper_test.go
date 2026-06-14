package chat_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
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

func TestSweeperTicks(t *testing.T) {
	f := &fakeSweepStore{}
	sw := chat.NewSweeper(f, 24*time.Hour, 0, 0, 20*time.Millisecond, nil, chat.NewMetrics(prometheus.NewRegistry()))
	ctx, cancel := context.WithCancel(context.Background())
	sw.Start(ctx)
	require.Eventually(t, func() bool { return f.calls.Load() >= 2 }, time.Second, 5*time.Millisecond)
	cancel()
	sw.Wait()
}

// errSweepStore fails ArchiveExpired so the sweeper's error path is exercised.
type errSweepStore struct{ done chan struct{} }

func (s *errSweepStore) ArchiveExpired(context.Context, time.Duration, time.Duration) (int, error) {
	select {
	case <-s.done:
	default:
		close(s.done)
	}
	return 0, context.DeadlineExceeded
}
func (s *errSweepStore) PurgeArchived(context.Context, time.Duration) (int, error) { return 0, nil }
func (s *errSweepStore) CountActiveRooms(context.Context) (int, error)             { return 0, nil }

func TestSweeperCountsArchiveErrors(t *testing.T) {
	s := &errSweepStore{done: make(chan struct{})}
	m := chat.NewMetrics(prometheus.NewRegistry())
	sw := chat.NewSweeper(s, 24*time.Hour, 0, 0, time.Hour, nil, m)
	ctx, cancel := context.WithCancel(context.Background())
	sw.Start(ctx)
	<-s.done
	cancel()
	sw.Wait()
	require.Equal(t, 1.0, counterVal(t, m.Errors.WithLabelValues(chat.OpSweepArchive)))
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
