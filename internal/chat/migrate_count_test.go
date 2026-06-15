package chat

import (
	"os"
	"strings"
	"testing"
)

// TestAllMigrationFilesAreWired guards against the regression where a new
// migrations/NNNN_*.sql file is added on disk but never embedded/appended to the
// migrations slice, so Migrate silently never runs it. It asserts the number of
// .sql files in migrations/ equals the number of statements Migrate applies.
func TestAllMigrationFilesAreWired(t *testing.T) {
	entries, err := os.ReadDir("migrations")
	if err != nil {
		t.Fatalf("read migrations dir: %v", err)
	}
	var sqlFiles int
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			sqlFiles++
		}
	}
	if sqlFiles != len(migrations) {
		t.Fatalf("migrations dir has %d .sql files but Migrate applies %d; a migration is not wired into migrate.go", sqlFiles, len(migrations))
	}
}
