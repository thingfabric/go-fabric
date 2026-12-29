// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

package core_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	scenesdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
)

// sceneOnOff is an OnOff server whose On/Off commands set its state.
type sceneOnOff struct{ on bool }

func (s *sceneOnOff) MatterRead(ctx context.Context, a datatype.AttributeID) (any, bool) {
	if a == 0 {
		return s.on, true
	}
	return nil, false
}

func (s *sceneOnOff) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{attrID}, nil
}

// MatterDescribe implements [contract.ClusterServer].
func (s *sceneOnOff) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{
		ID:         0x0006,
		Attributes: []datatype.AttributeID{0},
		Reportable: []datatype.AttributeID{0},
	}
}

func (s *sceneOnOff) MatterInvoke(_ context.Context, cmd datatype.CommandID, _ any) (any, error) {
	s.on = cmd == 0x01
	return nil, nil
}

func newScenes(t *testing.T, onoff *sceneOnOff, persist func([]byte)) (*core.ScenesManagement, *core.ScenesState) {
	t.Helper()
	var keep func(context.Context, []byte)
	if persist != nil {
		keep = func(_ context.Context, b []byte) { persist(b) }
	}
	st := mustNew(core.NewScenesState(core.ScenesStateConfig{Version: versiontest.Profile(), Persist: keep}))
	srv, err := core.NewScenesManagement(core.ScenesConfig{
		Version:  versiontest.Profile(),
		State:    st,
		Siblings: func() []contract.ClusterServer { return []contract.ClusterServer{onoff} },
		GroupKnown: func(_ context.Context, _ datatype.FabricIndex, g datatype.GroupID) bool {
			return g == 0x0101
		},
		ListFabrics: func(context.Context) ([]datatype.FabricIndex, error) { return []datatype.FabricIndex{1, 2}, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	return srv, st
}

var fabric1 = contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})

func invoke(t *testing.T, s *core.ScenesManagement, cmd datatype.CommandID, fields any) any {
	t.Helper()
	resp, err := s.MatterInvoke(fabric1, cmd, fields)
	if err != nil {
		t.Fatalf("command 0x%02X: %v", cmd, err)
	}
	return resp
}

// TestScenesAddAndRecallOnOff ports matter.js
// packages/node/test/behaviors/scenes-management/ScenesManagementServerTest.ts
// ("add and recall onoff boolean scene value"): a scene added with OnOff=true
// is viewable and recalls the light on, and becomes the current, valid scene.
func TestScenesAddAndRecallOnOff(t *testing.T) {
	t.Parallel()
	light := &sceneOnOff{}
	s, _ := newScenes(t, light, nil)
	add := invoke(t, s, 0x00, scenesdef.AddSceneRequest{
		GroupId: 0x0101, SceneId: 1, TransitionTime: 0, SceneName: "Evening",
		ExtensionFieldSetStructs: []scenesdef.ExtensionFieldSetStruct{{ClusterId: 0x0006, AttributeValueList: []scenesdef.AttributeValuePairStruct{
			{AttributeId: 0, ValueUnsigned8: new(uint8(1))},
		}}},
	}).(scenesdef.AddSceneResponse)
	if add.Status != contract.StatusSuccess {
		t.Fatalf("AddScene: %v", add.Status)
	}
	view := invoke(t, s, 0x01, scenesdef.ViewSceneRequest{GroupId: 0x0101, SceneId: 1}).(scenesdef.ViewSceneResponse)
	if view.Status != contract.StatusSuccess || *view.SceneName != "Evening" || len(*view.ExtensionFieldSetStructs) != 1 ||
		*(*view.ExtensionFieldSetStructs)[0].AttributeValueList[0].ValueUnsigned8 != 1 {
		t.Fatalf("ViewScene: %+v", view)
	}
	invoke(t, s, 0x05, scenesdef.RecallSceneRequest{GroupId: 0x0101, SceneId: 1})
	if !light.on {
		t.Fatal("RecallScene did not switch the light on")
	}
	info, _ := s.MatterRead(fabric1, 0x0002)
	si := info.([]scenesdef.SceneInfoStruct)
	if len(si) != 1 || si[0].CurrentScene != 1 || si[0].CurrentGroup != 0x0101 || !si[0].SceneValid || si[0].SceneCount != 1 {
		t.Fatalf("FabricSceneInfo after recall: %+v", si)
	}
}

// TestScenesCommandRules pins matter.js's command checks: an unknown group
// is INVALID_COMMAND, SceneId 255 CONSTRAINT_ERROR, a missing scene
// NOT_FOUND, a pair of the wrong width INVALID_COMMAND, StoreScene captures
// the current state, GetSceneMembership reports capacity and the list,
// CopyScene copies, removing the group drops its scenes, and the capacity per
// fabric is (SceneTableSize-1)/2.
func TestScenesCommandRules(t *testing.T) {
	t.Parallel()
	light := &sceneOnOff{on: true}
	var saved []byte
	s, st := newScenes(t, light, func(b []byte) { saved = b })

	if r := invoke(t, s, 0x00, scenesdef.AddSceneRequest{GroupId: 7, SceneId: 1}).(scenesdef.AddSceneResponse); r.Status != contract.StatusInvalidCommand {
		t.Errorf("unknown group: %v, want INVALID_COMMAND", r.Status)
	}
	if r := invoke(t, s, 0x00, scenesdef.AddSceneRequest{SceneId: 255}).(scenesdef.AddSceneResponse); r.Status != contract.StatusConstraintError {
		t.Errorf("SceneId 255: %v, want CONSTRAINT_ERROR", r.Status)
	}
	if r := invoke(t, s, 0x01, scenesdef.ViewSceneRequest{SceneId: 9}).(scenesdef.ViewSceneResponse); r.Status != contract.StatusNotFound {
		t.Errorf("missing scene: %v, want NOT_FOUND", r.Status)
	}
	wrongWidth := scenesdef.AddSceneRequest{SceneId: 2, ExtensionFieldSetStructs: []scenesdef.ExtensionFieldSetStruct{{
		ClusterId:          6,
		AttributeValueList: []scenesdef.AttributeValuePairStruct{{AttributeId: 0, ValueUnsigned16: new(uint16(1))}},
	}}}
	if r := invoke(t, s, 0x00, wrongWidth).(scenesdef.AddSceneResponse); r.Status != contract.StatusInvalidCommand {
		t.Errorf("ValueUnsigned16 for a bool: %v, want INVALID_COMMAND", r.Status)
	}
	if r := invoke(t, s, 0x04, scenesdef.StoreSceneRequest{GroupId: 0x0101, SceneId: 3}).(scenesdef.StoreSceneResponse); r.Status != contract.StatusSuccess {
		t.Fatalf("StoreScene: %v", r.Status)
	}
	view := invoke(t, s, 0x01, scenesdef.ViewSceneRequest{GroupId: 0x0101, SceneId: 3}).(scenesdef.ViewSceneResponse)
	if len(*view.ExtensionFieldSetStructs) != 1 || *(*view.ExtensionFieldSetStructs)[0].AttributeValueList[0].ValueUnsigned8 != 1 {
		t.Fatalf("StoreScene captured %+v, want OnOff=1", view.ExtensionFieldSetStructs)
	}
	if saved == nil {
		t.Error("a stored scene was not persisted")
	}
	m := invoke(t, s, 0x06, scenesdef.GetSceneMembershipRequest{GroupId: 0x0101}).(scenesdef.GetSceneMembershipResponse)
	if m.Status != contract.StatusSuccess || len(*m.SceneList) != 1 || m.Capacity.Null || m.Capacity.Value != 62 {
		t.Fatalf("GetSceneMembership: %+v (capacity %v), want one scene and 62 left of 63", m, m.Capacity)
	}
	if r := invoke(t, s, 0x40, scenesdef.CopySceneRequest{GroupIdentifierFrom: 0x0101, SceneIdentifierFrom: 3, GroupIdentifierTo: 0, SceneIdentifierTo: 4}).(scenesdef.CopySceneResponse); r.Status != contract.StatusSuccess {
		t.Fatalf("CopyScene: %v", r.Status)
	}
	if r := invoke(t, s, 0x01, scenesdef.ViewSceneRequest{GroupId: 0, SceneId: 4}).(scenesdef.ViewSceneResponse); r.Status != contract.StatusSuccess {
		t.Fatalf("copied scene: %v", r.Status)
	}
	st.RemoveScenesForGroup(1, 0x0101)
	if r := invoke(t, s, 0x01, scenesdef.ViewSceneRequest{GroupId: 0x0101, SceneId: 3}).(scenesdef.ViewSceneResponse); r.Status != contract.StatusNotFound {
		t.Fatalf("scene of a removed group: %v, want NOT_FOUND", r.Status)
	}
	for i := range 63 {
		if r := invoke(t, s, 0x04, scenesdef.StoreSceneRequest{SceneId: uint8(10 + i)}).(scenesdef.StoreSceneResponse); r.Status != contract.StatusSuccess && i < 62 {
			t.Fatalf("StoreScene %d: %v", i, r.Status)
		}
	}
	if r := invoke(t, s, 0x04, scenesdef.StoreSceneRequest{SceneId: 200}).(scenesdef.StoreSceneResponse); r.Status != contract.StatusResourceExhausted {
		t.Fatalf("scene beyond the fabric capacity: %v, want RESOURCE_EXHAUSTED", r.Status)
	}
}

// TestScenesOutOfRangeValues pins matter.js #decodeValueFromAttributeValuePair:
// a non-nullable boolean other than 0/1 is FALSE.
func TestScenesOutOfRangeValues(t *testing.T) {
	t.Parallel()
	light := &sceneOnOff{on: true}
	s, _ := newScenes(t, light, nil)
	invoke(t, s, 0x00, scenesdef.AddSceneRequest{SceneId: 5, ExtensionFieldSetStructs: []scenesdef.ExtensionFieldSetStruct{{
		ClusterId:          6,
		AttributeValueList: []scenesdef.AttributeValuePairStruct{{AttributeId: 0, ValueUnsigned8: new(uint8(7))}},
	}}})
	view := invoke(t, s, 0x01, scenesdef.ViewSceneRequest{SceneId: 5}).(scenesdef.ViewSceneResponse)
	if got := *(*view.ExtensionFieldSetStructs)[0].AttributeValueList[0].ValueUnsigned8; got != 0 {
		t.Fatalf("OnOff 7 stored as %d, want 0 (FALSE)", got)
	}
}

// TestScenesStateRoundTrip pins persistence: a restored table serves the
// stored scenes.
func TestScenesStateRoundTrip(t *testing.T) {
	t.Parallel()
	var saved []byte
	s, _ := newScenes(t, &sceneOnOff{on: true}, func(b []byte) { saved = b })
	invoke(t, s, 0x04, scenesdef.StoreSceneRequest{SceneId: 1})
	restored, err := core.LoadScenesState(saved, core.ScenesStateConfig{Version: versiontest.Profile()})
	if err != nil {
		t.Fatal(err)
	}
	s2, err := core.NewScenesManagement(core.ScenesConfig{Version: versiontest.Profile(), State: restored, ListFabrics: func(context.Context) ([]datatype.FabricIndex, error) { return []datatype.FabricIndex{1}, nil }})
	if err != nil {
		t.Fatal(err)
	}
	if r := invoke(t, s2, 0x01, scenesdef.ViewSceneRequest{SceneId: 1}).(scenesdef.ViewSceneResponse); r.Status != contract.StatusSuccess {
		t.Fatalf("restored scene: %v", r.Status)
	}
}

// TestScenesRemainingCapacityIsBoundByTheTable pins chip
// FabricTableImpl::GetRemainingCapacity, which TC-S-2.6 asserts: a
// fabric's RemainingCapacity is its quota left, bounded by the table's
// free entries the other fabrics share; once the table is full, AddScene
// is RESOURCE_EXHAUSTED even within the fabric's quota. Every change
// reaches FabricSceneInfo subscribers.
func TestScenesRemainingCapacityIsBoundByTheTable(t *testing.T) {
	t.Parallel()
	st := mustNew(core.NewScenesState(core.ScenesStateConfig{Version: versiontest.Profile()}))
	srv, err := core.NewScenesManagement(core.ScenesConfig{
		Version:     versiontest.Profile(),
		State:       st,
		ListFabrics: func(context.Context) ([]datatype.FabricIndex, error) { return []datatype.FabricIndex{1, 2, 3}, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	reports := 0
	unsub := srv.OnAttributeChange(func(_ context.Context, change contract.Change) {
		ids := change.Attributes
		if len(ids) == 1 && ids[0] == 0x0002 {
			reports++
		}
	})
	defer unsub()
	add := func(fabric datatype.FabricIndex, scene uint8) contract.Status {
		ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabric, FabricFiltered: true})
		resp, err := srv.MatterInvoke(ctx, 0x00, scenesdef.AddSceneRequest{SceneId: scene})
		if err != nil {
			t.Fatal(err)
		}
		return resp.(scenesdef.AddSceneResponse).Status
	}
	remaining := func(fabric datatype.FabricIndex) uint8 {
		v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabric, FabricFiltered: true}), 0x0002)
		return v.([]scenesdef.SceneInfoStruct)[0].RemainingCapacity
	}
	for f := uint8(1); f <= 2; f++ {
		for i := range uint8(63) {
			if s := add(datatype.FabricIndex(f), i); s != contract.StatusSuccess {
				t.Fatalf("fabric %d scene %d: %v", f, i, s)
			}
		}
	}
	if reports != 126 {
		t.Errorf("%d FabricSceneInfo reports for 126 added scenes", reports)
	}
	if got := remaining(3); got != 2 {
		t.Fatalf("fabric 3 RemainingCapacity %d, want 128-126 = 2", got)
	}
	add(3, 1)
	add(3, 2)
	if got := remaining(3); got != 0 {
		t.Fatalf("fabric 3 RemainingCapacity %d after filling the table, want 0", got)
	}
	if s := add(3, 3); s != contract.StatusResourceExhausted {
		t.Fatalf("AddScene into a full table: %v, want RESOURCE_EXHAUSTED", s)
	}
	before := reports
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 3, FabricFiltered: true})
	if _, err := srv.MatterInvoke(ctx, 0x01, scenesdef.ViewSceneRequest{SceneId: 1}); err != nil {
		t.Fatal(err)
	}
	if reports != before {
		t.Error("ViewScene, which changes nothing, reported FabricSceneInfo")
	}
}

