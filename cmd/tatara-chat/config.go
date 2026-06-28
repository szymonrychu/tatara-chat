package main

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"time"
)

type config struct {
	HTTPAddr         string
	PGDSN            string
	DBConnectTimeout time.Duration
	OIDCIssuer       string
	OIDCAudience     string
	RoomTTL          time.Duration
	RoomMaxAge       time.Duration
	RoomRetention    time.Duration
	SweepInterval    time.Duration
	MaxPollWait      time.Duration
	PollWaitInterval time.Duration
	MaxPollBatch     int64
	LogLimitDefault  int64
	LogLimitMax      int64
	ListRoomsDefault int64
	ListRoomsMax     int64
	MaxMessageBytes  int64
	MaxNameLen       int64
	LogLevel         string
	OTLPEndpoint     string
}

func envOr(key, def string) string {
	if v, ok := os.LookupEnv(key); ok {
		return v
	}
	return def
}

func envDurOr(key string, def time.Duration) (time.Duration, error) {
	v, ok := os.LookupEnv(key)
	if !ok {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("env %s: %w", key, err)
	}
	return d, nil
}

func envIntOr(key string, def int64) (int64, error) {
	v, ok := os.LookupEnv(key)
	if !ok {
		return def, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("env %s: %w", key, err)
	}
	return n, nil
}

func loadConfig(args []string) (config, error) {
	ttl, err := envDurOr("ROOM_TTL", 24*time.Hour)
	if err != nil {
		return config{}, err
	}
	maxAge, err := envDurOr("ROOM_MAX_AGE", 0)
	if err != nil {
		return config{}, err
	}
	retention, err := envDurOr("ROOM_RETENTION", 720*time.Hour)
	if err != nil {
		return config{}, err
	}
	sweep, err := envDurOr("SWEEP_INTERVAL", 5*time.Minute)
	if err != nil {
		return config{}, err
	}
	dbConnectTimeout, err := envDurOr("DB_CONNECT_TIMEOUT", 5*time.Minute)
	if err != nil {
		return config{}, err
	}
	maxPollWait, err := envDurOr("MAX_POLL_WAIT", 30*time.Second)
	if err != nil {
		return config{}, err
	}
	pollWaitInterval, err := envDurOr("POLL_WAIT_INTERVAL", time.Second)
	if err != nil {
		return config{}, err
	}
	maxPollBatch, err := envIntOr("MAX_POLL_BATCH", 500)
	if err != nil {
		return config{}, err
	}
	logLimitDefault, err := envIntOr("LOG_LIMIT_DEFAULT", 500)
	if err != nil {
		return config{}, err
	}
	logLimitMax, err := envIntOr("LOG_LIMIT_MAX", 1000)
	if err != nil {
		return config{}, err
	}
	listRoomsDefault, err := envIntOr("LIST_ROOMS_LIMIT_DEFAULT", 100)
	if err != nil {
		return config{}, err
	}
	listRoomsMax, err := envIntOr("LIST_ROOMS_LIMIT_MAX", 1000)
	if err != nil {
		return config{}, err
	}
	maxMessageBytes, err := envIntOr("MAX_MESSAGE_BYTES", 16384)
	if err != nil {
		return config{}, err
	}
	maxNameLen, err := envIntOr("MAX_NAME_LEN", 256)
	if err != nil {
		return config{}, err
	}
	cfg := config{
		HTTPAddr:         envOr("HTTP_ADDR", ":8080"),
		PGDSN:            envOr("PG_DSN", ""),
		DBConnectTimeout: dbConnectTimeout,
		OIDCIssuer:       envOr("OIDC_ISSUER", ""),
		OIDCAudience:     envOr("OIDC_AUDIENCE", "tatara-chat"),
		RoomTTL:          ttl,
		RoomMaxAge:       maxAge,
		RoomRetention:    retention,
		SweepInterval:    sweep,
		MaxPollWait:      maxPollWait,
		PollWaitInterval: pollWaitInterval,
		MaxPollBatch:     maxPollBatch,
		LogLimitDefault:  logLimitDefault,
		LogLimitMax:      logLimitMax,
		ListRoomsDefault: listRoomsDefault,
		ListRoomsMax:     listRoomsMax,
		MaxMessageBytes:  maxMessageBytes,
		MaxNameLen:       maxNameLen,
		LogLevel:         envOr("LOG_LEVEL", "info"),
		OTLPEndpoint:     envOr("OTLP_ENDPOINT", ""),
	}

	fs := flag.NewFlagSet("tatara-chat", flag.ContinueOnError)
	fs.StringVar(&cfg.HTTPAddr, "http-addr", cfg.HTTPAddr, "HTTP listen address")
	fs.StringVar(&cfg.PGDSN, "pg-dsn", cfg.PGDSN, "Postgres DSN")
	fs.DurationVar(&cfg.DBConnectTimeout, "db-connect-timeout", cfg.DBConnectTimeout, "Max time to retry the initial DB connect+migrate at startup before exiting")
	fs.StringVar(&cfg.OIDCIssuer, "oidc-issuer", cfg.OIDCIssuer, "OIDC issuer URL")
	fs.StringVar(&cfg.OIDCAudience, "oidc-audience", cfg.OIDCAudience, "OIDC audience")
	fs.DurationVar(&cfg.RoomTTL, "room-ttl", cfg.RoomTTL, "Room idle timeout before auto-archive")
	fs.DurationVar(&cfg.RoomMaxAge, "room-max-age", cfg.RoomMaxAge, "Absolute room age cap before auto-archive (0 disables)")
	fs.DurationVar(&cfg.RoomRetention, "room-retention", cfg.RoomRetention, "Archived-room retention before permanent purge (0 disables)")
	fs.DurationVar(&cfg.SweepInterval, "sweep-interval", cfg.SweepInterval, "TTL sweep and archived-room purge interval")
	fs.DurationVar(&cfg.MaxPollWait, "max-poll-wait", cfg.MaxPollWait, "Max long-poll blocking wait per request (0 disables long-poll)")
	fs.DurationVar(&cfg.PollWaitInterval, "poll-wait-interval", cfg.PollWaitInterval, "Re-poll interval while a long-poll request blocks")
	fs.Int64Var(&cfg.MaxPollBatch, "max-poll-batch", cfg.MaxPollBatch, "Max messages returned per poll")
	fs.Int64Var(&cfg.LogLimitDefault, "log-limit-default", cfg.LogLimitDefault, "Default /log page size")
	fs.Int64Var(&cfg.LogLimitMax, "log-limit-max", cfg.LogLimitMax, "Max /log page size")
	fs.Int64Var(&cfg.ListRoomsDefault, "list-rooms-limit-default", cfg.ListRoomsDefault, "Default /rooms page size")
	fs.Int64Var(&cfg.ListRoomsMax, "list-rooms-limit-max", cfg.ListRoomsMax, "Max /rooms page size")
	fs.Int64Var(&cfg.MaxMessageBytes, "max-message-bytes", cfg.MaxMessageBytes, "Max length of a message body in bytes")
	fs.Int64Var(&cfg.MaxNameLen, "max-name-len", cfg.MaxNameLen, "Max length of a room or participant name in bytes")
	fs.StringVar(&cfg.LogLevel, "log-level", cfg.LogLevel, "Log level (debug|info|warn|error)")
	fs.StringVar(&cfg.OTLPEndpoint, "otlp-endpoint", cfg.OTLPEndpoint, "OTLP endpoint (empty disables tracing)")
	if err := fs.Parse(args); err != nil {
		return config{}, err
	}
	return cfg, nil
}

