// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"bytes"
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/store/memstore"
)

// TestGroupKeyManagementVersionSteps holds by how much each way of changing
// key sets and the GroupKeyMap advances the DataVersion, when it moves
// something and when the state is so already. Fabric 1 has the key set 0x42
// and the group 0x101 mapped to it.
func TestGroupKeyManagementVersionSteps(t *testing.T) {
	t.Parallel()
	const f datatype.FabricIndex = 1
	key := bytes.Repeat([]byte{7}, 16)
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: f})
	write := func(id uint16, k []byte, start uint64) func(*GroupKeyManagement) error {
		return func(g *GroupKeyManagement) error {
			none, never := spec.Nullable[[]byte]{Null: true}, spec.Nullable[uint64]{Null: true}
			_, err := g.MatterInvoke(ctx, gkmdef.CmdKeySetWrite, gkmdef.KeySetWriteRequest{GroupKeySet: gkmdef.GroupKeySetStruct{
				GroupKeySetId: id, EpochKey0: spec.ValueOf(k), EpochStartTime0: spec.ValueOf(start),
				EpochKey1: none, EpochStartTime1: never, EpochKey2: none, EpochStartTime2: never,
			}})
			return err
		}
	}
	mapped := func(set uint16) func(*GroupKeyManagement) error {
		return func(g *GroupKeyManagement) error {
			_, err := g.MatterWrite(ctx, gkmdef.AttrGroupKeyMap, []gkmdef.GroupKeyMapStruct{{GroupId: 0x101, GroupKeySetId: set}})
			return err
		}
	}
	for name, tc := range map[string]struct {
		op    func(*GroupKeyManagement) error
		moved uint32
	}{
		"KeySetWrite, a new set":       {write(0x43, key, 5), 1},
		"KeySetWrite, another key":     {write(0x42, make([]byte, 16), 5), 1},
		"KeySetWrite, the set as held": {write(0x42, key, 5), 0},
		"KeySetRemove": {func(g *GroupKeyManagement) error {
			_, err := g.MatterInvoke(ctx, gkmdef.CmdKeySetRemove, gkmdef.KeySetRemoveRequest{GroupKeySetId: 0x42})
			return err
		}, 1},
		"GroupKeyMap, another set":           {mapped(0x43), 1},
		"GroupKeyMap, as held":               {mapped(0x42), 0},
		"Groupcast, the key set as held":     {func(g *GroupKeyManagement) error { return g.createKeySetForGroupcast(ctx, f, 0x44, key) }, 0},
		"Groupcast, a mapping as held":       {func(g *GroupKeyManagement) error { return g.setGroupKeyMapping(ctx, f, 0x101, 0x42) }, 0},
		"Groupcast, another mapping":         {func(g *GroupKeyManagement) error { return g.setGroupKeyMapping(ctx, f, 0x102, 0x42) }, 1},
		"Groupcast, unmap":                   {func(g *GroupKeyManagement) error { return g.removeGroupKeyMapping(ctx, f, 0x101) }, 1},
		"Groupcast, unmap an unmapped group": {func(g *GroupKeyManagement) error { return g.removeGroupKeyMapping(ctx, f, 0x1FF) }, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := memstore.New()
			if _, err := st.AddFabric(ctx, store.FabricRecord{FabricIndex: f, FabricID: 1}); err != nil {
				t.Fatal(err)
			}
			g, err := NewGroupKeyManagement(GroupKeyMgmtConfig{Version: versiontest.Profile(), Store: st})
			if err != nil {
				t.Fatal(err)
			}
			for _, setup := range []func(*GroupKeyManagement) error{
				write(0x42, key, 5), mapped(0x42),
				func(g *GroupKeyManagement) error { return g.createKeySetForGroupcast(ctx, f, 0x44, key) },
			} {
				if err := setup(g); err != nil {
					t.Fatal(err)
				}
			}
			version := g.MatterDataVersion()
			if err := tc.op(g); err != nil {
				t.Fatal(err)
			}
			if got := uint32(g.MatterDataVersion() - version); got != tc.moved {
				t.Errorf("DataVersion moved by %d, want %d", got, tc.moved)
			}
		})
	}
}
