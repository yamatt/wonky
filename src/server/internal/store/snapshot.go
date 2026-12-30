package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Snapshot writes a consistent copy of the SQLite database at path to dest,
// which must not already exist. It is safe while another process is serving
// from the same database.
//
// Copying the file instead would not be: in WAL mode the most recent writes
// are in wonky.db-wal, so the main file alone can be stale or torn.
//
// It deliberately does not go through Open, which creates a missing database
// and applies migrations. A backup must do neither.
func Snapshot(ctx context.Context, path, dest string) error {
	path = filepath.Clean(path)
	if _, err := os.Stat(path); err != nil {
		return fmt.Errorf("finding the database: %w", err)
	}
	db, err := sql.Open("sqlite", "file:"+path+"?mode=rw&_pragma=busy_timeout(30000)")
	if err != nil {
		return fmt.Errorf("opening %s: %w", path, err)
	}
	defer db.Close()

	if _, err := db.ExecContext(ctx, `VACUUM INTO ?`, dest); err != nil {
		return fmt.Errorf("copying %s: %w", path, err)
	}
	return checkSnapshot(ctx, dest)
}

// checkSnapshot refuses a copy that SQLite finds damaged, or that has no
// bookmarks table and so was never this service's database.
func checkSnapshot(ctx context.Context, path string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		return fmt.Errorf("opening the copy: %w", err)
	}
	defer db.Close()

	var result string
	if err := db.QueryRowContext(ctx, `PRAGMA integrity_check(1)`).Scan(&result); err != nil {
		return fmt.Errorf("checking the copy: %w", err)
	}
	if result != "ok" {
		return fmt.Errorf("the copy failed its integrity check: %s", result)
	}
	var n int64
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM bookmarks`).Scan(&n); err != nil {
		return fmt.Errorf("checking the copy: %w", err)
	}
	return nil
}
