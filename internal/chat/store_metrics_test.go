package chat

import (
	"fmt"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

// TestObserveCountsRealErrorsOnly is a white-box test of the store's observe
// helper: every call records a duration sample, but only genuine failures
// increment the error counter. ErrNotFound / ErrRoomArchived are expected
// outcomes (404/409), not store failures, so they must not inflate it.
func TestObserveCountsRealErrorsOnly(t *testing.T) {
	m := NewMetrics(prometheus.NewRegistry())
	s := &Store{metrics: m}

	cases := []struct {
		err       error
		wantError bool
	}{
		{nil, false},
		{ErrNotFound, false},
		{fmt.Errorf("wrap: %w", ErrRoomArchived), false},
		{fmt.Errorf("db down"), true},
	}
	for _, c := range cases {
		err := c.err
		s.observe("poll", time.Now(), &err)
	}

	if got := testutil.CollectAndCount(m.StoreDuration, "chat_store_duration_seconds"); got != 1 {
		t.Fatalf("store duration series = %d, want 1 (one operation label)", got)
	}
	if got := testutil.ToFloat64(m.StoreErrors.WithLabelValues("poll")); got != 1 {
		t.Fatalf("store errors{poll} = %v, want 1 (only the real failure)", got)
	}
}

// TestObserveNilMetricsSafe ensures an uninstrumented store (nil metrics) does
// not panic.
func TestObserveNilMetricsSafe(t *testing.T) {
	s := &Store{}
	err := fmt.Errorf("x")
	s.observe("poll", time.Now(), &err) // must not panic
}
