// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

// CameraAvSettingsUserLevelManagement: a port of connectedhomeip
// src/app/clusters/camera-av-settings-user-level-management-server/tests/
// TestCameraAvSettingsUserLevelManagementCluster.cpp by meaning, the
// line numbers at 043d5633. chip's fixture
// (TestCameraAvSettingsUserLevelManagementCluster.cpp:108-132) is every feature
// with five presets on a delegate that accepts everything
// (TestCameraAvSettingsUserLevelManagementCluster.cpp:58-106,
// MockCameraAvSettingsUserLevelManagementDelegate, here mockPTZ); chip's
// HandleMPTZ… calls are the server's MatterInvoke, chip's
// OnPhysicalMovementComplete the server's PhysicalMovementComplete, and a
// Shutdown and Startup over the same storage a new server built from the state
// the host persisted (cluster/camera doc, Persistence).
//
// Not ported: the five cases of
// TestMigrateCameraAvSettingsUserLevelManagementMigration
// (TestCameraAvSettingsUserLevelManagementCluster.cpp:1302-1448) — they
// test chip's move from its SafeAttributePersistenceProvider to the
// attribute storage, a storage layout this module never had; the seven
// cases on preset names at and past the maximum length
// (MPTZPresetHelperRejectsOverlengthNames to
// MPTZPresetsSkipOverlengthStoredNames,
// TestCameraAvSettingsUserLevelManagementCluster.cpp:385-733); and
// TestReadClusterRevision
// (TestCameraAvSettingsUserLevelManagementCluster.cpp:165-170).
package camera_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/camera"
	"thingfabric.dev/go-fabric/cluster/spec"
	avdef "thingfabric.dev/go-fabric/cluster/spec/cameraavsettingsuserlevelmanagement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
)

// mockPTZ is MockCameraAvSettingsUserLevelManagementDelegate (TestCameraAvSettingsUserLevelManagementCluster.cpp:58-106):
// every movement, preset and viewport change succeeds.
type mockPTZ struct{ moves []avdef.MPTZStruct }

func (m *mockPTZ) MptzSetPosition(_ context.Context, target avdef.MPTZStruct) error {
	m.moves = append(m.moves, target)
	return nil
}

func (m *mockPTZ) MptzRelativeMove(_ context.Context, target avdef.MPTZStruct) error {
	m.moves = append(m.moves, target)
	return nil
}

func (m *mockPTZ) MptzMoveToPreset(_ context.Context, _ uint8, target avdef.MPTZStruct) error {
	m.moves = append(m.moves, target)
	return nil
}

func (*mockPTZ) MptzSavePreset(context.Context, uint8) error   { return nil }
func (*mockPTZ) MptzRemovePreset(context.Context, uint8) error { return nil }

func (*mockPTZ) DptzSetViewport(context.Context, uint16, avdef.ViewportStruct) error { return nil }

func (*mockPTZ) DptzRelativeMove(context.Context, avdef.DptzRelativeMoveRequest) (avdef.ViewportStruct, error) {
	return avdef.ViewportStruct{}, nil
}

const testMaxPresets uint8 = 5 // TestCameraAvSettingsUserLevelManagementCluster.cpp:56

const allFeatures = avdef.FeatureDigitalPtz | avdef.FeatureMechanicalPan | avdef.FeatureMechanicalTilt |
	avdef.FeatureMechanicalZoom | avdef.FeatureMechanicalPresets

func newAvSettings(t *testing.T, edit ...func(*camera.AvSettingsConfig)) *camera.AvSettings {
	t.Helper()
	m := &mockPTZ{}
	cfg := camera.AvSettingsConfig{Version: versiontest.Profile(), Features: allFeatures, MaxPresets: testMaxPresets, Mechanical: m, Digital: m}
	for _, e := range edit {
		e(&cfg)
	}
	a, err := camera.NewAvSettings(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// restart is chip's Shutdown and Startup over the same storage: a new
// server from the state the host persisted.
func restart(t *testing.T, a *camera.AvSettings) *camera.AvSettings {
	t.Helper()
	pos := a.Position()
	return newAvSettings(t, func(cfg *camera.AvSettingsConfig) {
		cfg.MptzPosition, cfg.MptzPresets, cfg.DptzStreams = &pos, a.Presets(), a.Streams()
	})
}

func invokeAv(a *camera.AvSettings, cmd datatype.CommandID, req any) error {
	_, err := a.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), cmd, req)
	return err
}

