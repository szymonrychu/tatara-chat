//go:build integration

package chat_test

import (
	"context"
	"database/sql"
	"os"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/require"

	"github.com/szymonrychu/tatara-chat/internal/chat"
)

// openPG returns a *sql.DB to a throwaway test Postgres, skipping when
// TATARA_TEST_PG_DSN is unset. Each test migrates and truncates.
func openPG(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("TATARA_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("TATARA_TEST_PG_DSN not set")
	}
	db, err := sql.Open("pgx", dsn)
	require.NoError(t, err)
	require.NoError(t, db.PingContext(context.Background()))
	require.NoError(t, chat.Migrate(context.Background(), db))
	_, err = db.Exec(`TRUNCATE chat_messages, chat_participants, chat_rooms, chat_handoffs RESTART IDENTITY CASCADE`)
	require.NoError(t, err)
	return db
}

func TestMigrateIdempotent(t *testing.T) {
	db := openPG(t)
	defer db.Close()
	require.NoError(t, chat.Migrate(context.Background(), db))
}
