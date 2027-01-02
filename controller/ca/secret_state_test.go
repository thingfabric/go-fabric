// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package ca_test

import (
	"os"
	"path/filepath"
	"testing"

	"thingfabric.dev/go-fabric/controller/ca"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/store/backup"
)

// Once a signer keeps the root key, no copy store/backup made before holds it: one without
// the key stays.
func TestNoCopyKeepsARootKeyThatLeftTheStore(t *testing.T) {
	t.Parallel()
	const name = "controller.db"
	dir := t.TempDir()
	save := func(file string, private []byte) {
		t.Helper()
		db, err := store.OpenSQLite(file, "journal_mode(WAL)")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Apply(t.Context(), db, nil); err != nil {
			t.Fatal(err)
		}
		if err := (ca.SettingStore{Settings: store.New(db)}).Save(t.Context(), ca.Stored{RootKeyPair: &ca.KeyPair{PublicKey: []byte("public"), PrivateKey: private}}); err != nil {
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
	begin := func() backup.Decision {
		t.Helper()
		_, got, err := backup.Begin(t.Context(), dir, backup.Set{Stores: []backup.Store{{Name: name}}})
		if err != nil {
			t.Fatal(err)
		}
		return got[0]
	}
	folder := filepath.Join(dir, backup.BeforeMigration, name)
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	with, without := filepath.Join(folder, "store-v1.db"), filepath.Join(folder, "store-v2.db")
	save(with, []byte("private"))
	save(without, nil)
	save(filepath.Join(dir, name), []byte("private"))
	if got := begin(); len(got.Dropped) != 0 || got.DropErr != nil {
		t.Errorf("while the store has the key: dropped %v, %v", got.Dropped, got.DropErr)
	}
	save(filepath.Join(dir, name), nil)
	if got := begin(); len(got.Dropped) != 1 || filepath.Join(dir, got.Dropped[0]) != with || got.DropErr != nil {
		t.Errorf("the key has left the store: dropped %v, %v, want %s", got.Dropped, got.DropErr, with)
	}
	if _, err := os.Stat(without); err != nil {
		t.Error(err)
	}
}