func readAv[T any](t *testing.T, a *camera.AvSettings, attrID datatype.AttributeID) T {
	t.Helper()
	v, ok := a.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attrID)
	if !ok {
		t.Fatalf("attribute 0x%04X not readable", attrID)
	}
	got, ok := v.(T)
	if !ok {
		t.Fatalf("attribute 0x%04X is %T", attrID, v)
	}
	return got
}

func wantMovement(t *testing.T, a *camera.AvSettings, want avdef.PhysicalMovementEnum) {
	t.Helper()
	if got := avdef.PhysicalMovementEnum(readAv[uint8](t, a, avdef.AttrMovementState)); got != want {
		t.Fatalf("MovementState %d, want %d", got, want)
	}
}

func wantPosition(t *testing.T, a *camera.AvSettings, pan, tilt int16, zoom uint8) {
	t.Helper()
	p := readAv[avdef.MPTZStruct](t, a, avdef.AttrMptzPosition)
	if p.Pan == nil || *p.Pan != pan || p.Tilt == nil || *p.Tilt != tilt || p.Zoom == nil || *p.Zoom != zoom {
		t.Fatalf("MPTZPosition %v/%v/%v, want %d/%d/%d", deref(p.Pan), deref(p.Tilt), deref(p.Zoom), pan, tilt, zoom)
	}
}

