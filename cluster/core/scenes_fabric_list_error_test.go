// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"errors"
	"testing"

	scenesdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
)

// TestFabricSceneInfoFailsOnAFabricListError: a fabric list that cannot be
// read is not a node without fabrics. FabricSceneInfo answers FAILURE
// ([contract.FabricScopedReader]'s (nil, false)), as it does on a scene
// table the store cannot load — not Success with an empty list, nor with
// the accessing fabric's entry alone. A list that reads is served as
// before.
func TestFabricSceneInfoFailsOnAFabricListError(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1})
	failing, err := core.NewScenesManagement(core.ScenesConfig{
		Version:     versiontest.Profile(),
		State:       mustNew(core.NewScenesState(core.ScenesStateConfig{Version: versiontest.Profile()})),
		ListFabrics: func(context.Context) ([]datatype.FabricIndex, error) { return nil, errors.New("store read fault") },
	})
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := failing.MatterRead(ctx, 0x0002); ok {
		t.Errorf("FabricSceneInfo on a fabric-list error = %+v, Success; want FAILURE", v)
	}
	listing, err := core.NewScenesManagement(core.ScenesConfig{
		Version:     versiontest.Profile(),
		State:       mustNew(core.NewScenesState(core.ScenesStateConfig{Version: versiontest.Profile()})),
		ListFabrics: func(context.Context) ([]datatype.FabricIndex, error) { return []datatype.FabricIndex{1, 2}, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	v, ok := listing.MatterRead(ctx, 0x0002)
	if info, _ := v.([]scenesdef.SceneInfoStruct); !ok || len(info) != 2 || info[0].FabricIndex != 1 || info[1].FabricIndex != 2 {
		t.Errorf("FabricSceneInfo with fabrics 1 and 2 = %+v, %v; want both entries", v, ok)
	}
}
