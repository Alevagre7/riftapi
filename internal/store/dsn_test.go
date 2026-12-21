package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestBuildDSN_AppliesConnectionPragmas(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pragma-test.db")
	db, err := sql.Open("sqlite", buildDSN(path))
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	var busyTimeout, foreignKeys, syncMode int
	if err := db.QueryRow(`PRAGMA busy_timeout`).Scan(&busyTimeout); err != nil {
		t.Fatalf("PRAGMA busy_timeout: %v", err)
	}
	if err := db.QueryRow(`PRAGMA foreign_keys`).Scan(&foreignKeys); err != nil {
		t.Fatalf("PRAGMA foreign_keys: %v", err)
	}
	if err := db.QueryRow(`PRAGMA synchronous`).Scan(&syncMode); err != nil {
		t.Fatalf("PRAGMA synchronous: %v", err)
	}
	if busyTimeout != 5000 {
		t.Errorf("busy_timeout = %d, want 5000", busyTimeout)
	}
	if foreignKeys != 1 {
		t.Errorf("foreign_keys = %d, want 1", foreignKeys)
	}
	if syncMode != 1 {
		t.Errorf("synchronous = %d, want 1 (NORMAL)", syncMode)
	}

	// Verify URI paths containing '?' append with '&'.
	uriDSN := buildDSN("file:test?mode=memory&cache=shared")
	if got := uriDSN; got != "file:test?mode=memory&cache=shared&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)" {
		t.Errorf("uri buildDSN = %q", got)
	}
}
