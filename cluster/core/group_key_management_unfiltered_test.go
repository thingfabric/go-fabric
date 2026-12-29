// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/groups"
	mstore "thingfabric.dev/go-fabric/store"
)

// unlistedStore is a store whose list of fabrics fails.
type unlistedStore struct{ core.GroupStoreFacade }

func (unlistedStore) ListFabrics(context.Context) ([]mstore.FabricRecord, error) {
	return nil, errors.New("the store is busy")
}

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
	case []gkmdef.GroupInfoMapStruct:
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
	for name, state := range map[string]*groups.Manager{"with a group state": mgr, "a store alone": nil} {
		gkm, err := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Version: versiontest.Profile(), Store: fs, Groups: state})
		if err != nil {
			t.Fatal(err)
		}
		for _, attr := range []uint32{0x0000, 0x0001} {
			if attr == 0x0001 && state == nil {
				continue // the GroupTable is the group state's
			}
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
	// A store that cannot list its fabrics now answers no unfiltered read
	// with a part of the list.
	bare, err := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Version: versiontest.Profile(), Store: unlistedStore{fs}})
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := bare.MatterRead(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1}), 0x0000); ok {
		t.Errorf("unfiltered while the store lists no fabrics = %v, want a failed read", got)
	}
}
