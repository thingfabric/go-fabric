// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store_test

import (
	"database/sql"
	"path/filepath"
	"testing"

	"thingfabric.dev/go-fabric/store"
)

// Inspect tells a database an earlier start set up from one that only has a
// file, or tables a migration tool made, and writes nothing. A store that was
// erased is one that was set up; so is one of a release before the schema
// version was stamped.
func TestInspect(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	migrated := func(t *testing.T, db *sql.DB) {
		t.Helper()
		for _, m := range store.Migrations() {
			if _, err := db.Exec(m.Up); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, tc := range []struct {
		name string
		lay  func(t *testing.T, db *sql.DB)
		want bool
	}{
		{"an empty file", func(*testing.T, *sql.DB) {}, false},
		{"tables alone", migrated, false},
		{"of a release without the stamp", func(t *testing.T, db *sql.DB) {
			t.Helper()
			migrated(t, db)
			if err := store.New(db).SetSetting(ctx, store.SettingUniqueID, "x"); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"applied", func(t *testing.T, db *sql.DB) {
			t.Helper()
			if err := store.Apply(ctx, db, nil); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"erased", func(t *testing.T, db *sql.DB) {
			t.Helper()
			if err := store.Apply(ctx, db, nil); err != nil {
				t.Fatal(err)
			}
			if err := store.New(db).Erase(ctx, nil); err != nil {
				t.Fatal(err)
			}
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "i.db")
			db, err := store.OpenSQLite(path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			tc.lay(t, db)
			version := func() (v int) {
				if err := db.QueryRow(`PRAGMA schema_version`).Scan(&v); err != nil {
					t.Fatal(err)
				}
				return v
			}
			before := version()
			got, err := store.Inspect(ctx, db)
			if err != nil || got != (store.State{Path: path, Initialized: tc.want}) {
				t.Errorf("Inspect = %+v, %v, want %v at %s", got, err, tc.want, path)
			}
			if version() != before {
				t.Error("Inspect changed the schema")
			}
		})
	}
	db := openTestDB(t)
	_ = db.Close()
	if _, err := store.Inspect(ctx, db); err == nil {
		t.Error("Inspect on a closed handle: no error")
	}
}
