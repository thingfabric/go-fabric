// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025-2026 Project CHIP Authors, Apache-2.0.

package closure_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/closure"
	closuredef "thingfabric.dev/go-fabric/cluster/spec/closurecontrol"
)

// TestClosureControlLatchedClosureIsNotDrivenByTheFallback: a MoveTo whose
// Latch and Speed the server ignores falls back to the outstanding target
// — but not while the closure is latched: driving it there would move a
// latched closure without the unlatch chip's latched rule demands of a
// Position change (ClosureControlCluster.cpp:612-625 at 043d5633). The
// command answers SUCCESS and changes nothing, as it does without an
// outstanding target.
func TestClosureControlLatchedClosureIsNotDrivenByTheFallback(t *testing.T) {
	t.Parallel()
	m := &reportingMover{}
	srv, err := closure.NewControl(closure.ControlConfig{
		Version:  versiontest.Profile(),
		Features: closuredef.FeaturePositioning | closuredef.FeatureMotionLatching, Mover: m,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.SetMainState(context.Background(), closuredef.MainStateStopped)
	fullyOpen := closuredef.TargetPositionMoveToFullyOpen
	unlatch := false
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.CmdMoveTo, closuredef.MoveToRequest{Position: &fullyOpen, Latch: &unlatch}); err != nil {
		t.Fatal(err)
	}
	// The drive stopped short and latched: FullyOpen is still outstanding.
	latched := true
	srv.SetCurrentLatch(context.Background(), &latched)
	srv.SetMainState(context.Background(), closuredef.MainStateStopped)
	moves := m.moves
	auto := closuredef.ThreeLevelAutoAuto
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.CmdMoveTo, closuredef.MoveToRequest{Speed: &auto}); err != nil {
		t.Fatalf("MoveTo with an ignored Speed: %v, want SUCCESS", err)
	}
	if m.moves != moves {
		t.Errorf("the mover was driven to the outstanding target while latched (%d MoveTo calls, want %d)", m.moves, moves)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.AttrMainState); v != uint8(closuredef.MainStateStopped) {
		t.Errorf("MainState %v, want Stopped unchanged", v)
	}
}
