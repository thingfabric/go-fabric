// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package closure_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/closure"
	closuredef "thingfabric.dev/go-fabric/cluster/spec/closurecontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/changetest"
)

// TestClosureControlRepeatTellsNothing: a command or a host's report that
// finds the closure as it leaves it reports no attribute.
func TestClosureControlRepeatTellsNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	open, position, low := closuredef.TargetPositionMoveToFullyOpen, closuredef.CurrentPositionFullyClosed, closuredef.ThreeLevelAutoLow
	latched := false
	invoke := func(t *testing.T, s *closure.ControlServer, cmd uint8, fields any) {
		t.Helper()
		if st := invokeStatus(t, s, map[uint8]datatype.CommandID{0: closuredef.CmdStop, 1: closuredef.CmdMoveTo, 2: closuredef.CmdCalibrate}[cmd], fields); st != contract.StatusSuccess {
			t.Fatalf("command %d: %v", cmd, st)
		}
	}
	for name, op := range map[string]func(t *testing.T, s *closure.ControlServer){
		"MoveTo":    func(t *testing.T, s *closure.ControlServer) { t.Helper(); invoke(t, s, 1, moveTo(&open, nil, &low)) },
		"Stop":      func(t *testing.T, s *closure.ControlServer) { t.Helper(); invoke(t, s, 0, nil) },
		"position":  func(_ *testing.T, s *closure.ControlServer) { _ = s.SetCurrentPosition(ctx, &position) },
		"latch":     func(_ *testing.T, s *closure.ControlServer) { _ = s.SetCurrentLatch(ctx, &latched) },
		"speed":     func(_ *testing.T, s *closure.ControlServer) { _ = s.SetCurrentSpeed(ctx, low) },
		"MainState": func(_ *testing.T, s *closure.ControlServer) { _ = s.SetMainState(ctx, closuredef.MainStateMoving) },
		"error": func(_ *testing.T, s *closure.ControlServer) {
			_ = s.ReportError(ctx, []closuredef.ClosureErrorEnum{closuredef.ClosureErrorPhysicallyBlocked})
		},
		"engaged":    func(_ *testing.T, s *closure.ControlServer) { s.SetEngaged(ctx, false) },
		"disengaged": func(_ *testing.T, s *closure.ControlServer) { s.SetEngaged(ctx, true) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newFeatured(t, fPS|fLT|fSP|fCL|closuredef.FeatureManuallyOperable, &fullMover{modes: bothLatchModes})
			changetest.Repeat(t, s, func() { op(t, s) })
		})
	}
}
