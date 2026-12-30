// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

package core_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	scenesdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/core"
	colordef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// sceneLevel is a LevelControl server recording the scene values it is
// to apply ([core.SceneValuesApplier], as levelcontrol.Server).
type sceneLevel struct {
	level   *uint8
	applied []map[datatype.AttributeID]uint64
	ms      []uint32
}

func (s *sceneLevel) MatterApplySceneValues(_ context.Context, values map[datatype.AttributeID]uint64, transitionMs uint32) error {
	s.applied = append(s.applied, values)
	s.ms = append(s.ms, transitionMs)
	return nil
}

func (s *sceneLevel) MatterRead(ctx context.Context, a datatype.AttributeID) (any, bool) {
	switch a {
	case 0:
		if s.level == nil {
			return nil, true
		}
		return *s.level, true
	case 4:
		return uint16(1234), true
	}
	return nil, false
}

func (s *sceneLevel) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{attrID}, nil
}

// MatterDescribe implements [contract.ClusterServer].
func (s *sceneLevel) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{
		ID:         0x0008,
		Attributes: []datatype.AttributeID{0, 4},
		Reportable: []datatype.AttributeID{0, 4},
	}
}

func (s *sceneLevel) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, nil
}

// sceneColor is a ColorControl server recording its color commands.
type sceneColor struct {
	mode  uint8
	cmds  []uint32
	mired uint16
}

func (s *sceneColor) MatterRead(ctx context.Context, a datatype.AttributeID) (any, bool) {
	switch a {
	case 0x0007:
		return s.mired, true
	case 0x4001:
		return s.mode, true
	case 0x0001:
		return uint8(100), true
	case 0x4000:
		return uint16(0x2000), true
	}
	return nil, false
}

func (s *sceneColor) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{attrID}, nil
}

// MatterDescribe implements [contract.ClusterServer].
func (s *sceneColor) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{
		ID:         0x0300,
		Attributes: []datatype.AttributeID{0x0001, 0x0007, 0x4000, 0x4001},
		Reportable: []datatype.AttributeID{0x0001, 0x0007, 0x4000, 0x4001},
	}
}

func (s *sceneColor) MatterInvoke(_ context.Context, cmd datatype.CommandID, _ any) (any, error) {
	s.cmds = append(s.cmds, uint32(cmd))
	return nil, nil
}

