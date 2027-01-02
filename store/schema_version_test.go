// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store_test

import (
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/store"
)

// TestSchemaVersionCountsTheMigrations: the stamp is the number of
// migrations, so a new migration moves it.
func TestSchemaVersionCountsTheMigrations(t *testing.T) {
	if got := len(store.Migrations()); got != store.SchemaVersion {
		t.Fatalf("SchemaVersion %d, %d migrations", store.SchemaVersion, got)
	}
}

// TestApplyStampsAndRefusesANewerSchema: Apply stamps the version; a
// database stamped higher is refused by Apply and Upgrade with
// ErrSchemaNewer; the stamp of an earlier version is raised.
func TestApplyStampsAndRefusesANewerSchema(t *testing.T) {
	ctx := t.Context()
	db, err := store.OpenSQLite(filepath.Join(t.TempDir(), "matter.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Apply(ctx, db, nil); err != nil {
		t.Fatal(err)
	}
	stamp := func() int {
		var v int
		if err := db.QueryRowContext(ctx, `SELECT value FROM matter_metadata WHERE key = 'store.schema_version'`).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if got := stamp(); got != store.SchemaVersion {
		t.Fatalf("stamp %d", got)
	}
	if _, err := db.ExecContext(ctx, `UPDATE matter_metadata SET value = ? WHERE key = 'store.schema_version'`, store.SchemaVersion+1); err != nil {
		t.Fatal(err)
	}
	for name, run := range map[string]func() error{
		"Apply":   func() error { return store.Apply(ctx, db, nil) },
		"Upgrade": func() error { return store.Upgrade(ctx, db, nil) },
	} {
		err := run()
		if !errors.Is(err, store.ErrSchemaNewer) {
			t.Fatalf("%s: %v", name, err)
		}
		if want := "schema version " + strconv.Itoa(store.SchemaVersion+1); !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: %v lacks %q", name, err, want)
		}
	}
	if _, err := db.ExecContext(ctx, `UPDATE matter_metadata SET value = 3 WHERE key = 'store.schema_version'`); err != nil {
		t.Fatal(err)
	}
	if err := store.Upgrade(ctx, db, nil); err != nil {
		t.Fatal(err)
	}
	if got := stamp(); got != store.SchemaVersion {
		t.Fatalf("stamp after upgrade %d", got)
	}
}

// TestSchemaStampUnreadable: a stamp that is no number fails Apply with
// the read, never as a newer schema.
func TestSchemaStampUnreadable(t *testing.T) {
	ctx := t.Context()
	db, err := store.OpenSQLite(filepath.Join(t.TempDir(), "matter.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Apply(ctx, db, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE matter_metadata SET value = 'not a number' WHERE key = 'store.schema_version'`); err != nil {
		t.Fatal(err)
	}
	err = store.Apply(ctx, db, nil)
	if err == nil || errors.Is(err, store.ErrSchemaNewer) || !strings.Contains(err.Error(), "read the schema version") {
		t.Fatalf("Apply: %v", err)
	}
}

// TestSchemaStampUnwritable: a stamp that cannot be written fails Upgrade
// with the cause — the database is not left looking current.
func TestSchemaStampUnwritable(t *testing.T) {
	ctx := t.Context()
	db, err := store.OpenSQLite(filepath.Join(t.TempDir(), "matter.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Apply(ctx, db, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE matter_metadata SET value = value - 1 WHERE key = 'store.schema_version'`); err != nil {
		t.Fatal(err)
	}
	// INSERT OR REPLACE deletes the old row first; refuse that.
	if _, err := db.ExecContext(ctx, `CREATE TRIGGER no_stamp BEFORE DELETE ON matter_metadata WHEN old.key = 'store.schema_version' BEGIN SELECT RAISE(ABORT, 'stamp frozen'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `CREATE TRIGGER no_stamp_insert BEFORE INSERT ON matter_metadata WHEN new.key = 'store.schema_version' BEGIN SELECT RAISE(ABORT, 'stamp frozen'); END`); err != nil {
		t.Fatal(err)
	}
	err = store.Upgrade(ctx, db, nil)
	if err == nil || !strings.Contains(err.Error(), "stamp the schema version") || !strings.Contains(err.Error(), "stamp frozen") {
		t.Fatalf("Upgrade: %v", err)
	}
}
