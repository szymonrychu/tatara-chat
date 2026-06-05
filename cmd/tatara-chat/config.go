package main

import (
	"flag"
	"fmt"
	"os"
	"time"
)

type config struct {
	HTTPAddr      string
	PGDSN         string
	OIDCIssuer    string
	OIDCAudience  string
	RoomTTL       time.Duration
	SweepInterval time.Duration
	LogLevel      string
	OTLPEndpoint  string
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

func loadConfig(args []string) (config, error) {
	ttl, err := envDurOr("ROOM_TTL", 24*time.Hour)
	if err != nil {
		return config{}, err
	}
	sweep, err := envDurOr("SWEEP_INTERVAL", 5*time.Minute)
	if err != nil {
		return config{}, err
	}
	cfg := config{
		HTTPAddr:      envOr("HTTP_ADDR", ":8080"),
		PGDSN:         envOr("PG_DSN", ""),
		OIDCIssuer:    envOr("OIDC_ISSUER", "https://auth.szymonrichert.pl/realms/master"),
		OIDCAudience:  envOr("OIDC_AUDIENCE", "tatara-chat"),
		RoomTTL:       ttl,
		SweepInterval: sweep,
		LogLevel:      envOr("LOG_LEVEL", "info"),
		OTLPEndpoint:  envOr("OTLP_ENDPOINT", ""),
	}

	fs := flag.NewFlagSet("tatara-chat", flag.ContinueOnError)
	fs.StringVar(&cfg.HTTPAddr, "http-addr", cfg.HTTPAddr, "HTTP listen address")
	fs.StringVar(&cfg.PGDSN, "pg-dsn", cfg.PGDSN, "Postgres DSN")
	fs.StringVar(&cfg.OIDCIssuer, "oidc-issuer", cfg.OIDCIssuer, "OIDC issuer URL")
	fs.StringVar(&cfg.OIDCAudience, "oidc-audience", cfg.OIDCAudience, "OIDC audience")
	fs.DurationVar(&cfg.RoomTTL, "room-ttl", cfg.RoomTTL, "Room auto-archive age")
	fs.DurationVar(&cfg.SweepInterval, "sweep-interval", cfg.SweepInterval, "TTL sweep interval")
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
	if c.RoomTTL <= 0 {
		return fmt.Errorf("room-ttl must be > 0")
	}
	if c.SweepInterval <= 0 {
		return fmt.Errorf("sweep-interval must be > 0")
	}
	return nil
}
