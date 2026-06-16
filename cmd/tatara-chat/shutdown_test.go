package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestShutdownCancelsRequestContexts verifies that an in-flight long-poll
// handler observes context cancellation promptly when shutdown is called,
// rather than blocking until the 30-second drain timeout expires.
func TestShutdownCancelsRequestContexts(t *testing.T) {
	// Channel signals that the handler's request context was cancelled.
	handlerCtxCancelled := make(chan struct{})

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Simulate a long-poll: block until request context is done.
		<-r.Context().Done()
		close(handlerCtxCancelled)
		w.WriteHeader(http.StatusOK)
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	baseCtx, baseCancel := context.WithCancel(context.Background())
	srv := &http.Server{
		Handler: handler,
		BaseContext: func(_ net.Listener) context.Context {
			return baseCtx
		},
	}

	a := &app{
		server:       srv,
		serverCancel: baseCancel,
	}

	go func() { _ = srv.Serve(ln) }()

	// Fire an in-flight request.
	reqDone := make(chan struct{})
	go func() {
		defer close(reqDone)
		//nolint:noctx
		_, _ = http.Get("http://" + ln.Addr().String() + "/")
	}()

	// Give the handler a moment to start blocking.
	time.Sleep(50 * time.Millisecond)

	// shutdown should complete quickly because serverCancel fires before Shutdown.
	shutdownErr := make(chan error, 1)
	go func() { shutdownErr <- a.shutdown(context.Background()) }()

	select {
	case <-handlerCtxCancelled:
		// good: request context was cancelled promptly
	case <-time.After(3 * time.Second):
		t.Fatal("request context was not cancelled within 3s of shutdown")
	}

	select {
	case err := <-shutdownErr:
		assert.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown did not complete within 5s")
	}

	<-reqDone
}

// TestShutdownLogsDBCloseError verifies that a db.Close error is logged and the
// error is surfaced in the returned value (finding 2: shutdown must not silently
// swallow db.Close errors).
func TestShutdownLogsDBCloseError(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))

	dbErr := errors.New("db close failed")
	a := &app{
		log: logger,
		db:  &errCloseDB{err: dbErr},
	}

	err := a.shutdown(context.Background())
	require.Error(t, err, "shutdown must return an error when db.Close fails")
	require.ErrorIs(t, err, dbErr)
	assert.True(t, strings.Contains(buf.String(), "db close"), "log must contain 'db close'")
}

// TestShutdownLogsOTLPFlushError verifies that a stopOTL error is logged and
// surfaced (finding 2: stopOTL errors must not be silently discarded).
func TestShutdownLogsOTLPFlushError(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))

	otlpErr := errors.New("otlp flush failed")
	a := &app{
		log:     logger,
		stopOTL: func(_ context.Context) error { return otlpErr },
	}

	err := a.shutdown(context.Background())
	require.Error(t, err, "shutdown must return an error when stopOTL fails")
	require.ErrorIs(t, err, otlpErr)
	assert.True(t, strings.Contains(buf.String(), "otlp shutdown"), "log must contain 'otlp shutdown'")
}

// TestRunLoopServeErrorCallsShutdown verifies that when serve() returns an error
// (listen failure, port conflict, etc.) runLoop still calls a.shutdown() so the
// sweeper goroutine and DB pool are released rather than leaked.
func TestRunLoopServeErrorCallsShutdown(t *testing.T) {
	shutdownCalled := make(chan struct{}, 1)

	db := &trackCloseDB{closed: shutdownCalled}
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	a := &app{
		log: logger,
		db:  db,
	}

	errCh := make(chan error, 1)
	done := make(chan struct{})
	serveErr := errors.New("listen: address already in use")
	errCh <- serveErr

	err := runLoop(a, errCh, done)
	require.ErrorIs(t, err, serveErr, "runLoop must propagate the serve error")

	select {
	case <-shutdownCalled:
		// good: db.Close was called, confirming shutdown ran
	default:
		t.Fatal("runLoop did not call a.shutdown() on serve error: db.Close never called")
	}
}

// TestRunLoopSignalCallsShutdown verifies that the signal/done path also calls shutdown.
func TestRunLoopSignalCallsShutdown(t *testing.T) {
	shutdownCalled := make(chan struct{}, 1)

	db := &trackCloseDB{closed: shutdownCalled}
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	a := &app{
		log: logger,
		db:  db,
	}

	errCh := make(chan error, 1)
	done := make(chan struct{})
	close(done)

	err := runLoop(a, errCh, done)
	require.NoError(t, err)

	select {
	case <-shutdownCalled:
		// good
	default:
		t.Fatal("runLoop did not call a.shutdown() on signal path: db.Close never called")
	}
}

// TestShutdownSetsDrainingFlag verifies the drain-on-shutdown fix is wired end
// to end: shutdown() must flip the draining flag so /readyz returns 503 and the
// load balancer steers traffic away before connections are drained. Guards
// against the flag being added to the router but never set in production.
func TestShutdownSetsDrainingFlag(t *testing.T) {
	var draining atomic.Bool
	a := &app{
		log:      slog.New(slog.NewJSONHandler(os.Stderr, nil)),
		draining: &draining,
	}
	require.False(t, draining.Load(), "draining must start false")
	require.NoError(t, a.shutdown(context.Background()))
	require.True(t, draining.Load(), "shutdown must set draining=true so /readyz drains")
}

// errCloseDB is a sql.DB substitute whose Close always returns a preset error.
type errCloseDB struct {
	err error
}

func (e *errCloseDB) Close() error                        { return e.err }
func (e *errCloseDB) PingContext(_ context.Context) error { return nil }

// trackCloseDB records that Close was called via a channel.
type trackCloseDB struct {
	closed chan<- struct{}
}

func (t *trackCloseDB) Close() error {
	t.closed <- struct{}{}
	return nil
}
func (t *trackCloseDB) PingContext(_ context.Context) error { return nil }