func scenesWith(t *testing.T, siblings ...contract.ClusterServer) (*core.ScenesManagement, *core.ScenesState) {
	t.Helper()
	st := mustNew(core.NewScenesState(core.ScenesStateConfig{Version: versiontest.Profile()}))
	srv, err := core.NewScenesManagement(core.ScenesConfig{
		Version:  versiontest.Profile(),
		State:    st,
		Siblings: func() []contract.ClusterServer { return siblings },
		GroupKnown: func(_ context.Context, _ datatype.FabricIndex, g datatype.GroupID) bool {
			return g == 0x0101 || g == 0x0202
		},
		ListFabrics: func(context.Context) ([]datatype.FabricIndex, error) { return []datatype.FabricIndex{1, 2}, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	return srv, st
}

func scenesStatus(t *testing.T, err error) contract.Status {
	t.Helper()
	var sc interface{ MatterStatusCode() contract.Status }
	if !errors.As(err, &sc) {
		t.Fatalf("error %v carries no status", err)
	}
	if err.Error() == "" {
		t.Fatal("empty error text")
	}
	return sc.MatterStatusCode()
}

// TestScenesCaptureAndRecallLevelAndColor pins the capture and recall per
// cluster. A stored scene carries CurrentLevel / CurrentFrequency and the
// color attributes. RecallScene hands a LevelControl server with an apply
// function its non-null values and the transition in milliseconds, as
// matter.js LevelControlServer's #applySceneValues gets them. A
// ColorControl server without one is driven through its commands:
// MoveToColorTemperature for a CT scene, MoveToHueAndSaturation for a
// hue/saturation one. That is this module's own
// (BD-Matter-Scenes-RecallByCommand): matter.js leaves such a cluster out
// (ScenesManagementServer.ts:912-915), and its own ColorControlServer moves
// only the saturation of a scene in hue/saturation mode
// (moveToSaturationLogic, ColorControlServer.ts:2024-2032).
func TestScenesCaptureAndRecallLevelAndColor(t *testing.T) {
	t.Parallel()
	lvl := uint8(77)
	level := &sceneLevel{level: &lvl}
	color := &sceneColor{mode: 2, mired: 300}
	s, _ := scenesWith(t, &sceneOnOff{on: true}, level, color)
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	if r, _ := s.MatterInvoke(ctx, 0x04, scenesdef.StoreSceneRequest{SceneId: 1}); r.(scenesdef.StoreSceneResponse).Status != contract.StatusSuccess {
		t.Fatalf("StoreScene: %+v", r)
	}
	view, _ := s.MatterInvoke(ctx, 0x01, scenesdef.ViewSceneRequest{SceneId: 1})
	if sets := *view.(scenesdef.ViewSceneResponse).ExtensionFieldSetStructs; len(sets) != 3 {
		t.Fatalf("stored %d extension sets, want OnOff, LevelControl and ColorControl", len(sets))
	}
	tt := uint32(1500)
	if _, err := s.MatterInvoke(ctx, 0x05, scenesdef.RecallSceneRequest{SceneId: 1, TransitionTime: new(spec.ValueOf(tt))}); err != nil {
		t.Fatalf("RecallScene: %v", err)
	}
	if len(level.applied) != 1 || level.applied[0][lvldef.AttrCurrentLevel] != 77 || level.ms[0] != 1500 {
		t.Fatalf("applied %+v over %v ms, want CurrentLevel 77 over 1500 ms", level.applied, level.ms)
	}
	if len(color.cmds) != 1 || datatype.CommandID(color.cmds[0]) != colordef.CmdMoveToColorTemperature {
		t.Fatalf("color commands %v, want MoveToColorTemperature", color.cmds)
	}

	// A hue/saturation scene recalls through MoveToHueAndSaturation, and a
	// null CurrentLevel is captured as null and not recalled.
	color.mode, color.cmds = 0, nil
	level.level, level.applied, level.ms = nil, nil, nil
	s.MatterInvoke(ctx, 0x04, scenesdef.StoreSceneRequest{SceneId: 2})
	if _, err := s.MatterInvoke(ctx, 0x05, scenesdef.RecallSceneRequest{SceneId: 2}); err != nil {
		t.Fatal(err)
	}
	if len(color.cmds) != 1 || datatype.CommandID(color.cmds[0]) != colordef.CmdMoveToHueAndSaturation {
		t.Fatalf("color commands %v, want MoveToHueAndSaturation", color.cmds)
	}
	if len(level.applied) != 1 {
		t.Fatalf("applied %d times, want 1", len(level.applied))
	}
	if _, ok := level.applied[0][lvldef.AttrCurrentLevel]; ok {
		t.Fatalf("a null level was recalled: %+v", level.applied)
	}
}

// commandLevel is a host's own LevelControl server that implements no
// [core.SceneValuesApplier]: it records the commands it receives.
type commandLevel struct {
	level  sceneLevel
	cmds   []uint32
	fields []any
}

func (s *commandLevel) MatterRead(ctx context.Context, a datatype.AttributeID) (any, bool) {
	return s.level.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), a)
}

func (s *commandLevel) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{attrID}, nil
}

// MatterDescribe implements [contract.ClusterServer].
func (s *commandLevel) MatterDescribe() contract.ClusterDescription {
	d := s.level.MatterDescribe()
	d.ID = 0x0008
	return d
}

func (s *commandLevel) MatterInvoke(_ context.Context, cmd datatype.CommandID, fields any) (any, error) {
	s.cmds = append(s.cmds, uint32(cmd))
	s.fields = append(s.fields, fields)
	return nil, nil
}

