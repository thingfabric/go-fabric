// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"slices"
	"testing"

	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/groups"
	mstore "thingfabric.dev/go-fabric/store"
)

// keyStoreOnly hides every method of the fake store but the
// GroupStoreFacade ones, so the cluster cannot enumerate fabrics through it.
type keyStoreOnly struct{ core.GroupStoreFacade }

func gkmFabricsOf(ctx context.Context, t *testing.T, gkm *core.GroupKeyManagement, attr datatype.AttributeID) []datatype.FabricIndex {
	t.Helper()
	v, ok := gkm.MatterRead(ctx, attr)
	if !ok {
		t.Fatal("read answered ok=false")
	}
	var out []datatype.FabricIndex
	switch x := v.(type) {
	case []gkmdef.GroupKeyMapStruct:
		for _, e := range x {
			out = append(out, e.FabricIndex)
		}
	case []core.GroupInfoMapStruct:
		for _, e := range x {
			out = append(out, e.FabricIndex)
		}
	default:
		t.Fatalf("unexpected value %T", v)
	}
	return out
}

// TestGKMUnfilteredReadsParityMatterJS pins matter.js ListManager
// createProxy for the two fabric-scoped lists: filtered for a
// fabric-filtered read, whole for an unfiltered one — whether the store or
// the group state enumerates the fabrics.
func TestGKMUnfilteredReadsParityMatterJS(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fs := newFakeStore()
	for _, id := range []uint64{0xA, 0xB} {
		if _, err := fs.AddFabric(ctx, mstore.FabricRecord{FabricID: datatype.FabricID(id)}); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []uint8{1, 2} {
		if err := fs.SetGroupKeyMapping(ctx, mstore.GroupKeyMapping{FabricIndex: datatype.FabricIndex(f), GroupID: datatype.GroupID(f), GroupKeySetID: 7}); err != nil {
			t.Fatal(err)
		}
	}
	mgr, err := groups.NewManager(fs, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []uint8{1, 2} {
		if err := mgr.AddEndpointForGroup(ctx, datatype.FabricIndex(f), datatype.GroupID(f), 3, new("")); err != nil {
			t.Fatal(err)
		}
	}
	for name, facade := range map[string]core.GroupStoreFacade{"store lists fabrics": fs, "group state lists fabrics": keyStoreOnly{fs}} {
		gkm, err := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Store: facade, Groups: mgr})
		if err != nil {
			t.Fatal(err)
		}
		for _, attr := range []uint32{0x0000, 0x0001} {
			if got := gkmFabricsOf(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, FabricFiltered: true}), t, gkm, datatype.AttributeID(attr)); !slices.Equal(got, []datatype.FabricIndex{2}) {
				t.Errorf("%s: attribute %d fabric-filtered = %v, want [2]", name, attr, got)
			}
			if got := gkmFabricsOf(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2}), t, gkm, datatype.AttributeID(attr)); !slices.Equal(got, []datatype.FabricIndex{1, 2}) {
				t.Errorf("%s: attribute %d unfiltered = %v, want [1 2]", name, attr, got)
			}
			if got := gkmFabricsOf(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, FabricFiltered: true}), t, gkm, datatype.AttributeID(attr)); len(got) != 0 {
				t.Errorf("%s: attribute %d fabric-filtered without an accessing fabric = %v, want none", name, attr, got)
			}
		}
	}
	// Neither the store nor a group state can enumerate: the accessing
	// fabric is all an unfiltered read can cover.
	bare, err := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Store: keyStoreOnly{fs}})
	if err != nil {
		t.Fatal(err)
	}
	if got := gkmFabricsOf(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1}), t, bare, 0x0000); !slices.Equal(got, []datatype.FabricIndex{1}) {
		t.Errorf("unfiltered without an enumerator = %v, want [1]", got)
	}
	if got := gkmFabricsOf(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE}), t, bare, 0x0000); len(got) != 0 {
		t.Errorf("unfiltered without an enumerator or a fabric = %v, want none", got)
	}
}
