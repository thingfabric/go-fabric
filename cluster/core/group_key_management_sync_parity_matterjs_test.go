// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/internal/versiontest"
	mstore "thingfabric.dev/go-fabric/store"
)

// gkmSyncCase is a GroupKeyManagement server over a fake store with
// fabrics, and the group state (groups.Manager) it keeps current — the Go
// form of the fabric.groups matter.js's server syncs.
type gkmSyncCase struct {
	t   *testing.T
	fs  *fakeStore
	mgr *groups.Manager
	gkm *core.GroupKeyManagement
}

func newGKMSyncCase(t *testing.T, fabrics int) *gkmSyncCase {
	t.Helper()
	fs := newFakeStore()
	for i := range fabrics {
		if _, err := fs.AddFabric(context.Background(), mstore.FabricRecord{FabricID: datatype.FabricID(0xA + i)}); err != nil {
			t.Fatal(err)
		}
	}
	mgr, err := groups.NewManager(fs, nil)
	if err != nil {
		t.Fatal(err)
	}
	gkm, err := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Version: versiontest.Profile(), Store: fs, Groups: mgr})
	if err != nil {
		t.Fatal(err)
	}
	return &gkmSyncCase{t: t, fs: fs, mgr: mgr, gkm: gkm}
}

func gkmFabricCtx(fabric datatype.FabricIndex) context.Context {
	return contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabric, FabricFiltered: true})
}

func (c *gkmSyncCase) keySetWrite(fabric datatype.FabricIndex, id uint16) {
	c.t.Helper()
	if _, err := c.gkm.MatterInvoke(gkmFabricCtx(fabric), gkmdef.CmdKeySetWrite, validKeySet(id)); err != nil {
		c.t.Fatalf("KeySetWrite %d: %v", id, err)
	}
}

func (c *gkmSyncCase) writeMap(fabric datatype.FabricIndex, entries ...gkmdef.GroupKeyMapStruct) error {
	_, err := c.gkm.MatterWrite(gkmFabricCtx(fabric), gkmdef.AttrGroupKeyMap, entries)
	return err
}

// writeLocal is a write of the node itself: the list of every fabric.
func (c *gkmSyncCase) writeLocal(entries ...gkmdef.GroupKeyMapStruct) {
	c.t.Helper()
	if _, err := c.gkm.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), gkmdef.AttrGroupKeyMap, entries); err != nil {
		c.t.Fatal(err)
	}
}

func (c *gkmSyncCase) mapped(fabric datatype.FabricIndex, group datatype.GroupID) bool {
	c.t.Helper()
	ok, err := c.mgr.HasKeyMapping(context.Background(), fabric, group)
	if err != nil {
		c.t.Fatalf("HasKeyMapping: %v", err)
	}
	return ok
}

func (c *gkmSyncCase) usable(fabric datatype.FabricIndex, group datatype.GroupID) bool {
	c.t.Helper()
	ok, err := c.mgr.HasUsableKey(context.Background(), fabric, group)
	if err != nil {
		c.t.Fatalf("HasUsableKey: %v", err)
	}
	return ok
}

func gkmEntry(group datatype.GroupID, keySet uint16) gkmdef.GroupKeyMapStruct {
	return gkmdef.GroupKeyMapStruct{GroupId: group, GroupKeySetId: keySet}
}

