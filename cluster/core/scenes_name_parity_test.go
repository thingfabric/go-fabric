// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2021-2023 Project CHIP Authors, Apache-2.0.

package core_test

import (
	"context"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"

	scenesdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"

	"thingfabric.dev/go-fabric/cluster/core"
)

// TestScenesAddSceneNameLengthParity: AddScene with a SceneName over 16
// answers CONSTRAINT_ERROR in its response and stores nothing, as
// connectedhomeip's ScenesManagementCluster.cpp:535-541 at 043d5633 does;
// a name of 16 bytes is stored whole. The bound counts UTF-8 bytes
// (TestScenesManagementServerParityMatterJS).
func TestScenesAddSceneNameLengthParity(t *testing.T) {
	t.Parallel()
	s, _ := newScenes(t, &sceneOnOff{}, nil)
	long := invoke(t, s, 0x00, scenesdef.AddSceneRequest{GroupId: 0x0101, SceneId: 1, SceneName: "seventeen-chars-x"}).(scenesdef.AddSceneResponse)
	if long.Status != contract.StatusConstraintError || long.SceneId != 1 || long.GroupId != 0x0101 {
		t.Fatalf("AddScene with 17 characters: %+v, want CONSTRAINT_ERROR", long)
	}
	if v := invoke(t, s, 0x01, scenesdef.ViewSceneRequest{GroupId: 0x0101, SceneId: 1}).(scenesdef.ViewSceneResponse); v.Status != contract.StatusNotFound {
		t.Fatalf("ViewScene after the refused AddScene: %v, want NOT_FOUND", v.Status)
	}
	name := strings.Repeat("ä", 8) // 8 characters, 16 bytes
	if r := invoke(t, s, 0x00, scenesdef.AddSceneRequest{GroupId: 0x0101, SceneId: 2, SceneName: name}).(scenesdef.AddSceneResponse); r.Status != contract.StatusSuccess {
		t.Fatalf("AddScene with 16 bytes: %v", r.Status)
	}
	if v := invoke(t, s, 0x01, scenesdef.ViewSceneRequest{GroupId: 0x0101, SceneId: 2}).(scenesdef.ViewSceneResponse); *v.SceneName != name {
		t.Fatalf("ViewScene name %q, want %q", *v.SceneName, name)
	}
}

// TestScenesFabricSceneInfoWithoutFabrics: a ScenesManagement built
// without Fabrics serves the accessing fabric its own FabricSceneInfo
// entry, as matter.js's fabric-scoped state does; a read without an
// accessing fabric gets none.
func TestScenesFabricSceneInfoWithoutFabrics(t *testing.T) {
	t.Parallel()
	srv, err := core.NewScenesManagement(core.ScenesConfig{Version: versiontest.Profile(), State: mustNew(core.NewScenesState(core.ScenesStateConfig{Version: versiontest.Profile()}))})
	if err != nil {
		t.Fatal(err)
	}
	v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 3, FabricFiltered: true}), 0x0002)
	if info := v.([]scenesdef.SceneInfoStruct); len(info) != 1 || info[0].FabricIndex != 3 {
		t.Fatalf("FabricSceneInfo for fabric 3: %+v, want its own entry", info)
	}
	v, _ = srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0002)
	if info := v.([]scenesdef.SceneInfoStruct); len(info) != 0 {
		t.Fatalf("FabricSceneInfo without an accessing fabric: %+v, want none", info)
	}
}
