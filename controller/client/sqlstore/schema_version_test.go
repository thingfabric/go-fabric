// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package sqlstore_test

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/controller/client/sqlstore"
	"thingfabric.dev/go-fabric/store"
)

// A schema change is a migration, and the version moves with it.
func TestSchemaVersionCountsTheMigrations(t *testing.T) {
	if n := len(sqlstore.Migrations()); n != sqlstore.SchemaVersion {
		t.Errorf("SchemaVersion = %d with %d migrations", sqlstore.SchemaVersion, n)
	}
}

// Every way to the current schema leaves the registry stamped with its
// version, and a registry stamped higher is refused before anything is
// written.
func TestRegistrySchemaStamp(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	open := func(t *testing.T) *sql.DB {
		t.Helper()
		db, err := store.OpenSQLite(filepath.Join(t.TempDir(), "r.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	stamp := func(t *testing.T, db *sql.DB) (v int) {
		t.Helper()
		if err := db.QueryRow(`SELECT value FROM matter_client_metadata WHERE key = 'sqlstore.schema_version'`).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	for steps := range len(sqlstore.Migrations()) + 1 {
		db := open(t)
		for _, m := range sqlstore.Migrations()[:steps] {
			if _, err := db.Exec(m.Up); err != nil {
				t.Fatal(err)
			}
		}
		if err := sqlstore.Apply(ctx, db, nil); err != nil {
			t.Fatalf("after %d steps: %v", steps, err)
		}
		if v := stamp(t, db); v != sqlstore.SchemaVersion {
			t.Errorf("after %d steps the stamp is %d, want %d", steps, v, sqlstore.SchemaVersion)
		}
	}
	db := open(t)
	if err := sqlstore.CheckSchema(ctx, db); err != nil {
		t.Errorf("CheckSchema of an empty database: %v", err)
	}
	if err := sqlstore.Apply(ctx, db, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE matter_client_metadata SET value = value + 1 WHERE key = 'sqlstore.schema_version'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP TABLE matter_client_entries`); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"Apply": sqlstore.Apply(ctx, db, nil), "Upgrade": sqlstore.Upgrade(ctx, db, nil), "CheckSchema": sqlstore.CheckSchema(ctx, db),
	} {
		if !errors.Is(err, store.ErrSchemaNewer) {
			t.Errorf("%s = %v, want ErrSchemaNewer", name, err)
		}
	}
	var tables int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_schema WHERE name = 'matter_client_entries'`).Scan(&tables); err != nil || tables != 0 {
		t.Errorf("the refused registry was written (%d, %v)", tables, err)
	}
	closed := open(t)
	_ = closed.Close()
	if err := sqlstore.CheckSchema(ctx, closed); err == nil || !strings.Contains(err.Error(), "schema version") {
		t.Errorf("CheckSchema on a closed handle = %v", err)
	}
}
