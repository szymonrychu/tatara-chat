package main

import (
	"context"
	"net"
	"net/http"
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
