package main

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestLoadConfigDefaults(t *testing.T) {
	cfg, err := loadConfig(nil)
	require.NoError(t, err)
	require.Equal(t, ":8080", cfg.HTTPAddr)
	require.Equal(t, "tatara-chat", cfg.OIDCAudience)
	require.Equal(t, 24*time.Hour, cfg.RoomTTL)
	require.Equal(t, time.Duration(0), cfg.RoomMaxAge)
	require.Equal(t, 720*time.Hour, cfg.RoomRetention)
	require.Equal(t, 5*time.Minute, cfg.SweepInterval)
	require.Equal(t, 30*time.Second, cfg.MaxPollWait)
	require.Equal(t, time.Second, cfg.PollWaitInterval)
	require.Equal(t, int64(500), cfg.MaxPollBatch)
	require.Equal(t, int64(500), cfg.LogLimitDefault)
	require.Equal(t, int64(1000), cfg.LogLimitMax)
	require.Equal(t, int64(100), cfg.ListRoomsDefault)
	require.Equal(t, int64(1000), cfg.ListRoomsMax)
	require.Equal(t, int64(16384), cfg.MaxMessageBytes)
	require.Equal(t, int64(256), cfg.MaxNameLen)
}

func TestValidateRejectsBadLimits(t *testing.T) {
	cfg, _ := loadConfig(nil)
	cfg.PGDSN = "postgres://x"
	require.NoError(t, cfg.validate())
	cfg.LogLimitDefault = cfg.LogLimitMax + 1
	require.Error(t, cfg.validate())

	cfg, _ = loadConfig(nil)
	cfg.PGDSN = "postgres://x"
	cfg.ListRoomsDefault = cfg.ListRoomsMax + 1
	require.Error(t, cfg.validate())

	cfg, _ = loadConfig(nil)
	cfg.PGDSN = "postgres://x"
	cfg.MaxMessageBytes = 0
	require.Error(t, cfg.validate())

	cfg, _ = loadConfig(nil)
	cfg.PGDSN = "postgres://x"
	cfg.MaxNameLen = 0
	require.Error(t, cfg.validate())

	cfg, _ = loadConfig(nil)
	cfg.PGDSN = "postgres://x"
	cfg.PollWaitInterval = 0
	require.Error(t, cfg.validate())

	cfg, _ = loadConfig(nil)
	cfg.PGDSN = "postgres://x"
	cfg.MaxPollWait = time.Second
	cfg.PollWaitInterval = 2 * time.Second
	require.Error(t, cfg.validate())

	cfg, _ = loadConfig(nil)
	cfg.PGDSN = "postgres://x"
	cfg.MaxPollWait = 0 // long-poll disabled is valid
	require.NoError(t, cfg.validate())

	cfg, _ = loadConfig(nil)
	cfg.PGDSN = "postgres://x"
	cfg.RoomRetention = -1
	require.Error(t, cfg.validate())

	cfg, _ = loadConfig(nil)
	cfg.PGDSN = "postgres://x"
	cfg.RoomRetention = 0 // purge disabled is valid
	require.NoError(t, cfg.validate())
}

func TestValidateRequiresDSN(t *testing.T) {
	cfg, _ := loadConfig(nil)
	require.Error(t, cfg.validate())
	cfg.PGDSN = "postgres://x"
	require.NoError(t, cfg.validate())
}
