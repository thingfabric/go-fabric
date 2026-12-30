// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package closure_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/closure"
	closuredef "thingfabric.dev/go-fabric/cluster/spec/closurecontrol"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/im"
)

// servable lists the optional features the server serves next to
// Positioning (closure-control.element.ts: VT and PD add a position, PT a
// MainState value, MO an event, IS withdraws Stop and MovementCompleted;
// LT, SP and CL on a mover with their interface).
var servable = []closuredef.Feature{
	closuredef.FeatureVentilation,
	closuredef.FeaturePedestrian,
	closuredef.FeatureProtection,
	closuredef.FeatureManuallyOperable,
	closuredef.FeatureInstantaneous,
	closuredef.FeatureMotionLatching,
	closuredef.FeatureSpeed,
	closuredef.FeatureCalibration,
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
		fm := closuredef.FeaturePositioning
		for i, f := range servable {
			if subset&(1<<i) != 0 {
				fm |= f
			}
		}
		if fm&closuredef.FeatureSpeed != 0 && fm&closuredef.FeatureInstantaneous != 0 {
			continue
		}
		cfg := closure.ControlConfig{Version: versiontest.Profile(), Features: fm, Mover: &fullMover{modes: bothLatchModes}}
		srv, err := closure.NewControl(cfg)
		if err != nil {
			t.Fatalf("FeatureMap 0x%X: %v", fm, err)
		}
		if got := closure.DerivedFeatures(cfg); got != fm {
			t.Errorf("DerivedFeatures(0x%X) = 0x%X", fm, got)
		}
		spectest.CheckServer(t, srv, closuredef.Definition(versiontest.Profile()), uint32(fm))
	}
	spectest.CheckServer(t, mustServer(closure.NewControl(closure.ControlConfig{Version: versiontest.Profile()})), closuredef.Definition(versiontest.Profile()), uint32(closure.PositioningVentilationFeatures))
}

// TestFeatureMapIsDerivedFromWhatTheServerServes pins the refusal: a
// FeatureMap naming SP or CL without a Mover, or an undefined bit, or
// leaving out Positioning (LT alone, VT alone), fails construction with
// ErrFeatures instead of
// advertising attributes, commands or events nobody answers.
func TestFeatureMapIsDerivedFromWhatTheServerServes(t *testing.T) {
	t.Parallel()
	for _, fm := range []closuredef.Feature{
		closuredef.FeatureMotionLatching,
		closuredef.FeatureVentilation, // no Positioning
		closuredef.FeaturePositioning | closuredef.FeatureSpeed,
		closuredef.FeaturePositioning | closuredef.FeatureCalibration,
		closuredef.FeaturePositioning | 1<<9, // undefined
	} {
		if _, err := closure.NewControl(closure.ControlConfig{Version: versiontest.Profile(), Features: fm}); !errors.Is(err, closure.ErrFeatures) {
			t.Errorf("FeatureMap 0x%X: New error %v, want ErrFeatures", fm, err)
		}
	}
}

// TestMoveToTakesTheGeneratedRequest pins the shape the bridge hands
// over: MoveTo decodes through the generated definition.
func TestMoveToTakesTheGeneratedRequest(t *testing.T) {
	t.Parallel()
	h := &recordingHandlers{}
	srv := ready(mustServer(closure.NewControl(h.config())))
	vent := closuredef.TargetPositionMoveToVentilationPosition
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.CmdMoveTo, closuredef.MoveToRequest{Position: &vent}); err != nil {
		t.Fatalf("MoveTo: %v", err)
	}
	if got := h.moved; len(got) != 1 || got[0] != closuredef.TargetPositionMoveToVentilationPosition {
		t.Errorf("Mover got %v, want [MoveToVentilationPosition]", got)
	}
	ped := closuredef.TargetPositionMoveToPedestrianPosition
	_, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.CmdMoveTo, &closuredef.MoveToRequest{Position: &ped})
	if sce, ok := errors.AsType[im.StatusCodeError](err); !ok || sce.MatterStatusCode() != contract.StatusConstraintError {
		t.Errorf("MoveTo Pedestrian without PD: %v, want CONSTRAINT_ERROR", err)
	}
	undefined := closuredef.TargetPositionEnum(9)
	_, err = srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.CmdMoveTo, closuredef.MoveToRequest{Position: &undefined})
	if sce, ok := errors.AsType[im.StatusCodeError](err); !ok || sce.MatterStatusCode() != contract.StatusConstraintError {
		t.Errorf("MoveTo position 9: %v, want CONSTRAINT_ERROR", err)
	}
	_, err = srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.CmdMoveTo, closuredef.MoveToRequest{})
	if sce, ok := errors.AsType[im.StatusCodeError](err); !ok || sce.MatterStatusCode() != contract.StatusInvalidCommand {
		t.Errorf("MoveTo with no field: %v, want INVALID_COMMAND", err)
	}
	_, err = srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.CmdMoveTo, (*closuredef.MoveToRequest)(nil))
	if sce, ok := errors.AsType[im.StatusCodeError](err); !ok || sce.MatterStatusCode() != contract.StatusInvalidCommand {
		t.Errorf("MoveTo nil: %v, want INVALID_COMMAND", err)
	}
}
