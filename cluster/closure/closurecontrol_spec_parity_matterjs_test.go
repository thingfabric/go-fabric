// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package closure_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/closure"
	closuredef "thingfabric.dev/go-fabric/cluster/spec/closurecontrol"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/im"
)

// servable lists the optional features the server serves next to
// Positioning (closure-control.element.ts: VT and PD add a position, PT a
// MainState value, MO an event, IS withdraws Stop and MovementCompleted;
// LT, SP and CL on a mover with their interface).
var servable = []uint32{
	uint32(closuredef.FeatureVentilation),
	uint32(closuredef.FeaturePedestrian),
	uint32(closuredef.FeatureProtection),
	uint32(closuredef.FeatureManuallyOperable),
	uint32(closuredef.FeatureInstantaneous),
	uint32(closuredef.FeatureMotionLatching),
	uint32(closuredef.FeatureSpeed),
	uint32(closuredef.FeatureCalibration),
}

// TestServerMatchesTheGeneratedDefinition holds every FeatureMap the server
// derives against matter.js closure-control.element.ts
// (spectest.CheckServer): Positioning with each subset of the optional
// features it serves on a mover with every capability interface — but
// Speed with Instantaneous, which "[PS & !IS]" forbids — and the zero
// default.
func TestServerMatchesTheGeneratedDefinition(t *testing.T) {
	t.Parallel()
	for subset := range 1 << len(servable) {
		fm := uint32(closuredef.FeaturePositioning)
		for i, f := range servable {
			if subset&(1<<i) != 0 {
				fm |= f
			}
		}
		if fm&uint32(closuredef.FeatureSpeed) != 0 && fm&uint32(closuredef.FeatureInstantaneous) != 0 {
			continue
		}
		cfg := closure.Config{FeatureMap: fm, Mover: &fullMover{modes: bothLatchModes}}
		srv, err := closure.New(cfg)
		if err != nil {
			t.Fatalf("FeatureMap 0x%X: %v", fm, err)
		}
		if got := closure.DerivedFeatureMap(cfg); got != fm {
			t.Errorf("DerivedFeatureMap(0x%X) = 0x%X", fm, got)
		}
		spectest.CheckServer(t, srv, closuredef.Definition, fm)
	}
	spectest.CheckServer(t, closure.NewControlServer(closure.Config{}), closuredef.Definition, closure.PositioningVentilationFeatureMap)
}

// TestFeatureMapIsDerivedFromWhatTheServerServes pins the refusal: a
// FeatureMap naming a feature whose elements the server does not serve —
// LT, SP and CL on a mover without their interface — or leaving out
// Positioning, fails construction — New with ErrFeatureMap,
// NewControlServer with a panic — instead of advertising attributes,
// commands or events nobody answers.
func TestFeatureMapIsDerivedFromWhatTheServerServes(t *testing.T) {
	t.Parallel()
	for _, fm := range []uint32{
		uint32(closuredef.FeatureMotionLatching),
		uint32(closuredef.FeatureVentilation), // no Positioning
		uint32(closuredef.FeaturePositioning) | uint32(closuredef.FeatureSpeed),
		uint32(closuredef.FeaturePositioning) | uint32(closuredef.FeatureCalibration),
		uint32(closuredef.FeaturePositioning) | 1<<9, // undefined
	} {
		if _, err := closure.New(closure.Config{FeatureMap: fm}); !errors.Is(err, closure.ErrFeatureMap) {
			t.Errorf("FeatureMap 0x%X: New error %v, want ErrFeatureMap", fm, err)
		}
	}
	defer func() {
		if r := recover(); r == nil {
			t.Error("NewControlServer accepted a FeatureMap New refuses")
		}
	}()
	closure.NewControlServer(closure.Config{FeatureMap: uint32(closuredef.FeatureMotionLatching)})
}

// TestMoveToTakesTheGeneratedRequest pins the shape the bridge now hands
// over: MoveTo decodes through the generated definition.
func TestMoveToTakesTheGeneratedRequest(t *testing.T) {
	t.Parallel()
	h := &recordingHandlers{}
	srv := ready(closure.NewControlServer(h.config()))
	vent := closuredef.TargetPositionMoveToVentilationPosition
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.CmdMoveTo, closuredef.MoveToRequest{Position: &vent}); err != nil {
		t.Fatalf("MoveTo: %v", err)
	}
	if got := h.moved; len(got) != 1 || got[0] != closuredef.TargetPositionMoveToVentilationPosition {
		t.Errorf("Mover got %v, want [MoveToVentilationPosition]", got)
	}
	ped := closuredef.TargetPositionMoveToPedestrianPosition
	_, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.CmdMoveTo, &closuredef.MoveToRequest{Position: &ped})
	if sce, ok := errors.AsType[im.StatusCodeError](err); !ok || sce.MatterStatusCode() != im.StatusConstraintError {
		t.Errorf("MoveTo Pedestrian without PD: %v, want CONSTRAINT_ERROR", err)
	}
	undefined := closuredef.TargetPositionEnum(9)
	_, err = srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.CmdMoveTo, closuredef.MoveToRequest{Position: &undefined})
	if sce, ok := errors.AsType[im.StatusCodeError](err); !ok || sce.MatterStatusCode() != im.StatusConstraintError {
		t.Errorf("MoveTo position 9: %v, want CONSTRAINT_ERROR", err)
	}
	_, err = srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.CmdMoveTo, closuredef.MoveToRequest{})
	if sce, ok := errors.AsType[im.StatusCodeError](err); !ok || sce.MatterStatusCode() != im.StatusInvalidCommand {
		t.Errorf("MoveTo with no field: %v, want INVALID_COMMAND", err)
	}
	_, err = srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.CmdMoveTo, (*closuredef.MoveToRequest)(nil))
	if sce, ok := errors.AsType[im.StatusCodeError](err); !ok || sce.MatterStatusCode() != im.StatusInvalidCommand {
		t.Errorf("MoveTo nil: %v, want INVALID_COMMAND", err)
	}
}