func (c config) validate() error {
	if c.PGDSN == "" {
		return fmt.Errorf("pg-dsn is required")
	}
	if c.DBConnectTimeout <= 0 {
		return fmt.Errorf("db-connect-timeout must be > 0")
	}
	if c.OIDCIssuer == "" {
		return fmt.Errorf("oidc-issuer is required")
	}
	if c.RoomTTL <= 0 {
		return fmt.Errorf("room-ttl must be > 0")
	}
	if c.RoomMaxAge < 0 {
		return fmt.Errorf("room-max-age must be >= 0")
	}
	if c.RoomRetention < 0 {
		return fmt.Errorf("room-retention must be >= 0")
	}
	if c.SweepInterval <= 0 {
		return fmt.Errorf("sweep-interval must be > 0")
	}
	if c.MaxPollWait < 0 {
		return fmt.Errorf("max-poll-wait must be >= 0")
	}
	if c.PollWaitInterval <= 0 {
		return fmt.Errorf("poll-wait-interval must be > 0")
	}
	if c.MaxPollWait > 0 && c.PollWaitInterval > c.MaxPollWait {
		return fmt.Errorf("poll-wait-interval must be <= max-poll-wait")
	}
	if c.MaxPollBatch <= 0 {
		return fmt.Errorf("max-poll-batch must be > 0")
	}
	if c.LogLimitDefault <= 0 {
		return fmt.Errorf("log-limit-default must be > 0")
	}
	if c.LogLimitMax <= 0 {
		return fmt.Errorf("log-limit-max must be > 0")
	}
	if c.LogLimitDefault > c.LogLimitMax {
		return fmt.Errorf("log-limit-default must be <= log-limit-max")
	}
	if c.ListRoomsDefault <= 0 {
		return fmt.Errorf("list-rooms-limit-default must be > 0")
	}
	if c.ListRoomsMax <= 0 {
		return fmt.Errorf("list-rooms-limit-max must be > 0")
	}
	if c.ListRoomsDefault > c.ListRoomsMax {
		return fmt.Errorf("list-rooms-limit-default must be <= list-rooms-limit-max")
	}
	if c.MaxMessageBytes <= 0 {
		return fmt.Errorf("max-message-bytes must be > 0")
	}
	if c.MaxNameLen <= 0 {
		return fmt.Errorf("max-name-len must be > 0")
	}
	return nil
}