// TestScenesRecallDrivesAForeignLevelControlThroughMoveToLevel: a
// LevelControl server that does not recall scene values itself has its
// stored CurrentLevel recalled through MoveToLevel with ExecuteIfOff and
// the scene's transition in tenths, as the OnOff and ColorControl
// fallbacks drive theirs through their commands. Mirrors matter.js
// packages/node/src/behaviors/level-control/LevelControlServer.ts:873-881 at
// 2fc8945be (#applySceneValues recalls the level through moveToLevelLogic
// with executeIfOff and the scene's transition).
func TestScenesRecallDrivesAForeignLevelControlThroughMoveToLevel(t *testing.T) {
	t.Parallel()
	lvl := uint8(77)
	level := &commandLevel{level: sceneLevel{level: &lvl}}
	if _, ok := any(level).(core.SceneValuesApplier); ok {
		t.Fatal("commandLevel must not implement SceneValuesApplier")
	}
	s, _ := scenesWith(t, level)
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	if r, _ := s.MatterInvoke(ctx, 0x04, scenesdef.StoreSceneRequest{SceneId: 1}); r.(scenesdef.StoreSceneResponse).Status != contract.StatusSuccess {
		t.Fatalf("StoreScene: %+v", r)
	}
	tt := uint32(1500)
	if _, err := s.MatterInvoke(ctx, 0x05, scenesdef.RecallSceneRequest{SceneId: 1, TransitionTime: new(spec.ValueOf(tt))}); err != nil {
		t.Fatalf("RecallScene: %v", err)
	}
	if len(level.cmds) != 1 || datatype.CommandID(level.cmds[0]) != lvldef.CmdMoveToLevel {
		t.Fatalf("level commands %v, want one MoveToLevel", level.cmds)
	}
	req, ok := level.fields[0].(lvldef.MoveToLevelRequest)
	if !ok || req.Level != 77 || req.TransitionTime.Null || req.TransitionTime.Value != 15 || req.OptionsMask != 1 || req.OptionsOverride != 1 {
		t.Fatalf("MoveToLevel %+v, want level 77 over 15 tenths with ExecuteIfOff", level.fields[0])
	}
}

// typedColor is a host's ColorControl server that answers EnhancedColorMode
// with the generated enum and CurrentSaturation as a nullable.
type typedColor struct{ sceneColor }

func (s *typedColor) MatterRead(ctx context.Context, a datatype.AttributeID) (any, bool) {
	switch a {
	case 0x0001:
		return spec.ValueOf(uint8(100)), true
	case 0x4001:
		return colordef.EnhancedColorModeEnum(s.mode), true
	}
	return s.sceneColor.MatterRead(ctx, a)
}

// TestScenesKeepEveryValueOfAForeignServer: StoreScene keeps a value
// whatever Go type the server gives it, and AddScene a color temperature up
// to its type's largest: its bounds are other attributes, which matter.js's
// schema does not apply (TestSceneableAttributesParityMatterJS).
func TestScenesKeepEveryValueOfAForeignServer(t *testing.T) {
	t.Parallel()
	s, _ := scenesWith(t, &typedColor{sceneColor{mode: 2, mired: 250}})
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	view := func(scene uint8) map[datatype.AttributeID]uint64 {
		t.Helper()
		r, err := s.MatterInvoke(ctx, 0x01, scenesdef.ViewSceneRequest{SceneId: scene})
		if err != nil {
			t.Fatal(err)
		}
		got := map[datatype.AttributeID]uint64{}
		for _, set := range *r.(scenesdef.ViewSceneResponse).ExtensionFieldSetStructs {
			for _, pair := range set.AttributeValueList {
				got[pair.AttributeId] = pairNumber(pair)
			}
		}
		return got
	}
	if _, err := s.MatterInvoke(ctx, 0x04, scenesdef.StoreSceneRequest{SceneId: 1}); err != nil {
		t.Fatal(err)
	}
	if got, want := view(1), map[datatype.AttributeID]uint64{0x0001: 100, 0x0007: 250, 0x4000: 0x2000, 0x4001: 2}; !maps.Equal(got, want) {
		t.Errorf("stored scene %v, want %v", got, want)
	}
	if r, err := s.MatterInvoke(ctx, 0x00, scenesdef.AddSceneRequest{SceneId: 2, ExtensionFieldSetStructs: []scenesdef.ExtensionFieldSetStruct{{
		ClusterId: 0x0300, AttributeValueList: []scenesdef.AttributeValuePairStruct{{AttributeId: 0x0007, ValueUnsigned16: new(uint16(65300))}},
	}}}); err != nil || r.(scenesdef.AddSceneResponse).Status != contract.StatusSuccess {
		t.Fatalf("AddScene: %+v, %v", r, err)
	}
	if got := view(2)[0x0007]; got != 65300 {
		t.Errorf("ColorTemperatureMireds %d, want 65300", got)
	}
}