// TestScenesParityWithSchema pins the served ClusterRevision against the
// matter.js schema snapshot and the attribute and command lists against
// matter.js ScenesManagementServer with the SceneNames feature.
func TestScenesParityWithSchema(t *testing.T) {
	t.Parallel()
	s, _ := newScenes(t, &sceneOnOff{}, nil)
	want, ok := schema.ClusterRevision(scenesdef.ClusterID)
	if !ok {
		t.Fatal("ScenesManagement missing from the schema")
	}
	if got, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xFFFD); got != want {
		t.Fatalf("ClusterRevision %v, schema %d", got, want)
	}
	if got, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xFFFC); got != uint32(1) {
		t.Fatalf("FeatureMap %v, want SceneNames (1)", got)
	}
	if got := s.MatterDescribe().AcceptedCommands; !slices.Equal(got, []datatype.CommandID{0, 1, 2, 3, 4, 5, 6, 0x40}) {
		t.Errorf("AcceptedCommandList %v", got)
	}
	if got := s.MatterDescribe().GeneratedCommands; !slices.Equal(got, []datatype.CommandID{0, 1, 2, 3, 4, 6, 0x40}) {
		t.Errorf("GeneratedCommandList %v", got)
	}
}

// TestScenesRefusedStoreRestoresSceneInfo: a RemoveScene of the
// current, valid scene whose store the scene store refuses answers
// FAILURE and leaves everything as it was — the scene stored,
// FabricSceneInfo's current scene valid, and the scene still monitored,
// so a change of a scene-able attribute invalidates it. Before, the
// table came back but SceneValid stayed false and nothing was
// monitored.
func TestScenesRefusedStoreRestoresSceneInfo(t *testing.T) {
	t.Parallel()
	light := &sceneOnOff{on: true}
	refuse := false
	st := mustNew(core.NewScenesState(core.ScenesStateConfig{Version: versiontest.Profile(), Load: func(context.Context) ([]byte, error) { return nil, nil }, Save: func(context.Context, []byte) error {
		if refuse {
			return errors.New("the store refuses")
		}
		return nil
	}}))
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
	if r := invoke(t, s, 0x04, scenesdef.StoreSceneRequest{GroupId: 0x0101, SceneId: 1}).(scenesdef.StoreSceneResponse); r.Status != contract.StatusSuccess {
		t.Fatalf("StoreScene: %v", r.Status)
	}
	invoke(t, s, 0x05, scenesdef.RecallSceneRequest{GroupId: 0x0101, SceneId: 1})
	info := func() scenesdef.SceneInfoStruct {
		t.Helper()
		v, _ := s.MatterRead(fabric1, 0x0002)
		si, _ := v.([]scenesdef.SceneInfoStruct)
		if len(si) != 1 {
			t.Fatalf("FabricSceneInfo = %+v", v)
		}
		return si[0]
	}
	if si := info(); !si.SceneValid || si.SceneCount != 1 {
		t.Fatalf("after the recall: %+v", si)
	}
	refuse = true
	if r := invoke(t, s, 0x02, scenesdef.RemoveSceneRequest{GroupId: 0x0101, SceneId: 1}).(scenesdef.RemoveSceneResponse); r.Status != contract.StatusFailure {
		t.Fatalf("RemoveScene with the store refusing = %v, want FAILURE", r.Status)
	}
	if si := info(); !si.SceneValid || si.SceneCount != 1 || si.CurrentScene != 1 || si.CurrentGroup != 0x0101 {
		t.Errorf("after the refused removal: %+v, want scene 1 of group 0x0101 current, valid and stored", si)
	}
	refuse = false
	st.InvalidateCurrentScene()
	if si := info(); si.SceneValid {
		t.Errorf("the current scene is no longer monitored: still valid after a change, %+v", si)
	}
}

