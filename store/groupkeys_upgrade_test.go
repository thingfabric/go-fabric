// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package store_test

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
)

// TestGroupKeyMapping_KeySetNeedNotExist pins the matter.js acceptance of a
// GroupKeyMap entry whose key set is not written yet: the existence check is
// commented out, as the specification does not ask for it and tests write such
// entries (`knownGroupKeys.has(keyId)`, GroupKeyManagementServer.ts:384-391).
func TestGroupKeyMapping_KeySetNeedNotExist(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := store.New(openTestDB(t))
	addTestFabric(t, s, 1, 1)

	if err := s.SetGroupKeyMapping(ctx, store.GroupKeyMapping{FabricIndex: 1, GroupID: 0x0101, GroupKeySetID: 0x0042}); err != nil {
		t.Fatalf("mapping to a key set not written yet: %v", err)
	}
	got, err := s.ListGroupKeyMappings(ctx, 1)
	if err != nil || len(got) != 1 || got[0].GroupKeySetID != 0x0042 {
		t.Fatalf("ListGroupKeyMappings = %+v, %v", got, err)
	}
}

// TestRemoveGroupKeySet_DropsOnlyItsMappings: KeySetRemove removes the
// fabric's entries naming the removed set and leaves every other one
// (matter.js keySetRemove's groupKeyMap filter, core§11.2.7.4).
func TestRemoveGroupKeySet_DropsOnlyItsMappings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := store.New(openTestDB(t))
	addTestFabric(t, s, 1, 1)
	addTestFabric(t, s, 2, 2)
	for _, f := range []uint8{1, 2} {
		if err := s.UpsertGroupKeySet(ctx, store.GroupKeySet{FabricIndex: datatype.FabricIndex(f), GroupKeySetID: 7, EpochKey0: epochKey(f), EpochStart0: 1}); err != nil {
			t.Fatal(err)
		}
	}
	for _, m := range []store.GroupKeyMapping{
		{FabricIndex: 1, GroupID: 1, GroupKeySetID: 7},
		{FabricIndex: 1, GroupID: 2, GroupKeySetID: 8}, // names a set never written
		{FabricIndex: 2, GroupID: 1, GroupKeySetID: 7},
	} {
		if err := s.SetGroupKeyMapping(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.RemoveGroupKeySet(ctx, 1, 7); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.ListGroupKeyMappings(ctx, 1); len(got) != 1 || got[0].GroupID != 2 {
		t.Errorf("fabric 1 mappings after removing set 7 = %+v, want only group 2", got)
	}
	if got, _ := s.ListGroupKeyMappings(ctx, 2); len(got) != 1 {
		t.Errorf("fabric 2 lost its mapping: %+v", got)
	}
	if err := s.RemoveFabric(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.ListGroupKeyMappings(ctx, 1); len(got) != 0 {
		t.Errorf("RemoveFabric left mappings %+v", got)
	}
}

// legacyGroupKeyMapDDL is matter_group_key_map as releases before the
// upgrade created it, with the foreign key into matter_group_keys.
const legacyGroupKeyMapDDL = `
CREATE TABLE matter_group_key_map (
    fabric_index        INTEGER NOT NULL,
    group_id            INTEGER NOT NULL CHECK(group_id BETWEEN 0 AND 65535),
    group_key_set_id    INTEGER NOT NULL,
    PRIMARY KEY(fabric_index, group_id),
    FOREIGN KEY(fabric_index) REFERENCES matter_fabrics(fabric_index) ON DELETE CASCADE,
    FOREIGN KEY(fabric_index, group_key_set_id)
        REFERENCES matter_group_keys(fabric_index, group_key_set_id) ON DELETE CASCADE
);`

// legacyFabricsDDL are the tables the legacy mapping refers to.
const legacyFabricsDDL = `
CREATE TABLE matter_fabrics (
    fabric_index    INTEGER PRIMARY KEY CHECK(fabric_index BETWEEN 1 AND 254),
    fabric_id       BLOB    NOT NULL,
    node_id         BLOB    NOT NULL,
    root_public_key BLOB    NOT NULL,
    vendor_id       INTEGER NOT NULL CHECK(vendor_id BETWEEN 0 AND 65535),
    label           TEXT    NOT NULL DEFAULT '',
    compressed_id   BLOB    NOT NULL,
    created_at      TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at      TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    root_cert       BLOB
);
CREATE TABLE matter_group_keys (
    fabric_index        INTEGER NOT NULL,
    group_key_set_id    INTEGER NOT NULL CHECK(group_key_set_id BETWEEN 0 AND 65535),
    security_policy     INTEGER NOT NULL CHECK(security_policy BETWEEN 0 AND 1),
    epoch_key_0         BLOB    NOT NULL,
    epoch_start_0       INTEGER NOT NULL,
    epoch_key_1         BLOB,
    epoch_start_1       INTEGER,
    epoch_key_2         BLOB,
    epoch_start_2       INTEGER,
    PRIMARY KEY(fabric_index, group_key_set_id),
    FOREIGN KEY(fabric_index) REFERENCES matter_fabrics(fabric_index) ON DELETE CASCADE
);`

// TestUpgrade_RebuildsLegacyGroupKeyMap: a database created with the old
// foreign key keeps its rows, loses the constraint, still cascades on
// fabric removal, and a second Apply changes nothing.
func TestUpgrade_RebuildsLegacyGroupKeyMap(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, err := store.OpenSQLite(filepath.Join(t.TempDir(), "legacy.db"), walMode)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	// The legacy table first: the schema's IF NOT EXISTS then leaves it
	// alone, as it does on a real database from an earlier release.
	if _, err := db.ExecContext(ctx, legacyFabricsDDL+legacyGroupKeyMapDDL); err != nil {
		t.Fatalf("legacy DDL: %v", err)
	}
	s := store.New(db)
	insertLegacyFabric(t, db, 1, 1)
	insertLegacyKeySet(t, db, 1, 5)
	if err := insertLegacyMapping(t, db, 1, 0x0101, 5); err != nil {
		t.Fatal(err)
	}
	// The defect the upgrade removes: the legacy table refuses a mapping
	// to a key set that does not exist.
	if err := insertLegacyMapping(t, db, 1, 0x0202, 9); err == nil {
		t.Fatal("legacy table accepted a mapping to a missing key set — the fixture does not reproduce the old schema")
	}

	for range 2 { // the second pass must be a no-op
		if err := store.Apply(ctx, db, nil); err != nil {
			t.Fatalf("Apply: %v", err)
		}
	}
	var fks int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_foreign_key_list('matter_group_key_map') WHERE "table" = 'matter_group_keys'`).Scan(&fks); err != nil {
		t.Fatal(err)
	}
	if fks != 0 {
		t.Fatalf("matter_group_key_map still references matter_group_keys (%d foreign key rows)", fks)
	}
	if got, _ := s.ListGroupKeyMappings(ctx, 1); len(got) != 1 || got[0].GroupID != 0x0101 || got[0].GroupKeySetID != 5 {
		t.Fatalf("rows after the rebuild = %+v", got)
	}
	if err := s.SetGroupKeyMapping(ctx, store.GroupKeyMapping{FabricIndex: 1, GroupID: 0x0202, GroupKeySetID: 9}); err != nil {
		t.Fatalf("mapping to a missing key set after the upgrade: %v", err)
	}
	if err := s.RemoveFabric(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.ListGroupKeyMappings(ctx, 1); len(got) != 0 {
		t.Errorf("fabric removal no longer cascades into the rebuilt table: %+v", got)
	}
}

// TestUpgrade_Errors covers the failure branches: a closed database, and a
// rebuild that cannot create its scratch table (the transaction rolls back
// and the legacy table survives untouched).
func TestUpgrade_Errors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	closed := openTestDB(t)
	_ = closed.Close()
	if err := store.Upgrade(ctx, closed, nil); err == nil {
		t.Error("Upgrade on a closed database: want error")
	}

	db := openTestDB(t)
	if _, err := db.ExecContext(ctx, `DROP TABLE matter_group_key_map;`+legacyGroupKeyMapDDL+`
CREATE TABLE matter_group_key_map_rebuild (x INTEGER);`); err != nil {
		t.Fatal(err)
	}
	if err := store.Upgrade(ctx, db, nil); err == nil {
		t.Fatal("Upgrade with an occupied scratch table name: want error")
	}
	var fks int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_foreign_key_list('matter_group_key_map') WHERE "table" = 'matter_group_keys'`).Scan(&fks); err != nil {
		t.Fatal(err)
	}
	if fks == 0 {
		t.Error("a failed rebuild left a half-migrated matter_group_key_map behind")
	}
}

// TestRemoveGroupKeys_StatementFailure covers the in-transaction failure
// branch of the removal: without the key map table the first DELETE fails
// and nothing is committed.
func TestRemoveGroupKeys_StatementFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openTestDB(t)
	s := store.New(db)
	addTestFabric(t, s, 1, 1)
	if err := s.UpsertGroupKeySet(ctx, store.GroupKeySet{FabricIndex: 1, GroupKeySetID: 3, EpochKey0: epochKey(3), EpochStart0: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `DROP TABLE matter_group_key_map`); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveGroupKeySet(ctx, 1, 3); err == nil {
		t.Error("RemoveGroupKeySet without the key map table: want error")
	}
	if _, err := s.GetGroupKeySet(ctx, 1, 3); err != nil {
		t.Errorf("the failed removal committed the key set deletion: %v", err)
	}
	closed := closedStore(t)
	if err := closed.RemoveGroupKeySet(ctx, 1, 3); err == nil {
		t.Error("RemoveGroupKeySet on a closed database: want error")
	}
}

// insertLegacyKeySet writes a key set (epoch key 0 epochKey(id), start 1)
// with the columns every schema step has: the release's Store names v10's
// seal mark, which a database before v10 lacks.
func insertLegacyKeySet(t *testing.T, db *sql.DB, fabricIndex datatype.FabricIndex, id uint16) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), `
INSERT INTO matter_group_keys (fabric_index, group_key_set_id, security_policy, epoch_key_0, epoch_start_0)
VALUES (?, ?, 0, ?, 1)`, fabricIndex, id, epochKey(byte(id))); err != nil {
		t.Fatalf("insert legacy key set %d: %v", id, err)
	}
}

