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
	require.Equal(t, 5*time.Minute, cfg.SweepInterval)
}

func TestValidateRequiresDSN(t *testing.T) {
	cfg, _ := loadConfig(nil)
	require.Error(t, cfg.validate())
	cfg.PGDSN = "postgres://x"
	require.NoError(t, cfg.validate())
}
