// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"testing"

	scenesdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// hookOnOff is a sceneOnOff that runs during its On/Off command — while
// the scenes server applies a recalled scene without its lock.
type hookOnOff struct {
	sceneOnOff
	during func()
}

func (s *hookOnOff) MatterInvoke(ctx context.Context, cmd datatype.CommandID, f any) (any, error) {
	if fn := s.during; fn != nil {
		s.during = nil
		fn()
	}
	return s.sceneOnOff.MatterInvoke(ctx, cmd, f)
}

// TestScenesRecallOfASceneRemovedDuringTheApplyLeavesItInvalid: a scene
// removed while its recall applies the values does not become the
// current, valid scene afterwards — FabricSceneInfo does not name a
// scene the table no longer holds — for RecallScene and for the
// OnOff-driven RecallGlobalScene.
func TestScenesRecallOfASceneRemovedDuringTheApplyLeavesItInvalid(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		group  datatype.GroupID
		scene  uint8
		recall func(t *testing.T, s *core.ScenesManagement)
	}{
		"RecallScene": {0x0101, 1, func(t *testing.T, s *core.ScenesManagement) {
			t.Helper()
			invoke(t, s, 0x05, scenesdef.RecallSceneRequest{GroupId: 0x0101, SceneId: 1})
		}},
		"RecallGlobalScene": {0, 0, func(_ *testing.T, s *core.ScenesManagement) { s.RecallGlobalScene(fabric1, 1) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			light := &hookOnOff{}
			st := mustNew(core.NewScenesState(core.ScenesStateConfig{Version: versiontest.Profile()}))
			s, err := core.NewScenesManagement(core.ScenesConfig{
				Version:     versiontest.Profile(),
				State:       st,
				Siblings:    func() []contract.ClusterServer { return []contract.ClusterServer{light} },
				GroupKnown:  func(_ context.Context, _ datatype.FabricIndex, g datatype.GroupID) bool { return g == 0x0101 },
				ListFabrics: func(context.Context) ([]datatype.FabricIndex, error) { return []datatype.FabricIndex{1, 2}, nil },
			})
			if err != nil {
				t.Fatal(err)
			}
			add := invoke(t, s, 0x00, scenesdef.AddSceneRequest{
				GroupId: tc.group, SceneId: tc.scene, SceneName: "Evening",
				ExtensionFieldSetStructs: []scenesdef.ExtensionFieldSetStruct{{ClusterId: 0x0006, AttributeValueList: []scenesdef.AttributeValuePairStruct{
					{AttributeId: 0, ValueUnsigned8: new(uint8(1))},
				}}},
			}).(scenesdef.AddSceneResponse)
			if add.Status != contract.StatusSuccess {
				t.Fatalf("AddScene: %v", add.Status)
			}
			light.during = func() {
				if r := invoke(t, s, 0x02, scenesdef.RemoveSceneRequest{GroupId: tc.group, SceneId: tc.scene}).(scenesdef.RemoveSceneResponse); r.Status != contract.StatusSuccess {
					t.Errorf("RemoveScene during the apply: %v", r.Status)
				}
			}
			tc.recall(t, s)
			if light.during != nil {
				t.Fatal("the recall applied nothing")
			}
			v, _ := s.MatterRead(fabric1, 0x0002)
			for _, si := range v.([]scenesdef.SceneInfoStruct) {
				if si.FabricIndex == 1 && si.SceneValid {
					t.Errorf("FabricSceneInfo %+v: valid for a scene the table no longer holds", si)
				}
			}
		})
	}
}
