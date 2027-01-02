// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store_test

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"thingfabric.dev/go-fabric/controller/client/sqlstore"
	"thingfabric.dev/go-fabric/endpoint/sqlitestore"
	"thingfabric.dev/go-fabric/store"
)

// readOnlyStore is a database with every schema of the module applied, on a
// medium that takes no write until writable is called.
func readOnlyStore(t *testing.T) (path string, writable func()) {
	t.Helper()
	dir := t.TempDir()
	path = filepath.Join(dir, "matter.db")
	db, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	applyAll(t, db)
	if err := store.New(db).SetMetadataCounter(t.Context(), "kept", 7); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	mode := func(file, directory os.FileMode) {
		for p, m := range map[string]os.FileMode{path: file, path + ".lock": file, dir: directory} {
			if err := os.Chmod(p, m); err != nil {
				t.Fatal(err)
			}
		}
	}
	mode(0o400, 0o500)
	t.Cleanup(func() { mode(0o600, 0o700) })
	if f, err := os.OpenFile(path, os.O_RDWR, 0); err == nil {
		_ = f.Close()
		t.Fatal("the medium takes writes: the file mode does not bind this user, run the test as another than root")
	}
	return path, func() { mode(0o600, 0o700) }
}

func applyAll(t *testing.T, db *sql.DB) {
	t.Helper()
	if err := store.Apply(t.Context(), db, nil); err != nil {
		t.Errorf("store.Apply: %v", err)
	}
	if err := sqlitestore.Apply(t.Context(), db); err != nil {
		t.Errorf("sqlitestore.Apply: %v", err)
	}
	if err := sqlstore.Apply(t.Context(), db, nil); err != nil {
		t.Errorf("sqlstore.Apply: %v", err)
	}
}

// A store whose schema is current opens on a medium that takes no write, and
// what it holds is read. Once the medium takes writes again, the same handle
// writes: a connection SQLite had to open read-only is not kept.
func TestACurrentStoreOpensWithoutAWrite(t *testing.T) {
	path, writable := readOnlyStore(t)
	db, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	applyAll(t, db)
	st := store.New(db)
	if v, ok, err := st.GetMetadataCounter(t.Context(), "kept"); err != nil || !ok || v != 7 {
		t.Errorf("the stored counter = %d, %v, %v, want 7", v, ok, err)
	}
	if err := st.SetMetadataCounter(t.Context(), "kept", 8); err == nil {
		t.Error("a write on the read-only medium reported success")
	}
	writable()
	if err := st.SetMetadataCounter(t.Context(), "kept", 9); err != nil {
		t.Errorf("a write once the medium takes writes again: %v", err)
	}
	if v, _, err := st.GetMetadataCounter(t.Context(), "kept"); err != nil || v != 9 {
		t.Errorf("the counter = %d, %v, want 9", v, err)
	}
}
