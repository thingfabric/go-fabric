// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

import (
	"context"
	"testing"
	"time"

	scenesdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/onoff"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// TestScenesManagementGlobalSceneWithOnOff runs the global-scene paths of
// matter.js's OnOffServer against this package's ScenesManagement as its
// scenes port: OffWithEffect stores the fabric's global scene
// (OnOffServer.ts:159-170 → ScenesManagementServer.ts:569-588, an entry
// "Global Scene" in group 0, scene 0, transition 0, the current scene
// unchanged), OnWithRecallGlobalScene recalls it (OnOffServer.ts:176-185 →
// ScenesManagementServer.ts:558-567, applied, then current and valid), the
// recall's On leaves the recalled scene valid because OnOff does not change
// again, and the next Off invalidates it (OnOffServer.ts:120-123 →
// ScenesManagementServer.ts:972-981).
func TestScenesManagementGlobalSceneWithOnOff(t *testing.T) {
	st := mustNew(core.NewScenesState(core.ScenesStateConfig{Version: versiontest.Profile()}))
	var light *onoff.Server
	sm, err := core.NewScenesManagement(core.ScenesConfig{
		Version:     versiontest.Profile(),
		State:       st,
		Siblings:    func() []contract.ClusterServer { return []contract.ClusterServer{light} },
		ListFabrics: func(context.Context) ([]datatype.FabricIndex, error) { return []datatype.FabricIndex{1}, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	light, err = onoff.New(onoff.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting, Scenes: sm, TimeSource: clocktest.New(time.Unix(0, 0))})
	if err != nil {
		t.Fatal(err)
	}
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	invokeOnOff := func(cmd datatype.CommandID, fields any) {
		t.Helper()
		if _, err := light.MatterInvoke(ctx, cmd, fields); err != nil {
			t.Fatalf("OnOff command 0x%02X: %v", cmd, err)
		}
	}
	info := func() scenesdef.SceneInfoStruct {
		t.Helper()
		v, _ := sm.MatterRead(ctx, 0x0002)
		si, _ := v.([]scenesdef.SceneInfoStruct)
		if len(si) != 1 {
			t.Fatalf("FabricSceneInfo %+v", v)
		}
		return si[0]
	}

	invokeOnOff(onoffdef.CmdOn, nil)
	invokeOnOff(onoffdef.CmdOffWithEffect, onoffdef.OffWithEffectRequest{})
	if light.OnOff() {
		t.Fatal("OffWithEffect left the light on")
	}
	view, err := sm.MatterInvoke(ctx, 0x01, scenesdef.ViewSceneRequest{GroupId: 0, SceneId: 0})
	if err != nil {
		t.Fatal(err)
	}
	v := view.(scenesdef.ViewSceneResponse) //nolint:forcetypeassert // ViewScene answers a ViewSceneResponse
	if v.Status != contract.StatusSuccess || *v.SceneName != "Global Scene" || *v.TransitionTime != 0 ||
		len(*v.ExtensionFieldSetStructs) != 1 || (*v.ExtensionFieldSetStructs)[0].ClusterId != 0x0006 || *(*v.ExtensionFieldSetStructs)[0].AttributeValueList[0].ValueUnsigned8 != 1 {
		t.Fatalf("global scene %+v", v)
	}
	if i := info(); i.SceneCount != 1 || i.SceneValid {
		t.Fatalf("after OffWithEffect: %+v (stored, not current)", i)
	}

	invokeOnOff(onoffdef.CmdOnWithRecallGlobalScene, nil)
	if !light.OnOff() {
		t.Fatal("OnWithRecallGlobalScene left the light off")
	}
	if i := info(); !i.SceneValid || i.CurrentScene != 0 || i.CurrentGroup != 0 {
		t.Fatalf("after the recall: %+v, want the global scene current and valid", i)
	}

	invokeOnOff(onoffdef.CmdOff, nil)
	if i := info(); i.SceneValid {
		t.Fatalf("after Off: %+v, want the scene invalid", i)
	}
}
