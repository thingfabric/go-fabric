// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package sqlstore

import (
	"database/sql"
	"path/filepath"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/store"
)

// TestDueStepsOfAnUpgradedRegistry: the upgrade that waited for the write lock
// does not repeat v4's move, which would take a value of the image for an entry.
func TestDueStepsOfAnUpgradedRegistry(t *testing.T) {
	t.Parallel()
	db, err := store.OpenSQLite(filepath.Join(t.TempDir(), "x.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := Apply(t.Context(), db, nil); err != nil {
		t.Fatal(err)
	}
	exec(t, db, `INSERT INTO matter_client_values(node_id, endpoint, cluster, attribute, value, sealed) VALUES('n', 0, ?, 1, x'09', 0)`, v3SettingsCluster)
	if err := runDueSteps(t.Context(), db, nil); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM matter_client_values`).Scan(&n); err != nil || n != 1 {
		t.Errorf("%d values of the image left, %v; want 1", n, err)
	}
}

// TestUpgradeOfOneDatabaseTwiceAtOnce: two handles upgrade one registry of
// schema v1 at once. Both succeed; the later one looks again once it holds the
// write lock.
func TestUpgradeOfOneDatabaseTwiceAtOnce(t *testing.T) {
	t.Parallel()
	for range 5 {
		path := filepath.Join(t.TempDir(), "old.db")
		var handles [2]*sql.DB
		for i := range handles {
			db, err := store.OpenSQLite(path, "journal_mode(WAL)", "synchronous(OFF)")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			// One connection, which waits for the lock as long as a loaded
			// machine needs.
			db.SetMaxOpenConns(1)
			if _, err := db.ExecContext(t.Context(), `PRAGMA busy_timeout = 60000`); err != nil {
				t.Fatal(err)
			}
			handles[i] = db
		}
		exec(t, handles[0], Migrations()[0].Up)
		var (
			wg    sync.WaitGroup
			errs  [2]error
			start = make(chan struct{})
		)
		for i, db := range handles {
			wg.Go(func() {
				<-start
				errs[i] = Apply(t.Context(), db, nil)
			})
		}
		close(start)
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("handle %d: %v", i, err)
			}
		}
	}
}