func deref[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

func presetsOf(t *testing.T, a *camera.AvSettings) []avdef.MPTZPresetStruct {
	t.Helper()
	return readAv[spec.List[avdef.MPTZPresetStruct]](t, a, avdef.AttrMptzPresets)
}

func streamsOf(t *testing.T, a *camera.AvSettings) []avdef.DPTZStruct {
	t.Helper()
	return readAv[spec.List[avdef.DPTZStruct]](t, a, avdef.AttrDptzStreams)
}

// The mid-points of TestCameraAvSettingsUserLevelManagementCluster.cpp:239-241: pan 180, tilt 180, zoom 49.
var (
	testPan  = (camera.PanMaxMaxValue - camera.PanMinMinValue) / 2
	testTilt = (camera.TiltMaxMaxValue - camera.TiltMinMinValue) / 2
	testZoom = (camera.ZoomMaxMaxValue - camera.ZoomMinValue) / 2
)

func setPosition(t *testing.T, a *camera.AvSettings) {
	t.Helper()
	pan, tilt, zoom := testPan, testTilt, testZoom
	if err := invokeAv(a, avdef.CmdMptzSetPosition, avdef.MptzSetPositionRequest{Pan: &pan, Tilt: &tilt, Zoom: &zoom}); err != nil {
		t.Fatal(err)
	}
}

func savePreset(t *testing.T, a *camera.AvSettings, id uint8, name string) {
	t.Helper()
	if err := invokeAv(a, avdef.CmdMptzSavePreset, avdef.MptzSavePresetRequest{PresetId: &id, Name: name}); err != nil {
		t.Fatal(err)
	}
}

var fullHD = avdef.ViewportStruct{X1: 0, Y1: 0, X2: 1920, Y2: 1080} // TestCameraAvSettingsUserLevelManagementCluster.cpp:952

func TestChipAvSettings(t *testing.T) { //nolint:gocognit,gocyclo,funlen // one subtest per chip TEST_F
	t.Run("TestAttributes", func(t *testing.T) { // TestCameraAvSettingsUserLevelManagementCluster.cpp:134-149
		a := newAvSettings(t)
		for _, id := range []datatype.AttributeID{
			avdef.AttrMptzPosition, avdef.AttrMaxPresets, avdef.AttrMptzPresets, avdef.AttrDptzStreams, avdef.AttrZoomMax,
			avdef.AttrTiltMin, avdef.AttrTiltMax, avdef.AttrPanMin, avdef.AttrPanMax, avdef.AttrMovementState,
		} {
			if !slices.Contains(a.MatterDescribe().Attributes, id) {
				t.Errorf("attribute 0x%04X not listed", id)
			}
		}
	})
	t.Run("TestCommands", func(t *testing.T) {
		// TestCommands, TestCameraAvSettingsUserLevelManagementCluster.cpp:151-163.
		want := []datatype.CommandID{
			avdef.CmdMptzSetPosition, avdef.CmdMptzRelativeMove, avdef.CmdMptzMoveToPreset, avdef.CmdMptzSavePreset,
			avdef.CmdMptzRemovePreset, avdef.CmdDptzSetViewport, avdef.CmdDptzRelativeMove,
		}
		if got := newAvSettings(t).MatterDescribe().AcceptedCommands; !slices.Equal(got, want) {
			t.Fatalf("accepted %v, want %v", got, want)
		}
	})
	t.Run("ReadAllAttributesWithClusterTesterTest", func(t *testing.T) { // TestCameraAvSettingsUserLevelManagementCluster.cpp:172-229
		a := newAvSettings(t)
		if got := readAv[uint8](t, a, avdef.AttrMaxPresets); got != testMaxPresets {
			t.Fatalf("MaxPresets %d", got)
		}
		zoomMax := readAv[uint8](t, a, avdef.AttrZoomMax)
		tiltMin, tiltMax := readAv[int16](t, a, avdef.AttrTiltMin), readAv[int16](t, a, avdef.AttrTiltMax)
		panMin, panMax := readAv[int16](t, a, avdef.AttrPanMin), readAv[int16](t, a, avdef.AttrPanMax)
		if zoomMax < camera.ZoomMaxMinValue || zoomMax > camera.ZoomMaxMaxValue ||
			tiltMin < camera.TiltMinMinValue || tiltMin > camera.TiltMinMaxValue ||
			tiltMax < camera.TiltMaxMinValue || tiltMax > camera.TiltMaxMaxValue ||
			panMin < camera.PanMinMinValue || panMin > camera.PanMinMaxValue ||
			panMax < camera.PanMaxMinValue || panMax > camera.PanMaxMaxValue {
			t.Fatalf("limits zoom %d tilt %d..%d pan %d..%d", zoomMax, tiltMin, tiltMax, panMin, panMax)
		}
		p := readAv[avdef.MPTZStruct](t, a, avdef.AttrMptzPosition)
		if *p.Pan < panMin || *p.Pan > panMax || *p.Tilt < tiltMin || *p.Tilt > tiltMax || *p.Zoom < camera.ZoomMinValue || *p.Zoom > zoomMax {
			t.Fatalf("MPTZPosition %d/%d/%d outside the limits", *p.Pan, *p.Tilt, *p.Zoom)
		}
		wantMovement(t, a, avdef.PhysicalMovementIdle)
		if len(presetsOf(t, a)) != 0 || len(streamsOf(t, a)) != 0 {
			t.Fatal("presets or streams at start-up")
		}
	})
	t.Run("ExecuteMPTZSetPositionCommandTest", func(t *testing.T) { // TestCameraAvSettingsUserLevelManagementCluster.cpp:231-279
		a := newAvSettings(t)
		setPosition(t, a)
		wantMovement(t, a, avdef.PhysicalMovementMoving)
		a.PhysicalMovementComplete(context.Background(), nil)
		wantPosition(t, a, testPan, testTilt, testZoom)
		wantMovement(t, a, avdef.PhysicalMovementIdle)
	})
	t.Run("ExecuteMPTZRelativeMoveCommandTest", func(t *testing.T) { // TestCameraAvSettingsUserLevelManagementCluster.cpp:281-331
		a := newAvSettings(t)
		start := readAv[avdef.MPTZStruct](t, a, avdef.AttrMptzPosition)
		dp, dt, dz := int16(10), int16(10), int8(10)
		if err := invokeAv(a, avdef.CmdMptzRelativeMove, avdef.MptzRelativeMoveRequest{PanDelta: &dp, TiltDelta: &dt, ZoomDelta: &dz}); err != nil {
			t.Fatal(err)
		}
		wantMovement(t, a, avdef.PhysicalMovementMoving)
		a.PhysicalMovementComplete(context.Background(), nil)
		wantPosition(t, a, *start.Pan+dp, *start.Tilt+dt, *start.Zoom+uint8(dz))
		wantMovement(t, a, avdef.PhysicalMovementIdle)
	})
	t.Run("ExecuteMPTZSavePresetCommandTest", func(t *testing.T) { // TestCameraAvSettingsUserLevelManagementCluster.cpp:333-383
		a := newAvSettings(t)
		if len(presetsOf(t, a)) != 0 {
			t.Fatal("presets at start-up")
		}
		savePreset(t, a, 2, "DefaultPreset")
		got := presetsOf(t, a)
		if len(got) != 1 || got[0].Name != "DefaultPreset" || got[0].PresetId != 2 {
			t.Fatalf("MPTZPresets %+v", got)
		}
		if id := a.NextPresetID(); id != 1 { // TestCameraAvSettingsUserLevelManagementCluster.cpp:381-382
			t.Fatalf("next preset id %d, want 1", id)
		}
	})
	t.Run("ExecuteMPTZMoveToPresetCommandTest", func(t *testing.T) { // TestCameraAvSettingsUserLevelManagementCluster.cpp:735-861
		a := newAvSettings(t)
		move := avdef.MptzMoveToPresetRequest{PresetId: 2}
		if got := statusOf(invokeAv(a, avdef.CmdMptzMoveToPreset, move)); got != contract.StatusNotFound {
			t.Fatalf("MoveToPreset without presets: %s", got)
		}
		savePreset(t, a, 2, "DefaultPreset")
		preset := presetsOf(t, a)[0].Settings
		setPosition(t, a)
		a.PhysicalMovementComplete(context.Background(), nil)
		wantPosition(t, a, testPan, testTilt, testZoom)
		if err := invokeAv(a, avdef.CmdMptzMoveToPreset, move); err != nil {
			t.Fatal(err)
		}
		wantMovement(t, a, avdef.PhysicalMovementMoving)
		a.PhysicalMovementComplete(context.Background(), nil)
		wantMovement(t, a, avdef.PhysicalMovementIdle)
		wantPosition(t, a, *preset.Pan, *preset.Tilt, *preset.Zoom)
	})
	t.Run("ExecuteMPTZRemovePresetCommandTest", func(t *testing.T) { // TestCameraAvSettingsUserLevelManagementCluster.cpp:863-934
		a := newAvSettings(t)
		remove := avdef.MptzRemovePresetRequest{PresetId: 2}
		if got := statusOf(invokeAv(a, avdef.CmdMptzRemovePreset, remove)); got != contract.StatusNotFound {
			t.Fatalf("RemovePreset without presets: %s", got)
		}
		savePreset(t, a, 2, "DefaultPreset")
		if len(presetsOf(t, a)) != 1 {
			t.Fatal("no preset saved")
		}
		if err := invokeAv(a, avdef.CmdMptzRemovePreset, remove); err != nil {
			t.Fatal(err)
		}
		if len(presetsOf(t, a)) != 0 {
			t.Fatal("preset not removed")
		}
	})
	t.Run("ExecuteDPTZSetViewportCommandTest", func(t *testing.T) { // TestCameraAvSettingsUserLevelManagementCluster.cpp:936-1013
		a := newAvSettings(t)
		req := avdef.DptzSetViewportRequest{VideoStreamId: 1, Viewport: fullHD}
		if got := statusOf(invokeAv(a, avdef.CmdDptzSetViewport, req)); got != contract.StatusNotFound {
			t.Fatalf("SetViewport without streams: %s", got)
		}
		a.AddMoveCapableVideoStream(context.Background(), 1, fullHD)
		if got := streamsOf(t, a); len(got) != 1 || got[0] != (avdef.DPTZStruct{VideoStreamId: 1, Viewport: fullHD}) {
			t.Fatalf("DPTZStreams %+v", got)
		}
		hd := avdef.ViewportStruct{X1: 0, Y1: 0, X2: 1280, Y2: 720} // TestCameraAvSettingsUserLevelManagementCluster.cpp:986
		req.Viewport = hd
		if err := invokeAv(a, avdef.CmdDptzSetViewport, req); err != nil {
			t.Fatal(err)
		}
		if got := streamsOf(t, a); len(got) != 1 || got[0].Viewport != hd {
			t.Fatalf("DPTZStreams %+v", got)
		}
	})
	t.Run("ExecuteDPTZRelativeMoveCommandTest", func(t *testing.T) { // TestCameraAvSettingsUserLevelManagementCluster.cpp:1015-1085
		a := newAvSettings(t)
		dx, dy, dz, dzFail := int16(100), int16(100), int8(-50), int8(120)
		req := avdef.DptzRelativeMoveRequest{VideoStreamId: 1, DeltaX: &dx, DeltaY: &dy, ZoomDelta: &dz}
		if got := statusOf(invokeAv(a, avdef.CmdDptzRelativeMove, req)); got != contract.StatusNotFound {
			t.Fatalf("RelativeMove without streams: %s", got)
		}
		a.AddMoveCapableVideoStream(context.Background(), 1, fullHD)
		if err := invokeAv(a, avdef.CmdDptzRelativeMove, req); err != nil {
			t.Fatal(err)
		}
		req.ZoomDelta = &dzFail
		if got := statusOf(invokeAv(a, avdef.CmdDptzRelativeMove, req)); got != contract.StatusConstraintError {
			t.Fatalf("RelativeMove with ZoomDelta 120: %s", got)
		}
	})
	t.Run("ExecuteMPTZPositionPersistenceTest", func(t *testing.T) { // TestCameraAvSettingsUserLevelManagementCluster.cpp:1087-1119
		a := newAvSettings(t)
		pan, tilt, zoom := testPan, testTilt, testZoom
		a.SetPosition(context.Background(), &pan, &tilt, &zoom)
		wantPosition(t, a, testPan, testTilt, testZoom)
		wantPosition(t, restart(t, a), testPan, testTilt, testZoom)
	})
	t.Run("ExecuteMPTZPresetsPersistenceTest", func(t *testing.T) { // TestCameraAvSettingsUserLevelManagementCluster.cpp:1121-1189
		a := newAvSettings(t)
		savePreset(t, a, 2, "DefaultPreset")
		check := func(got []avdef.MPTZPresetStruct) {
			t.Helper()
			if len(got) != 1 || got[0].Name != "DefaultPreset" || got[0].PresetId != 2 {
				t.Fatalf("MPTZPresets %+v", got)
			}
			s := got[0].Settings
			if *s.Pan != camera.DefaultPan || *s.Tilt != camera.DefaultTilt || *s.Zoom != camera.DefaultZoom {
				t.Fatalf("preset settings %d/%d/%d", *s.Pan, *s.Tilt, *s.Zoom)
			}
		}
		check(presetsOf(t, a))
		check(presetsOf(t, restart(t, a)))
	})
	t.Run("ExecuteDPTZStreamsPersistenceTest", func(t *testing.T) { // TestCameraAvSettingsUserLevelManagementCluster.cpp:1191-1245
		a := newAvSettings(t)
		a.AddMoveCapableVideoStream(context.Background(), 1, fullHD)
		want := []avdef.DPTZStruct{{VideoStreamId: 1, Viewport: fullHD}}
		if got := streamsOf(t, a); !slices.Equal(got, want) {
			t.Fatalf("DPTZStreams %+v", got)
		}
		if got := streamsOf(t, restart(t, a)); !slices.Equal(got, want) {
			t.Fatalf("DPTZStreams after the restart %+v", got)
		}
	})
}

// TestAvSettingsRules holds chip's rules no case of that file reaches
// (CameraAvSettingsUserLevelManagementLogic.cpp at 043d5633): the feature
// gates and limits of MPTZSetPosition (CameraAvSettingsUserLevelManagementLogic.cpp:727-789), BUSY while a
// movement runs (CameraAvSettingsUserLevelManagementLogic.cpp:794), the clamp of MPTZRelativeMove (CameraAvSettingsUserLevelManagementLogic.cpp:855-863), the
// preset id range and RESOURCE_EXHAUSTED (CameraAvSettingsUserLevelManagementLogic.cpp:1054, CameraAvSettingsUserLevelManagementLogic.cpp:1078), the next free
// preset id (CameraAvSettingsUserLevelManagementLogic.cpp:599-635) and its start past a restored preset
// (skipTakenPresetID), a failed movement (CameraAvSettingsUserLevelManagementLogic.cpp:1286-1293), the start-up
// feature check (CameraAvSettingsUserLevelManagementLogic.cpp:59-64) and the ports a feature needs.
func TestAvSettingsRules(t *testing.T) { //nolint:funlen // one subtest per rule
	t.Run("MPTZSetPosition", func(t *testing.T) {
		a := newAvSettings(t, func(cfg *camera.AvSettingsConfig) { cfg.Features = avdef.FeatureMechanicalPan })
		tilt, pan, far := int16(1), int16(10), int16(181)
		if got := statusOf(invokeAv(a, avdef.CmdMptzSetPosition, avdef.MptzSetPositionRequest{Tilt: &tilt})); got != contract.StatusInvalidCommand {
			t.Fatalf("Tilt without MTILT: %s", got)
		}
		if got := statusOf(invokeAv(a, avdef.CmdMptzSetPosition, avdef.MptzSetPositionRequest{Pan: &far})); got != contract.StatusConstraintError {
			t.Fatalf("Pan 181: %s", got)
		}
		if got := statusOf(invokeAv(a, avdef.CmdMptzSetPosition, avdef.MptzSetPositionRequest{})); got != contract.StatusInvalidCommand {
			t.Fatalf("no value: %s", got)
		}
		if err := invokeAv(a, avdef.CmdMptzSetPosition, avdef.MptzSetPositionRequest{Pan: &pan}); err != nil {
			t.Fatal(err)
		}
		if got := statusOf(invokeAv(a, avdef.CmdMptzSetPosition, avdef.MptzSetPositionRequest{Pan: &pan})); got != contract.StatusBusy {
			t.Fatalf("while moving: %s", got)
		}
		a.PhysicalMovementComplete(context.Background(), spec.Errorf(contract.StatusFailure, "stalled"))
		if p := a.Position(); *p.Pan != camera.DefaultPan || a.MovementState() != avdef.PhysicalMovementIdle {
			t.Fatalf("after a failed movement: pan %d, state %d", *p.Pan, a.MovementState())
		}
	})
	t.Run("MPTZRelativeMove clamps to the limits", func(t *testing.T) {
		a := newAvSettings(t, func(cfg *camera.AvSettingsConfig) { cfg.PanMax = ptr(int16(20)) })
		d, tooFar := int16(50), int16(201)
		if got := statusOf(invokeAv(a, avdef.CmdMptzRelativeMove, avdef.MptzRelativeMoveRequest{PanDelta: &tooFar})); got != contract.StatusConstraintError {
			t.Fatalf("PanDelta beyond the range: %s", got)
		}
		if err := invokeAv(a, avdef.CmdMptzRelativeMove, avdef.MptzRelativeMoveRequest{PanDelta: &d}); err != nil {
			t.Fatal(err)
		}
		a.PhysicalMovementComplete(context.Background(), nil)
		if p := a.Position(); *p.Pan != 20 {
			t.Fatalf("pan %d, want the PanMax 20", *p.Pan)
		}
	})
	t.Run("presets", func(t *testing.T) {
		a := newAvSettings(t, func(cfg *camera.AvSettingsConfig) { cfg.MaxPresets = 2 })
		zero := uint8(0)
		if got := statusOf(invokeAv(a, avdef.CmdMptzSavePreset, avdef.MptzSavePresetRequest{PresetId: &zero, Name: "x"})); got != contract.StatusConstraintError {
			t.Fatalf("preset 0: %s", got)
		}
		for range 2 {
			if err := invokeAv(a, avdef.CmdMptzSavePreset, avdef.MptzSavePresetRequest{Name: "auto"}); err != nil {
				t.Fatal(err)
			}
		}
		if got := presetsOf(t, a); len(got) != 2 || got[0].PresetId != 1 || got[1].PresetId != 2 {
			t.Fatalf("MPTZPresets %+v", got)
		}
		if got := statusOf(invokeAv(a, avdef.CmdMptzSavePreset, avdef.MptzSavePresetRequest{Name: "third"})); got != contract.StatusResourceExhausted {
			t.Fatalf("a third preset: %s", got)
		}
		savePreset(t, a, 1, "renamed") // an update needs no free slot
		if got := presetsOf(t, a); len(got) != 2 || got[0].Name != "renamed" {
			t.Fatalf("MPTZPresets %+v", got)
		}
	})
	t.Run("a restored preset holds the next id", func(t *testing.T) {
		a := newAvSettings(t, func(cfg *camera.AvSettingsConfig) {
			// Tilt and Zoom are mandatory with MTILT and MZOOM.
			cfg.MptzPresets = []avdef.MPTZPresetStruct{{PresetId: 1, Name: "door", Settings: avdef.MPTZStruct{Pan: ptr(int16(5)), Tilt: ptr(int16(0)), Zoom: ptr(uint8(1))}}}
		})
		if id := a.NextPresetID(); id != 2 {
			t.Fatalf("next preset id %d, want 2", id)
		}
	})
	t.Run("construction", func(t *testing.T) {
		for _, c := range []struct {
			name string
			cfg  camera.AvSettingsConfig
		}{
			{"no movement feature", camera.AvSettingsConfig{Version: versiontest.Profile(), Features: avdef.FeatureMechanicalPresets, Mechanical: &mockPTZ{}}},
			{"MPAN without a MechanicalPTZ", camera.AvSettingsConfig{Version: versiontest.Profile(), Features: avdef.FeatureMechanicalPan}},
			{"DPTZ without a DigitalPTZ", camera.AvSettingsConfig{Version: versiontest.Profile(), Features: avdef.FeatureDigitalPtz}},
		} {
			if _, err := camera.NewAvSettings(c.cfg); err == nil {
				t.Errorf("%s: built", c.name)
			}
		}
	})
}

func ptr[T any](v T) *T { return &v }

// TestAvSettingsHostSettersReturnTheirRefusal: an input a host setter
// cannot serve is its error, and changes nothing — a position without its
// feature, a stream the camera does not know.
func TestAvSettingsHostSettersReturnTheirRefusal(t *testing.T) {
	t.Parallel()
	a := newAvSettings(t, func(c *camera.AvSettingsConfig) { c.Features = avdef.FeatureDigitalPtz | avdef.FeatureMechanicalPan })
	pan, tilt := int16(10), int16(20)
	before := a.Position()
	if err := a.SetPosition(context.Background(), &pan, &tilt, nil); !errors.Is(err, specserver.ErrNotServed) {
		t.Errorf("SetPosition with a tilt without MTILT: %v, want ErrNotServed", err)
	}
	if got := a.Position(); !reflect.DeepEqual(got, before) {
		t.Errorf("a refused SetPosition moved the position to %+v", got)
	}
	if err := a.SetPosition(context.Background(), &pan, nil, nil); err != nil {
		t.Errorf("SetPosition with its feature: %v", err)
	}
	if err := a.UpdateMoveCapableVideoStream(context.Background(), 9, fullHD); !errors.Is(err, camera.ErrStreamNotFound) {
		t.Errorf("UpdateMoveCapableVideoStream of an unknown stream: %v, want ErrStreamNotFound", err)
	}
	if err := a.RemoveMoveCapableVideoStream(context.Background(), 9); !errors.Is(err, camera.ErrStreamNotFound) {
		t.Errorf("RemoveMoveCapableVideoStream of an unknown stream: %v, want ErrStreamNotFound", err)
	}
	if err := a.AddMoveCapableVideoStream(context.Background(), 1, fullHD); err != nil {
		t.Fatal(err)
	}
	if err := a.UpdateMoveCapableVideoStream(context.Background(), 1, fullHD); err != nil {
		t.Errorf("UpdateMoveCapableVideoStream of a known stream: %v", err)
	}
	if err := a.RemoveMoveCapableVideoStream(context.Background(), 1); err != nil {
		t.Errorf("RemoveMoveCapableVideoStream of a known stream: %v", err)
	}
}

// TestUpdateStreamDecidesFoundInTheEdit: UpdateMoveCapableVideoStream
// decides whether the stream is known inside the edit, as
// RemoveMoveCapableVideoStream does, so against a concurrent removal it
// answers nil (it set the viewport) or ErrStreamNotFound (the stream was
// gone) and never sets a removed stream. The race itself is not forced;
// the test runs the two against each other under -race.
func TestUpdateStreamDecidesFoundInTheEdit(t *testing.T) {
	t.Parallel()
	a := newAvSettings(t)
	for range 200 {
		if err := a.AddMoveCapableVideoStream(context.Background(), 1, fullHD); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var updateErr error
		wg.Go(func() { updateErr = a.UpdateMoveCapableVideoStream(context.Background(), 1, fullHD) })
		wg.Go(func() { _ = a.RemoveMoveCapableVideoStream(context.Background(), 1) })
		wg.Wait()
		if updateErr != nil && !errors.Is(updateErr, camera.ErrStreamNotFound) {
			t.Fatalf("UpdateMoveCapableVideoStream against a removal: %v", updateErr)
		}
		if n := len(a.Streams()); n != 0 {
			t.Fatalf("%d streams after the removal", n)
		}
	}
}
