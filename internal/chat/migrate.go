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

//go:embed migrations/0004_list_rooms_unfiltered_index.sql
var migration0004 string

//go:embed migrations/0005_handoffs.sql
var migration0005 string

// migrations is the ordered list of schema migrations Migrate applies. Every
// file under migrations/ MUST appear here, in order; a unit test asserts the
// count matches the directory so a newly-added .sql file that someone forgot to
// wire up fails CI rather than silently never running.
var migrations = []string{migration0001, migration0002, migration0003, migration0004, migration0005}

// Migrate applies the chat schema to db, creating tables if they do not exist.
// Each migration is idempotent, so Migrate is safe to run on every startup.
func Migrate(ctx context.Context, db *sql.DB) error {
	for _, m := range migrations {
		if _, err := db.ExecContext(ctx, m); err != nil {
			return err
		}
	}
	return nil
}
