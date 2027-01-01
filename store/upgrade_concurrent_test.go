// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store_test

import (
	"database/sql"
	"path/filepath"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/store"
)

// TestRebuildOfARebuiltGroupKeyMapKeepsItsColumns: the upgrade that waited for
// the write lock finds the table rebuilt and leaves the later versions' columns
// and their values alone.
func TestRebuildOfARebuiltGroupKeyMapKeepsItsColumns(t *testing.T) {
	t.Parallel()
	db := openEmptyDB(t)
	if err := store.Apply(t.Context(), db, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), `
INSERT INTO matter_fabrics (fabric_index, fabric_id, node_id, root_public_key, vendor_id, compressed_id) VALUES (1, x'01', x'02', x'03', 1, x'04');
INSERT INTO matter_group_key_map (fabric_index, group_id, group_key_set_id, position) VALUES (1, 2, 7, 5);`); err != nil {
		t.Fatal(err)
	}
	if err := store.RebuildGroupKeyMap(t.Context(), db, nil); err != nil {
		t.Fatal(err)
	}
	var position int
	if err := db.QueryRowContext(t.Context(), `SELECT position FROM matter_group_key_map`).Scan(&position); err != nil || position != 5 {
		t.Errorf("position %d, %v; want 5", position, err)
	}
}

// TestUpgradeOfOneDatabaseTwiceAtOnce: two handles upgrade one database of an
// earlier release at once, each with its own connection. Both succeed and the
// rows are as one upgrade leaves them: the later one looks again once it holds
// the write lock.
func TestUpgradeOfOneDatabaseTwiceAtOnce(t *testing.T) {
	t.Parallel()
	for range 5 {
		path := filepath.Join(t.TempDir(), "old.db")
		var handles [2]*sql.DB
		for i := range handles {
			db, err := store.OpenSQLite(path, walMode, "synchronous(OFF)")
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
		applyUp(t, handles[0], "v2")
		if _, err := handles[0].ExecContext(t.Context(), `
INSERT INTO matter_fabrics (fabric_index, fabric_id, node_id, root_public_key, vendor_id, compressed_id) VALUES (1, x'01', x'02', x'03', 1, x'04');
INSERT INTO matter_group_keys (fabric_index, group_key_set_id, security_policy, epoch_key_0, epoch_start_0) VALUES (1, 7, 0, x'05', 1);
INSERT INTO matter_group_key_map (fabric_index, group_id, group_key_set_id) VALUES (1, 2, 7);`); err != nil {
			t.Fatal(err)
		}
		var (
			wg    sync.WaitGroup
			errs  [2]error
			start = make(chan struct{})
		)
		for i, db := range handles {
			wg.Go(func() {
				<-start
				errs[i] = store.Apply(t.Context(), db, nil)
			})
		}
		close(start)
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("handle %d: %v", i, err)
			}
		}
		if got, err := store.New(handles[1]).ListGroupKeyMappings(t.Context(), 1); err != nil || len(got) != 1 {
			t.Fatalf("mappings after both: %+v, %v", got, err)
		}
	}
}
