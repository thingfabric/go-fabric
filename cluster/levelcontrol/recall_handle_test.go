// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package levelcontrol_test

import (
	"context"
	"testing"

	scenesdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/core"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// TestSceneRecallBypassesTheHostHandler: a scene recall is the server's
// logic, not a command — with a host handler on MoveToLevel the recall
// does not call it, the server moves the level, and the recalled scene is
// the valid one afterwards (the server's invalidation comes before the
// recall's activation). A MoveToLevel the host's handler then accepts
// leaves the scene valid: the server runs nothing of its own for it.
func TestSceneRecallBypassesTheHostHandler(t *testing.T) {
	lc := engineServer(newDevice(100, true), nil)
	st := mustNew(core.NewScenesState(core.ScenesStateConfig{Version: versiontest.Profile()}))
	scenes, err := core.NewScenesManagement(core.ScenesConfig{
		Version:     versiontest.Profile(),
		State:       st,
		Siblings:    func() []contract.ClusterServer { return []contract.ClusterServer{lc} },
		GroupKnown:  func(context.Context, datatype.FabricIndex, datatype.GroupID) bool { return true },
		ListFabrics: func(context.Context) ([]datatype.FabricIndex, error) { return []datatype.FabricIndex{1}, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	lc.SetScenes(scenes)
	calls := 0
	if err := lc.Handle(lvldef.CmdMoveToLevel, func(context.Context, any) (any, error) { calls++; return nil, nil }); err != nil {
		t.Fatal(err)
	}
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	run := func(cmd datatype.CommandID, fields any) any {
		t.Helper()
		resp, err := scenes.MatterInvoke(ctx, cmd, forCommand(cmd, fields))
		if err != nil {
			t.Fatalf("ScenesManagement command 0x%02X: %v", cmd, err)
		}
		return resp
	}
	add := run(0x00, scenesdef.AddSceneRequest{
		GroupId: 0, SceneId: 1, TransitionTime: 0, SceneName: "Dim",
		ExtensionFieldSetStructs: []scenesdef.ExtensionFieldSetStruct{{ClusterId: lvldef.ClusterID, AttributeValueList: []scenesdef.AttributeValuePairStruct{
			{AttributeId: lvldef.AttrCurrentLevel, ValueUnsigned8: new(uint8(200))},
		}}},
	}).(scenesdef.AddSceneResponse)
	if add.Status != contract.StatusSuccess {
		t.Fatalf("AddScene: %v", add.Status)
	}
	valid := func() bool {
		t.Helper()
		info, _ := scenes.MatterRead(ctx, 0x0002)
		si, _ := info.([]scenesdef.SceneInfoStruct)
		return len(si) == 1 && si[0].CurrentScene == 1 && si[0].SceneValid
	}
	run(0x05, scenesdef.RecallSceneRequest{GroupId: 0, SceneId: 1})
	if calls != 0 {
		t.Errorf("the recall called the host's MoveToLevel handler %d times", calls)
	}
	if l := level(t, lc); l != 200 {
		t.Errorf("CurrentLevel %d after the recall, want 200", l)
	}
	if !valid() {
		t.Error("the recalled scene is not the valid current scene")
	}
	if _, err := lc.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 50, TransitionTime: nullable(u16(0))}); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || !valid() {
		t.Errorf("after a replaced MoveToLevel: %d handler calls, scene valid %v; want 1, true", calls, valid())
	}
}
