// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package schemaddl_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	_ "modernc.org/sqlite"

	"thingfabric.dev/go-fabric/internal/schemaddl"
)

const script = `-- a script
CREATE TABLE IF NOT EXISTS a (
    key TEXT PRIMARY KEY,
    n   INTEGER
);
CREATE UNIQUE INDEX IF NOT EXISTS a_n ON a(n);
CREATE INDEX IF NOT EXISTS a_k ON a(key);
INSERT OR IGNORE INTO a (key, n) VALUES ('first', 1);
INSERT OR IGNORE INTO a (key, n)
    VALUES ('second', CAST(strftime('%s','now') AS INTEGER));
`

func open(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "x.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func exec(t *testing.T, db *sql.DB, query string) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), query); err != nil {
		t.Fatal(err)
	}
}

// Missing names the objects a database lacks, then the seeds, and nothing
// once the script ran.
func TestMissing(t *testing.T) {
	t.Parallel()
	db := open(t)
	check := func(when string, want ...string) {
		t.Helper()
		got, err := schemaddl.Missing(t.Context(), db, script)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: %v, %v, want %v", when, got, err, want)
		}
	}
	check("an empty database", "a", "a_k", "a_n")
	exec(t, db, script)
	check("after the script")
	exec(t, db, `DROP INDEX a_n`)
	check("without an index", "a_n")
	exec(t, db, script)
	exec(t, db, `DELETE FROM a WHERE key = 'second'`)
	check("without a seed", "a")
}

// A seed Missing cannot look for is an error, never taken as present.
func TestMissingRefusesASeedItCannotRead(t *testing.T) {
	t.Parallel()
	db := open(t)
	exec(t, db, script)
	for _, tc := range []struct{ name, seed, want string }{
		{"no column list", "INSERT OR IGNORE INTO a VALUES ('x', 1);", "1 of them readable"},
		{"not by its key", "INSERT OR IGNORE INTO a (n, key) VALUES (1, 'x');", "primary key"},
	} {
		ddl := "INSERT OR IGNORE INTO a (key, n) VALUES ('first', 1);\n" + tc.seed
		if _, err := schemaddl.Missing(t.Context(), db, ddl); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
	if _, err := schemaddl.Missing(t.Context(), db, "INSERT OR IGNORE INTO a (key) VALUES (nosuch);"); err == nil {
		t.Error("a seed whose value SQLite does not read: no error")
	}
}

// A database that cannot be read is an error.
func TestMissingUnreadable(t *testing.T) {
	t.Parallel()
	db := open(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := schemaddl.Missing(ctx, db, script); !errors.Is(err, context.Canceled) {
		t.Errorf("Missing = %v, want the context's end", err)
	}
}
