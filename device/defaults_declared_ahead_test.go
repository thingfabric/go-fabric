// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package device

import (
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/closure"
	ccldef "thingfabric.dev/go-fabric/cluster/spec/closurecontrol"
	valvedef "thingfabric.dev/go-fabric/cluster/spec/valveconfigurationandcontrol"
	"thingfabric.dev/go-fabric/cluster/valve"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/surface"
)

// latchingMover is a Mover with the three capability interfaces.
type latchingMover struct{ fakeMover }

func (latchingMover) LatchControlModes() ccldef.LatchControlModesBitmap {
	return ccldef.LatchControlModesRemoteLatching
}
func (latchingMover) Latch(context.Context, bool) error                         { return nil }
func (latchingMover) SetSpeed(context.Context, ccldef.ThreeLevelAutoEnum) error { return nil }
func (latchingMover) Calibrate(context.Context) error                           { return nil }

// levelValve is a StateSource with a level and a default open level.
type levelValve struct{ fakeValve }

func (levelValve) CurrentLevel(context.Context) (uint8, bool) { return 50, true }

func (levelValve) TargetLevel(context.Context) (uint8, bool)        { return 0, false }
func (levelValve) DefaultOpenLevel(context.Context) uint8           { return 100 }
func (levelValve) SetDefaultOpenLevel(context.Context, uint8) error { return nil }

// TestDeclaredClosureAndValveAheadFeatures: the kit builds the
// ClosureControl server with LT, SP and CL on a Mover with their
// interfaces and the valve with LVL and TS — behind their "Ahead of
// matter.js" rows, which the device layer refuses until the host enables
// them (ADR 0030 decision 3); the valve's AutoCloseTime reads the node's
// Matter time, which the node hands it as the device joins the topology.
func TestDeclaredClosureAndValveAheadFeatures(t *testing.T) {
	t.Parallel()
	ccDecl := func() ccldef.Declare {
		return ccldef.Declare{
			Features: ccldef.FeaturePositioning | ccldef.FeatureMotionLatching | ccldef.FeatureSpeed | ccldef.FeatureCalibration,
			Mover:    latchingMover{},
		}
	}
	step := uint8(10)
	vDecl := func() valvedef.Declare {
		return valvedef.Declare{
			Features: valvedef.FeatureLevel | valvedef.FeatureTimeSync, StateSource: levelValve{},
			Initial: valvedef.Patch{LevelStep: &step, DefaultOpenLevel: new(uint8(100))},
		}
	}
	if _, err := newWith(ClosureType(versiontest.Profile()), testOptions("cc-off"), ccDecl()); !errors.Is(err, surface.ErrExtensionNotEnabled) {
		t.Errorf("ClosureControl LT|SP|CL without the extension: %v, want ErrExtensionNotEnabled", err)
	}
	if _, err := New(context.Background(), WaterValveType(versiontest.Profile()), testOptions("v-off"), vDecl()); !errors.Is(err, surface.ErrExtensionNotEnabled) {
		t.Errorf("Valve LVL|TS without the extension: %v, want ErrExtensionNotEnabled", err)
	}
	on := func(name string) Options {
		o := testOptions(name)
		o.Surface = surface.Policies{Version: surface.Matter16, Extensions: surface.NewExtensions(append(closure.Ahead.IDs(), valve.Ahead.IDs()...)...)}
		return o
	}
	cc, err := newWith(ClosureType(versiontest.Profile()), on("cc"), ccDecl())
	if err != nil {
		t.Fatal(err)
	}
	srv, ok := cc.Server(ccldef.ClusterID).(*closure.ControlServer)
	if !ok || srv.FeatureMap() != uint32(ccDecl().Features) {
		t.Fatalf("ClosureControl server %T, FeatureMap %v", cc.Server(ccldef.ClusterID), srv)
	}
	v, err := New(context.Background(), WaterValveType(versiontest.Profile()), on("v"), vDecl())
	if err != nil {
		t.Fatal(err)
	}
	vs, ok := v.Server(valvedef.ClusterID).(*valve.Server)
	if !ok {
		t.Fatalf("Valve server %T", v.Server(valvedef.ClusterID))
	}
	for _, id := range []datatype.AttributeID{valvedef.AttrAutoCloseTime, valvedef.AttrCurrentLevel, valvedef.AttrDefaultOpenLevel, valvedef.AttrLevelStep} {
		if !slices.Contains(vs.MatterDescribe().Attributes, id) {
			t.Errorf("Valve AttributeList %v lacks 0x%X", vs.MatterDescribe().Attributes, id)
		}
	}
	if got, _ := vs.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), valvedef.AttrLevelStep); got != step {
		t.Errorf("LevelStep = %v, want %d from the declaration's Initial", got, step)
	}
}
