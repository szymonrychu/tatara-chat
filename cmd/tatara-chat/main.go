package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/szymonrychu/tatara-chat/internal/version"
)

// waitForSignal blocks until SIGTERM or SIGINT is received, or ctx is cancelled.
func waitForSignal(ctx context.Context) error {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(ch)
	select {
	case <-ch:
	case <-ctx.Done():
	}
	return nil
}

// runLoop selects on errCh (serve failure) or done (signal/ctx cancel) and in
// either case ensures a.shutdown is called so the sweeper goroutine and DB pool
// are always released.
func runLoop(a *app, errCh <-chan error, done <-chan struct{}) error {
	var serveErr error
	select {
	case serveErr = <-errCh:
	case <-done:
		a.log.Info("shutdown signal received")
	}
	shutErr := a.shutdown(context.Background())
	if serveErr != nil {
		return serveErr
	}
	return shutErr
}

func run(ctx context.Context, args []string) error {
	cfg, err := loadConfig(args)
	if err != nil {
		return err
	}
	if err := cfg.validate(); err != nil {
		return err
	}
	a, err := newApp(ctx, cfg)
	if err != nil {
		return err
	}
	a.log.Info("starting", "version", version.Version, "addr", cfg.HTTPAddr)

	ln, err := newListener(cfg.HTTPAddr)
	if err != nil {
		return err
	}

	// startupCtx is cancelled on a shutdown signal so the background DB bring-up
	// stops retrying promptly instead of running for its full budget.
	startupCtx, cancelStartup := context.WithCancel(ctx)
	defer cancelStartup()

	// Buffered for both writers (serve + bring-up) so neither leaks if runLoop
	// returns via the other path.
	errCh := make(chan error, 2)
	go func() { errCh <- serve(a.server, ln) }()
	// Bring the DB online in the background: the server (and /healthz) is already
	// up, so the kubelet does not restart the pod while Postgres is briefly
	// unreachable; /readyz stays NotReady until connect+migrate succeed. Only a
	// budget-exhausted failure (not a shutdown-cancelled one) is fatal.
	go func() {
		if err := a.bringUp(startupCtx); err != nil && startupCtx.Err() == nil {
			errCh <- err
		}
	}()

	done := make(chan struct{})
	go func() {
		_ = waitForSignal(ctx)
		cancelStartup()
		close(done)
	}()

	return runLoop(a, errCh, done)
}

func main() {
	if err := run(context.Background(), os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
