// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package store_test

// A port of matter.js packages/protocol/test/fabric/FabricManagerTest.ts at
// 2fc8945be: adding, persisting and removing a fabric, and the next fabric
// index the fabric table allocates.
//
// matter.js FabricManager.allocateFabricIndex hands out the index and
// advances its counter; the Go fabric table allocates inside AddFabric with
// index 0, so "the next index" is the index the next auto-assigned AddFabric
// receives. TestFabric({ fabrics }) is an AddFabric, fabric.delete a
// RemoveFabric.

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	store "thingfabric.dev/go-fabric/store"
)

// fabricManagerTable is a fabric table whose fabrics get distinct keys.
type fabricManagerTable struct {
	t    *testing.T
	s    *store.Store
	seed byte
}

func newFabricManagerTable(t *testing.T) *fabricManagerTable {
	t.Helper()
	return &fabricManagerTable{t: t, s: store.New(openTestDB(t))}
}

// add is TestFabric({ fabrics }): it allocates the next index and adds a
// fabric there.
func (f *fabricManagerTable) add() (datatype.FabricIndex, error) {
	f.t.Helper()
	f.seed++
	return f.s.AddFabric(context.Background(), newFabricRecord(0, f.seed))
}

func (f *fabricManagerTable) mustAdd() datatype.FabricIndex {
	f.t.Helper()
	idx, err := f.add()
	if err != nil {
		f.t.Fatalf("AddFabric: %v", err)
	}
	return idx
}

func (f *fabricManagerTable) remove(idx datatype.FabricIndex) {
	f.t.Helper()
	if err := f.s.RemoveFabric(context.Background(), idx); err != nil {
		f.t.Fatalf("RemoveFabric(%d): %v", idx, err)
	}
}

// fill adds fabrics 1..254 (FabricManagerTest.ts:389-391).
func (f *fabricManagerTable) fill() {
	f.t.Helper()
	for range 254 {
		f.mustAdd()
	}
}

func (f *fabricManagerTable) wantNext(want uint8) {
	f.t.Helper()
	if got := f.mustAdd(); got != datatype.FabricIndex(want) {
		f.t.Fatalf("allocateFabricIndex() = %d, want %d", got, want)
	}
}

// TestFabricManagerAddPersistRemove ports the cases that add a fabric, find it
// again after a restart, and remove it (FabricManagerTest.ts:85-169). The Go
// table writes a fabric when it is added, so the half of "add a new fabric
// (but not persist directly)" that finds the storage empty has no counterpart.
func TestFabricManagerAddPersistRemove(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "matter.db")
	open := func() (*store.Store, func()) {
		db, err := store.OpenSQLite(path, walMode)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Apply(ctx, db, nil); err != nil {
			t.Fatal(err)
		}
		return store.New(db), func() {
			if err := db.Close(); err != nil {
				t.Error(err)
			}
		}
	}
	mustList := func(s *store.Store, when string, want ...store.FabricRecord) {
		t.Helper()
		got, err := s.ListFabrics(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != len(want) {
			t.Fatalf("%s: %d fabrics, want %d", when, len(got), len(want))
		}
		for i := range want {
			g, w := got[i], want[i]
			if g.FabricIndex != w.FabricIndex || g.FabricID != w.FabricID || g.NodeID != w.NodeID || g.VendorID != w.VendorID ||
				g.Label != w.Label || g.CompressedID != w.CompressedID || !bytes.Equal(g.RootPublicKey, w.RootPublicKey) {
				t.Errorf("%s: fabric %+v, want %+v", when, g, w)
			}
		}
	}

	s, closeDB := open()
	rec := newFabricRecord(1, 7)
	if _, err := s.AddFabric(ctx, rec); err != nil {
		t.Fatal(err)
	}
	mustList(s, "add a new fabric", rec)
	if _, err := s.AddFabric(ctx, newFabricRecord(1, 8)); err == nil {
		t.Error("adding a fabric with same index twice: no error")
	}
	mustList(s, "adding a fabric with same index twice", rec)
	closeDB()

	s, closeDB = open()
	defer closeDB()
	mustList(s, "restore a fabric from storage", rec)
	if err := s.RemoveFabric(ctx, rec.FabricIndex); err != nil {
		t.Fatal(err)
	}
	mustList(s, "remove an added fabric")
}

func TestFabricManagerDetermineNextFabricIndex(t *testing.T) {
	t.Parallel()

	t.Run("get next fabric index initially", func(t *testing.T) {
		t.Parallel()
		newFabricManagerTable(t).wantNext(1)
	})

	t.Run("get next fabric index after adding fabric", func(t *testing.T) {
		t.Parallel()
		f := newFabricManagerTable(t)
		f.mustAdd()
		f.wantNext(2)
	})

	t.Run("get next fabric index after adding fabric and removing it", func(t *testing.T) {
		t.Parallel()
		f := newFabricManagerTable(t)
		f.remove(f.mustAdd())
		f.wantNext(2)
	})

	t.Run("get next fabric index after adding fabric and revoking it", func(t *testing.T) {
		t.Parallel()
		f := newFabricManagerTable(t)
		f.remove(f.mustAdd())
		f.wantNext(2)
	})

	t.Run("get jumps over one fabric index after adding fabric and revoking it", func(t *testing.T) {
		t.Parallel()
		f := newFabricManagerTable(t)
		first := f.mustAdd() // index 1
		f.mustAdd()          // index 2
		f.remove(first)
		f.wantNext(3)
	})

	t.Run("it find first open slot for next index", func(t *testing.T) {
		t.Parallel()
		f := newFabricManagerTable(t)
		f.fill()
		f.remove(100)
		f.wantNext(100)
	})

	t.Run("it find first open slot for next index id including overflow", func(t *testing.T) {
		t.Parallel()
		f := newFabricManagerTable(t)
		f.fill()
		f.remove(1)
		f.wantNext(1)
	})

	t.Run("throws when table is full", func(t *testing.T) {
		t.Parallel()
		f := newFabricManagerTable(t)
		f.fill()
		if idx, err := f.add(); !errors.Is(err, store.ErrFabricExhausted) {
			t.Fatalf("allocateFabricIndex() = %d, %v; want FabricTableFullError (ErrFabricExhausted)", idx, err)
		}
	})
}