// TestScenesRemoveAndCopy pins RemoveScene, RemoveAllScenes and both
// CopyScene modes, the fabric removal and the invalidation of the current
// scene.
func TestScenesRemoveAndCopy(t *testing.T) {
	t.Parallel()
	s, st := scenesWith(t, &sceneOnOff{on: true})
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	call := func(cmd datatype.CommandID, f any) any {
		t.Helper()
		r, err := s.MatterInvoke(ctx, cmd, f)
		if err != nil {
			t.Fatalf("command 0x%02X: %v", cmd, err)
		}
		return r
	}
	for _, id := range []uint8{1, 2, 3} {
		call(0x04, scenesdef.StoreSceneRequest{GroupId: 0x0101, SceneId: id})
	}
	// Copy all of 0x0101 to 0x0202, then one scene to a new id.
	if r := call(0x40, scenesdef.CopySceneRequest{Mode: scenesdef.CopyModeCopyAllScenes, GroupIdentifierFrom: 0x0101, GroupIdentifierTo: 0x0202}).(scenesdef.CopySceneResponse); r.Status != contract.StatusSuccess {
		t.Fatalf("CopyScene all: %+v", r)
	}
	if r := call(0x40, scenesdef.CopySceneRequest{GroupIdentifierFrom: 0x0101, SceneIdentifierFrom: 9, GroupIdentifierTo: 0x0202, SceneIdentifierTo: 7}).(scenesdef.CopySceneResponse); r.Status != contract.StatusNotFound {
		t.Fatalf("CopyScene of a missing scene: %+v, want NOT_FOUND", r)
	}
	if r := call(0x40, scenesdef.CopySceneRequest{GroupIdentifierFrom: 0x0999}).(scenesdef.CopySceneResponse); r.Status != contract.StatusInvalidCommand {
		t.Fatalf("CopyScene from an unknown group: %+v, want INVALID_COMMAND", r)
	}
	m := call(0x06, scenesdef.GetSceneMembershipRequest{GroupId: 0x0202}).(scenesdef.GetSceneMembershipResponse)
	if len(*m.SceneList) != 3 {
		t.Fatalf("membership of 0x0202 after the copy: %v", *m.SceneList)
	}
	if r := call(0x02, scenesdef.RemoveSceneRequest{GroupId: 0x0101, SceneId: 3}).(scenesdef.RemoveSceneResponse); r.Status != contract.StatusSuccess {
		t.Fatalf("RemoveScene: %+v", r)
	}
	if r := call(0x02, scenesdef.RemoveSceneRequest{GroupId: 0x0101, SceneId: 3}).(scenesdef.RemoveSceneResponse); r.Status != contract.StatusNotFound {
		t.Fatalf("RemoveScene twice: %+v, want NOT_FOUND", r)
	}
	if r := call(0x02, scenesdef.RemoveSceneRequest{GroupId: 0x0101, SceneId: 255}).(scenesdef.RemoveSceneResponse); r.Status != contract.StatusConstraintError {
		t.Fatalf("RemoveScene 255: %+v", r)
	}
	if r := call(0x03, scenesdef.RemoveAllScenesRequest{GroupId: 0x0101}).(scenesdef.RemoveAllScenesResponse); r.Status != contract.StatusSuccess {
		t.Fatalf("RemoveAllScenes: %+v", r)
	}
	if r := call(0x03, scenesdef.RemoveAllScenesRequest{GroupId: 0x0999}).(scenesdef.RemoveAllScenesResponse); r.Status != contract.StatusInvalidCommand {
		t.Fatalf("RemoveAllScenes of an unknown group: %+v", r)
	}
	if m := call(0x06, scenesdef.GetSceneMembershipRequest{GroupId: 0x0999}).(scenesdef.GetSceneMembershipResponse); m.Status != contract.StatusInvalidCommand {
		t.Fatalf("membership of an unknown group: %+v", m)
	}

	// The current scene loses its validity on a state-changing command,
	// and a fabric's removal takes its scenes and info along.
	call(0x05, scenesdef.RecallSceneRequest{GroupId: 0x0202, SceneId: 1})
	info := func() []scenesdef.SceneInfoStruct {
		v, _ := s.MatterRead(ctx, 0x0002)
		return v.([]scenesdef.SceneInfoStruct)
	}
	if !info()[0].SceneValid {
		t.Fatal("the recalled scene is not valid")
	}
	st.InvalidateCurrentScene()
	if info()[0].SceneValid {
		t.Fatal("InvalidateCurrentScene left the scene valid")
	}
	st.RemoveScenesForFabric(1)
	if info()[0].SceneCount != 0 {
		t.Fatalf("scenes left after the fabric's removal: %+v", info())
	}
}

