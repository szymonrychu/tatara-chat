package chat

import (
	"context"
	"database/sql"
	_ "embed"
)

//go:embed migrations/0001_chat.sql
var migration0001 string

//go:embed migrations/0002_last_activity.sql
var migration0002 string

//go:embed migrations/0003_list_rooms_index.sql
var migration0003 string

// Migrate applies the chat schema to db, creating tables if they do not exist.
// Each migration is idempotent, so Migrate is safe to run on every startup.
func Migrate(ctx context.Context, db *sql.DB) error {
	for _, m := range []string{migration0001, migration0002, migration0003} {
		if _, err := db.ExecContext(ctx, m); err != nil {
			return err
		}
	}
	return nil
}
