package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakePinger struct {
	err   error
	delay time.Duration
}

func (f *fakePinger) PingContext(ctx context.Context) error {
	if f.delay > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(f.delay):
		}
	}
	return f.err
}

func TestReadyzFuncTimeout(t *testing.T) {
	// A pinger that hangs longer than the readyz timeout must be cut off.
	p := &fakePinger{delay: 10 * time.Second}
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	fn := readyzFunc(p, logger, prometheus.NewRegistry())

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	start := time.Now()
	err := fn(ctx)
	elapsed := time.Since(start)

	require.Error(t, err, "expected error when ping hangs beyond internal timeout")
	// The internal timeout is 3s; must return well before the 5s outer deadline.
	assert.Less(t, elapsed, 4*time.Second, "readyz should time out internally before 4s")
}

func TestReadyzFuncError(t *testing.T) {
	// A pinger that returns an error must propagate it.
	want := errors.New("db gone")
	p := &fakePinger{err: want}
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	fn := readyzFunc(p, logger, prometheus.NewRegistry())

	err := fn(context.Background())
	require.ErrorIs(t, err, want)
}

func TestReadyzFuncSuccess(t *testing.T) {
	p := &fakePinger{}
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	fn := readyzFunc(p, logger, prometheus.NewRegistry())

	require.NoError(t, fn(context.Background()))
}

// TestReadyzFuncFailureCounterIncrements verifies that a failed DB ping increments
// the readyz_failures_total counter (hard rule 13: metrics for everything that can fail).
func TestReadyzFuncFailureCounterIncrements(t *testing.T) {
	p := &fakePinger{err: errors.New("db gone")}
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	reg := prometheus.NewRegistry()
	fn := readyzFunc(p, logger, reg)

	_ = fn(context.Background())
	_ = fn(context.Background())

	// Gather the counter from the registry by name.
	mfs, err := reg.Gather()
	require.NoError(t, err)
	var got float64
	for _, mf := range mfs {
		if mf.GetName() == "readyz_failures_total" {
			for _, m := range mf.GetMetric() {
				got += m.GetCounter().GetValue()
			}
		}
	}
	assert.Equal(t, float64(2), got, "readyz_failures_total should be 2 after two failures")
}

// TestReadyzFuncChecksCounterIncrements verifies that readyz_checks_total is incremented
// on every probe (success and failure), providing a denominator for the failure rate
// and making 'currently unready vs recovered' derivable (hard rule 13).
func TestReadyzFuncChecksCounterIncrements(t *testing.T) {
	p := &fakePinger{err: errors.New("db gone")}
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	reg := prometheus.NewRegistry()
	fn := readyzFunc(p, logger, reg)

	_ = fn(context.Background())
	_ = fn(context.Background())

	// Now a successful probe
	p.err = nil
	_ = fn(context.Background())

	mfs, err := reg.Gather()
	require.NoError(t, err)
	var checks, failures float64
	for _, mf := range mfs {
		switch mf.GetName() {
		case "readyz_checks_total":
			for _, m := range mf.GetMetric() {
				checks += m.GetCounter().GetValue()
			}
		case "readyz_failures_total":
			for _, m := range mf.GetMetric() {
				failures += m.GetCounter().GetValue()
			}
		}
	}
	assert.Equal(t, float64(3), checks, "readyz_checks_total should be 3 after three probes")
	assert.Equal(t, float64(2), failures, "readyz_failures_total should be 2 after two failures")
}

func counterValue(t *testing.T, reg *prometheus.Registry, name string) float64 {
	t.Helper()
	mfs, err := reg.Gather()
	require.NoError(t, err)
	var got float64
	for _, mf := range mfs {
		if mf.GetName() == name {
			for _, m := range mf.GetMetric() {
				got += m.GetCounter().GetValue()
			}
		}
	}
	return got
}

// TestTolerantReadyzToleratesSingleBlip verifies a single transient ping failure
// is tolerated (probe stays Ready, no NotReady episode counted) and that a
// subsequent success resets the streak.
func TestTolerantReadyzToleratesSingleBlip(t *testing.T) {
	reg := prometheus.NewRegistry()
	var ret error
	check := func(context.Context) error { return ret }
	fn := tolerantReadyz(check, 1, testLogger(), reg)

	ret = errors.New("db blip")
	require.NoError(t, fn(context.Background()), "first consecutive failure must be tolerated")

	ret = nil
	require.NoError(t, fn(context.Background()), "recovery must report Ready")

	// A fresh single failure after recovery must again be tolerated (streak reset).
	ret = errors.New("db blip 2")
	require.NoError(t, fn(context.Background()), "streak must reset after a success")

	assert.Equal(t, float64(0), counterValue(t, reg, "readyz_not_ready_total"),
		"no NotReady episode should be counted while within tolerance")
}

// TestTolerantReadyzFlipsAfterToleranceExceeded verifies that once consecutive
// failures exceed the tolerance, /readyz reports NotReady, the episode is counted
// exactly once, and a later success both restores Ready and re-arms the tolerance.
func TestTolerantReadyzFlipsAfterToleranceExceeded(t *testing.T) {
	reg := prometheus.NewRegistry()
	var ret error
	check := func(context.Context) error { return ret }
	fn := tolerantReadyz(check, 1, testLogger(), reg)

	ret = errors.New("db gone")
	require.NoError(t, fn(context.Background()), "1st failure tolerated")
	require.Error(t, fn(context.Background()), "2nd consecutive failure must flip NotReady")
	require.Error(t, fn(context.Background()), "3rd consecutive failure stays NotReady")

	assert.Equal(t, float64(1), counterValue(t, reg, "readyz_not_ready_total"),
		"the NotReady flip must be counted once per episode, not per failed probe")

	// Recover, then a single failure must be tolerated again (tolerance re-armed).
	ret = nil
	require.NoError(t, fn(context.Background()), "recovery must report Ready")
	ret = errors.New("db gone again")
	require.NoError(t, fn(context.Background()), "first failure of a new episode must be tolerated")

	assert.Equal(t, float64(1), counterValue(t, reg, "readyz_not_ready_total"),
		"a new tolerated blip must not increment the episode counter")
}
