package gokit

// The Go dependencies the owner approved (2026-12-18, epic #303) are pinned in go.mod and go.sum before the units that
// use them are ported, so parallel lanes never change those files at once. A blank import keeps each one required
// until its first unit imports it (go mod tidy drops a module no package imports): golang.org/x/term is internal/cli's,
// the others are kept here. TestSQLiteRunsWithoutCgo shows the pure-Go driver works with
// CGO_ENABLED=0, as every build here runs.

import (
	"database/sql"
	"testing"

	_ "golang.org/x/sys/unix" // the terminal and process helpers' (mux, the installer)
	_ "modernc.org/sqlite"    // engram's store
)

func TestSQLiteRunsWithoutCgo(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version string
	if err := db.QueryRow("select sqlite_version()").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version == "" {
		t.Fatal("no SQLite version")
	}
}
