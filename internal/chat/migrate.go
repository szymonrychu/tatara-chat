package chat

import (
	"context"
	"database/sql"
	_ "embed"
)

//go:embed migrations/0001_chat.sql
var migration0001 string

// Migrate applies the chat schema to db, creating tables if they do not exist.
func Migrate(ctx context.Context, db *sql.DB) error {
	_, err := db.ExecContext(ctx, migration0001)
	return err
}
