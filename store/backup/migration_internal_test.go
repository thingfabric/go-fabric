// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package backup

import (
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "thingfabric.dev/go-fabric/controller/client/sqlstore" // a program that migrates the registry too
	"thingfabric.dev/go-fabric/internal/smalldisk"
	"thingfabric.dev/go-fabric/store"
)

// unpack writes the database of a released version to file.
func unpack(t *testing.T, fixture, file string) {
	t.Helper()
	f, err := os.Open(filepath.Join("..", "..", filepath.FromSlash(fixture)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(z)
	if err != nil {
		t.Fatal(err)
	}
	write(t, file, string(b))
}

func fabrics(t *testing.T, file string) (n int) {
	t.Helper()
	db := openStore(t, file)
	defer func() { _ = db.Close() }()
	if err := db.QueryRow(`SELECT COUNT(*) FROM matter_fabrics`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func migrate(t *testing.T, file string) {
	t.Helper()
	db := openStore(t, file)
	defer func() { _ = db.Close() }()
	if err := store.Apply(t.Context(), db, nil); err != nil {
		t.Fatal(err)
	}
}

// Before a start migrates a store, one whole copy of it lies in the directory, under a
// name that says its schema; a store that is current gets none.
func TestACopyBeforeAMigration(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := filepath.Join(dir, node)
	unpack(t, "node/testdata/upgrade/v0.24.0-clear.db.gz", file)
	want := fabrics(t, file)
	_, got := mustBegin(t, dir, one)
	if got[0].CopyErr != nil || !strings.HasPrefix(got[0].Copy, filepath.Join(BeforeMigration, node, "store-")) {
		t.Fatalf("decision %+v, want a copy", got[0])
	}
	copied := filepath.Join(dir, got[0].Copy)
	if info, err := os.Stat(copied); err != nil || info.Mode().Perm()&0o077 != 0 {
		t.Errorf("the copy is %v, %v, want it its owner's alone", info, err)
	}
	before := read(t, copied)

	// Cut in the middle of the migration, the store is no more the one of before.
	db := openStore(t, file)
	if _, err := db.Exec(`CREATE TABLE half_way (x)`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	d, got := mustBegin(t, dir, one)
	if got[0].Copy == "" || read(t, copied) != before {
		t.Errorf("the start after a cut migration replaced the copy (%+v)", got[0])
	}
	migrate(t, file)
	opened(t, d, node)
	if _, got = mustBegin(t, dir, one); got[0].Copy != "" || got[0].CopyErr != nil || read(t, copied) != before {
		t.Errorf("a start on a current store: %+v", got[0])
	}
	if n := fabrics(t, copied); n != want || n == 0 {
		t.Errorf("the copy has %d fabrics, want the %d of the store", n, want)
	}

	// The next migration replaces it.
	unpack(t, "node/testdata/upgrade/v0.1.0-clear.db.gz", file)
	if _, got = mustBegin(t, dir, one); got[0].Copy == "" || read(t, filepath.Join(dir, got[0].Copy)) == before {
		t.Errorf("the copy of the second migration: %+v", got[0])
	}
	if err := d.Forget(node); err != nil {
		t.Fatal(err)
	}
	if isThere(t, filepath.Join(dir, BeforeMigration, node)) {
		t.Error("a copy is there after Forget")
	}
}

// A store the former release went on with after a first attempt gets a copy of what it
// holds now; one a migration was cut short on keeps the copy of before beside it.
func TestACopyIsOfTheStateBeforeTheMigration(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := filepath.Join(dir, node)
	unpack(t, "node/testdata/upgrade/v0.24.0-clear.db.gz", file)
	run := func(stmt string) {
		t.Helper()
		db := openStore(t, file)
		defer func() { _ = db.Close() }()
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	has := func(copied, value string) bool {
		t.Helper()
		db := openStore(t, filepath.Join(dir, copied))
		defer func() { _ = db.Close() }()
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM matter_settings WHERE key = 'host.value' AND value = ?`, value).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 1
	}
	mustBegin(t, dir, one)
	run(`INSERT INTO matter_settings (key, value) VALUES ('host.value', 'paired since')`)
	_, got := mustBegin(t, dir, one)
	first := got[0].Copy
	if got[0].CopyErr != nil || !has(first, "paired since") {
		t.Fatalf("the copy of the second attempt %q lacks what was written since (%v)", first, got[0].CopyErr)
	}
	run(`CREATE TABLE half_way (x)`)
	run(`UPDATE matter_settings SET value = 'later' WHERE key = 'host.value'`)
	_, got = mustBegin(t, dir, one)
	if got[0].Copy == first || !has(got[0].Copy, "later") || !has(first, "paired since") {
		t.Errorf("a migration was cut short: the copies are %q and %q", first, got[0].Copy)
	}
	second := got[0].Copy
	if _, got = mustBegin(t, dir, one); got[0].Copy != second {
		t.Errorf("a start that changed nothing made the copy %q", got[0].Copy)
	}
}

// The registry of a controller has a schema of its own, which the name says too.
func TestACopyNamesBothSchemas(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	unpack(t, "controller/testdata/upgrade/v0.37.0-clear.db.gz", filepath.Join(dir, node))
	_, got := mustBegin(t, dir, one)
	if name := filepath.Base(got[0].Copy); !strings.Contains(name, "store-") || !strings.Contains(name, ".registry-") {
		t.Errorf("the copy is %q (%v), want both schemas in its name", got[0].Copy, got[0].CopyErr)
	}
}

// Where the disk has no room for the copy, the host learns of it and the store is
// migrated all the same.
func TestAMigrationWithoutRoomForTheCopy(t *testing.T) {
	t.Parallel()
	disk := smalldisk.New(t)
	file := filepath.Join(disk.Dir, node)
	unpack(t, "node/testdata/upgrade/v0.24.0-clear.db.gz", file)
	size := int64(len(read(t, file)))
	// Room for the migration, and not for the copy beside it.
	reserve := filepath.Join(disk.Dir, "reserve")
	write(t, reserve, strings.Repeat("x", int(size+size/2)))
	disk.Fill()
	if err := os.Remove(reserve); err != nil {
		t.Fatal(err)
	}
	_, got, err := Begin(t.Context(), disk.Dir, Set{Stores: []Store{{Name: node}}})
	if err != nil || got[0].CopyErr == nil || got[0].Copy != "" || got[0].Err != nil {
		t.Fatalf("Begin = %+v, %v, want the missing copy told and no other error", got, err)
	}
	migrate(t, file)
	if fabrics(t, file) == 0 {
		t.Error("the migrated store has no fabric")
	}
}