// insertLegacyMapping writes a key-map entry with the columns every schema
// step has: the release's Store names v11's position, which a database
// before v11 lacks.
func insertLegacyMapping(t *testing.T, db *sql.DB, fabricIndex datatype.FabricIndex, groupID datatype.GroupID, keySetID uint16) error {
	t.Helper()
	_, err := db.ExecContext(t.Context(), `
INSERT INTO matter_group_key_map (fabric_index, group_id, group_key_set_id) VALUES (?, ?, ?)`, fabricIndex, groupID, keySetID)
	return err
}

// legacyMappings counts the fabric's key-map entries and returns the set
// of the first, read with the columns every schema step has.
func legacyMappings(t *testing.T, db *sql.DB, fabricIndex datatype.FabricIndex) (n int, firstSet uint16) {
	t.Helper()
	if err := db.QueryRowContext(t.Context(), `SELECT COUNT(*), COALESCE(MIN(group_key_set_id), 0) FROM matter_group_key_map WHERE fabric_index = ?`, fabricIndex).Scan(&n, &firstSet); err != nil {
		t.Fatal(err)
	}
	return n, firstSet
}

// Rows a fabric left behind, because a handle without foreign keys removed
// it, do not stop the rebuild at every start: they go, in every table a
// fabric owns, as they would have with the fabric, and a fabric added at that
// index later does not inherit them. The other fabrics' rows stay.
func TestUpgradeDropsRowsWithoutAFabric(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, err := store.OpenSQLite(filepath.Join(t.TempDir(), "legacy.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, legacyFabricsDDL+legacyGroupKeyMapDDL); err != nil {
		t.Fatal(err)
	}
	for _, fabric := range []datatype.FabricIndex{1, 2} {
		insertLegacyFabric(t, db, fabric, byte(fabric))
		insertLegacyKeySet(t, db, fabric, 5)
		if err := insertLegacyMapping(t, db, fabric, 0x0101, 5); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		`CREATE TABLE matter_server_subscriptions (subscription_id INTEGER PRIMARY KEY, fabric_index INTEGER NOT NULL, peer_node_id BLOB NOT NULL, payload BLOB NOT NULL, updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP)`,
		`INSERT INTO matter_server_subscriptions (subscription_id, fabric_index, peer_node_id, payload) VALUES (7, 1, x'01', x'01'), (8, 2, x'01', x'01')`,
		"PRAGMA foreign_keys = 0", "DELETE FROM matter_fabrics WHERE fabric_index = 2", "PRAGMA foreign_keys = 1",
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	var logged bytes.Buffer
	for range 2 {
		if err := store.Apply(ctx, db, slog.New(slog.NewTextHandler(&logged, nil))); err != nil {
			t.Fatalf("Apply: %v", err)
		}
	}
	if n := strings.Count(logged.String(), "matter.store.orphans.deleted"); n != 2 { // the mappings go with their key sets
		t.Errorf("%d of 2 tables named in the log given: %s", n, &logged)
	}
	for _, table := range []string{"matter_group_key_map", "matter_group_keys", "matter_server_subscriptions"} {
		for fabric, want := range map[int]int{1: 1, 2: 0} {
			var n int
			if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table+` WHERE fabric_index = ?`, fabric).Scan(&n); err != nil || n != want {
				t.Errorf("%s holds %d rows of fabric %d, %v; want %d", table, n, fabric, err, want)
			}
		}
	}
}
