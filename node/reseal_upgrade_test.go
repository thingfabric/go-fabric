// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"bytes"
	"errors"
	"path/filepath"
	"testing"

	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
)

// resealSealer is an AES-GCM sealer under a key of 32 bytes b.
func resealSealer(t *testing.T, b byte) store.Sealer {
	t.Helper()
	s, err := store.NewAESGCMSealer(bytes.Repeat([]byte{b}, 32))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// resealFile runs node.Reseal on the file at path.
func resealFile(t *testing.T, path string, old, next store.Sealer) error {
	t.Helper()
	db, err := store.OpenSQLite(path, "synchronous(OFF)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	return node.Reseal(t.Context(), db, old, next)
}

// A key rotation may be the first thing an updated host does with the database of an
// earlier release: Reseal brings the schema up itself, and a node under the new key has
// everything the release stored. Under another old key it fails, and the node under the
// right one has everything still. A database in clear is refused and stays readable.
func TestResealOfAReleasedDatabase(t *testing.T) {
	t.Parallel()
	sealed := 0
	for _, fx := range upgradeFixtures(t) {
		old := fx.sealer(t)
		if old != nil {
			sealed++
		}
		t.Run(fx.name, func(t *testing.T) {
			t.Parallel()
			next := resealSealer(t, 9)
			refused := fx.copyTo(t)
			if err := resealFile(t, refused, resealSealer(t, 8), next); !errors.Is(err, node.ErrUnseal) {
				t.Errorf("Reseal from another key = %v, want ErrUnseal", err)
			}
			fx.holdsInStore(t, refused, old)
			if old == nil {
				return
			}
			path := fx.copyTo(t)
			if err := resealFile(t, path, old, next); err != nil {
				t.Fatalf("Reseal: %v", err)
			}
			if _, err := store.NewSealed(t.Context(), openSQLite(t, path), old); !errors.Is(err, store.ErrUnseal) {
				t.Errorf("the store opens under the old key: %v", err)
			}
			fx.holdsInFile(t, path, next)
		})
	}
	if sealed == 0 {
		t.Error("no fixture is sealed")
	}
}

// Reseal of a database that holds no store, such as the file a mistyped path created, is
// refused and leaves it empty; one a newer release wrote is refused as it is.
func TestResealRefusesWhatIsNoStoreOfIts(t *testing.T) {
	t.Parallel()
	tables := func(path string) (n int) {
		t.Helper()
		if err := openSQLite(t, path).QueryRow(`SELECT COUNT(*) FROM sqlite_schema`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	empty := filepath.Join(t.TempDir(), "other.db")
	if err := resealFile(t, empty, resealSealer(t, 8), resealSealer(t, 9)); !errors.Is(err, store.ErrNoStore) {
		t.Errorf("Reseal of an empty database = %v, want ErrNoStore", err)
	}
	if n := tables(empty); n != 0 {
		t.Errorf("the refused Reseal made %d tables", n)
	}
	for _, fx := range upgradeFixtures(t) {
		if fx.name != "v0.23.0-sealed" {
			continue
		}
		path := fx.copyTo(t)
		before := tables(path)
		if _, err := openSQLite(t, path).Exec(`INSERT OR REPLACE INTO matter_metadata (key, value) VALUES ('store.schema_version', 9999)`); err != nil {
			t.Fatal(err)
		}
		if err := resealFile(t, path, fx.sealer(t), resealSealer(t, 9)); !errors.Is(err, store.ErrSchemaNewer) {
			t.Errorf("Reseal of a newer database = %v, want ErrSchemaNewer", err)
		}
		if n := tables(path); n != before {
			t.Errorf("the refused database has %d tables, and had %d", n, before)
		}
	}
}