// TestParityMatterJS_GroupKeyManagementSync ports the GroupKeyMap and
// FabricGroups sync cases of matter.js
// packages/node/test/behaviors/group-key-management/GroupKeyManagementServerTest.ts
// that have a Go form. matter.js's local state write of groupKeyMap is
// MatterWrite here, as the node itself where the case is about a local write
// and in the fabric's context elsewhere, and fabric.groups'
// groupKeyIdMap is the group state's HasKeyMapping (HasUsableKey when the
// mapped key set must be installed). A sequence matter.js runs in one
// transaction is a sequence of commands.
func TestParityMatterJS_GroupKeyManagementSync(t *testing.T) {
	t.Parallel()
	const g datatype.GroupID = 0x0101

	t.Run("clears the operational key map of a fabric whose last GroupKeyMap entry a local write removes", func(t *testing.T) {
		t.Parallel()
		c := newGKMSyncCase(t, 1)
		c.keySetWrite(1, 1)
		entry := gkmEntry(g, 1)
		entry.FabricIndex = 1
		c.writeLocal(entry)
		if !c.mapped(1, g) {
			t.Fatal("group 0x0101 not mapped after the write")
		}
		c.writeLocal()
		if c.mapped(1, g) {
			t.Error("group 0x0101 still mapped after the write that removed its entry")
		}
	})

	t.Run("keeps the operational key map of a fabric whose entries a local write keeps", func(t *testing.T) {
		t.Parallel()
		c := newGKMSyncCase(t, 2)
		ofFabric1, ofFabric2 := gkmEntry(g, 1), gkmEntry(g, 1)
		ofFabric1.FabricIndex, ofFabric2.FabricIndex = 1, 2
		c.writeLocal(ofFabric1, ofFabric2)
		if !c.mapped(1, g) || !c.mapped(2, g) {
			t.Fatal("a fabric does not map the group after the write of both entries")
		}
		c.writeLocal(ofFabric1)
		if !c.mapped(1, g) {
			t.Error("fabric 1 lost its mapping when fabric 2's entry was removed")
		}
		if c.mapped(2, g) {
			t.Error("fabric 2 still maps group 0x0101")
		}
	})

	t.Run("refuses group id 0 in GroupKeyMap", func(t *testing.T) {
		t.Parallel()
		c := newGKMSyncCase(t, 1)
		if err := c.writeMap(1, gkmEntry(0, 1)); err == nil {
			t.Fatal("GroupKeyMap write of group 0 succeeded, want refused")
		}
		rows, err := c.fs.ListGroupKeyMappings(context.Background(), 1)
		if err != nil || len(rows) != 0 {
			t.Errorf("GroupKeyMap after the refusal: %v, %v; want empty", rows, err)
		}
	})

	t.Run("keeps an unchanged key set installed when a later commit syncs the fabric", func(t *testing.T) {
		t.Parallel()
		c := newGKMSyncCase(t, 1)
		c.keySetWrite(1, 1)
		if err := c.writeMap(1, gkmEntry(g, 1)); err != nil {
			t.Fatal(err)
		}
		if !c.usable(1, g) {
			t.Error("group 0x0101 has no usable key: key set 1 left the group state at the GroupKeyMap sync")
		}
	})

	t.Run("moves a group to its new key set before removing the old key set", func(t *testing.T) {
		t.Parallel()
		c := newGKMSyncCase(t, 1)
		c.keySetWrite(1, 1)
		if err := c.writeMap(1, gkmEntry(g, 1)); err != nil {
			t.Fatal(err)
		}
		c.keySetWrite(1, 2)
		if err := c.writeMap(1, gkmEntry(g, 2)); err != nil {
			t.Fatal(err)
		}
		if _, err := c.gkm.MatterInvoke(gkmFabricCtx(1), gkmdef.CmdKeySetRemove, gkmdef.KeySetRemoveRequest{GroupKeySetId: 1}); err != nil {
			t.Fatalf("KeySetRemove 1: %v", err)
		}
		if _, err := c.fs.GetGroupKeySet(context.Background(), 1, 1); !errors.Is(err, mstore.ErrGroupKeySetNotFound) {
			t.Errorf("key set 1 after its removal: %v, want not found", err)
		}
		if !c.usable(1, g) {
			t.Error("group 0x0101 has no usable key after the move to key set 2")
		}
	})

	t.Run("keeps entries that other code wrote to the fabric when a commit syncs it", func(t *testing.T) {
		t.Parallel()
		c := newGKMSyncCase(t, 1)
		const foreign datatype.GroupID = 0x0301
		// Other code writes the fabric's groups: a key set 9, its
		// mapping and an endpoint, through the store and the group state.
		ks := validCoreKeySet(9)
		if err := c.fs.UpsertGroupKeySet(context.Background(), mstore.GroupKeySet{
			FabricIndex: 1, GroupKeySetID: 9, SecurityPolicy: mstore.SecurityPolicyTrustFirst,
			EpochKey0: ks.EpochKey0, EpochStart0: ks.EpochStartTime0,
		}); err != nil {
			t.Fatal(err)
		}
		if err := c.fs.SetGroupKeyMapping(context.Background(), mstore.GroupKeyMapping{FabricIndex: 1, GroupID: foreign, GroupKeySetID: 9}); err != nil {
			t.Fatal(err)
		}
		if err := c.mgr.Reload(context.Background(), 1); err != nil {
			t.Fatal(err)
		}
		if err := c.mgr.AddEndpointForGroup(context.Background(), 1, foreign, 1, nil); err != nil {
			t.Fatal(err)
		}

		c.keySetWrite(1, 1)

		if _, err := c.fs.GetGroupKeySet(context.Background(), 1, 9); err != nil {
			t.Errorf("key set 9 after the sync: %v", err)
		}
		if !c.usable(1, foreign) {
			t.Error("group 0x0301 lost its key set 9 at the sync")
		}
		table, err := c.mgr.GroupTable(context.Background(), 1)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, e := range table {
			if e.GroupID == foreign {
				found = len(e.Endpoints) == 1 && e.Endpoints[0] == 1
			}
		}
		if !found {
			t.Errorf("GroupTable %+v: group 0x0301 on endpoint 1 lost at the sync", table)
		}
	})

	t.Run("reads a key set that the same transaction writes and not one it removes", func(t *testing.T) {
		t.Parallel()
		c := newGKMSyncCase(t, 1)
		c.keySetWrite(1, 1)
		got, err := c.gkm.MatterInvoke(gkmFabricCtx(1), gkmdef.CmdKeySetRead, gkmdef.KeySetReadRequest{GroupKeySetId: 1})
		if err != nil {
			t.Fatalf("KeySetRead 1: %v", err)
		}
		resp, ok := got.(gkmdef.KeySetReadResponse)
		if !ok {
			t.Fatalf("KeySetRead response %T", got)
		}
		if resp.GroupKeySet.GroupKeySetId != 1 || !resp.GroupKeySet.EpochKey0.Null {
			t.Errorf("KeySetRead 1 = %+v, want key set 1 with a null EpochKey0", resp.GroupKeySet)
		}
		if _, err := c.gkm.MatterInvoke(gkmFabricCtx(1), gkmdef.CmdKeySetRemove, gkmdef.KeySetRemoveRequest{GroupKeySetId: 1}); err != nil {
			t.Fatalf("KeySetRemove 1: %v", err)
		}
		if _, err := c.gkm.MatterInvoke(gkmFabricCtx(1), gkmdef.CmdKeySetRead, gkmdef.KeySetReadRequest{GroupKeySetId: 1}); gkmStatus(t, err) != contract.StatusNotFound {
			t.Errorf("KeySetRead of the removed key set: %v, want NOT_FOUND", err)
		}
	})
}
