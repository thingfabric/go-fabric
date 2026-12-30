// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	scenesdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
)

// TestScenesManagementServerParityMatterJS ports two cases of
// packages/node/test/behaviors/scenes-management/ScenesManagementServerTest.ts
// at 2fc8945be: the remaining capacity shared across fabrics (#4963, :158-199)
// and the scene name bound in UTF-8 bytes (#4995, :201-213).
func TestScenesManagementServerParityMatterJS(t *testing.T) {
	t.Parallel()
	t.Run("limits a fabric's remaining capacity by the entries other fabrics use", func(t *testing.T) {
		t.Parallel()
		// The other fabric leaves three entries of the table free, where this
		// one's quota would allow 63 of 128.
		other := make([]core.SceneEntry, 128-3)
		for i := range other {
			other[i] = core.SceneEntry{FabricIndex: 2, SceneID: uint8(i)} //nolint:gosec // i < 125
		}
		data, err := json.Marshal(other)
		if err != nil {
			t.Fatal(err)
		}
		st, err := core.LoadScenesState(data, core.ScenesStateConfig{Version: versiontest.Profile()})
		if err != nil {
			t.Fatal(err)
		}
		srv, err := core.NewScenesManagement(core.ScenesConfig{Version: versiontest.Profile(), State: st, ListFabrics: func(context.Context) ([]datatype.FabricIndex, error) { return []datatype.FabricIndex{1, 2}, nil }})
		if err != nil {
			t.Fatal(err)
		}
		membership := invoke(t, srv, 0x06, scenesdef.GetSceneMembershipRequest{GroupId: 0}).(scenesdef.GetSceneMembershipResponse)
		if membership.Capacity.Null || membership.Capacity.Value != 3 {
			t.Fatalf("GetSceneMembership capacity %v, want 3", membership.Capacity)
		}
		add := func(sceneID uint8) contract.Status {
			return invoke(t, srv, 0x00, scenesdef.AddSceneRequest{GroupId: 0, SceneId: sceneID}).(scenesdef.AddSceneResponse).Status
		}
		for _, id := range []uint8{1, 2, 3} {
			if s := add(id); s != contract.StatusSuccess {
				t.Fatalf("AddScene %d: %v, want SUCCESS", id, s)
			}
		}
		if s := add(4); s != contract.StatusResourceExhausted {
			t.Fatalf("AddScene 4: %v, want RESOURCE_EXHAUSTED", s)
		}
	})
	t.Run("refuses a scene name over 16 bytes in UTF-8", func(t *testing.T) {
		t.Parallel()
		var stored []byte
		s, _ := newScenes(t, &sceneOnOff{}, func(b []byte) { stored = b })
		addScene := func(sceneID uint8, name string) contract.Status {
			return invoke(t, s, 0x00, scenesdef.AddSceneRequest{GroupId: 0, SceneId: sceneID, SceneName: name}).(scenesdef.AddSceneResponse).Status
		}
		// 9 × "é": 9 characters, 18 bytes in UTF-8.
		if got := addScene(1, strings.Repeat("é", 9)); got != contract.StatusConstraintError {
			t.Fatalf("18 bytes: %v, want CONSTRAINT_ERROR", got)
		}
		if got := addScene(2, strings.Repeat("é", 8)); got != contract.StatusSuccess {
			t.Fatalf("16 bytes: %v, want SUCCESS", got)
		}
		var table []core.SceneEntry
		if err := json.Unmarshal(stored, &table); err != nil {
			t.Fatal(err)
		}
		if len(table) != 1 || table[0].SceneID != 2 || table[0].Name != strings.Repeat("é", 8) {
			t.Fatalf("scene table %+v, want scene 2 named 8 × é only", table)
		}
	})
}

// TestScenesRestoreCutsANameOverSixteenBytes: a scene name stored while
// the bound counted UTF-16 units (9 × "é", 18 bytes) is cut at load to the
// 16 bytes it may hold, between two runes, as matter.js's datasource cuts
// a stored string over its byte limit
// (packages/node/src/behavior/state/managed/Datasource.ts:124-163 at
// 2fc8945be, #4995).
func TestScenesRestoreCutsANameOverSixteenBytes(t *testing.T) {
	t.Parallel()
	data, err := json.Marshal([]core.SceneEntry{
		{FabricIndex: 1, SceneID: 1, Name: strings.Repeat("é", 9)},
		{FabricIndex: 1, SceneID: 2, Name: "a" + strings.Repeat("é", 8)}, // 17 bytes: the last "é" would be split
		{FabricIndex: 1, SceneID: 3, Name: strings.Repeat("é", 8)},
	})
	if err != nil {
		t.Fatal(err)
	}
	st, err := core.LoadScenesState(data, core.ScenesStateConfig{Version: versiontest.Profile()})
	if err != nil {
		t.Fatal(err)
	}
	srv, err := core.NewScenesManagement(core.ScenesConfig{Version: versiontest.Profile(), State: st, ListFabrics: func(context.Context) ([]datatype.FabricIndex, error) { return []datatype.FabricIndex{1}, nil }})
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[uint8]string{1: strings.Repeat("é", 8), 2: "a" + strings.Repeat("é", 7), 3: strings.Repeat("é", 8)} {
		v := invoke(t, srv, 0x01, scenesdef.ViewSceneRequest{SceneId: id}).(scenesdef.ViewSceneResponse)
		if v.Status != contract.StatusSuccess || *v.SceneName != want {
			t.Errorf("scene %d: %v %q, want SUCCESS %q", id, v.Status, *v.SceneName, want)
		}
	}
}
