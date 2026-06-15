package chat

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"
)

// sweepStore is the persistence surface the sweeper needs.
type sweepStore interface {
	ArchiveExpired(ctx context.Context, ttl, maxAge time.Duration) (int, error)
	PurgeArchived(ctx context.Context, retention time.Duration) (int, error)
	CountActiveRooms(ctx context.Context) (int, error)
}

// Sweeper periodically archives idle rooms (and rooms past maxAge, when set),
// then purges archived rooms older than retention to bound DB growth.
type Sweeper struct {
	store     sweepStore
	ttl       time.Duration
	maxAge    time.Duration
	retention time.Duration
	interval  time.Duration
	log       *slog.Logger
	metrics   *Metrics
	wg        sync.WaitGroup
}

// NewSweeper creates a Sweeper. maxAge <= 0 disables the absolute age cap;
// retention <= 0 disables purging archived rooms. A nil logger falls back to
// slog.Default.
func NewSweeper(s sweepStore, ttl, maxAge, retention, interval time.Duration, log *slog.Logger, m *Metrics) *Sweeper {
	if log == nil {
		log = slog.Default()
	}
	return &Sweeper{store: s, ttl: ttl, maxAge: maxAge, retention: retention, interval: interval, log: log, metrics: m}
}

// Start runs the sweep loop until ctx is cancelled. The first sweep runs
// immediately so the active-room gauge and archival reflect reality without
// waiting a full interval after each (re)start.
func (s *Sweeper) Start(ctx context.Context) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.sweepOnce(ctx)
		t := time.NewTicker(s.interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.sweepOnce(ctx)
			}
		}
	}()
}

// sweepOnce archives expired rooms, purges old archived rooms, and samples the
// active-room gauge. It returns early if ctx is already cancelled so an
// immediate shutdown after Start does not issue store calls.
func (s *Sweeper) sweepOnce(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	if s.metrics != nil {
		s.metrics.SweeperRuns.Inc()
	}
	n, err := s.store.ArchiveExpired(ctx, s.ttl, s.maxAge)
	if err != nil {
		if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			s.log.WarnContext(ctx, "chat: ttl sweep failed", "error", err)
			if s.metrics != nil {
				s.metrics.SweeperErrors.WithLabelValues("archive").Inc()
			}
		}
		return
	}
	if n > 0 {
		s.log.InfoContext(ctx, "chat: ttl sweep", "archived", n)
		if s.metrics != nil {
			s.metrics.Rooms.WithLabelValues("ttl_archived").Add(float64(n))
		}
	}
	if p, err := s.store.PurgeArchived(ctx, s.retention); err != nil {
		if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			s.log.WarnContext(ctx, "chat: purge sweep failed", "error", err)
			if s.metrics != nil {
				s.metrics.SweeperErrors.WithLabelValues("purge").Inc()
			}
		}
	} else if p > 0 {
		s.log.InfoContext(ctx, "chat: purge sweep", "purged", p)
		if s.metrics != nil {
			s.metrics.Rooms.WithLabelValues("purged").Add(float64(p))
		}
	}
	if s.metrics != nil {
		if active, err := s.store.CountActiveRooms(ctx); err == nil {
			s.metrics.ActiveRooms.Set(float64(active))
		} else if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			s.log.WarnContext(ctx, "chat: active-room sample failed", "error", err)
			s.metrics.SweeperErrors.WithLabelValues("count").Inc()
		}
	}
}

// Wait blocks until the sweep loop has exited.
func (s *Sweeper) Wait() { s.wg.Wait() }
