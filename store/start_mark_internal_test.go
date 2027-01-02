// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/internal/storeseam"
)

// markIn is the mark of the database file at path.
func markIn(t *testing.T, path string) (mark string, can bool) {
	t.Helper()
	db, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	mark, can, err = storeseam.StartMark(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	return mark, can
}

// A snapshot says that it is a copy, a restored store that it was restored, under another
// name each time; the store itself keeps its mark, through an erase too.
func TestTheMarkOfAStoreItsCopiesAndARestore(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	live, snapshot := filepath.Join(dir, "node.db"), filepath.Join(dir, "copy.db")
	db, err := OpenSQLite(live, "journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	if err := Apply(t.Context(), db, nil); err != nil {
		t.Fatal(err)
	}
	if can, err := storeseam.MarkStart(t.Context(), db, "name former"); !can || err != nil {
		t.Fatalf("MarkStart = %t, %v", can, err)
	}
	if err := errors.Join(New(db).Erase(t.Context(), nil), Snapshot(t.Context(), db, snapshot), db.Close()); err != nil {
		t.Fatal(err)
	}
	if mark, _ := markIn(t, live); mark != "name former" {
		t.Errorf("the erased store is marked %q", mark)
	}
	if alone, err := storeseam.StartMarkAlone(t.Context(), live); alone != "name former" || err != nil {
		t.Errorf("the file alone is marked %q, %v", alone, err)
	}
	if mark, _ := markIn(t, snapshot); mark != storeseam.MarkCopy {
		t.Errorf("the snapshot is marked %q", mark)
	}
	seen := map[string]bool{}
	for range 2 {
		if err := Restore(t.Context(), snapshot, live); err != nil {
			t.Fatal(err)
		}
		mark, _ := markIn(t, live)
		if name, ok := strings.CutPrefix(mark, storeseam.MarkRestored+" "); !ok || name == "" || seen[mark] {
			t.Errorf("the restored store is marked %q", mark)
		}
		seen[mark] = true
	}
}

// A database without a place for the mark is copied as it is and has none; one a newer
// release wrote is not marked.
func TestADatabaseThatIsNotMarked(t *testing.T) {
	t.Parallel()
	open := func(t *testing.T, statement string) (*sql.DB, string) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "host.db")
		db, err := OpenSQLite(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		if _, err := db.ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
		return db, path + ".copy"
	}
	db, to := open(t, `CREATE TABLE host (v INTEGER)`)
	if can, err := storeseam.MarkStart(t.Context(), db, "name"); can || err != nil {
		t.Errorf("without settings MarkStart = %t, %v", can, err)
	}
	if err := Snapshot(t.Context(), db, to); err != nil {
		t.Fatal(err)
	}
	if mark, can := markIn(t, to); mark != "" || can {
		t.Errorf("the copy is marked %q, %t", mark, can)
	}

	db, to = open(t, `CREATE TABLE matter_settings (own INTEGER)`)
	if can, err := storeseam.MarkStart(t.Context(), db, "name"); !can || err == nil {
		t.Errorf("over a table of another shape MarkStart = %t, %v", can, err)
	}
	if err := Snapshot(t.Context(), db, to); err == nil {
		t.Error("a copy that cannot be marked was made")
	}
	if left, _ := filepath.Glob(to + "*"); len(left) != 0 {
		t.Errorf("it left %v", left)
	}

	db, _ = open(t, `SELECT 1`)
	if err := Apply(t.Context(), db, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), `UPDATE matter_metadata SET value = value + 1 WHERE key = ?`, metadataKeySchemaVersion); err != nil {
		t.Fatal(err)
	}
	if _, err := storeseam.MarkStart(t.Context(), db, "name"); !errors.Is(err, ErrSchemaNewer) {
		t.Errorf("a newer store: %v, want ErrSchemaNewer", err)
	}
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	if err := New(db).Erase(ended, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("Erase = %v", err)
	}
}
