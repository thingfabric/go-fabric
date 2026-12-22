// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
)

// TestBindingDropFabricReportsTheSaveError: the removal contract drops a
// fabric's Binding entries and answers the persisted list's save error,
// which RemoveFabric discards (review II, R2-P2-fabric-06).
func TestBindingDropFabricReportsTheSaveError(t *testing.T) {
	t.Parallel()
	b := sourcedBinding()
	stored := []bindingdef.TargetStruct{{Node: new(datatype.NodeID(2)), FabricIndex: 1}, {Node: new(datatype.NodeID(3)), FabricIndex: 2}}
	refused := errors.New("disk full")
	if err := b.Persist(context.Background(), core.BindingConfig{
		Load: func(_ context.Context) ([]bindingdef.TargetStruct, error) { return stored, nil },
		Save: func(context.Context, []bindingdef.TargetStruct) error { return refused },
	}); err != nil {
		t.Fatal(err)
	}
	if got := b.MatterHeldFabrics(); !slices.Equal(got, []datatype.FabricIndex{1, 2}) {
		t.Fatalf("held %v, want [1 2]", got)
	}
	if err := b.MatterDropFabric(context.Background(), 1); !errors.Is(err, refused) {
		t.Errorf("MatterDropFabric(1) = %v, want the save error", err)
	}
	if got := b.MatterHeldFabrics(); !slices.Equal(got, []datatype.FabricIndex{2}) {
		t.Errorf("held after the drop %v, want [2]", got)
	}
	// Nothing of fabric 1 is held, but the failed save is owed: the second
	// drop retries it and answers the store's refusal again
	// (R3-store-3052).
	if err := b.MatterDropFabric(context.Background(), 1); !errors.Is(err, refused) {
		t.Errorf("a second MatterDropFabric(1) = %v, want the owed save's error", err)
	}
	if got := b.MatterHeldFabrics(); !slices.Equal(got, []datatype.FabricIndex{2}) {
		t.Errorf("held after the second drop %v, want [2]", got)
	}
}

// TestScenesDropFabricForgetsTheSceneInfo: the removal contract drops a
// fabric's scenes and its scene info entry, so a fabric reusing the index
// starts without the old current scene.
func TestScenesDropFabricForgetsTheSceneInfo(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	state := mustNew(core.NewScenesState(core.ScenesStateConfig{}))
	srv, err := core.NewScenesManagement(core.ScenesConfig{
		State:       state,
		ListFabrics: func(context.Context) ([]datatype.FabricIndex, error) { return []datatype.FabricIndex{1, 2}, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.StoreGlobalScene(ctx, 1)
	// A read creates both fabrics' scene info entries.
	if _, ok := srv.MatterRead(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2}), 0x0002); !ok {
		t.Fatal("FabricSceneInfo not read")
	}
	if got := srv.MatterHeldFabrics(); !slices.Equal(got, []datatype.FabricIndex{1, 2}) {
		t.Fatalf("held %v, want [1 2]", got)
	}
	if err := srv.MatterDropFabric(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if got := srv.MatterHeldFabrics(); !slices.Equal(got, []datatype.FabricIndex{2}) {
		t.Errorf("held after dropping fabric 1 %v, want [2]", got)
	}
}