// TestScenesCommandGates pins the gates in front of every command: an
// accessing fabric, the request type, a known command, and the cluster's
// read-only attributes and privileges.
func TestScenesCommandGates(t *testing.T) {
	t.Parallel()
	s, _ := scenesWith(t)
	if _, err := s.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x01, scenesdef.ViewSceneRequest{}); scenesStatus(t, err) != contract.StatusUnsupportedAccess {
		t.Errorf("without a fabric: %v", err)
	}
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	for _, cmd := range []uint32{0x00, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x40} {
		if _, err := s.MatterInvoke(ctx, datatype.CommandID(cmd), "wrong"); scenesStatus(t, err) != contract.StatusInvalidCommand {
			t.Errorf("command 0x%02X with wrong fields: %v", cmd, err)
		}
	}
	if _, err := s.MatterInvoke(ctx, 0x41, nil); err == nil {
		t.Error("an unknown command was accepted")
	}
	if _, err := s.MatterInvoke(ctx, 0x05, scenesdef.RecallSceneRequest{SceneId: 3}); scenesStatus(t, err) != contract.StatusNotFound {
		t.Errorf("RecallScene of a missing scene: %v", err)
	}
	if _, err := s.MatterInvoke(ctx, 0x05, scenesdef.RecallSceneRequest{GroupId: 7}); scenesStatus(t, err) != contract.StatusInvalidCommand {
		t.Errorf("RecallScene in an unknown group: %v", err)
	}
	if _, err := s.MatterWrite(ctx, 0x0001, uint16(1)); err == nil {
		t.Error("SceneTableSize was writable")
	}
	if s.MatterDescribe().ID != 0x0062 || len(s.MatterDescribe().Attributes) == 0 || len(s.MatterDescribe().Reportable) == 0 {
		t.Error("cluster identity or attribute lists missing")
	}
	if max(datatype.PrivilegeOperate, s.MatterDescribe().InvokePrivilege[0x00]) != 4 || max(datatype.PrivilegeOperate, s.MatterDescribe().InvokePrivilege[0x01]) != 3 {
		t.Error("AddScene needs Manage, ViewScene Operate")
	}
	if _, err := core.NewScenesManagement(core.ScenesConfig{Version: versiontest.Profile()}); err == nil {
		t.Error("a server without state was built")
	}
	if _, err := core.LoadScenesState([]byte("not json"), core.ScenesStateConfig{Version: versiontest.Profile()}); err == nil {
		t.Error("a corrupt table was loaded")
	}
}

// sceneApplier is a ColorControl server that recalls its scene values
// itself (core.SceneValuesApplier, matter.js implementScenes).
type sceneApplier struct {
	sceneColor
	values map[datatype.AttributeID]uint64
	ms     uint32
	// refuse is the apply's error.
	refuse error
}

func (s *sceneApplier) MatterApplySceneValues(_ context.Context, values map[datatype.AttributeID]uint64, transitionMs uint32) error {
	s.values, s.ms = values, transitionMs
	return s.refuse
}

