// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package sqlitestore_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"thingfabric.dev/go-fabric/endpoint/sqlitestore"
	"thingfabric.dev/go-fabric/store"
)

// TestApplyScriptIsAtomic: a schema script whose last statement fails
// leaves none of the earlier statements applied — Apply runs its script in
// one transaction (issue #749).
func TestApplyScriptIsAtomic(t *testing.T) {
	db, err := store.OpenSQLite(filepath.Join(t.TempDir(), "atomic.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	script := `CREATE TABLE first_t (x INTEGER);
CREATE TABLE second_t (x INTEGER);
INSERT INTO first_t VALUES (1);
INSERT INTO no_such_table VALUES (1);`
	if err := sqlitestore.ApplyScript(ctx, db, script); err == nil {
		t.Fatal("a script with a failing statement applied")
	}
	if n := countScriptTables(ctx, t, db); n != 0 {
		t.Fatalf("%d tables of the failed script remain, want 0", n)
	}
	if err := sqlitestore.ApplyScript(ctx, db, `CREATE TABLE first_t (x INTEGER); CREATE TABLE second_t (x INTEGER);`); err != nil {
		t.Fatal(err)
	}
	if n := countScriptTables(ctx, t, db); n != 2 {
		t.Fatalf("%d tables of the applied script, want 2", n)
	}
}

func countScriptTables(ctx context.Context, t *testing.T, db *sql.DB) int {
	t.Helper()
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE name IN ('first_t', 'second_t')`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
