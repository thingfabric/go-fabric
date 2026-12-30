// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"errors"
	"slices"
	"testing"

	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/store/memstore"
)

// gkmStoreNoList is a store whose list of fabrics fails, so construction
// marks nothing.
type gkmStoreNoList struct{ GroupStoreFacade }

func (gkmStoreNoList) ListFabrics(context.Context) ([]store.FabricRecord, error) {
	return nil, errors.New("the store is busy")
}

// TestGroupKeyManagementHeldMarkFromReadAndWrite: the GroupKeyMap mark a
// fabric's removal is reported by is set and cleared by a controller's
// read and write and by the Groupcast binding, not only at construction —
// a fabric without rows at construction that writes GroupKeyMap, or is
// bound by setGroupKeyMapping, and is removed is reported; the same fabric
// after it wrote an empty list is not, and is again once it writes rows; a
// fabric seen only by a read (a store whose list of fabrics failed) is
// reported.
func TestGroupKeyManagementHeldMarkFromReadAndWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const (
		f        datatype.FabricIndex = 2
		keySet   uint16               = 0x42
		groupID  datatype.GroupID     = 0x0101
		attrGKM                       = groupKeyMgmtAttrGroupKeyMap
		otherFab uint8                = 1
	)
	rows := []gkmdef.GroupKeyMapStruct{{GroupId: groupID, GroupKeySetId: keySet, FabricIndex: f}}
	wctx := contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: f, FabricFiltered: true})
	newStore := func(t *testing.T) *memstore.Store {
		t.Helper()
		st := memstore.New()
		for _, fi := range []uint8{otherFab, uint8(f)} {
			if _, err := st.AddFabric(ctx, store.FabricRecord{FabricIndex: datatype.FabricIndex(fi), FabricID: datatype.FabricID(0x0FA0 + int(fi)), CompressedID: [8]byte{fi, 2, 3, 4, 5, 6, 7, 8}}); err != nil {
				t.Fatal(err)
			}
		}
		if err := st.UpsertGroupKeySet(ctx, store.GroupKeySet{FabricIndex: f, GroupKeySetID: keySet, EpochKey0: make([]byte, 16), EpochStart0: 1}); err != nil {
			t.Fatal(err)
		}
		return st
	}
	newServer := func(t *testing.T, s GroupStoreFacade) (*GroupKeyManagement, *heardAttrs) {
		t.Helper()
		g, err := NewGroupKeyManagement(GroupKeyMgmtConfig{Version: versiontest.Profile(), Store: s, MaxGroupsPerFabric: 4, MaxGroupKeysPerFabric: 4})
		if err != nil {
			t.Fatal(err)
		}
		return g, threadChangeListener(t, g)
	}
	dropReports := func(t *testing.T, g *GroupKeyManagement, heard *heardAttrs, want []datatype.AttributeID) {
		t.Helper()
		heard.take()
		v0 := g.MatterDataVersion()
		if err := g.MatterDropFabric(ctx, f); err != nil {
			t.Fatal(err)
		}
		if got := heard.take(); !slices.Equal(got, want) {
			t.Errorf("the drop reported %v, want %v", got, want)
		}
		if moved := g.MatterDataVersion() != v0; moved != (len(want) > 0) {
			t.Errorf("the drop moved the DataVersion %t, want %t", moved, len(want) > 0)
		}
	}
	remove := func(t *testing.T, st *memstore.Store) {
		t.Helper()
		if err := st.RemoveFabric(ctx, f); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("written", func(t *testing.T) {
		t.Parallel()
		st := newStore(t)
		g, heard := newServer(t, st)
		if _, err := g.MatterWrite(wctx, attrGKM, rows); err != nil {
			t.Fatal(err)
		}
		remove(t, st)
		dropReports(t, g, heard, []datatype.AttributeID{attrGKM})
	})

	t.Run("emptied, then written again", func(t *testing.T) {
		t.Parallel()
		st := newStore(t)
		g, heard := newServer(t, st)
		if _, err := g.MatterWrite(wctx, attrGKM, rows); err != nil {
			t.Fatal(err)
		}
		if _, err := g.MatterWrite(wctx, attrGKM, []gkmdef.GroupKeyMapStruct{}); err != nil {
			t.Fatal(err)
		}
		// The empty list cleared the mark: nothing shrinks at a drop.
		dropReports(t, g, heard, nil)
		if _, err := g.MatterWrite(wctx, attrGKM, rows); err != nil {
			t.Fatal(err)
		}
		remove(t, st)
		dropReports(t, g, heard, []datatype.AttributeID{attrGKM})
	})

	t.Run("bound by setGroupKeyMapping", func(t *testing.T) {
		t.Parallel()
		st := newStore(t)
		g, heard := newServer(t, st)
		if err := g.setGroupKeyMapping(ctx, f, groupID, keySet); err != nil {
			t.Fatal(err)
		}
		remove(t, st)
		dropReports(t, g, heard, []datatype.AttributeID{attrGKM})
	})

	t.Run("read only", func(t *testing.T) {
		t.Parallel()
		st := newStore(t)
		if err := st.SetGroupKeyMapping(ctx, store.GroupKeyMapping{FabricIndex: f, GroupID: groupID, GroupKeySetID: keySet}); err != nil {
			t.Fatal(err)
		}
		g, heard := newServer(t, gkmStoreNoList{st})
		if _, ok := g.MatterRead(wctx, attrGKM); !ok {
			t.Fatal("the GroupKeyMap read failed")
		}
		remove(t, st)
		dropReports(t, g, heard, []datatype.AttributeID{attrGKM})
	})

	t.Run("read only, unread", func(t *testing.T) {
		t.Parallel()
		// The control: without the read nothing marked the fabric.
		st := newStore(t)
		if err := st.SetGroupKeyMapping(ctx, store.GroupKeyMapping{FabricIndex: f, GroupID: groupID, GroupKeySetID: keySet}); err != nil {
			t.Fatal(err)
		}
		g, heard := newServer(t, gkmStoreNoList{st})
		remove(t, st)
		dropReports(t, g, heard, nil)
	})
}
