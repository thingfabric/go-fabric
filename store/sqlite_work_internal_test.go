// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store

import (
	"path/filepath"
	"testing"

	"thingfabric.dev/go-fabric/internal/storeseam"
)

// TestStoreseamCountsTheCallsUnderWay: a transaction is under way from its
// begin to its end, any other call while it runs; none is left counted.
func TestStoreseamCountsTheCallsUnderWay(t *testing.T) {
	t.Parallel()
	under, calls := int64(0), 0
	db, err := storeseam.Open(filepath.Join(t.TempDir(), "w.db"), func(delta int64) {
		under += delta
		if delta > 0 {
			calls++
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	step := func(name string, do func() error, wantUnder int64, wantMore bool) {
		t.Helper()
		before := calls
		if err := do(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if under != wantUnder || (calls > before) != wantMore {
			t.Errorf("%s: %d under way after %d calls, want %d and calls %v", name, under, calls-before, wantUnder, wantMore)
		}
	}
	exec := func(q string) func() error {
		return func() error { _, err := db.ExecContext(ctx, q); return err }
	}
	step("a statement", exec("CREATE TABLE t (a INTEGER)"), 0, true)
	var n int
	step("a query", func() error { return db.QueryRowContext(ctx, "SELECT count(*) FROM t").Scan(&n) }, 0, true)
	for _, commit := range []bool{true, false} {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		step("inside a transaction", func() error { _, err := tx.ExecContext(ctx, "INSERT INTO t VALUES (1)"); return err }, 1, true)
		end := tx.Rollback
		if commit {
			end = tx.Commit
		}
		step("its end", end, 0, false)
	}
	step("the close", db.Close, 0, true)
}
