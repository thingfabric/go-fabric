// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package storeimage_test

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"path/filepath"
	"testing"

	"thingfabric.dev/go-fabric/internal/storeimage"
	"thingfabric.dev/go-fabric/store"
)

// TestTemplate: the copies hold the schema, share nothing, are made by one run
// of the schemas and never overwrite a file.
func TestTemplate(t *testing.T) {
	t.Parallel()
	runs := 0
	tpl := storeimage.NewTemplate(func(ctx context.Context, db *sql.DB) error { runs++; return store.Apply(ctx, db, nil) })
	ctx, dir := t.Context(), t.TempDir()
	open := func(name string) *sql.DB {
		t.Helper()
		if err := tpl.Create(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
		db, err := store.OpenSQLite(filepath.Join(dir, name), "journal_mode(WAL)")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	a, b := store.New(open("a.db")), store.New(open("b.db"))
	if err := a.SetSetting(ctx, store.Setting("k"), "v"); err != nil {
		t.Fatal(err)
	}
	if v, ok, err := a.GetSetting(ctx, store.Setting("k")); v != "v" || !ok || err != nil {
		t.Errorf("a's setting: %q, %v, %v", v, ok, err)
	}
	if _, ok, err := b.GetSetting(ctx, store.Setting("k")); ok || err != nil {
		t.Errorf("b has a's setting: %v, %v", ok, err)
	}
	if runs != 1 {
		t.Errorf("the schema was applied %d times, want once", runs)
	}
	if err := tpl.Create(filepath.Join(dir, "a.db")); !errors.Is(err, fs.ErrExist) {
		t.Errorf("over a file: %v", err)
	}
}

func TestTemplateReportsARefusedSchema(t *testing.T) {
	t.Parallel()
	refused := errors.New("refused")
	tpl := storeimage.NewTemplate(func(context.Context, *sql.DB) error { return refused })
	if err := tpl.Create(filepath.Join(t.TempDir(), "x.db")); !errors.Is(err, refused) {
		t.Errorf("Create: %v", err)
	}
}

// TestNewAppliesAStoresSchema: a schema whose upgrade takes a logger makes a template
// as one without does.
func TestNewAppliesAStoresSchema(t *testing.T) {
	t.Parallel()
	tpl := storeimage.NewTemplate(storeimage.New(store.Apply))
	path := filepath.Join(t.TempDir(), "x.db")
	if err := tpl.Create(path); err != nil {
		t.Fatal(err)
	}
	db, err := store.OpenSQLite(path, "journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, ok, err := store.New(db).GetSetting(t.Context(), store.Setting("k")); ok || err != nil {
		t.Errorf("a setting of the new store: %v, %v; want none", ok, err)
	}
}
