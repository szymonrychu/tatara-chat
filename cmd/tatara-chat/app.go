package main

import (
	"context"
	"database/sql"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/szymonrychu/tatara-chat/internal/auth"
	"github.com/szymonrychu/tatara-chat/internal/chat"
	"github.com/szymonrychu/tatara-chat/internal/httpapi"
	"github.com/szymonrychu/tatara-chat/internal/obs"

	_ "github.com/jackc/pgx/v5/stdlib"
)

type app struct {
	log     *slog.Logger
	reg     *prometheus.Registry
	db      *sql.DB
	sweeper *chat.Sweeper
	cancel  context.CancelFunc
	server  *http.Server
	stopOTL func(context.Context) error
}

func (a *app) shutdown(ctx context.Context) error {
	shutdownCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if a.server != nil {
		_ = a.server.Shutdown(shutdownCtx)
	}
	if a.cancel != nil {
		a.cancel()
	}
	if a.sweeper != nil {
		a.sweeper.Wait()
	}
	if a.db != nil {
		_ = a.db.Close()
	}
	if a.stopOTL != nil {
		_ = a.stopOTL(shutdownCtx)
	}
	return nil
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
	logger := obs.NewLogger(os.Stdout, level)
	reg := obs.PromRegistry()
	_, stop, err := obs.TracerProvider(ctx, cfg.OTLPEndpoint, "tatara-chat")
	if err != nil {
		return nil, nil, nil, err
	}
	return logger, reg, stop, nil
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

	router := httpapi.NewRouter(httpapi.Config{
		Chat:       handler.Routes,
		Verify:     auth.Middleware(verifier),
		Logger:     logger,
		Registry:   reg,
		ReadyCheck: readyzFunc(db),
	})

	srv := &http.Server{Addr: cfg.HTTPAddr, Handler: router, ReadHeaderTimeout: 10 * time.Second}

	return &app{log: logger, reg: reg, db: db, sweeper: sweeper, cancel: cancel, server: srv, stopOTL: stop}, nil
}
