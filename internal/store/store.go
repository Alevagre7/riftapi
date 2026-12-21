package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	// Pure-Go SQLite driver. No CGO, ARM cross-compile works without
	// a cross toolchain, which matters for the linux/arm64 Pi target.
	_ "modernc.org/sqlite"
)

// Store owns the connection to the SQLite file. There is one Store per
// process; all reads and writes go through methods on *Store. Closing
// the Store closes the underlying *sql.DB.
type Store struct {
	db *sql.DB
}

// sqlQueryer is implemented by *sql.DB and *sql.Tx so read helpers can run
// inside a transaction snapshot without duplicating row scanning logic.
type sqlQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// sqlExecer is implemented by *sql.DB and *sql.Tx so snapshot write helpers
// share one SQL implementation inside the publication transaction.
type sqlExecer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

// Open opens (or creates) the database at path, applies connection-level
// pragmas via the SQLite DSN (so any future reader pool inherits them),
// enables WAL mode on disk, and runs all pending migrations. The returned
// Store is safe for concurrent use.
func Open(ctx context.Context, path string) (*Store, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := ensureParentDir(path); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", buildDSN(path))
	if err != nil {
		return nil, fmt.Errorf("sql.Open: %w", err)
	}

	// Limit the connection pool. modernc.org/sqlite is single-writer
	// but allows many readers; one connection is enough for our scale
	// and removes any risk of contention. The pool can be raised later
	// if real concurrency becomes a bottleneck; connection-level pragmas
	// live in the DSN so every pooled connection inherits them.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	// journal_mode=WAL is a database-level setting that persists in the
	// file header across connections.
	if _, err := db.ExecContext(ctx, "PRAGMA journal_mode=WAL"); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("PRAGMA journal_mode=WAL: %w", err)
	}

	if err := Migrate(ctx, db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}

	return &Store{db: db}, nil
}

// buildDSN appends connection-level SQLite pragmas as modernc.org/sqlite
// _pragma query parameters so every connection opened from the pool
// inherits them automatically.
func buildDSN(path string) string {
	const pragmas = "_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)"
	if strings.Contains(path, "?") {
		return path + "&" + pragmas
	}
	return path + "?" + pragmas
}

func ensureParentDir(path string) error {
	if path == "" || path == ":memory:" || strings.HasPrefix(path, "file:") {
		return nil
	}
	dir := filepath.Dir(path)
	if dir == "." || dir == "" {
		return nil
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("create database directory %q: %w", dir, err)
	}
	return nil
}

// Close releases the underlying database connection. Idempotent.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// closeRows checks rows.Err() and rows.Close() so callers consistently
// surface cursor iteration and close failures.
func closeRows(rows *sql.Rows) error {
	iterErr := rows.Err()
	closeErr := rows.Close()
	if iterErr != nil {
		return iterErr
	}
	return closeErr
}
