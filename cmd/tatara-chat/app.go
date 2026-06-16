package main

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/szymonrychu/tatara-chat/internal/auth"
	"github.com/szymonrychu/tatara-chat/internal/chat"
	"github.com/szymonrychu/tatara-chat/internal/httpapi"
	"github.com/szymonrychu/tatara-chat/internal/obs"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// dbCloser is the subset of *sql.DB used during shutdown.
type dbCloser interface {
	Close() error
}

type app struct {
	log          *slog.Logger
	reg          *prometheus.Registry
	db           dbCloser
	sweeper      *chat.Sweeper
	cancel       context.CancelFunc
	serverCancel context.CancelFunc
	server       *http.Server
	stopOTL      func(context.Context) error
	draining     *atomic.Bool
}

func (a *app) shutdown(ctx context.Context) error {
	// Flip /readyz to 503 first so the load balancer / kube endpoints controller
	// steers new traffic away before connections are drained (graceful shutdown).
	if a.draining != nil {
		a.draining.Store(true)
	}
	// Cancel the server's base context first so in-flight long-polls observe
	// ctx.Done() and return promptly, then drain the now-fast connections.
	if a.serverCancel != nil {
		a.serverCancel()
	}
	shutdownCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if a.server != nil {
		if err := a.server.Shutdown(shutdownCtx); err != nil {
			a.log.Error("http server shutdown", "error", err)
		}
	}
	if a.cancel != nil {
		a.cancel()
	}
	if a.sweeper != nil {
		a.sweeper.Wait()
	}
	var errs []error
	if a.db != nil {
		if err := a.db.Close(); err != nil {
			a.log.Error("db close", "error", err)
			errs = append(errs, err)
		}
	}
	if a.stopOTL != nil {
		if err := a.stopOTL(shutdownCtx); err != nil {
			a.log.Error("otlp shutdown", "error", err)
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func buildObs(ctx context.Context, cfg config) (*slog.Logger, *prometheus.Registry, func(context.Context) error, error) {
	level := slog.LevelInfo
	switch cfg.LogLevel {
	case "debug":
		level = slog.LevelDebug
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	}
	o, err := obs.New(ctx, obs.Config{
		LogWriter:    os.Stdout,
		LogLevel:     level,
		ServiceName:  "tatara-chat",
		OTLPEndpoint: cfg.OTLPEndpoint,
	})
	if err != nil {
		return nil, nil, nil, err
	}
	// Set the global default so any package that falls back to slog.Default()
	// (e.g. auth middleware) emits JSON on the same handler as the rest of the
	// service (hard rule 11).
	slog.SetDefault(o.Logger)
	return o.Logger, o.Registry, o.Shutdown, nil
}

func openDB(dsn string) (*sql.DB, error) {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(10)
	db.SetMaxIdleConns(2)
	return db, nil
}

func newApp(ctx context.Context, cfg config) (*app, error) {
	logger, reg, stop, err := buildObs(ctx, cfg)
	if err != nil {
		return nil, err
	}

	db, err := openDB(cfg.PGDSN)
	if err != nil {
		return nil, err
	}
	if err := chat.Migrate(ctx, db); err != nil {
		return nil, err
	}

	metrics := chat.NewMetrics(reg)
	store := chat.NewStore(db, chat.Limits{
		MaxPollBatch:     cfg.MaxPollBatch,
		LogLimitDefault:  cfg.LogLimitDefault,
		LogLimitMax:      cfg.LogLimitMax,
		ListRoomsDefault: cfg.ListRoomsDefault,
		ListRoomsMax:     cfg.ListRoomsMax,
	}, metrics)
	handler := chat.NewHandler(store, metrics, chat.WriteLimits{
		MaxMessageBytes: cfg.MaxMessageBytes,
		MaxNameLen:      cfg.MaxNameLen,
	}, chat.LongPollLimits{
		MaxWait:  cfg.MaxPollWait,
		Interval: cfg.PollWaitInterval,
	}, logger)

	sweepCtx, cancel := context.WithCancel(context.Background())
	sweeper := chat.NewSweeper(store, cfg.RoomTTL, cfg.RoomMaxAge, cfg.RoomRetention, cfg.SweepInterval, logger, metrics)
	sweeper.Start(sweepCtx)

	verifier, err := auth.NewVerifier(ctx, auth.Config{Issuer: cfg.OIDCIssuer, Audience: cfg.OIDCAudience})
	if err != nil {
		cancel()
		return nil, err
	}

	draining := &atomic.Bool{}
	router := httpapi.NewRouter(httpapi.Config{
		Chat:       handler.Routes,
		Verify:     auth.Middleware(verifier, logger, reg),
		Logger:     logger,
		Registry:   reg,
		ReadyCheck: readyzFunc(db, logger, reg),
		Draining:   draining,
	})

	srvCtx, srvCancel := context.WithCancel(context.Background())
	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(_ net.Listener) context.Context { return srvCtx },
	}

	return &app{log: logger, reg: reg, db: db, sweeper: sweeper, cancel: cancel, serverCancel: srvCancel, server: srv, stopOTL: stop, draining: draining}, nil
}