// TestScenesRefusedFirstStoreLeavesNoSceneInfo: a fabric's first scene
// command whose store the scene store refuses answers FAILURE and leaves
// no scene info entry behind for the fabric — the state holds the fabric
// no more than before the command. Before, the entry the command created
// stayed (ScenesState.Fabrics listed the fabric).
func TestScenesRefusedFirstStoreLeavesNoSceneInfo(t *testing.T) {
	t.Parallel()
	st := mustNew(core.NewScenesState(core.ScenesStateConfig{Version: versiontest.Profile(), Load: func(context.Context) ([]byte, error) { return nil, nil }, Save: func(context.Context, []byte) error { return errors.New("the store refuses") }}))
	s, err := core.NewScenesManagement(core.ScenesConfig{
		Version:     versiontest.Profile(),
		State:       st,
		Siblings:    func() []contract.ClusterServer { return []contract.ClusterServer{&sceneOnOff{on: true}} },
		GroupKnown:  func(_ context.Context, _ datatype.FabricIndex, g datatype.GroupID) bool { return g == 0x0101 },
		ListFabrics: func(context.Context) ([]datatype.FabricIndex, error) { return []datatype.FabricIndex{1}, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if r := invoke(t, s, 0x04, scenesdef.StoreSceneRequest{GroupId: 0x0101, SceneId: 1}).(scenesdef.StoreSceneResponse); r.Status != contract.StatusFailure {
		t.Fatalf("StoreScene with the store refusing = %v, want FAILURE", r.Status)
	}
	if got := st.Fabrics(); len(got) != 0 {
		t.Errorf("Fabrics after the refused first command = %v, want none", got)
	}
}

// TestScenesInfoReadFailsWhileTheTableDoesNotLoad: while the scene store
// refuses to load the table, a FabricSceneInfo read fails ((nil, false),
// which the dispatcher answers FAILURE on a request) instead of serving
// SceneCount 0 with the whole capacity free; once the table loads, the
// read serves it. SceneTableSize needs no table and is served throughout.
// Before, the failed load was ignored and the read served an empty
// fabric.
func TestScenesInfoReadFailsWhileTheTableDoesNotLoad(t *testing.T) {
	t.Parallel()
	refuse := true
	stored := []byte(`[{"f":1,"g":257,"s":1}]`)
	st := mustNew(core.NewScenesState(core.ScenesStateConfig{Version: versiontest.Profile(), Load: func(context.Context) ([]byte, error) {
		if refuse {
			return nil, errors.New("the store refuses")
		}
		return stored, nil
	}, Save: func(context.Context, []byte) error { return nil }}))
	s, err := core.NewScenesManagement(core.ScenesConfig{
		Version:     versiontest.Profile(),
		State:       st,
		Siblings:    func() []contract.ClusterServer { return nil },
		GroupKnown:  func(context.Context, datatype.FabricIndex, datatype.GroupID) bool { return true },
		ListFabrics: func(context.Context) ([]datatype.FabricIndex, error) { return []datatype.FabricIndex{1}, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.MatterStart(context.Background()); err == nil {
		t.Error("MatterStart with the table unloadable succeeded")
	}
	if v, ok := s.MatterRead(fabric1, 0x0002); ok || v != nil {
		t.Errorf("FabricSceneInfo with the table unloadable = %+v, %v; want (nil, false)", v, ok)
	}
	if _, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0002); ok {
		t.Error("FabricSceneInfo without a request is served with the table unloadable")
	}
	if _, ok := s.MatterRead(fabric1, 0x0001); !ok {
		t.Error("SceneTableSize is not served while the table does not load")
	}
	refuse = false
	// The read does no store I/O: the next start loads it.
	if err := s.MatterStart(context.Background()); err != nil {
		t.Fatalf("MatterStart once the table loads: %v", err)
	}
	v, ok := s.MatterRead(fabric1, 0x0002)
	si, _ := v.([]scenesdef.SceneInfoStruct)
	if !ok || len(si) != 1 || si[0].SceneCount != 1 {
		t.Errorf("FabricSceneInfo once the table loads = %+v, %v; want fabric 1 with its stored scene", v, ok)
	}
}

// TestScenesReportOneChangeOnce: a command that changes FabricSceneInfo is
// reported once, one that changes nothing of it not at all.
func TestScenesReportOneChangeOnce(t *testing.T) {
	t.Parallel()
	srv := mustNew(core.NewScenesManagement(core.ScenesConfig{Version: versiontest.Profile(), State: mustNew(core.NewScenesState(core.ScenesStateConfig{Version: versiontest.Profile()}))}))
	reports := 0
	srv.OnAttributeChange(func(context.Context, contract.Change) { reports++ })
	for _, c := range []struct {
		what   string
		cmd    datatype.CommandID
		fields any
		want   int
	}{
		{"AddScene", 0x00, scenesdef.AddSceneRequest{SceneId: 1}, 1},
		{"AddScene of the same scene", 0x00, scenesdef.AddSceneRequest{SceneId: 1, SceneName: "a"}, 0},
		{"RecallScene", 0x05, scenesdef.RecallSceneRequest{SceneId: 1}, 1},
		{"RecallScene of the current scene", 0x05, scenesdef.RecallSceneRequest{SceneId: 1}, 0},
		{"ViewScene", 0x01, scenesdef.ViewSceneRequest{SceneId: 1}, 0},
		{"RemoveAllScenes", 0x03, scenesdef.RemoveAllScenesRequest{}, 1},
		{"RemoveAllScenes again", 0x03, scenesdef.RemoveAllScenesRequest{}, 0},
	} {
		before := reports
		if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1}), c.cmd, c.fields); err != nil {
			t.Fatalf("%s: %v", c.what, err)
		}
		if got := reports - before; got != c.want {
			t.Errorf("%s: %d reports, want %d", c.what, got, c.want)
		}
	}
}
