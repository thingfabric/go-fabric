// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2025-2026 Project CHIP Authors, Apache-2.0.

package closure_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/closure"
	closuredef "thingfabric.dev/go-fabric/cluster/spec/closurecontrol"
	"thingfabric.dev/go-fabric/im"
)

// TestClosureControlMoveToMainStateChip: MoveTo is accepted in Moving,
// WaitingForMotion and Stopped only; in every other MainState it answers
// INVALID_IN_STATE without calling the mover or changing the state, as
// connectedhomeip's HandleMoveTo does
// (src/app/clusters/closure-control-server/ClosureControlCluster.cpp:604-610
// at 043d5633). matter.js has no ClosureControl logic
// (ClosureControlServer.ts:17, the empty subclass).
func TestClosureControlMoveToMainStateChip(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		state closuredef.MainStateEnum
		ok    bool
	}{
		{closuredef.MainStateStopped, true},
		{closuredef.MainStateMoving, true},
		{closuredef.MainStateWaitingForMotion, true},
		{closuredef.MainStateError, false},
		{closuredef.MainStateCalibrating, false},
		{closuredef.MainStateProtected, false},
		{closuredef.MainStateDisengaged, false},
		{closuredef.MainStateSetupRequired, false},
	} {
		// Calibrating, Protected and Disengaged are the states of
		// Calibration, Protection and ManuallyOperable (MainStateEnum's
		// conformance), so the closure serves the three to be put in them.
		m := &fullMover{}
		s := mustServer(closure.NewControl(closure.ControlConfig{Version: versiontest.Profile(), Features: fPS | fCL | closuredef.FeatureProtection | closuredef.FeatureManuallyOperable, Mover: m}))
		if err := s.SetMainState(context.Background(), c.state); err != nil {
			t.Fatalf("SetMainState(%d): %v", c.state, err)
		}
		target := closuredef.TargetPositionMoveToFullyOpen
		_, err := s.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.CmdMoveTo, closuredef.MoveToRequest{Position: &target})
		state, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.AttrMainState)
		if c.ok {
			if err != nil || len(m.calls) != 1 || state != uint8(closuredef.MainStateMoving) {
				t.Errorf("MainState %d: %v, moved %v, MainState after %v; want accepted and Moving", c.state, err, m.calls, state)
			}
			continue
		}
		if sce, ok := errors.AsType[im.StatusCodeError](err); !ok || sce.MatterStatusCode() != contract.StatusInvalidInState {
			t.Errorf("MainState %d: %v, want INVALID_IN_STATE", c.state, err)
		}
		if len(m.calls) != 0 || state != uint8(c.state) {
			t.Errorf("MainState %d: moved %v, MainState after %v; want neither changed", c.state, m.calls, state)
		}
	}
}