// TestScenesRecallGoesOnPastARefusedApply, as matter.js
// ScenesManagementServer.ts:918-922 and :461-462 at 2fc8945be do it, not
// chip's fail-fast SceneApplyEFS: a cluster whose apply fails is logged at
// Warn, the other clusters are still applied, and the recall answers
// Success with the scene current.
func TestScenesRecallGoesOnPastARefusedApply(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	st := mustNew(core.NewScenesState(core.ScenesStateConfig{Version: versiontest.Profile(), Logger: slog.New(slog.NewTextHandler(&logs, nil))}))
	lvl := uint8(80)
	level := &sceneLevel{level: &lvl}
	color := &sceneApplier{sceneColor: sceneColor{mode: 2, mired: 300}, refuse: errors.New("writer refused")}
	siblings := []contract.ClusterServer{color, level}
	s, err := core.NewScenesManagement(core.ScenesConfig{
		Version:     versiontest.Profile(),
		State:       st,
		Siblings:    func() []contract.ClusterServer { return siblings },
		GroupKnown:  func(context.Context, datatype.FabricIndex, datatype.GroupID) bool { return true },
		ListFabrics: func(context.Context) ([]datatype.FabricIndex, error) { return []datatype.FabricIndex{1}, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	if _, err := s.MatterInvoke(ctx, 0x04, scenesdef.StoreSceneRequest{SceneId: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MatterInvoke(ctx, 0x05, scenesdef.RecallSceneRequest{SceneId: 1}); err != nil {
		t.Fatalf("RecallScene with a refusing ColorControl: %v, want Success", err)
	}
	if color.values == nil {
		t.Fatal("ColorControl's apply was not called")
	}
	if len(level.applied) != 1 || level.applied[0][0x0000] != 80 {
		t.Fatalf("LevelControl applied %v, want the scene's level past the refused ColorControl", level.applied)
	}
	v, _ := s.MatterRead(ctx, 0x0002)
	if info := v.([]scenesdef.SceneInfoStruct); len(info) != 1 || !info[0].SceneValid || info[0].CurrentScene != 1 {
		t.Fatalf("SceneInfo %+v, want scene 1 current and valid", info)
	}
	if !strings.Contains(logs.String(), "level=WARN") || !strings.Contains(logs.String(), "writer refused") {
		t.Fatalf("the refusal was not logged at Warn: %q", logs.String())
	}
}

// TestScenesRecallThroughTheServersApplier: a server that implements
// SceneValuesApplier receives the scene's non-null values and the
// transition in milliseconds instead of the module's commands.
func TestScenesRecallThroughTheServersApplier(t *testing.T) {
	t.Parallel()
	color := &sceneApplier{sceneColor: sceneColor{mode: 2, mired: 300}}
	s, _ := scenesWith(t, color)
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	s.MatterInvoke(ctx, 0x04, scenesdef.StoreSceneRequest{SceneId: 1})
	tt := uint32(1500)
	if _, err := s.MatterInvoke(ctx, 0x05, scenesdef.RecallSceneRequest{SceneId: 1, TransitionTime: new(spec.ValueOf(tt))}); err != nil {
		t.Fatal(err)
	}
	if len(color.cmds) != 0 {
		t.Fatalf("commands %v reached a server that applies its scene itself", color.cmds)
	}
	if color.ms != 1500 || color.values[0x0007] != 300 || color.values[0x4001] != 2 || color.values[0x0001] != 100 || color.values[0x4000] != 0x2000 {
		t.Fatalf("applied %v over %d ms", color.values, color.ms)
	}
}

// TestScenesGroupZeroIsRefusedInAGroupSession holds every scene command to
// matter.js packages/node/src/behaviors/scenes-management/
// ScenesManagementServer.ts:234-243 at 2fc8945be
// (#assertSceneCommandParameter, which all eight commands call): a group
// message whose GroupID is 0 fails with INVALID_COMMAND and changes
// nothing — CopyScene for either of its groups (:497-505); a unicast
// command on group 0 and a group message on a known group run.
func TestScenesGroupZeroIsRefusedInAGroupSession(t *testing.T) {
	t.Parallel()
	light := &sceneOnOff{on: true}
	s, _ := scenesWith(t, light)
	unicast := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	group := contract.WithSubject(unicast, func() contract.Subject {
		s := contract.SubjectOf(unicast)
		s.AuthMode = datatype.AuthModeGroup
		s.Group = contract.GroupSubject{GroupID: 0x0101, HasValidMapping: true, Endpoints: []datatype.EndpointNumber{1}}
		return s
	}())
	if r, err := s.MatterInvoke(unicast, 0x04, scenesdef.StoreSceneRequest{SceneId: 1}); err != nil || r.(scenesdef.StoreSceneResponse).Status != contract.StatusSuccess {
		t.Fatalf("StoreScene on group 0 over unicast: %+v, %v", r, err)
	}
	light.on = false
	for _, c := range []struct {
		name   string
		cmd    datatype.CommandID
		fields any
	}{
		{"AddScene", 0x00, scenesdef.AddSceneRequest{SceneId: 2}},
		{"ViewScene", 0x01, scenesdef.ViewSceneRequest{SceneId: 1}},
		{"RemoveScene", 0x02, scenesdef.RemoveSceneRequest{SceneId: 1}},
		{"RemoveAllScenes", 0x03, scenesdef.RemoveAllScenesRequest{}},
		{"StoreScene", 0x04, scenesdef.StoreSceneRequest{SceneId: 3}},
		{"RecallScene", 0x05, scenesdef.RecallSceneRequest{SceneId: 1}},
		{"GetSceneMembership", 0x06, scenesdef.GetSceneMembershipRequest{}},
		{"CopyScene from group 0", 0x40, scenesdef.CopySceneRequest{GroupIdentifierFrom: 0, SceneIdentifierFrom: 1, GroupIdentifierTo: 0x0101, SceneIdentifierTo: 1}},
		{"CopyScene to group 0", 0x40, scenesdef.CopySceneRequest{GroupIdentifierFrom: 0x0101, SceneIdentifierFrom: 1, GroupIdentifierTo: 0, SceneIdentifierTo: 4}},
	} {
		_, err := s.MatterInvoke(group, c.cmd, c.fields)
		if err == nil {
			t.Errorf("%s with GroupID 0 in a group message succeeded", c.name)
			continue
		}
		if got := scenesStatus(t, err); got != contract.StatusInvalidCommand {
			t.Errorf("%s with GroupID 0 in a group message: status 0x%02X, want INVALID_COMMAND", c.name, uint8(got))
		}
	}
	if light.on {
		t.Error("a refused RecallScene applied the scene")
	}
	r, _ := s.MatterInvoke(unicast, 0x06, scenesdef.GetSceneMembershipRequest{})
	if m := r.(scenesdef.GetSceneMembershipResponse); len(*m.SceneList) != 1 || (*m.SceneList)[0] != 1 {
		t.Errorf("group 0 holds scenes %v after the refused commands, want [1]", *m.SceneList)
	}
	if r, err := s.MatterInvoke(group, 0x04, scenesdef.StoreSceneRequest{GroupId: 0x0101, SceneId: 5}); err != nil || r.(scenesdef.StoreSceneResponse).Status != contract.StatusSuccess {
		t.Errorf("StoreScene on a known group in a group message: %+v, %v", r, err)
	}
}

// TestLoadScenesStateTakesItsConfig: LoadScenesState keeps a restored
// table as its configuration says — what the restore holds to the rules
// is logged through cfg.Logger, not the process logger (ADR 0026
// principle 9) — and refuses a configuration with Load or Save, since
// data is the table.
func TestLoadScenesStateTakesItsConfig(t *testing.T) {
	t.Parallel()
	load := func(context.Context) ([]byte, error) { return nil, nil }
	save := func(context.Context, []byte) error { return nil }
	for name, cfg := range map[string]core.ScenesStateConfig{"Load": {Version: versiontest.Profile(), Load: load}, "Save": {Version: versiontest.Profile(), Save: save}} {
		if _, err := core.LoadScenesState(nil, cfg); err == nil {
			t.Errorf("a configuration with %s was taken", name)
		}
	}
	data, err := json.Marshal([]core.SceneEntry{{FabricIndex: 1, SceneID: 1}, {FabricIndex: 1, SceneID: 1}})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	st, err := core.LoadScenesState(data, core.ScenesStateConfig{Version: versiontest.Profile(), Logger: slog.New(slog.NewTextHandler(&buf, nil))})
	if err != nil || st == nil {
		t.Fatalf("LoadScenesState: %v", err)
	}
	if !strings.Contains(buf.String(), "stored scene table held to the rules") {
		t.Errorf("the duplicate the restore dropped was not logged through cfg.Logger; got %q", buf.String())
	}
}

// pairNumber is the number an unsigned 8- or 16-bit pair carries.
func pairNumber(p scenesdef.AttributeValuePairStruct) uint64 {
	switch {
	case p.ValueUnsigned8 != nil:
		return uint64(*p.ValueUnsigned8)
	case p.ValueUnsigned16 != nil:
		return uint64(*p.ValueUnsigned16)
	}
	return 0
}
