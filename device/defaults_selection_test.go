// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2026 Project CHIP Authors, Apache-2.0.

package device

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	"thingfabric.dev/go-fabric/cluster/pump"
	"thingfabric.dev/go-fabric/cluster/spec"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	pumpdef "thingfabric.dev/go-fabric/cluster/spec/pumpconfigurationandcontrol"
)

// fakeLevel is a LevelSource that takes every command.
type fakeLevel struct{}

func (fakeLevel) CurrentLevel(context.Context) (uint8, bool)             { return 100, true }
func (fakeLevel) Options(context.Context) lvldef.OptionsBitmap           { return 0 }
func (fakeLevel) OnLevel(context.Context) (uint8, bool)                  { return 0, false }
func (fakeLevel) SetOptions(context.Context, lvldef.OptionsBitmap) error { return nil }
func (fakeLevel) SetOnLevel(context.Context, *uint8) error               { return nil }
func (fakeLevel) MoveToLevel(context.Context, lvldef.MoveToLevelRequest) error {
	return nil
}

func (fakeLevel) MoveToLevelWithOnOff(context.Context, lvldef.MoveToLevelWithOnOffRequest) error {
	return nil
}
func (fakeLevel) Move(context.Context, lvldef.MoveRequest) error { return nil }
func (fakeLevel) MoveWithOnOff(context.Context, lvldef.MoveWithOnOffRequest) error {
	return nil
}
func (fakeLevel) Step(context.Context, lvldef.StepRequest) error { return nil }
func (fakeLevel) StepWithOnOff(context.Context, lvldef.StepWithOnOffRequest) error {
	return nil
}
func (fakeLevel) Stop(context.Context, lvldef.StopRequest) error { return nil }
func (fakeLevel) StopWithOnOff(context.Context, lvldef.StopWithOnOffRequest) error {
	return nil
}

// TestALevelSourceServesTheSelection: a declared LevelSource gets the
// module's LevelControl server with the device type's selection — none
// for a Speaker, as matter.js's LevelControlServer selects none
// (LevelControlBaseServer.with(), LevelControlServer.ts:991;
// applyFeatureSelection, ClusterBehaviorType.ts:64-66) — not the generated
// server a FeatureMap mismatch would leave behind.
func TestALevelSourceServesTheSelection(t *testing.T) {
	d, err := NewSpeaker(context.Background(), testOptions("speaker"), lvldef.Declare{LevelSource: fakeLevel{}})
	if err != nil {
		t.Fatal(err)
	}
	srv, ok := d.Server(lvldef.ClusterID).(*levelcontrol.Server)
	if !ok {
		t.Fatalf("LevelControl is %T, want the port server", d.Server(lvldef.ClusterID))
	}
	if fm, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap); fm != uint32(0) {
		t.Errorf("FeatureMap %v, want the Speaker's empty selection", fm)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), lvldef.AttrCurrentLevel); v != uint8(100) {
		t.Errorf("CurrentLevel %v, want the source's 100", v)
	}
}

// TestPumpSpeedLimitsWithoutAuto: a constant-speed pump whose Initial sets
// the limits SPD mandates gets the module's server; the limits are SPD's,
// not AUTO's optional group.
func TestPumpSpeedLimitsWithoutAuto(t *testing.T) {
	lo, hi := uint16(500), uint16(3200)
	d, err := newWith(PumpType(versiontest.Profile()), testOptions("pump"), pumpdef.Declare{
		Features: pumpdef.FeatureConstantSpeed, StateSource: fakePump{},
		Initial: pumpdef.Patch{MinConstSpeed: new(spec.ValueOf(lo)), MaxConstSpeed: new(spec.ValueOf(hi))},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv, ok := d.Server(pumpdef.ClusterID).(*pump.Server)
	if !ok {
		t.Fatalf("PumpConfigurationAndControl is %T, want the module's server", d.Server(pumpdef.ClusterID))
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), pumpdef.AttrMaxConstSpeed); v != hi {
		t.Errorf("MaxConstSpeed %v, want %d", v, hi)
	}
}

// fakeWriter is a LevelWriter that takes every level.
type fakeWriter struct{}

func (fakeWriter) SetCurrentLevel(context.Context, uint8) error { return nil }

// fakeRamp is a NativeRamp that is never called.
type fakeRamp struct{ lvldef.NativeRamp }

// TestALevelWriterIsForAHeldLevel: a declared LevelWriter leaves the level the
// server's own, which a store keeps and restores, and is refused beside a port that
// owns the level.
func TestALevelWriterIsForAHeldLevel(t *testing.T) {
	t.Parallel()
	d, err := NewDimmableLight(context.Background(), testOptions("writer"), lvldef.Declare{LevelWriter: fakeWriter{}})
	if err != nil {
		t.Fatal(err)
	}
	if !d.HoldsAttribute(lvldef.ClusterID, lvldef.AttrCurrentLevel) {
		t.Error("the level is not the device's own beside a LevelWriter")
	}
	for name, decl := range map[string]lvldef.Declare{
		"LevelSource":                 {LevelWriter: fakeWriter{}, LevelSource: fakeLevel{}},
		"LevelSource and Transitions": {LevelWriter: fakeWriter{}, LevelSource: fakeLevel{}, Transitions: true},
		"Ramp":                        {LevelWriter: fakeWriter{}, Ramp: fakeRamp{}},
	} {
		if _, err := NewDimmableLight(context.Background(), testOptions("writer"), decl); !errors.Is(err, ErrConfiguration) {
			t.Errorf("beside %s: %v, want ErrConfiguration", name, err)
		}
	}
}

// TestALevelSelectionWithFrequencyIsNotServed: a declared LevelControl
// with FQ fails the device with ErrSelectionNotServed, wrapping
// levelcontrol.ErrFeatures, whether the kit builds the held server or the
// one over a declared LevelSource — one selection, one error identity
// (ErrSelectionNotServed's doc).
func TestALevelSelectionWithFrequencyIsNotServed(t *testing.T) {
	t.Parallel()
	fq := lvldef.FeatureOnOff | lvldef.FeatureLighting | lvldef.FeatureFrequency
	for name, d := range map[string]lvldef.Declare{
		"held":   {Features: fq},
		"port":   {Features: fq, LevelSource: fakeLevel{}},
		"writer": {Features: fq, LevelWriter: fakeWriter{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := NewDimmableLight(context.Background(), testOptions("fq-"+name), d)
			if !errors.Is(err, ErrSelectionNotServed) || !errors.Is(err, levelcontrol.ErrFeatures) {
				t.Fatalf("FQ declared: %v, want ErrSelectionNotServed wrapping levelcontrol.ErrFeatures", err)
			}
		})
	}
}
